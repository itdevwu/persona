package proto

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/wireids"
)

// A card's tool input names a to-do in todo_id, and in id, ids and todo_ids where the value reads like a to-do's id. Without one the
// rest of the input is as it was, and so is the card's own.
func TestTheTodosACardsInputNames(t *testing.T) {
	for input, want := range map[string]string{
		`{"todo_id":"one","command":"make","at":[{"todo_id":"todo_2"}]}`: "one todo_2",
		`{"ids":["todo_1","todo_2"],"command":"make"}`:                   "todo_1 todo_2",
		`{"id":"todo_1","todo_ids":["todo_3"],"command":"make"}`:         "todo_1 todo_3",
		`{"todo_id":"","id":"mail_1","command":"make"}`:                  "",
		`{"command":"todo_list","path":"todo_1"}`:                        "",
		`{"todo_id":7}`: "",
		`["todo_id"]`:   "",
		`{"todo_id":`:   "",
		``:              "",
	} {
		ix := Interaction{ID: "ix", ToolInput: json.RawMessage(input)}
		read := func(ix Interaction) string {
			var ids []string
			for _, id := range ix.InputTodos() {
				ids = append(ids, id.String())
			}
			slices.Sort(ids)
			return strings.Join(ids, " ")
		}
		if got := read(ix); got != want {
			t.Errorf("%s names %q, want %q", input, got, want)
		}
		all, changed := ix.WithInputTodos(func(wireids.TodoID) bool { return true })
		if changed || string(all.ToolInput) != input {
			t.Errorf("%s, all of them named, reads %s", input, all.ToolInput)
		}
		none, changed := ix.WithInputTodos(func(wireids.TodoID) bool { return false })
		if changed != (want != "") || read(none) != "" || strings.Contains(input, "make") && !strings.Contains(string(none.ToolInput), `"command":"make"`) {
			t.Errorf("%s, none of them named, reads %s", input, none.ToolInput)
		}
		if string(ix.ToolInput) != input {
			t.Errorf("%s: the card's own input is now %s", input, ix.ToolInput)
		}
	}
	long := Interaction{ToolInput: json.RawMessage(`{"id":"todo_1","n":12345678901234567890}`)}
	if got, _ := long.WithInputTodos(func(wireids.TodoID) bool { return false }); string(got.ToolInput) != `{"id":"","n":12345678901234567890}` {
		t.Errorf("a number beside it changed: %s", got.ToolInput)
	}
}
