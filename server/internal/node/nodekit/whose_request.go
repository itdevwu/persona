package nodekit

import "slices"

// WhoseRequest says whose tools a request for the hub's tools gets: a visitor's (theirs), as session when it is found or
// named to be one of theirs, else the owner's.
//
//   - found are the sessions the processes that make it are found in, the nearest first, and named those it says itself it
//     is of (by a session's id, a Codex thread, a terminal); "" for none.
//   - isTheirs says whether a session is a visitor's, or may be the one a visitor's start under way makes.
//   - here says whether a visitor's session that can run commands, or a start of one, is where the request is from: on its
//     runtime, or on this computer for a process no runtime runs.
//   - owners says whether what the node can verify ties the request to a session it knows as the owner's.
//
// What a request says of itself only ever makes it a visitor's: beside a visitor's session that can run commands, one that
// is not verified to be the owner's is given a visitor's tools. With none there, nothing is asked of the owner's.
func WhoseRequest(found, named []string, isTheirs func(session string) bool, here, owners func() bool) (session string, theirs bool) {
	for _, ids := range [][]string{found, named} {
		if i := slices.IndexFunc(ids, func(id string) bool { return id != "" && isTheirs(id) }); i >= 0 {
			return ids[i], true
		}
	}
	return "", here() && !owners()
}
