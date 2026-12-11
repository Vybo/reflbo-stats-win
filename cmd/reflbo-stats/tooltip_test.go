package main

import (
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/source"
)

func TestTheTooltip(t *testing.T) {
	if got := tooltip(source.OK, "", 2, "connected"); got != "reflbo-stats · HWiNFO ok · 2 board(s) · HA connected" {
		t.Fatalf("tooltip %q", got)
	}
	if got := tooltip(source.OK, source.NotRunning, 0, "off"); got != "reflbo-stats · HWiNFO ok · iCUE not running · 0 board(s) · HA off" {
		t.Fatalf("with iCUE: %q", got)
	}
	long := tooltip(source.OK, source.Unsupported, 2, strings.Repeat("é", 200))
	if n := len(utf16.Encode([]rune(long))); n > 127 || !utf8.ValidString(long) {
		t.Fatalf("%d UTF-16 units, valid %v", n, utf8.ValidString(long))
	}
}

func TestICUEReachesTheTrayOnlyForAPickedReadingOfItsOwn(t *testing.T) {
	s := source.Sample{Status: source.OK, ICUE: source.State{Status: source.NotRunning}}
	hwinfoOnly := []config.Reading{{Key: "0xf0000400:0:0x1000000"}}
	withICUE := append(hwinfoOnly, config.Reading{Key: source.ICUEKey("vid<6940>pid<3135>serial<X>senstype<pump>")})
	if ic := icueState(s, hwinfoOnly); ic != "" || warning(s, ic) {
		t.Fatalf("no iCUE reading picked: %q, warning %v", ic, warning(s, ic))
	}
	if ic := icueState(s, withICUE); ic != source.NotRunning || !warning(s, ic) {
		t.Fatalf("an iCUE reading picked: %q, warning %v", ic, warning(s, ic))
	}
	s.ICUE.Status = source.OK
	if ic := icueState(s, withICUE); warning(s, ic) {
		t.Fatal("both ok, and a warning")
	}
	s.Status = source.Stale
	if !warning(s, icueState(s, withICUE)) {
		t.Fatal("HWiNFO stale, and no warning")
	}
}
