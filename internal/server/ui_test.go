package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/ha"
	"github.com/Vybo/reflbo-stats-win/internal/source"
)

type fakeControl struct{ on bool }

func (f *fakeControl) Autostart() (bool, error)   { return f.on, nil }
func (f *fakeControl) SetAutostart(on bool) error { f.on = on; return nil }

type uiRig struct {
	ui   *UI
	hub  *Hub
	srv  *httptest.Server
	path string
	ctl  *fakeControl
	ha   *fakeHA
}

// fakeHA is the publisher as the page drives it.
type fakeHA struct {
	mu        sync.Mutex
	status    ha.Status
	changed   int
	removeErr error
	removes   int
}

func (f *fakeHA) Status() ha.Status { f.mu.Lock(); defer f.mu.Unlock(); return f.status }
func (f *fakeHA) Changed()          { f.mu.Lock(); f.changed++; f.mu.Unlock() }
func (f *fakeHA) Remove(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes++
	return f.removeErr
}
func (f *fakeHA) DeviceID() string { return "61c11b68" }
func (f *fakeHA) changes() int     { f.mu.Lock(); defer f.mu.Unlock(); return f.changed }

func newUIRig(t *testing.T) *uiRig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := testConfig()
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{s: source.Sample{Status: source.OK, Items: []source.Item{
		{Key: "k:cpu", Group: "CPU [#0]", Label: "Total CPU Usage", Unit: "%", Type: "usage", Value: num(12.4)},
		{Key: "k:temp", Group: "CPU [#0]", Label: "CPU", Unit: "°C", Type: "temperature", Value: num(54.26)},
		{Key: "k:ram", Group: "System", Label: "Physical Memory Used", Unit: "MB", Type: "other", Value: num(21811)},
		{Key: "k:long", Group: "GPU [#0]", Label: "GPU Memory Controller Utilization (long label)", Unit: "%", Value: num(3)},
	}}}
	hub := NewHub(cfg, src, "DESKTOP-TEST", "1.0.0")
	ctx, cancel := context.WithCancel(context.Background())
	go hub.Run(ctx)
	ctl := &fakeControl{}
	fha := &fakeHA{status: ha.Status{State: "off"}}
	ui := &UI{Hub: hub, Path: path, Control: ctl, HA: fha, Addresses: func() []string { return []string{"192.168.1.20"} },
		Listen: func(port int) error {
			if port == 48001 {
				return errors.New("listen tcp :48001: bind: address already in use")
			}
			return nil
		}}
	ui.SetLAN(cfg.Port, nil)
	srv := httptest.NewServer(ui.Handler())
	t.Cleanup(func() { cancel(); srv.Close() })
	time.Sleep(50 * time.Millisecond) // the first sample
	return &uiRig{ui: ui, hub: hub, srv: srv, path: path, ctl: ctl, ha: fha}
}

func (r *uiRig) do(t *testing.T, method, path, body string, headers ...string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, r.srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i] == "Host" {
			req.Host = headers[i+1]
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	var buf bytes.Buffer
	buf.ReadFrom(res.Body)
	json.Unmarshal(buf.Bytes(), &out)
	return res.StatusCode, out
}

func TestTheStateHasEverythingThePageShows(t *testing.T) {
	r := newUIRig(t)
	code, st := r.do(t, "GET", "/api/state", "")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	hw := st["hwinfo"].(map[string]any)
	conn := st["connection"].(map[string]any)
	app := st["app"].(map[string]any)
	if hw["status"] != "ok" || len(st["items"].([]any)) != 4 || len(st["picked"].([]any)) != 2 ||
		conn["port"] != 47123.0 || conn["addresses"].([]any)[0] != "192.168.1.20" ||
		conn["token"] != config.Grouped(r.hub.Config().Token) ||
		app["version"] != "1.0.0" || app["autostart"] != false || app["config_path"] != r.path {
		t.Fatalf("state: %v", st)
	}
}

func TestICUEsStateAndReadingsReachThePage(t *testing.T) {
	r := newUIRig(t)
	if _, st := r.do(t, "GET", "/api/state", ""); st["icue"].(map[string]any)["status"] != "" {
		t.Fatalf("without iCUE: %v", st["icue"])
	}
	src := r.hub.src.(*fakeSource)
	s := src.Sample()
	s.ICUE = source.State{Status: source.OK}
	s.Items = append(s.Items, source.Item{Key: "icue:0123456789abcdef", Group: "iCUE: LINK System Hub",
		Label: "iCUE LINK H150i RGB: Coolant Temp", Unit: "°C", Type: "temperature", Value: num(33)})
	src.set(s)
	r.hub.nudge()
	time.Sleep(50 * time.Millisecond)
	code, st := r.do(t, "PUT", "/api/readings", `[{"key":"icue:0123456789abcdef"}]`)
	if code != 200 || st["icue"].(map[string]any)["status"] != "ok" {
		t.Fatalf("%d %v", code, st)
	}
	got := r.hub.Config().Readings[0]
	if got.Label != "iCUE LINK H150i RGB: Co" || got.Unit != "°C" || got.ID != "icue_link_h150i" || got.Decimals != 1 {
		t.Fatalf("defaults %+v", got)
	}
}

func TestTheStaticPageIsServed(t *testing.T) {
	r := newUIRig(t)
	res, err := http.Get(r.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(res.Body)
	if res.StatusCode != 200 || !strings.Contains(buf.String(), "<title>reflbo-stats</title>") {
		t.Fatalf("page: %d %.80s", res.StatusCode, buf.String())
	}
}

func TestAPickedReadingGetsItsDefaultsAndIsSaved(t *testing.T) {
	r := newUIRig(t)
	body := `[{"key":"k:cpu","id":"cpu_load","label":"CPU load","unit":"%","scale":1,"decimals":0,"min":0,"max":100},
	          {"key":"k:ram"},{"key":"k:long"},{"key":"k:temp"}]`
	code, st := r.do(t, "PUT", "/api/readings", body)
	if code != 200 {
		t.Fatalf("status %d %v", code, st)
	}
	picked := st["picked"].([]any)
	ram := picked[1].(map[string]any)
	long := picked[2].(map[string]any)
	temp := picked[3].(map[string]any)
	if ram["id"] != "physical_memory" || ram["label"] != "Physical Memory Used" || ram["unit"] != "MB" ||
		ram["scale"] != 1.0 || ram["decimals"] != 0.0 || ram["min"] != nil {
		t.Fatalf("ram defaults: %v", ram)
	}
	if long["label"] != "GPU Memory Controller U" || long["min"] != 0.0 || long["max"] != 100.0 {
		t.Fatalf("a long label is cut at 23 bytes, a %% runs 0-100: %v", long)
	}
	if temp["id"] != "cpu" || temp["decimals"] != 1.0 {
		t.Fatalf("temperature defaults: %v", temp)
	}
	saved, err := config.Load(r.path)
	if err != nil || len(saved.Readings) != 4 {
		t.Fatalf("saved: %+v %v", saved, err)
	}
	if got := len(r.hub.Config().Readings); got != 4 {
		t.Fatalf("the hub has %d readings", got)
	}
}

func TestABadSelectionIsRefusedWithItsReasonAndNothingSaved(t *testing.T) {
	r := newUIRig(t)
	code, st := r.do(t, "PUT", "/api/readings", `[{"key":"k:cpu","id":"BAD","label":"x","unit":"%","scale":1}]`)
	if code != 400 || st["error"] != `id "BAD": 1-15 characters of a-z, 0-9 and _` {
		t.Fatalf("refusal: %d %v", code, st)
	}
	saved, _ := config.Load(r.path)
	if len(saved.Readings) != 2 {
		t.Fatalf("something was saved: %+v", saved.Readings)
	}
	if code, st := r.do(t, "PUT", "/api/readings", `{"not":"a list"}`); code != 400 || st["error"] == nil {
		t.Fatalf("not a list: %d %v", code, st)
	}
}

func TestANewTokenIsSavedAndShown(t *testing.T) {
	r := newUIRig(t)
	old := r.hub.Config().Token
	code, st := r.do(t, "POST", "/api/token", "{}")
	if code != 200 || r.hub.Config().Token == old || st["connection"].(map[string]any)["token"] != config.Grouped(r.hub.Config().Token) {
		t.Fatalf("new token: %d %v", code, st)
	}
	saved, _ := config.Load(r.path)
	if saved.Token != r.hub.Config().Token {
		t.Fatal("the new token wasn't saved")
	}
}

func TestStartWithWindowsAndThePort(t *testing.T) {
	r := newUIRig(t)
	code, st := r.do(t, "PUT", "/api/app", `{"autostart":true}`)
	if code != 200 || !r.ctl.on || st["app"].(map[string]any)["autostart"] != true {
		t.Fatalf("autostart: %d %v", code, st)
	}
	code, st = r.do(t, "PUT", "/api/app", `{"port":48000}`)
	conn := st["connection"].(map[string]any)
	if code != 200 || conn["port"] != 48000.0 || conn["listening"] != 48000.0 || conn["error"] != "" {
		t.Fatalf("a new port opens at once: %d %v", code, st)
	}
	code, st = r.do(t, "PUT", "/api/app", `{"port":48001}`)
	conn = st["connection"].(map[string]any)
	if code != 200 || conn["port"] != 48001.0 || conn["listening"] != 0.0 ||
		conn["error"] != "listen tcp :48001: bind: address already in use" {
		t.Fatalf("a taken port: %d %v", code, st)
	}
	if code, st := r.do(t, "PUT", "/api/app", `{"port":47124}`); code != 400 || st["error"] != "ports are 1024-65535 and differ" {
		t.Fatalf("the settings page's own port: %d %v", code, st)
	}
}

func TestOnlyThisPCsBrowserGetsIn(t *testing.T) {
	r := newUIRig(t)
	if code, _ := r.do(t, "GET", "/api/state", "", "Host", "evil.example:47124"); code != 403 {
		t.Fatalf("another host: %d", code)
	}
	if code, _ := r.do(t, "GET", "/api/state", "", "Host", "localhost:47124"); code != 200 {
		t.Fatalf("localhost: %d", code)
	}
	if code, _ := r.do(t, "POST", "/api/token", "{}", "Origin", "https://evil.example"); code != 403 {
		t.Fatalf("another site's page: %d", code)
	}
	req, _ := http.NewRequest("POST", r.srv.URL+"/api/token", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "text/plain")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 415 {
		t.Fatalf("a form post: %d", res.StatusCode)
	}
}

func TestANewReadingKeepsTheDecimalsItWasGiven(t *testing.T) {
	r := newUIRig(t)
	code, st := r.do(t, "PUT", "/api/readings", `[{"key":"k:temp","decimals":2},{"key":"k:ram","decimals":0}]`)
	picked := st["picked"].([]any)
	if code != 200 || picked[0].(map[string]any)["decimals"] != 2.0 || picked[1].(map[string]any)["decimals"] != 0.0 {
		t.Fatalf("decimals: %d %v", code, picked)
	}
}

func TestNoListIsAnEmptyOne(t *testing.T) {
	r := newUIRig(t)
	code, st := r.do(t, "PUT", "/api/readings", `null`)
	picked, ok := st["picked"].([]any)
	if code != 200 || !ok || len(picked) != 0 {
		t.Fatalf("null: %d %v", code, st["picked"])
	}
}

func TestThePageCantBeFramed(t *testing.T) {
	r := newUIRig(t)
	res, err := http.Get(r.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("X-Frame-Options") != "DENY" || res.Header.Get("Content-Security-Policy") != "frame-ancestors 'none'" {
		t.Fatalf("headers: %v", res.Header)
	}
}

func TestAPortThatCantBeOpenedIsReported(t *testing.T) {
	r := newUIRig(t)
	r.ui.SetLAN(0, errors.New("listen tcp :47123: bind: address already in use"))
	_, st := r.do(t, "GET", "/api/state", "")
	conn := st["connection"].(map[string]any)
	if conn["listening"] != 0.0 || conn["error"] != "listen tcp :47123: bind: address already in use" {
		t.Fatalf("state: %v", conn)
	}
}

func TestAScaleLeftOutIsOneAndAZeroIsRefused(t *testing.T) {
	r := newUIRig(t)
	code, st := r.do(t, "PUT", "/api/readings", `[{"key":"k:cpu","id":"cpu_x","label":"X","unit":"%"}]`)
	if code != 200 || st["picked"].([]any)[0].(map[string]any)["scale"] != 1.0 {
		t.Fatalf("no scale: %d %v", code, st)
	}
	code, st = r.do(t, "PUT", "/api/readings", `[{"key":"k:cpu","id":"cpu_x","label":"X","unit":"%","scale":0}]`)
	if code != 400 || st["error"] != "cpu_x: the scale must be above 0" {
		t.Fatalf("a zero scale: %d %v", code, st)
	}
}

func TestAnExplicitNullScaleIsRefused(t *testing.T) {
	r := newUIRig(t)
	before := r.hub.Config().Readings
	code, st := r.do(t, "PUT", "/api/readings", `[{"key":"k:cpu","id":"cpu_x","label":"X","unit":"%","scale":null}]`)
	if code != 400 || st["error"] != "cpu_x: the scale is not a number" {
		t.Fatalf("a null scale: %d %v", code, st)
	}
	if len(r.hub.Config().Readings) != len(before) {
		t.Fatal("a refused list was saved")
	}
}

func (r *uiRig) raw(t *testing.T, path string) string {
	t.Helper()
	res, err := http.Get(r.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(res.Body)
	return buf.String()
}

func (r *uiRig) saved(t *testing.T) config.Config {
	t.Helper()
	c, err := config.Load(r.path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func haOf(st map[string]any) map[string]any { h, _ := st["home_assistant"].(map[string]any); return h }

const enableHA = `{"enabled":true,"host":" 192.168.1.10 ","port":1883,"username":"reflbo-stats","password":"pw",` +
	`"prefix":"homeassistant","interval_s":5}`

func TestTheStateHasHomeAssistant(t *testing.T) {
	r := newUIRig(t)
	c := r.hub.Config()
	sealed, _ := config.SealPassword("pw")
	c.HA = config.HomeAssistant{Enabled: true, Host: "192.168.1.10", Port: 1883, Username: "reflbo-stats",
		Password: sealed, Prefix: "homeassistant", IntervalS: 5}
	r.hub.SetConfig(c)
	at := time.Date(2026, 12, 10, 13, 2, 11, 0, time.UTC)
	r.ha.mu.Lock()
	r.ha.status = ha.Status{State: "connected", LastSent: &at}
	r.ha.mu.Unlock()
	_, st := r.do(t, "GET", "/api/state", "")
	h := haOf(st)
	want := map[string]any{"enabled": true, "host": "192.168.1.10", "port": float64(1883), "username": "reflbo-stats",
		"prefix": "homeassistant", "interval_s": float64(5), "password_set": true, "state": "connected", "error": "",
		"last_sent": "2026-12-10T13:02:11Z", "device_id": "61c11b68"}
	for k, v := range want {
		if h[k] != v {
			t.Fatalf("home_assistant.%s = %v, want %v (%v)", k, h[k], v, h)
		}
	}
	if body := r.raw(t, "/api/state"); strings.Contains(body, `"pw"`) || strings.Contains(body, sealed) {
		t.Fatal("the state carries the password")
	}
}

func TestHASettingsAreCheckedSavedAndApplied(t *testing.T) {
	r := newUIRig(t)
	n := r.ha.changes()
	if code, st := r.do(t, "PUT", "/api/home-assistant", enableHA); code != 200 {
		t.Fatalf("%d %v", code, st)
	}
	c := r.saved(t)
	if pw, err := config.OpenPassword(c.HA.Password); c.HA.Host != "192.168.1.10" || err != nil || pw != "pw" || !c.HA.Enabled {
		t.Fatalf("saved: %+v", c.HA)
	}
	if r.ha.changes() == n {
		t.Fatal("the publisher wasn't told")
	}
	for body, want := range map[string]string{
		`{"interval_s":0}`: "the interval is 1-300 s",
		`{"password":"` + strings.Repeat("p", 128) + `"}`: "the password is at most 127 bytes",
		`{"host":"192.168.1.10:1883"}`:                    "the broker's address is a host name or an IP address, without a port",
	} {
		if code, st := r.do(t, "PUT", "/api/home-assistant", body); code != 400 || st["error"] != want {
			t.Fatalf("%s: %d %v", body, code, st)
		}
	}
	if got := r.saved(t).HA; got != c.HA {
		t.Fatalf("a refusal saved: %+v", got)
	}
}

func TestANewBrokerDropsTheSavedPassword(t *testing.T) {
	r := newUIRig(t)
	put := func(body string) bool {
		t.Helper()
		code, st := r.do(t, "PUT", "/api/home-assistant", body)
		if code != 200 {
			t.Fatalf("%s: %d %v", body, code, st)
		}
		return haOf(st)["password_set"] == true
	}
	if !put(`{"enabled":true,"host":"a.lan","password":"pw"}`) {
		t.Fatal("no password after setting one")
	}
	if put(`{"host":"b.lan"}`) {
		t.Fatal("a new broker kept the old password")
	}
	if !put(`{"host":"b.lan","password":"pw2"}`) {
		t.Fatal("no password after setting one for b")
	}
	if !put(`{"interval_s":10}`) {
		t.Fatal("a new interval dropped the password")
	}
}

func TestSettingsWhileOffAreNotChecked(t *testing.T) {
	r := newUIRig(t)
	if code, st := r.do(t, "PUT", "/api/home-assistant", `{"enabled":false,"port":0}`); code != 200 {
		t.Fatalf("%d %v", code, st)
	}
}

func TestRemoveSwitchesHAOffOnlyWhenItWorked(t *testing.T) {
	r := newUIRig(t)
	r.do(t, "PUT", "/api/home-assistant", enableHA)
	if code, st := r.do(t, "POST", "/api/home-assistant/remove", `{}`); code != 200 || haOf(st)["enabled"] != false {
		t.Fatalf("%d %v", code, st)
	}
	if r.saved(t).HA.Enabled {
		t.Fatal("still enabled after a Remove")
	}
	r.do(t, "PUT", "/api/home-assistant", `{"enabled":true}`)
	r.ha.mu.Lock()
	r.ha.removeErr = errors.New("can't reach 192.168.1.10:1883")
	r.ha.mu.Unlock()
	if code, st := r.do(t, "POST", "/api/home-assistant/remove", `{}`); code != 400 || st["error"] != "can't reach 192.168.1.10:1883" {
		t.Fatalf("%d %v", code, st)
	}
	if !r.saved(t).HA.Enabled {
		t.Fatal("switched off after a failed Remove")
	}
}

func TestSwitchHAOffSavesIt(t *testing.T) {
	r := newUIRig(t)
	r.do(t, "PUT", "/api/home-assistant", enableHA)
	token := r.saved(t).Token
	if err := r.ui.SwitchHAOff(); err != nil {
		t.Fatal(err)
	}
	if c := r.saved(t); c.HA.Enabled || c.Token != token {
		t.Fatalf("saved: %+v", c)
	}
}

func TestAKeyPickedTwiceIsRefused(t *testing.T) {
	r := newUIRig(t)
	before := r.saved(t).Readings
	code, st := r.do(t, "PUT", "/api/readings",
		`[{"key":"k:cpu","id":"cpu_load","label":"CPU load","unit":"%","scale":1},`+
			`{"key":"k:cpu","id":"cpu_x","label":"CPU x","unit":"%","scale":1}]`)
	if code != 400 || st["error"] != "cpu_x: picked twice" {
		t.Fatalf("%d %v", code, st)
	}
	if len(r.saved(t).Readings) != len(before) {
		t.Fatal("a refused list was saved")
	}
}

func TestConcurrentSavesKeepEachOthersChanges(t *testing.T) {
	r := newUIRig(t)
	list := `[{"key":"k:ram","id":"ram_used","label":"RAM used","unit":"MB","scale":1}]`
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Go(func() { r.do(t, "PUT", "/api/readings", list) })
		wg.Go(func() { r.do(t, "PUT", "/api/home-assistant", `{"host":"broker.lan"}`) })
	}
	wg.Wait()
	c := r.saved(t)
	if len(c.Readings) != 1 || c.Readings[0].Key != "k:ram" || c.HA.Host != "broker.lan" {
		t.Fatalf("saved: %d readings, host %q", len(c.Readings), c.HA.Host)
	}
}

func TestTheSectionsProblemShowsWhileOff(t *testing.T) {
	r := newUIRig(t)
	c := r.hub.Config()
	c.HA = config.DefaultHA()
	c.HA.Problem = "x"
	r.hub.SetConfig(c)
	if _, st := r.do(t, "GET", "/api/state", ""); haOf(st)["error"] != "x" {
		t.Fatalf("home_assistant: %v", haOf(st))
	}
}
