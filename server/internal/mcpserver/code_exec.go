package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// codeModeAllowed gates local code_exec advertisement and execution in personad mcp.
// The manager already projects code_mode only for owner assistant sessions on the full
// tool set; this local check is defense-in-depth so guest, narrow tool_set, routine
// and readonly-report processes never advertise or execute scripts even against a
// misconfigured or mock node.
func codeModeAllowed(projected, routine, readonlyReports bool) bool {
	return projected && !isGuest() && toolSet() == "" && !routine && !readonlyReports
}

// codeExecSummary is the structured summary telemetry emitted after each local
// code_exec run. It never logs script source or tool payloads.
type codeExecSummary struct {
	ScriptHash  string `json:"script_hash"`
	Calls       int    `json:"calls"`
	Errors      int    `json:"errors"`
	Truncated   bool   `json:"truncated"`
	DurationMS  int64  `json:"duration_ms"`
	OutputBytes int    `json:"output_bytes"`
	OK          bool   `json:"ok"`
}

// recordCodeExecTelemetry is swapped out by tests to assert summary telemetry.
var recordCodeExecTelemetry = defaultCodeExecTelemetry

func defaultCodeExecTelemetry(s codeExecSummary) {
	raw, err := json.Marshal(s)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "persona-mcp code_exec %s\n", raw)
}

func codeExecScriptHash(rawArgs json.RawMessage) string {
	var body struct {
		Code string `json:"code"`
	}
	src := string(rawArgs)
	if json.Unmarshal(rawArgs, &body) == nil && body.Code != "" {
		src = body.Code
	}
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:8])
}

func resolveCodeExecSnapshot(ctx context.Context) (toolSnapshot, error) {
	snap, err := foldSnapshot(ctx)
	if err == nil {
		return snap, nil
	}
	if directory := sotaState(ctx); directory != nil {
		if current := directory.current(); current.CodeMode {
			return current, nil
		}
	}
	return toolSnapshot{}, err
}

func handleCodeExecCall(ctx context.Context, rawArgs json.RawMessage, conversationID string) (map[string]any, *rpcError) {
	routine := codexReadonlyRoutine()
	readonlyReports := toolSet() == assistantwire.ReadonlyReportsToolSet
	if !codeModeAllowed(true, routine, readonlyReports) {
		return toolResult(proto.TextResult("code_exec is not available in this session", true)), nil
	}
	snap, err := resolveCodeExecSnapshot(ctx)
	if err != nil {
		return toolResult(proto.TextResult(codeExecTool+" is unavailable: "+describeDiscoveryError(err).Error(), true)), nil
	}
	if !snap.CodeMode {
		return toolResult(proto.TextResult("code_exec is disabled for this session", true)), nil
	}
	req, err := codemode.ParseRequest(rawArgs)
	if err != nil {
		return nil, &rpcError{Code: -32602, Message: "code_exec: invalid arguments: " + err.Error()}
	}
	caller := codemode.CallerFunc(func(callCtx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
		res, _, callErr := invokeTool(callCtx, toolInvokeParams{
			Name:           compat.MCPToolIdentity(name),
			Arguments:      args,
			ConversationID: conversationID,
		})
		if callErr != nil {
			if errors.Is(callErr, context.DeadlineExceeded) || errors.Is(callErr, context.Canceled) {
				return nil, callErr
			}
			if errors.Is(callErr, nodeclient.ErrNoNode) {
				return nil, codemode.NewCodedError("unavailable", "Persona node is not reachable")
			}
			return nil, codemode.NewCodedError("tool_call_error", "tool call failed")
		}
		if res.IsError {
			code := strings.TrimSpace(res.ErrorKind)
			if code == "" {
				code = "tool_error"
			}
			msg := strings.TrimSpace(extractToolResultText(res))
			if msg == "" {
				msg = "tool call returned an error"
			}
			return nil, codemode.NewCodedError(code, msg)
		}
		return extractToolResultPayload(res), nil
	})
	exec := codemode.NewExecutor(caller, snap.CodeCatalog)
	outcome, err := exec.Execute(ctx, req)
	if err != nil {
		recordCodeExecTelemetry(codeExecSummary{
			ScriptHash: codeExecScriptHash(rawArgs),
			OK:         false,
		})
		return toolResult(proto.TextResult(fmt.Sprintf("code_exec failed: %v", err), true)), nil
	}
	recordCodeExecTelemetry(codeExecSummary{
		ScriptHash:  codeExecScriptHash(rawArgs),
		Calls:       outcome.Calls(),
		Errors:      outcome.FailedCalls(),
		Truncated:   outcome.Truncated(),
		DurationMS:  outcome.DurationMS(),
		OutputBytes: outcome.OutputBytes(),
		OK:          outcome.OK(),
	})
	return toolResult(proto.TextResult(string(outcome.JSON()), !outcome.OK())), nil
}

func extractToolResultText(res proto.ToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if c.Type == "" || c.Type == "text" {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// extractToolResultPayload returns the raw tool output before guardToolResult so JSON
// payloads stay parseable inside the sandbox (codemode enforces its own per-call input
// byte budget before materializing the value into the VM).
func extractToolResultPayload(res proto.ToolResult) json.RawMessage {
	text := extractToolResultText(res)
	if text == "" {
		return nil
	}
	return json.RawMessage(text)
}
