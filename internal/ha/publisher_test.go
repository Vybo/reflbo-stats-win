package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/mqtt/mqtttest"
	"github.com/Vybo/reflbo-stats-win/internal/source"
)

func num(v float64) *float64 { return &v }

// fakeHub is the hub as the publisher sees it.
type fakeHub struct {
	mu       sync.Mutex
	cfg      config.Config
	sample   source.Sample
	rv       uint64
	haMS     int
	offReads int // Config() calls that returned HA off
}

func (h *fakeHub) Config() config.Config {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.cfg.HA.Enabled {
		h.offReads++
	}
	c := h.cfg
	c.Readings = append([]config.Reading{}, h.cfg.Readings...)
	return c
}
func (h *fakeHub) Sample() source.Sample { h.mu.Lock(); defer h.mu.Unlock(); return h.sample }
func (h *fakeHub) Name() string          { return "DESK-PC" }
func (h *fakeHub) Version() string       { return "1.2.0" }
func (h *fakeHub) ReadingsVersion() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rv
}
func (h *fakeHub) SetHAInterval(ms int) { h.mu.Lock(); h.haMS = ms; h.mu.Unlock() }

func (h *fakeHub) interval() int { h.mu.Lock(); defer h.mu.Unlock(); return h.haMS }
func (h *fakeHub) offCount() int { h.mu.Lock(); defer h.mu.Unlock(); return h.offReads }

// edit changes the settings under the hub's lock.
func (h *fakeHub) edit(f func(c *config.Config)) { h.mu.Lock(); f(&h.cfg); h.mu.Unlock() }

func (h *fakeHub) setSample(s source.Sample) { h.mu.Lock(); h.sample = s; h.mu.Unlock() }

func okSample() source.Sample {
	return source.Sample{Status: source.OK, Items: []source.Item{
		{Key: "k:cpu", Label: "Total CPU Usage", Unit: "%", Value: num(12.4)},
		{Key: "k:temp", Label: "CPU", Unit: "°C", Value: num(54.26)},
	}}
}

func newHub(b *mqtttest.Broker) *fakeHub {
	c := config.Default()
	c.Readings = []config.Reading{
		{Key: "k:cpu", ID: "cpu_load", Label: "CPU load", Unit: "%", Scale: 1, Min: num(0), Max: num(100)},
		{Key: "k:temp", ID: "cpu_temp", Label: "CPU", Unit: "°C", Scale: 1, Decimals: 1},
	}
	c.HA = config.HomeAssistant{Enabled: true, Host: "127.0.0.1", Port: b.Port, Username: "reflbo-stats",
		Password: "sealed:pw", Prefix: "homeassistant", IntervalS: 5}
	return &fakeHub{cfg: c, sample: okSample(), rv: 1}
}

type rig struct {
	p        *Publisher
	cancel   context.CancelFunc
	done     chan struct{}
	switched *int
	mu       *sync.Mutex
}

func (r rig) switchOffs() int { r.mu.Lock(); defer r.mu.Unlock(); return *r.switched }

// newPublisher starts a publisher on the hub; edit, when given, changes its options before it starts.
func newPublisher(t *testing.T, hub *fakeHub, edit func(p *Publisher)) rig {
	t.Helper()
	var mu sync.Mutex
	switched := 0
	p := New(Options{
		Hub:      hub,
		DeviceID: "61c11b68",
		Open: func(sealed string) (string, error) {
			plain, ok := strings.CutPrefix(sealed, "sealed:")
			if !ok {
				return "", errors.New("not sealed here")
			}
			return plain, nil
		},
		SwitchOff: func() error { mu.Lock(); switched++; mu.Unlock(); return nil },
	})
	p.collect = 200 * time.Millisecond
	p.birthDelay = func() time.Duration { return 50 * time.Millisecond }
	if edit != nil {
		edit(p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run didn't return")
		}
	})
	return rig{p: p, cancel: cancel, done: done, switched: &switched, mu: &mu}
}

var topics = TopicsFor("homeassistant", "61c11b68")

func connected(t *testing.T, p *Publisher) {
	t.Helper()
	mqtttest.Eventually(t, "connected", func() bool { return p.Status().State == "connected" })
}

func retained(b *mqtttest.Broker, topic, want string) func() bool {
	return func() bool { p, ok := b.Retained(topic); return ok && string(p) == want }
}

// within polls cond every 10 ms for d.
func within(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("not within %v: %s", d, what)
}

// pubsOn are the PUBLISHes on a topic, in order.
func pubsOn(b *mqtttest.Broker, topic string) []mqtttest.Pub {
	var out []mqtttest.Pub
	for _, p := range b.Published() {
		if p.Topic == topic {
			out = append(out, p)
		}
	}
	return out
}

// nextPub waits up to d for a PUBLISH on topic past the first `after` ones that cond accepts, and says when
// it was seen.
func nextPub(t *testing.T, b *mqtttest.Broker, topic string, after int, d time.Duration, what string,
	cond func(mqtttest.Pub) bool) (mqtttest.Pub, time.Time) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		pubs := pubsOn(b, topic)
		for i := after; i < len(pubs); i++ {
			if cond(pubs[i]) {
				return pubs[i], time.Now()
			}
		}
	}
	t.Fatalf("not within %v: %s", d, what)
	return mqtttest.Pub{}, time.Time{}
}

func anyPub(mqtttest.Pub) bool { return true }

func component(t *testing.T, cfg []byte, id string) map[string]any {
	t.Helper()
	var p struct {
		Cmps map[string]map[string]any `json:"cmps"`
	}
	if err := json.Unmarshal(cfg, &p); err != nil {
		t.Fatalf("%s: %v", cfg, err)
	}
	return p.Cmps[id]
}

func TestItConnectsAsSpecified(t *testing.T) {
	b := mqtttest.Start(t)
	newPublisher(t, newHub(b), nil)
	mqtttest.Eventually(t, "a CONNECT", func() bool { return len(b.Connects()) > 0 })
	c := b.Connects()[0]
	if c.ClientID != "reflbostats61c11b68" || c.Username != "reflbo-stats" || c.Password != "pw" || c.KeepAlive != 30 ||
		!c.Clean || c.Will == nil || c.Will.Topic != "reflbo-stats/61c11b68/availability" ||
		string(c.Will.Payload) != "offline" || c.Will.QoS != 1 || !c.Will.Retain {
		t.Fatalf("connect: %+v, will %+v", c, c.Will)
	}
}

func TestAConnectPublishesDiscoveryOnlineHWiNFOAndTheState(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	cfg, _ := b.Retained(topics.Config)
	if got := Components(cfg); !maps.Equal(got, map[string]bool{"k_cpu": true, "k_temp": true, "hwinfo": true}) {
		t.Fatalf("components: %v", got)
	}
	mqtttest.Eventually(t, "online", retained(b, topics.Availability, "online"))
	mqtttest.Eventually(t, "HWiNFO ok", retained(b, topics.HWiNFO, "ok"))
	st, _ := nextPub(t, b, topics.State, 0, 5*time.Second, "a state", anyPub)
	if st.QoS != 0 || st.Retain || string(st.Payload) != `{"cpu_load":12,"cpu_temp":54.3}` {
		t.Fatalf("state: %+v %s", st, st.Payload)
	}
	mqtttest.Eventually(t, "LastSent", func() bool { return r.p.Status().LastSent != nil })
	if s := r.p.Status(); s.State != "connected" || s.Error != "" {
		t.Fatalf("status: %+v", s)
	}
	if hub.interval() != 5000 {
		t.Fatalf("HA interval %d", hub.interval())
	}
}

func TestNothingGoesOutBeforeTheFirstSample(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	hub.setSample(source.Sample{})
	time.AfterFunc(300*time.Millisecond, func() { hub.setSample(okSample()) })
	newPublisher(t, hub, nil)
	mqtttest.Eventually(t, "HWiNFO ok", retained(b, topics.HWiNFO, "ok"))
	nextPub(t, b, topics.State, 0, 5*time.Second, "a state", anyPub)
	firstStatus, firstState := -1, -1
	for i, p := range b.Published() {
		if p.Topic == topics.HWiNFO {
			if len(p.Payload) == 0 {
				t.Fatal("an empty HWiNFO status went out")
			}
			if firstStatus < 0 {
				firstStatus = i
			}
		}
		if p.Topic == topics.State && firstState < 0 {
			firstState = i
		}
	}
	if firstState < firstStatus {
		t.Fatalf("a state (%d) before HWiNFO's status (%d)", firstState, firstStatus)
	}
}

func TestTheStateGoesOutEveryInterval(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	hub.edit(func(c *config.Config) { c.HA.IntervalS = 1 })
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	time.Sleep(3500 * time.Millisecond)
	if n := len(pubsOn(b, topics.State)); n < 3 {
		t.Fatalf("%d states in 3.5 s at 1 s", n)
	}
}

func TestHWiNFOsStatusFollowsWithinASecond(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	mqtttest.Eventually(t, "HWiNFO ok", retained(b, topics.HWiNFO, "ok"))
	stale := okSample()
	stale.Status = source.Stale
	hub.setSample(stale)
	within(t, 1500*time.Millisecond, "stale", retained(b, topics.HWiNFO, "stale"))
	n := len(pubsOn(b, topics.State))
	nextPub(t, b, topics.State, n, 7*time.Second, "a state with nulls", func(p mqtttest.Pub) bool {
		return string(p.Payload) == `{"cpu_load":null,"cpu_temp":null}`
	})
}

func TestHWiNFONotRunningAtTheStart(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	hub.setSample(source.Sample{Status: source.NotRunning, Items: []source.Item{}})
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	mqtttest.Eventually(t, "not running", retained(b, topics.HWiNFO, "not running"))
	st, _ := nextPub(t, b, topics.State, 0, 5*time.Second, "a state", anyPub)
	if string(st.Payload) != `{"cpu_load":null,"cpu_temp":null}` {
		t.Fatalf("state: %s", st.Payload)
	}
	cfg, _ := b.Retained(topics.Config)
	if c := Components(cfg); !c["k_cpu"] || !c["k_temp"] {
		t.Fatalf("components: %v", c)
	}
}

func TestAReadingNoLongerPickedIsStubbed(t *testing.T) {
	b := mqtttest.Start(t)
	b.SetRetained(topics.Config, []byte(`{"cmps":{"old_x":{"p":"sensor","name":"X"},"old_y":{"p":"sensor"},"hwinfo":{"p":"sensor","name":"HWiNFO"}}}`))
	r := newPublisher(t, newHub(b), nil)
	connected(t, r.p)
	cfg, _ := b.Retained(topics.Config)
	if c := component(t, cfg, "old_x"); len(c) != 1 || c["p"] != "sensor" {
		t.Fatalf("old_x: %v", c)
	}
	if c := component(t, cfg, "old_y"); c != nil {
		t.Fatalf("old_y stubbed again: %v", c)
	}
}

func TestNewReadingsResendDiscovery(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	hub.edit(func(c *config.Config) { c.HA.IntervalS = 20 })
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	n := len(pubsOn(b, topics.Config))
	hub.edit(func(c *config.Config) { c.Readings = c.Readings[:1] })
	hub.mu.Lock()
	hub.rv++
	hub.mu.Unlock()
	_, at := nextPub(t, b, topics.Config, n, 1500*time.Millisecond, "a config stubbing k_temp", func(p mqtttest.Pub) bool {
		c := component(t, p.Payload, "k_temp")
		return len(c) == 1 && c["p"] == "sensor"
	})
	states := len(pubsOn(b, topics.State))
	_, stAt := nextPub(t, b, topics.State, states, 3*time.Second, "a state after the new config", anyPub)
	if stAt.Sub(at) > 3*time.Second {
		t.Fatalf("the state came %v after the config", stAt.Sub(at))
	}
	n = len(pubsOn(b, topics.Config))
	hub.mu.Lock()
	hub.rv++
	hub.mu.Unlock()
	nextPub(t, b, topics.Config, n, 1500*time.Millisecond, "a config without k_temp", func(p mqtttest.Pub) bool {
		return component(t, p.Payload, "k_temp") == nil
	})
}

func TestAnIntervalChangeResendsDiscovery(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	time.Sleep(1600 * time.Millisecond) // past the state that follows the first discovery
	n := len(pubsOn(b, topics.Config))
	hub.edit(func(c *config.Config) { c.HA.IntervalS = 20 })
	r.p.Changed()
	_, at := nextPub(t, b, topics.Config, n, 2*time.Second, "a config with expire_after 60", func(p mqtttest.Pub) bool {
		return component(t, p.Payload, "k_cpu")["expire_after"] == float64(60)
	})
	states := len(pubsOn(b, topics.State))
	_, stAt := nextPub(t, b, topics.State, states, 3*time.Second, "a state after the new config", anyPub)
	if stAt.Sub(at) > 3*time.Second {
		t.Fatalf("the state came %v after the config", stAt.Sub(at))
	}
	if hub.interval() != 20000 || len(b.Connects()) != 1 {
		t.Fatalf("interval %d, connects %d", hub.interval(), len(b.Connects()))
	}
}

func TestHAsBirthResendsDiscovery(t *testing.T) {
	b := mqtttest.Start(t)
	r := newPublisher(t, newHub(b), nil)
	connected(t, r.p)
	n := len(pubsOn(b, topics.Config))
	b.Publish("homeassistant/status", []byte("online"), false)
	nextPub(t, b, topics.Config, n, time.Second, "discovery after HA's birth", anyPub)
	n = len(pubsOn(b, topics.Config))
	b.Publish("homeassistant/status", []byte("offline"), false)
	time.Sleep(500 * time.Millisecond)
	if got := len(pubsOn(b, topics.Config)); got != n {
		t.Fatalf("HA's offline brought %d configs", got-n)
	}
}

func TestItsOwnEchoIsIgnored(t *testing.T) {
	b := mqtttest.Start(t)
	r := newPublisher(t, newHub(b), nil)
	connected(t, r.p)
	time.Sleep(time.Second)
	if len(b.Connects()) != 1 || r.switchOffs() != 0 || r.p.Status().State != "connected" {
		t.Fatalf("connects %d, switch-offs %d, status %+v", len(b.Connects()), r.switchOffs(), r.p.Status())
	}
}

func TestSwitchingOffSaysOfflineAndDisconnects(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	hub.edit(func(c *config.Config) { c.HA.Enabled = false })
	r.p.Changed()
	mqtttest.Eventually(t, "offline", retained(b, topics.Availability, "offline"))
	mqtttest.Eventually(t, "a clean disconnect", func() bool { return b.Disconnects() == 1 })
	mqtttest.Eventually(t, "off", func() bool { s := r.p.Status(); return s.State == "off" && s.Error == "" })
	mqtttest.Eventually(t, "HA's interval 0", func() bool { return hub.interval() == 0 })
	time.Sleep(1500 * time.Millisecond)
	if len(b.Connects()) != 1 {
		t.Fatalf("%d connects while off", len(b.Connects()))
	}
}

func TestNewBrokerSettingsReconnect(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	hub.edit(func(c *config.Config) { c.HA.Username = "other" })
	r.p.Changed()
	mqtttest.Eventually(t, "a second CONNECT as other", func() bool {
		c := b.Connects()
		return len(c) == 2 && c[1].Username == "other"
	})
	connected(t, r.p)
	mqtttest.Eventually(t, "online again", retained(b, topics.Availability, "online"))
	offline, online := -1, -1
	for i, p := range b.Published() {
		if p.Topic == topics.Availability && string(p.Payload) == "offline" && offline < 0 {
			offline = i
		}
		if p.Topic == topics.Availability && string(p.Payload) == "online" && offline >= 0 && online < 0 {
			online = i
		}
	}
	if offline < 0 || online < 0 {
		t.Fatalf("offline at %d, online again at %d", offline, online)
	}
}

func TestAnUnopenablePasswordCountsAsNone(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	hub.edit(func(c *config.Config) { c.HA.Password = "another user's" })
	newPublisher(t, hub, nil)
	mqtttest.Eventually(t, "a CONNECT", func() bool { return len(b.Connects()) > 0 })
	if c := b.Connects()[0]; !c.HasUsername || c.HasPassword {
		t.Fatalf("connect: %+v", c)
	}
}

func TestThirtyTwoLongReadings(t *testing.T) {
	b := mqtttest.Start(t)
	hub := newHub(b)
	var labels []string
	hub.edit(func(c *config.Config) {
		c.Readings = nil
		for i := 0; i < 32; i++ {
			label := fmt.Sprintf(`a"b<c&d'e%014d`, i)
			labels = append(labels, label)
			c.Readings = append(c.Readings, config.Reading{Key: fmt.Sprintf("0xf0000400:%d:0x1000000", i),
				ID: fmt.Sprintf("cpu_package_t%d", i), Label: label, Unit: "°C", Scale: 1})
		}
	})
	r := newPublisher(t, hub, nil)
	connected(t, r.p)
	cfg, _ := b.Retained(topics.Config)
	if len(cfg) <= 16384 {
		t.Fatalf("the config is %d bytes", len(cfg))
	}
	var p struct {
		Cmps map[string]map[string]any `json:"cmps"`
	}
	if err := json.Unmarshal(cfg, &p); err != nil || len(p.Cmps) != 33 {
		t.Fatalf("%d components, %v", len(p.Cmps), err)
	}
	for i, label := range labels {
		if got := p.Cmps[ComponentID(fmt.Sprintf("0xf0000400:%d:0x1000000", i))]["name"]; got != label {
			t.Fatalf("reading %d is named %v", i, got)
		}
	}
}
