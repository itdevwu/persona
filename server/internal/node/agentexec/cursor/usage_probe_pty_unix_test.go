//go:build !windows

package cursor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestMain(m *testing.M) {
	// The probe always invokes its executable with --trust. Intercept it before flag parsing.
	if mode := os.Getenv("PERSONA_TEST_CURSOR_PTY"); mode != "" {
		if err := runFakeCursorUsagePTY(mode); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// This uses only the probe entry point so it can also run against the original implementation.
func TestCursorUsagePTYLoginPromptReceivesZeroBytes(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "cursor-input")
	bin := fakeexe.Write(t, filepath.Join(dir, "cursor-agent"), `#!/bin/sh
trap '' TERM HUP
stty raw -echo || exit 1
: > "$PERSONA_TEST_CURSOR_PTY_INPUT"
printf 'Cursor Agent\nPress any key to log in...\n'
exec cat > "$PERSONA_TEST_CURSOR_PTY_INPUT"
`)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	raw, _ := defaultRunCursorUsagePTY(ctx, bin, append(os.Environ(), "PERSONA_TEST_CURSOR_PTY_INPUT="+capture))
	if !strings.Contains(string(raw), "Press any key to log in...") {
		t.Fatalf("login prompt missing from PTY output %q", raw)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("login prompt received %q, want zero bytes", got)
	}
}

func TestCursorUsagePTYInput(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	origReadyTimeout := cursorUsageReadyTimeout
	cursorUsageReadyTimeout = 2 * time.Second
	t.Cleanup(func() { cursorUsageReadyTimeout = origReadyTimeout })

	for _, tc := range []struct {
		mode  string
		input string
		out   string
		err   error
	}{
		{mode: "chunked-login", out: "Press any key to ", err: errCursorUsageAuthPrompt},
		{mode: "partial-login", out: "Press any key to log in...", err: errCursorUsageAuthPrompt},
		{mode: "short-partial-login", out: "Press any key to log in...", err: errCursorUsageAuthPrompt},
		{mode: "banner", out: "Cursor Agent", err: errCursorUsageReadyTimeout},
		{mode: "login-after-usage", input: "/usage", out: "Press any key to log in...", err: errCursorUsageAuthPrompt},
		{mode: "enterprise", input: "/usage\r\x1b\x03\x03", out: "Esc to close"},
		{mode: "enterprise-redraw", input: "/usage\r\x1b\x03\x03", out: "Previous billing period $18.50"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			if tc.mode == "partial-login" {
				// Exercise the partial-prompt guard independently of the quiet period.
				settle := cursorUsageReadySettle
				cursorUsageReadySettle = 0
				t.Cleanup(func() { cursorUsageReadySettle = settle })
			}
			capture := filepath.Join(t.TempDir(), "cursor-input")
			env := append(os.Environ(), "PERSONA_TEST_CURSOR_PTY="+tc.mode, "PERSONA_TEST_CURSOR_PTY_INPUT="+capture)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			raw, err := defaultRunCursorUsagePTY(ctx, bin, env)
			if !errors.Is(err, tc.err) || !strings.Contains(string(raw), tc.out) {
				t.Fatalf("PTY returned %q, %v, want output containing %q and error %v", raw, err, tc.out, tc.err)
			}
			if tc.mode == "chunked-login" && strings.Contains(string(raw), "log in...") {
				t.Fatalf("PTY waited for the second login chunk: %q", raw)
			}
			got, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.input {
				t.Fatalf("PTY received %q, want %q", got, tc.input)
			}
			if strings.HasPrefix(tc.mode, "enterprise") {
				acct, status := usagequota.ClassifyCursorUsagePanel(raw, usagequota.CursorAbout{}, time.Time{})
				if status != usagequota.CursorUsagePanelNoSupportedWindows || len(acct.Windows) != 0 {
					t.Fatalf("Enterprise panel = %+v, %v, want no supported windows", acct, status)
				}
			}
		})
	}
}

func TestCursorUsagePTYStopsChildrenAfterLeaderExit(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "child-lifetime")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(fifo, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	bin := fakeexe.Write(t, filepath.Join(dir, "cursor-agent"), `#!/bin/sh
trap 'exit 0' TERM
sh -c 'trap "" TERM HUP; printf x; : > "$PERSONA_TEST_CURSOR_CHILD_READY"; exec sleep 10' > "$PERSONA_TEST_CURSOR_CHILD_FIFO" &
while [ ! -f "$PERSONA_TEST_CURSOR_CHILD_READY" ]; do sleep 0.01; done
printf 'Cursor Agent\nPress any key to log in...\n'
wait
`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env := append(os.Environ(), "PERSONA_TEST_CURSOR_CHILD_FIFO="+fifo, "PERSONA_TEST_CURSOR_CHILD_READY="+filepath.Join(dir, "ready"))
	if raw, err := defaultRunCursorUsagePTY(ctx, bin, env); !errors.Is(err, errCursorUsageAuthPrompt) {
		t.Fatalf("PTY returned %q, %v, want auth prompt", raw, err)
	}
	var ready [1]byte
	if n, err := unix.Read(fd, ready[:]); n != 1 || ready[0] != 'x' || err != nil {
		t.Fatalf("did not receive child readiness marker: bytes=%d, error=%v", n, err)
	}
	// Only the child holds the write end. EOF proves it closed even if the OS has yet to reap it.
	if n, err := unix.Read(fd, ready[:]); n != 0 || err != nil {
		t.Fatalf("child still held its pipe after probe returned: bytes=%d, error=%v", n, err)
	}
}

func TestDefaultRunCursorAboutStopsOnAuthEvidence(t *testing.T) {
	dir := t.TempDir()
	bin := fakeexe.Write(t, filepath.Join(dir, "cursor-agent"), `#!/bin/sh
printf '%s\n' "$*" >> "$PERSONA_TEST_CURSOR_ABOUT_CALLS"
if [ "$*" = 'about --format json' ]; then
    printf '%s' "$PERSONA_TEST_CURSOR_ABOUT_OUTPUT"
    exit "$PERSONA_TEST_CURSOR_ABOUT_EXIT"
fi
exit 2
`)
	for _, tc := range []struct {
		name   string
		output string
		exit   string
	}{
		{"denial", "HTTP 401", "1"},
		{"null identity", `{"cliVersion":"2026.10.22","subscriptionTier":null,"userEmail":null}`, "0"},
		{"null identity with nonzero exit", `{"subscriptionTier":null,"userEmail":null}`, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "about-calls")
			env := append(os.Environ(), "PERSONA_TEST_CURSOR_ABOUT_CALLS="+calls,
				"PERSONA_TEST_CURSOR_ABOUT_OUTPUT="+tc.output, "PERSONA_TEST_CURSOR_ABOUT_EXIT="+tc.exit)
			raw, err := defaultRunCursorAbout(context.Background(), bin, env)
			var exitErr *exec.ExitError
			if string(raw) != tc.output || (tc.exit == "0" && err != nil) ||
				(tc.exit == "1" && (!errors.As(err, &exitErr) || exitErr.ExitCode() != 1)) {
				t.Fatalf("about returned %q, %v", raw, err)
			}
			got, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "about --format json\n" {
				t.Fatalf("about calls = %q, want one JSON call", got)
			}
		})
	}
}

func runFakeCursorUsagePTY(mode string) error {
	enterprise := strings.HasPrefix(mode, "enterprise")
	if !enterprise {
		// Stay alive through SIGTERM so the recorder can catch bytes written just before cleanup.
		signal.Ignore(syscall.SIGTERM)
	}
	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, state)
	file, err := os.Create(os.Getenv("PERSONA_TEST_CURSOR_PTY_INPUT"))
	if err != nil {
		return err
	}
	defer file.Close()
	input := io.TeeReader(os.Stdin, file)

	fmt.Println("Cursor Agent")
	if enterprise || mode == "login-after-usage" {
		fmt.Println(" → \x1b[7mP\x1b[0mlan, search, build anything")
		if err := readFakeCursorInput(input, "/usage"); err != nil {
			return err
		}
	}
	if enterprise {
		fmt.Println("/usage  Show plan usage")
		if err := readFakeCursorInput(input, "\r"); err != nil {
			return err
		}
		if mode == "enterprise-redraw" {
			fmt.Print("Usage • Enterprise\nPersonal spend\nCurrent billing period $42.00\nEsc to close\n")
			time.Sleep(150 * time.Millisecond) // sleep-ok: let the probe observe the first complete spend panel
			fmt.Println("Previous billing period Loading usage...")
			time.Sleep(450 * time.Millisecond) // sleep-ok: keep the panel incomplete beyond the first settle deadline
			fmt.Println("Previous billing period $18.50")
		} else {
			fmt.Print(cursorEnterpriseUsagePanel)
		}
		return readFakeCursorInput(input, "\x1b\x03\x03")
	}
	if mode == "chunked-login" {
		fmt.Print("Welcome to Cursor Agent. Plan, search\nPress any key to ")
		time.Sleep(300 * time.Millisecond) // sleep-ok: fake PTY subprocess withholds the second chunk across probe ticks
		fmt.Println("log in...")
	} else if mode == "partial-login" {
		fmt.Print("→ \x1b[7mP\x1b[0mlan, search, build anything\nPress any ke")
		time.Sleep(150 * time.Millisecond) // sleep-ok: fake PTY subprocess splits the login prompt across probe ticks
		fmt.Println("y to log in...")
	} else if mode == "short-partial-login" {
		fmt.Print("→ \x1b[7mP\x1b[0mlan, search, build anything\nPr")
		time.Sleep(500 * time.Millisecond) // sleep-ok: withhold the rest past the 200 ms composer settle period
		fmt.Println("ess any key to log in...")
	} else if mode != "banner" {
		fmt.Println("Press any key to log in...")
	}
	_, err = io.Copy(io.Discard, input)
	return err
}

func readFakeCursorInput(input io.Reader, want string) error {
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(input, buf); err != nil {
		return err
	}
	if string(buf) != want {
		return fmt.Errorf("fake Cursor CLI received %q, want %q", buf, want)
	}
	return nil
}
