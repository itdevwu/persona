package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type routineMachineHost struct {
	*cardApplyHost
	cards []proto.Interaction
}

func (h *routineMachineHost) WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
	h.cards = append(h.cards, ix)
	return h.cardApplyHost.WaitPreparedCard(ctx, ix, op)
}

func TestScheduleRoutineExecutionMachine(t *testing.T) {
	f := newFakeHubST().withMachine()
	f.sessions["remote"], f.sessions["second"], f.sessions["work"] = nil, nil, nil
	f.zshrc = map[string][]proto.Launcher{
		"second": {{Name: "codex", Agent: "codex"}},
		"remote": {{Name: "codex", Agent: "codex"}},
		"work":   {{Name: "pi", Agent: "pi"}},
	}
	remote := assistantwire.Device{ID: "remote", Online: true, ModelConfiguration: true}
	server := assistantwire.Device{ID: "server", ModelConfiguration: true}
	second := remote
	second.ID = "second"
	f.setDevices(server, remote, second, assistantwire.Device{ID: "work", Online: true, ModelConfiguration: true})
	c := newTestServiceSK(t, f)
	h := &routineMachineHost{cardApplyHost: &cardApplyHost{hostSK: &hostSK{}}}
	c.host.(*hostST).serviceHostStub = serviceHostStub{h}
	setTasks(c)
	ctx := t.Context()
	if c.host.SettingsMachineID(ctx) != "server" {
		t.Fatal("expected offline default")
	}
	const create = `{"time":"09:00","title":"Check","prompt":"Check status",`
	for _, fields := range []string{
		`"execution_machine_id":"missing"`, `"execution_machine_id":"server"`,
		`"execution_machine_id":"work"`,
		`"execution_machine_id":"work","launcher":"pi"`,
		`"execution_machine_id":"remote\n"`, `"execution_machine_id":"\rremote"`, `"execution_machine_id":"remote\u0000"`,
		`"execution_machine_id":"remote","launcher":"missing"`,
	} {
		if _, err := c.ToolScheduleRoutine(ctx, "server", "", json.RawMessage(create+fields+"}")); err == nil || len(h.cards) != 0 {
			t.Fatalf("invalid target reached approval: %s, %v", fields, err)
		}
	}
	out, err := c.ToolSOTARoutine(ctx, "server", "", json.RawMessage(create+`"execution_machine_id":" remote ","launcher":"codex","model":"test-model"}`), false)
	if err != nil || !strings.Contains(out, "remote") {
		t.Fatalf("create: %s %v", out, err)
	}
	tasks, _ := scheduleState(c)
	if len(tasks) != 1 || tasks[0].ExecutionMachineID != "remote" {
		t.Fatalf("saved: %+v", tasks)
	}
	id := tasks[0].ID
	if b := modelRecordOf(t, c, "task."+id).Binding; b.Provider != "launcher.codex" || b.Model != "test-model" {
		t.Fatalf("binding: %+v", b)
	}
	edit := func(fields, want string) Task {
		t.Helper()
		_, err := c.ToolScheduleRoutine(ctx, "server", "", json.RawMessage(`{"id":"`+id+`",`+fields+"}"))
		got, ok := taskByID(c, id)
		if err != nil || !ok || got.ExecutionMachineID != want {
			t.Fatalf("edit %s: %+v %v", fields, got, err)
		}
		return got
	}
	edit(`"title":"Review"`, "remote")
	cards := len(h.cards)
	if _, err := c.ToolScheduleRoutine(ctx, "server", "", json.RawMessage(`{"id":"`+id+`","execution_machine_id":"missing"}`)); err == nil || len(h.cards) != cards {
		t.Fatal("invalid move reached approval")
	}
	if got, _ := taskByID(c, id); got.ExecutionMachineID != "remote" {
		t.Fatal("rejected move changed the task")
	}
	// Move a pinned model while the default computer remains offline.
	before := modelRecordOf(t, c, "task."+id)
	moved := edit(`"execution_machine_id":"second"`, "second")
	if after := modelRecordOf(t, c, "task."+id); after.Revision != before.Revision || after.Binding != before.Binding {
		t.Fatalf("machine-only edit changed the binding: %+v", after)
	}
	if !strings.Contains(string(canonicalTaskDefinition(moved)), `"execution_machine_id":"second"`) {
		t.Fatal("audit snapshot omitted the execution computer")
	}
	card := h.cards[len(h.cards)-1]
	if !strings.Contains(card.Summary, "second") || !strings.Contains(string(card.ToolInput), `"execution_machine_id":"remote"`) || !strings.Contains(string(card.ToolInput), `"execution_machine_id":"second"`) {
		t.Fatalf("preview: %+v", card)
	}
	server.Online = true
	f.setDevices(server, remote, second)
	moved = edit(`"execution_machine_id":"server","launcher":"claude","model":""`, "server")
	cleared := edit(`"execution_machine_id":""`, "")
	if cleared.GrantBasis() == moved.GrantBasis() {
		t.Fatal("grant survived destination change")
	}
	check := morningBriefing
	check.RunIf = &RoutineCheck{RoutineCheckParams: proto.RoutineCheckParams{Command: "echo ready", Timeout: 30}}
	setTasks(c, check)
	if _, err := c.ToolScheduleRoutine(ctx, "server", "", json.RawMessage(`{"id":"rt_brief","enabled":false,"execution_machine_id":"remote","launcher":"codex"}`)); err != nil {
		t.Fatal(err)
	}
	if card := h.cards[len(h.cards)-1]; !strings.Contains(card.Summary, "echo ready") || !strings.Contains(card.Summary, "remote") {
		t.Fatalf("missing check preview: %s", card.Summary)
	}
	if _, err := c.ToolScheduleRoutine(ctx, "server", "", json.RawMessage(create+`"enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	tasks, _ = scheduleState(c)
	if len(tasks) != 2 || tasks[1].ExecutionMachineID != "" {
		t.Fatal("new routine did not inherit")
	}
	source := morningBriefing
	source.MachineID, source.SessionID = "server", "source"
	setTasks(c, source)
	if _, err := c.ToolScheduleRoutine(ctx, "server", "", json.RawMessage(`{"id":"rt_brief","execution_machine_id":"remote"}`)); err == nil {
		t.Fatal("moved a continuing conversation")
	}
}
