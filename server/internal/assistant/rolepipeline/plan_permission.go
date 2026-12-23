package rolepipeline

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/proto"
)

// CanGrantAutonomousBypass reports whether a planned task explicitly opted into writable
// bypassPermissions execution without deferring or requesting read-only/plan-only bounds.
func CanGrantAutonomousBypass(permission string, readonly, deferred bool, capability string) bool {
	return permission == proto.ModeBypass && !readonly && !deferred &&
		!dispatchcap.ReadonlyIntent(readonly, permission, capability)
}

// PlanTaskRestrictsWritePermission reports whether a matched TaskPlan task explicitly asked for
// read-only, deferred, or workspace/prompting bounds rather than full bypass execution.
func PlanTaskRestrictsWritePermission(readonly, deferred bool, permission, capability string) bool {
	if readonly || deferred || dispatchcap.ReadonlyIntent(readonly, permission, capability) {
		return true
	}
	switch permission {
	case string(proto.DriverPermissionModeAcceptEdits), proto.ModeDefault, proto.ModePlan, "auto":
		return true
	}
	switch capability {
	case "readonly", "workspace", dispatchcap.PlanCapability:
		return true
	}
	return false
}

// SamePlanOwner verifies that the to-do belongs to the conversation that authored the TaskPlan
// and has not been reassigned to an unrelated supervisor.
func SamePlanOwner(planConversation, origin, supervisor string) bool {
	return planConversation == origin && (supervisor == "" || supervisor == planConversation)
}

// MatchPlanTaskIndex resolves the PlanTask index matching todoID by explicit TodoID, pending
// reservation (ReservedTodoID), or legacy single-task plan fallback when TodoID was omitted.
func MatchPlanTaskIndex(todoID string, n int, at func(int) (todo, reserved string, skipped bool)) int {
	for i := range n {
		if id, _, _ := at(i); id == todoID {
			return i
		}
	}
	for i := range n {
		if id, reserved, _ := at(i); id == "" && reserved == todoID {
			return i
		}
	}
	if n == 1 {
		if id, _, skipped := at(0); id == "" && !skipped {
			return 0
		}
	}
	return -1
}

// HasBypassWriterCustody returns true when a prior non-readonly stage session or linked agent on
// this to-do ran with resolved full capability and bypassPermissions mode.
func HasBypassWriterCustody(ctx context.Context, h ManagerHost, todoID string, emitAgents func(func(machine, session string))) bool {
	isBypassCustody := func(machine, session string) bool {
		if machine == "" || session == "" {
			return false
		}
		r, ok := h.ResolvedLaunchFor(machine, session)
		if !ok {
			return false
		}
		return r.Capability == "full" && r.LegacyMode == proto.ModeBypass && (r.Todo == "" || r.Todo == todoID)
	}
	if rp, err := h.Load(ctx, todoID); err == nil && rp != nil {
		for _, ss := range rp.StageSessions {
			if !ss.ReadOnly && isBypassCustody(string(ss.MachineID), string(ss.SessionID)) {
				return true
			}
		}
	}
	matched := false
	emitAgents(func(machine, session string) {
		if !matched && isBypassCustody(machine, session) {
			matched = true
		}
	})
	return matched
}

// HasRestrictedWriterCustody returns true when a prior writable stage session or linked agent on
// this to-do was explicitly launched/observed under a restricted workspace or prompting mode.
func HasRestrictedWriterCustody(ctx context.Context, h ManagerHost, todoID string, emitAgents func(func(machine, session string))) bool {
	isRestricted := func(machine, session string) bool {
		if machine == "" || session == "" {
			return false
		}
		if live := h.ObservedMode(machine, session); live != "" && live != proto.ModeBypass {
			return true
		}
		r, ok := h.ResolvedLaunchFor(machine, session)
		if !ok || (r.Todo != "" && r.Todo != todoID) {
			return false
		}
		if r.Capability != "full" || r.LegacyMode != proto.ModeBypass {
			// Explicit or preset lower ceilings must be preserved rather than escalated.
			return r.Capability == "readonly" || r.Capability == "workspace" ||
				(r.LegacyMode != "" && r.LegacyMode != proto.ModeBypass)
		}
		return false
	}
	if rp, err := h.Load(ctx, todoID); err == nil && rp != nil {
		for _, ss := range rp.StageSessions {
			if !ss.ReadOnly && isRestricted(string(ss.MachineID), string(ss.SessionID)) {
				return true
			}
		}
	}
	restricted := false
	emitAgents(func(machine, session string) {
		if !restricted && isRestricted(machine, session) {
			restricted = true
		}
	})
	return restricted
}
