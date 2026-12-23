package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestorableSandboxRequiresExactFields(t *testing.T) {
	const workspace = `{"type":"workspaceWrite","writableRoots":[],"networkAccess":false,"excludeTmpdirEnvVar":true,"excludeSlashTmp":true}`
	reply := policyReply{Reviewer: "user", ApprovalPolicy: json.RawMessage(`"on-request"`)}
	got := reply.native(json.RawMessage(workspace))
	if got.mode() != proto.ModeDefault || !got.matches(ThreadPermissions{}.target(proto.ModeDefault)) {
		t.Fatal("the restricted fallback must have explicit empty roots, no network and both exclusions")
	}
	for _, tc := range []struct{ name, field, replacement string }{
		{"missing network", `"networkAccess":false,`, ""},
		{"null network", `"networkAccess":false`, `"networkAccess":null`},
		{"wrong case", `"networkAccess"`, `"NetworkAccess"`},
		{"duplicate", `"networkAccess":false`, `"networkAccess":true,"networkAccess":false`},
		{"unknown", `"networkAccess":false`, `"networkAccess":false,"extra":null`},
		{"null roots", `[]`, `null`},
		{"empty root", `[]`, `[""]`},
		{"null root", `[]`, `[null]`},
		{"wrong root type", `[]`, `[1]`},
		{"missing tmpdir exclusion", `"excludeTmpdirEnvVar":true,`, ""},
		{"null tmp exclusion", `"excludeSlashTmp":true`, `"excludeSlashTmp":null`},
		{"string exclusion", `"excludeSlashTmp":true`, `"excludeSlashTmp":"true"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(workspace, tc.field, tc.replacement, 1)
			if mode := reply.native(json.RawMessage(raw)).mode(); mode != "" {
				t.Fatalf("accepted malformed sandbox as %q: %s", mode, raw)
			}
		})
	}
	reply.ApprovalPolicy = json.RawMessage(`"never"`)
	for _, raw := range []string{
		`{"type":"dangerFullAccess","networkAccess":null}`,
		`{"type":"dangerFullAccess","writableRoots":[]}`,
		`{"type":"dangerFullAccess","type":"dangerFullAccess"}`,
	} {
		if mode := reply.native(json.RawMessage(raw)).mode(); mode != "" {
			t.Errorf("accepted ambiguous full access: %s", raw)
		}
	}
}

func TestTurnProjectionCannotChangePermissionEvidence(t *testing.T) {
	original := PolicyFor("auto").Turn("/workspace")
	_, projected := original.ProjectTurn()
	(*projected.WritableRoots)[0] = "/other"
	*projected.NetworkAccess = true
	*projected.ExcludeSlashTmp = true
	*projected.ExcludeTmpdirEnvVar = true
	if !original.matches(PolicyFor("auto").Turn("/workspace")) {
		t.Fatal("editing turn parameters changed the confirmed workspace")
	}
}
