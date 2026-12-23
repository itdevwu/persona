package deployverify

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/githubdiag"
)

func TestGitHubPermissionCooldownIsScopedToPR(t *testing.T) {
	var throttle GitHubSoft
	err := githubdiag.NewReadError(403, "permission", "message=forbidden")
	key9, key10, other := SoftKey("o/r", 9, err), SoftKey("o/r", 10, err), SoftKey("o/other", 11, err)
	throttle.Note(key9, err, nil)
	if _, ok := throttle.Cooldown([]string{key9}, nil); !ok {
		t.Fatal("same PR was not cooled down")
	}
	for _, key := range []string{key10, other} {
		if _, ok := throttle.Cooldown([]string{key}, nil); ok {
			t.Fatalf("unrelated PR was cooled down: %s", key)
		}
	}
	throttle.Clear(key9)
	if _, ok := throttle.Cooldown([]string{key9}, nil); ok {
		t.Fatal("successful verification did not clear the PR permission cooldown")
	}
}

func TestGitHubSoftCooldownChecksAuthReadinessLazily(t *testing.T) {
	var throttle GitHubSoft
	calls := 0
	authReady := func() bool {
		calls++
		return true
	}

	if _, ok := throttle.Cooldown([]string{"auth"}, authReady); ok {
		t.Fatal("missing auth cooldown was active")
	}
	if calls != 0 {
		t.Fatalf("authReady called without an auth cooldown: %d", calls)
	}

	permissionErr := githubdiag.NewReadError(403, "permission", "message=forbidden")
	permissionKey := SoftKey("o/r", 9, permissionErr)
	throttle.Note(permissionKey, permissionErr, nil)
	if _, ok := throttle.Cooldown([]string{permissionKey}, authReady); !ok {
		t.Fatal("permission cooldown was not active")
	}
	if calls != 0 {
		t.Fatalf("authReady called for a permission cooldown: %d", calls)
	}

	throttle.Note("auth", githubdiag.ErrUnconfigured, nil)
	if _, ok := throttle.Cooldown([]string{"auth"}, authReady); ok {
		t.Fatal("recovered auth cooldown remained active")
	}
	if calls != 1 {
		t.Fatalf("authReady calls = %d, want 1", calls)
	}
	if _, ok := throttle.Cooldown([]string{"auth"}, authReady); ok {
		t.Fatal("cleared auth cooldown became active again")
	}
	if calls != 1 {
		t.Fatalf("authReady called after the cooldown was cleared: %d", calls)
	}
}

func TestGitHubSoftCooldownResetsSuppressionAcrossCycles(t *testing.T) {
	var throttle GitHubSoft
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	key := SoftKey("o/r", 9, githubdiag.ErrUnconfigured)
	throttle.Note(key, githubdiag.ErrUnconfigured, logf)
	throttle.Cooldown([]string{key}, nil)
	throttle.failures[key] = githubSoftFailure{until: time.Now().Add(-time.Second), err: githubdiag.ErrUnconfigured, suppressed: 1}
	throttle.Note(key, githubdiag.ErrUnconfigured, logf)
	if len(logs) != 2 || !strings.Contains(logs[1], "suppressed 1 repeats") {
		t.Fatalf("first cooldown cycle logs = %q", logs)
	}
	throttle.failures[key] = githubSoftFailure{until: time.Now().Add(-time.Second), err: githubdiag.ErrUnconfigured}
	throttle.Note(key, githubdiag.ErrUnconfigured, logf)
	if len(logs) != 3 || strings.Contains(logs[2], "suppressed") {
		t.Fatalf("second cooldown cycle logs = %q", logs)
	}
}

func TestGitHubSoftSuccessClearsHistory(t *testing.T) {
	var throttle GitHubSoft
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	key := SoftKey("o/r", 9, githubdiag.NewReadError(403, "permission", "message=forbidden"))
	throttle.Note(key, githubdiag.NewReadError(403, "permission", "message=forbidden"), logf)
	throttle.Cooldown([]string{key}, nil)
	throttle.Clear(SoftKeys("o/r", 9)...)
	throttle.Note(key, githubdiag.NewReadError(403, "permission", "message=forbidden"), logf)
	if len(logs) != 2 || strings.Contains(logs[1], "suppressed") {
		t.Fatalf("history survived successful verification: logs=%q", logs)
	}
}

func TestGitHubSoftFailureStateIsBounded(t *testing.T) {
	throttle := GitHubSoft{failures: map[string]githubSoftFailure{}}
	for i := range 501 {
		throttle.failures[fmt.Sprintf("permission:o/r#%d", i)] = githubSoftFailure{}
	}
	throttle.Note("auth", githubdiag.ErrUnconfigured, nil)
	if len(throttle.failures) > 1 {
		t.Fatalf("soft failure state grew beyond its bound: %d", len(throttle.failures))
	}
}
