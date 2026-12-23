package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

func agyPlannerLine(idx int, status string, ts time.Time, model string, in, cacheRead, out int) string {
	return fmt.Sprintf(
		`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":%q,"created_at":%q,"model":%q,"input_tokens":%d,"cache_read_tokens":%d,"output_tokens":%d}`+"\n",
		idx, status, ts.UTC().Format(time.RFC3339), model, in, cacheRead, out,
	)
}

func writeAgyTranscript(t *testing.T, root, conv, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, "brain", conv, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Antigravity (agy) transcripts under ~/.gemini/antigravity-cli/brain/<id> are metered as agent "agy"
// with input_tokens exclusive of cache_read_tokens, supporting transcript_full.jsonl fallback,
// incremental append, truncation/rewind dedup, cross-file fork dedup, parallel same-second sessions,
// launcher lookup, and startDir attribution.
func TestUsageMeterAgyEndToEnd(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	root := filepath.Join(home, ".gemini", "antigravity-cli")

	const conv1 = "11111111-1111-4111-8111-111111111111"
	const conv2 = "22222222-2222-4222-8222-222222222222"
	const convFork = "33333333-3333-4333-8333-333333333333"
	const convParallel = "44444444-4444-4444-8444-444444444444"

	// conv1 has both transcript.jsonl and transcript_full.jsonl: only transcript.jsonl should be listed.
	step1 := agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 23514, 0, 795)
	step2 := agyPlannerLine(7, "DONE", now.Add(5*time.Second), "gemini-4-neon-medium", 7736, 23515, 789)
	p1 := writeAgyTranscript(t, root, conv1, agyTranscriptPath,
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"`+now.Format(time.RFC3339)+`","content":"hello"}`+"\n"+
			agyPlannerLine(1, "RUNNING", now, "gemini-4-neon-medium", 100, 0, 10)+
			step1+
			"not-json\n"+
			step2)
	writeAgyTranscript(t, root, conv1, agyFullTranscriptPath, step1+step2)
	if err := os.WriteFile(filepath.Join(root, "brain", conv1, ".persona-session.json"),
		[]byte(`{"cwd":"/work/app","launcher":"agy"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// conv2 has only transcript_full.jsonl.
	writeAgyTranscript(t, root, conv2, agyFullTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 1000, 4000, 200))

	// convFork copies step1 verbatim (must be deduplicated) and adds its own step 9.
	writeAgyTranscript(t, root, convFork, agyTranscriptPath,
		step1+agyPlannerLine(9, "DONE", now, "gemini-4-neon-medium", 500, 1500, 100))

	// convParallel runs at the exact same second & step_index=1 as conv1, with different token counts (must both count).
	writeAgyTranscript(t, root, convParallel, agyTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 1234, 0, 56))

	// Hidden directory must be skipped.
	writeAgyTranscript(t, root, ".hidden", agyTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 9999, 0, 999))

	m := newUsageMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "agy-launcher" }
	cutoff := now.Add(-time.Hour)

	var listed []usagePath
	for _, f := range n.usageFiles(cutoff) {
		if f.Source.Agent() == agyAgent {
			listed = append(listed, f)
			m.Scan(f, cutoff)
		}
	}
	if len(listed) != 4 {
		t.Fatalf("listed %d agy files, want 4 (skipping duplicate full transcript and .hidden)", len(listed))
	}
	if got := (usagemeterlocal.Agy{}).StartDir(p1, headCwd); got != "/work/app" {
		t.Fatalf("startDir(p1) = %q, want /work/app", got)
	}
	for _, id := range []string{conv1, conv2, convFork, convParallel} {
		if !sessions[agyAgent+"-"+id] {
			t.Errorf("launcherOf not asked for %s (asked %v)", agyAgent+"-"+id, sessions)
		}
	}

	minute := now.Unix() / 60 * 60
	b := m.Buckets[usageKey{Minute: minute, Model: "gemini-4-neon-medium", Launcher: "agy-launcher", Agent: agyAgent, Dir: ""}]
	if b == nil {
		t.Fatalf("missing agy bucket; buckets=%+v", m.Buckets)
	}
	// Requests: conv1 (2) + conv2 (1) + convFork (1 new; step1 deduped) + convParallel (1) = 5.
	wantIn := int64(23514 + 7736 + 1000 + 500 + 1234)
	wantCacheRead := int64(0 + 23515 + 4000 + 1500 + 0)
	wantOut := int64(795 + 789 + 200 + 100 + 56)
	if b.Requests != 5 || b.Input != wantIn || b.CacheRead != wantCacheRead || b.Output != wantOut {
		t.Fatalf("bucket = %+v, want req=5 in=%d cache_read=%d out=%d", b, wantIn, wantCacheRead, wantOut)
	}

	// Incremental append: only the newly appended step is counted.
	step3 := agyPlannerLine(12, "DONE", now.Add(10*time.Second), "gemini-4-neon-medium", 300, 900, 50)
	fh, err := os.OpenFile(p1, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(step3); err != nil {
		fh.Close()
		t.Fatal(err)
	}
	fh.Close()
	st, err := os.Stat(p1)
	if err != nil {
		t.Fatal(err)
	}
	m.Scan(usagePath{Path: p1, Stat: st, Source: usagemeterlocal.Agy{}}, cutoff)
	if b.Requests != 6 || b.Input != wantIn+300 || b.CacheRead != wantCacheRead+900 || b.Output != wantOut+50 {
		t.Fatalf("after append: bucket = %+v", b)
	}

	// Truncation/rewind: rewrite p1 shorter with step1 (already counted) + a new replacement step.
	stepRewound := agyPlannerLine(7, "DONE", now.Add(15*time.Second), "gemini-4-neon-medium", 400, 2000, 70)
	if err := os.WriteFile(p1, []byte(step1+stepRewound), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = os.Stat(p1)
	if err != nil {
		t.Fatal(err)
	}
	m.Scan(usagePath{Path: p1, Stat: st, Source: usagemeterlocal.Agy{}}, cutoff)
	// step1 must NOT be double-counted; stepRewound MUST be counted.
	if b.Requests != 7 || b.Input != wantIn+300+400 || b.CacheRead != wantCacheRead+900+2000 || b.Output != wantOut+50+70 {
		t.Fatalf("after rewind: bucket = %+v", b)
	}
}

// Custom ANTIGRAVITY_CLI_CONFIG_DIR, extra multi-account roots (with symlink dedup), empty/missing dir,
// session-scope exclusion, and firstTime("created_at") are handled cleanly.
func TestUsageAgyRootsScopeAndFirstTime(t *testing.T) {
	n, _ := testNode(t)
	custom := filepath.Join(t.TempDir(), "custom-agy")
	extra := filepath.Join(t.TempDir(), "extra-agy")
	extraLink := filepath.Join(t.TempDir(), "extra-link")
	if err := os.MkdirAll(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extra, extraLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", custom)
	n.agyRoots.mu.Lock()
	n.agyRoots.extra = []string{extra, extraLink}
	n.agyRoots.mu.Unlock()

	now := time.Now().UTC().Truncate(time.Second)
	// Empty/missing brain dir returns nothing without error.
	if got := testSource(n, agyAgent).Paths(now.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("empty dirs paths = %v, want empty", got)
	}

	writeAgyTranscript(t, custom, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", agyTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 10, 0, 2))
	writeAgyTranscript(t, extra, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", agyTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 20, 0, 3))

	got := testSource(n, agyAgent).Paths(now.Add(-time.Hour))
	if len(got) != 2 {
		t.Fatalf("paths = %v, want 2 (symlinked extra root deduped)", got)
	}

	// Session-scoped node must not list global agy transcripts.
	scoped := scopedTestNode(t)
	if got := testSource(scoped, agyAgent).Paths(now.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("scoped paths = %v, want empty", got)
	}

	// firstTime recognizes agy's created_at field for large-file startOffset seeking.
	ts := firstTime([]byte(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-28T08:54:18Z","input_tokens":1}`))
	if !ts.Equal(time.Date(2026, 11, 28, 8, 54, 18, 0, time.UTC)) {
		t.Fatalf("firstTime(created_at) = %v", ts)
	}
}

// t3AgyProfile makes a T3 Code Antigravity profile's data root, <T3 home>/userdata/providers/antigravity/<profile>/
// antigravity-acp, and returns it.
func t3AgyProfile(t *testing.T, t3Home, profile string) string {
	t.Helper()
	root := filepath.Join(t3Home, "userdata", "providers", "antigravity", profile, "antigravity-acp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

// meterAgy lists the node's agy usage files and scans them into a fresh meter, returning the files and the meter.
func meterAgy(t *testing.T, n *Node, cutoff time.Time) ([]string, *usageMeter) {
	t.Helper()
	m := newUsageMeter()
	m.LauncherOf = func(string) string { return "" }
	var listed []string
	for _, f := range n.usageFiles(cutoff) {
		if f.Source.Agent() == agyAgent {
			listed = append(listed, f.Path)
			m.Scan(f, cutoff)
		}
	}
	return listed, m
}

// agy started by T3 Code with a T3-managed profile writes its transcripts under that profile, not under the default
// data root (#27436): the meter finds them through the T3 home and counts them as it counts the default root's.
func TestUsageAgyT3ManagedProfiles(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "no-default-agy"))
	t3Home := t.TempDir()
	t.Setenv("T3CODE_HOME", t3Home)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	cutoff := now.Add(-time.Hour)

	const conv = "55555555-5555-4555-8555-555555555555"
	root := t3AgyProfile(t, t3Home, "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0")
	p := writeAgyTranscript(t, root, conv, agyTranscriptPath,
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"`+now.Format(time.RFC3339)+`","content":"hi"}`+"\n"+
			agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 1200, 3400, 56))
	// Neither a hidden directory, a profile without agy data nor a stray file is a root.
	writeAgyTranscript(t, filepath.Join(t3Home, "userdata", "providers", "antigravity", ".staging", "antigravity-acp"),
		"66666666-6666-4666-8666-666666666666", agyTranscriptPath, agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 9, 9, 9))
	if err := os.MkdirAll(filepath.Join(t3Home, "userdata", "providers", "antigravity", "empty-profile"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(t3Home, "userdata", "providers", "antigravity", "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	listed, m := meterAgy(t, n, cutoff)
	if len(listed) != 1 || listed[0] != p {
		t.Fatalf("agy usage files = %v, want [%s]", listed, p)
	}
	if got := (usagemeterlocal.Agy{}).Session(p); got != agyAgent+"-"+conv {
		t.Fatalf("session(%s) = %q, want %q", p, got, agyAgent+"-"+conv)
	}
	b := m.Buckets[usageKey{Minute: now.Unix() / 60 * 60, Model: "gemini-4-neon-medium", Launcher: "", Agent: agyAgent, Dir: ""}]
	if b == nil || b.Requests != 1 || b.Input != 1200 || b.CacheRead != 3400 || b.Output != 56 {
		t.Fatalf("bucket = %+v, want req=1 in=1200 cache_read=3400 out=56 (all buckets %+v)", b, m.Buckets)
	}

	// No T3 home on the machine: nothing listed, nothing in the way.
	t.Setenv("T3CODE_HOME", filepath.Join(home, "no-t3"))
	if listed, _ := meterAgy(t, n, cutoff); len(listed) != 0 {
		t.Fatalf("without a T3 home, agy usage files = %v, want none", listed)
	}
}

// A T3 profile's data root the node has also learned as an extra root (as written, or through a link) is read once,
// and a request in it counts once; a T3 profile the node has not learned still counts.
func TestUsageAgyT3ProfileAlsoExtraRootCountsOnce(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "no-default-agy"))
	t3Home := t.TempDir()
	t.Setenv("T3CODE_HOME", t3Home)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	cutoff := now.Add(-time.Hour)

	learned := t3AgyProfile(t, t3Home, "aaaa")
	only := t3AgyProfile(t, t3Home, "bbbb")
	link := filepath.Join(t.TempDir(), "learned-link")
	if err := os.Symlink(learned, link); err != nil {
		t.Fatal(err)
	}
	pLearned := writeAgyTranscript(t, learned, "77777777-7777-4777-8777-777777777777", agyTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 100, 200, 10))
	pOnly := writeAgyTranscript(t, only, "88888888-8888-4888-8888-888888888888", agyTranscriptPath,
		agyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 1000, 2000, 20))
	n.agyRoots.mu.Lock()
	n.agyRoots.extra = []string{learned, link}
	n.agyRoots.mu.Unlock()

	listed, m := meterAgy(t, n, cutoff)
	if len(listed) != 2 || !slices.Contains(listed, pLearned) || !slices.Contains(listed, pOnly) {
		t.Fatalf("agy usage files = %v, want [%s %s] once each", listed, pLearned, pOnly)
	}
	b := m.Buckets[usageKey{Minute: now.Unix() / 60 * 60, Model: "gemini-4-neon-medium", Launcher: "", Agent: agyAgent, Dir: ""}]
	if b == nil || b.Requests != 2 || b.Input != 1100 || b.CacheRead != 2200 || b.Output != 30 {
		t.Fatalf("bucket = %+v, want req=2 in=1100 cache_read=2200 out=30 (all buckets %+v)", b, m.Buckets)
	}
}

// Built-in agy subagents, Swarm workers (including nested helpers), and forked Swarm workers
// have sibling brain/<uuid> directories without .persona-session.json or node_sessions state.
// They must inherit their owning parent/coordinator's session ID, launcher, and start directory,
// while forked history steps stay deduplicated (#39496).
func TestUsageMeterAgySubagentAndSwarmInheritance(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	cutoff := now.Add(-time.Hour)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	projectDir := filepath.Join(home, "work", "project-a")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const (
		coordID      = "11111111-1111-4111-8111-111111111111"
		subID        = "22222222-2222-4222-8222-222222222222"
		workerID     = "33333333-3333-4333-8333-333333333333"
		helperID     = "44444444-4444-4444-8444-444444444444"
		forkWorkerID = "55555555-5555-4555-8555-555555555555"
	)

	// Simulate a Herdr-managed parent session: no .persona-session.json, only n.state tracks cwd & launcher.
	n.state.merge(map[string]sessionState{
		agyAgent + "-" + coordID: {Cwd: projectDir, Launcher: "custom-agy"},
	})

	coordStep1 := agyPlannerLine(1, "DONE", now, "gemini-4-neon-high", 1000, 5000, 100)
	writeAgyTranscript(t, root, coordID, agyTranscriptPath,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"`+now.Format(time.RFC3339)+`","content":"coordinate"}`+"\n"+coordStep1)

	sysMsg := func(sender string) string {
		return fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=task"}`+"\n",
			now.Format(time.RFC3339), now.Format(time.RFC3339), sender)
	}
	writeAgyTranscript(t, root, subID, agyTranscriptPath,
		sysMsg(coordID)+agyPlannerLine(1, "DONE", now.Add(time.Second), "gemini-4-neon-high", 200, 1000, 20))
	writeAgyTranscript(t, root, workerID, agyTranscriptPath,
		sysMsg(coordID)+agyPlannerLine(1, "DONE", now.Add(2*time.Second), "gemini-4-neon-high", 300, 2000, 30))
	writeAgyTranscript(t, root, helperID, agyTranscriptPath,
		sysMsg(workerID)+agyPlannerLine(1, "DONE", now.Add(3*time.Second), "gemini-4-neon-high", 400, 3000, 40))
	// Forked Swarm worker copies coordStep1 (must be deduped) and adds step 2; linked via coordinator's members.json.
	writeAgyTranscript(t, root, forkWorkerID, agyTranscriptPath,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"`+now.Format(time.RFC3339)+`","content":"coordinate"}`+"\n"+
			coordStep1+agyPlannerLine(2, "DONE", now.Add(4*time.Second), "gemini-4-neon-high", 500, 4000, 50))
	membersPath := filepath.Join(root, "brain", coordID, ".system_generated", "swarm", "members.json")
	if err := os.MkdirAll(filepath.Dir(membersPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(membersPath, []byte(fmt.Sprintf(
		`{"title":"Work","members":{"coordinator":{"conversation_id":%q,"role":"coordinator"},"w1":{"conversation_id":%q,"role":"worker"},"w2":{"conversation_id":%q,"role":"worker"}}}`,
		coordID, workerID, forkWorkerID,
	)), 0o600); err != nil {
		t.Fatal(err)
	}

	m := newUsageMeter()
	m.Sessions = true
	m.LauncherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	m.FileDir = n.usageFileDirs(true)

	for _, f := range n.usageFiles(cutoff) {
		if f.Source.Agent() == agyAgent {
			m.Scan(f, cutoff)
		}
	}

	wantDir := n.usageDirKey(projectDir, true)
	minute := now.Unix() / 60 * 60
	wantKey := usageKey{Minute: minute, Model: "gemini-4-neon-high", Launcher: "custom-agy", Agent: agyAgent, Dir: wantDir}
	if len(m.Buckets) != 1 {
		t.Fatalf("got %d buckets, want 1 (%+v); buckets=%+v", len(m.Buckets), wantKey, m.Buckets)
	}
	b := m.Buckets[wantKey]
	if b == nil {
		t.Fatalf("missing expected bucket %+v; buckets=%+v", wantKey, m.Buckets)
	}
	// 5 unique requests: coord(1) + sub(1) + worker(1) + helper(1) + forkWorker(1 new; coordStep1 deduped).
	if b.Requests != 5 || b.Input != 2400 || b.CacheRead != 15000 || b.Output != 240 {
		t.Fatalf("bucket = %+v, want req=5 in=2400 cache_read=15000 out=240", b)
	}
	parentSess := agyAgent + "-" + coordID
	if len(b.Sessions) != 1 || b.Sessions[parentSess].Requests != 5 {
		t.Fatalf("bucket sessions = %+v, want single parent session %s with 5 requests", b.Sessions, parentSess)
	}
}

// A newly created 0-byte subagent transcript must not permanently latch an unresolved session
// and :unknown directory before step 0 (carrying sender=<parent>) is flushed (#39496).
func TestUsageMeterAgyZeroByteInitialScanDefersAttribution(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	cutoff := now.Add(-time.Hour)
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	projectDir := filepath.Join(home, "work", "project-b")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const (
		parentID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		subID    = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
	n.state.merge(map[string]sessionState{
		agyAgent + "-" + parentID: {Cwd: projectDir, Launcher: "custom-agy"},
	})
	subPath := writeAgyTranscript(t, root, subID, agyTranscriptPath, "")

	m := newUsageMeter()
	m.LauncherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	m.FileDir = n.usageFileDirs(true)

	// Tick 1: file exists with 0 bytes.
	for _, f := range n.usageFiles(cutoff) {
		if f.Source.Agent() == agyAgent {
			m.Scan(f, cutoff)
		}
	}
	if _, latched := m.Files[subPath]; latched {
		t.Fatalf("0-byte transcript latched prematurely in m.Files")
	}

	// Tick 2: opening SYSTEM_MESSAGE + first PLANNER_RESPONSE land.
	body := fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"[Message] sender=%s"}`+"\n",
		now.Format(time.RFC3339), parentID) +
		agyPlannerLine(1, "DONE", now.Add(time.Second), "gemini-4-neon-high", 700, 1300, 70)
	if err := os.WriteFile(subPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range n.usageFiles(cutoff) {
		if f.Source.Agent() == agyAgent {
			m.Scan(f, cutoff)
		}
	}

	wantKey := usageKey{Minute: now.Unix() / 60 * 60, Model: "gemini-4-neon-high", Launcher: "custom-agy", Agent: agyAgent, Dir: n.usageDirKey(projectDir, true)}
	b := m.Buckets[wantKey]
	if b == nil || b.Requests != 1 || b.Input != 700 || b.CacheRead != 1300 || b.Output != 70 {
		t.Fatalf("bucket = %+v, want %+v with req=1 in=700 cr=1300 out=70; all=%+v", b, wantKey, m.Buckets)
	}
}
