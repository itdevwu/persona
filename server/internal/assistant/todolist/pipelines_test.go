package todolist

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectionPipelineUsesViewClockAndActiveLinks(t *testing.T) {
	reset := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	now := reset.Add(-time.Minute)
	pipeline := &assistantwire.RolePipeline{State: assistantwire.RolePipelineRunning, Stages: []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Implement"}}}
	agent := projection.Agent{MachineID: "box", SessionID: "run"}
	sessions := map[[2]string]proto.Session{{"box", "run"}: {MachineID: "box", SessionID: "run", State: proto.StateIdle, TurnError: "usage limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}}
	for _, tc := range []struct {
		name                string
		released, dismissed *time.Time
		want                assistantwire.RolePipelineEffectiveState
	}{
		{"active", nil, nil, assistantwire.RolePipelineEffectiveStateUsageLimit},
		{"released", &now, nil, assistantwire.RolePipelineEffectiveStateRunning},
		{"dismissed", nil, &now, assistantwire.RolePipelineEffectiveStateRunning},
	} {
		agent.ReleasedAt, agent.DismissedAt = tc.released, tc.dismissed
		got := PipelineSummary(pipeline, rolepipeline.TaskFacts{}, []projection.Agent{agent}, sessions, now)
		if got == nil || got.EffectiveState != tc.want {
			t.Errorf("%s: got %+v, want %s", tc.name, got, tc.want)
		}
	}
}
