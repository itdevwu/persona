package nodekit

import "slices"

// Request is a request for the hub's tools, as the node sees who makes it.
type Request struct {
	// Found are the sessions the processes that make it are found in, the nearest first; "" for one that is in none.
	// Named are those it says itself it is of: by a session's id, a Codex thread, a terminal.
	Found, Named []string
	// Theirs says whether a session is a visitor's, or may be the one a visitor's start under way makes.
	Theirs func(session string) bool
	// Here says whether a visitor's session that can run commands, or a start of one, is where the request is from: on its
	// runtime, or on this computer for a process no runtime runs.
	Here func() bool
	// Owners says whether what the node can verify ties the request to a session it knows as the owner's. Asked only while
	// a visitor's is there.
	Owners func() bool
}

// Whose says whose tools r gets: a visitor's (theirs), as session when it is found or named to be one of theirs, else the
// owner's. What r says of itself only ever makes it a visitor's: beside a visitor's session that can run commands, one
// that is not verified to be the owner's is given a visitor's tools. With none there, nothing is asked of the owner's.
func (r Request) Whose() (session string, theirs bool) {
	for _, ids := range [][]string{r.Found, r.Named} {
		if i := slices.IndexFunc(ids, func(id string) bool { return id != "" && r.Theirs(id) }); i >= 0 {
			return ids[i], true
		}
	}
	return "", r.Here() && !r.Owners()
}
