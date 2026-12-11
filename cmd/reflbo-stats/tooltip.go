package main

import (
	"fmt"
	"unicode/utf16"

	"github.com/Vybo/reflbo-stats-win/internal/source"
)

// maxTooltip is the most UTF-16 units a Windows tray tooltip holds, its terminating NUL aside.
const maxTooltip = 127

// tooltip is the tray's: HWiNFO's state, the boards, and Home Assistant's state word as it is.
func tooltip(status source.Status, boards int, ha string) string {
	s := fmt.Sprintf("reflbo-stats · HWiNFO %s · %d board(s) · HA %s", status, boards, ha)
	n := 0
	for i, r := range s {
		n += utf16.RuneLen(r)
		if n > maxTooltip {
			return s[:i]
		}
	}
	return s
}
