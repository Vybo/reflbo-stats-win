package icue

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Value reads a sensor's value as iCUE formats it, a number, a space and the unit: "36 °C", "1800.1 MHz",
// "2476 RPM", with a point for the decimals whatever Windows' locale. ok is false for what isn't a finite number,
// and for -1, iCUE's own "no value" ("-1 " is a game's FPS while none runs).
func Value(s string) (v float64, unit string, ok bool) {
	num, unit, _ := strings.Cut(strings.TrimSpace(s), " ")
	unit = strings.TrimSpace(unit)
	v, err := strconv.ParseFloat(num, 64)
	if err != nil || v == -1 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, unit, false
	}
	return v, unit, true
}

// corsair names Corsair's own devices by their USB product id; others show it.
var corsair = map[int]string{0x0C3F: "LINK System Hub"}

// cpuid names the PC's parts iCUE reads through CPUID, by the number it gives each kind: read from their sensors
// in iCUE 5.51 (a motherboard's fans and temperatures, a CPU's load and package, …), not from Corsair.
var cpuid = map[string]string{
	"000001": "Motherboard", "000002": "CPU", "000004": "Memory", "000006": "Memory timings", "000007": "GPU",
	"000009": "Games",
}

// Group names a sensor's device from its id, for the page's groups. iCUE's ids name a Corsair device by its USB
// ids in decimal, "vid<6940>pid<3135>…" (0x1B1C, 0x0C3F), and the PC's parts by Corsair's vendor id in hex and a
// number of iCUE's own, "vid<1b1c>pid<000002>…". Its sensor names alone are ambiguous: a CPU's and a GPU's are
// both "Load".
func Group(id string) string {
	vid, pid := field(id, "vid"), field(id, "pid")
	switch vid {
	case "6940":
		if n, err := strconv.Atoi(pid); err == nil && n >= 0 && n <= 0xFFFF {
			if name, ok := corsair[n]; ok {
				return "iCUE: " + name
			}
			return fmt.Sprintf("iCUE: Corsair device %04X", n)
		}
	case "1b1c":
		if name, ok := cpuid[pid]; ok {
			return "iCUE: " + name
		}
	}
	return "iCUE: other"
}

// field is the text in name<…> in an iCUE id; "" when it has none.
func field(id, name string) string {
	i := strings.Index(id, name+"<")
	if i < 0 {
		return ""
	}
	rest := id[i+len(name)+1:]
	if j := strings.IndexByte(rest, '>'); j >= 0 {
		return rest[:j]
	}
	return ""
}
