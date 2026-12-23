package exttools

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type fakeAccessProvider struct {
	known    map[string]bool
	readOnly map[string]bool
}

func (f *fakeAccessProvider) ToolAccess(name string) (bool, bool) {
	k := f.known[name]
	return k, f.readOnly[name]
}

func TestAccessForAuthorityFirstAndFailClosed(t *testing.T) {
	p := &fakeAccessProvider{known: map[string]bool{"lark_messages": true, "computer_run": true},
		readOnly: map[string]bool{"lark_messages": true}}
	cases := []struct {
		name string
		want proto.ToolAccess
	}{
		{"lark_messages", proto.ToolAccessRead},         // registry authority
		{"computer_run", proto.ToolAccessWrite},         // registry says write
		{"kb_search", proto.ToolAccessRead},             // built-in read table
		{"totally_unknown_tool", proto.ToolAccessWrite}, // fail closed
		{"todo_create", proto.ToolAccessWrite},          // state-changing never read
	}
	for _, tc := range cases {
		if got := AccessFor(tc.name, p); got != tc.want {
			t.Errorf("AccessFor(%s) = %s, want %s", tc.name, got, tc.want)
		}
	}
	// A nil provider still falls back to the built-in table and fails closed.
	if got := AccessFor("kb_get", nil); got != proto.ToolAccessRead {
		t.Fatalf("nil provider kb_get = %s", got)
	}
	if got := AccessFor("mystery", nil); got != proto.ToolAccessWrite {
		t.Fatalf("nil provider mystery = %s", got)
	}
}

func TestCodeModeAllowedProjection(t *testing.T) {
	if CodeModeEnabled(nil) {
		t.Fatal("unset must be off")
	}
	on := true
	if !CodeModeEnabled(&on) {
		t.Fatal("explicit true must be on")
	}
	// Only owner assistant, non-guest, full tool set.
	if !CodeModeAllowed(true, true, false, "") {
		t.Fatal("owner full set should allow")
	}
	for _, tc := range []struct {
		enabled, assistant, guest bool
		toolSet                   string
	}{
		{false, true, false, ""},
		{true, false, false, ""},
		{true, true, true, ""},
		{true, true, false, "supervise"},
		{true, true, false, "desktop"},
	} {
		if CodeModeAllowed(tc.enabled, tc.assistant, tc.guest, tc.toolSet) {
			t.Errorf("must deny %+v", tc)
		}
	}
}

func TestDiscoveryToolsProjectsAccessAndFlag(t *testing.T) {
	out := map[string]any{}
	raw := []proto.Tool{{Name: "kb_search"}, {Name: "todo_create"}}
	p := &fakeAccessProvider{known: map[string]bool{}, readOnly: map[string]bool{}}
	tools, ok, guest := DiscoveryTools(out, raw, p, true, true, false, "")
	if !ok || guest {
		t.Fatalf("ok=%v guest=%v", ok, guest)
	}
	if len(tools) != 2 || tools[0].Access != proto.ToolAccessRead || tools[1].Access != proto.ToolAccessWrite {
		t.Fatalf("access projection wrong: %+v", tools)
	}
	if out[CodeModeWireKey] != true {
		t.Fatalf("code_mode flag = %v", out[CodeModeWireKey])
	}
	// Restricted tool set projects false but still fills access.
	out2 := map[string]any{}
	_, _, _ = DiscoveryTools(out2, raw, p, true, true, false, "supervise")
	if out2[CodeModeWireKey] != false {
		t.Fatal("restricted tool set must not enable code_mode")
	}
}
