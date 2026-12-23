package db

import (
	"errors"
	"testing"
	"time"
)

// A to-do put off to Someday that somebody hands to an Agent leaves Someday with the write that links the Agent (#39661);
// a link nobody asked for, and one that is refused, leave the mark.
func TestLinkTodoAgentHandedOverLeavesSomeday(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	dated, noDate := at.Add(72*time.Hour), SomedayNoDate
	putOff := func(t *testing.T, id string, until *time.Time) {
		t.Helper()
		if _, err := d.SetTodoSomeday(ctx, id, until); err != nil {
			t.Fatal(err)
		}
	}
	want := func(t *testing.T, id, lifecycle, execution string, epoch int64, until *time.Time) {
		t.Helper()
		row, err := d.GetTodo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		got := readTodoState(t, d, id).State
		if got != (TodoStateRecord{Lifecycle: lifecycle, ExecutionState: execution, RunEpoch: epoch}) || !sameMoment(row.SomedayUntil, until) {
			t.Fatalf("%s = %+v, someday %v; want %s, %s, run %d and %v", id, got, row.SomedayUntil, lifecycle, execution, epoch, until)
		}
	}
	type link func(id, session string, runs ...*TodoRun) error
	handOver := link(func(id, session string, runs ...*TodoRun) error {
		_, err := d.LinkTodoAgentHandedOver(ctx, id, "box", session, "", "", "claude", "", "manual", "", at.Add(time.Minute), runs...)
		return err
	})
	plain := link(func(id, session string, runs ...*TodoRun) error {
		_, err := d.LinkTodoAgentWithSource(ctx, id, "box", session, "", "", "claude", "", "manual", "", at.Add(time.Minute), runs...)
		return err
	})
	for name, until := range map[string]*time.Time{"dated": &dated, "undated": &noDate} {
		t.Run(name, func(t *testing.T) {
			id := "hand-" + name
			createTodoState(t, d, id, at)
			putOff(t, id, until)
			if err := handOver(id, id); err != nil {
				t.Fatal(err)
			}
			want(t, id, "open", "running", 1, nil)
			// put off again while its Agent works: linking that one again asks for nothing
			putOff(t, id, until)
			if err := plain(id, id); err != nil {
				t.Fatal(err)
			}
			want(t, id, "someday", "running", 1, until)
			// it runs already, as when its computer's list linked the Agent first
			if err := handOver(id, id); err != nil {
				t.Fatal(err)
			}
			want(t, id, "open", "running", 1, nil)
		})
	}

	t.Run("a link nobody asked for", func(t *testing.T) {
		createTodoState(t, d, "hand-plain", at)
		putOff(t, "hand-plain", &dated)
		if err := plain("hand-plain", "hand-plain"); err != nil {
			t.Fatal(err)
		}
		want(t, "hand-plain", "someday", "running", 1, &dated)
	})

	t.Run("one that is not put off", func(t *testing.T) {
		createTodoState(t, d, "hand-open", at)
		if err := handOver("hand-open", "hand-open"); err != nil {
			t.Fatal(err)
		}
		want(t, "hand-open", "open", "running", 1, nil)
	})

	t.Run("a refused link changes nothing", func(t *testing.T) {
		createTodoState(t, d, "hand-stale", at)
		putOff(t, "hand-stale", &dated)
		if err := handOver("hand-stale", "hand-stale", &TodoRun{RunEpoch: 7}); !errors.Is(err, ErrTodoRunChanged) {
			t.Fatalf("stale hand-over = %v", err)
		}
		want(t, "hand-stale", "someday", "idle", 0, &dated)
		if agents, err := d.ListAllTodoAgents(ctx); err != nil {
			t.Fatal(err)
		} else {
			for _, a := range agents {
				if a.TodoID == "hand-stale" {
					t.Fatalf("a refused hand-over linked %+v", a)
				}
			}
		}
	})
}
