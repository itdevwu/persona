package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/feishu-docs-readonly/internal/docs"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConformance(t *testing.T) {
	a := newApp(docs.NewService(nil))
	exttest.Check(t, manifest, exttest.Serve(t, program(a)))
}

func TestManifestValidAndReadOnly(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	var m struct {
		ID          string `json:"id"`
		Version     string `json:"version"`
		Contributes struct {
			Connectors []struct {
				ID           string   `json:"id"`
				Capabilities []string `json:"capabilities"`
				Unlisted     []string `json:"unlisted"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "feishu-docs-readonly" || m.ID != about.ID || m.Version != about.Version {
		t.Fatalf("unexpected manifest identity: %+v about=%+v", m, about)
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != connectorID ||
		!slices.Equal(m.Contributes.Connectors[0].Capabilities, []string{"status", "tools"}) ||
		!slices.Equal(m.Contributes.Connectors[0].Unlisted, []string{docs.ToolOwnerSpaces, docs.ToolOwnerCheck}) {
		t.Fatalf("unexpected connectors: %+v", m.Contributes.Connectors)
	}
}

func TestConnectorListsReadOnlyToolsAndFailsClosedWithoutScope(t *testing.T) {
	h := exttest.Start(t, manifest, exttest.Serve(t, program(newApp(docs.NewService(nil)))))

	var listed struct {
		Tools []Tool `json:"tools"`
	}
	if err := h.Call("connector.tools.list", map[string]any{"contribution": connectorID}, &listed); err != nil {
		t.Fatalf("tools.list: %v", err)
	}
	if len(listed.Tools) != 5 {
		t.Fatalf("got %d tools, want 5 (3 listed + 2 unlisted owner helpers)", len(listed.Tools))
	}
	want := map[string]bool{
		"feishudocs_list": true, "feishudocs_search": true, "feishudocs_read": true,
		docs.ToolOwnerSpaces: true, docs.ToolOwnerCheck: true,
	}
	for _, tl := range listed.Tools {
		if !want[tl.Name] {
			t.Fatalf("unexpected tool %q", tl.Name)
		}
	}

	// Without caller_scope / caller_scope_policy, tools.call must fail closed.
	for _, tc := range []struct {
		name  string
		scope string
	}{
		{"feishudocs_read", ""},
		{docs.ToolOwnerSpaces, ""},
		{docs.ToolOwnerSpaces, "group:oc_1/omt_1"},
		{docs.ToolOwnerCheck, "group:oc_1/omt_1"},
	} {
		var res map[string]any
		err := h.Call("connector.tools.call", map[string]any{
			"contribution": connectorID,
			"name":         tc.name,
			"caller_scope": tc.scope,
			"args":         map[string]any{"token": "wikcnAnything"},
		}, &res)
		if err == nil || err.Error() == "" {
			t.Fatalf("%s (scope=%q): expected fail-closed error, got (%v, %v)", tc.name, tc.scope, res, err)
		}
	}
}
