package deployverify

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/githubdiag"
)

const githubSoftPause = 10 * time.Second

type githubSoftFailure struct {
	until      time.Time
	err        error
	suppressed int
}

// GitHubSoft throttles local authentication and per-PR permission failures without pausing GitHub globally.
type GitHubSoft struct {
	mu       sync.Mutex
	failures map[string]githubSoftFailure
}

func SoftKeys(repo string, number int) []string {
	return []string{"auth", "permission:" + repo + "#" + strconv.Itoa(number)}
}

func SoftKey(repo string, number int, err error) string {
	switch {
	case errors.Is(err, githubdiag.ErrUnconfigured):
		return "auth"
	case githubdiag.IsPermission(err):
		return "permission:" + repo + "#" + strconv.Itoa(number)
	default:
		return ""
	}
}

func (t *GitHubSoft) Cooldown(keys []string, authReady func() bool) (error, bool) {
	for _, key := range keys {
		t.mu.Lock()
		failure, ok := t.failures[key]
		active := ok && time.Now().Before(failure.until)
		t.mu.Unlock()
		if !active {
			continue
		}
		if key == "auth" && authReady != nil && authReady() {
			t.mu.Lock()
			delete(t.failures, key)
			t.mu.Unlock()
			continue
		}
		t.mu.Lock()
		failure, ok = t.failures[key]
		if !ok || !time.Now().Before(failure.until) {
			t.mu.Unlock()
			continue
		}
		failure.suppressed++
		t.failures[key] = failure
		t.mu.Unlock()
		return fmt.Errorf("GitHub verification cooldown until %s; original failure: %w", failure.until.UTC().Format(time.RFC3339), failure.err), true
	}
	return nil, false
}

func (t *GitHubSoft) Note(key string, err error, logf func(string, ...any)) {
	if key == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.failures == nil || len(t.failures) > 500 {
		t.failures = map[string]githubSoftFailure{}
	}
	previous := t.failures[key]
	if now.Before(previous.until) {
		previous.suppressed++
		t.failures[key] = previous
		t.mu.Unlock()
		return
	}
	suppressed := previous.suppressed
	t.failures[key] = githubSoftFailure{until: now.Add(githubSoftPause), err: err}
	t.mu.Unlock()
	reason := "no global pause for permission errors"
	if errors.Is(err, githubdiag.ErrUnconfigured) {
		reason = "no global pause for unconfigured authentication"
	}
	repeats := ""
	if suppressed > 0 {
		repeats = fmt.Sprintf("; suppressed %d repeats", suppressed)
	}
	if logf != nil {
		logf("deploy verification unavailable: %v; %s; retry after %s%s", err, reason, now.Add(githubSoftPause).UTC().Format(time.RFC3339), repeats)
	}
}

func (t *GitHubSoft) Clear(keys ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, key := range keys {
		delete(t.failures, key)
	}
}
