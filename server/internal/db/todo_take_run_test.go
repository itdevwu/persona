package db

import (
	"errors"
	"testing"
	"time"
)

// A started plan that takes over a to-do put off to Someday takes it out of Someday with the write that queues its
// start (#39648); a later start of the same task leaves alone a mark put on since.
func TestTakeTodoRunLeavesSomeday(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	dated, noDate := at.Add(72*time.Hour), SomedayNoDate
	state := func(id string) TodoStateRecord { return readTodoState(t, d, id).State }
	mark := func(id string) *time.Time {
		t.Helper()
		row, err := d.GetTodo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.SomedayUntil
	}
	for name, until := range map[string]*time.Time{"dated": &dated, "undated": &noDate} {
		t.Run(name, func(t *testing.T) {
			id := "take-" + name
			createTodoState(t, d, id, at)
			if _, err := d.SetTodoSomeday(ctx, id, until); err != nil {
				t.Fatal(err)
			}
			before, err := d.GetTodo(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			row, run, err := d.TakeTodoRun(ctx, id, false, nil)
			if err != nil || row == nil || row.SomedayUntil != nil || run.RunEpoch != 1 {
				t.Fatalf("take = %+v, %+v, %v", row, run, err)
			}
			want := TodoStateRecord{Lifecycle: "open", ExecutionState: "queued", RunEpoch: 1}
			if got := state(id); got != want || mark(id) != nil {
				t.Fatalf("taken over = %+v, mark %v; want %+v and none", got, mark(id), want)
			}
			if after, err := d.GetTodo(ctx, id); err != nil || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("leaving Someday read as an edit: %v, %v", after, err)
			}

			// put off again while the start waits: the start, when its turn comes, is not a new takeover
			if _, err := d.SetTodoSomeday(ctx, id, until); err != nil {
				t.Fatal(err)
			}
			if again, err := d.QueueTodoRun(ctx, id, false, &run); err != nil || again != run {
				t.Fatalf("queued start = %+v, %v", again, err)
			}
			if got := state(id); got.Lifecycle != "someday" || got.ExecutionState != "queued" || !sameMoment(mark(id), until) {
				t.Fatalf("a later start took the mark: %+v, %v", got, mark(id))
			}

			// a start that then fails ends as any other: open and failed
			if _, err := d.FailTodo(ctx, id, "Launch failed", at.Add(time.Minute), &run); err != nil {
				t.Fatal(err)
			}
			if got := state(id); got.Lifecycle != "open" || got.ExecutionState != "start_failed" {
				t.Fatalf("failed start = %+v", got)
			}
		})
	}

	t.Run("a start already queued", func(t *testing.T) {
		createTodoState(t, d, "take-queued", at)
		first, err := d.QueueTodoRun(ctx, "take-queued", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetTodoSomeday(ctx, "take-queued", &dated); err != nil {
			t.Fatal(err)
		}
		if _, run, err := d.TakeTodoRun(ctx, "take-queued", true, nil); err != nil || run != first {
			t.Fatalf("take = %+v, %v; want the queued run %+v", run, err, first)
		}
		if got := state("take-queued"); got.Lifecycle != "open" || got.ExecutionState != "queued" || mark("take-queued") != nil {
			t.Fatalf("state = %+v, mark %v", got, mark("take-queued"))
		}
	})

	t.Run("nothing changes when the run cannot be queued", func(t *testing.T) {
		createTodoState(t, d, "take-stale", at)
		if _, err := d.SetTodoSomeday(ctx, "take-stale", &dated); err != nil {
			t.Fatal(err)
		}
		was := state("take-stale")
		if _, _, err := d.TakeTodoRun(ctx, "take-stale", false, &TodoRun{RunEpoch: 7}); !errors.Is(err, ErrTodoRunChanged) {
			t.Fatalf("stale take = %v", err)
		}
		if got := state("take-stale"); got != was || !sameMoment(mark("take-stale"), &dated) {
			t.Fatalf("a refused take left %+v, mark %v", got, mark("take-stale"))
		}
	})
}
