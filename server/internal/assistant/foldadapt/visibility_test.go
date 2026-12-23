package foldadapt

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
)

func TestToolVisibilityExpiryAndExactAliasMatching(t *testing.T) {
	legacyMCPName := func(name string) string { return "mcp__" + compat.MCPServer + "__" + name }
	expires := time.Date(2035, 3, 1, 0, 0, 0, 0, time.UTC)
	rule, err := normalizeVisibilityRule(assistantwire.ToolVisibilityRule{
		Denylist: []string{legacyMCPName("persona_settings"), "mcp__persona__ask_persona"}, ExpiresAt: expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	ApplyVisibilityRule(&decision, rule, expires.Add(-time.Nanosecond))
	for _, name := range []string{"persona_settings", compat.SettingsTool, compat.VoiceTool, legacyMCPName("ask_persona")} {
		if decision.Allows(compat.MCPToolIdentity(name)) {
			t.Errorf("denied alias %q was allowed", name)
		}
	}
	for _, name := range []string{"my_" + compat.SettingsTool, "mcp__" + compat.MCPServer + "_extra__persona_settings", "mcp__other__ask_persona", compat.SettingsTool + "_extra"} {
		if !decision.Allows(compat.MCPToolIdentity(name)) {
			t.Errorf("near match %q was denied", name)
		}
	}
	decision = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	ApplyVisibilityRule(&decision, rule, expires)
	if !decision.Allows("persona_settings") {
		t.Fatal("expiry remained restrictive at its boundary")
	}
}

func TestToolVisibilityRouterRoleAllowlistNormalizationAndIntersection(t *testing.T) {
	policy := &assistantwire.ToolVisibilityPolicies{
		Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
			assistantwire.ToolRoleRouter: {Allowlist: []string{"kb_search", "todo_list", "kb_search"}},
		},
	}
	if err := NormalizeVisibility(policy); err != nil {
		t.Fatalf("NormalizeVisibility rejected router role: %v", err)
	}
	now := time.Now()
	if !HasActiveRoleVisibility(policy, now) {
		t.Fatal("expected active role visibility for router")
	}
	decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck}
	ApplyVisibilityRule(&decision, policy.Roles[assistantwire.ToolRoleRouter], now)
	ApplyVisibilityRule(&decision, assistantwire.ToolVisibilityRule{Allowlist: []string{"kb_search"}}, now)
	if !decision.Allows("kb_search") || decision.Allows("todo_list") {
		t.Fatalf("router role + session allowlist intersection failed: %+v", decision)
	}
}

func TestEvaluateVisibilityRouterDefaultsClosedWhileOrdinaryStaysOpen(t *testing.T) {
	now := time.Now()
	emptyPolicy := &assistantwire.ToolVisibilityPolicies{}
	canon := func(m string) string { return m }

	// Ordinary session with no configured policies stays ToolVisibilityOpen (100% unchanged).
	ord := EvaluateVisibility(emptyPolicy, now, "box", "ord-1", false, canon,
		func() (bool, error) { return false, nil },
		func() (assistantwire.ToolVisibilityRole, bool) { return assistantwire.ToolRoleOrdinary, true })
	if ord.Mode != assistantwire.ToolVisibilityOpen || !ord.Allows("todo_create") {
		t.Fatalf("ordinary session without policies changed: %+v", ord)
	}

	// Router session with no configured policies defaults closed to an empty allowlist (zero tools exposed).
	routerClosed := EvaluateVisibility(emptyPolicy, now, "box", "rt-1", false, canon,
		func() (bool, error) { return true, nil },
		func() (assistantwire.ToolVisibilityRole, bool) { return assistantwire.ToolRoleMain, true })
	if routerClosed.Mode != assistantwire.ToolVisibilityCheck || routerClosed.Allowlist == nil || len(routerClosed.Allowlist) != 0 || routerClosed.Allows("todo_list") {
		t.Fatalf("router without allowlist must default closed to empty allowlist, got %+v", routerClosed)
	}

	// Router session with only a denylist (still no allowlist) also stays closed by default.
	denyOnly := &assistantwire.ToolVisibilityPolicies{
		Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
			assistantwire.ToolRoleRouter: {Denylist: []string{"mail_send"}},
		},
	}
	routerDenyOnly := EvaluateVisibility(denyOnly, now, "box", "rt-1", false, canon,
		func() (bool, error) { return true, nil },
		func() (assistantwire.ToolVisibilityRole, bool) { return assistantwire.ToolRoleRouter, true })
	if routerDenyOnly.Allows("todo_list") || routerDenyOnly.Allows("mail_send") {
		t.Fatalf("router with denylist-only policy must stay closed without allowlist: %+v", routerDenyOnly)
	}

	// Router session with an explicit allowlist permits only listed tools, even if resolveRole would return Main.
	allowPolicy := &assistantwire.ToolVisibilityPolicies{
		Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
			assistantwire.ToolRoleMain:   {Allowlist: []string{"mail_send"}},
			assistantwire.ToolRoleRouter: {Allowlist: []string{"todo_list"}},
		},
	}
	routerAllowed := EvaluateVisibility(allowPolicy, now, "box", "rt-1", false, canon,
		func() (bool, error) { return true, nil },
		func() (assistantwire.ToolVisibilityRole, bool) { return assistantwire.ToolRoleMain, true })
	if !routerAllowed.Allows("todo_list") || routerAllowed.Allows("mail_send") {
		t.Fatalf("router role must take precedence over main role: %+v", routerAllowed)
	}
}
