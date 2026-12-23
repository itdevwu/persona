package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePrograms puts shell scripts of these names first on PATH and forgets what was probed before and after.
func fakePrograms(t *testing.T, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resetProbe()
	t.Cleanup(resetProbe)
}

// A bwrap killed before it answered says nothing about the machine; one that answered no, or is missing, does.
func TestProbeTellsCutShortFromRefused(t *testing.T) {
	second := filepath.Join(t.TempDir(), "second")
	for _, c := range []struct {
		name, bwrap, why string
		transient        bool
	}{
		{"killed", "kill -9 $$", "signal: killed", true},
		{"killed at the mounts", "test -e " + second + " && kill -9 $$; : > " + second, "signal: killed", true},
		{"namespaces refused", "echo 'No permissions to create new namespace' >&2; exit 1", "No permissions", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakePrograms(t, map[string]string{"bwrap": c.bwrap})
			if sup := Probe(); sup.Available() || sup.Transient != c.transient || !strings.Contains(sup.Why, c.why) {
				t.Fatalf("%+v, want transient %v and %q", sup, c.transient, c.why)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		fakePrograms(t, nil)
		t.Setenv("PATH", t.TempDir())
		if sup := Probe(); sup.Available() || sup.Transient || sup.Reason == nil || sup.Reason.Key != "extension-status.sandbox_no_bwrap" {
			t.Fatalf("%+v", sup)
		}
	})
}

func TestCutShortByDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := exec.CommandContext(ctx, "sleep", "60").Run(); err == nil || !cutShort(ctx, err) {
		t.Fatalf("a probe past its deadline: %v", err)
	}
	if err := exec.CommandContext(t.Context(), "false").Run(); err == nil || cutShort(t.Context(), err) {
		t.Fatalf("a probe that answered no: %v", err)
	}
}

// The strict probe is kept for the process's life, so one that was cut short must not be.
func TestStrictProbeTriesAgainAfterCutShort(t *testing.T) {
	self := filepath.Join(t.TempDir(), "personad")
	fakePrograms(t, map[string]string{"bwrap": "kill -9 $$"})
	if err := ProbeStrict(self); err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("cut short: %v", err)
	}
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": "kill -9 $$"})
	if err := ProbeStrict(self); err == nil || !strings.Contains(err.Error(), "resource enforcement") {
		t.Fatalf("the resource check cut short: %v", err)
	}
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": "exit 0"})
	if err := ProbeStrict(self); err != nil {
		t.Fatalf("the machine answers now: %v", err)
	}
	fakePrograms(t, map[string]string{"bwrap": "exit 1"})
	if err := ProbeStrict(self); err != nil {
		t.Fatalf("a settled answer is kept: %v", err)
	}
}
