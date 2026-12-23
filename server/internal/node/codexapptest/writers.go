package codexapptest

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

// CheckPartialStopVeto starts with a known alias, then learns it from a partial list alone.
func CheckPartialStopVeto(live proto.Session, publish func([]proto.Session, bool), check func(bool)) {
	withoutAlias := []proto.Session{{SessionID: live.SessionID}}
	publish(withoutAlias, true)
	publish(nil, true)
	check(false)
	publish(withoutAlias, false)
	check(true)
	publish([]proto.Session{live}, true)
	publish(withoutAlias, true)
	check(false)
	publish(nil, false)
	check(true)
}

// WriterStep gives the discovery state at setup (zero) or during a list pass.
// Repeated lock probes on the same pass see the same generation.
type WriterStep func(uint64) (uint64, codexhome.WriterSnapshot)

func CheckWriterLists(t *testing.T, run func(*testing.T, string, WriterStep) (bool, uint64)) {
	snapshot := func(seq uint64, complete bool) codexhome.WriterSnapshot {
		s, _ := codexhome.NewWriterScan(seq).Finish(seq, complete, nil, nil, nil, nil)
		return s
	}
	var pending codexhome.WriterSnapshot
	first, second, third, failed := snapshot(1, true), snapshot(2, true), snapshot(3, true), snapshot(1, false)
	for _, tc := range []struct {
		name       string
		states     []codexhome.WriterSnapshot
		incomplete bool
	}{
		{"stable", []codexhome.WriterSnapshot{first}, false},
		{"replaced", []codexhome.WriterSnapshot{first, second}, false},
		{"twice", []codexhome.WriterSnapshot{first, second, third}, true},
		{"pending", []codexhome.WriterSnapshot{pending}, true},
		{"first completed", []codexhome.WriterSnapshot{pending, first}, false},
		{"failed", []codexhome.WriterSnapshot{failed}, true},
		{"recovered", []codexhome.WriterSnapshot{failed, second}, false},
	} {
		for _, path := range []string{"switch", "pull", "poll"} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				incomplete, passes := run(t, path, func(pass uint64) (uint64, codexhome.WriterSnapshot) {
					i := min(int(pass), len(tc.states)-1)
					scan := i + 1
					if tc.states[0] == pending {
						scan = 1
					}
					return uint64(scan), tc.states[i]
				})
				want, builds := tc.incomplete, min(2, len(tc.states))
				if path == "switch" {
					want, builds = tc.incomplete || len(tc.states) > 1, 1
				}
				if incomplete != want || int(passes) != builds {
					t.Fatalf("incomplete=%v passes=%d, want %v/%d", incomplete, passes, want, builds)
				}
			})
		}
	}
}
