package kb

import (
	"errors"
	"strings"
	"testing"
)

//persona:layer testkit

func TestProjectAppendWithCreateFalse(t *testing.T) {
	for _, op := range []string{"", "append-1"} {
		e := testEngine(t, nil)
		u := UserUpdate{Create: new(false), OpID: op, Update: Update{Log: "progress"}}
		if _, err := e.ApplyUser(KindProject, "missing", u); !errors.Is(err, ErrNotFound) {
			t.Fatalf("op %q: unknown project returned %v", op, err)
		}
		if _, ok := e.Store.Project("missing"); ok {
			t.Fatal("created unknown project")
		}
		id, err := e.ApplyUser(KindProject, "known", UserUpdate{Update: Update{Name: "known"}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.ApplyUser(KindProject, id, u); err != nil || got != id {
			t.Fatalf("op %q: append %q: %v", op, got, err)
		}
		if op != "" {
			if _, err := e.ApplyUser(KindProject, id, u); err != nil {
				t.Fatal(err)
			}
		}
		if lines := e.Store.Log(id, 10); len(lines) != 1 {
			t.Fatalf("op %q: expected one timeline entry, got %d", op, len(lines))
		}
	}
}

func TestProjectAppendReplaysAfterMerge(t *testing.T) {
	e := testEngine(t, nil)
	for _, id := range []string{"keep", "drop"} {
		if err := e.Store.PutProject(&Project{Slug: id, Name: id, Kind: "short", Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	u := UserUpdate{OpID: "once", Create: new(false), Update: Update{Log: "scheduled result"}}
	if _, err := e.ApplyUser(KindProject, "drop", u); err != nil {
		t.Fatal(err)
	}
	if err := e.MergeProjects("keep", "drop", "test merge"); err != nil {
		t.Fatal(err)
	}
	if id, err := e.ApplyUser(KindProject, "drop", u); err != nil || id != "drop" {
		t.Fatalf("completed replay: %q, %v", id, err)
	}
	// A crash can leave the log on disk before the receipt is complete.
	// The saved target must still win over a fresh lookup of the merged ID.
	path := e.Store.replayPath(u.OpID)
	var receipt opReplayEntry
	if found, err := readRegularJSONStrict(path, &receipt); !found || err != nil {
		t.Fatalf("read receipt: %v, %v", found, err)
	}
	receipt.Completed, receipt.Result = false, ""
	if err := saveOpReplay(path, receipt); err != nil {
		t.Fatal(err)
	}
	if id, err := e.ApplyUser(KindProject, "drop", u); err != nil || id != "drop" {
		t.Fatalf("pending replay: %q, %v", id, err)
	}
	changed := u
	changed.Log = "different"
	if _, err := e.ApplyUser(KindProject, "drop", changed); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("payload conflict: %v", err)
	}
	changed.OpID = "new"
	if _, err := e.ApplyUser(KindProject, "drop", changed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("new operation on a merged project: %v", err)
	}
	if got := strings.Count(strings.Join(e.Store.Log("keep", 20), "\n"), u.Log); got != 1 {
		t.Fatalf("merged timeline has %d copies", got)
	}
}

func TestProjectAppendReservedBeforeMerge(t *testing.T) {
	t.Run("existing project only", func(t *testing.T) { testReservedAppend(t, new(false), false) })
	t.Run("implicit existing target", func(t *testing.T) { testReservedAppend(t, nil, false) })
	t.Run("contradictory binding", func(t *testing.T) { testReservedAppend(t, new(false), true) })
}

func testReservedAppend(t *testing.T, create *bool, corrupt bool) {
	e := testEngine(t, nil)
	for _, slug := range []string{"source", "middle", "target"} {
		if err := e.Store.PutProject(&Project{Slug: slug, Name: slug, Kind: "short", Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	u := UserUpdate{OpID: "interrupted", Create: create, LockLists: new(false), Update: Update{Log: "routine finished", Source: "fixture"}}
	sum, err := replayPayload(KindProject, "source", u)
	if err != nil {
		t.Fatal(err)
	}
	target, err := e.bindReplayProject("source", u)
	if err != nil {
		t.Fatal(err)
	}
	path := e.Store.replayPath(u.OpID)
	if corrupt {
		target.MustExist = false
	}
	receipt := opReplayEntry{Version: opReplayVersion, Payload: sum, ProjectTarget: target}
	if err := e.Store.saveInitialReplay(path, KindProject, "source", "", &receipt); err != nil {
		t.Fatal(err)
	}
	// The process exits before the first append. Both merges precede recovery.
	for _, pair := range [][2]string{{"middle", "source"}, {"target", "middle"}} {
		if err := e.MergeProjects(pair[0], pair[1], "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	reopenReplayStore(t, e)
	if corrupt {
		if _, err := e.ApplyUser(KindProject, "source", u); !errors.Is(err, ErrReplayCorruptReceipt) {
			t.Fatalf("contradictory binding: %v", err)
		}
		if strings.Contains(strings.Join(e.Store.Log("target", 20), "\n"), u.Log) {
			t.Fatal("an invalid receipt wrote to the surviving project")
		}
		return
	}
	for range 2 {
		if id, err := e.ApplyUser(KindProject, "source", u); err != nil || id != "source" {
			t.Fatalf("replay %q: %v", id, err)
		}
	}
	for slug, want := range map[string]int{"source": 0, "middle": 0, "target": 1} {
		if got := strings.Count(strings.Join(e.Store.Log(slug, 20), "\n"), u.Log); got != want {
			t.Errorf("%s got %d appends, want %d", slug, got, want)
		}
	}
}

func TestPendingProjectAppendScope(t *testing.T) {
	u := UserUpdate{OpID: "receipt", Create: new(false), Update: Update{Log: "note"}}
	for _, change := range []func(*UserUpdate){
		func(u *UserUpdate) { u.Create = new(true) },
		func(u *UserUpdate) { u.Goal = "new goal" },
		func(u *UserUpdate) { u.Tags = []string{} },
		func(u *UserUpdate) { u.Chats = []string{"chat"} },
		func(u *UserUpdate) { u.Parent = new("parent") },
	} {
		mixed := u
		change(&mixed)
		if mixed.projectLogOnly() {
			t.Fatalf("mixed update accepted: %+v", mixed)
		}
	}
	e := testEngine(t, nil)
	for _, next := range []string{"", "missing", "../outside", "source"} {
		if err := e.Store.PutProject(&Project{Slug: "source", Name: "old", Status: "merged", MergedInto: next}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Store.liveReplayTarget(&replayProjectTarget{Slug: "source", MustExist: true}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unsafe link %q: %v", next, err)
		}
	}
}
