package main

import (
	"fmt"
	"unicode/utf16"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/source"
)

// maxTooltip is the most UTF-16 units a Windows tray tooltip holds, its terminating NUL aside.
const maxTooltip = 127

// icueState is iCUE's state for the tray: "" unless a picked reading comes from iCUE, so a PC without iCUE never
// mentions it.
func icueState(s source.Sample, picked []config.Reading) source.Status {
	if !source.UsesICUE(picked) {
		return ""
	}
	return s.ICUE.Status
}

// warning: the icon's mark, while HWiNFO, or iCUE when a picked reading needs it, doesn't deliver.
func warning(s source.Sample, icue source.Status) bool {
	return s.Status != source.OK || (icue != "" && icue != source.OK)
}

// tooltip is the tray's: HWiNFO's state, iCUE's unless it is "", the boards, and Home Assistant's state word as it
// is.
func tooltip(status, icue source.Status, boards int, ha string) string {
	s := fmt.Sprintf("reflbo-stats · HWiNFO %s · %d board(s) · HA %s", status, boards, ha)
	if icue != "" {
		s = fmt.Sprintf("reflbo-stats · HWiNFO %s · iCUE %s · %d board(s) · HA %s", status, icue, boards, ha)
	}
	n := 0
	for i, r := range s {
		n += utf16.RuneLen(r)
		if n > maxTooltip {
			return s[:i]
		}
	}
	return s
}
