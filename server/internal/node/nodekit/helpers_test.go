package nodekit

import (
	"testing"
	"time"
)

func TestComparableModeNamesTheDefault(t *testing.T) {
	for in, want := range map[string]string{"": "default", "default": "default", "plan": "plan", "bypassPermissions": "bypassPermissions"} {
		if got := ComparableMode(in); got != want {
			t.Errorf("ComparableMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSystemdVersion(t *testing.T) {
	for in, want := range map[string]int{
		"systemd 255 (255.4-1ubuntu8)\n+PAM +AUDIT": 255,
		"systemd 239 (239-74.el8)":                  239,
		"systemd abc":                               0,
		"":                                          0,
		"not systemd 255":                           0,
	} {
		if got := ParseSystemdVersion(in); got != want {
			t.Errorf("ParseSystemdVersion(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestPasswdShell(t *testing.T) {
	passwd := "root:x:0:0:root:/root:/bin/bash\nme:x:501:20::/Users/me:/bin/zsh\n# comment\n"
	if s := PasswdShell(passwd, 0); s != "bash" {
		t.Errorf("uid 0: %q", s)
	}
	if s := PasswdShell(passwd, 501); s != "zsh" {
		t.Errorf("uid 501: %q", s)
	}
	if s := PasswdShell(passwd, 7); s != "" {
		t.Errorf("uid 7: %q", s)
	}
}

func TestPendingWatchDelayBacksOffForLongLivedDBHistory(t *testing.T) {
	if got := PendingWatchDelay(0); got != 500*time.Millisecond {
		t.Fatalf("attempt 0 = %v, want 500ms", got)
	}
	if got := PendingWatchDelay(119); got != 500*time.Millisecond {
		t.Fatalf("attempt 119 = %v, want 500ms", got)
	}
	if got := PendingWatchDelay(120); got != 2*time.Second {
		t.Fatalf("attempt 120 = %v, want 2s", got)
	}
	if got := PendingWatchDelay(150); got != 5*time.Second {
		t.Fatalf("attempt 150 = %v, want 5s", got)
	}
	if got := PendingWatchDelay(200); got != 15*time.Second {
		t.Fatalf("attempt 200 = %v, want 15s", got)
	}
}

func TestHealthReportTitle(t *testing.T) {
	for name, want := range map[string]string{
		"2026 体检报告-20261106-093000.pdf":   "2026 体检报告",
		"2026 体检报告-20261106-093000-2.pdf": "2026 体检报告",
		"-20261106-093000.pdf":            "-20261106-093000",
		"血常规.png":                         "血常规",
	} {
		if got := HealthReportTitle(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
