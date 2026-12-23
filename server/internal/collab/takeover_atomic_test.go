package collab

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// saveLog is a key-value cell that keeps every snapshot saved while recording, and fails the save numbered failAt.
type saveLog struct {
	raw       []byte
	recording bool
	failAt    int
	attempts  int
	saved     [][]byte
}

func (l *saveLog) load() ([]byte, error) { return append([]byte(nil), l.raw...), nil }

func (l *saveLog) save(raw []byte) error {
	if l.recording {
		l.attempts++
		if l.attempts == l.failAt {
			return errors.New("database is away")
		}
		l.saved = append(l.saved, append([]byte(nil), raw...))
	}
	l.raw = append([]byte(nil), raw...)
	return nil
}

// A takeover, a pause and an end are each one durable change (#18605 section 2.1). Whichever save fails, and wherever a
// crash falls, the run is either untouched or fully revoked, and the retry still files the revoked member's late reply.
func TestTakeoverPauseAndEndAreOneDurableChange(t *testing.T) {
	ctx := context.Background()
	type control func(*Engine, collabwire.GroupID, collabwire.GroupRunID) error
	for name, stop := range map[string]control{
		"takeover": func(e *Engine, g collabwire.GroupID, _ collabwire.GroupRunID) error {
			_, _, err := e.Takeover(ctx, g, "owner", "mine now")
			return err
		},
		"pause": func(e *Engine, g collabwire.GroupID, r collabwire.GroupRunID) error {
			_, _, err := e.PauseRun(ctx, g, r, "owner", "hold on")
			return err
		},
		"end": func(e *Engine, g collabwire.GroupID, r collabwire.GroupRunID) error {
			_, _, err := e.EndRun(ctx, g, r, "owner", "enough")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			// failAt walks through every save the control makes; the round in which none fails ends the walk.
			for failAt := 1; ; failAt++ {
				cell := &saveLog{failAt: failAt}
				store, err := NewKVStore(cell.load, cell.save)
				if err != nil {
					t.Fatal(err)
				}
				eng := NewEngine(store)
				groupID := newRelayGroup(t, eng)
				res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: groupID, SenderID: "owner", Text: "@codex implement, then @verifier test"})
				if err != nil || res.Run == nil || res.Run.ActiveTurn == nil {
					t.Fatalf("post: %+v %v", res, err)
				}
				permit := *res.Run.ActiveTurn
				var events []collabwire.CollabEvent
				eng.SubscribeEvents(func(ev collabwire.CollabEvent) { events = append(events, ev) })

				cell.recording = true
				stopErr := stop(eng, groupID, permit.RunID)
				cell.recording = false

				// A process that died right after any of these saves restarts from it.
				for i, raw := range cell.saved {
					reopened, err := NewKVStore(func() ([]byte, error) { return raw, nil }, func([]byte) error { return nil })
					if err != nil {
						t.Fatal(err)
					}
					restarted := NewEngine(reopened)
					if live := takeoverState(t, restarted, groupID, permit); live {
						t.Fatalf("save %d kept an unrevoked run", i+1)
					}
					late, err := restarted.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: permit, Text: "late after a restart"})
					if err != nil || !late.Quarantined {
						t.Fatalf("late reply after restarting from save %d = %+v, %v; want it quarantined", i+1, late, err)
					}
				}
				if stopErr == nil {
					if takeoverState(t, eng, groupID, permit) {
						t.Fatal("the control succeeded without revoking the turn")
					}
					if failAt == 1 {
						t.Fatal("the control saved nothing")
					}
					return
				}

				if !takeoverState(t, eng, groupID, permit) {
					t.Fatalf("save %d failed but the turn was revoked", failAt)
				}
				if len(events) != 0 {
					t.Fatalf("a control that was not saved announced %+v", events)
				}
				if err := stop(eng, groupID, permit.RunID); err != nil {
					t.Fatalf("retry after save %d failed: %v", failAt, err)
				}
				late, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: permit, Text: "@verifier late patch"})
				if err != nil || !late.Quarantined || !late.Message.ReturnedAfterTakeover {
					t.Fatalf("late reply after the retry = %+v, %v; want it filed as returned after takeover", late, err)
				}
				if takeoverState(t, eng, groupID, permit) {
					t.Fatal("the late reply woke the run again")
				}
			}
		})
	}
}

// takeoverState says whether permit's turn is still live, and fails on any state between live and fully revoked.
func takeoverState(t *testing.T, eng *Engine, groupID collabwire.GroupID, permit collabwire.TurnPermit) bool {
	t.Helper()
	ctx := context.Background()
	g, err := eng.GetGroup(ctx, groupID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := eng.GetRun(ctx, permit.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Epoch != run.Epoch {
		t.Fatalf("group epoch %d and run epoch %d disagree", g.Epoch, run.Epoch)
	}
	switch {
	case run.Status == collabwire.GroupRunStatusRunning && g.ActiveRunID == run.ID && g.Epoch == permit.Epoch &&
		run.ActiveTurn != nil && collabwire.PermitMatches(*run.ActiveTurn, permit) && len(run.PendingQueue) == 1:
		return true
	case run.StopReason == collabwire.RunStopReasonOwnerTakeover && g.ActiveRunID == "" && g.Epoch == permit.Epoch+1 &&
		run.ActiveTurn == nil && len(run.PendingQueue) == 0:
		return false
	}
	t.Fatalf("half-revoked: group %+v, run %+v", g, run)
	return false
}
