package localext

import "testing"

func TestCallerRootsRuntimeWorkerResolution(t *testing.T) {
	const (
		localCwd  = "/home/example/.persona/tracks/qa-parent"
		spaceCwd  = "/home/example/.persona/tracks/qa-space"
		nestedCwd = "/home/example/.persona/tracks/qa-nested"
		liveCwd   = "/home/example/.persona/tracks/qa-live"
	)
	roots := NewCallerRoots()
	roots.Put(100, "parent-chat", localCwd)

	// Verified active runtime worker receives its node-trusted directory.
	roots.AddRuntimeWorker(200, "agy-space", true, true, func() string { return spaceCwd })

	// Cross-session nested runtime worker under parent-chat (pid 100).
	roots.AddRuntimeWorker(300, "agy-nested", true, true, func() string { return nestedCwd })

	// Unbound / closed / revoked tracked runtime worker with valid lineage: must never call
	// trustedCwd and must install a barrier that blocks borrowing an outer ancestor's directory.
	unboundLookupCalled := false
	roots.AddRuntimeWorker(400, "agy-unbound", true, false, func() string {
		unboundLookupCalled = true
		return "/should/never/be/used"
	})
	if unboundLookupCalled {
		t.Fatal("unbound runtime worker invoked trustedCwd callback")
	}

	// Invalid-lineage worker claim: must be ignored and must not poison an existing root (pid 100).
	invalidLookupCalled := false
	roots.AddRuntimeWorker(100, "agy-spoof", false, false, func() string {
		invalidLookupCalled = true
		return "/forged"
	})
	roots.AddRuntimeWorker(100, "agy-spoof-bound", false, true, func() string {
		invalidLookupCalled = true
		return "/forged"
	})
	if invalidLookupCalled {
		t.Fatal("invalid-lineage runtime worker invoked trustedCwd callback")
	}

	// Local process root keeps precedence over a runtime worker on the same PID.
	roots.AddRuntimeWorker(100, "agy-collision", true, true, func() string { return "/wrong" })
	roots.AddRuntimeWorker(100, "agy-collision-barrier", true, false, nil)

	// Stale unbound barrier on pid 500 upgrades cleanly when a verified bound worker owns pid 500.
	roots.AddRuntimeWorker(500, "agy-stale", true, false, nil)
	roots.AddRuntimeWorker(500, "agy-live", true, true, func() string { return liveCwd })
	// A subsequent unbound record for pid 500 must not downgrade the live bound worker.
	roots.AddRuntimeWorker(500, "agy-stale-later", true, false, nil)

	// Active bound worker with empty trusted cwd still prevents borrowing parent-chat's directory.
	roots.AddRuntimeWorker(600, "agy-empty-cwd", true, true, func() string { return "" })

	identity := func(k string) string { return k }
	for _, tc := range []struct {
		name    string
		pids    []int
		session string
		want    string
	}{
		{"verified worker own pid", []int{200}, "agy-space", spaceCwd},
		{"verified worker descendant", []int{201, 200}, "agy-space", spaceCwd},
		{"verified worker wrong session", []int{201, 200}, "agy-other", ""},
		{"nested worker own session", []int{301, 300, 100}, "agy-nested", nestedCwd},
		{"nested worker cannot borrow parent", []int{301, 300, 100}, "parent-chat", ""},
		{"unbound worker refused", []int{401, 400}, "agy-unbound", ""},
		{"unbound worker barrier blocks outer parent", []int{401, 400, 100}, "parent-chat", ""},
		{"local root survives invalid lineage and collisions", []int{101, 100}, "parent-chat", localCwd},
		{"barrier upgraded by live bound worker", []int{501, 500}, "agy-live", liveCwd},
		{"bound worker with empty cwd returns empty", []int{601, 600, 100}, "agy-empty-cwd", ""},
		{"bound worker with empty cwd still blocks parent", []int{601, 600, 100}, "parent-chat", ""},
		{"empty session returns empty", []int{200}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := roots.Resolve(tc.pids, tc.session, identity); got != tc.want {
				t.Fatalf("Resolve(%v, %q) = %q, want %q", tc.pids, tc.session, got, tc.want)
			}
		})
	}
}
