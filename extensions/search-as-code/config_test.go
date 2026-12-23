package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initSearch(t *testing.T, a *app, cfg configSpec) {
	t.Helper()
	in := &ext.Init{}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in.InitializeParams.Config = raw
	if _, err = program(a).Init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	stop := a.stop
	t.Cleanup(func() {
		if a.stop == stop {
			close(stop)
		}
	})
}

func TestClearSourcesSurvivesRestart(t *testing.T) {
	sources, _, _ := seedColdFixtures(t)
	dir := t.TempDir()
	a := newApp(dir)
	cfg := configSpec{SessionDirs: sources.SessionDirs[0], RepoDirs: sources.RepoDirs[0], ColdTextDirs: sources.ColdTextDirs[0], Semantic: semanticHash}
	initSearch(t, a, cfg)
	const query = "/search/hub/all/conversation?q=zephyrquill"
	if code, result := get(t, a.handler(), "GET", query); code != 200 || len(result["hits"].([]any)) != 1 {
		t.Fatalf("configured search: %d %+v", code, result)
	}
	if a.vec.index().stats().Sessions == 0 {
		t.Fatal("no conversations indexed")
	}
	// Unchanged settings must not drop the last explicit search.
	initSearch(t, a, cfg)
	if err := a.db().read(func(st *State) {
		if st.LastRun == nil {
			t.Error("last search lost on unchanged settings")
		}
	}); err != nil {
		t.Fatal(err)
	}
	initSearch(t, a, configSpec{RepoDirs: "  ", Semantic: semanticHash})
	if st := a.scanState(); len(st.SessionDirs)+len(st.RepoDirs)+len(st.ColdTextDirs) != 0 {
		t.Errorf("cleared sources still active: %+v", st)
	}
	restarted := newApp(dir)
	initSearch(t, restarted, configSpec{Semantic: semanticHash})
	if err := newStore(dir).read(func(st *State) {
		if st.LastRun != nil || len(st.SessionDirs)+len(st.RepoDirs)+len(st.ColdTextDirs) != 0 {
			t.Error("an independent reader can still see previous sources or search results")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if n := restarted.vec.index().stats().Sessions; n != 0 {
		t.Errorf("%d revoked sessions still indexed", n)
	}
	if code, result := get(t, restarted.handler(), "GET", query); code != 200 || result["total_matches"] != float64(0) {
		t.Fatalf("search after restart: %d %+v", code, result)
	}
}

func TestInvalidConfigCannotStartSearch(t *testing.T) {
	in := &ext.Init{}
	in.InitializeParams.Config = json.RawMessage(`{"repo_dirs":42}`)
	for name, p := range map[string]ext.Program{"hub": program(newApp(t.TempDir())), "node": nodeProgram()} {
		if _, err := p.Init(context.Background(), in, nil); err == nil {
			t.Errorf("%s ignored invalid directory configuration", name)
		}
	}
	badDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(badDir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := newApp(badDir)
	if _, err := a.init(context.Background(), &ext.Init{}, nil); err == nil || a.stop != nil {
		t.Fatal("unwritable state started search workers")
	}
}

func TestDeselectMachineDropsItsOfflineCopy(t *testing.T) {
	tf := newTestFleet(t)
	tf.f.syncAll(context.Background())
	if tf.f.loadCache("m-1a2b") == nil {
		t.Fatal("no cached copy before deselection")
	}
	initSearch(t, newApp(tf.f.dir), configSpec{Machines: []string{"m-3c4d"}})
	if tf.f.loadCache("m-1a2b") != nil || tf.f.loadCache("m-3c4d") == nil {
		t.Fatal("offline caches did not follow selected computers")
	}
}

func TestLateSyncCannotRestoreDeselectedMachine(t *testing.T) {
	tf := newTestFleet(t)
	tf.f.syncAll(context.Background())
	cache := tf.f.loadCache("m-1a2b")
	if cache == nil {
		t.Fatal("missing first sync")
	}
	a := newApp(tf.f.dir)
	a.fleet = tf.f
	path := tf.f.cachePath(cache.MachineID)
	initSearch(t, a, configSpec{})
	// A sync already in progress reaches its save point after the configuration changed.
	if err := tf.f.saveCache(cache); err == nil {
		t.Fatal("the old sync saved a deselected computer")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("offline copy after deselection: %v", err)
	}
}

func TestSavingSourcesCannotRestoreAnEarlierSearch(t *testing.T) {
	a := newApp(t.TempDir())
	t.Cleanup(a.scans.Wait)
	dir := t.TempDir()
	writeSession(t, dir, "s", "/work/project", "archipelago", "notes", t0)
	initSearch(t, a, configSpec{SessionDirs: dir, Semantic: semanticHash})
	const query = "/search/hub/all/conversation?q=archipelago"
	if code, _ := get(t, a.handler(), "GET", query); code != 200 {
		t.Fatalf("search before revocation: %d", code)
	}
	if a.vec.index().stats().Sessions == 0 {
		t.Fatal("no conversations indexed before revocation")
	}
	old := beforeRecordRun
	defer func() { beforeRecordRun = old }()
	beforeRecordRun = func() {
		_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			State: ext.EncodeState(page{}), Action: "save-sources", Values: map[string]string{"session_dirs": ""},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if code, _ := get(t, a.handler(), "GET", query); code == 200 {
		t.Error("search returned results from a revoked source")
	}
	if a.vec.index().stats().Sessions != 0 || openVectorIndex(a.db().dir, a.vec.index().emb).stats().Sessions != 0 {
		t.Error("stale vector index after revocation")
	}
	if err := a.db().read(func(st *State) {
		if st.LastRun != nil {
			t.Error("earlier search still visible after revocation")
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCompactIndexOmitsLocalMetadata(t *testing.T) {
	rec := &SessionRecord{SessionID: "s", CWD: "/private-work", Branch: "private-branch",
		FilePath: "/private-transcript", Files: []string{"private-file"}, Title: "private-title",
		Turns: []SessionTurn{{Role: "user", Text: "hello", Files: []string{"private-file"}}}}
	raw, err := json.Marshal(compactSession(rec))
	if err != nil || strings.Contains(string(raw), "private-") || !strings.Contains(string(raw), "hello") {
		t.Fatalf("synced conversation: %s, err %v", raw, err)
	}
}

func TestOldVectorRefreshCannotRepublishRevokedSources(t *testing.T) {
	a := newApp(t.TempDir())
	t.Cleanup(a.scans.Wait)
	dir := t.TempDir()
	writeSession(t, dir, "s", "/work/project", "archipelago", "notes", t0)
	initSearch(t, a, configSpec{SessionDirs: dir, Semantic: semanticHash})
	a.vec.afterCommit = func() {
		initSearch(t, a, configSpec{Semantic: semanticHash})
	}
	if err := a.vec.refresh(context.Background(), a.scanState(), nil); err != nil {
		t.Fatal(err)
	}
	if n := openVectorIndex(a.db().dir, a.vec.index().emb).stats().Sessions; n != 0 {
		t.Errorf("an old refresh wrote %d sessions after revocation", n)
	}
}

func TestSyncDropsRemovedSessions(t *testing.T) {
	tf := newTestFleet(t)
	tf.f.syncAll(context.Background())
	if c := tf.f.loadCache("m-1a2b"); c == nil || len(c.Sessions) != 2 {
		t.Fatal("missing first sync")
	}
	tf.nodes.workers["m-1a2b"].configure(configSpec{})
	tf.f.syncAll(context.Background())
	if c := tf.f.loadCache("m-1a2b"); c == nil || len(c.Sessions) != 0 {
		t.Fatal("removed sessions remain in the offline cache")
	}
}

func TestSyncRetainsOfflineSessionsWhenScanIsIncomplete(t *testing.T) {
	tf := newTestFleet(t)
	tf.f.syncAll(context.Background())
	before := tf.f.loadCache("m-1a2b")
	if before == nil || len(before.Sessions) != 2 {
		t.Fatalf("missing initial sync: %+v", before)
	}
	missingDir := filepath.Join(t.TempDir(), "unmounted")
	tf.nodes.workers["m-1a2b"].configure(configSpec{SessionDirs: missingDir})
	tf.f.syncAll(context.Background())
	after := tf.f.loadCache("m-1a2b")
	if after == nil || len(after.Sessions) != 2 {
		t.Fatalf("incomplete scan dropped cached sessions: %+v", after)
	}
}

func TestCompactSessionPreservesSearchMetadataAndErrorMarkers(t *testing.T) {
	rec := &SessionRecord{
		SessionID:  "err-sess",
		CWD:        "/private-work",
		Branch:     "private-branch",
		FilePath:   "/private-transcript",
		Files:      []string{"private-file"},
		Title:      "Debug error",
		TurnCount:  5,
		ToolCalls:  3,
		ErrorCount: 2,
		Turns: []SessionTurn{
			{Line: 1, Role: "user", Text: "why did tests fail?", At: t0},
			{Line: 2, Role: "tool", IsTool: true, IsError: true, ErrorKind: "command_or_test_failure", ToolName: "bash", Text: "exit status 1"},
			{Line: 3, Role: "assistant", Text: "permission denied in handler", IsError: true, ErrorKind: "auth_or_permission", At: t0.Add(time.Second)},
		},
	}
	compact := compactSession(rec)
	if compact.TurnCount != 5 || compact.ToolCalls != 3 || compact.ErrorCount != 2 {
		t.Fatalf("aggregates lost on compact: %+v", compact)
	}
	if len(compact.Turns) != 2 || !compact.Turns[1].IsError || compact.Turns[1].ErrorKind != "auth_or_permission" {
		t.Fatalf("turn error markers lost on compact: %+v", compact.Turns)
	}
	prog, err := CompileProgram(CompileInput{Query: "permission", Scope: "errors"})
	if err != nil {
		t.Fatal(err)
	}
	if res := executeSessions(&State{}, []*SessionRecord{compact}, statsOf([]*SessionRecord{compact}), prog, t0); len(res.Hits) != 1 || res.Hits[0].ErrorCount != 2 || res.Hits[0].ToolCalls != 3 {
		t.Fatalf("compacted error session did not match scope=errors: %+v", res.Hits)
	}
}

func TestPinnedProjectRefusesAmbiguousWorkspaces(t *testing.T) {
	dir := t.TempDir()
	writeSession(t, dir, "a", "/one/project", "archipelago", "first", t0)
	writeSession(t, dir, "b", "/two/project", "archipelago", "second", t0)
	worker := newNodeWorker(t.TempDir(), configSpec{SessionDirs: dir})
	prog, err := CompileProgram(CompileInput{Query: "archipelago", Scope: "conversation"})
	if err != nil {
		t.Fatal(err)
	}
	pinned := pinProgram(prog, "conversation", projectKey("project"))
	sessions, _ := loadSessions(worker.state())
	for _, set := range [][]*SessionRecord{sessions, worker.index(indexParams{}).Sessions} {
		if len(set) != 2 {
			t.Fatal("missing fixture")
		}
		if hits := executeSessions(&State{}, set, statsOf(set), pinned, t0).Hits; len(hits) != 0 {
			t.Error("same project name read two different workspaces")
		}
	}
}
