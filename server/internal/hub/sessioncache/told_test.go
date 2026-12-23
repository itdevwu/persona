package sessioncache_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Rows and items as an extension reads them share what they point to with the ones the hub keeps. Those stay as they were.
func TestToldLeavesWhatItIsGivenAsItWas(t *testing.T) {
	const named, unnamed = "todo_00000000000000aa", "todo_00000000000000bb"
	text := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	row := func(id, open, done string) proto.Session {
		s := proto.Session{MachineID: "mb", SessionID: id, Todo: &proto.TodoRef{ID: open, Title: "open"}}
		s.SetCompletedTodo(&proto.TodoRef{ID: done, Title: "done"})
		s.SetCreationID(open)
		s.SetArchiveSource(&proto.ArchiveSource{Kind: proto.ArchiveSourceAssistant, Reason: "finished", TodoID: proto.ArchiveTodoID(done)})
		return s
	}
	rows := []proto.Session{row("s1", named, unnamed), row("s2", unnamed, named), row("s3", named, named)}
	items := []proto.Item{{ID: "i1", Injected: &proto.Injected{Title: "a", TodoID: unnamed}}, {ID: "i2", Injected: &proto.Injected{Title: "b", TodoID: named}}, {ID: "i3"}}
	told := sessioncache.ToldOf([]wireids.TodoID{named})
	keptRows, keptItems := text(rows), text(items)

	if got := text(told.Rows(rows)); strings.Contains(got, unnamed) || strings.Count(got, named) != 8 || strings.Count(got, "finished") != 3 {
		t.Errorf("the rows as read: %s", got)
	}
	got, changed := sessioncache.ToldItems(items, told.Names)
	if read := text(got); !changed || strings.Contains(read, unnamed) || strings.Count(read, named) != 1 {
		t.Errorf("the items as read: %s", read)
	}
	if now := text(rows); now != keptRows {
		t.Errorf("the rows changed:\n%s\n%s", keptRows, now)
	}
	if now := text(items); now != keptItems {
		t.Errorf("the items changed:\n%s\n%s", keptItems, now)
	}
	if none := (sessioncache.Told{}); told.Alike(none, rows) || !told.Alike(sessioncache.ToldOf([]wireids.TodoID{named, "todo_of_no_row"}), rows) || !none.Alike(told, nil) {
		t.Error("whether rows read the same")
	}
	if same := told.Rows(rows[2:]); &same[0] != &rows[2] {
		t.Error("rows that name nothing else were copied")
	}
}
