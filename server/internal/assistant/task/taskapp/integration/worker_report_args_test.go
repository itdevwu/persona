package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func workerReportFixture(t *testing.T, readonly bool) (*db.DB, *assistant.Service, func(string) proto.ToolResult) {
	t.Helper()
	database, store := openTerminalTestDB(t)
	ctx, now := t.Context(), time.Now().UTC()
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "box", "main": "owner", "tasks_kernel": true}))
	mustSeedSetting(t, database.CreateTodo(ctx, db.TodoRow{ID: "audit", Title: "Audit", Origin: "owner", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}))
	mustSeedSetting(t, database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "audit", Supervisor: "owner", UpdatedAt: now, DoneWhen: []string{"Check the report"}}))
	_, err := store.LinkTodoAgent(ctx, "audit", "box", "worker", "Worker", "/repo", "claude", "", now)
	mustSeedSetting(t, err)
	if readonly {
		mustSeedSetting(t, store.PutSetting(ctx, db.TodoStagesKey, map[string]any{"audit": map[string]bool{"readonly": true}}))
	}
	hub := &handoffTestHub{}
	hub.setSessions(proto.Session{SessionID: "worker", MachineID: "box", Status: proto.StatusWorking, Agent: "claude"})
	svc := assistant.New(assistant.Options{Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return store }})
	return database, svc, func(fields string) proto.ToolResult {
		t.Helper()
		return callAgentTool(t, svc, "box", "worker", "report_to_supervisor", json.RawMessage(`{"text":"Example report",`+fields+`}`))
	}
}

func workerReportLedger(t *testing.T, database *db.DB) db.TodoSupervisionRow {
	t.Helper()
	rows, err := database.ListTodoSupervision(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one supervision row, got %d: %v", len(rows), err)
	}
	return rows[0]
}

func checkWorkerReport(t *testing.T, result proto.ToolResult, wantErr string) {
	t.Helper()
	if wantErr == "" {
		if result.IsError {
			t.Fatalf("report was refused: %+v", result)
		}
	} else if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, wantErr) {
		t.Fatalf("report result = %+v, want error %q", result, wantErr)
	}
}

func TestWorkerReportDeadLetterArguments(t *testing.T) {
	// Reduced from anonymized dead-letter payloads; queue IDs and unrelated report data are omitted.
	const handoffShell = `,"handoff_receipt":{"todo_id":"","id":"","head":"","artifact_ref":"","check":""}`
	const watchShell = `,"watch":{"condition":{"machine":"","command":"","interval_s":300,"timeout_s":30,"trigger":"changed","exit_code":0,"match_any":[]},"target":"","wake":"","until":"0001-01-01T00:00:00Z"}`
	const watchMinimums = `,"watch":{"condition":{"interval_s":60,"timeout_s":1,"trigger":"match","match":"","max_wait_s":-1,"stall_after_s":-1},"until":""}`
	const waitShell = `,"wait_state":{"waiting_on":"external","wait_target":{"kind":"time","ref":"","summary":""},"reason":"","until":"2030-01-01T00:00:00Z"}`
	const waitEmptyUntil = `,"wait_state":{"waiting_on":"dependency","wait_target":{"kind":"todo"},"reason":"","until":""}`
	const realWait = `,"wait_state":{"waiting_on":"dependency","wait_target":{"kind":"todo","ref":"todo_example"},"reason":"Waiting for the dependency","until":""}`
	const finding = `,"findings":[{"id":"finding-1","summary":"A missing log","next":"Check the next run","source":"Example run"}]`
	const emptyFindings = `,"findings":[]`
	const working = `"kind":"progress","phase":"working"`
	const done = `"kind":"done","phase":"done"`
	const blocked = `"kind":"blocked","phase":"waiting"`
	for _, tc := range []struct {
		name, fields, wantErr string
		wantWait, wantFinding bool
	}{
		{"blocked with empty handoff and findings", blocked + strings.Replace(realWait, `"until":""`, `"until":"0001-01-01T00:00:00Z"`, 1) + handoffShell + emptyFindings + watchShell, "", true, false},
		{"blocked with empty handoff and real finding", blocked + realWait + handoffShell + finding + watchShell, "", true, true},
		{"done with placeholder deadlines", done + waitShell + handoffShell + emptyFindings + strings.Replace(watchShell, "0001-01-01T00:00:00Z", "2030-01-01T00:00:00Z", 1), "", false, false},
		{"done with empty timestamps", done + waitEmptyUntil + watchMinimums + handoffShell + emptyFindings + `,"quiet_until":""`, "", false, false},
		{"real wait with optional empty timestamp", blocked + realWait, "", true, false},
		{"progress with only empty findings", working + emptyFindings, "", false, false},
		{"question with empty findings and handoff", `"kind":"question","urgent":false` + emptyFindings + handoffShell, "", false, false},
		{"done with only a watch shell", done + watchShell, "", false, false},
		{"progress with fallback watch defaults", working + waitShell + strings.Replace(watchMinimums, `"timeout_s":1`, `"timeout_s":5`, 1), "", false, false},
		{"progress with meaningful wait", working + strings.Replace(realWait, `"until":""`, `"until":null`, 1), "wait_state requires phase waiting", false, false},
		{"explicit waiting with incomplete wait", blocked + waitShell, "wait_target.ref and wait_state.reason are required", false, false},
		{"wait shell with invalid timestamp", done + strings.Replace(waitShell, "2030-01-01T00:00:00Z", "not-a-time", 1), "invalid JSON", false, false},
		{"wait shell with unknown actor", done + strings.Replace(waitShell, `"external"`, `"unknown"`, 1), "wait_state.waiting_on", false, false},
		{"real watch on done", done + `,"watch":{"condition":{"machine":"box","command":"git status","trigger":"changed"},"target":"Repository","wake":"Changes detected","until":"90m"}`, "watch is allowed only on a blocked report", false, false},
		{"watch shell with invalid timestamp", done + strings.Replace(watchShell, "0001-01-01T00:00:00Z", "not-a-time", 1), "watch is allowed only on a blocked report", false, false},
		{"nonempty watch pattern", done + strings.Replace(watchMinimums, `"match":""`, `"match":"Ready"`, 1), "watch is allowed only on a blocked report", false, false},
		{"nondefault watch exit code", done + strings.Replace(watchShell, `"exit_code":0`, `"exit_code":1`, 1), "watch is allowed only on a blocked report", false, false},
		{"progress with actual finding", working + handoffShell + finding, "investigation findings are for", false, false},
		{"partial handoff", `"kind":"blocked","handoff_receipt":{"id":"example"}`, "a handoff receipt requires the originating to-do and handoff ID", false, false},
		{"invalid criterion", working + `,"criteria":[{"number":0,"state":"met","evidence":"Example"}]`, "criteria: number must be", false, false},
		{"invalid report receipt time", working + `,"report_id":"00000000-0000-4000-8000-000000000001","reported_at":""`, "invalid report receipt identity", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, svc, report := workerReportFixture(t, tc.wantFinding)
			checkWorkerReport(t, report(tc.fields), tc.wantErr)
			if tc.wantErr != "" {
				return
			}
			got := request[struct {
				Todos []assistant.Todo `json:"todos"`
			}](t, svc, "GET", "/api/v1/todos", "full", nil, 200)
			if len(got.Todos) != 1 || (got.Todos[0].WaitState != nil) != tc.wantWait {
				t.Fatalf("task state = %+v, want wait present: %t", got, tc.wantWait)
			}
			if tc.wantFinding {
				ledger := workerReportLedger(t, database)
				var findings struct{ Items []struct{ ID string } }
				if err := json.Unmarshal(ledger.InvestigationFindings, &findings); err != nil || len(findings.Items) != 1 || findings.Items[0].ID != "finding-1" {
					t.Fatalf("finding not recorded: %s (%v)", ledger.InvestigationFindings, err)
				}
			}
		})
	}
}

func TestWorkerReportExplicitEmptyFindings(t *testing.T) {
	database, svc, report := workerReportFixture(t, true)
	const done = `"kind":"done","phase":"done"`
	checkWorkerReport(t, report(done), "findings_required")
	checkWorkerReport(t, report(done+`,"findings":null`), "findings_required")
	checkWorkerReport(t, report(done+`,"findings":[],"handoff_receipt":{}`), "")
	ledger := workerReportLedger(t, database)
	var findings struct {
		Version uint64
		Items   []json.RawMessage
	}
	if err := json.Unmarshal(ledger.InvestigationFindings, &findings); err != nil || findings.Version == 0 || len(findings.Items) != 0 {
		t.Fatalf("clean report not recorded: %s (%v)", ledger.InvestigationFindings, err)
	}
	view := request[struct {
		Todos []assistant.Todo `json:"todos"`
	}](t, svc, "GET", "/api/v1/todos", "full", nil, 200)
	if len(view.Todos) != 1 || view.Todos[0].Phase != assistantwire.TaskPhaseDone {
		t.Fatalf("completion phase not recorded: %+v", view)
	}
}

func TestWorkerReportQuietWindowWithPlaceholder(t *testing.T) {
	database, _, report := workerReportFixture(t, false)
	const fields = `"kind":"progress","quiet_until":`
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	checkWorkerReport(t, report(fields+`"`+until.Format(time.RFC3339)+`"`), "")
	checkWorkerReport(t, report(fields+`"","wait_state":{"waiting_on":"external","wait_target":{"kind":"time"},"reason":"","until":""}`), "")
	if got := workerReportLedger(t, database).QuietUntil; got == nil || !got.Equal(until) {
		t.Fatalf("placeholder cleared the active window: %v", got)
	}
	checkWorkerReport(t, report(fields+`""`), "")
	if got := workerReportLedger(t, database).QuietUntil; got != nil {
		t.Fatalf("explicit clear left the active window: %v", got)
	}
}
