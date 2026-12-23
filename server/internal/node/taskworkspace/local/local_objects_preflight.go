package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

const (
	// localObjectPreflightTimeout bounds one offline missing-object preflight so
	// a broken or huge local store cannot stall task preparation for minutes.
	localObjectPreflightTimeout = 15 * time.Second
	// localObjectPreflightNegTTL caches confirmed missing-object preflight
	// failures across a burst of preparations for the same (commonDir, commit).
	// Entries also invalidate immediately whenever the local object store changes.
	localObjectPreflightNegTTL   = 10 * time.Second
	localObjectPreflightMaxCache = 256
	// missingObjectPreflightSummary is a fixed, path- and OID-free diagnostic
	// recognized by managedworkspace.MissingObjectDiagnostic.
	missingObjectPreflightSummary = "missing object"
)

type localObjectPreflightKey struct {
	commonDir string
	commit    string
}

type localObjectPreflightProbe struct {
	code          string
	stderrSummary string
	missingOID    string
}

type localObjectPreflightResult struct {
	code          string
	stderrSummary string
	coalesced     bool
}

type localObjectPreflightFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	probe   localObjectPreflightProbe
}

type localObjectStoreFingerprint struct {
	packDirExists bool
	packDigest    [32]byte
	altExists     bool
	altSize       int64
	altModNano    int64
}

type localObjectPreflightNegEntry struct {
	expiresAt     time.Time
	stderrSummary string
	missingOID    string
	fingerprint   localObjectStoreFingerprint
}

// localObjectPreflightCoordinator coalesces concurrent offline missing-object
// checks for the same (commonDir, commit) and caches short-lived negative
// outcomes until either the TTL expires or the local object store changes.
// Its zero value is ready to use.
type localObjectPreflightCoordinator struct {
	mu       sync.Mutex
	flights  map[localObjectPreflightKey]*localObjectPreflightFlight
	negCache map[localObjectPreflightKey]localObjectPreflightNegEntry

	// Test hooks (nil / zero in production).
	now          func() time.Time
	timeout      time.Duration
	negTTL       time.Duration
	runPreflight func(ctx context.Context, commonDir, commit string) localObjectPreflightProbe
	onWaiterJoin func(waiters int)
}

func (c *localObjectPreflightCoordinator) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *localObjectPreflightCoordinator) preflightTimeout() time.Duration {
	if c.timeout > 0 {
		return c.timeout
	}
	return localObjectPreflightTimeout
}

func (c *localObjectPreflightCoordinator) negativeTTL() time.Duration {
	if c.negTTL > 0 {
		return c.negTTL
	}
	return localObjectPreflightNegTTL
}

func (c *localObjectPreflightCoordinator) check(
	ctx context.Context,
	n *Service,
	workspaceID, opID, commonDir, commit string,
) localObjectPreflightResult {
	if err := ctx.Err(); err != nil {
		return localObjectPreflightResult{
			code:          "inspection_failed",
			stderrSummary: managedworkspace.GitFailureSummary("", errors.Is(err, context.DeadlineExceeded)),
		}
	}
	key := localObjectPreflightKey{commonDir: commonDir, commit: commit}

	c.mu.Lock()
	now := c.clock()
	if entry, ok := c.negCache[key]; ok {
		if now.Before(entry.expiresAt) {
			c.mu.Unlock()
			if entry.stillMissing(commonDir) {
				return localObjectPreflightResult{
					code:          "local_objects_missing",
					stderrSummary: entry.stderrSummary,
					coalesced:     true,
				}
			}
			c.mu.Lock()
			if cur, exists := c.negCache[key]; exists && cur.expiresAt.Equal(entry.expiresAt) && cur.missingOID == entry.missingOID {
				delete(c.negCache, key)
			}
		} else {
			delete(c.negCache, key)
		}
	}

	if flight, running := c.flights[key]; running {
		flight.waiters++
		waiters := flight.waiters
		onJoin := c.onWaiterJoin
		c.mu.Unlock()
		if onJoin != nil {
			onJoin(waiters)
		}
		return c.waitFlight(ctx, flight, true)
	}

	if c.flights == nil {
		c.flights = make(map[localObjectPreflightKey]*localObjectPreflightFlight)
	}
	// Detach from any single caller's cancellation so one waiter leaving a batch
	// does not abort the shared preflight for other still-waiting callers.
	// Cancel only when the last waiter departs or the bounded timeout elapses.
	flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.preflightTimeout())
	flight := &localObjectPreflightFlight{
		done:    make(chan struct{}),
		cancel:  cancel,
		waiters: 1,
	}
	c.flights[key] = flight
	runner := c.runPreflight
	c.mu.Unlock()

	go func() {
		defer cancel()
		var probe localObjectPreflightProbe
		if runner != nil {
			probe = runner(flightCtx, commonDir, commit)
		} else {
			probe = runLocalObjectPreflightGit(flightCtx, n, workspaceID, opID, commonDir, commit)
		}

		c.mu.Lock()
		flight.probe = probe
		if probe.code == "local_objects_missing" {
			if fp, ok := snapshotLocalObjectStore(commonDir, probe.missingOID); ok {
				c.storeNegativeLocked(key, localObjectPreflightNegEntry{
					expiresAt:     c.clock().Add(c.negativeTTL()),
					stderrSummary: probe.stderrSummary,
					missingOID:    probe.missingOID,
					fingerprint:   fp,
				})
			}
		} else if probe.code == "" {
			delete(c.negCache, key)
		}
		if c.flights[key] == flight {
			delete(c.flights, key)
		}
		close(flight.done)
		c.mu.Unlock()
	}()

	return c.waitFlight(ctx, flight, false)
}

func (c *localObjectPreflightCoordinator) waitFlight(
	ctx context.Context,
	flight *localObjectPreflightFlight,
	joined bool,
) localObjectPreflightResult {
	var waitedErr error
	select {
	case <-flight.done:
	case <-ctx.Done():
		waitedErr = ctx.Err()
	}

	c.mu.Lock()
	flight.waiters--
	if flight.waiters == 0 {
		flight.cancel()
	}
	probe := flight.probe
	c.mu.Unlock()

	if waitedErr != nil {
		return localObjectPreflightResult{
			code:          "inspection_failed",
			stderrSummary: managedworkspace.GitFailureSummary("", errors.Is(waitedErr, context.DeadlineExceeded)),
		}
	}
	return localObjectPreflightResult{
		code:          probe.code,
		stderrSummary: probe.stderrSummary,
		coalesced:     joined,
	}
}

func (c *localObjectPreflightCoordinator) storeNegativeLocked(key localObjectPreflightKey, entry localObjectPreflightNegEntry) {
	if c.negCache == nil {
		c.negCache = make(map[localObjectPreflightKey]localObjectPreflightNegEntry)
	}
	if len(c.negCache) >= localObjectPreflightMaxCache {
		now := c.clock()
		for k, v := range c.negCache {
			if !now.Before(v.expiresAt) {
				delete(c.negCache, k)
			}
		}
		if len(c.negCache) >= localObjectPreflightMaxCache {
			var oldestKey localObjectPreflightKey
			var oldestTime time.Time
			first := true
			for k, v := range c.negCache {
				if first || v.expiresAt.Before(oldestTime) {
					oldestKey, oldestTime, first = k, v.expiresAt, false
				}
			}
			if !first {
				delete(c.negCache, oldestKey)
			}
		}
	}
	c.negCache[key] = entry
}

func (e localObjectPreflightNegEntry) stillMissing(commonDir string) bool {
	cur, ok := snapshotLocalObjectStore(commonDir, e.missingOID)
	return ok && cur == e.fingerprint
}

// snapshotLocalObjectStore captures a lightweight fingerprint of the local Git
// object store for missingOID: the loose object must remain absent, and the
// pack directory entries and alternates file must remain unchanged. Any fetch
// writing a packfile or any restore of the loose object invalidates the cache.
func snapshotLocalObjectStore(commonDir, missingOID string) (localObjectStoreFingerprint, bool) {
	if commonDir == "" || !isPreflightHexOID(missingOID) {
		return localObjectStoreFingerprint{}, false
	}
	loosePath := filepath.Join(commonDir, "objects", missingOID[:2], missingOID[2:])
	if _, err := os.Lstat(loosePath); !errors.Is(err, os.ErrNotExist) {
		return localObjectStoreFingerprint{}, false
	}
	var fp localObjectStoreFingerprint
	packDir := filepath.Join(commonDir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	switch {
	case err == nil:
		fp.packDirExists = true
		h := sha256.New()
		var buf [16]byte
		for _, entry := range entries {
			info, ierr := entry.Info()
			if ierr != nil {
				return localObjectStoreFingerprint{}, false
			}
			h.Write([]byte(entry.Name()))
			h.Write([]byte{0})
			binary.LittleEndian.PutUint64(buf[0:8], uint64(info.Size()))
			binary.LittleEndian.PutUint64(buf[8:16], uint64(info.ModTime().UnixNano()))
			h.Write(buf[:])
		}
		copy(fp.packDigest[:], h.Sum(nil))
	case errors.Is(err, os.ErrNotExist):
		fp.packDirExists = false
	default:
		return localObjectStoreFingerprint{}, false
	}
	altPath := filepath.Join(commonDir, "objects", "info", "alternates")
	if info, err := os.Lstat(altPath); err == nil {
		fp.altExists = true
		fp.altSize = info.Size()
		fp.altModNano = info.ModTime().UnixNano()
	} else if !errors.Is(err, os.ErrNotExist) {
		return localObjectStoreFingerprint{}, false
	}
	return fp, true
}

// runLocalObjectPreflightGit checks offline whether all objects reachable from
// commit's tree exist in commonDir. It uses `--quiet --missing=print` instead of
// `--missing=error` because `--missing=error` under GIT_NO_LAZY_FETCH=1 invokes
// Git's promisor pack full-history scan (is_promisor_object), which can burn
// ~100s on large partial clones. With `--quiet --missing=print`, present objects
// produce no output and the first `?<oid>` line aborts the subprocess at once.
func runLocalObjectPreflightGit(
	ctx context.Context,
	n *Service,
	workspaceID, opID, commonDir, commit string,
) localObjectPreflightProbe {
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	args := []string{"rev-list", "--objects", "--no-walk", "--quiet", "--missing=print", commit, "--"}
	cmd := exec.CommandContext(cmdCtx, "git", append([]string{
		"-C", commonDir, "--no-pager",
		"-c", "core.quotepath=off", "-c", "core.fsmonitor=false", "-c", "gc.auto=0",
	}, args...)...)
	cmd.Env = append(taskworkspace.GitEnv(os.Environ()),
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_GRAFT_FILE="+os.DevNull,
	)
	cmd.WaitDelay = time.Second

	stderr := osproc.NewBoundedOutput(0, managedworkspace.GitStderrTail)
	scanner := &firstMissingObjectWriter{onMissing: cancel}
	cmd.Stdout = scanner
	cmd.Stderr = stderr

	err := cmd.Run()
	scanner.finish()
	if scanner.missingOID != "" {
		return localObjectPreflightProbe{
			code:          "local_objects_missing",
			stderrSummary: missingObjectPreflightSummary,
			missingOID:    scanner.missingOID,
		}
	}
	if err != nil {
		timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
		cause := err
		if timedOut {
			cause = ctx.Err()
		}
		summary := managedworkspace.GitFailureSummary(stderr.String(), timedOut)
		if n != nil {
			n.logGitFailure("task workspace", args, workspaceID, opID, ctx.Err(), cause, stderr.String())
		}
		if managedworkspace.MissingObjectDiagnostic(summary) != "" {
			return localObjectPreflightProbe{
				code:          "local_objects_missing",
				stderrSummary: summary,
			}
		}
		return localObjectPreflightProbe{
			code:          "inspection_failed",
			stderrSummary: summary,
		}
	}
	return localObjectPreflightProbe{}
}

// firstMissingObjectWriter scans `git rev-list --quiet --missing=print` stdout
// in bounded memory and cancels the command on the very first `?<oid>` line.
type firstMissingObjectWriter struct {
	buf        []byte
	skipLine   bool
	missingOID string
	onMissing  func()
}

const maxMissingObjectLineBytes = 128

func (w *firstMissingObjectWriter) Write(p []byte) (int, error) {
	n := len(p)
	if w.missingOID != "" {
		return n, nil
	}
	for len(p) > 0 && w.missingOID == "" {
		nl := bytes.IndexByte(p, '\n')
		if nl < 0 {
			if !w.skipLine {
				if len(w.buf)+len(p) > maxMissingObjectLineBytes {
					w.buf = w.buf[:0]
					w.skipLine = true
				} else {
					w.buf = append(w.buf, p...)
				}
			}
			break
		}
		if !w.skipLine {
			if len(w.buf)+nl <= maxMissingObjectLineBytes {
				w.buf = append(w.buf, p[:nl]...)
				w.checkLine(string(w.buf))
			}
		}
		w.buf = w.buf[:0]
		w.skipLine = false
		p = p[nl+1:]
	}
	return n, nil
}

func (w *firstMissingObjectWriter) finish() {
	if w.missingOID == "" && !w.skipLine && len(w.buf) > 0 {
		w.checkLine(string(w.buf))
	}
	w.buf = w.buf[:0]
}

func (w *firstMissingObjectWriter) checkLine(line string) {
	rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "?")
	if !ok {
		return
	}
	oid, _, _ := strings.Cut(rest, " ")
	if !isPreflightHexOID(oid) {
		return
	}
	w.missingOID = strings.ToLower(oid)
	if w.onMissing != nil {
		w.onMissing()
	}
}

func isPreflightHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func (n *Service) preflightLocalObjects(
	ctx context.Context,
	workspaceID, opID, commonDir, commit string,
) localObjectPreflightResult {
	if n != nil && n.state != nil {
		return n.state.localObjectPreflights.check(ctx, n, workspaceID, opID, commonDir, commit)
	}
	var fallback localObjectPreflightCoordinator
	return fallback.check(ctx, n, workspaceID, opID, commonDir, commit)
}

func (e *Executor) preflightLocalObjects(ctx context.Context, r *taskworkspace.Instance) string {
	res := e.n.preflightLocalObjects(ctx, e.journal.WorkspaceID, e.journal.OperationID, r.CommonDir, r.ResolvedCommit)
	e.lastPreflightCoalesced = res.coalesced
	if res.code != "" {
		e.journal.LastGitStderrSummary = res.stderrSummary
	}
	return res.code
}
