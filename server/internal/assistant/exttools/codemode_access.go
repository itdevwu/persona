package exttools

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// CodeModeKey is the owner switch for the read-only whole-tool code aggregation
// surface (assistant.code_mode). It is upstream-default-off.
const CodeModeKey = "assistant.code_mode"

// CodeModeWireKey is the discovery reply field carrying the code_mode projection.
const CodeModeWireKey = "code_mode"

// CodeModeEnabled resolves the saved switch: nil (unset) is off, so the feature is
// upstream-default-off; an explicit true is on.
func CodeModeEnabled(saved *bool) bool { return saved != nil && *saved }

// CodeModeAllowed narrows the projection to an owner assistant on the full tool set:
// a guest, a restricted tool_set (supervision/desktop/readonly reports) never gets
// the aggregation surface.
func CodeModeAllowed(enabled, assistant, guest bool, toolSet string) bool {
	return enabled && assistant && !guest && toolSet == ""
}

// builtinReadOnly names manager-built-in tools that are unambiguously read only and
// that extmgr.ToolAccess does not classify (it owns connector/extension and the
// device/cloud/meeting families). A conservative allow-list for read-only aggregation:
// anything not here and not classified read-only by the registry projects write and
// stays out of a read-only batch. State-changing, send/create/update/delete/run/cancel/
// approve and human-wait pseudo-reads are excluded.
var builtinReadOnly = map[string]bool{
	"kb_search": true, "kb_get": true, "kb_list": true, "kb_folder_read": true,
	"kb_folder_search": true, "kb_graph": true, "kb_relations": true,
	"kb_agent_search": true, "kb_agent_read": true, "kb_history_status": true,
	"todo_list": true, "todo_get": true, "todo_decisions": true,
	"todo_repositories_get": true, "todo_workspace": true, "personal_todo_list": true,
	"task_list": true, "task_get": true, "task_gates": true, "task_links": true,
	"task_decisions": true, "task_trace": true,
	"workspace_hierarchy_get": true, "workspace_progress_read": true,
	"workspace_decision_groups": true, "workspace_directions": true,
	"workspace_profiles": true, "workspace_attention_prefs": true,
	"conversations_list": true, "conversation_read": true,
	"agents_list": true, "agent_read": true, "agent_modes": true,
	"a2a_read": true, "a2a_get": true, "a2a_sessions": true,
	"direction_get": true, "direction_name": true, "leader_progress": true,
	"list_agents": true, "search_knowledge": true,
	"inbox_list": true, "inbox_get": true, "inbox_folders": true,
	"mail_search": true, "mail_read": true, "mail_accounts": true,
	"list_followups": true, "meeting_upcoming": true, "meeting_bookings": true,
	"meeting_lines": true, "meeting_artifacts": true, "meeting_read_doc": true,
	"imessage_chats": true, "imessage_read": true, "imessage_search": true,
	"imessage_inbox_things": true,
	"lark_messages":         true, "lark_chats": true, "lark_search": true,
	"larkcli_chats": true, "larkcli_messages": true, "larkcli_search": true,
	"lark_image": true, "list_places": true,
	"repositories_list": true, "repository_get": true,
	"github_read": true, "github_search": true, "github_diff": true,
	"github_checks": true,
	"resource_get":  true, "resource_status": true, "resource_lane": true,
	"subscription_list": true, "subscription_get": true, "subscription_sources": true,
	"subscription_dry_run": true, "connector_inbox_things": true,
	"decision_record": true, "decisions_query": true, "rulebook_read": true,
	"machines_list": true, "cloud_hosts": true, "iphone_status": true,
	"phone_write_queue_list": true, "health_strength": true, "health_intake": true,
	"computer_state": true, "home_terminal_read": true,
	"browser_look": true, "browser_fetch_download": true,
	"model_profiles_list": true, "model_profile_get": true, "model_probe": true,
	"persona_settings": true, "view_get": true, "view_show": true,
	"external_sources_read": true, "watch_source": true, "owner_messages": true,
	"bgjob_status":     true,
	"voice_get_status": true, "voice_kb_get": true, "voice_todo_list": true,
	"voice_answer_card": true, "dispatch_read": true, "space_local_review": true,
}

// accessRegistry is the narrow ToolAccess subset of extmgr.Manager / exttools.Provider.
type accessRegistry interface {
	ToolAccess(name string) (known, readOnly bool)
}

// AccessFor classifies one tool from the authoritative registry first and the
// conservative built-in read table second; unknown/unclassified fail closed to write.
// The production extmgr.Manager.ToolAccess already contains its own panic guard.
func AccessFor(name string, p accessRegistry) proto.ToolAccess {
	if p != nil {
		if known, readOnly := p.ToolAccess(name); known {
			if readOnly {
				return proto.ToolAccessRead
			}
			return proto.ToolAccessWrite
		}
	}
	if builtinReadOnly[name] {
		return proto.ToolAccessRead
	}
	return proto.ToolAccessWrite
}

// ProjectTools fills Access on a copied tool slice from the authoritative registry
// plus the built-in read table.
func ProjectTools(tools []proto.Tool, p accessRegistry) []proto.Tool {
	out := make([]proto.Tool, len(tools))
	copy(out, tools)
	for i := range out {
		out[i].Access = AccessFor(out[i].Name, p)
	}
	return out
}

// DiscoveryTools is the single root wiring seam for the mcp.tools case: it asserts
// the typed tool slice, projects authoritative Access onto every tool, writes the
// projected slice back into out and sets the reply-level code_mode flag. It returns
// the asserted slice, the assertion ok and the effective guest flag.
func DiscoveryTools(out map[string]any, raw any, p accessRegistry, enabled, assistant, guest bool, toolSet string) ([]proto.Tool, bool, bool) {
	tools, ok := raw.([]proto.Tool)
	if ok {
		tools = ProjectTools(tools, p)
		out["tools"] = tools
	}
	out[CodeModeWireKey] = CodeModeAllowed(enabled, assistant, guest, toolSet)
	return tools, ok, guest
}
