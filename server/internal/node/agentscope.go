package node

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ---- each Agent session in a systemd scope of its own (Linux, #18675) ----
//
// On a Linux computer whose node runs as a systemd user service, every Agent a start types into a herdr, herdr-core or
// Orca pane used to live in the cgroup of the unit that runs the pane's shell: herdr's transient unit, a persistent
// herdr unit, or the node's own unit. A kernel OOM kill of one process there (a heavy build or test in one Agent's
// session) made systemd stop that whole unit (OOMPolicy=stop, the default), taking herdr, every sibling Agent and
// possibly the node along.
//
// A start that runs from a start file (typedstart.go) now first moves the pane's shell into a transient scope of its own
// (persona-agent-<id>.scope, under the user's manager), so the Agent and everything it runs are accounted, limited and
// OOM-killed apart from the others. The move asks the user manager directly (busctl, StartTransientUnit with the
// shell's PID) and waits a moment until the kernel shows the shell in the scope, so nothing the Agent starts is left
// behind. Every failure is ignored: the Agent starts as before, in the cgroup it would have had.
//
// PERSONA_AGENT_SCOPE=off turns it off; anything else (or unset) is auto: used when the node finds a reachable systemd
// user manager and busctl. Fish, PowerShell and hosts that type the command itself (no start file) are unchanged.

// agentScopeEnv is the switch: "off" (or 0, false, no) keeps Agents in the pane's cgroup.
const agentScopeEnv = "PERSONA_AGENT_SCOPE"

// agentScopePrefix names the transient scope units of Agent sessions.
const agentScopePrefix = "persona-agent-"

// scopeOOMPolicyVersion is the first systemd whose scope units take OOMPolicy=; older ones refuse the whole request.
const scopeOOMPolicyVersion = 253

// agentScopeSupport is what the node found: whether scopes can be made, and the systemd version (0: unknown). A var
// for tests.
var agentScopeSupport = probeAgentScope

// agentScopeOff: the owner turned agent scopes off.
func agentScopeOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(agentScopeEnv))) {
	case "off", "0", "false", "no", "disabled":
		return true
	}
	return false
}

// agentScopeUnit is the scope unit name for a start: anchor (the session id, when known) for people reading
// `systemctl --user list-units`, and a hash with salt (the start's own) so two starts never share one.
func agentScopeUnit(anchor, salt string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, anchor)
	if len(safe) > 64 {
		safe = safe[:64]
	}
	sum := sha256.Sum256([]byte(anchor + "\x00" + salt))
	if safe == "" {
		return fmt.Sprintf("%s%x.scope", agentScopePrefix, sum[:8])
	}
	return fmt.Sprintf("%s%s-%x.scope", agentScopePrefix, safe, sum[:8])
}

// agentScopeLines is the part of a start file that moves the sourcing shell ($$) into unit before the command runs,
// for a POSIX shell; "" where it does not apply (turned off, no systemd user manager, fish, PowerShell). It never
// fails the start: busctl's errors are dropped, and the wait for the move gives up after about a second.
func agentScopeLines(unit string, shells ...string) string {
	if agentScopeOff() || len(shells) == 0 || powerShellPane(shells...) {
		return ""
	}
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			return ""
		}
	}
	ok, version := agentScopeSupport()
	if !ok {
		return ""
	}
	props := []string{"PIDs au 1 \"$$\"", "CollectMode s inactive-or-failed", "Description s " + shellQuote("Persona Agent session")}
	if version >= scopeOOMPolicyVersion {
		// An OOM kill inside the scope takes only the process the kernel chose, not the Agent around it.
		props = append(props, "OOMPolicy s continue")
	}
	call := "command busctl --user call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager " +
		"StartTransientUnit 'ssa(sv)a(sa(sv))' " + shellQuote(unit) + " fail " + strconv.Itoa(len(props)) + " " +
		strings.Join(props, " ") + " 0 >/dev/null 2>&1"
	wait := "__persona_scope_try=0; while [ \"$__persona_scope_try\" -lt 20 ] && ! command grep -q " + shellQuote(unit) +
		" /proc/$$/cgroup 2>/dev/null; do command sleep 0.05 2>/dev/null || break; __persona_scope_try=$((__persona_scope_try+1)); done; unset __persona_scope_try"
	return call + " && { " + wait + "; }\n"
}
