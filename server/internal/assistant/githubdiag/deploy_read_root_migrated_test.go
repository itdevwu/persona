package githubdiag_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/githubdiag"
)

const rootMigratedMergeSHA = "bbbbbbb2222222222222222222222222222222bb"

const rootMigratedGitHubCLIVersionScript = `if [ "$1" = "--version" ]; then
printf 'gh version 2.0.0 (2024-01-01)\nhttps://github.com/cli/cli/releases/tag/v2.0.0\n'
exit 0
fi
`

type rootMigratedNoAnonymousGitHub struct{ calls int }

func (f *rootMigratedNoAnonymousGitHub) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls++
	return nil, fmt.Errorf("anonymous HTTP must not be used")
}

// Keep CLI probes away from the operator's real gh configuration and override.
func rootMigratedIsolateCLI(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GH_CONFIG_DIR", filepath.Join(home, "gh"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("PERSONA_GITHUB_CLI", "")
}

func rootMigratedFakeDeliveryGH(t *testing.T, response string, exit int) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	rootMigratedIsolateCLI(t)
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\n" + rootMigratedGitHubCLIVersionScript + "printf '%s\\n' \"$@\" > \"$PERSONA_TEST_GH_ARGS\"\n/bin/cat <<'RESPONSE'\n" + response + "\nRESPONSE\n" + fmt.Sprintf("exit %d\n", exit)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("PERSONA_TEST_GH_ARGS", args)
	return args
}

func rootMigratedFakeCompareGH(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	rootMigratedIsolateCLI(t)
	dir := t.TempDir()
	script := `#!/bin/sh
` + rootMigratedGitHubCLIVersionScript + `
for path; do :; done # gh's last argument is the API path
printf 'HTTP/2.0 200 OK\nX-RateLimit-Limit: 5000\n\n'
case "$path" in
*'&page='*) printf '{"status":"ahead","ahead_by":159,"behind_by":0,"commits":[],"files":[]}\n' ;;
*) printf '{"status":"ahead","ahead_by":159,"behind_by":0,"files":[{"patch":"'; exec /bin/sleep 30 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func rootMigratedFakeDeliveryGHStderr(t *testing.T, stderrText string, exit int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	rootMigratedIsolateCLI(t)
	dir := t.TempDir()
	script := "#!/bin/sh\n" + rootMigratedGitHubCLIVersionScript + "/bin/cat >&2 <<'STDERR'\n" + stderrText + "\nSTDERR\n" + fmt.Sprintf("exit %d\n", exit)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestGitHubReadFailureDiagnostics(t *testing.T) {
	t.Setenv("GH_TOKEN", "private-test-token")
	for _, tc := range []struct {
		status          int
		remaining, kind string
	}{
		{403, "10", "permission"},
		{403, "0", "rate_limit"},
		{429, "0", "rate_limit"},
		{503, "10", "upstream"},
		{404, "10", "http"},
		{422, "10", "http"},
	} {
		t.Run(fmt.Sprint(tc.status, tc.remaining), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-RateLimit-Remaining", tc.remaining)
				w.Header().Set("X-RateLimit-Reset", "1800000000")
				w.Header().Set("X-GitHub-Request-Id", "ABCD:1234:5678:90AB")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"message":"Access denied private-test-token ghp_secret123 https://private.example/path me@example.com 192.0.2.10 2001:db8::1"}`)
			}))
			defer server.Close()
			err := githubdiag.GetWithConfig(context.Background(), server.URL, server.Client(), nil, "",
				"/repos/o/r/pulls/9", &struct{}{})
			if err == nil {
				t.Fatal("expected failure")
			}
			text := err.Error()
			for _, want := range []string{fmt.Sprint(tc.status), tc.kind, "Access denied", "X-RateLimit-Remaining=" + tc.remaining, "X-RateLimit-Reset=1800000000", "X-GitHub-Request-Id=ABCD:1234:5678:90AB"} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q: %s", want, text)
				}
			}
			for _, secret := range []string{"private-test-token", "ghp_secret123", "private.example", "me@example.com", "192.0.2.10", "2001:db8::1"} {
				if strings.Contains(text, secret) {
					t.Errorf("leaked %q", secret)
				}
			}
		})
	}
}

func TestGitHubCLIAuthenticationFailureDoesNotUseHTTP(t *testing.T) {
	rootMigratedFakeDeliveryGH(t, "", 1)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	transport := &rootMigratedNoAnonymousGitHub{}
	client := &http.Client{Transport: transport}
	get := func(ctx context.Context, path string, out any) error {
		return githubdiag.GetWithConfig(ctx, "https://api.github.com", client, nil, "", path, out)
	}
	_, _, err := githubdiag.PRMerge(context.Background(), get, "o/r", 9)
	if err == nil || !strings.Contains(err.Error(), "authenticated GitHub CLI unavailable") || transport.calls != 0 {
		t.Fatalf("authentication failure: %v anonymous_calls=%d", err, transport.calls)
	}
}

func TestGitHubContainsDoesNotDownloadTheCompareContent(t *testing.T) {
	rootMigratedFakeCompareGH(t)
	transport := &rootMigratedNoAnonymousGitHub{}
	client := &http.Client{Transport: transport}
	via := func(context.Context, string, any) (bool, error) { return false, nil }
	get := func(ctx context.Context, path string, out any) error {
		return githubdiag.GetWithConfig(ctx, "https://api.github.com", client, via, "", path, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	contains, found, err := githubdiag.Contains(ctx, get, "o/r", rootMigratedMergeSHA, "0123456789abcdef0123456789abcdef01234567")
	if err != nil || !contains || !found {
		t.Fatalf("ancestry of a merged PR behind a large main: contains=%v found=%v error=%v", contains, found, err)
	}
}

func TestGitHubCLIMissingAuthIsUnconfigured(t *testing.T) {
	t.Run("missing auth stderr is classified as unconfigured", func(t *testing.T) {
		rootMigratedFakeDeliveryGHStderr(t, "To get started with GitHub CLI, please run:  gh auth login\nAlternatively, populate the GH_TOKEN environment variable with a GitHub API authentication token.", 4)
		var out json.RawMessage
		err := githubdiag.CLIGet(context.Background(), "/repos/o/r/pulls/9", &out)
		if err == nil || !errors.Is(err, githubdiag.ErrUnconfigured) {
			t.Fatalf("missing auth stderr = %v, want errors.Is(_, errGitHubUnconfigured)", err)
		}
	})
}
