package spacework

import (
	"slices"

	"github.com/nwverse/persona/server/internal/identity"
)

// Runs are the runs to-dos keep of some sessions: which to-do each was for, and the computer and the directory it started
// with. The zero Runs has none.
type Runs struct{ of map[string][]run } // by session

type run struct{ todo, machine, dir string }

// Add adds a run of session.
func (r *Runs) Add(session, todo, machine, dir string) {
	if r.of == nil {
		r.of = map[string][]run{}
	}
	r.of[session] = append(r.of[session], run{todo: todo, machine: machine, dir: dir})
}

// Todos are the to-dos session ever had a run for, each once, in order.
func (r Runs) Todos(session string) []string {
	out := make([]string, 0, len(r.of[session]))
	for _, x := range r.of[session] {
		out = append(out, x.todo)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// LeaderDirs are the spaces of the directories session's runs on machine keep (identity.SpaceAt), and whether one keeps a
// directory, in a space or not: what LeaderSpaces goes by.
func (r Runs) LeaderDirs(machine, session string) (spaces []string, kept bool) {
	for _, x := range r.of[session] {
		if x.machine != machine || x.dir == "" {
			continue
		}
		kept = true
		if sp := identity.SpaceAt(x.dir); sp != "" {
			spaces = append(spaces, sp)
		}
	}
	return spaces, kept
}

// Spaces are the spaces of the directories the runs keep, on any computer, by session. A session that keeps one outside every space
// has none, and is there.
func (r Runs) Spaces() map[string][]string {
	out := map[string][]string{}
	for session, runs := range r.of {
		for _, x := range runs {
			if sp := identity.SpaceAt(x.dir); sp != "" {
				out[session] = append(out[session], sp)
			} else if x.dir != "" && out[session] == nil {
				out[session] = []string{}
			}
		}
	}
	return out
}
