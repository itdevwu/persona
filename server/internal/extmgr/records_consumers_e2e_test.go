package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// These are the D2 release gates from the formal top-level Program binaries:
// real stdio, production Manager initialization/storage callbacks, real
// PostgreSQL and a fresh process using the same installation and records.
// They never substitute an in-memory store.

var healthUndoActionPattern = regexp.MustCompile(`"key":"([0-9a-f]{8}-[0-9a-f-]{27,})"`)

type recordConsumerHarness struct {
	t        *testing.T
	manager  *Manager
	database *db.DB
	id       string
	binary   string
	dir      string
	proc     *host.Proc
}

func newRecordConsumerHarness(t *testing.T, id, extensionDir string) *recordConsumerHarness {
	t.Helper()
	database := storagePostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cleanupRecordConsumerRows(ctx, database, id)

	manager := newTestManager(t)
	manager.store, manager.opts.Store = database, database
	startTestExtensions(t, manager)

	dir := shortTempDir(t)
	binary := filepath.Join(dir, id)
	buildCtx, stopBuild := context.WithTimeout(t.Context(), 3*time.Minute)
	defer stopBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", binary, ".")
	build.Dir, build.Env = extensionDir, append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build formal %s Program: %v\n%s", id, err, out)
	}
	manifestRaw, err := exec.CommandContext(ctx, binary, "manifest").Output()
	if err != nil {
		t.Fatalf("read %s manifest: %v", id, err)
	}
	packaged, err := extension.PackagedManifest(manifestRaw, false)
	if err != nil {
		t.Fatalf("package %s manifest: %v", id, err)
	}
	var parsed extension.Manifest
	if err := json.Unmarshal(packaged, &parsed); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := extension.Record{
		ID: id, Source: extension.SourceInstalled, Version: parsed.Version, Manifest: packaged,
		Enabled: true, InstalledAt: at, UpdatedAt: at, Granted: parsed.Permissions,
	}
	if err := database.PutExtension(ctx, row); err != nil {
		t.Fatalf("install %s: %v", id, err)
	}
	if err := manager.extensions.reg.Load(ctx); err != nil {
		t.Fatal(err)
	}

	h := &recordConsumerHarness{t: t, manager: manager, database: database, id: id, binary: binary, dir: dir}
	t.Cleanup(func() {
		h.stop()
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupRecordConsumerRows(cleanup, database, id)
	})
	h.restart()
	return h
}

func (h *recordConsumerHarness) restart() {
	h.t.Helper()
	h.stop()
	p := h.manager.extensions.reg.SnapshotExact(h.id)
	if p == nil {
		h.t.Fatalf("%s is not registered", h.id)
	}
	hp := &hubExtension{id: h.id}
	spec, err := h.manager.extensions.specOf(tContext(h.t), p, hp)
	if err != nil {
		h.t.Fatal(err)
	}
	spec.Command, spec.Args, spec.Dir = h.binary, nil, h.dir
	spec.CleanEnv, spec.OnCall, spec.Startup = true, true, false
	process := host.Start(tContext(h.t), spec)
	hp.proc = process
	h.manager.extensions.mu.Lock()
	h.manager.extensions.byID[h.id] = hp
	h.manager.extensions.mu.Unlock()
	h.proc = process
}

func (h *recordConsumerHarness) stop() {
	if h.proc != nil {
		h.proc.Stop()
		h.proc = nil
	}
}

func tContext(t *testing.T) context.Context { return t.Context() }

func (h *recordConsumerHarness) call(method string, params any, out any) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), 45*time.Second)
	defer cancel()
	return h.proc.Call(ctx, method, params, out)
}

func (h *recordConsumerHarness) render(contribution, state string) (*wire.View, error) {
	var view wire.View
	err := h.call("ui.render", wire.UIParams{
		Contribution: contribution, Placement: "extension_page", UIVersion: 6, Locale: "en", State: state,
	}, &view)
	return &view, err
}

func (h *recordConsumerHarness) action(contribution, state, action string, values map[string]string) (*wire.ActionResult, error) {
	var result wire.ActionResult
	err := h.call("ui.action", wire.UIParams{
		Contribution: contribution, Placement: "extension_page", UIVersion: 6, Locale: "en",
		State: state, Action: action, Values: values,
	}, &result)
	return &result, err
}

func (h *recordConsumerHarness) recordCount(collection string) int {
	h.t.Helper()
	var count int
	err := h.database.QueryRow(tContext(h.t), `SELECT count(*) FROM extension_records r
		JOIN extension_storage_spaces s ON s.id=r.space_id
		WHERE s.plugin=$1 AND r.collection=$2`, h.id, collection).Scan(&count)
	if err != nil {
		h.t.Fatal(err)
	}
	return count
}

func (h *recordConsumerHarness) highSeq(collection string) int64 {
	h.t.Helper()
	var high int64
	err := h.database.QueryRow(tContext(h.t), `SELECT coalesce((SELECT h.high_seq FROM extension_record_heads h
		JOIN extension_storage_spaces s ON s.id=h.space_id
		WHERE s.plugin=$1 AND h.collection=$2),0)`, h.id, collection).Scan(&high)
	if err != nil {
		h.t.Fatal(err)
	}
	return high
}

func TestHealthProgramRecordsReadUndoAndRestartPostgres(t *testing.T) {
	h := newRecordConsumerHarness(t, "health", "../../../extensions/health")
	root := `{"page":"intake","kind":"water"}`
	if _, err := h.action(homeUIForRecordsE2E, root, "log", map[string]string{"amount": "250"}); err != nil {
		t.Fatalf("record water through formal Program: %v", err)
	}
	view, err := h.render(homeUIForRecordsE2E, root)
	if err != nil {
		t.Fatalf("read intake after write: %v", err)
	}
	undo := firstHealthUndoAction(t, view)

	h.restart()
	view, err = h.render(homeUIForRecordsE2E, root)
	if err != nil {
		t.Fatalf("read intake after process restart: %v", err)
	}
	if after := firstHealthUndoAction(t, view); after != undo {
		t.Fatalf("restart changed active entry/undo identity: %q != %q", after, undo)
	}
	if _, err := h.action(homeUIForRecordsE2E, root, undo, nil); err != nil {
		t.Fatalf("undo persisted entry: %v", err)
	}
	firstHigh := h.highSeq("entries")
	if firstHigh == 0 {
		t.Fatal("undo did not advance the entries collection")
	}
	if _, err := h.action(homeUIForRecordsE2E, root, undo, nil); err != nil {
		t.Fatalf("repeated undo must be an idempotent success: %v", err)
	}
	if secondHigh := h.highSeq("entries"); secondHigh != firstHigh {
		t.Fatalf("repeated undo advanced high sequence: %d -> %d", firstHigh, secondHigh)
	}
}

func firstHealthUndoAction(t *testing.T, view *wire.View) string {
	t.Helper()
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	match := healthUndoActionPattern.FindSubmatch(raw)
	if len(match) != 2 {
		t.Fatalf("rendered intake has no active-entry undo action: %s", raw)
	}
	return "undo:" + string(match[1])
}

func TestCapturesProgramSaveReplayInboxActiveAndRestartPostgres(t *testing.T) {
	h := newRecordConsumerHarness(t, "captures", "../../../extensions/captures")
	const operation = "e2e-operation-0001"
	const note = "durable capture e2e marker"
	state := `{"operation":"` + operation + `"}`
	values := map[string]string{"note": note}

	for attempt := 0; attempt < 2; attempt++ {
		if _, err := h.action("inbox", state, "save", values); err != nil {
			t.Fatalf("save/replay capture attempt %d: %v", attempt+1, err)
		}
	}
	if got := h.recordCount("captures"); got != 1 {
		t.Fatalf("capture rows after replay = %d, want 1", got)
	}
	if got := h.recordCount("operations"); got != 1 {
		t.Fatalf("operation index rows = %d, want 1", got)
	}
	if got := h.recordCount("active"); got != 1 {
		t.Fatalf("active projection rows = %d, want 1", got)
	}

	h.restart()
	if _, err := h.action("inbox", state, "save", values); err != nil {
		t.Fatalf("save replay after process restart: %v", err)
	}
	view, err := h.render("inbox", "")
	if err != nil {
		t.Fatalf("read inbox after restart: %v", err)
	}
	raw, _ := json.Marshal(view)
	if !strings.Contains(string(raw), `"capture-waiting"`) || !strings.Contains(string(raw), "1 waiting") {
		t.Fatalf("inbox did not read the persisted active projection: %s", raw)
	}
	if _, err := h.render("active", ""); err != nil {
		t.Fatalf("read active projection after restart: %v", err)
	}
	if got := h.recordCount("captures"); got != 1 {
		t.Fatalf("capture rows after restart replay = %d, want 1", got)
	}
}

const homeUIForRecordsE2E = "home"

func cleanupRecordConsumerRows(ctx context.Context, database *db.DB, id string) {
	_ = database.Transaction(ctx, func(tx pgx.Tx) error {
		statements := []string{
			`DELETE FROM extension_record_batches WHERE space_id IN
				(SELECT id FROM extension_storage_spaces WHERE plugin=$1 OR extension_key=$1)`,
			`DELETE FROM extension_record_heads WHERE space_id IN
				(SELECT id FROM extension_storage_spaces WHERE plugin=$1 OR extension_key=$1)`,
			`DELETE FROM extension_storage_spaces WHERE plugin=$1 OR extension_key=$1`,
			`DELETE FROM plugins WHERE id=$1`,
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement, id); err != nil {
				return err
			}
		}
		return nil
	})
}
