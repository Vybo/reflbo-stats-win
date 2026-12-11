package main

import (
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Vybo/reflbo-stats-win/internal/source"
)

func TestTheTooltip(t *testing.T) {
	if got := tooltip(source.OK, 2, "connected"); got != "reflbo-stats · HWiNFO ok · 2 board(s) · HA connected" {
		t.Fatalf("tooltip %q", got)
	}
	long := tooltip(source.OK, 2, strings.Repeat("é", 200))
	if n := len(utf16.Encode([]rune(long))); n > 127 || !utf8.ValidString(long) {
		t.Fatalf("%d UTF-16 units, valid %v", n, utf8.ValidString(long))
	}
}
