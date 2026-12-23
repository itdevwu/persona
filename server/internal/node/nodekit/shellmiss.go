package nodekit

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// The failure kinds returned by ParseShellMiss.
const (
	ShellMissNotFound   = "not_found"         // no such command
	ShellMissNoSuchFile = "no_such_file"      // a path that is not there, or a script whose interpreter is not
	ShellMissPermission = "permission_denied" // a path that cannot be run
)

// shellMissLines are the whole lines shells print for a command they cannot run, each with its kind. The first group is
// the line's prefix (a shell, its path, "-bash" for a login shell, a zsh function's name, an rc file), the second the
// command. Shells checked by hand (bash 3.2 and 5, zsh 5.9, dash, ksh93) and by their documentation (fish 2 and 3,
// mksh, busybox, Ubuntu's and Fedora's command-not-found handlers).
var shellMissLines = []struct {
	re   *lazyre.Regexp
	kind string
}{
	{lazyre.New(`^(pwsh): (.+): command not found$`), ShellMissNotFound},
	// bash (and sh as bash): "bash: x: command not found", "-bash: …", "/bin/bash: …", "bash: line 1: …"; Fedora's
	// handler adds "...".
	{lazyre.New(`^([^\s:]+)(?:: line \d+)?: ([^\s:]+): command not found(?:\.\.\.)?$`), ShellMissNotFound},
	// bash's exec builtin: "bash: exec: x: not found".
	{lazyre.New(`^([^\s:]+)(?:: line \d+)?: exec: ([^\s:]+): not found$`), ShellMissNotFound},
	// zsh: "zsh: command not found: x", "zsh:1: …", a function's "cc:2: command not found: claude", an rc file's.
	{lazyre.New(`^([^\s:]+)(?::\d+)?: command not found: (\S+)$`), ShellMissNotFound},
	// dash and sh as dash: "sh: 1: x: not found", "/bin/dash: 2: /p: not found".
	{lazyre.New(`^([^\s:]+): \d+: ([^\s:]+): not found$`), ShellMissNotFound},
	// ksh, mksh, busybox: "ksh: x: not found" (ksh93 may add why).
	{lazyre.New(`^([^\s:]+): ([^\s:]+): not found(?: \[No such file or directory\])?$`), ShellMissNotFound},
	// fish 3 ("fish: Unknown command: x") and fish 2 ("fish: Unknown command 'x'").
	{lazyre.New(`^(fish): Unknown command: (\S+)$`), ShellMissNotFound},
	{lazyre.New(`^(fish): Unknown command '([^']+)'$`), ShellMissNotFound},
	// Ubuntu's handler without a suggestion ("x: command not found") and with one ("Command 'x' not found, did you mean:").
	{lazyre.New(`^()([^\s:]+): command not found$`), ShellMissNotFound},
	{lazyre.New(`^()Command '([^']+)' not found\b.*$`), ShellMissNotFound},
	// personad launch (a Persona-managed launcher) finding no claude to run. It ends through log.Fatal, whose default
	// flags put the date and time in front: "2026/11/09 02:13:19 personad launch: claude not found in PATH or …".
	{lazyre.New(`^()(?:\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d+)? )?personad launch: (\S+) not found in PATH\b.*$`), ShellMissNotFound},
	// A path: bash, sh and dash "…: /p: No such file or directory", zsh "zsh: no such file or directory: /p".
	{lazyre.New(`^([^\s:]+)(?:: line \d+|: \d+)?: ([^\s:]+): No such file or directory$`), ShellMissNoSuchFile},
	{lazyre.New(`^([^\s:]+)(?::\d+)?: no such file or directory: (\S+)$`), ShellMissNoSuchFile},
	// A script whose interpreter is not there: bash "bash: /p: /i: bad interpreter: …", zsh "zsh: /p: bad interpreter: …".
	{lazyre.New(`^([^\s:]+)(?:: line \d+|:\d+)?: ([^\s:]+): (?:[^\s:]+: )?bad interpreter: .*$`), ShellMissNoSuchFile},
	// A path that cannot be run: bash and dash "…: /p: Permission denied", zsh "zsh: permission denied: /p", ksh
	// "ksh: /p: cannot execute [Permission denied]", fish "fish: The file '/p' is not executable by this user".
	{lazyre.New(`^([^\s:]+)(?:: line \d+|: \d+)?: ([^\s:]+): Permission denied$`), ShellMissPermission},
	{lazyre.New(`^([^\s:]+)(?::\d+)?: permission denied: (\S+)$`), ShellMissPermission},
	{lazyre.New(`^([^\s:]+): ([^\s:]+): cannot execute \[Permission denied\]$`), ShellMissPermission},
	{lazyre.New(`^(fish): The file '([^']+)' is not executable by this user$`), ShellMissPermission},
}

// ParseShellMiss reads line as a shell's not-found line: the whole line must be one (a line of Claude's output that
// quotes one, "⎿ zsh: command not found: x", is not). A path dash, ksh, mksh or busybox says is "not found" is a
// file that is not there, as bash and zsh word it (a managed launcher's personad the terminal cannot see).
func ParseShellMiss(line string) (word, kind, shell string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || len(line) > 512 {
		return "", "", "", false
	}
	for _, p := range shellMissLines {
		m := p.re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		shell := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(m[1]), "-"), ".exe")
		if m[1] == "" || !host.ShellProgram(shell) && shell != "mksh" {
			shell = ""
		}
		kind := p.kind
		if kind == ShellMissNotFound && strings.Contains(m[2], "/") {
			kind = ShellMissNoSuchFile
		}
		return m[2], kind, shell, true
	}
	return "", "", "", false
}

// zshNotFound and bashNotFound find the command a shell could not find: zsh's "zsh:1: command not found: x", bash's
// "bash: x: command not found" (also "bash: line 1: x: command not found").
var (
	zshNotFound  = lazyre.New(`command not found: (\S+)`)
	bashNotFound = lazyre.New(`([^\s:]+): command not found`)
)

// MissingFrom is what the start of launcher was missing by the lines it printed: proto.CodeClaudeMissing,
// proto.CodeLauncherMissing, or "" when that is not what failed. Only a missing "claude" or a missing launcher
// itself is coded, the last such line winning: the launcher runs under `zsh -ic`, so ~/.zshrc often prints
// "command not found" for other commands (compdef, nvm…) that have nothing to do with the failure. notFound: it
// exited as a missing command does (status 127); without a line naming the command, that alone codes it, unless a
// line names some other missing command (then which one failed is not plain).
func MissingFrom(launcher string, lines []string, notFound bool) string {
	for _, l := range lines {
		if strings.Contains(l, "claude not found in PATH") { // claudeExecutable, from a managed launcher's personad launch
			return proto.CodeClaudeMissing
		}
	}
	code, other := "", false
	for _, l := range lines {
		word := ""
		if command, _, _, ok := ParseShellMiss(l); ok { // any shell's whole line: dash, ksh and fish too
			word = command
		} else if m := zshNotFound.FindStringSubmatch(l); m != nil {
			word = m[1]
		} else if m := bashNotFound.FindStringSubmatch(l); m != nil {
			word = m[1]
		}
		switch {
		case word == "":
		case filepath.Base(word) == "claude":
			code = proto.CodeClaudeMissing
		case launcher != "" && word == launcher:
			code = proto.CodeLauncherMissing
		default:
			other = true
		}
	}
	switch {
	case code != "":
		return code
	case !notFound || other:
		return ""
	case launcher == "" || launcher == "claude":
		return proto.CodeClaudeMissing
	}
	return proto.CodeLauncherMissing
}
