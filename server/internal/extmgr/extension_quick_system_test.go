package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
)

func serveQuickExtensionForTest() {
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{
		ID: "example-quick", Version: "1.0.0",
		Namespaces: map[string]pserve.Handler{
			"shortcut": func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != "run" {
					return nil, pserve.UnknownMethod(method)
				}
				var p wire.ShortcutRunParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				q := p.Quick
				if q == nil || q.Caller == nil {
					return nil, fmt.Errorf("quick caller missing")
				}
				switch q.Mode {
				case wire.QuickModeSnapshot:
					return &wire.ShortcutResult{Quick: &wire.QuickResult{Snapshot: &wire.QuickSnapshot{
						ObservedAt: time.Now().UTC(), ValidUntil: time.Now().Add(time.Minute).UTC(),
						Metrics: []wire.QuickMetric{{ID: "water_today", Value: 250, Scale: 1, Unit: q.Caller.Role}},
						Options: []wire.QuickOption{},
					}}}, nil
				case wire.QuickModePrepare:
					return &wire.ShortcutResult{Quick: &wire.QuickResult{}}, nil
				case wire.QuickModeExecute, wire.QuickModeReceipt:
					return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: &wire.QuickReceipt{
						OperationID: q.OperationID, ReceiptID: "receipt-" + p.Contribution, Status: "committed",
						Duplicate: q.Mode == wire.QuickModeReceipt, ConfirmedAt: time.Now().UTC(),
					}}}, nil
				default:
					return nil, fmt.Errorf("mode")
				}
			},
		},
	})
}

func quickSystemPackage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=quick exec %q \"$@\"\n", self)
	if err := os.WriteFile(filepath.Join(dir, "bin", "quick"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":"example-quick","name":"Quick Example","version":"1.0.0",
		"engines":{"extension_protocol":1},"runtime":{"command":{%q:"bin/quick"}},"activation_events":["on_startup"],
		"contributes":{
		  "ui":[{"id":"home","title":"Home","placement":"nav_page"}],
		  "shortcuts":[
		    {"id":"water_today","title":"Today's water","quick":{"input_kind":"none","audience":"answer","sources":["watch","shortcut"]}},
		    {"id":"reminder_drink","title":"Drink","quick":{"input_kind":"none","audience":"full","sources":["notification"],"requires_occurrence":true}}
		  ]}}`, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestScopedQuickActionEndToEnd(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	_, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master,
		`{"source":"dir:`+quickSystemPackage(t)+`"}`)
	call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"]))
	waitLong(t, "quick extension ready", func() bool {
		hp := h.extensions.get("example-quick")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	watch := deviceToken("watch-quick", roleAnswer)
	phone := deviceToken("phone-quick", roleFull)

	_, legacyList := call(t, mux, "GET", "/api/v1/extensions/-/shortcuts", watch, "")
	if got := fmt.Sprint(legacyList); strings.Contains(got, "water_today") || strings.Contains(got, "reminder_drink") {
		t.Fatalf("legacy discovery must hide quick actions: %v", legacyList)
	}
	_, watchList := call(t, mux, "GET", "/api/v1/extensions/-/shortcuts?quick=1", watch, "")
	if got := fmt.Sprint(watchList); !strings.Contains(got, "water_today") || strings.Contains(got, "reminder_drink") {
		t.Fatalf("answer quick discovery = %v", watchList)
	}
	_, phoneList := call(t, mux, "GET", "/api/v1/extensions/-/shortcuts?quick=1", phone, "")
	if got := fmt.Sprint(phoneList); !(strings.Contains(got, "water_today") && strings.Contains(got, "reminder_drink")) {
		t.Fatalf("full quick discovery = %v", phoneList)
	}

	code, out := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		`{"quick":{"mode":"snapshot","caller":{"device_id":"forged","role":"full","source":"shortcut","installation":"forged","owner":"forged"}},"context":{"ui_version":4}}`)
	if code != 200 {
		t.Fatalf("snapshot: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	var result wire.ShortcutResult
	if err := json.Unmarshal(raw, &result); err != nil || result.Quick == nil || result.Quick.Snapshot == nil {
		t.Fatalf("snapshot result=%+v err=%v", out, err)
	}
	if unit := result.Quick.Snapshot.Metrics[0].Unit; unit != roleAnswer {
		t.Fatalf("plugin saw role %q, want authenticated answer", unit)
	}

	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		`{"values":{"legacy":"1"}}`); code != 400 {
		t.Fatalf("legacy values bypass status = %d, want 400", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/reminder_drink", watch,
		`{"quick":{"mode":"execute","operation_id":"operation-0001","occurrence_ref":"occurrence-ref-0001"}}`); code != 403 {
		t.Fatalf("answer device on full-only notification action status = %d, want 403", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		`{"quick":{"mode":"snapshot"}}`); code != 200 {
		t.Fatalf("undeclared? no, valid snapshot status = %d", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/missing", watch,
		`{"quick":{"mode":"snapshot"}}`); code != 404 {
		t.Fatalf("undeclared shortcut status = %d, want 404", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/ui/home", watch, `{}`); code != 403 {
		t.Fatalf("answer device full UI status = %d, want 403", code)
	}

	_, prepared := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		`{"quick":{"mode":"prepare","operation_id":"operation-0002"}}`)
	ticket := fmt.Sprint(prepared["quick"].(map[string]any)["ticket"].(map[string]any)["token"])
	if ticket == "" || ticket == "<nil>" {
		t.Fatalf("prepare result: %v", prepared)
	}
	code, executed := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		fmt.Sprintf(`{"quick":{"mode":"execute","operation_id":"operation-0002","ticket":%q}}`, ticket))
	if code != 200 || fmt.Sprint(executed) == "" {
		t.Fatalf("execute: %d %v", code, executed)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		fmt.Sprintf(`{"quick":{"mode":"execute","operation_id":"operation-other","ticket":%q}}`, ticket)); code != 403 {
		t.Fatalf("ticket bound to another operation status = %d, want 403", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/extensions/example-quick/-/shortcut/water_today", watch,
		`{"quick":{"mode":"receipt","operation_id":"operation-0002"}}`); code != 200 {
		t.Fatalf("receipt status = %d", code)
	}
}
