package rolepipeline

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type permTestHost struct {
	ManagerHost
	doc      *assistantwire.RolePipeline
	launched map[[2]string]assistantwire.ResolvedLaunchWire
	observed map[[2]string]string
}

func (h permTestHost) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.doc, nil
}
func (h permTestHost) ResolvedLaunchFor(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	r, ok := h.launched[[2]string{machine, session}]
	return r, ok
}
func (h permTestHost) ObservedMode(machine, session string) string {
	return h.observed[[2]string{machine, session}]
}

func TestPlanPermissionCustodyHelpers(t *testing.T) {
	if !CanGrantAutonomousBypass(proto.ModeBypass, false, false, "") {
		t.Fatal("expected bypassPermissions grant")
	}
	if CanGrantAutonomousBypass(proto.ModeBypass, false, true, "") {
		t.Fatal("deferred task must not grant autonomous bypass")
	}
	if !PlanTaskRestrictsWritePermission(false, false, string(proto.DriverPermissionModeAcceptEdits), "") {
		t.Fatal("acceptEdits must restrict write escalation")
	}
	if !PlanTaskRestrictsWritePermission(false, false, "", "workspace") {
		t.Fatal("workspace capability must restrict write escalation")
	}
	if PlanTaskRestrictsWritePermission(false, false, "", "") {
		t.Fatal("empty permission/capability should not restrict inherited full ceiling")
	}

	ctx := context.Background()
	h := permTestHost{
		doc: &assistantwire.RolePipeline{
			StageSessions: []assistantwire.RolePipelineStageSession{
				{StageIndex: 0, MachineID: "m1", SessionID: "s-ro", ReadOnly: true},
				{StageIndex: 1, MachineID: "m1", SessionID: "s-writer", ReadOnly: false},
			},
		},
		launched: map[[2]string]assistantwire.ResolvedLaunchWire{
			{"m1", "s-ro"}:     {Capability: "full", LegacyMode: proto.ModeBypass, Todo: "todo_1"},
			{"m1", "s-writer"}: {Capability: "full", LegacyMode: proto.ModeBypass, Todo: ""},
		},
	}
	noAgents := func(func(string, string)) {}
	if !HasBypassWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("expected non-readonly stage writer with full+bypassPermissions to pass")
	}
	if HasRestrictedWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("unexpected restriction for full+bypassPermissions writer")
	}
	h.observed = map[[2]string]string{{"m1", "s-writer"}: string(proto.DriverPermissionModeAcceptEdits)}
	if !HasRestrictedWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("live observed acceptEdits must restrict bypass escalation")
	}
	h.observed = nil
	h.launched[[2]string{"m1", "s-writer"}] = assistantwire.ResolvedLaunchWire{Capability: "workspace", LegacyMode: string(proto.DriverPermissionModeAcceptEdits), Todo: "todo_1"}
	if !HasRestrictedWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("explicit workspace custody must restrict bypass escalation")
	}
}
