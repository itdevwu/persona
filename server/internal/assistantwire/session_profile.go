package assistantwire

// SessionProfile selects an explicit assistant conversation profile.
// The empty value preserves the default assistant conversation behavior unchanged.
type SessionProfile string

const (
	SessionProfileDefault SessionProfile = ""
	SessionProfileRouter  SessionProfile = "router"
)

// Valid reports whether p is a known session profile value.
func (p SessionProfile) Valid() bool {
	switch p {
	case SessionProfileDefault, SessionProfileRouter:
		return true
	default:
		return false
	}
}

// IsRouter reports whether p selects an independent router session.
func (p SessionProfile) IsRouter() bool {
	return p == SessionProfileRouter
}

const (
	// SessionProfileParam is the manager-attested session profile field on assistant.send / session.send.
	SessionProfileParam = "session_profile"
	// SystemPromptParam is the manager-attested custom system prompt appendix carried on
	// assistant.send, session.send, assistant.warm, and assistant.model when the target node
	// announces nodeproto.AssistantSystemPrompt.
	SystemPromptParam = "system_prompt"
	// BuiltinToolsParam carries an explicit built-in tool allowlist (empty slice = no built-in tools)
	// for runtimes when launching or resuming an isolated router session.
	BuiltinToolsParam = "builtin_tools"
	// RouterStartOpIDParam and RouterPreassignedSessionParam carry node-attested router start
	// correlation metadata on mcp.call so the manager can durably recover finalID != preassignedID
	// bindings after an outcome-unknown start RPC.
	RouterStartOpIDParam          = "router_start_op_id"
	RouterPreassignedSessionParam = "router_preassigned_session"
	// CodeSystemPromptUnsupported is returned when a router session requires a custom system_prompt
	// on an older node that does not announce nodeproto.AssistantSystemPrompt.
	CodeSystemPromptUnsupported = "system_prompt_unsupported"
	// CodeSystemPromptRuntime is returned when a router session requires a custom system_prompt on
	// a runtime without a separate system-prompt channel.
	CodeSystemPromptRuntime = "system_prompt_runtime"
	// CodeRouterPermissionUnsupported is returned when a router session requests a disallowed
	// permission escalation (such as bypassPermissions).
	CodeRouterPermissionUnsupported = "router_permission_unsupported"
	// CodeRouterRuntimeUnsupported is returned when a router session targets a runtime or external
	// launcher that cannot isolate built-in tools.
	CodeRouterRuntimeUnsupported = "router_runtime_unsupported"
	// MaxSystemPromptBytes caps a router session's optional custom system prompt at 32 KiB.
	MaxSystemPromptBytes = 32 * 1024
)

// SessionProfileConfig is the minimal Core contract surface exposed to UI configuration entrypoints
// (such as AssistantPage.tsx and secondary collapsed panels in web shells) when creating an
// independent router session. Tool allowlists are configured solely through ToolVisibilityRoute
// (/api/v1/assistant/tool-visibility) under role "router" or the session's AgentRef.
type SessionProfileConfig struct {
	Profile      SessionProfile `json:"session_profile,omitempty"`
	SystemPrompt string         `json:"system_prompt,omitempty"`
}
