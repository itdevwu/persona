package osproc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

var shellQuoteTexts = []string{
	`a\';touch PWNED;#`, `trailing\`, `\\server\share`, `it's`, `\'`, `'\''`,
	"two\nlines", "$HOME $(touch PWNED) `touch PWNED`", `"double" and !bang`, "",
}

func TestShellQuoteKeepsBackslashesOutOfQuotes(t *testing.T) {
	for _, s := range shellQuoteTexts {
		q := ShellQuote(s)
		in := false
		for i := 0; i < len(q); i++ {
			switch {
			case q[i] == '\'':
				in = !in
			case q[i] == '\\' && in:
				t.Errorf("ShellQuote(%q) = %s: backslash inside quotes", s, q)
			case q[i] == '\\':
				i++
			}
		}
		if got := ShellWords(q); !reflect.DeepEqual(got, []string{s}) {
			t.Errorf("ShellQuote(%q) = %s reads back as %q", s, q, got)
		}
	}
}

func TestShellQuoteReadsBackInRealShells(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	for _, name := range []string{"sh", "bash", "zsh", "dash", "fish"} {
		t.Run(name, func(t *testing.T) {
			bin, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("%s is not installed", name)
			}
			dir := t.TempDir()
			for _, s := range shellQuoteTexts {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				cmd := exec.CommandContext(ctx, bin, "-c", "printf '<%s>' "+ShellQuote(s))
				cmd.Dir, cmd.Env = dir, []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
				out, err := cmd.Output()
				cancel()
				if err != nil || string(out) != "<"+s+">" {
					t.Errorf("%s read %q back as %q (%v)", name, s, out, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "PWNED")); err == nil {
				t.Errorf("%s ran quoted text", name)
			}
		})
	}
}
