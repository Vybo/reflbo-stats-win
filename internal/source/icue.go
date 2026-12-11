package source

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/icue"
)

// ICUEPrefix starts the key of every reading from iCUE (spec §4a): "icue:" and 16 hex digits of SHA-256 over
// iCUE's own sensor id. Its id holds the devices' serial numbers, which need not reach config.json, Home
// Assistant or the page.
const ICUEPrefix = "icue:"

// FromICUE: the key is a reading of iCUE's.
func FromICUE(key string) bool { return strings.HasPrefix(key, ICUEPrefix) }

// UsesICUE: a picked reading comes from iCUE.
func UsesICUE(picked []config.Reading) bool {
	for _, r := range picked {
		if FromICUE(r.Key) {
			return true
		}
	}
	return false
}

// ICUEKey is the key of the reading iCUE names id.
func ICUEKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return ICUEPrefix + hex.EncodeToString(sum[:8])
}

// ICUEReader is iCUE's reader (internal/icue).
type ICUEReader interface {
	Snapshot() icue.Snapshot
}

// WithICUE is a source with iCUE's readings after its own, and iCUE's state beside its status.
type WithICUE struct {
	Base Source
	ICUE ICUEReader
}

func (w WithICUE) Sample() Sample {
	s := w.Base.Sample()
	snap := w.ICUE.Snapshot()
	s.ICUE = State{Status: Status(snap.Status), Detail: snap.Detail}
	items := make([]Item, 0, len(s.Items)+len(snap.Sensors))
	items = append(items, s.Items...)
	for _, sn := range snap.Sensors {
		items = append(items, icueItem(sn, snap.Status == icue.OK))
	}
	s.Items = items
	return s
}

// icueItem is one of iCUE's sensors as the page lists it: its name as the label, its device as the group, the
// value and unit read from iCUE's text; no value while iCUE is stale, as its last ones may be long gone. iCUE
// gives no minimum or maximum.
func icueItem(s icue.Sensor, live bool) Item {
	it := Item{Key: ICUEKey(s.ID), Group: icue.Group(s.ID), Label: s.Name}
	v, unit, ok := icue.Value(s.Value)
	it.Unit, it.Type = unit, icueType(unit)
	if ok && live {
		it.Value = &v
	}
	return it
}

// icueType: the reading's type, from its unit; iCUE's own sensor types are spelt as each device's code has them.
func icueType(unit string) string {
	switch unit {
	case "°C", "°F":
		return "temperature"
	case "RPM":
		return "fan"
	case "V", "mV":
		return "voltage"
	case "%":
		return "usage"
	case "MHz", "GHz":
		return "clock"
	case "W":
		return "power"
	case "A":
		return "current"
	}
	return "other"
}
