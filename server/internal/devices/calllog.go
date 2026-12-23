package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub's calls to a node are its hot path (a task's session.start, the apps' reads): until #7509 none of them
// left a line in the log, and a start that failed with "context deadline exceeded" or "rpc: connection closed" could
// not be told apart from a busy node afterwards. The log records the machine, method, duration and result.
// Calls canceled before 2 seconds are skipped. All other failures are logged, with offline calls limited to one
// line per minute per machine and tracked coded refusals to one per minute per machine, method and code. Session
// starts bypass both limits. The next matching line reports how many calls were skipped. Successful calls are
// logged if they took at least 2 seconds, started a session, or hit the one-in-200 sample of other successes.

// Result kinds of a call, as the log line's result= field says them.
const (
	callOK       = "ok"
	callDeadline = "deadline" // the caller's wait ran out (or the node answered with those words)
	callCanceled = "canceled" // the caller stopped waiting
	callClosed   = "closed"   // the connection closed with the call out, or before it could be written
	callOffline  = "offline"  // no connection to the machine to send it on
	callError    = "error"    // the node answered with an error, or the hub refused before sending (an outdated node)
)

// callSlow: a call that worked but took at least this long is logged; a canceled one only after this long (a caller
// giving up on a quick call — a watcher ending — is routine).
const callSlow = 2 * time.Second

// callLogSample: one in this many calls to a machine that worked quickly is logged anyway, so the log shows the
// traffic too.
const callLogSample = 200

// callResult classifies err for the log.
func callResult(err error) string {
	var re *rpc.Error
	switch {
	case err == nil:
		return callOK
	case errors.Is(err, apierr.ErrReconnecting):
		return callClosed
	case errors.Is(err, context.DeadlineExceeded):
		return callDeadline
	case errors.Is(err, context.Canceled):
		return callCanceled
	case errors.Is(err, errOffline):
		return callOffline
	case errors.Is(err, rpc.ErrClosed), errors.Is(err, rpc.ErrSuspended), isTransportError(err):
		return callClosed
	case errors.As(err, &re) && re.Code == "" && re.Message == context.DeadlineExceeded.Error():
		return callDeadline // a hub or connector further on relayed its own wait running out
	case errors.As(err, &re) && re.Code == "" && re.Message == rpc.ErrClosed.Error():
		return callClosed
	}
	return callError
}

// callOfflineEvery: calls to a machine with no connection fail at once, and the hub's own rounds (keep sessions, usage,
// watches) make them all the time while it is away: one line per machine this often, saying how many were not logged.
// A session start is always logged.
const callOfflineEvery = time.Minute

// callRepeatEvery is the interval between logs for the same coded refusal on a machine and method.
const callRepeatEvery = time.Minute

// callRepeatKeys bounds the method and code pairs a machine remembers because the node supplies the codes.
const callRepeatKeys = 64

type callRefusal struct {
	at      time.Time
	skipped int
}

// shouldLogCall skips cancellations under 2 seconds and logs other failures, limiting offline calls to one line
// per minute per machine and tracked coded refusals to one per minute per machine, method and code. Session starts
// bypass both limits. suppressed counts matching failures skipped since their last log line. Successes are logged
// for session starts, calls taking at least 2 seconds, and one in 200 of the remaining calls.
func (m *Machine) shouldLogCall(method, result, code string, took time.Duration, now time.Time) (ok bool, suppressed int) {
	switch result {
	case callOK:
		return took >= callSlow || devicewire.IsSessionStart(method) || m.callCount.Add(1)%callLogSample == 0, 0
	case callCanceled:
		return took >= callSlow, 0
	case callOffline:
		if devicewire.IsSessionStart(method) {
			return true, 0
		}
		m.callLogMu.Lock()
		defer m.callLogMu.Unlock()
		if now.Sub(m.offlineLogged) >= callOfflineEvery {
			n := m.offlineSkipped
			m.offlineLogged, m.offlineSkipped = now, 0
			return true, n
		}
		m.offlineSkipped++
		return false, 0
	case callError:
		if code == "" || devicewire.IsSessionStart(method) || method == "task.workspace.prepare" {
			return true, 0
		}
		m.callLogMu.Lock()
		defer m.callLogMu.Unlock()
		key := method + "\x00" + code
		last, seen := m.refusalLog[key]
		if seen && now.Sub(last.at) < callRepeatEvery {
			last.skipped++
			m.refusalLog[key] = last
			return false, 0
		}
		if m.refusalLog == nil || !seen && len(m.refusalLog) >= callRepeatKeys {
			m.refusalLog = map[string]callRefusal{}
		}
		m.refusalLog[key] = callRefusal{at: now}
		return true, last.skipped
	}
	return true, 0
}

type workspaceCallOutcome struct {
	outcomeCode string
	stage       string
	todoID      string
	opID        string
	workspaceID string
}

func extractWorkspaceCallOutcome(method string, params, out any) workspaceCallOutcome {
	if !strings.HasPrefix(method, "task.workspace.") && method != devicewire.MethodStartBackendSession {
		return workspaceCallOutcome{}
	}
	rawOut := marshalCallJSON(out)
	if len(rawOut) == 0 {
		return workspaceCallOutcome{}
	}
	var resp struct {
		WorkspaceID string `json:"workspace_id"`
		OperationID string `json:"operation_id"`
		Plan        struct {
			Source struct {
				TodoID string `json:"todo_id"`
			} `json:"source"`
		} `json:"plan"`
		Error *struct {
			Code  string `json:"code"`
			Stage string `json:"stage"`
		} `json:"error"`
	}
	if json.Unmarshal(rawOut, &resp) != nil || resp.Error == nil || resp.Error.Code == "" {
		return workspaceCallOutcome{}
	}
	codeToken := safeLogToken(resp.Error.Code, 80)
	if codeToken == "" {
		codeToken = "error"
	}
	outcome := workspaceCallOutcome{
		outcomeCode: "task_workspace_" + codeToken,
		stage:       safeLogToken(resp.Error.Stage, 48),
		todoID:      safeLogToken(resp.Plan.Source.TodoID, 96),
		opID:        safeLogToken(resp.OperationID, 96),
		workspaceID: safeLogToken(resp.WorkspaceID, 96),
	}
	if outcome.todoID == "" || outcome.opID == "" || outcome.workspaceID == "" {
		fillWorkspaceCallCorrelation(method, params, &outcome)
	}
	return outcome
}

func fillWorkspaceCallCorrelation(method string, params any, out *workspaceCallOutcome) {
	rawParams := marshalCallJSON(params)
	if len(rawParams) == 0 {
		return
	}
	if method == devicewire.MethodStartBackendSession {
		var envelope struct {
			BackendWorkspace json.RawMessage `json:"backend_workspace"`
		}
		if json.Unmarshal(rawParams, &envelope) != nil || len(envelope.BackendWorkspace) == 0 {
			return
		}
		rawParams = envelope.BackendWorkspace
	}
	var req struct {
		WorkspaceID string `json:"workspace_id"`
		OperationID string `json:"operation_id"`
		Plan        struct {
			Source struct {
				TodoID string `json:"todo_id"`
			} `json:"source"`
		} `json:"plan"`
	}
	if json.Unmarshal(rawParams, &req) != nil {
		return
	}
	if out.todoID == "" {
		out.todoID = safeLogToken(req.Plan.Source.TodoID, 96)
	}
	if out.opID == "" {
		out.opID = safeLogToken(req.OperationID, 96)
	}
	if out.workspaceID == "" {
		out.workspaceID = safeLogToken(req.WorkspaceID, 96)
	}
}

func marshalCallJSON(v any) []byte {
	switch x := v.(type) {
	case nil:
		return nil
	case *json.RawMessage:
		if x == nil {
			return nil
		}
		return *x
	case json.RawMessage:
		return x
	case []byte:
		return x
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return nil
		}
		return b
	}
}

func safeLogToken(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxLen {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '-' || c == '.' || c == ':'
		if !ok {
			return ""
		}
	}
	return s
}

// logCall writes one line for a finished call: key=value fields, the error last and quoted.
//
//	[m1] rpc call method=session.start result=closed took=1m2.3s via=ssh sent=true tries=1 err="rpc: connection closed"
func (m *Machine) logCall(method string, err error, took time.Duration, tries int) {
	m.logCallWithPayload(method, nil, nil, err, took, tries)
}

func (m *Machine) logCallWithPayload(method string, params, out any, err error, took time.Duration, tries int) {
	result := callResult(err)
	var re *rpc.Error
	var code string
	if errors.As(err, &re) {
		code = re.Code
	}
	var outcome workspaceCallOutcome
	if err == nil {
		outcome = extractWorkspaceCallOutcome(method, params, out)
		if outcome.outcomeCode != "" {
			result = callError
		}
	}
	throttleCode := code
	if throttleCode == "" {
		throttleCode = outcome.outcomeCode
	}
	ok, suppressed := m.shouldLogCall(method, result, throttleCode, took, time.Now())
	if !ok {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] rpc call method=%s result=%s took=%s", m.cfg.ID, method, result, took.Round(time.Millisecond))
	if via := m.transportNow(); via != "" {
		fmt.Fprintf(&b, " via=%s", via) // the connection now: a call cut off by a reconnect shows the new one's
	}
	switch {
	case errors.Is(err, rpc.ErrNotSent), errors.Is(err, apierr.ErrReconnecting), errors.Is(err, rpc.ErrSuspended): // never written
		b.WriteString(" sent=false")
	case errors.Is(err, rpc.ErrDropped), isTransportError(err): // out on the connection when it closed: the node may have done it
		b.WriteString(" sent=true")
	case errors.Is(err, rpc.ErrClosed): // never written
		b.WriteString(" sent=false")
	}
	if result == callOffline && suppressed > 0 {
		fmt.Fprintf(&b, " offline_not_logged=%d", suppressed)
	}
	if tries > 1 {
		fmt.Fprintf(&b, " tries=%d", tries)
	}
	if code != "" {
		fmt.Fprintf(&b, " code=%s", code)
	}
	if outcome.outcomeCode != "" {
		fmt.Fprintf(&b, " outcome_code=%s", outcome.outcomeCode)
		if outcome.stage != "" {
			fmt.Fprintf(&b, " stage=%s", outcome.stage)
		}
		if outcome.todoID != "" {
			fmt.Fprintf(&b, " todo=%s", outcome.todoID)
		}
		if outcome.opID != "" {
			fmt.Fprintf(&b, " op=%s", outcome.opID)
		}
		if outcome.workspaceID != "" {
			fmt.Fprintf(&b, " workspace=%s", outcome.workspaceID)
		}
	}
	if result == callError && suppressed > 0 {
		fmt.Fprintf(&b, " repeats_not_logged=%d", suppressed)
	}
	if took >= callSlow || result == callDeadline {
		// What the connection's writer held then: a slow call behind bulk shows its queue (rpc.LaneStats).
		m.mu.Lock()
		peer := m.peer
		m.mu.Unlock()
		if peer != nil && peer.Framed() {
			fmt.Fprintf(&b, " %s", peer.LaneStats())
		}
	}
	if err != nil {
		fmt.Fprintf(&b, " err=%q", oneLineErr(err))
	}
	m.d.logf("%s", b.String())
}

// logCutOff is the peer's OnClose: the calls a closing connection took with it, which fail with only "connection
// closed" to say.
//
//	[m1] connection over ssh closed with 2 call(s) out: ping, session.start (reason: "node exited")
func (m *Machine) logCutOff(via string, err error, inflight []string) {
	if len(inflight) == 0 {
		return
	}
	why := "closed"
	if err != nil {
		why = oneLineErr(err)
	}
	m.d.logf("[%s] connection over %s closed with %d call(s) out: %s (reason: %q)", m.cfg.ID, via, len(inflight), strings.Join(inflight, ", "), why)
}

// oneLineErr is err's text on one line, at most 300 bytes: an ssh error can carry a banner.
func oneLineErr(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 300 {
		cut := 300
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}
