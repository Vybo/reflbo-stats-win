package ha

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Vybo/reflbo-stats-win/internal/config"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var desk = Device{ID: "61c11b68", Name: "DESK-PC", Version: "1.2.0"}

var cpuLoad = config.Reading{Key: "demo:cpu:load", ID: "cpu_load", Label: "CPU load", Unit: "%", Scale: 1}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return m
}

func set(ids ...string) map[string]bool {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func cmps(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	c, ok := decode(t, payload)["cmps"].(map[string]any)
	if !ok {
		t.Fatalf("no cmps in %s", payload)
	}
	return c
}

func TestTheUnitTable(t *testing.T) {
	for unit, want := range map[string][2]string{
		"°C": {"°C", "temperature"}, "°F": {"°F", "temperature"},
		"mW": {"mW", "power"}, "W": {"W", "power"}, "kW": {"kW", "power"},
		"mV": {"mV", "voltage"}, "V": {"V", "voltage"}, "mA": {"mA", "current"}, "A": {"A", "current"},
		"Hz": {"Hz", "frequency"}, "kHz": {"kHz", "frequency"}, "MHz": {"MHz", "frequency"}, "GHz": {"GHz", "frequency"},
		"KB": {"kB", "data_size"}, "MB": {"MB", "data_size"}, "GB": {"GB", "data_size"}, "TB": {"TB", "data_size"},
		"KB/s": {"kB/s", "data_rate"}, "MB/s": {"MB/s", "data_rate"}, "GB/s": {"GB/s", "data_rate"},
		"%": {"%", ""}, "RPM": {"RPM", ""}, "x": {"x", ""}, "FPS": {"FPS", ""}, "Yes/No": {"Yes/No", ""}, "": {"", ""},
	} {
		if u, c := UnitAndClass(unit); u != want[0] || c != want[1] {
			t.Fatalf("%q: %q %q, want %q %q", unit, u, c, want[0], want[1])
		}
	}
}

func TestAReadingsComponent(t *testing.T) {
	payload, now := Discovery(desk, TopicsFor("homeassistant", desk.ID), []config.Reading{cpuLoad}, 5, set("old_x"))
	m := decode(t, payload)
	want := decode(t, []byte(`{
	  "dev": {"ids": ["reflbo-stats-61c11b68"], "name": "DESK-PC", "mf": "reflbo", "mdl": "reflbo-stats", "sw": "1.2.0"},
	  "o": {"name": "reflbo-stats", "sw": "1.2.0", "url": "https://github.com/Vybo/reflbo-stats-win"},
	  "qos": 1,
	  "cmps": {"demo_cpu_load": {
	    "p": "sensor", "name": "CPU load", "unique_id": "reflbo-stats-61c11b68-demo:cpu:load",
	    "default_entity_id": "sensor.desk_pc_cpu_load",
	    "state_topic": "reflbo-stats/61c11b68/state",
	    "value_template": "{{ value_json['cpu_load'] }}",
	    "unit_of_measurement": "%", "state_class": "measurement", "suggested_display_precision": 0,
	    "availability": [
	      {"topic": "reflbo-stats/61c11b68/availability"},
	      {"topic": "reflbo-stats/61c11b68/hwinfo", "value_template": "{{ 'online' if value == 'ok' else 'offline' }}"}
	    ],
	    "availability_mode": "all",
	    "expire_after": 30
	  }, "old_x": {"p": "sensor"}}
	}`))
	for _, k := range []string{"dev", "o", "qos"} {
		if !reflect.DeepEqual(m[k], want[k]) {
			t.Fatalf("%s: %v, want %v", k, m[k], want[k])
		}
	}
	got, wantC := m["cmps"].(map[string]any), want["cmps"].(map[string]any)
	for _, k := range []string{"demo_cpu_load", "old_x"} {
		if !reflect.DeepEqual(got[k], wantC[k]) {
			t.Fatalf("%s:\n got %v\nwant %v", k, got[k], wantC[k])
		}
	}
	if !maps.Equal(now, set("demo_cpu_load", "hwinfo")) {
		t.Fatalf("now: %v", now)
	}
	if bytes.Contains(payload, []byte(`\u003c`)) || bytes.Contains(payload, []byte("\n")) {
		t.Fatalf("not compact or HTML-escaped: %s", payload)
	}
}

func TestTheHWiNFOSensor(t *testing.T) {
	payload, _ := Discovery(desk, TopicsFor("homeassistant", desk.ID), []config.Reading{cpuLoad}, 5, nil)
	want := decode(t, []byte(`{
	  "p": "sensor", "name": "HWiNFO", "unique_id": "reflbo-stats-61c11b68-hwinfo",
	  "default_entity_id": "sensor.desk_pc_hwinfo",
	  "state_topic": "reflbo-stats/61c11b68/hwinfo",
	  "device_class": "enum", "options": ["ok", "not running", "shm off", "stale"],
	  "entity_category": "diagnostic",
	  "availability": [{"topic": "reflbo-stats/61c11b68/availability"}]
	}`))
	if got := cmps(t, payload)["hwinfo"]; !reflect.DeepEqual(got, any(want)) {
		t.Fatalf("hwinfo:\n got %v\nwant %v", got, want)
	}
}

func TestAnIDThatStartsWithADigit(t *testing.T) {
	r := config.Reading{Key: "k:12v", ID: "12v", Label: "+12V", Unit: "V", Scale: 1, Decimals: 2}
	payload, _ := Discovery(desk, TopicsFor("homeassistant", desk.ID), []config.Reading{r}, 5, nil)
	c := cmps(t, payload)["k_12v"].(map[string]any)
	if c["value_template"] != "{{ value_json['12v'] }}" || c["device_class"] != "voltage" {
		t.Fatalf("12v: %v", c)
	}
}

func TestStubsComeOnceForWhatIsNoLongerPicked(t *testing.T) {
	a := config.Reading{Key: "a", ID: "a", Label: "A", Scale: 1}
	topics := TopicsFor("homeassistant", desk.ID)
	payload, now := Discovery(desk, topics, []config.Reading{a}, 5, set("a", "b", "hwinfo"))
	if got := cmps(t, payload)["b"]; !reflect.DeepEqual(got, any(map[string]any{"p": "sensor"})) {
		t.Fatalf("b: %v", got)
	}
	if !maps.Equal(now, set("a", "hwinfo")) {
		t.Fatalf("now: %v", now)
	}
	payload, _ = Discovery(desk, topics, []config.Reading{a}, 5, now)
	if _, ok := cmps(t, payload)["b"]; ok {
		t.Fatal("b stubbed twice")
	}
}

func TestKeysBecomeComponentIDsAndAKeyPickedTwiceIsSkipped(t *testing.T) {
	if got := ComponentID("0xf0000400:0:0x1000000"); got != "0xf0000400_0_0x1000000" {
		t.Fatalf("component id: %q", got)
	}
	first := config.Reading{Key: "k:cpu", ID: "first", Label: "First", Scale: 1}
	second := config.Reading{Key: "k:cpu", ID: "second", Label: "Second", Scale: 1}
	payload, now := Discovery(desk, TopicsFor("homeassistant", desk.ID), []config.Reading{first, second}, 5, nil)
	c := cmps(t, payload)
	if len(c) != 2 || len(now) != 2 || c["k_cpu"].(map[string]any)["value_template"] != "{{ value_json['first'] }}" {
		t.Fatalf("cmps: %v", c)
	}
}

// An iCUE reading's availability is the app's alone: HWiNFO not running mustn't make it unavailable (spec §4a).
func TestAnICUEReadingDoesntFollowHWiNFO(t *testing.T) {
	coolant := config.Reading{Key: "icue:0123456789abcdef", ID: "coolant", Label: "Coolant", Unit: "°C", Scale: 1}
	topics := TopicsFor("homeassistant", desk.ID)
	payload, _ := Discovery(desk, topics, []config.Reading{cpuLoad, coolant}, 5, nil)
	c := cmps(t, payload)
	want := []any{map[string]any{"topic": topics.Availability}}
	if got := c["icue_0123456789abcdef"].(map[string]any)["availability"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("iCUE's availability: %v", got)
	}
	if got := c["demo_cpu_load"].(map[string]any)["availability"].([]any); len(got) != 2 {
		t.Fatalf("HWiNFO's availability: %v", got)
	}
}

func TestExpireAfter(t *testing.T) {
	for interval, want := range map[int]float64{1: 30, 5: 30, 10: 30, 11: 33, 300: 900} {
		payload, _ := Discovery(desk, TopicsFor("homeassistant", desk.ID), []config.Reading{cpuLoad}, interval, nil)
		if got := cmps(t, payload)["demo_cpu_load"].(map[string]any)["expire_after"]; got != want {
			t.Fatalf("interval %d: expire_after %v, want %v", interval, got, want)
		}
	}
}

func TestADeviceWithoutAName(t *testing.T) {
	payload, _ := Discovery(Device{ID: "61c11b68", Version: "1.2.0"}, TopicsFor("homeassistant", "61c11b68"),
		[]config.Reading{cpuLoad}, 5, nil)
	m := decode(t, payload)
	if m["dev"].(map[string]any)["name"] != "PC" ||
		m["cmps"].(map[string]any)["demo_cpu_load"].(map[string]any)["default_entity_id"] != "sensor.pc_cpu_load" {
		t.Fatalf("unnamed: %s", payload)
	}
}

func TestComponentsOfARetainedConfig(t *testing.T) {
	cfg := []byte(`{"dev":{},"cmps":{"a":{"p":"sensor","name":"A"},"b":{"p":"sensor"},"hwinfo":{"p":"sensor","name":"HWiNFO"}}}`)
	if got := Components(cfg); !maps.Equal(got, set("a", "hwinfo")) {
		t.Fatalf("components: %v", got)
	}
	if got := Components([]byte("not json")); got == nil || len(got) != 0 {
		t.Fatalf("not json: %v", got)
	}
}

func demoReadings() []config.Reading {
	r := func(key, id, label, unit string, scale float64, decimals int) config.Reading {
		return config.Reading{Key: key, ID: id, Label: label, Unit: unit, Scale: scale, Decimals: decimals}
	}
	return []config.Reading{
		r("demo:cpu:load", "cpu_load", "CPU load", "%", 1, 0),
		r("demo:cpu:temp", "cpu_temp", "CPU temp", "°C", 1, 1),
		r("demo:cpu:power", "cpu_power", "CPU power", "W", 1, 1),
		r("demo:cpu:clock", "cpu_clock", "CPU clock", "MHz", 1, 0),
		r("demo:gpu:load", "gpu_load", "GPU load", "%", 1, 0),
		r("demo:gpu:temp", "gpu_temp", "GPU temp", "°C", 1, 1),
		r("demo:gpu:vram", "gpu_vram", "VRAM", "GB", 1.0/1024, 1),
		r("demo:mem:used", "ram_used", "RAM used", "GB", 1.0/1024, 1),
		r("demo:mem:load", "ram_load", "RAM load", "%", 1, 0),
		r("demo:net:down", "net_down", "Download", "KB/s", 1, 0),
		r("demo:disk:act", "disk_act", "Disk", "%", 1, 0),
		r("demo:fan:cpu", "cpu_fan", "CPU fan", "RPM", 1, 0),
	}
}

func TestTheDemosDiscoveryMatchesItsGolden(t *testing.T) {
	payload, _ := Discovery(desk, TopicsFor("homeassistant", desk.ID), demoReadings(), 5, nil)
	var out bytes.Buffer
	if err := json.Indent(&out, payload, "", "  "); err != nil {
		t.Fatal(err)
	}
	out.WriteByte('\n')
	golden := filepath.Join("testdata", "discovery_demo.json")
	if *update {
		if err := os.WriteFile(golden, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("the demo's discovery differs from %s (go test -update rewrites it):\n%s", golden, out.Bytes())
	}
}
