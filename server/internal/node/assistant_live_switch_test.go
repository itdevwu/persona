//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// liveSwitchStart is a conversation idle on fakeCLI, started on model m1 at process fingerprint proc.
func liveSwitchStart(t *testing.T) (*cliFixture, string, *assistantProc) {
	t.Helper()
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range []string{"m1", "m2"} {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "default", "", modelExecution{Model: "m1", Fingerprint: "fp-m1", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	return f, id, f.proc(id)
}

func queueConversationEdit(t *testing.T, n *Node, id, mode, effort string) {
	t.Helper()
	_, changed, kind, err := n.setModelAndModes(t.Context(), id, "", mode, effort, false, nil)
	if err != nil || !changed || kind != "queued" {
		t.Fatalf("edit %s/%s: changed=%t applied=%q err=%v", mode, effort, changed, kind, err)
	}
}

func liveClaude(t *testing.T) testkit.ClaudeConversation {
	t.Helper()
	f, id, p := liveSwitchStart(t)
	return conversationControls(t, f, id, p)
}

func conversationControls(t *testing.T, f *cliFixture, id string, p *assistantProc) testkit.ClaudeConversation {
	t.Helper()
	n := f.n
	return testkit.ClaudeConversation{
		ID:          id,
		Cwd:         p.cwd,
		Dir:         f.dir,
		File:        f.file,
		Starts:      f.starts,
		Alive:       p.alive,
		Idle:        func() { f.idle(t, id) },
		SameProcess: func() bool { return f.proc(id) == p },
		ProcessModel: func() (string, string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.model.Model, p.effort
		},
		Busy: func(busy bool) {
			p.mu.Lock()
			p.busy = busy
			p.mu.Unlock()
		},
		PendingApproval: func(pending bool) {
			n.agyIdleMu.Lock()
			defer n.agyIdleMu.Unlock()
			if pending {
				n.pendingIxSessions = map[string]bool{id: true}
			} else {
				delete(n.pendingIxSessions, id)
			}
		},
		PendingFailed: func() bool {
			_, _, failed := n.assistantExec().PendingModes(id)
			return failed
		},
		Wait: cliWait,
		Row:  func() testkit.ClaudeModeRow { return observedModes(f.session(t, id)) },
		State: func() testkit.ClaudeState {
			st, _ := n.state.get(id)
			return testkit.ClaudeState{
				Model: st.Model, AppMode: st.AppMode,
				AppEffort: st.AppEffort, AppModeExplicit: st.AppModeExplicit,
			}
		},
		ControlTranscript: func() { controlTranscript(t, f, id) },
		ControlFile:       func(name, contents string) { controlFile(t, f, name, contents) },
		CheckState:        func(mode, effort string) { checkControlState(t, f, id, mode, effort) },
		Queue:             func(mode, effort string) { queueConversationEdit(t, n, id, mode, effort) },
		Apply: func(mode, effort string) (string, error) {
			_, _, applied, err := n.setModelAndModes(t.Context(), id, "", mode, effort, false, nil)
			return applied, err
		},
		Send: func(ctx context.Context, cwd, text, mode, effort string, opts ...testkit.ClaudeExecution) error {
			var options []modelExecution
			for _, opt := range opts {
				options = append(options, modelExecution{
					Model: opt.Model, Effort: opt.Effort, UseEffort: opt.UseEffort,
					Fingerprint: opt.Fingerprint, ProcFingerprint: opt.ProcFingerprint,
				})
			}
			_, err := n.assistantSend(ctx, id, cwd, "claude", text, nil, mode, effort, options...)
			return err
		},
	}
}

func TestLiveSwitchModelAndEffortInTheRunningProcess(t *testing.T) {
	testkit.CheckLiveSwitchModelAndEffortInTheRunningProcess(t, liveClaude)
}

func TestLiveSwitchFallsBackToARestart(t *testing.T) {
	testkit.CheckLiveSwitchFallsBackToARestart(t, liveClaude)
}

// With a hub that sends ProcRev, the process key leaves the model list but keeps what the model in use takes of it.
func TestProcessKeySplitsTheCatalogRevision(t *testing.T) {
	n, _ := testNode(t)
	base := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "m", ProcRev: "r1", Rev: "1",
		Models: []proto.ProviderModel{{ID: "m", ContextWindow: 200000}, {ID: "big", ContextWindow: 1000000}}}
	n.setManaged([]proto.ManagedLauncher{base})
	opt := modelExecution{Model: "m", Fingerprint: "b"}
	plain, key := n.executionFingerprint("p", opt), n.processKey("p", opt)
	if n.processKey("p", modelExecution{Model: "m", Effort: "high", UseEffort: true, Fingerprint: "b"}) != key {
		t.Fatal("an effort change is in the process key")
	}
	if n.processKey("p", modelExecution{Model: "big", Fingerprint: "b"}) == key {
		t.Fatal("a model with a 1M window shares the 200K one's process key")
	}
	added := base
	added.Rev, added.Models = "2", append(append([]proto.ProviderModel{}, base.Models...), proto.ProviderModel{ID: "new"})
	n.setManaged([]proto.ManagedLauncher{added})
	if n.executionFingerprint("p", opt) != plain || n.processKey("p", opt) != key {
		t.Fatal("a model added to the list restarts a process on another model")
	}
	resized := base
	resized.Rev, resized.Models = "3", []proto.ProviderModel{{ID: "m", ContextWindow: 1000000}}
	n.setManaged([]proto.ManagedLauncher{resized})
	if n.processKey("p", opt) == key {
		t.Fatal("the window of the model in use changed and kept the process")
	}
	moved := base
	moved.ProcRev = "r2"
	n.setManaged([]proto.ManagedLauncher{moved})
	if n.processKey("p", opt) == key {
		t.Fatal("a new ProcRev kept the process")
	}
}

// Explicit small_model / tier routes must stay in modelStartKey even when the session switches to that same model ID,
// so switching claude-sonnet-5-5 -> claude-haiku-5-5 or gemini-4-neon-high -> gemini-4-neon-xhigh hits liveSwitch
// (set_model) instead of drifting processKey and restarting.
func TestModelStartKeyKeepsConfiguredSmallModelRouteAndLiveSwitches(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	gw := proto.ManagedLauncher{
		Name:       "gw",
		Kind:       "api",
		API:        "messages",
		BaseURL:    "https://gw.example.com",
		APIKey:     "sk-test",
		Model:      "claude-sonnet-5-5",
		SmallModel: "claude-haiku-5-5",
		ProcRev:    "r1",
		Rev:        "1",
		Models: []proto.ProviderModel{
			{ID: "claude-sonnet-5-5", ContextWindow: 200000},
			{ID: "claude-haiku-5-5", ContextWindow: 200000},
			{ID: "gemini-4-neon-high", ContextWindow: 1000000, MaxOutputTokens: 65536},
			{ID: "gemini-4-neon-xhigh", ContextWindow: 1000000, MaxOutputTokens: 65536},
		},
	}
	f.n.setManaged([]proto.ManagedLauncher{gw})
	modelProbeCache.Lock()
	for _, m := range []string{"claude-sonnet-5-5", "claude-haiku-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"} {
		modelProbeCache.results[f.n.home+"\x00gw\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()

	sonnetKey := f.n.processKey("gw", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	haikuKey := f.n.processKey("gw", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"})
	if sonnetKey != haikuKey {
		t.Fatalf("small_model match drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "claude-sonnet-5-5", ProcFingerprint: "proc"}, modelExecution{Model: "claude-haiku-5-5", ProcFingerprint: "proc"}))
	}
	gHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-high", Fingerprint: "fp-gh", ProcFingerprint: "proc"})
	gXHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-xhigh", Fingerprint: "fp-gx", ProcFingerprint: "proc"})
	if gHighKey != gXHighKey {
		t.Fatalf("same-window folded gemini variants drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "gemini-4-neon-high", ProcFingerprint: "proc"}, modelExecution{Model: "gemini-4-neon-xhigh", ProcFingerprint: "proc"}))
	}

	// End-to-end live switch: claude-sonnet-5-5 -> claude-haiku-5-5 -> launcher default "" stays in 1 process.
	cwd := t.TempDir()
	id, err := f.n.assistantSend(context.Background(), "", cwd, "gw", "turn 1", nil, "default", "", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "gw", "turn 2", nil, "", "", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("sonnet -> haiku (small_model) restarted process (%d starts)", f.starts())
	}
	// Returning to launcher default "" resolves gw.Model and switches live too.
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "gw", "turn 3", nil, "", "", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("haiku -> launcher default restarted process (%d starts)", f.starts())
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, `"model":"claude-haiku-5-5"`) || !strings.Contains(stdin, `"model":"claude-sonnet-5-5"`) {
		t.Fatalf("expected set_model requests in stdin: %s", stdin)
	}
}

// Switching from a standard-effort model (medium) to a folded-suffix model (gemini-4-neon-high -> gemini-4-neon-xhigh)
// must update displayed effort (modesOf / sessionInfo) without sending redundant apply_flag_settings to Claude Code.
func TestFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t *testing.T) {
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range []string{"claude-sonnet-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"} {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	cwd := t.TempDir()
	id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "turn 1", nil, "default", "medium",
		modelExecution{Model: "claude-sonnet-5-5", Effort: "medium", UseEffort: true, Fingerprint: "fp-1", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if _, eff := f.n.modesOf(id); eff != "medium" {
		t.Fatalf("initial effort = %q, want medium", eff)
	}
	p := f.proc(id)

	// Switch to folded gemini-4-neon-high: wire effort is "" (omitted), Exec.Spec.Effort is "high".
	beforeFlagCount := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`)
	highExec := &proto.ExecTurn{
		Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"},
		WireModel: "gemini-4-neon-high",
	}
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 2", nil, "", "",
		(modelExecution{Model: "gemini-4-neon-high", Effort: "", UseEffort: true, Fingerprint: "fp-2", ProcFingerprint: "proc"}).withExec(highExec)); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("folded switch restarted process (%d starts)", f.starts())
	}
	if _, eff := f.n.modesOf(id); eff != "high" {
		t.Fatalf("effort after folded high = %q, want high (stale effort must not linger)", eff)
	}
	if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded model sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}

	// Switch to folded gemini-4-neon-xhigh: displayed effort moves to xhigh, still zero apply_flag_settings and zero restart.
	xhighExec := &proto.ExecTurn{
		Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "xhigh"},
		WireModel: "gemini-4-neon-xhigh",
	}
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 3", nil, "", "",
		(modelExecution{Model: "gemini-4-neon-xhigh", Effort: "", UseEffort: true, Fingerprint: "fp-3", ProcFingerprint: "proc"}).withExec(xhighExec)); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("folded high -> xhigh restarted process (%d starts)", f.starts())
	}
	if _, eff := f.n.modesOf(id); eff != "xhigh" {
		t.Fatalf("effort after folded xhigh = %q, want xhigh", eff)
	}
	if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded xhigh sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}
}

// liveSwitch does not switch a process live (the caller falls back to --resume) for another process's key, a working
// process, or an empty wire model.
func TestLiveSwitchFallsBackWhereItCannotSwitchLive(t *testing.T) {
	f, _, p := liveSwitchStart(t)

	// 1. procKey mismatch.
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "other"}) {
		t.Fatal("procKey mismatch should not live switch")
	}

	// 2. a working process.
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "proc"}) {
		t.Fatal("working process should not live switch")
	}
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()

	// 3. empty wire model (unmanaged launcher default "").
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}) {
		t.Fatal("empty wire model should not live switch")
	}
}

func TestLiveSwitchClearsEffortBackToAuto(t *testing.T) {
	t.Run("explicit effort to default sends effortLevel null and stays idle on repeat", func(t *testing.T) {
		f := cliTestBash(t)
		modelProbeCache.Lock()
		for _, m := range []string{"m1", "m2"} {
			modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
		}
		modelProbeCache.Unlock()
		cwd := t.TempDir()
		highExec := modelExecution{Model: "m1", Effort: "high", UseEffort: true, Fingerprint: "fp-high", ProcFingerprint: "proc"}
		id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "turn 1", nil, "default", "high", highExec)
		if err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		p := f.proc(id)

		defExec := modelExecution{Model: "m2", Effort: "", UseEffort: true, Fingerprint: "fp-default", ProcFingerprint: "proc"}
		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 2", nil, "", "", defExec); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) != p || f.starts() != 1 {
			t.Fatalf("clearing effort restarted process (%d starts)", f.starts())
		}
		stdin := f.file("stdin.jsonl")
		if !strings.Contains(stdin, `"effortLevel":null`) {
			t.Fatalf("expected apply_flag_settings effortLevel:null, got:\n%s", stdin)
		}
		p.mu.Lock()
		gotProcEffort := p.effort
		p.mu.Unlock()
		if gotProcEffort != effortAuto {
			t.Fatalf("p.effort = %q, want %q", gotProcEffort, effortAuto)
		}
		if _, eff := f.n.modesOf(id); eff != effortAuto {
			t.Fatalf("modesOf effort = %q, want %q", eff, effortAuto)
		}

		// Repeating the same default-effort execution must neither re-trigger liveSwitch nor send another control request.
		if f.n.liveSwitch(context.Background(), p, "claude", defExec) {
			t.Fatal("repeated default-effort execution redundantly triggered liveSwitch")
		}
		beforeFlags := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`)
		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 3", nil, "", "", defExec); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) != p || f.starts() != 1 {
			t.Fatalf("repeated default-effort turn restarted process (%d starts)", f.starts())
		}
		if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("repeated default-effort turn sent extra apply_flag_settings (%d -> %d)", beforeFlags, got)
		}
	})

	t.Run("folded suffix back to non-folded default clears prior wire effort", func(t *testing.T) {
		f := cliTestBash(t)
		modelProbeCache.Lock()
		for _, m := range []string{"claude-sonnet-5-5", "gemini-4-neon-high"} {
			modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
		}
		modelProbeCache.Unlock()
		cwd := t.TempDir()
		id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "turn 1", nil, "default", "medium",
			modelExecution{Model: "claude-sonnet-5-5", Effort: "medium", UseEffort: true, Fingerprint: "fp-1", ProcFingerprint: "proc"})
		if err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		p := f.proc(id)

		beforeFlags := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`)
		folded := &proto.ExecTurn{
			Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"},
			WireModel: "gemini-4-neon-high",
		}
		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 2", nil, "", "",
			(modelExecution{Model: "gemini-4-neon-high", Effort: "", UseEffort: true, Fingerprint: "fp-2", ProcFingerprint: "proc"}).withExec(folded)); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if got := strings.Count(f.file("stdin.jsonl"), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("folded switch sent unexpected apply_flag_settings (%d -> %d)", beforeFlags, got)
		}

		if _, err := f.n.assistantSend(context.Background(), id, cwd, "claude", "turn 3", nil, "", "",
			modelExecution{Model: "claude-sonnet-5-5", Effort: "", UseEffort: true, Fingerprint: "fp-3", ProcFingerprint: "proc"}); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if f.proc(id) != p || f.starts() != 1 {
			t.Fatalf("switching back from folded restarted process (%d starts)", f.starts())
		}
		if !strings.Contains(f.file("stdin.jsonl"), `"effortLevel":null`) {
			t.Fatalf("expected effortLevel:null when leaving folded model for non-folded default:\n%s", f.file("stdin.jsonl"))
		}
		if _, eff := f.n.modesOf(id); eff != effortAuto {
			t.Fatalf("modesOf effort = %q, want %q", eff, effortAuto)
		}
	})
}

func TestConversationModesRespectPendingApproval(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	id, err := n.assistantSend(t.Context(), "", t.TempDir(), "claude", "one", nil, proto.ModeDefault, "medium", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	controlTranscript(t, f, id)
	p := f.proc(id)
	testkit.CheckConversationModesRespectPendingApproval(t, conversationControls(t, f, id, p))
}

func TestConversationModesCodexActiveTurn(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	p.id, c.threadID, c.turnID = testThread, testThread, "active"
	c.asks["waiting"] = func() { t.Error("answered approval") }
	p.model = modelExecution{Model: "selected", UseEffort: true, Effort: "low"}
	c.models = map[string]codexModelEfforts{"selected": {levels: []string{"low", "high"}}}
	n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd, OriginKnown: true, AppMode: proto.ModeDefault})
	n.processes.Register(testThread, "", p)
	queueConversationEdit(t, n, testThread, proto.ModeBypass, "")
	queueConversationEdit(t, n, testThread, "", "high")
	if got := n.codexPermissionMode(testThread); got != proto.ModeDefault || len(f.sent("thread/settings/update")) != 0 {
		t.Fatalf("active policy changed: %s", got)
	}
	c.mu.Lock()
	if len(c.asks) != 1 || c.turnID != "active" {
		t.Error("lost active turn or approval")
	}
	delete(c.asks, "waiting")
	c.turnID = ""
	c.mu.Unlock()
	n.settleConversationEdit(p)
	if err := c.deliver(t.Context(), "", "next", nil); err != nil {
		t.Fatal(err)
	}
	turns := f.sent("turn/start")
	var turn struct {
		ThreadID, ApprovalPolicy, Model, Effort string
		SandboxPolicy                           struct{ Type string }
	}
	if len(turns) != 1 || json.Unmarshal(turns[0].Params, &turn) != nil || turn.ThreadID != testThread || turn.ApprovalPolicy != "never" || turn.SandboxPolicy.Type != "dangerFullAccess" || turn.Model != "selected" || turn.Effort != "high" {
		t.Fatalf("turn: %+v", turn)
	}
}

func TestConversationEffortProcessEnvironment(t *testing.T) {
	testkit.CheckConversationEffortProcessEnvironment(t, assistantEffortEnv, fakeCLIAuthStatus, func(edit func(string) string) testkit.ClaudeStart {
		f := cliTestHome(t, func(t *testing.T, script string) { fakeClaudeHomeBash(t, edit(script)) })
		return testkit.ClaudeStart{
			Send: func(cwd, text, mode, effort string) (string, error) {
				return f.n.assistantSend(t.Context(), "", cwd, "claude", text, nil, mode, effort, cliExec())
			},
			Idle: func(id string) { f.idle(t, id) }, File: f.file,
		}
	})
}

func TestConversationModeResumeAndRestore(t *testing.T) {
	testkit.CheckConversationModeResumeAndRestore(t, liveClaude)
}

func TestConversationModeRefusedAtSettle(t *testing.T) {
	testkit.CheckConversationModeRefusedAtSettle(t, liveClaude)
}

func TestConversationFollowUpDoesNotChangeActiveExecution(t *testing.T) {
	testkit.CheckConversationFollowUpDoesNotChangeActiveExecution(t, liveClaude)
}
