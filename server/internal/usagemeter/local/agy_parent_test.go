package local_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/usagemeter/local"
)

func agyTestSystemMessage(sender, body string, ts time.Time) string {
	return fmt.Sprintf(
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>"}`+"\n",
		ts.UTC().Format(time.RFC3339), ts.UTC().Format(time.RFC3339), sender, body,
	)
}

func agyTestPlannerStep(idx int, ts time.Time, in, cacheRead, out int) string {
	return fmt.Sprintf(
		`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-4-neon-high","input_tokens":%d,"cache_read_tokens":%d,"output_tokens":%d}`+"\n",
		idx, ts.UTC().Format(time.RFC3339), in, cacheRead, out,
	)
}

func TestAgySubagentAndSwarmParentAttribution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "antigravity-cli")
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)

	const (
		parentID     = "11111111-1111-4111-8111-111111111111"
		subID        = "22222222-2222-4222-8222-222222222222"
		grandchildID = "33333333-3333-4333-8333-333333333333"
		coordID      = "44444444-4444-4444-8444-444444444444"
		workerID     = "55555555-5555-4555-8555-555555555555"
		helperID     = "66666666-6666-4666-8666-666666666666"
		forkWorkerID = "77777777-7777-4777-8777-777777777777"
		userTextID   = "88888888-8888-4888-8888-888888888888"
		taskSenderID = "99999999-9999-4999-8999-999999999999"
		cycleAID     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		cycleBID     = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		fullOnlyID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	)

	writeTx := func(conv, rel, body string) string {
		p := filepath.Join(root, "brain", conv, filepath.FromSlash(rel))
		zsttest.WriteLocalUsageFile(t, p, body)
		return p
	}
	writeMeta := func(conv, cwd string) {
		zsttest.WriteLocalUsageFile(t, filepath.Join(root, "brain", conv, ".persona-session.json"),
			fmt.Sprintf(`{"cwd":%q}`, cwd))
	}

	// Normal parent + direct subagent + nested grandchild.
	pParent := writeTx(parentID, local.AgyTranscriptPath,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"root task"}`+"\n")
	writeMeta(parentID, "/work/parent-repo")
	pSub := writeTx(subID, local.AgyTranscriptPath, agyTestSystemMessage(parentID, "research", now))
	pGrand := writeTx(grandchildID, local.AgyTranscriptPath, agyTestSystemMessage(subID, "sub-research", now))

	// Subagent with empty compact transcript falls back to transcript_full.jsonl.
	writeTx(fullOnlyID, local.AgyTranscriptPath, "")
	pFullOnly := writeTx(fullOnlyID, local.AgyFullTranscriptPath, agyTestSystemMessage(parentID, "full-only", now))

	// Swarm coordinator + normal worker + worker-spawned helper + forked worker (USER_INPUT step 0, linked via members.json).
	pCoord := writeTx(coordID, local.AgyTranscriptPath,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"start swarm"}`+"\n")
	writeMeta(coordID, "/work/swarm-repo")
	pWorker := writeTx(workerID, local.AgyTranscriptPath, agyTestSystemMessage(coordID, "worker brief", now))
	pHelper := writeTx(helperID, local.AgyTranscriptPath, agyTestSystemMessage(workerID, "helper brief", now))
	pForkWorker := writeTx(forkWorkerID, local.AgyTranscriptPath,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"start swarm"}`+"\n")
	zsttest.WriteLocalUsageFile(t, filepath.Join(root, "brain", coordID, ".system_generated", "swarm", "members.json"),
		fmt.Sprintf(`{"title":"Sprint","members":{"coordinator":{"conversation_id":%q,"role":"coordinator"},"worker-1":{"conversation_id":%q,"role":"worker"},"forked-1":{"conversation_id":%q,"role":"worker"}}}`,
			coordID, workerID, forkWorkerID))

	// Regular user input mentioning sender=<uuid> in prose must NOT be treated as a subagent.
	pUserText := writeTx(userTextID, local.AgyTranscriptPath,
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"check sender=%s please"}`+"\n", parentID))

	// Background task sender (`sender=<uuid>/task-1`) must NOT be treated as a parent conversation.
	pTaskSender := writeTx(taskSenderID, local.AgyTranscriptPath, agyTestSystemMessage(parentID+"/task-1", "bg task", now))

	// Cycle between two transcripts must terminate safely and fall back to self.
	pCycleA := writeTx(cycleAID, local.AgyTranscriptPath, agyTestSystemMessage(cycleBID, "loop a", now))
	pCycleB := writeTx(cycleBID, local.AgyTranscriptPath, agyTestSystemMessage(cycleAID, "loop b", now))

	sources := local.Sources(t.TempDir(), false, func() []string { return nil }, func() []string { return nil }, "", func(string) []string { return nil }, func() []string { return []string{root} })
	var agy local.UsageSource
	for _, s := range sources {
		if s.Agent() == "agy" {
			agy = s
			break
		}
	}
	if agy == nil {
		t.Fatal("missing agy source")
	}
	_ = agy.Paths(now.Add(-time.Hour))

	readSidecarCwd := func(p string) string {
		f, err := os.Open(p)
		if err != nil {
			return ""
		}
		defer f.Close()
		return local.TranscriptCwd(f)
	}

	sessionCases := []struct {
		name string
		path string
		want string
	}{
		{"parent", pParent, "agy-" + parentID},
		{"subagent", pSub, "agy-" + parentID},
		{"grandchild", pGrand, "agy-" + parentID},
		{"full_fallback", pFullOnly, "agy-" + parentID},
		{"coordinator", pCoord, "agy-" + coordID},
		{"swarm_worker", pWorker, "agy-" + coordID},
		{"swarm_helper", pHelper, "agy-" + coordID},
		{"forked_swarm_worker", pForkWorker, "agy-" + coordID},
		{"user_prose_sender", pUserText, "agy-" + userTextID},
		{"task_sender_ignored", pTaskSender, "agy-" + taskSenderID},
		{"cycle_a", pCycleA, "agy-" + cycleAID},
		{"cycle_b", pCycleB, "agy-" + cycleBID},
	}
	for _, tc := range sessionCases {
		if got := agy.Session(tc.path); got != tc.want {
			t.Errorf("%s: Session() = %q, want %q", tc.name, got, tc.want)
		}
	}

	dirCases := []struct {
		name string
		path string
		want string
	}{
		{"subagent", pSub, "/work/parent-repo"},
		{"grandchild", pGrand, "/work/parent-repo"},
		{"full_fallback", pFullOnly, "/work/parent-repo"},
		{"swarm_worker", pWorker, "/work/swarm-repo"},
		{"swarm_helper", pHelper, "/work/swarm-repo"},
		{"forked_swarm_worker", pForkWorker, "/work/swarm-repo"},
	}
	for _, tc := range dirCases {
		if got := agy.StartDir(tc.path, readSidecarCwd); got != tc.want {
			t.Errorf("%s: StartDir() = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Bare zero-value Agy{} (as used directly in tests) must work without panicking.
	if got := (local.Agy{}).Session(pForkWorker); got != "agy-"+coordID {
		t.Errorf("zero-value Agy.Session(forked) = %q, want %q", got, "agy-"+coordID)
	}
	if got := (local.Agy{}).StartDir(pSub, readSidecarCwd); got != "/work/parent-repo" {
		t.Errorf("zero-value Agy.StartDir(sub) = %q, want /work/parent-repo", got)
	}
}

func TestLocalUsageAgySubagentAndSwarmPrivacy(t *testing.T) {
	home := zsttest.LocalUsageHome(t)
	state := filepath.Join(home, ".persona")
	plain := zsttest.LocalUsageDir(t, home, "plain")
	protect := zsttest.LocalUsageDir(t, state, "health-m-a1", "reports")
	blocked := zsttest.LocalUsageDir(t, home, "blocked")
	zsttest.WriteLocalUsageFile(t, filepath.Join(state, blockedAgentDirsFile), `["~/blocked"]`)

	brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)

	const (
		pubParent   = "11111111-1111-4111-8111-111111111111"
		pubSub      = "22222222-2222-4222-8222-222222222222"
		pubForkWork = "33333333-3333-4333-8333-333333333333"
		privParent  = "44444444-4444-4444-8444-444444444444"
		privSub     = "55555555-5555-4555-8555-555555555555"
		blkParent   = "66666666-6666-4666-8666-666666666666"
		blkForkWork = "77777777-7777-4777-8777-777777777777"
	)

	writeConv := func(id, cwd, body string) {
		conv := filepath.Join(brain, id)
		if cwd != "" {
			zsttest.WriteLocalUsageFile(t, filepath.Join(conv, ".persona-session.json"), fmt.Sprintf(`{"cwd":%q}`, cwd))
		}
		zsttest.WriteLocalUsageFile(t, filepath.Join(conv, agyTranscriptPath), body)
	}

	// Allowed parent + subagent (no sidecar) + forked Swarm worker (no sidecar).
	writeConv(pubParent, plain,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"public"}`+"\n"+
			agyTestPlannerStep(1, at, 10, 100, 5))
	writeConv(pubSub, "",
		agyTestSystemMessage(pubParent, "sub", at)+
			agyTestPlannerStep(1, at.Add(time.Second), 20, 200, 6))
	writeConv(pubForkWork, "",
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"public"}`+"\n"+
			agyTestPlannerStep(2, at.Add(2*time.Second), 30, 300, 7))
	zsttest.WriteLocalUsageFile(t, filepath.Join(brain, pubParent, ".system_generated", "swarm", "members.json"),
		fmt.Sprintf(`{"members":{"coordinator":{"conversation_id":%q,"role":"coordinator"},"forked":{"conversation_id":%q,"role":"worker"}}}`, pubParent, pubForkWork))

	// Protected parent + subagent (even with a spoofed public sidecar on the child, parent privacy must win).
	writeConv(privParent, protect,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"private"}`+"\n"+
			agyTestPlannerStep(1, at.Add(3*time.Second), 999, 999, 999))
	writeConv(privSub, plain,
		agyTestSystemMessage(privParent, "private sub", at)+
			agyTestPlannerStep(1, at.Add(4*time.Second), 888, 888, 888))

	// Blocked parent + forked Swarm worker must also be excluded.
	writeConv(blkParent, blocked,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"blocked"}`+"\n"+
			agyTestPlannerStep(1, at.Add(5*time.Second), 777, 777, 777))
	writeConv(blkForkWork, "",
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"blocked"}`+"\n"+
			agyTestPlannerStep(2, at.Add(6*time.Second), 666, 666, 666))
	zsttest.WriteLocalUsageFile(t, filepath.Join(brain, blkParent, ".system_generated", "swarm", "members.json"),
		fmt.Sprintf(`{"members":{"coordinator":{"conversation_id":%q,"role":"coordinator"},"forked":{"conversation_id":%q,"role":"worker"}}}`, blkParent, blkForkWork))

	records, err := readLocalUsage(t.Context(), at.Add(-time.Hour), at.Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	var agyRecs []tokenuse.Record
	var sumIn, sumCR, sumOut int64
	for _, r := range records {
		if r.Agent != "agy" {
			continue
		}
		agyRecs = append(agyRecs, r)
		if r.Session != "agy-"+pubParent {
			t.Errorf("record session = %q, want agy-%s", r.Session, pubParent)
		}
		sumIn += r.Input
		sumCR += r.CacheRead
		sumOut += r.Output
	}
	if len(agyRecs) != 3 {
		t.Fatalf("got %d agy records, want 3 (public parent + subagent + forked worker): %+v", len(agyRecs), agyRecs)
	}
	if sumIn != 60 || sumCR != 600 || sumOut != 18 {
		t.Fatalf("agy totals = in:%d cr:%d out:%d, want in:60 cr:600 out:18", sumIn, sumCR, sumOut)
	}
}
