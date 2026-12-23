package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func buildLocalPrepareRequest(t *testing.T, ctx context.Context, s *Service, repo, todoID, wsID, opID string) taskworkspace.Request {
	t.Helper()
	rawSrc, err := json.Marshal(taskworkspace.LocalSourceRequest{Cwd: repo})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.WorkspaceLocalSource(ctx, rawSrc)
	if err != nil {
		t.Fatal(err)
	}
	src := res.(taskworkspace.LocalSource)
	if src.Error != "" || src.Repository == nil {
		t.Fatalf("local source = %+v", src)
	}
	snap, err := repository.LocalSnapshot("example", todoID, *src.Repository)
	if err != nil {
		t.Fatal(err)
	}
	source := workspacenaming.Source{
		Manager: "example", TodoID: todoID, MachineID: "node_example", Title: "Example " + todoID,
		PlannedAt: time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC), Timezone: "UTC",
		Rules: workspacenaming.Defaults(), Layout: repository.LayoutRoot, Repositories: snap,
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: s.home, PersonaHome: s.dir})
	if preview.Plan == nil {
		t.Fatalf("resolve plan failed: %+v", preview)
	}
	return taskworkspace.Request{WorkspaceID: wsID, OperationID: opID, Plan: *preview.Plan}
}

func TestLocalObjectPreflightCoalescesConcurrentBatchAndCachesNegative(t *testing.T) {
	home := workspaceTemp(t)
	var logMu sync.Mutex
	var logBuf bytes.Buffer
	logger := log.New(&syncBuffer{mu: &logMu, buf: &logBuf}, "", 0)
	s := testService(&Service{home: home, dir: filepath.Join(home, ".persona"), logger: logger})

	upstream := initLocalTestRepo(t, "trunk")
	workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
	workspaceGit(t, upstream, "config", "uploadpack.allowAnySHA1InWant", "true")
	blobOID := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD:file.txt"))

	repo := filepath.Join(workspaceTemp(t), "partial-batch-repo")
	workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
	workspaceGit(t, repo, "config", "remote.origin.promisor", "true")
	workspaceGit(t, repo, "config", "remote.origin.partialclonefilter", "blob:none")

	missing := func() bool {
		return strings.Contains(workspaceGit(t, repo, "rev-list", "--objects", "--no-walk", "--missing=print", "HEAD"), "?"+blobOID)
	}
	if !missing() {
		t.Fatal("fixture must lack checkout blob")
	}

	const batchSize = 4
	var probeCalls atomic.Int32
	inProbe := make(chan struct{})
	releaseProbe := make(chan struct{})
	allJoined := make(chan struct{})
	var joinedOnce sync.Once
	s.state.localObjectPreflights.onWaiterJoin = func(waiters int) {
		if waiters == batchSize {
			joinedOnce.Do(func() { close(allJoined) })
		}
	}
	s.state.localObjectPreflights.runPreflight = func(ctx context.Context, commonDir, commit string) localObjectPreflightProbe {
		call := probeCalls.Add(1)
		if call == 1 {
			close(inProbe)
			<-releaseProbe
		}
		return runLocalObjectPreflightGit(ctx, s, "", "", commonDir, commit)
	}

	ctx := i18n.With(t.Context(), i18n.En)
	reqs := make([]taskworkspace.Request, batchSize)
	for i := range batchSize {
		reqs[i] = buildLocalPrepareRequest(t, ctx, s, repo,
			fmt.Sprintf("todo_batch_%d", i),
			fmt.Sprintf("ws_batch_%d", i),
			fmt.Sprintf("op_batch_%d", i))
	}

	results := make([]taskworkspace.Record, batchSize)
	errs := make([]error, batchSize)
	var wg sync.WaitGroup
	// Launch the first caller so it enters the singleflight probe, then launch the
	// rest concurrently so every sibling joins the same in-flight preflight.
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, _ := json.Marshal(reqs[0])
		out, err := s.Execute(ctx, "prepare", raw, nil)
		errs[0] = err
		if err == nil {
			results[0] = out.(taskworkspace.Record)
		}
	}()
	<-inProbe
	for i := 1; i < batchSize; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, _ := json.Marshal(reqs[idx])
			out, err := s.Execute(ctx, "prepare", raw, nil)
			errs[idx] = err
			if err == nil {
				results[idx] = out.(taskworkspace.Record)
			}
		}(i)
	}
	waitTimer := time.NewTimer(5 * time.Second)
	defer waitTimer.Stop()
	select {
	case <-allJoined:
	case <-waitTimer.C:
		t.Fatal("timed out waiting for concurrent batch callers to join preflight")
	}
	close(releaseProbe)
	wg.Wait()

	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("concurrent batch ran %d underlying preflight checks, want 1", got)
	}
	for i := range batchSize {
		if errs[i] != nil {
			t.Fatalf("task %d Execute error: %v", i, errs[i])
		}
		got := results[i]
		if got.Error == nil || got.Error.Code != "local_objects_missing" || got.Error.Stage != "worktree" {
			t.Fatalf("task %d unexpected record: %+v", i, got)
		}
		if !strings.Contains(got.Error.Reason, "partialclonefilter=blob:none") {
			t.Errorf("task %d missing partial-clone guidance: %s", i, got.Error.Reason)
		}
		if tip, err := managedworkspace.RefTip(ctx, repo, "refs/heads/"+reqs[i].Plan.Repositories[0].TaskBranch); err != nil || tip != "" {
			t.Fatalf("task %d preflight left task branch %q: %v", i, tip, err)
		}
	}
	if !missing() {
		t.Fatal("prepare fetched from remote despite offline boundary")
	}

	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logged, "outcome_code=task_workspace_local_objects_missing") {
		t.Fatalf("node prepare log missing structured outcome_code:\n%s", logged)
	}
	if !strings.Contains(logged, "coalesced=true") {
		t.Fatalf("node prepare log missing coalesced=true for joined callers:\n%s", logged)
	}

	// A follow-up prepare within TTL hits the negative cache with zero extra Git probes.
	cachedReq := buildLocalPrepareRequest(t, ctx, s, repo, "todo_batch_cached", "ws_batch_cached", "op_batch_cached")
	rawCached, _ := json.Marshal(cachedReq)
	cachedOut, err := s.Execute(ctx, "prepare", rawCached, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec := cachedOut.(taskworkspace.Record); rec.Error == nil || rec.Error.Code != "local_objects_missing" {
		t.Fatalf("cached prepare = %+v, want local_objects_missing", rec)
	}
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("negative cache miss within TTL: probeCalls = %d, want 1", got)
	}

	// Hydrate via the emitted command; the local object-store fingerprint must
	// invalidate the negative cache immediately without waiting for TTL expiry.
	reason := results[0].Error.Reason
	start := strings.Index(reason, "cd ")
	end := strings.Index(reason[start:], ";")
	if start < 0 || end < 0 {
		t.Fatalf("could not extract hydration command from reason: %q", reason)
	}
	hydrateCmd := reason[start : start+end]
	cmd := exec.Command("sh", "-c", hydrateCmd)
	cmd.Env = taskworkspace.GitEnv(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("emitted hydration command failed: %v\ncmd: %s\nout: %s", err, hydrateCmd, out)
	}
	if missing() {
		t.Fatal("blob still missing after batch hydration")
	}

	rawRetry, _ := json.Marshal(reqs[0])
	retryOut, err := s.Execute(ctx, "prepare", rawRetry, nil)
	if err != nil {
		t.Fatal(err)
	}
	if retry := retryOut.(taskworkspace.Record); retry.Error != nil || retry.State != "ready" {
		t.Fatalf("retry after hydration failed: %+v", retry)
	}
	if got := probeCalls.Load(); got != 2 {
		t.Fatalf("expected 1 fresh probe after hydration invalidation, got %d", got)
	}
}

func TestLocalObjectPreflightNegativeCacheExpiresByTTL(t *testing.T) {
	home := workspaceTemp(t)
	s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	upstream := initLocalTestRepo(t, "trunk")
	workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
	repo := filepath.Join(workspaceTemp(t), "ttl-partial")
	workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
	commit := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD"))
	commonDir := filepath.Join(repo, ".git")

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s.state.localObjectPreflights.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	s.state.localObjectPreflights.negTTL = 5 * time.Second

	var probeCalls atomic.Int32
	s.state.localObjectPreflights.runPreflight = func(ctx context.Context, common, cmt string) localObjectPreflightProbe {
		probeCalls.Add(1)
		return runLocalObjectPreflightGit(ctx, s, "", "", common, cmt)
	}

	res1 := s.preflightLocalObjects(t.Context(), "ws1", "op1", commonDir, commit)
	if res1.code != "local_objects_missing" || res1.coalesced {
		t.Fatalf("first check = %+v", res1)
	}
	res2 := s.preflightLocalObjects(t.Context(), "ws2", "op2", commonDir, commit)
	if res2.code != "local_objects_missing" || !res2.coalesced || probeCalls.Load() != 1 {
		t.Fatalf("within TTL check = %+v, calls=%d", res2, probeCalls.Load())
	}

	clockMu.Lock()
	now = now.Add(6 * time.Second)
	clockMu.Unlock()

	res3 := s.preflightLocalObjects(t.Context(), "ws3", "op3", commonDir, commit)
	if res3.code != "local_objects_missing" || res3.coalesced || probeCalls.Load() != 2 {
		t.Fatalf("after TTL check = %+v, calls=%d", res3, probeCalls.Load())
	}
}

func TestLocalObjectPreflightWaiterCancelDoesNotAbortBatch(t *testing.T) {
	var coord localObjectPreflightCoordinator
	inProbe := make(chan struct{})
	release := make(chan struct{})
	joined := make(chan struct{})
	var joinedOnce sync.Once
	coord.onWaiterJoin = func(waiters int) {
		if waiters == 2 {
			joinedOnce.Do(func() { close(joined) })
		}
	}
	var probeCalls atomic.Int32
	coord.runPreflight = func(ctx context.Context, _, _ string) localObjectPreflightProbe {
		probeCalls.Add(1)
		close(inProbe)
		select {
		case <-release:
			return localObjectPreflightProbe{
				code:          "local_objects_missing",
				stderrSummary: missingObjectPreflightSummary,
				missingOID:    strings.Repeat("a", 40),
			}
		case <-ctx.Done():
			return localObjectPreflightProbe{code: "inspection_failed", stderrSummary: "canceled"}
		}
	}

	ctx1, cancel1 := context.WithCancel(t.Context())
	res1Ch := make(chan localObjectPreflightResult, 1)
	go func() {
		res1Ch <- coord.check(ctx1, nil, "ws1", "op1", "/nonexistent", strings.Repeat("b", 40))
	}()
	<-inProbe

	res2Ch := make(chan localObjectPreflightResult, 1)
	go func() {
		res2Ch <- coord.check(t.Context(), nil, "ws2", "op2", "/nonexistent", strings.Repeat("b", 40))
	}()

	joinTimer := time.NewTimer(3 * time.Second)
	defer joinTimer.Stop()
	select {
	case <-joined:
	case <-joinTimer.C:
		t.Fatal("timed out waiting for second caller to join preflight")
	}

	// Caller 1 gives up; caller 2 must still finish with the shared flight result.
	cancel1()
	res1 := <-res1Ch
	if res1.code != "inspection_failed" {
		t.Fatalf("canceled waiter = %+v, want inspection_failed", res1)
	}
	close(release)
	res2 := <-res2Ch
	if res2.code != "local_objects_missing" || !res2.coalesced {
		t.Fatalf("surviving waiter = %+v, want coalesced local_objects_missing", res2)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("probeCalls = %d, want 1", probeCalls.Load())
	}
}

func TestLocalObjectPreflightConcurrentCompleteRepoSucceeds(t *testing.T) {
	home := workspaceTemp(t)
	s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	repo := initLocalTestRepo(t, "trunk")

	const batchSize = 3
	var probeCalls atomic.Int32
	inProbe := make(chan struct{})
	release := make(chan struct{})
	allJoined := make(chan struct{})
	var joinedOnce sync.Once
	s.state.localObjectPreflights.onWaiterJoin = func(waiters int) {
		if waiters == batchSize {
			joinedOnce.Do(func() { close(allJoined) })
		}
	}
	s.state.localObjectPreflights.runPreflight = func(ctx context.Context, commonDir, commit string) localObjectPreflightProbe {
		if probeCalls.Add(1) == 1 {
			close(inProbe)
			<-release
		}
		return runLocalObjectPreflightGit(ctx, s, "", "", commonDir, commit)
	}

	ctx := i18n.With(t.Context(), i18n.En)
	reqs := make([]taskworkspace.Request, batchSize)
	for i := range batchSize {
		reqs[i] = buildLocalPrepareRequest(t, ctx, s, repo,
			fmt.Sprintf("todo_ok_%d", i),
			fmt.Sprintf("ws_ok_%d", i),
			fmt.Sprintf("op_ok_%d", i))
	}

	results := make([]taskworkspace.Record, batchSize)
	errs := make([]error, batchSize)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, _ := json.Marshal(reqs[0])
		out, err := s.Execute(ctx, "prepare", raw, nil)
		errs[0] = err
		if err == nil {
			results[0] = out.(taskworkspace.Record)
		}
	}()
	<-inProbe
	for i := 1; i < batchSize; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, _ := json.Marshal(reqs[idx])
			out, err := s.Execute(ctx, "prepare", raw, nil)
			errs[idx] = err
			if err == nil {
				results[idx] = out.(taskworkspace.Record)
			}
		}(i)
	}
	joinTimer := time.NewTimer(5 * time.Second)
	defer joinTimer.Stop()
	select {
	case <-allJoined:
	case <-joinTimer.C:
		t.Fatal("timed out waiting for concurrent callers to join complete-repo preflight")
	}
	close(release)
	wg.Wait()

	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("complete repo concurrent batch ran %d preflights, want 1", got)
	}
	for i := range batchSize {
		if errs[i] != nil {
			t.Fatalf("task %d Execute error: %v", i, errs[i])
		}
		if results[i].Error != nil || results[i].State != "ready" {
			t.Fatalf("task %d unexpected record: %+v", i, results[i])
		}
	}
}

func TestLocalObjectPreflightTimeoutFastFailsWithoutCaching(t *testing.T) {
	var coord localObjectPreflightCoordinator
	coord.timeout = 40 * time.Millisecond
	var probeCalls atomic.Int32
	coord.runPreflight = func(ctx context.Context, _, _ string) localObjectPreflightProbe {
		probeCalls.Add(1)
		<-ctx.Done()
		return localObjectPreflightProbe{
			code:          "inspection_failed",
			stderrSummary: managedworkspace.GitFailureSummary("", true),
		}
	}

	res := coord.check(t.Context(), nil, "ws1", "op1", "/tmp/repo", strings.Repeat("c", 40))
	if res.code != "inspection_failed" || !strings.Contains(res.stderrSummary, "git command timed out") {
		t.Fatalf("timeout check = %+v, want inspection_failed with timeout summary", res)
	}
	// Transient timeouts must not populate the negative cache.
	res2 := coord.check(t.Context(), nil, "ws2", "op2", "/tmp/repo", strings.Repeat("c", 40))
	if res2.code != "inspection_failed" || probeCalls.Load() != 2 {
		t.Fatalf("second timeout check = %+v, probeCalls=%d (want 2)", res2, probeCalls.Load())
	}
}

func TestFirstMissingObjectWriterStopsOnFirstOID(t *testing.T) {
	oid1 := strings.Repeat("a1", 20)
	oid2 := strings.Repeat("b2", 32)
	canceled := 0
	w := &firstMissingObjectWriter{onMissing: func() { canceled++ }}
	// Split the first missing line across writes, followed by huge trailing output.
	if _, err := w.Write([]byte("?" + oid1[:12])); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(oid1[12:] + " path/with spaces.txt\n?" + oid2 + "\n")); err != nil {
		t.Fatal(err)
	}
	if w.missingOID != oid1 || canceled != 1 {
		t.Fatalf("got oid=%q canceled=%d, want %q and 1", w.missingOID, canceled, oid1)
	}

	// SHA-256 without trailing newline is picked up on finish().
	canceled2 := 0
	w2 := &firstMissingObjectWriter{onMissing: func() { canceled2++ }}
	_, _ = w2.Write([]byte("?" + oid2))
	w2.finish()
	if w2.missingOID != oid2 || canceled2 != 1 {
		t.Fatalf("sha256 got oid=%q canceled=%d, want %q and 1", w2.missingOID, canceled2, oid2)
	}
}

type syncBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
