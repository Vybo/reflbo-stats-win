package source

import (
	"strings"
	"testing"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/icue"
)

type fakeBase struct{ s Sample }

func (f fakeBase) Sample() Sample { return f.s }

type fakeICUE struct{ snap icue.Snapshot }

func (f *fakeICUE) Snapshot() icue.Snapshot { return f.snap }

// iCUE's id shapes, with made-up serials.
const (
	coolantID = "vid<6940>pid<3135>serial<HUB00000000000000000000000000001>senstype<temperature>sensindex<0>sensorSN<COOLER000000000000000000001>"
	pumpID    = "vid<6940>pid<3135>serial<HUB00000000000000000000000000001>senstype<pump>sensindex<0>sensorSN<COOLER000000000000000000001>"
	fpsID     = "vid<1b1c>pid<000009>serial<0>index<0>senstype<FPS>sensindex<0>"
)

func hwinfoSample(status Status) Sample {
	return Sample{Status: status, Items: []Item{{Key: "0xf0000400:0:0x7000000", Group: "CPU [#0]", Label: "Total CPU Usage",
		Unit: "%", Type: "usage", Value: ptr(23)}}}
}

func ptr(v float64) *float64 { return &v }

func TestICUEsReadingsComeAfterHWiNFOsWithKeysOfTheirOwn(t *testing.T) {
	ic := &fakeICUE{icue.Snapshot{Status: icue.OK, Sensors: []icue.Sensor{
		{ID: coolantID, Name: "iCUE LINK H150i RGB: Coolant Temp", Value: "33 °C"},
		{ID: pumpID, Name: "iCUE LINK H150i RGB: Pump", Value: "2482 RPM"},
		{ID: fpsID, Name: "FPS", Value: "-1 "},
	}}}
	s := WithICUE{Base: fakeBase{hwinfoSample(OK)}, ICUE: ic}.Sample()
	if s.Status != OK || s.ICUE != (State{Status: OK}) || len(s.Items) != 4 || s.Items[0].Key != "0xf0000400:0:0x7000000" {
		t.Fatalf("sample %+v", s)
	}
	coolant, pump, fps := s.Items[1], s.Items[2], s.Items[3]
	if coolant.Key != ICUEKey(coolantID) || coolant.Group != "iCUE: LINK System Hub" ||
		coolant.Label != "iCUE LINK H150i RGB: Coolant Temp" || coolant.Unit != "°C" || coolant.Type != "temperature" ||
		*coolant.Value != 33 || coolant.Min != nil || coolant.Max != nil {
		t.Fatalf("coolant %+v", coolant)
	}
	if pump.Type != "fan" || *pump.Value != 2482 || pump.Key == coolant.Key {
		t.Fatalf("pump %+v", pump)
	}
	if fps.Value != nil || fps.Group != "iCUE: Games" {
		t.Fatalf("fps %+v", fps)
	}
	for _, it := range s.Items[1:] {
		if !FromICUE(it.Key) || len(it.Key) != len(ICUEPrefix)+16 || strings.Contains(it.Key, "COOLER") {
			t.Fatalf("key %q", it.Key)
		}
	}
	if ICUEKey(coolantID) != ICUEKey(coolantID) {
		t.Fatal("a key that changes")
	}
}

func TestEachReadingFollowsItsOwnSource(t *testing.T) {
	ic := &fakeICUE{icue.Snapshot{Status: icue.OK, Sensors: []icue.Sensor{{ID: coolantID, Name: "Coolant", Value: "33 °C"}}}}
	picked := []config.Reading{
		{Key: "0xf0000400:0:0x7000000", ID: "cpu_load", Scale: 1},
		{Key: ICUEKey(coolantID), ID: "coolant", Scale: 1},
	}
	values := func(hwinfo Status) map[string]*float64 {
		return Values(picked, WithICUE{Base: fakeBase{hwinfoSample(hwinfo)}, ICUE: ic}.Sample())
	}
	if v := values(OK); v["cpu_load"] == nil || *v["cpu_load"] != 23 || v["coolant"] == nil || *v["coolant"] != 33 {
		t.Fatalf("both ok: %v", v)
	}
	if v := values(NotRunning); v["cpu_load"] != nil || v["coolant"] == nil {
		t.Fatalf("HWiNFO not running: %v", v)
	}
	ic.snap.Status = icue.Stale // the sensors stay listed, without values
	if v := values(OK); v["cpu_load"] == nil || v["coolant"] != nil {
		t.Fatalf("iCUE stale: %v", v)
	}
	if s := (WithICUE{Base: fakeBase{hwinfoSample(OK)}, ICUE: ic}).Sample(); len(s.Items) != 2 || s.Items[1].Value != nil ||
		s.Items[1].Unit != "°C" {
		t.Fatalf("iCUE stale, its items: %+v", s.Items)
	}
	if !UsesICUE(picked) || UsesICUE(picked[:1]) {
		t.Fatal("UsesICUE")
	}
}

func TestWithoutICUEItsReadingsAreNull(t *testing.T) {
	s := hwinfoSample(OK) // the demo, or anything not wrapped: iCUE's status is ""
	picked := []config.Reading{{Key: ICUEKey(coolantID), ID: "coolant", Scale: 1}}
	if v := Values(picked, s); v["coolant"] != nil || s.Delivers(ICUEKey(coolantID)) {
		t.Fatalf("%v", v)
	}
}
