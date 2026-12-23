//go:build !persona_core_only && !persona_without_briefing

package briefingadapt_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The section stays about 4000 runes: entries from the middle of the day go first, the day's start and its latest
// hours stay.
func TestEveningFactsDayIsBounded(t *testing.T) {
	d := &modapi.BriefDay{Date: "2026-11-11", From: "08:00", To: "22:00"}
	for i := range 200 {
		d.Timeline = append(d.Timeline, modapi.BriefDayEntry{From: fmt.Sprintf("e%03d", i), To: "x", Title: strings.Repeat("长", 50)})
	}
	for i := range 50 {
		d.Actions = append(d.Actions, modapi.BriefDayAction{Who: "Bo", What: fmt.Sprintf("Thing %d", i)})
	}
	d.Parts = []modapi.BriefDayPart{{Part: 1, Made: "21:00", Upto: "20:58", Summary: strings.Repeat("概", 300)}}
	briefingadapt.BoundDayWith(d, prompts.BriefDayRunes)
	if n := prompts.BriefDayRunes(d); n > briefingadapt.DayRunes || n < briefingadapt.DayRunes-200 {
		t.Fatalf("%d runes", n)
	}
	if d.Left == 0 || len(d.Timeline)+d.Left != 200 || d.Timeline[0].From != "e000" || d.Timeline[len(d.Timeline)-1].From != "e199" {
		t.Fatalf("kept %d, left %d: first %s, last %s", len(d.Timeline), d.Left, d.Timeline[0].From, d.Timeline[len(d.Timeline)-1].From)
	}
	if len(d.Actions) != 50 || d.ActionsLeft != 0 {
		t.Fatalf("actions went before the timeline: %d", len(d.Actions))
	}
}

// At its longest, every part of the section is bounded: 30 parts with long summaries, 500 gap reasons each with its
// longest stretches, a long timeline and many to-dos still make at most 4000 runes.
func TestEveningFactsDayBoundsEverything(t *testing.T) {
	d := &modapi.BriefDay{Date: "2026-11-11", From: "11-10 23:58", To: "11-11 23:59", Transcribed: "11-11 23:30"}
	for i := range 500 {
		reason := fmt.Sprintf("reason-%03d-", i)
		g := modapi.BriefDayGap{Reason: reason + strings.Repeat("x", 32-len(reason)), Count: 5 + i%7, Minutes: 10 + i%50, More: true}
		for range briefingadapt.DayRanges {
			g.Ranges = append(g.Ranges, "11-10 23:59–11-11 00:30")
		}
		d.Gaps = append(d.Gaps, g)
	}
	for i := range 30 {
		d.Parts = append(d.Parts, modapi.BriefDayPart{Part: i + 1, Made: "11-12 00:10", Upto: "11-11 23:59", Final: true, Partial: true,
			State: "failed", Summary: strings.Repeat("概", briefingadapt.DaySummary)})
	}
	for i := range 200 {
		d.Timeline = append(d.Timeline, modapi.BriefDayEntry{From: fmt.Sprintf("e%03d", i), To: "11-11 23:59", Title: strings.Repeat("长", briefingadapt.DayTitle)})
	}
	for range 50 {
		d.Actions = append(d.Actions, modapi.BriefDayAction{Who: strings.Repeat("人", 40), What: strings.Repeat("事", briefingadapt.DayWhat)})
	}
	briefingadapt.BoundDayWith(d, prompts.BriefDayRunes)
	if n := prompts.BriefDayRunes(d); n > briefingadapt.DayRunes {
		t.Fatalf("%d runes", n)
	}
	if len(d.Parts) != briefingadapt.DayParts || d.PartsLeft != 25 || d.Parts[0].Part != 1 || d.Parts[len(d.Parts)-1].Part != 30 {
		t.Errorf("parts %d, %d left", len(d.Parts), d.PartsLeft)
	}
	// The reasons with the most time (59 minutes: every 50th from the 49th), in the day's order.
	if len(d.Gaps) != briefingadapt.DayReasons || d.GapReasonsLeft != 494 || !strings.HasPrefix(d.Gaps[0].Reason, "reason-049-") ||
		!strings.HasPrefix(d.Gaps[5].Reason, "reason-299-") {
		t.Errorf("gaps %d listed, %d left: %s … %s", len(d.Gaps), d.GapReasonsLeft, d.Gaps[0].Reason, d.Gaps[len(d.Gaps)-1].Reason)
	}
}
