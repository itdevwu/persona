package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// rolloutAt writes a rollout of a Codex home for today, with the given lines.
func rolloutAt(t *testing.T, home string, mtime time.Time, id string, lines ...string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", mtime.Format("2006"), mtime.Format("01"), mtime.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-"+mtime.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func tokenCount(at time.Time, used float64, mins int, resets time.Time) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":%v,"window_minutes":%d,"resets_at":%d},"secondary":null,"plan_type":"plus"}}}`,
		at.UTC().Format(time.RFC3339Nano), used, mins, resets.Unix())
}

func TestCollectUsageWindowsReadsCodexAndTheClaudeDrop(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: filepath.Join(dir, "home"), dir: filepath.Join(dir, "node")}
	now := time.Now()

	// Codex: the newest rollout has no rate_limits yet, the one before it has
	older := now.Add(-2 * time.Hour)
	rolloutAt(t, n.codexHome(), older, "22222222-2222-4222-8222-222222222222", tokenCount(older, 33, 300, now.Add(time.Hour)))
	rolloutAt(t, n.codexHome(), now.Add(-time.Minute), "33333333-3333-4333-8333-333333333333", `{"type":"session_meta","payload":{}}`)

	// Claude: a wrapper's drop, a file too old to count, and a window that has reset
	if err := os.MkdirAll(filepath.Join(n.dir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	drop := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":12,"resets_at":%d},"seven_day":{"used_percentage":40,"resets_at":%d}}}`,
		now.Add(-time.Hour).Unix(), now.Add(48*time.Hour).Unix())
	write := func(name, body string, age time.Duration) {
		p := filepath.Join(n.dir, "usage", name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	write("claude.json", drop, time.Minute)
	write("claude-old.json", drop, usageWindowsMaxAge+time.Hour)
	write("other.json", drop, time.Minute) // not claude*.json

	got := n.collectUsageWindows(now, n.usageWindowCodexHomes())
	if len(got) != 2 {
		t.Fatalf("sources: %+v", got)
	}
	c := got["codex:"+codexUsageKey(realPath(n.codexHome()))]
	if c.ReadingSource != "rollout" || c.Name != "Codex Plus" || len(c.Windows) != 1 || c.Windows[0].UsedPercent != 33 || now.Sub(c.SampledAt) < time.Hour {
		t.Errorf("codex = %+v", c)
	}
	cl := got["claude:claude.json"]
	if len(cl.Windows) != 1 || cl.Windows[0].Label != "7d" {
		t.Errorf("claude = %+v (the reset 5h window must be gone)", cl)
	}
}

func TestUsageSnapshotKeepsTheLastSampleAndHonoursTheOffSwitch(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: filepath.Join(dir, "home"), dir: filepath.Join(dir, "node")}
	now := time.Now()
	rolloutAt(t, n.codexHome(), now.Add(-time.Hour), "44444444-4444-4444-8444-444444444444", tokenCount(now.Add(-time.Hour), 7, 10080, now.Add(24*time.Hour)))

	snap := n.usageSnapshot()
	if !snap.Enabled || len(snap.Accounts) != 1 || snap.Accounts[0].Windows[0].UsedPercent != 7 {
		t.Fatalf("first poll: %+v", snap)
	}

	// the rollout goes away (cleaned up): the last sample stays
	if err := os.RemoveAll(filepath.Join(n.codexHome(), "sessions")); err != nil {
		t.Fatal(err)
	}
	rolloutCaches.Lock()
	delete(rolloutCaches.byHome, n.codexHome())
	rolloutCaches.Unlock()
	if snap = n.usageSnapshot(); len(snap.Accounts) != 1 {
		t.Fatalf("the kept sample is gone: %+v", snap)
	}

	// off: nothing is answered, and what was kept is forgotten
	n.setUsageWindows(false)
	if snap = n.usageSnapshot(); snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("off: %+v", snap)
	}
	n.setUsageWindows(true)
	if snap = n.usageSnapshot(); !snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("back on, nothing to read: %+v", snap)
	}
}

func TestUsageSnapshotWithNothingToReadAnswersAnEmptyList(t *testing.T) {
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	if snap := n.usageSnapshot(); !snap.Enabled || snap.Accounts == nil || len(snap.Accounts) != 0 {
		t.Errorf("an empty answer must be [] not null: %+v", snap)
	}
}

func TestCodexUsageRefreshPrefersAccountBoundWindowsAndFallsBackBySource(t *testing.T) {
	codexCLI := useFakeCodexUsageApp(t)
	n, _ := testNode(t)
	n.usageWin.codexCLI = codexCLI
	n.dir = t.TempDir()
	n.codices = newCodexRegistry()
	legacyHome := t.TempDir()
	now := time.Now()
	resets := now.Add(time.Hour)
	rolloutAt(t, n.codexHome(), now.Add(-time.Minute), "44444444-4444-4444-8444-444444444444",
		tokenCount(now.Add(-time.Minute), 7, 10080, resets))
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(n.codexHome(), alias); err != nil {
		t.Fatal(err)
	}
	n.codices.config.Homes = []string{legacyHome, alias}
	source := codexUsageKey(realPath(n.codexHome()))
	const id = "fixture-account"
	writeCodexUsageReply(t, n.codexHome(), fmt.Sprintf(`{"accountId":%q,
		"rateLimits":{"limitId":"premium","primary":{"usedPercent":99,"windowDurationMins":300}},
		"rateLimitsByLimitId":{"codex":{"planType":"pro","primary":{"usedPercent":42,"windowDurationMins":10080,"resetsAt":%d},"credits":{"hasCredits":true,"unlimited":false,"balance":"1234.56"},"spendControlReached":false}}}`, id, resets.Unix()))
	writeCodexUsageReply(t, legacyHome, `{"rateLimits":{"planType":"plus","primary":{"usedPercent":0,"windowDurationMins":300}}}`)

	n.refreshUsageWindows(t.Context())
	result, err := n.handle(t.Context(), "usage.windows", nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := result.(proto.UsageSnapshot)
	if len(snap.Accounts) != 2 {
		t.Fatalf("expected two homes, got %+v", snap)
	}
	for _, account := range snap.Accounts {
		switch account.SourceKey {
		case source:
			if account.AccountKey != codexUsageKey(id) || account.Name != "Codex Pro" || !account.CreditsAvailable ||
				len(account.Windows) != 1 || account.Windows[0].UsedPercent != 42 ||
				account.Windows[0].ResetsAt == nil || account.Windows[0].ResetsAt.Unix() != resets.Unix() {
				t.Errorf("app-server sample: %+v", account)
			}
		case codexUsageKey(realPath(legacyHome)):
			if account.ReadingSource != "" || account.AccountKey != "" || account.Name != "Codex Plus" ||
				len(account.Windows) != 1 || account.Windows[0].UsedPercent != 0 {
				t.Errorf("legacy app-server sample: %+v", account)
			}
		default:
			t.Errorf("unexpected source: %+v", account)
		}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), id) || strings.Contains(string(data), n.codexHome()) || strings.Contains(string(data), legacyHome) {
		t.Error("node RPC exposed a raw account ID or home")
	}

	// A model-specific answer has no plan windows. A failed read keeps a newer verified sample.
	writeCodexUsageReply(t, n.codexHome(), `{"accountId":"different-account",
		"rateLimits":{"limitId":"premium","primary":{"usedPercent":99,"windowDurationMins":300}}}`)
	n.refreshUsageWindows(t.Context())
	current := func() proto.UsageNodeAccount {
		t.Helper()
		for _, account := range n.usageSnapshot().Accounts {
			if account.SourceKey == source {
				return account
			}
		}
		t.Fatal("missing Codex home")
		return proto.UsageNodeAccount{}
	}
	if account := current(); account.AccountKey != codexUsageKey(id) || account.Windows[0].UsedPercent != 42 {
		t.Fatalf("old rollout replaced a newer verified sample: %+v", account)
	}

	// A newer rollout can be used as a fallback. It never inherits an identity from the app-server.
	newer := time.Now().Add(time.Second)
	rolloutAt(t, n.codexHome(), newer, "55555555-5555-4555-8555-555555555555", tokenCount(newer, 11, 10080, resets))
	rolloutCaches.Lock()
	delete(rolloutCaches.byHome, n.codexHome())
	rolloutCaches.Unlock()
	n.refreshUsageWindows(t.Context())
	if account := current(); account.ReadingSource != "rollout" || account.AccountKey != "" || account.Windows[0].UsedPercent != 11 {
		t.Fatalf("new rollout did not become an unidentified source: %+v", account)
	}

	expired := now.Add(-time.Minute)
	writeCodexUsageReply(t, n.codexHome(), fmt.Sprintf(`{"accountId":%q,
		"rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":%d}}}`, id, expired.Unix()))
	n.refreshUsageWindows(t.Context())
	if account := current(); account.AccountKey != codexUsageKey(id) ||
		len(account.Windows) != 1 || account.Windows[0].ResetsAt == nil || account.Windows[0].ResetsAt.Unix() != expired.Unix() {
		t.Fatalf("node did not forward expired authoritative window: %+v", account)
	}

	writeCodexUsageReply(t, n.codexHome(), fmt.Sprintf(`{"accountId":%q,
		"rateLimits":{"limitId":"codex","planType":"team","primary":{"usedPercent":10,"windowDurationMins":300}}}`, id))
	n.refreshUsageWindows(t.Context())
	if account := current(); account.ReadingSource != "" || account.AccountKey != "" || account.Plan != "team" || account.CreditsAvailable || account.Windows[0].UsedPercent != 10 {
		t.Fatalf("workspace ID was used as a personal quota ID: %+v", account)
	}
}

func TestCodexUsageRefreshWithNPMCodex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("npm uses a POSIX shebang launcher on Unix")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	node := "#!/bin/sh\n[ \"$2\" = app-server ] || exit 1\nexec " + shellQuote(binary) + " -test.run='^TestFakeCodexUsageApp$'\n"

	for _, tc := range []struct {
		name        string
		serviceNode bool
	}{
		{name: "paired Node.js"},
		{name: "Node.js already on PATH", serviceNode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			prefix := filepath.Join(home, ".nvm", "versions", "node", "v22.0.0")
			cli := writeExecutable(t, filepath.Join(prefix, "lib", "node_modules", "@openai", "codex", "bin", "codex.js"), "#!/usr/bin/env node\n")
			bin := filepath.Join(prefix, "bin")
			mkdir(t, bin)
			npmLauncher := filepath.Join(bin, "codex")
			if err := os.Symlink(cli, npmLauncher); err != nil {
				t.Fatal(err)
			}
			localBin := filepath.Join(home, ".local", "bin")
			mkdir(t, localBin)
			if err := os.Symlink(npmLauncher, filepath.Join(localBin, "codex")); err != nil {
				t.Fatal(err)
			}
			serviceBin := filepath.Join(home, "service-bin")
			mkdir(t, serviceBin)
			if tc.serviceNode {
				writeExecutable(t, filepath.Join(serviceBin, "node"), node)
				writeExecutable(t, filepath.Join(bin, "node"), "#!/bin/sh\nexit 1\n")
			} else {
				writeExecutable(t, filepath.Join(bin, "node"), node)
			}

			t.Setenv("HOME", home)
			t.Setenv("PATH", serviceBin)
			t.Setenv("PERSONA_NODEJS", "")
			t.Setenv("PERSONA_TEST_CODEX_USAGE_APP", "1")
			n := &Node{home: home, dir: t.TempDir()}
			n.usageWin.codexCLI = func() (string, error) { return agentExecutable("codex") }
			mkdir(t, n.codexHome())
			const accountID = "fixture-npm-account"
			writeCodexUsageReply(t, n.codexHome(), fmt.Sprintf(`{"accountId":%q,
				"rateLimits":{"planType":"pro","primary":{"usedPercent":42,"windowDurationMins":10080}}}`, accountID))

			n.refreshUsageWindows(t.Context())
			snap := n.usageSnapshot()
			if len(snap.Accounts) != 1 {
				t.Fatalf("expected one account from npm Codex, got %+v", snap)
			}
			account := snap.Accounts[0]
			if account.AccountKey != codexUsageKey(accountID) || len(account.Windows) != 1 || account.Windows[0].UsedPercent != 42 {
				t.Fatalf("expected account-bound usage, got %+v", account)
			}
			if got := os.Getenv("PATH"); got != serviceBin {
				t.Fatalf("poll changed the node's PATH to %q", got)
			}
		})
	}
}

func TestCodexUsageRefreshDoesNotBlockSnapshotsAndDisableCancelsIt(t *testing.T) {
	codexCLI := useFakeCodexUsageApp(t)
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	n.usageWin.codexCLI = codexCLI
	now := time.Now()
	rolloutAt(t, n.codexHome(), now, "44444444-4444-4444-8444-444444444444", tokenCount(now, 7, 300, now.Add(time.Hour)))
	writeCodexUsageReply(t, n.codexHome(), "block")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.refreshUsageWindows(ctx)
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "app-server usage request", func() bool {
		_, err := os.Stat(filepath.Join(n.codexHome(), "fixture-usage-started"))
		return err == nil
	})
	// A cold usage RPC returns a local sample even though the app-server is still waiting.
	response := make(chan proto.UsageSnapshot, 1)
	go func() { response <- n.usageSnapshot() }()
	select {
	case snap := <-response:
		if len(snap.Accounts) != 1 || snap.Accounts[0].AccountKey != "" || snap.Accounts[0].Windows[0].UsedPercent != 7 {
			t.Fatalf("cold sample: %+v", snap)
		}
	case <-time.After(time.Second):
		t.Fatal("usage RPC blocked on app-server")
	}
	n.setUsageWindows(false)
	n.setUsageWindows(true)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("disable did not cancel the usage request")
	}
	n.usageWin.mu.Lock()
	defer n.usageWin.mu.Unlock()
	if n.usageWin.accounts != nil {
		t.Error("a canceled refresh repopulated the cache")
	}
}

func TestCodexUsageRefreshForwardsLoginShellProxyEnv(t *testing.T) {
	codexCLI := useFakeCodexUsageApp(t)
	prevShell := detectShellProxy
	detectShellProxy = func(context.Context) shellProxy {
		return shellProxy{HTTPSProxy: "http://proxy.example.test:8080", NoProxy: "127.0.0.1,localhost"}
	}
	t.Cleanup(func() { detectShellProxy = prevShell })
	for _, k := range shellProxyEnvClear {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}

	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	n.usageWin.codexCLI = codexCLI
	mkdir(t, n.codexHome())
	writeCodexUsageReply(t, n.codexHome(), `{"accountId":"proxy-acct","rateLimits":{"planType":"plus","primary":{"usedPercent":17,"windowDurationMins":10080}}}`)

	n.refreshUsageWindows(t.Context())
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].AccountKey != codexUsageKey("proxy-acct") {
		t.Fatalf("expected account-bound usage, got %+v", snap)
	}
	gotProxy, err := os.ReadFile(filepath.Join(n.codexHome(), "fixture-usage-https-proxy"))
	if err != nil || string(gotProxy) != "http://proxy.example.test:8080" {
		t.Fatalf("expected app-server to receive HTTPS_PROXY, got %q (err=%v)", string(gotProxy), err)
	}
}

func TestAgyUsageAnonymousReportDoesNotProbeUnrelatedProcesses(t *testing.T) {
	prev := agyLocalUserStatus
	t.Cleanup(func() { agyLocalUserStatus = prev })
	var calls atomic.Int32
	agyLocalUserStatus = func(context.Context, agyUsageOrigin) (agyUserIdentity, bool) {
		calls.Add(1)
		return agyUserIdentity{accountKey: "other"}, true
	}
	now := time.Now().UTC()
	n := &Node{}
	h := &runtimeConn{hello: runtimeHello{Runtime: "agy"}}
	raw := fmt.Sprintf(`{"provider":"agy","name":"Antigravity","sampled_at":%q,"windows":[{"window_minutes":300,"used_percent":15}]}`, now.Format(time.RFC3339Nano))
	synctest.Test(t, func(t *testing.T) {
		n.runtimeUsageWindows(h, json.RawMessage(raw), now)
		h.builtinAgy, h.pid, h.agyACPPIDs = true, 31, map[string]int{"one": 32, "two": 33}
		n.runtimeUsageWindows(h, json.RawMessage(raw), now)
		synctest.Wait()
		if got := n.usageSnapshot().Accounts; calls.Load() != 0 || len(got) != 1 || got[0].AccountKey != "" {
			t.Fatalf("report without a unique source performed %d lookups: %+v", calls.Load(), got)
		}
	})
}

func TestAgyUsageInferredIdentityNotTrustedAfterRestart(t *testing.T) {
	now := time.Now().UTC()
	n := &Node{dir: t.TempDir()}
	h := &runtimeConn{hello: runtimeHello{Runtime: "agy"}}
	n.usageWin.agyIdentity = &agyUsageIdentity{origin: agyUsageOrigin{31, 32}, at: now, value: agyUserIdentity{name: "Old", accountKey: "old"}}
	h.builtinAgy, h.pid, h.agyACPPIDs = true, 31, map[string]int{"one": 32}
	report := func(n *Node, at time.Time, used int) {
		raw := fmt.Sprintf(`{"provider":"agy","name":"Antigravity","sampled_at":%q,"windows":[{"window_minutes":300,"used_percent":%d}]}`, at.Format(time.RFC3339Nano), used)
		n.runtimeUsageWindows(h, json.RawMessage(raw), at)
	}
	report(n, now, 10)
	if !n.usageWin.builtinAgyInferred {
		t.Fatal("fixture did not infer an identity")
	}
	h.agyACPPIDs = nil
	restarted := &Node{dir: n.dir, home: t.TempDir()}
	report(restarted, now.Add(time.Minute), 20)
	if got := restarted.usageSnapshot().Accounts; len(got) != 1 || got[0].AccountKey != "" || got[0].Windows[0].UsedPercent != 20 {
		t.Fatalf("restored identity blocked anonymous refresh: %+v", got)
	}
}

func TestRuntimeUsageWindowsPreservesAccountKeyAndEnrichesLegacyAgy(t *testing.T) {
	prev := agyLocalUserStatus
	t.Cleanup(func() { agyLocalUserStatus = prev })
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		conn := &runtimeConn{hello: runtimeHello{Runtime: "agy"}, builtinAgy: true, pid: 31, agyACPPIDs: map[string]int{"one": 32}}
		alice := agyUserIdentity{"alice@example.com", "Google AI Ultra", "acct-digest-alice"}
		bob, ok := parseAgyUserStatusJSON([]byte(`{"userStatus":{"email":"bob@example.com","name":"Bob","userTier":{"name":"Google AI Ultra"}}}`))
		if !ok || bob.name != "bob@example.com" || bob.plan != "Google AI Ultra" || len(bob.accountKey) != 64 {
			t.Fatalf("unexpected parsed user status: %+v ok=%v", bob, ok)
		}
		carol, ok := parseAgyUserStatusJSON([]byte(`{"userStatus":{"email":"carol@example.com","userTier":{"name":"Google AI Pro"}}}`))
		if !ok {
			t.Fatal("failed to parse Carol user status fixture")
		}
		dave := agyUserIdentity{"dave@example.com", "Google AI Ultra", "acct-digest-dave"}
		display := agyUserIdentity{name: "Display Only", plan: "Pro"}
		generic := agyUserIdentity{name: "Antigravity"}
		local := bob
		agyLocalUserStatus = func(_ context.Context, origin agyUsageOrigin) (agyUserIdentity, bool) {
			if origin != (agyUsageOrigin{31, 32}) {
				t.Errorf("wrong status source: %+v", origin)
			}
			return local, true
		}
		send := func(n *Node, h *runtimeConn, id agyUserIdentity, at time.Time, used float64) {
			t.Helper()
			windows := []proto.UsageWindow{}
			if used >= 0 {
				windows = append(windows, proto.UsageWindow{WindowMinutes: 300, UsedPercent: used})
			}
			raw, err := json.Marshal(proto.UsageNodeAccount{AccountKey: id.accountKey, UsageAccount: proto.UsageAccount{
				Provider: "agy", Name: id.name, Plan: id.plan, SampledAt: at, Windows: windows,
			}})
			if err != nil {
				t.Fatal(err)
			}
			n.runtimeUsageWindows(h, raw, at)
			synctest.Wait()
		}
		check := func(n *Node, id agyUserIdentity, used float64) {
			t.Helper()
			got := n.usageSnapshot().Accounts
			if len(got) != 1 || got[0].AccountKey != id.accountKey || got[0].AccountLabel != id.name ||
				got[0].Plan != id.plan || got[0].Name != id.plan || len(got[0].Windows) != 1 || got[0].Windows[0].UsedPercent != used {
				t.Fatalf("want %+v at %.1f%%, got %+v", id, used, got)
			}
		}
		n := &Node{}
		send(n, conn, alice, now, 12.5)
		check(n, alice, 12.5)
		send(n, conn, generic, now.Add(time.Minute), 20)
		check(n, alice, 12.5)

		legacy := &Node{}
		send(legacy, conn, generic, now, 20)
		check(legacy, bob, 20)
		local = carol
		send(legacy, conn, generic, now.Add(time.Minute), 65)
		check(legacy, bob, 65)
		at := now.Add(agyStatusCacheTTL + time.Minute)
		send(legacy, conn, generic, at, 35)
		check(legacy, carol, 35)
		send(legacy, conn, generic, at.Add(time.Minute), -1)
		if got := legacy.usageSnapshot().Accounts; len(got) != 0 {
			t.Fatalf("empty report kept inferred identity: %+v", got)
		}
		send(legacy, conn, generic, at.Add(2*time.Minute), 40)
		check(legacy, carol, 40)
		send(legacy, conn, dave, at.Add(3*time.Minute), 15)
		send(legacy, conn, generic, at.Add(4*time.Minute), 90)
		check(legacy, dave, 15)
		send(legacy, conn, alice, now, 12.5)
		check(legacy, dave, 15)

		multi := &Node{}
		custom := &runtimeConn{hello: runtimeHello{Runtime: "agy-multi"}}
		send(multi, custom, alice, now, 12.5)
		send(multi, custom, carol, now, 15)
		for _, id := range []agyUserIdentity{bob, display} {
			local = id
			send(multi, custom, generic, now.Add(time.Minute), 20)
			if got := multi.usageSnapshot().Accounts; len(got) != 2 {
				t.Fatalf("legacy report modified multi-account runtime: %+v", got)
			}
		}
		n = &Node{}
		send(n, conn, generic, now, 20)
		check(n, display, 20)
		send(n, conn, generic, now.Add(time.Minute), 65)
		check(n, display, 65)

		// The RPC reader must accept a verified report while the older lookup is blocked.
		n = &Node{}
		release := make(chan struct{})
		agyLocalUserStatus = func(ctx context.Context, origin agyUsageOrigin) (agyUserIdentity, bool) {
			select {
			case <-release:
				return display, true
			case <-ctx.Done():
				return agyUserIdentity{}, false
			}
		}
		send(n, conn, generic, now, 20)
		if got := n.usageSnapshot().Accounts; len(got) != 1 || got[0].AccountLabel != "" || time.Now().After(now) {
			t.Fatalf("blocked or missing immediate anonymous reading: %+v", got)
		}
		send(n, conn, alice, now.Add(time.Minute), 12.5)
		close(release)
		synctest.Wait()
		check(n, alice, 12.5)

		// A slow lookup has one total budget. Ignore even a valid answer after it.
		n = &Node{}
		agyLocalUserStatus = func(ctx context.Context, _ agyUsageOrigin) (agyUserIdentity, bool) {
			<-ctx.Done()
			return bob, true
		}
		send(n, conn, generic, now, 20)
		<-time.NewTimer(agyStatusTimeout).C
		synctest.Wait()
		if got := n.usageSnapshot().Accounts; len(got) != 1 || got[0].AccountKey != "" || got[0].AccountLabel != "" {
			t.Fatalf("expired lookup changed anonymous reading: %+v", got)
		}
	})
}

func TestRuntimeUsageWindowsKeysLegacyAgyEmail(t *testing.T) {
	now := time.Now().UTC()
	n := &Node{}
	conn := &runtimeConn{hello: runtimeHello{Runtime: "agy"}}
	aliceKey, bobKey := codexUsageKey("agy:alice@example.com"), codexUsageKey("agy:bob@example.com")
	windows := []proto.UsageWindow{{WindowMinutes: 300, UsedPercent: 25}}
	n.usageWin.accounts = map[string]proto.UsageNodeAccount{
		"agy-launcher:agy-a": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "alice@example.com", SampledAt: now.Add(-time.Minute), Windows: windows},
			AccountKey:   aliceKey, SourceKey: "agy-launcher:agy-a",
		},
	}
	pushEmail := func(node *Node, rt *runtimeConn, email string) {
		t.Helper()
		payload, err := json.Marshal(proto.UsageAccount{
			Provider: "agy", Name: email, Plan: "Pro", SampledAt: now, Windows: windows,
		})
		if err != nil {
			t.Fatal(err)
		}
		node.runtimeUsageWindows(rt, payload, now)
	}

	// First email derives canonical key and deduplicates against the wrapper in the snapshot.
	pushEmail(n, conn, " Alice@Example.COM ")
	got := n.usageSnapshot().Accounts
	if len(got) != 1 || got[0].AccountKey != aliceKey || got[0].SourceKey != "runtime:agy:"+aliceKey || got[0].Plan != "Pro" {
		t.Fatalf("expected keyed companion account deduplicating wrapper, got %+v", got)
	}

	// Switching built-in runtime:agy to Bob evicts runtime:agy:<aliceKey> while leaving agy-launcher:agy-a intact.
	pushEmail(n, conn, "bob@example.com")
	got = n.usageSnapshot().Accounts
	if len(got) != 2 {
		t.Fatalf("expected wrapper Alice and switched runtime Bob, got %+v", got)
	}
	if _, exists := n.usageWin.accounts["runtime:agy:"+aliceKey]; exists {
		t.Fatalf("expected switched built-in runtime:agy to evict old key, got %+v", n.usageWin.accounts)
	}
	if _, exists := n.usageWin.accounts["agy-launcher:agy-a"]; !exists {
		t.Fatalf("expected wrapper source to stay intact, got %+v", n.usageWin.accounts)
	}
	if got := n.usageWin.accounts["runtime:agy:"+bobKey]; got.AccountKey != bobKey || got.SourceKey != "runtime:agy:"+bobKey || got.Plan != "Pro" {
		t.Fatalf("expected switched Bob companion account, got %+v", got)
	}

	// A multi-account custom runtime keeps distinct keyed source entries for legacy emails.
	multi := &Node{}
	multiConn := &runtimeConn{hello: runtimeHello{Runtime: "agy-multi"}}
	pushEmail(multi, multiConn, " Alice@Example.COM ")
	pushEmail(multi, multiConn, "bob@example.com")
	got = multi.usageSnapshot().Accounts
	if len(got) != 2 {
		t.Fatalf("expected two custom runtime accounts, got %+v", got)
	}
	for _, a := range got {
		key := map[string]string{"Alice@Example.COM": aliceKey, "bob@example.com": bobKey}[a.AccountLabel]
		if key == "" || a.AccountKey != key || a.SourceKey != "runtime:agy-multi:"+key || a.Plan != "Pro" {
			t.Fatalf("expected keyed custom runtime account, got %+v", a)
		}
	}
	if _, exists := multi.usageWin.accounts["runtime:agy-multi"]; exists || len(multi.usageWin.accounts) != 2 {
		t.Fatalf("expected distinct runtime source keys, got %+v", multi.usageWin.accounts)
	}
}

func TestRuntimeUsageWindowsKeepsMultipleAccounts(t *testing.T) {
	now := time.Now().UTC()
	n := &Node{}
	conn := &runtimeConn{hello: runtimeHello{Runtime: "agy-multi"}}
	window := proto.UsageWindow{WindowMinutes: 300, UsedPercent: 25}
	push := func(provider, key string, offset time.Duration, windows []proto.UsageWindow) {
		t.Helper()
		payload, err := json.Marshal(proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{Provider: provider, Name: "Example account", SampledAt: now.Add(offset), Windows: windows},
			AccountKey:   key,
		})
		if err != nil {
			t.Fatal(err)
		}
		n.runtimeUsageWindows(conn, payload, now)
	}
	push("antigravity", "", -2*time.Minute, []proto.UsageWindow{window})
	push("agy", "account-a", -time.Minute, []proto.UsageWindow{window})
	push("agy", "account-b", 0, []proto.UsageWindow{window})
	push("agy", "account-a", -2*time.Minute, []proto.UsageWindow{}) // a stale report cannot clear a newer reading
	got := n.usageSnapshot().Accounts
	if len(got) != 2 || got[0].SourceKey != "runtime:agy-multi:account-a" || got[1].SourceKey != "runtime:agy-multi:account-b" {
		t.Fatalf("expected both keyed accounts without the legacy reading, got %+v", got)
	}
	push("claude", "", 0, []proto.UsageWindow{window})
	push("agy", "account-a", 0, []proto.UsageWindow{})
	got = n.usageSnapshot().Accounts
	if len(got) != 2 || got[0].Provider != "claude" || got[0].SourceKey != "runtime:agy-multi" || got[1].SourceKey != "runtime:agy-multi:account-b" {
		t.Fatalf("keyed empty report cleared another account or provider: %+v", got)
	}
}

func TestRuntimeUsageWindowsBuiltinAgySwitchEvictsOldKeyAndPersists(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	n, home := testNode(t)
	n.dir = filepath.Join(home, "node")
	conn := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID}}
	win := func(used float64) []proto.UsageWindow {
		reset := now.Add(2 * time.Hour)
		return []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: used, ResetsAt: &reset, Model: "Gemini Models"}}
	}
	push := func(name, plan, key string, at time.Time, windows []proto.UsageWindow) {
		t.Helper()
		payload, err := json.Marshal(proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: name, Plan: plan, SampledAt: at, Windows: windows},
			AccountKey:   key,
		})
		if err != nil {
			t.Fatal(err)
		}
		n.runtimeUsageWindows(conn, payload, now)
	}

	// Simulate pre-upgrade persisted state with two zombie runtime:agy:* keys.
	if err := n.writeUsageWindowsFile(map[string]proto.UsageNodeAccount{
		"runtime:agy:old-key-1": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "old1@example.com", SampledAt: now.Add(-10 * time.Minute), Windows: win(10)},
			AccountKey:   "old-key-1", SourceKey: "runtime:agy:old-key-1",
		},
		"runtime:agy:old-key-2": {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", Name: "old2@example.com", SampledAt: now.Add(-5 * time.Minute), Windows: win(20)},
			AccountKey:   "old-key-2", SourceKey: "runtime:agy:old-key-2",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Switching built-in runtime:agy to Alice evicts all old runtime:agy:* keys and persists the clean map.
	push("alice@example.com", "Google AI Ultra", "key-alice", now.Add(-2*time.Minute), win(30))
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].SourceKey != "runtime:agy:key-alice" || snap.Accounts[0].AccountKey != "key-alice" {
		t.Fatalf("expected only Alice after evicting stale keys, got %+v", snap.Accounts)
	}
	if len(n.usageWin.accounts) != 1 {
		t.Fatalf("stale keys remained in memory: %+v", n.usageWin.accounts)
	}

	// Switching from Alice to Bob evicts Alice.
	push("bob@example.com", "Google AI Pro", "key-bob", now.Add(-time.Minute), win(40))
	snap = n.usageSnapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].SourceKey != "runtime:agy:key-bob" || snap.Accounts[0].AccountLabel != "bob@example.com" {
		t.Fatalf("expected only Bob after account switch, got %+v", snap.Accounts)
	}

	// Out-of-order stale report from Alice cannot evict Bob or resurrect Alice.
	push("alice@example.com", "Google AI Ultra", "key-alice", now.Add(-2*time.Minute), win(35))
	snap = n.usageSnapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].SourceKey != "runtime:agy:key-bob" {
		t.Fatalf("stale report corrupted active account: %+v", snap.Accounts)
	}

	// Restarting the node restores only Bob (evicted Alice did not stay on disk).
	restarted, _ := testNode(t)
	restarted.dir = n.dir
	restarted.restoreUsageWindows(now)
	if len(restarted.usageWin.accounts) != 1 || restarted.usageWin.accounts["runtime:agy:key-bob"].AccountKey != "key-bob" {
		t.Fatalf("restart restored stale runtime:agy accounts: %+v", restarted.usageWin.accounts)
	}

	// Verified switch to Carol with empty windows evicts Bob cleanly.
	push("carol@example.com", "", "key-carol", now, []proto.UsageWindow{})
	if snap = n.usageSnapshot(); len(snap.Accounts) != 0 || len(n.usageWin.accounts) != 0 {
		t.Fatalf("verified switch with empty windows left stale account behind: %+v / %+v", snap.Accounts, n.usageWin.accounts)
	}
}

func TestRuntimeUsageWindowsBuiltinAgyIsolation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	n := &Node{}
	win := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}
	n.usageWin.accounts = map[string]proto.UsageNodeAccount{
		"runtime:agy:key-alice": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "alice@example.com", SampledAt: now.Add(-5 * time.Minute), Windows: win},
			AccountKey:   "key-alice", SourceKey: "runtime:agy:key-alice",
		},
		"runtime:agydesktop": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "Antigravity Desktop", SampledAt: now, Windows: win},
			SourceKey:    "runtime:agydesktop",
		},
		"runtime:agydesktop:key-desk": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "desk@example.com", SampledAt: now, Windows: win},
			AccountKey:   "key-desk", SourceKey: "runtime:agydesktop:key-desk",
		},
		"runtime:antigravity-desktop:key-desk2": {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", Name: "desk2@example.com", SampledAt: now, Windows: win},
			AccountKey:   "key-desk2", SourceKey: "runtime:antigravity-desktop:key-desk2",
		},
		"agy-launcher:1234567890abcdef": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "alice@example.com", SampledAt: now, Windows: win},
			AccountKey:   "key-alice", SourceKey: "agy-launcher:1234567890abcdef",
		},
		"runtime:custom-agy:key-ext": {
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "ext@example.com", SampledAt: now, Windows: win},
			AccountKey:   "key-ext", SourceKey: "runtime:custom-agy:key-ext",
		},
		"runtime:agy": {
			UsageAccount: proto.UsageAccount{Provider: "claude", Name: "Claude", SampledAt: now, Windows: win},
			SourceKey:    "runtime:agy",
		},
		"codex:home-digest": {
			UsageAccount: proto.UsageAccount{Provider: "codex", Name: "Codex Pro", SampledAt: now, Windows: win},
			AccountKey:   "codex-key", SourceKey: "codex:home-digest",
		},
	}

	// Even though unrelated sources have SampledAt == now (newer than -1m), switching runtime:agy to Bob at -1m
	// must evict only runtime:agy:key-alice and leave every other source intact.
	conn := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID}}
	payload, err := json.Marshal(proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{Provider: "agy", Name: "bob@example.com", Plan: "Google AI Pro", SampledAt: now.Add(-time.Minute), Windows: win},
		AccountKey:   "key-bob",
	})
	if err != nil {
		t.Fatal(err)
	}
	n.runtimeUsageWindows(conn, payload, now)

	if _, exists := n.usageWin.accounts["runtime:agy:key-alice"]; exists {
		t.Fatalf("expected runtime:agy:key-alice to be evicted: %+v", n.usageWin.accounts)
	}
	for _, wantSource := range []string{
		"runtime:agy:key-bob",
		"runtime:agydesktop",
		"runtime:agydesktop:key-desk",
		"runtime:antigravity-desktop:key-desk2",
		"agy-launcher:1234567890abcdef",
		"runtime:custom-agy:key-ext",
		"runtime:agy",
		"codex:home-digest",
	} {
		if _, exists := n.usageWin.accounts[wantSource]; !exists {
			t.Errorf("source %q was wrongly evicted during runtime:agy account switch", wantSource)
		}
	}
	if len(n.usageWin.accounts) != 8 {
		t.Fatalf("unexpected account count %d: %+v", len(n.usageWin.accounts), n.usageWin.accounts)
	}
}

func TestRuntimeUsageWindowsBuiltinAgyTransientFailuresPreserveCache(t *testing.T) {
	checkAgySwitchAndDegradedReports(t, "bob@example.com", "key-bob")
}

func TestRuntimeUsageWindowsBuiltinAgySwitchToDisplayNameEvictsOldKey(t *testing.T) {
	checkAgySwitchAndDegradedReports(t, "Bob Example", "")
}

func checkAgySwitchAndDegradedReports(t *testing.T, name, key string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	switched := now.Add(-3 * time.Minute)
	n := &Node{}
	conn := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID}, builtinAgy: true, pid: 31, agyACPPIDs: map[string]int{"one": 32}}
	alice := agyUserIdentity{name: "alice@example.com", plan: "Google AI Ultra", accountKey: "key-alice"}
	prev := agyLocalUserStatus
	t.Cleanup(func() { agyLocalUserStatus = prev })
	agyLocalUserStatus = func(context.Context, agyUsageOrigin) (agyUserIdentity, bool) {
		t.Error("queried local status for a verified account")
		return alice, true
	}
	push := func(label, plan, account string, at time.Time, used float64) {
		t.Helper()
		windows := []proto.UsageWindow{}
		if used >= 0 {
			windows = append(windows, proto.UsageWindow{WindowMinutes: 300, UsedPercent: used})
		}
		raw, err := json.Marshal(proto.UsageNodeAccount{AccountKey: account, UsageAccount: proto.UsageAccount{
			Provider: "agy", Name: label, Plan: plan, SampledAt: at, Windows: windows,
		}})
		if err != nil {
			t.Fatal(err)
		}
		n.runtimeUsageWindows(conn, raw, now)
	}
	push(alice.name, alice.plan, alice.accountKey, now.Add(-5*time.Minute), 20)
	n.usageWin.agyIdentity = &agyUsageIdentity{origin: agyUsageOrigin{31, 32}, at: now.Add(-time.Minute), value: alice}
	push(name, "Google AI Pro", key, switched, 25)
	if n.usageWin.agyIdentity != nil {
		t.Fatal("switch kept Alice's local identity")
	}
	source := "runtime:agy"
	if key != "" {
		source += ":" + key
	}
	check := func() {
		t.Helper()
		got := n.usageWin.accounts[source]
		if len(n.usageWin.accounts) != 1 || got.AccountLabel != name || got.Name != "Google AI Pro" ||
			got.Plan != "Google AI Pro" || got.AccountKey != key || !got.SampledAt.Equal(switched) ||
			len(got.Windows) != 1 || got.Windows[0].UsedPercent != 25 {
			t.Fatalf("verified account replaced or modified: %+v", n.usageWin.accounts)
		}
	}
	check()
	n.runtimeUsageWindows(conn, []byte(`{"provider":`), now)
	n.runtimeUsageWindows(conn, []byte(fmt.Sprintf(`{"provider":"agy","name":"Antigravity","sampled_at":%q}`, now.Format(time.RFC3339))), now)
	push("Antigravity", "", "", now, -1)
	check()
	push("Antigravity", "", "", now.Add(-2*time.Minute), 45)
	check()
	push("Antigravity", "g1-ultra-tier", "", now.Add(-time.Minute), 60)
	check()
	push("carol@example.com", "Google AI Ultra", "key-carol", now, 10)
	got := n.usageSnapshot().Accounts
	if len(n.usageWin.accounts) != 1 || len(got) != 1 || got[0].SourceKey != "runtime:agy:key-carol" || got[0].AccountLabel != "carol@example.com" {
		t.Fatalf("switch after degraded reports did not replace Bob: %+v", got)
	}
}

func TestUsageWindowRefreshKeepsInstanceLookupsAndClocksSeparate(t *testing.T) {
	nowA := time.Now().UTC().Truncate(time.Second)
	nowB := nowA.Add(-time.Minute)
	var callsA, callsB atomic.Int32
	newNode := func(at time.Time, calls *atomic.Int32) *Node {
		n := &Node{home: t.TempDir(), dir: t.TempDir()}
		WithUsageWindowClock(func() time.Time { return at })(n)
		WithCodexUsageCLI(func() (string, error) {
			calls.Add(1)
			return "", os.ErrNotExist
		})(n)
		return n
	}
	a, b := newNode(nowA, &callsA), newNode(nowB, &callsB)
	ctx, cancel := context.WithCancel(t.Context())
	start := make(chan struct{})
	var rounds sync.WaitGroup
	for _, n := range []*Node{a, b} {
		rounds.Add(1)
		go func(n *Node) {
			defer rounds.Done()
			<-start
			n.refreshUsageWindows(ctx)
		}(n)
	}
	close(start)
	rounds.Wait()
	if callsA.Load() != 1 || callsB.Load() != 1 || !a.usageWin.at.Equal(nowA) || !b.usageWin.at.Equal(nowB) {
		t.Fatalf("instance state crossed: calls A=%d B=%d at A=%s B=%s", callsA.Load(), callsB.Load(), a.usageWin.at, b.usageWin.at)
	}
	cancel()
	a.refreshUsageWindows(ctx)
	if callsA.Load() != 1 || !a.usageWin.at.Equal(nowA) {
		t.Fatal("a canceled round must not invoke the lookup or replace the sample time")
	}
}

func useFakeCodexUsageApp(t *testing.T) func() (string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake app-server launcher uses a POSIX shell")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\nexec " + shellQuote(binary) + " -test.run='^TestFakeCodexUsageApp$'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_TEST_CODEX_USAGE_APP", "1")
	return func() (string, error) { return cli, nil }
}

func writeCodexUsageReply(t *testing.T, home, result string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "fixture-usage-result"), []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestFakeCodexUsageApp supplies the official app-server JSON-RPC contract to the collector's real stdio client.
func TestFakeCodexUsageApp(t *testing.T) {
	if os.Getenv("PERSONA_TEST_CODEX_USAGE_APP") == "" {
		return
	}
	home := os.Getenv("CODEX_HOME")
	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	var initialized bool
	for scanner.Scan() {
		var message struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			t.Fatal(err)
		}
		switch message.Method {
		case "initialize":
			_ = out.Encode(map[string]any{"id": message.ID, "result": map[string]any{}})
		case "initialized":
			initialized = true
		case "account/rateLimits/read":
			if p := os.Getenv("HTTPS_PROXY"); p != "" {
				_ = os.WriteFile(filepath.Join(home, "fixture-usage-https-proxy"), []byte(p), 0o600)
			}
			var params map[string]bool
			if err := json.Unmarshal(message.Params, &params); err != nil || !initialized || !params["excludeResetCreditDetails"] {
				t.Fatal("unexpected usage request")
			}
			body, err := os.ReadFile(filepath.Join(home, "fixture-usage-result"))
			if err != nil {
				t.Fatal(err)
			}
			if string(body) == "block" {
				if err := os.WriteFile(filepath.Join(home, "fixture-usage-started"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				continue
			}
			_ = out.Encode(map[string]any{"id": message.ID, "result": json.RawMessage(body)})
		default:
			t.Fatalf("unexpected app-server method %q", message.Method)
		}
	}
}
