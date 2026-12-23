//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/githubdiag"
)

func TestGitHubPauseRetainsCauseAndResume(t *testing.T) {
	s, _, _, _, forge := deployService(t)
	forge.err = fmt.Errorf("network unavailable")
	first := s.compareGitHub(context.Background(), "o/r", 9, oldHub)
	second := s.compareGitHub(context.Background(), "o/r", 10, oldHub)
	if first.State != deployUnknown || second.State != deployUnknown || forge.calls != 1 {
		t.Fatalf("unexpected checks: %+v %+v calls=%d", first, second, forge.calls)
	}
	if !strings.Contains(second.Err.Error(), "network unavailable") ||
		!strings.Contains(second.Err.Error(), s.deploy.githubDown.UTC().Format(time.RFC3339)) {
		t.Fatalf("lost pause cause or recovery time: %v", second.Err)
	}
}

func TestGitHubRateLimitPauseReportsOriginalResponse(t *testing.T) {
	s, _, _, _, forge := deployService(t)
	forge.err = githubdiag.NewReadError(403, "rate_limit",
		"message=API rate limit exceeded; X-RateLimit-Limit=60; X-RateLimit-Remaining=0; X-RateLimit-Resource=core; X-GitHub-Request-Id=request-pause")
	first := s.compareGitHub(context.Background(), "o/r", 9, oldHub)
	paused := s.compareGitHub(context.Background(), "o/r", 10, oldHub)
	if first.State != deployUnknown || paused.State != deployUnknown || forge.calls != 1 {
		t.Fatalf("unexpected requests or states: %+v %+v requests=%d", first, paused, forge.calls)
	}
	resume := s.deploy.githubDown.UTC().Format(time.RFC3339)
	for _, want := range []string{first.Err.Error(), resume, "403", "rate_limit", "X-RateLimit-Remaining=0", "request-pause"} {
		if !strings.Contains(paused.Err.Error(), want) {
			t.Errorf("paused response lost %q: %v", want, paused.Err)
		}
	}
	if strings.Contains(paused.Err.Error(), "did not answer a moment ago") {
		t.Fatalf("generic pause reason remains: %v", paused.Err)
	}
	t.Logf("first request failure: %v", first.Err)
	t.Logf("paused response: %v; actual GitHub requests=%d", paused.Err, forge.calls)
}

func TestGitHubPermissionDoesNotPauseOtherPRs(t *testing.T) {
	s, _, _, _, forge := deployService(t)
	forge.err = githubdiag.NewReadError(403, "permission", "message=forbidden")
	s.compareGitHub(context.Background(), "o/r", 9, oldHub)
	s.compareGitHub(context.Background(), "o/r", 10, oldHub)
	if forge.calls != 2 || !s.deploy.githubDown.IsZero() {
		t.Fatalf("permission failure paused unrelated checks: calls=%d pause=%v", forge.calls, s.deploy.githubDown)
	}
}

func TestRepairedReceiptOverridesCachedOutage(t *testing.T) {
	s, _, _, _, forge := deployService(t)
	path := filepath.Join(t.TempDir(), deployedCommitsName)
	s.deploy.listPaths = []string{path}
	forge.err = fmt.Errorf("network unavailable")
	pr := "https://github.com/o/r/pull/9"
	if r := s.checkDeployed(context.Background(), pr); r.State != deployUnknown {
		t.Fatalf("expected outage, got %+v", r)
	}
	text := deployedCommitsHeader + "\n# repo: o/r\n" + oldHub + " build\n" + mergeSHA + " fix (#9)\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if r := s.checkDeployed(context.Background(), pr); r.State != deployIn || forge.calls != 1 {
		t.Fatalf("fresh receipt did not bypass cached outage: %+v calls=%d", r, forge.calls)
	}
}
