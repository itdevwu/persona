package machinecards_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeploymentErrorBodyKeepsCodesAndUnknownFields(t *testing.T) {
	raw := []byte(`{"error":"当前连接使用临时 node，请先安装常驻 node 服务","code":"node_outdated","retryable":false,"future":{"x":1}}`)
	got := machinecards.LocalizedDeploymentError(i18n.En, raw)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(got, &body); err != nil {
		t.Fatal(err)
	}
	var text string
	_ = json.Unmarshal(body["error"], &text)
	if text != i18n.T(i18n.En, "devices-deploy.node_temporary") || string(body["code"]) != `"node_outdated"` || string(body["retryable"]) != "false" || string(body["future"]) != `{"x":1}` {
		t.Fatalf("changed envelope: %s", got)
	}
	for _, raw := range []string{"not JSON", `{"error":"unknown node failure","code":"node_outdated"}`} {
		if got := string(machinecards.LocalizedDeploymentError(i18n.Ja, []byte(raw))); got != raw {
			t.Fatalf("changed unknown response: %s", got)
		}
	}
}

// The notes nodes write on their engines (Paseo's and Orca's, in the canonical Chinese of node-engine; an older
// node's Orca note is that same text, #17037) reach each app in its language, in the machine list and in a machines
// event; the manager's snapshot keeps the canonical text, and a note the hub has no words for stays as it is.
func TestEngineNotesLocalized(t *testing.T) {
	args := i18n.Args{"reason": "no Node.js found (set PERSONA_NODEJS)"}
	paseo := i18n.T(i18n.Default, "node-engine.paseo_unreachable", args)
	orca := i18n.T(i18n.Default, "node-engine.orca_incompatible")
	other := "a note from a newer node"
	in := []proto.Machine{{ID: "laptop", Engines: []proto.Engine{{ID: "orca", Note: orca},
		{ID: "paseo", Available: true, Note: paseo}, {ID: "tern", Note: other}}}}
	for _, l := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		got := machinecards.LocalizedMachines(l, in)[0].Engines
		if got[1].Note != i18n.T(l, "node-engine.paseo_unreachable", args) ||
			got[0].Note != i18n.T(l, "node-engine.orca_incompatible") || got[2].Note != other {
			t.Fatalf("%s: %+v", l, got)
		}
	}
	if in[0].Engines[1].Note != paseo {
		t.Fatal("the manager's snapshot was changed")
	}

	raw, _ := json.Marshal(map[string]any{"type": "machines", "machines": in})
	var event struct {
		Machines []proto.Machine `json:"machines"`
	}
	if err := json.Unmarshal(machinecards.LocalizedMachineEvent(i18n.En, raw), &event); err != nil {
		t.Fatal(err)
	}
	if got := event.Machines[0].Engines[1].Note; got != i18n.T(i18n.En, "node-engine.paseo_unreachable", args) {
		t.Fatalf("event: %q", got)
	}
}
