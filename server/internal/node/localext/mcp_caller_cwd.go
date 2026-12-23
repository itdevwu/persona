package localext

// CallerRoot is one process record that may own an MCP caller cwd: its
// resolved assistant session key and launch directory. Its fields stay private
// so the library package adds no exported-field record.
type CallerRoot struct {
	session string
	cwd     string
}

// NewCallerRoot records one process's session key and launch directory.
func NewCallerRoot(session, cwd string) CallerRoot { return CallerRoot{session: session, cwd: cwd} }

// CallerRoots collects process PID -> CallerRoot mappings with first-writer
// precedence for external sources and records blocked worker barriers that halt
// outer ancestor walks without attesting any directory.
type CallerRoots struct {
	byPID map[int]CallerRoot
}

// NewCallerRoots constructs an empty CallerRoots table.
func NewCallerRoots() CallerRoots { return CallerRoots{byPID: map[int]CallerRoot{}} }

// Put records a local process root for pid when pid > 0 and session is nonempty.
func (r *CallerRoots) Put(pid int, session, cwd string) {
	if pid <= 0 || session == "" {
		return
	}
	if r.byPID == nil {
		r.byPID = map[int]CallerRoot{}
	}
	r.byPID[pid] = NewCallerRoot(session, cwd)
}

// PutIfAbsent records a caller root for pid only if pid is not already present
// and session is nonempty.
func (r *CallerRoots) PutIfAbsent(pid int, session, cwd string) {
	if pid <= 0 || session == "" {
		return
	}
	if r.byPID == nil {
		r.byPID = map[int]CallerRoot{}
	}
	if _, exists := r.byPID[pid]; !exists {
		r.byPID[pid] = NewCallerRoot(session, cwd)
	}
}

// AddRuntimeWorker records an external runtime assistant worker in the root table.
// Only a worker that passes lineage and session-binding validation receives its
// node-trusted directory from trustedCwd. A tracked worker with valid lineage
// that is unbound, closed, or revoked is recorded as a barrier (empty session
// and cwd) so descendants cannot borrow an outer ancestor's directory. A worker
// with invalid lineage is ignored so spoofed or recycled PIDs cannot poison an
// existing process entry.
func (r *CallerRoots) AddRuntimeWorker(pid int, session string, lineageValid, bound bool, trustedCwd func() string) {
	if pid <= 0 || !lineageValid || session == "" {
		return
	}
	if r.byPID == nil {
		r.byPID = map[int]CallerRoot{}
	}
	if existing, exists := r.byPID[pid]; exists && (!bound || existing.session != "") {
		return
	}
	if bound {
		var cwd string
		if trustedCwd != nil {
			cwd = trustedCwd()
		}
		r.byPID[pid] = NewCallerRoot(session, cwd)
		return
	}
	r.byPID[pid] = CallerRoot{}
}

// Resolve walks pids nearest-first against r and returns the attested launch
// directory for session.
func (r CallerRoots) Resolve(pids []int, session string, canonical func(string) string) string {
	return ResolveCallerCwd(pids, r.byPID, session, canonical)
}

// Session is the process record's assistant session key.
func (r CallerRoot) Session() string { return r.session }

// Cwd is the process record's launch directory.
func (r CallerRoot) Cwd() string { return r.cwd }

// ResolveCallerCwd walks a process lineage from the connecting PID outward and
// returns the launch directory of the first recorded ancestor that belongs to
// the given session. A nested conversation must not borrow its parent's
// directory, so a recorded ancestor of another session (or a blocked barrier
// with an empty session) ends the search with an empty result. The session
// canonicalization is injected by the node root.
func ResolveCallerCwd(pids []int, roots map[int]CallerRoot, session string, canonical func(string) string) string {
	if session == "" {
		return ""
	}
	for _, pid := range pids {
		p, ok := roots[pid]
		if !ok {
			continue
		}
		if p.Session() == "" {
			return ""
		}
		if canonical(p.Session()) == session {
			return p.Cwd()
		}
		return ""
	}
	return ""
}
