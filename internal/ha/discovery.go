// Package ha publishes the picked readings to Home Assistant through an MQTT broker, by MQTT discovery
// (spec §6a): the discovery config, the device id, and the Publisher that keeps the session.
package ha

import (
	"bytes"
	"encoding/json"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/source"
)

const RepoURL = "https://github.com/Vybo/reflbo-stats-win"

// Device is the PC as HA lists it. ID is DeviceID(); Name the computer name, "PC" when it is "".
type Device struct{ ID, Name, Version string }

// Topics are the device's topics (spec §6a.3).
type Topics struct{ Config, Availability, HWiNFO, State string }

func TopicsFor(prefix, deviceID string) Topics {
	base := "reflbo-stats/" + deviceID + "/"
	return Topics{
		Config:       prefix + "/device/reflbo-stats-" + deviceID + "/config",
		Availability: base + "availability",
		HWiNFO:       base + "hwinfo",
		State:        base + "state",
	}
}

// hwinfoID is the HWiNFO sensor's component id.
const hwinfoID = "hwinfo"

// HWiNFOStates are the HWiNFO sensor's options, as source.Status says them.
var HWiNFOStates = []string{"ok", "not running", "shm off", "stale"}

// ComponentID is a HWiNFO key as a component id: every byte outside [A-Za-z0-9_-] becomes _.
func ComponentID(key string) string {
	b := []byte(key)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			b[i] = '_'
		}
	}
	return string(b)
}

// units is spec §6a.2's table: the boards' unit, HA's spelling of it, and its device class.
var units = map[string][2]string{
	"°C": {"°C", "temperature"}, "°F": {"°F", "temperature"},
	"mW": {"mW", "power"}, "W": {"W", "power"}, "kW": {"kW", "power"},
	"mV": {"mV", "voltage"}, "V": {"V", "voltage"},
	"mA": {"mA", "current"}, "A": {"A", "current"},
	"Hz": {"Hz", "frequency"}, "kHz": {"kHz", "frequency"}, "MHz": {"MHz", "frequency"}, "GHz": {"GHz", "frequency"},
	"KB": {"kB", "data_size"}, "MB": {"MB", "data_size"}, "GB": {"GB", "data_size"}, "TB": {"TB", "data_size"},
	"KB/s": {"kB/s", "data_rate"}, "MB/s": {"MB/s", "data_rate"}, "GB/s": {"GB/s", "data_rate"},
}

// UnitAndClass gives HA's unit and device class for a reading's unit; any unit outside the table goes as it is,
// without a class, since HA refuses a unit its class doesn't list.
func UnitAndClass(unit string) (haUnit, class string) {
	if u, ok := units[unit]; ok {
		return u[0], u[1]
	}
	return unit, ""
}

type device struct {
	IDs          []string `json:"ids"`
	Name         string   `json:"name"`
	Manufacturer string   `json:"mf"`
	Model        string   `json:"mdl"`
	Software     string   `json:"sw"`
}

type origin struct {
	Name     string `json:"name"`
	Software string `json:"sw"`
	URL      string `json:"url"`
}

type availability struct {
	Topic         string `json:"topic"`
	ValueTemplate string `json:"value_template,omitempty"`
}

type sensor struct {
	Platform         string         `json:"p"`
	Name             string         `json:"name"`
	UniqueID         string         `json:"unique_id"`
	DefaultEntityID  string         `json:"default_entity_id"`
	StateTopic       string         `json:"state_topic"`
	ValueTemplate    string         `json:"value_template"`
	Unit             string         `json:"unit_of_measurement,omitempty"`
	DeviceClass      string         `json:"device_class,omitempty"`
	StateClass       string         `json:"state_class"`
	Precision        int            `json:"suggested_display_precision"`
	Availability     []availability `json:"availability"`
	AvailabilityMode string         `json:"availability_mode"`
	ExpireAfter      int            `json:"expire_after"`
}

type hwinfoSensor struct {
	Platform        string         `json:"p"`
	Name            string         `json:"name"`
	UniqueID        string         `json:"unique_id"`
	DefaultEntityID string         `json:"default_entity_id"`
	StateTopic      string         `json:"state_topic"`
	DeviceClass     string         `json:"device_class"`
	Options         []string       `json:"options"`
	EntityCategory  string         `json:"entity_category"`
	Availability    []availability `json:"availability"`
}

type stub struct {
	Platform string `json:"p"`
}

type payload struct {
	Device     device         `json:"dev"`
	Origin     origin         `json:"o"`
	QoS        int            `json:"qos"`
	Components map[string]any `json:"cmps"`
}

// Discovery is the device's discovery config (spec §6a.2). before holds the component ids HA has as entities
// now; now holds those this payload carries as entities. Each id in before but not in now gets a stub
// {"p":"sensor"}, which removes its entity. A reading whose component id is already taken is skipped.
func Discovery(d Device, t Topics, picked []config.Reading, intervalS int, before map[string]bool) ([]byte, map[string]bool) {
	name := d.Name
	if name == "" {
		name = "PC"
	}
	entityBase := config.Slug(name)
	if entityBase == "" {
		entityBase = "pc"
	}
	uid := "reflbo-stats-" + d.ID
	both := []availability{
		{Topic: t.Availability},
		{Topic: t.HWiNFO, ValueTemplate: "{{ 'online' if value == 'ok' else 'offline' }}"},
	}
	appOnly := []availability{{Topic: t.Availability}} // iCUE's readings don't follow HWiNFO (spec §4a)
	cmps := map[string]any{
		hwinfoID: hwinfoSensor{
			Platform: "sensor", Name: "HWiNFO", UniqueID: uid + "-hwinfo",
			DefaultEntityID: "sensor." + entityBase + "_hwinfo", StateTopic: t.HWiNFO,
			DeviceClass: "enum", Options: HWiNFOStates, EntityCategory: "diagnostic",
			Availability: []availability{{Topic: t.Availability}},
		},
	}
	now := map[string]bool{hwinfoID: true}
	for _, r := range picked {
		id := ComponentID(r.Key)
		if now[id] {
			continue
		}
		label := r.Label
		if label == "" {
			label = r.ID
		}
		unit, class := UnitAndClass(r.Unit)
		avail := both
		if source.FromICUE(r.Key) {
			avail = appOnly
		}
		cmps[id] = sensor{
			Platform: "sensor", Name: label, UniqueID: uid + "-" + r.Key,
			DefaultEntityID: "sensor." + entityBase + "_" + r.ID, StateTopic: t.State,
			ValueTemplate: "{{ value_json['" + r.ID + "'] }}", Unit: unit, DeviceClass: class,
			StateClass: "measurement", Precision: r.Decimals, Availability: avail, AvailabilityMode: "all",
			ExpireAfter: max(30, 3*intervalS),
		}
		now[id] = true
	}
	for id := range before {
		if !now[id] {
			cmps[id] = stub{Platform: "sensor"}
		}
	}
	p := payload{
		Device: device{IDs: []string{uid}, Name: name, Manufacturer: "reflbo", Model: "reflbo-stats", Software: d.Version},
		Origin: origin{Name: "reflbo-stats", Software: d.Version, URL: RepoURL},
		QoS:    1, Components: cmps,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		panic(err) // only strings, ints and slices of them: it can't fail
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), now
}

// Components are the component ids a config carries as entities, stubs left out; none for one that isn't JSON.
func Components(cfg []byte) map[string]bool {
	out := map[string]bool{}
	var p struct {
		Components map[string]map[string]json.RawMessage `json:"cmps"`
	}
	if json.Unmarshal(cfg, &p) != nil {
		return out
	}
	for id, c := range p.Components {
		if len(c) > 1 || (len(c) == 1 && c["p"] == nil) {
			out[id] = true
		}
	}
	return out
}
