package proto

import (
	"encoding/json"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Tool is an MCP tool definition.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	// Shell are the words that run a gated command's tool in a shell instead (its command, its skill's script): a
	// runtime refuses them in an assistant conversation's shell, where the gate and its credentials are not
	// (integrations/dsh), and points at the tool.
	Shell []string `json:"shell,omitempty"`
	// DeferLoading: an assistant tool used too rarely to send in full with every request; the manager marks them
	// (assistant/tool_loading.go, by toolfold.Decide). personad mcp leaves Claude Code's alwaysLoad off such a tool,
	// so it waits behind ToolSearch. Absent (an older manager, node or MCP server) is loaded up front, as before.
	DeferLoading bool `json:"defer_loading,omitempty"`
	// PinnedLoading marks an explicit user choice that passed visibility and sensitivity checks.
	PinnedLoading bool `json:"pinned_loading,omitempty"`
	// WorkGuideTool is discoverable on demand in an opted-in Assistant conversation.
	// Older MCP servers ignore it and keep advertising the original tool.
	WorkGuideTool bool `json:"work_guide_tool,omitempty"`
	// Access is the domain-neutral read/write classification projected by the manager
	// from the authoritative extmgr.ToolAccess registry plus the built-in read-only
	// table. Empty (an older manager, node or MCP server) means unknown; callers must
	// keep enforcing the manager's own gates and must not treat empty as read.
	Access ToolAccess `json:"access,omitempty"`
}

// ToolAccess is the closed, domain-neutral read/write classification of a tool. It is
// a named type (not a bare string) so wire ratchets and rolling-upgrade schema checks
// keep it strongly typed. An empty value is "unknown", never implicitly read.
type ToolAccess string

const (
	// ToolAccessRead marks a tool that only reads; it is the allow-list class for
	// read-only code aggregation.
	ToolAccessRead ToolAccess = "read"
	// ToolAccessWrite marks a tool that can change state or reach an external action.
	ToolAccessWrite ToolAccess = "write"
)

// Valid reports whether a is one of the closed ToolAccess values.
func (a ToolAccess) Valid() bool {
	switch a {
	case ToolAccessRead, ToolAccessWrite:
		return true
	default:
		return false
	}
}

// ToolAccessFromClass maps a registry classification (known, readOnly) to the wire
// value. An unknown tool is projected as write (fail closed for aggregation), so a
// classification gap never lets an unclassified tool into a read-only batch.
func ToolAccessFromClass(known, readOnly bool) ToolAccess {
	if known && readOnly {
		return ToolAccessRead
	}
	return ToolAccessWrite
}

// Content is an MCP tool result content block.
type Content struct {
	Type     string `json:"type"` // text | image
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
}

type ToolResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"is_error"`
	// ErrorKind is what kind of failure an error is, for a program to act on (personad tool's exit code), when the
	// hub, the node or the connector knows: one of the ToolError* below; empty is a plain failure, or an older hub's.
	ErrorKind string `json:"error_kind,omitempty"`
	// RetryAfter is how many seconds a rate limit lasts (ErrorKind rate_limited), when it is known.
	RetryAfter int `json:"retry_after,omitempty"`
	// SourceDeviceName and SourceDevicePlatform identify the connected phone that executed the call. The hub fills
	// them from that phone's registration and client hello; older hubs and queued receipts leave them absent.
	SourceDeviceName     string `json:"source_device_name,omitempty"`
	SourceDevicePlatform string `json:"source_device_platform,omitempty"`
	// ToolViews are out-of-band declarative views from a connector read tool rendered inline alongside the turn;
	// stripped before returning tool outputs to model runtimes.
	ToolViews []wire.View `json:"tool_views,omitempty"`
}

// The kinds of a tool's failure (ToolResult.ErrorKind), as personad tool's exit codes have them.
const (
	ToolErrorDeclined    = "declined"     // the user (or connector_gate) did not allow the write
	ToolErrorUnavailable = "unavailable"  // the node, the hub or the connector cannot be reached or is not signed in
	ToolErrorRateLimited = "rate_limited" // the connector waits out a rate limit (RetryAfter seconds)
	// ToolErrorUnanswered: the write's card ended without the user's own answer (it expired, was withdrawn or cleared,
	// someone else answered it): nothing was written, and the user did not decline it.
	ToolErrorUnanswered = "unanswered"
)

func TextResult(text string, isErr bool) ToolResult {
	return ToolResult{Content: []Content{{Type: "text", Text: text}}, IsError: isErr}
}

// ErrorResult is a failure of a known kind (ToolError*), retryAfter seconds for a rate limit (0: not known).
func ErrorResult(kind, text string, retryAfter int) ToolResult {
	res := TextResult(text, true)
	res.ErrorKind, res.RetryAfter = kind, max(retryAfter, 0)
	return res
}
