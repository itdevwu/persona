//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/githubdiag"
)

type noAnonymousGitHub struct{ calls int }

func (f *noAnonymousGitHub) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls++
	return nil, fmt.Errorf("anonymous HTTP must not be used")
}

const fakeGitHubCLIVersionScript = `if [ "$1" = "--version" ]; then
printf 'gh version 2.0.0 (2024-01-01)\nhttps://github.com/cli/cli/releases/tag/v2.0.0\n'
exit 0
fi
`

func TestGitHubSameNamedProgramUsesUnconfiguredPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
	printf 'different-tool version 1.0\n'
	exit 0
fi
printf 'Error: unknown flag: --include\n' >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	transport := &noAnonymousGitHub{}
	s, _, todo := newSupervisedService(t)
	ctx := context.Background()
	s.setTaskStage(ctx, todo.ID, "review", "https://github.com/o/r/pull/9")
	s.deploy.forge = githubForge{base: "https://api.github.com", client: &http.Client{Transport: transport}}
	s.deploy.hubBuild = func(context.Context) (string, string, error) { return "dev", "", nil }
	s.deploy.listPaths = []string{}

	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "GitHub authentication unavailable") {
		t.Fatalf("same-named program did not block acceptance with a connection diagnostic: %v", err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil || len(got.Supervision.Reviews) != 0 {
		t.Fatal("unverified delivery changed the review ledger")
	}
	if transport.calls != 0 {
		t.Fatalf("anonymous HTTP calls = %d", transport.calls)
	}
}

func fakeDeliveryGHStderr(t *testing.T, stderrText string, exit int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" + fakeGitHubCLIVersionScript + "/bin/cat >&2 <<'STDERR'\n" + stderrText + "\nSTDERR\n" + fmt.Sprintf("exit %d\n", exit)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestGitHubCLINetworkFailureIsNotUnconfigured(t *testing.T) {
	t.Run("transient network errors fail closed under merged gate", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			stderr string
		}{
			{"dns", `error connecting to api.github.com: lookup api.github.com: no such host`},
			{"tls", `Post "https://api.github.com/repos/o/r/pulls/9": tls: handshake failure`},
			{"proxy", `Get "https://api.github.com/repos/o/r/pulls/9": proxyconnect tcp: dial tcp 127.0.0.1:8080: connect: connection refused`},
			{"proxy_auth", `Get "https://api.github.com/repos/o/r/pulls/9": proxyconnect tcp: HTTP 407: Proxy Authentication Required`},
			{"proxy_auth_plain", `HTTP 407: Proxy Authentication Required`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fakeDeliveryGHStderr(t, tc.stderr, 1)
				var out json.RawMessage
				err := githubdiag.CLIGet(context.Background(), "/repos/o/r/pulls/9", &out)
				if err == nil {
					t.Fatal("expected CLI network error")
				}
				if errors.Is(err, errGitHubUnconfigured) {
					t.Fatalf("network error wrongly classified as unconfigured: %v", err)
				}

				// End-to-end check: under default merged gate, PR verification must fail closed with
				// delivery_verification_unavailable rather than treating it as delivery_host_not_connected.
				s, _, todo := newSupervisedService(t)
				ctx := context.Background()
				s.setTaskStage(ctx, todo.ID, "review", "https://github.com/o/r/pull/9")
				s.deploy.forge = githubForge{base: "https://api.github.com", client: &http.Client{Transport: &noAnonymousGitHub{}}}
				s.deploy.hubBuild = func(context.Context) (string, string, error) { return "dev", "", nil }
				s.deploy.listPaths = []string{}

				res, rerr := acceptReview(s, todo.ID, nil)
				if rerr == nil || !strings.Contains(rerr.Error(), "暂时无法验证") && !strings.Contains(rerr.Error(), "temporarily cannot be verified") {
					t.Fatalf("merged gate did not fail closed on CLI %s error: res=%q err=%v", tc.name, res, rerr)
				}
				if got := todoNow(s, todo.ID); got.DoneAt != nil {
					t.Fatalf("task closed on transient CLI %s error", tc.name)
				}
			})
		}
	})
}
