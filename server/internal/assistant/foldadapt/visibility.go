package foldadapt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DecodeVisibilityRequest decodes, checks single-object framing, and normalizes a tool_visibility PUT body.
func DecodeVisibilityRequest(r io.Reader) (*assistantwire.ToolVisibilityPolicies, bool, error) {
	var in struct {
		ToolVisibility *assistantwire.ToolVisibilityPolicies `json:"tool_visibility"`
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, false, err
	}
	if in.ToolVisibility == nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, true, nil
	}
	if err := NormalizeVisibility(in.ToolVisibility); err != nil {
		return nil, false, err
	}
	return in.ToolVisibility, false, nil
}

func normalizeVisibilityRule(rule assistantwire.ToolVisibilityRule) (assistantwire.ToolVisibilityRule, error) {
	normalize := func(names []string) ([]string, error) {
		if names == nil {
			return nil, nil
		}
		out := make([]string, 0, len(names))
		for _, name := range names {
			if name == "" || strings.ContainsFunc(name, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
			}) {
				return nil, fmt.Errorf("invalid MCP tool name %q", name)
			}
			out = append(out, compat.MCPToolIdentity(name))
		}
		slices.Sort(out)
		return slices.Compact(out), nil
	}
	var err error
	rule.Allowlist, err = normalize(rule.Allowlist)
	if err != nil {
		return rule, err
	}
	rule.Denylist, err = normalize(rule.Denylist)
	return rule, err
}

// NormalizeVisibility validates and canonicalizes persisted owner tool visibility policies.
func NormalizeVisibility(p *assistantwire.ToolVisibilityPolicies) error {
	for role, rule := range p.Roles {
		if !role.Valid() {
			return fmt.Errorf("unknown conversation role %q", role)
		}
		normalized, err := normalizeVisibilityRule(rule)
		if err != nil {
			return err
		}
		p.Roles[role] = normalized
	}
	seen := make(map[wireids.AgentRef]bool, len(p.Sessions))
	for i := range p.Sessions {
		entry := &p.Sessions[i]
		if entry.Machine == "" || entry.Session == "" ||
			strings.TrimSpace(entry.Machine.String()) != entry.Machine.String() ||
			strings.TrimSpace(entry.Session.String()) != entry.Session.String() {
			return errors.New("a session policy must name its machine and session")
		}
		if seen[entry.AgentRef] {
			return errors.New("duplicate MCP tool visibility session")
		}
		seen[entry.AgentRef] = true
		rule, err := normalizeVisibilityRule(entry.ToolVisibilityRule)
		if err != nil {
			return err
		}
		entry.ToolVisibilityRule = rule
	}
	return nil
}

// FilterVisible applies the owner visibility decision and, for the read-only
// reporting tool set, limits the catalog to the allowlisted reporting tools.
func FilterVisible(tools []proto.Tool, toolSet string, visibility assistantwire.ToolVisibilityDecision) []proto.Tool {
	if toolSet == assistantwire.ReadonlyReportsToolSet {
		tools = assistantwire.ReadonlyReportTools(tools, compat.MCPToolIdentity)
	}
	return visibility.Filter(tools, compat.MCPToolIdentity)
}

// HasActiveRoleVisibility reports whether a role currently restricts its tool set.
func HasActiveRoleVisibility(policy *assistantwire.ToolVisibilityPolicies, now time.Time) bool {
	for _, rule := range policy.Roles {
		if ActiveVisibilityRule(rule, now) {
			return true
		}
	}
	return false
}

// ActiveVisibilityRule reports whether a rule filters tools at now.
func ActiveVisibilityRule(rule assistantwire.ToolVisibilityRule, now time.Time) bool {
	return (rule.Allowlist != nil || len(rule.Denylist) > 0) && (rule.ExpiresAt.IsZero() || now.Before(rule.ExpiresAt))
}

// ApplyVisibilityRule intersects active allowlists. All applicable allowlists must agree. Any matching denylist entry wins, including across scopes.
func ApplyVisibilityRule(d *assistantwire.ToolVisibilityDecision, rule assistantwire.ToolVisibilityRule, now time.Time) {
	if !ActiveVisibilityRule(rule, now) {
		return
	}
	d.Mode = assistantwire.ToolVisibilityCheck
	if rule.Allowlist != nil {
		if d.Allowlist == nil {
			d.Allowlist = slices.Clone(rule.Allowlist)
		} else {
			d.Allowlist = slices.DeleteFunc(d.Allowlist, func(name string) bool {
				return !slices.Contains(rule.Allowlist, name)
			})
		}
	}
	d.Denylist = append(d.Denylist, rule.Denylist...)
}

// FinalizeRouterVisibility ensures a router session never defaults to ToolVisibilityOpen when no
// allowlist policy is configured for roles.router or the session: without an explicit allowlist it
// fails closed to an empty allowlist so zero Persona MCP tools are exposed by default.
func FinalizeRouterVisibility(d *assistantwire.ToolVisibilityDecision) {
	d.Mode = assistantwire.ToolVisibilityCheck
	if d.Allowlist == nil {
		d.Allowlist = []string{}
	}
}

// EvaluateVisibility resolves the effective ToolVisibilityDecision for (machine, session) against
// policy at now. Non-router sessions keep exact ToolVisibilityOpen parity when no active rules
// exist; router sessions always fail closed to an empty allowlist unless an explicit allowlist
// applies via roles.router or the session's policy.
func EvaluateVisibility(
	policy *assistantwire.ToolVisibilityPolicies,
	now time.Time,
	machine, session string,
	discovery bool,
	canonical func(string) string,
	lookupRouter func() (bool, error),
	resolveRole func() (assistantwire.ToolVisibilityRole, bool),
) assistantwire.ToolVisibilityDecision {
	failClosed := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}
	open := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}

	isRouter := false
	if session != "" && machine != "" && lookupRouter != nil {
		r, err := lookupRouter()
		if err != nil {
			return failClosed
		}
		isRouter = r
	}
	roleRules := HasActiveRoleVisibility(policy, now)
	hasSessionRules := slices.ContainsFunc(policy.Sessions, func(rule assistantwire.SessionToolVisibility) bool {
		return ActiveVisibilityRule(rule.ToolVisibilityRule, now)
	})
	if !isRouter && !roleRules && !hasSessionRules {
		return open
	}
	if session == "" || machine == "" {
		if discovery {
			return assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityUnattributed}
		}
		return failClosed
	}
	decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck}
	if isRouter {
		ApplyVisibilityRule(&decision, policy.Roles[assistantwire.ToolRoleRouter], now)
	} else if roleRules {
		role, known := resolveRole()
		if !known {
			return failClosed
		}
		ApplyVisibilityRule(&decision, policy.Roles[role], now)
	}
	canonMachine := canonical(machine)
	for _, rule := range policy.Sessions {
		if rule.Session.String() == session && canonical(rule.Machine.String()) == canonMachine {
			ApplyVisibilityRule(&decision, rule.ToolVisibilityRule, now)
		}
	}
	if isRouter {
		FinalizeRouterVisibility(&decision)
	}
	return decision
}
