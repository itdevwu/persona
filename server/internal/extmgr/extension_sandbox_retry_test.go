package extmgr

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/denohost"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

var killedProbe = sandbox.Support{OS: "linux", Transient: true, Why: i18n.T(i18n.Default, "extension-status.sandbox_bwrap_start", i18n.Args{"err": "signal: killed"})}

// workingSandbox is this machine's sandbox, or where it has none one whose programs cannot run: real says which.
func workingSandbox() (sup sandbox.Support, real bool) {
	if sup = sandbox.Probe(); sup.Available() {
		return sup, true
	}
	return sandbox.Support{OS: "linux", Bwrap: "/usr/bin/bwrap"}, false
}

// useSandboxProbe makes every probe of this test answer probe().
func useSandboxProbe(t *testing.T, probe func() sandbox.Support) {
	old := sandboxProbe
	sandboxProbe = probe
	t.Cleanup(func() { sandboxProbe = old })
}

// installBoxed installs the boxed package from its directory with the sandbox's default on.
func installBoxed(t *testing.T, h *Manager) http.Handler {
	t.Helper()
	h.extensions.sandboxes.noDefault = false
	mux := h.routes()
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token, `{"source": "dir:`+boxedPackage(t)+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	code, d := call(t, mux, "POST", "/api/v1/extensions/-/install", h.cfg.Token,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v", code, d)
	}
	return mux
}

// checkWaiting fails unless the boxed extension is stopped and says its sandbox check is being retried.
func checkWaiting(t *testing.T, h *Manager, mux http.Handler) {
	t.Helper()
	if hp := h.extensions.get("boxed"); hp == nil || hp.proc != nil {
		t.Fatalf("it has a process without a sandbox: %+v", hp)
	}
	if h.extensions.sandboxes.proxyIfStarted() != nil {
		t.Fatal("the egress proxy started without a sandbox")
	}
	code, d := call(t, mux, "GET", "/api/v1/extensions/boxed/-/", h.cfg.Token, "")
	sb, _ := d["sandbox"].(map[string]any)
	before, _, _ := strings.Cut(i18n.T(i18n.Default, "hub-extension_sandbox.start_retrying", i18n.Args{"why": "|"}), "|")
	if code != 200 || d["status"] != host.StateStarting || !strings.HasPrefix(fmt.Sprint(d["error"]), before) ||
		sb["enabled"] != true || sb["active"] != false || !strings.HasPrefix(fmt.Sprint(sb["why"]), before) {
		t.Fatalf("waiting for the sandbox: %d status %v, error %v, sandbox %v", code, d["status"], d["error"], sb)
	}
}

// checkStarted waits for the boxed extension to start by itself, in the sandbox.
func checkStarted(t *testing.T, h *Manager, real bool) {
	t.Helper()
	waitLong(t, "the extension starting by itself", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.proc != nil && (!real || hp.proc.Ready())
	})
	if h.extensions.get("boxed").proc.Spec().Wrap == nil {
		t.Fatal("it started outside the sandbox")
	}
}

// A probe cut short by a busy machine leaves the extension waiting, and it starts by itself once a probe answers; the
// hub is told, or it would not relay the extension's API.
func TestSandboxedExtensionStartsAfterCutShortProbe(t *testing.T) {
	sup, real := workingSandbox()
	var works atomic.Bool
	useSandboxProbe(t, func() sandbox.Support {
		if works.Load() {
			return sup
		}
		return killedProbe
	})
	h, _ := extensionTestHub(t)
	mux := installBoxed(t, h)
	checkWaiting(t, h, mux)
	works.Store(true)
	checkStarted(t, h, real)
	waitLong(t, "the hub hearing of its API", func() bool {
		th := hubOf(h)
		th.mu.Lock()
		defer th.mu.Unlock()
		return len(th.reports) > 0 && slices.ContainsFunc(th.reports[len(th.reports)-1].APIs, func(a extwire.APIPrefix) bool { return a.Prefix == "boxedx" })
	})
}

// A retry that finds the machine has no sandbox ends there: stopped, with that reason.
func TestSandboxRetryEndsAtDefiniteFailure(t *testing.T) {
	var definite atomic.Bool
	refused := sandbox.Support{OS: "linux", Why: i18n.T(i18n.Default, "extension-status.sandbox_no_bwrap")}
	useSandboxProbe(t, func() sandbox.Support {
		if definite.Load() {
			return refused
		}
		return killedProbe
	})
	h, _ := extensionTestHub(t)
	mux := installBoxed(t, h)
	checkWaiting(t, h, mux)
	definite.Store(true)
	want := i18n.T(i18n.Default, "hub-extension_sandbox.start_blocked", i18n.Args{"why": refused.Why})
	waitLong(t, "the definite failure", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.status == host.StateError && hp.err == want
	})
	if hp := h.extensions.get("boxed"); hp.proc != nil || hp.sandboxRetry != nil {
		t.Fatalf("a machine without a sandbox: %+v", hp)
	}
}

// While a probe hangs, the manager still starts and serves, lists, details and settings answer, and the extension
// starts once the probe does.
func TestSlowSandboxProbeHoldsNothing(t *testing.T) {
	sup, real := workingSandbox()
	answer := make(chan struct{})
	useSandboxProbe(t, func() sandbox.Support { <-answer; return sup })
	release := func() {
		select {
		case <-answer:
		default:
			close(answer)
		}
	}

	h := newRunOrderTestManager(t)
	store := newExtensionStore()
	h.store = store
	reg := extension.NewRegistry(extensionsRoot(h.cfg.dir, h.logf), store, hubSealer{h}, 0)
	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	pv, err := reg.Preview(t.Context(), "dir:"+boxedPackage(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), extensionSandboxKey, sandboxSettings{Seeded: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() { release(); cancel(); <-done })

	select {
	case <-h.Started():
	case <-time.After(20 * time.Second):
		t.Fatal("the manager waits for the sandbox probe before it serves anything")
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/v1/extensions/-/prompts", ""},
		{"GET", "/api/v1/extensions", ""},
		{"GET", "/api/v1/extensions/boxed/-/", ""},
		{"PUT", "/api/v1/extensions/boxed/-/sandbox", `{"enabled": true}`},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		r.Header.Set(extwire.HeaderRole, roleFull)
		r.Header.Set(extwire.HeaderOwner, "1")
		w, served := httptest.NewRecorder(), make(chan struct{})
		go func() { defer close(served); h.ServeHTTP(w, r) }()
		select {
		case <-served:
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s %s waits for the sandbox probe", c.method, c.path)
		}
	}
	if hp := h.extensions.get("boxed"); hp == nil || hp.proc != nil || hp.status != host.StateStarting {
		t.Fatalf("waiting for the probe: %+v", hp)
	}
	release()
	checkStarted(t, h, real)
}

// An automatic upgrade is judged by the start its sandbox let it make, not rolled back because the machine was busy.
func TestUpgradeWatchWaitsForSandboxRetry(t *testing.T) {
	sup, real := workingSandbox()
	if !real {
		t.Skip("no sandbox here to start the new version in")
	}
	var works atomic.Bool
	useSandboxProbe(t, func() sandbox.Support {
		if works.Load() {
			return sup
		}
		return killedProbe
	})
	h, _ := extensionTestHub(t)
	installBoxed(t, h)
	ps := h.extensions
	works.Store(true)
	if verdict, why := ps.watchUpgrade(t.Context(), ps.reg.SnapshotExact("boxed"), ps.get("boxed"), nil, true); verdict != watchConfirmed {
		t.Fatalf("verdict %d: %s", verdict, why)
	}
}

// A source runtime's own probe is retried and never waited for in the same way.
func TestSourceRuntimeSandboxRetry(t *testing.T) {
	old := sourceResources
	t.Cleanup(func() { sourceResources = old })
	h, _ := extensionTestHub(t)
	h.cfg.ExtensionRuntime = &denohost.Config{Path: "/opt/deno/bin/deno", Version: "2.9.6", SHA256: strings.Repeat("a", 64)}
	p := &extension.Extension{Manifest: &extension.Manifest{Runtime: &extension.Runtime{Mode: extension.RuntimeDeno}},
		Record: extension.Record{ID: "example", Source: extension.SourceInstalled}}
	refused := i18n.Err("extension-status.sandbox_unavailable")
	for _, c := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"cut short", sandbox.Transient(refused), true},
		{"refused", refused, false},
	} {
		sourceResources = func(string) (bool, error) { return false, c.err }
		hp := &hubExtension{}
		err := h.extensions.confine(t.Context(), p, hp, &host.Spec{})
		if err == nil || (hp.sandboxRetry != nil) != c.retry {
			t.Fatalf("%s: err %v, retried %v", c.name, err, hp.sandboxRetry != nil)
		}
		if st := h.extensions.sandboxOf(t.Context(), p); st.Active || (st.retry != nil) != c.retry {
			t.Fatalf("%s: %+v", c.name, st)
		}
	}
	answer := make(chan struct{})
	defer close(answer)
	sourceResources = func(string) (bool, error) { <-answer; return false, nil }
	if st := h.extensions.sandboxOf(t.Context(), p); st.Active || st.retry == nil {
		t.Fatalf("still running: %+v", st)
	}
}
