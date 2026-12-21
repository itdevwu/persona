package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestExplicitTeamDatabase(t *testing.T) {
	t.Setenv("PGDATABASE", "ambient")
	for _, raw := range []string{"", "postgres://host", "postgres://host/", "postgres://host/?dbname=ambient", "postgres://host/a/b", "postgres://hidden:%zz@host/team"} {
		_, err := teamDatabase(raw)
		if err == nil || strings.Contains(err.Error(), "hidden") {
			t.Fatal("malformed or unspecified database should yield a generic error")
		}
	}
	config, err := teamDatabase("postgres://localhost/team?sslmode=disable")
	if err != nil || config.ConnConfig.Database != "team" {
		t.Fatal("an explicit team database should be accepted")
	}
}

func TestOnlyLiteralLoopback(t *testing.T) {
	for _, addr := range []string{":18082", "localhost:80", "192.0.2.10:8080", "[::]:8080"} {
		err := run([]string{"serve", "-listen", addr})
		if err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("unexpected result for %q: %v", addr, err)
		}
	}
}

func runCaptureStdout(t *testing.T, args []string) (string, error) {
	t.Helper()
	prev := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = prev }()
	runErr := run(args)
	_ = w.Close()
	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

func TestHelpFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-h"},
		{"--help"},
		{"-help"},
		{"help"},
		{"serve", "-h"},
		{"serve", "-help"},
		{"serve", "-listen", "127.0.0.1:18082", "-h"},
		{"grant", "-h"},
		{"grant", "team", "alice", "-h"},
		{"revoke", "-h"},
		{"revoke", "team", "--help"},
		{"publish", "-h"},
		{"publish", "-expected", "0", "-h"},
		{"read", "-revision", "1", "--help"},
		{"approve", "-revision", "1", "-help"},
	} {
		out, err := runCaptureStdout(t, args)
		if err != nil || out != usage+"\n" {
			t.Errorf("run(%q) = (%q, %v), want usage on stdout and nil error", args, out, err)
		}
	}

	for _, args := range [][]string{
		{"bogus", "-h"},
		{"bogus", "--help"},
		{"help", "bogus"},
		{"-h", "extra"},
		{"serve", "-bogus", "-h"},
	} {
		out, err := runCaptureStdout(t, args)
		if err == nil || out != "" {
			t.Errorf("run(%q) = (%q, %v), want empty stdout and usage error", args, out, err)
		}
	}
}
