package livesnapshot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/prompts"
)

type PlanTask struct {
	Title      string
	Supervisor string
}

type TaskPlan struct{ Tasks []PlanTask }

func planSnapshotRow(p *TaskPlan, loc *time.Location) prompts.SnapshotPlan {
	tasks := make([]livesnapshot.PlanTaskView, len(p.Tasks))
	for i, task := range p.Tasks {
		tasks[i] = livesnapshot.NewPlanTaskView(task.Title, task.Supervisor, "", false, false, "", false, "", false, false, false, false)
	}
	return livesnapshot.PlanRow(livesnapshot.NewPlanView("", "", "", time.Time{}, time.Time{}, tasks), loc)
}

func TestPrivatePlanBeyondTitleLimit(t *testing.T) {
	row := planSnapshotRow(&TaskPlan{Tasks: []PlanTask{{Title: "A"}, {Title: "B"}, {Title: "C"}, {Title: "D"}, {Title: "E", Supervisor: "private"}}}, time.UTC)
	got := livesnapshot.Visible(prompts.Snapshot{Plans: []prompts.SnapshotPlan{row}}, map[string]bool{"private": true}, nil)
	if !slices.Equal(row.Titles, []string{"A", "B", "C"}) || len(got.Plans) != 0 {
		t.Fatal(row, got.Plans)
	}
}
