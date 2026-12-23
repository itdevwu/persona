package node

import (
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/osproc"
)

// The login shell is bash on many Linux machines (no zsh at all, or a login shell left at bash): launcherScript then
// prints `alias -p` (bash has no zsh's (z) and (Q) to split the words itself, and bash 3.2 on macOS no BASH_ALIASES),
// marked by bashAliasMark, and bashAliases turns it into the records zsh prints, so the same parsers read both.
const bashAliasMark = "\x02"

// launcherShell is the shell the launchers are listed and started in (loginShellProgram) and the rc file that defines
// them there, for the group titles in Settings › Model providers: zsh reads ~/.zshrc; bash run interactively (`bash -ic`,
// also Git Bash on Windows) reads ~/.bashrc, and as a login shell on macOS (`bash -lic`, shellFlag) ~/.bash_profile.
func launcherShell() (shell, rcFile string) {
	if runtime.GOOS == "windows" {
		return "pwsh", "$PROFILE"
	}
	if strings.TrimSuffix(filepath.Base(loginShellProgram()), ".exe") == "zsh" {
		return "zsh", "~/.zshrc"
	}
	return "bash", bashRCFile(shellFlag("bash"))
}

// bashRCFile is the file bash started with flag reads the launchers from.
func bashRCFile(flag string) string {
	if strings.Contains(flag, "l") {
		return "~/.bash_profile"
	}
	return "~/.bashrc"
}

// bashAliases is `alias -p` (`alias name='value'`, one a line) as zsh's records: name US word US … RS, the words of
// the value split and unquoted the way the shell would, separators (; && || | &) words of their own.
func bashAliases(out string) string {
	var b strings.Builder
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "alias ")
		if !ok {
			continue
		}
		rest = strings.TrimPrefix(rest, "-- ")
		name, value, ok := strings.Cut(rest, "=")
		if !ok || name == "" {
			continue
		}
		raw := shellWords(value)
		if len(raw) != 1 {
			continue
		}
		b.WriteString(name)
		b.WriteByte('\x1f')
		for _, w := range shellWords(raw[0]) {
			b.WriteString(w)
			b.WriteByte('\x1f')
		}
		b.WriteByte('\x1e')
	}
	return b.String()
}

func shellWords(s string) []string { return osproc.ShellWords(s) }

// passwdShell is the base name of the login shell of uid in an /etc/passwd file; "" when it has no entry.
func passwdShell(passwd string, uid int) string {
	id := strconv.Itoa(uid)
	for _, line := range strings.Split(passwd, "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) == 7 && f[2] == id && f[6] != "" {
			return filepath.Base(f[6])
		}
	}
	return ""
}
