package node

import (
	"net"

	"github.com/nwverse/persona/server/internal/node/localext"
)

// putMCPCallerCwd attests only the launch directory of a process this node owns.
// A session name, unverified runtime row, hook cwd or tool argument cannot supply it.
func (n *Node) putMCPCallerCwd(c net.Conn, params map[string]any, session string) {
	if cwd := n.mcpCallerCwd(c, session); cwd != "" {
		params["caller_cwd"] = cwd
	}
}

func (n *Node) mcpCallerCwd(c net.Conn, session string) string {
	pid, err := peerPID(c)
	if err != nil {
		return ""
	}
	return n.mcpCallerCwdIn(lineage(pid, parentPID), session)
}

func (n *Node) mcpCallerCwdIn(pids []int, session string) string {
	if session == "" {
		return ""
	}
	roots := localext.NewCallerRoots()
	n.mu.Lock()
	add := func(id string, p *assistantProc) {
		if p == nil || p.cmd == nil || p.cmd.Process == nil || !p.attributable() {
			return
		}
		if id == "" {
			id = p.id
		}
		if id == "" && p.cx != nil {
			id = p.cx.key
		}
		roots.Put(p.cmd.Process.Pid, id, p.cwd)
	}
	for id, p := range n.processes.Active() {
		add(id, p)
	}
	for _, p := range n.processes.Keys() {
		add("", p)
	}
	add("", n.spare)
	n.mu.Unlock()
	n.cursor.roots.CollectCallerRoots(n.cursorACPEnabled(), func(pid int, sid, cwd, start string) {
		if start == "" || procStartMarkOf(pid) == start {
			roots.PutIfAbsent(pid, sid, cwd)
		}
	})
	for _, w := range n.runtimes.allAssistantWorkers() {
		lineageOK := runtimeWorkerLineageValid(w, parentPID)
		bound := !w.closed && !w.revoked && lineageOK && n.runtimeWorkerBoundToSession(w.host, w.session)
		roots.AddRuntimeWorker(w.pid, w.session, lineageOK, bound, func() string { return n.recordedRuntimeSessionCwd(w.session) })
	}
	return roots.Resolve(pids, session, func(key string) string {
		return n.canonicalAssistantSession(n.resolveAssistantKey(key))
	})
}
