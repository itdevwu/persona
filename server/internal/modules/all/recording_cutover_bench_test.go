//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The old meeting-audio acknowledgement cadence is five seconds. The ratio metric prints one operation's share of
// that budget, making legacy and candidate numbers comparable without treating a local benchmark as a latency SLO.
const cutoverFiveSecondRhythm = 5 * time.Second

func reportCutoverRhythm(b *testing.B) {
	b.Helper()
	if b.N == 0 {
		return
	}
	perOp := float64(b.Elapsed().Nanoseconds()) / float64(b.N)
	b.ReportMetric(perOp/float64(cutoverFiveSecondRhythm), "5s_budget_ratio")
}

func BenchmarkRecordingCutoverEntry(b *testing.B) {
	for _, mode := range []string{"legacy", "candidate"} {
		b.Run(mode, func(b *testing.B) {
			now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
			e := openCutoverEngine(b, b.TempDir())
			legacy := writers.New(e.RecordingCore(), nil)
			var docs *docwriter.Service
			if mode == "candidate" {
				docs = newCutoverCandidate(b, e, now)
				putCandidateReplay(b, docs, cutoverUpload(1, now, "benchmark first segment"))
			} else {
				putLegacyReplay(b, legacy, cutoverUpload(1, now, "benchmark first segment"), now)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				u := cutoverUpload(int64(i+2), now, "benchmark first segment", fmt.Sprintf("entry %d", i))
				if mode == "candidate" {
					putCandidateReplay(b, docs, u)
				} else {
					putLegacyReplay(b, legacy, u, now)
				}
			}
			reportCutoverRhythm(b)
		})
	}
}

func BenchmarkRecordingCutoverConfirmation(b *testing.B) {
	for _, mode := range []string{"legacy", "candidate"} {
		b.Run(mode, func(b *testing.B) {
			ctx := context.Background()
			now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
			e := openCutoverEngine(b, b.TempDir())
			legacy := writers.New(e.RecordingCore(), nil)
			line := []recordingwire.LiveSegment{{Start: 0, End: 2, Text: "a confirmed live position"}}
			var docs *docwriter.Service
			if mode == "candidate" {
				docs = newCutoverCandidate(b, e, now)
				putCandidateReplay(b, docs, cutoverUpload(1, now, "benchmark first segment"))
				if _, err := docs.LiveAppend(ctx, cutoverReplayID, 0, []docwriter.LiveSegment{{Start: 0, End: 2, Text: "a confirmed live position"}}); err != nil {
					b.Fatal(err)
				}
			} else {
				putLegacyReplay(b, legacy, cutoverUpload(1, now, "benchmark first segment"), now)
				if _, _, err := legacy.LiveAppend(cutoverReplayID, 0, line); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "candidate" {
					if _, err := docs.LiveAppend(ctx, cutoverReplayID, 0, []docwriter.LiveSegment{{Start: 0, End: 2, Text: "a confirmed live position"}}); err != nil {
						b.Fatal(err)
					}
				} else if _, _, err := legacy.LiveAppend(cutoverReplayID, 0, line); err != nil {
					b.Fatal(err)
				}
			}
			reportCutoverRhythm(b)
		})
	}
}

func BenchmarkRecordingCutoverTranscription(b *testing.B) {
	for _, mode := range []string{"legacy", "candidate"} {
		b.Run(mode, func(b *testing.B) {
			ctx := context.Background()
			now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
			e := openCutoverEngine(b, b.TempDir())
			e.TranscriptionReady = func() bool { return true }
			legacy := writers.New(e.RecordingCore(), nil)
			u := cutoverUpload(1, now, "benchmark transcript one", "benchmark transcript two")
			u.SetTranscription(recordingwire.TranscriptionHub, nil)
			var docs *docwriter.Service
			if mode == "candidate" {
				docs = newCutoverCandidate(b, e, now)
				putCandidateReplay(b, docs, u)
			} else {
				putLegacyReplay(b, legacy, u, now)
			}
			segments := []kbwire.RecordingSegment{
				{Start: 0, End: 4, Text: "benchmark transcript one"},
				{Start: 5, End: 9, Text: "benchmark transcript two"},
			}
			candidateSegments := []docwriter.HubSegment{
				{Start: 0, End: 4, Text: "benchmark transcript one"},
				{Start: 5, End: 9, Text: "benchmark transcript two"},
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "candidate" {
					if _, err := docs.WriteHubTranscriptFinal(ctx, cutoverReplayID, "turn", candidateSegments); err != nil {
						b.Fatal(err)
					}
				} else if _, err := legacy.HubTranscriptPutWithTiming(cutoverReplayID, recordingwire.HubPassFinal, recordingwire.TimingTurn, segments); err != nil {
					b.Fatal(err)
				}
			}
			reportCutoverRhythm(b)
		})
	}
}
