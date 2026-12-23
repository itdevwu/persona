package nodekit

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Every shell's own line for a command it cannot run, as the shells print them (bash 3.2 and 5, zsh 5.9, dash and
// ksh93 recorded in a terminal; fish, mksh, busybox and the distributions' handlers from their documentation).
func TestParseShellMiss(t *testing.T) {
	const probeID = "0e000000-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		line              string
		word, kind, shell string
	}{
		// bash, as bash, a login shell, a path, a script, Fedora's handler
		{"bash: cc: command not found", "cc", ShellMissNotFound, "bash"},
		{"-bash: cc: command not found", "cc", ShellMissNotFound, "bash"},
		{"/bin/bash: cc: command not found", "cc", ShellMissNotFound, "bash"},
		{"bash: line 1: cc: command not found", "cc", ShellMissNotFound, "bash"},
		{"bash: cc: command not found...", "cc", ShellMissNotFound, "bash"},
		{"sh: cc: command not found", "cc", ShellMissNotFound, "sh"},
		{"bash: exec: claude: not found", "claude", ShellMissNotFound, "bash"},
		{"bash: claude: command not found\r", "claude", ShellMissNotFound, "bash"},
		// zsh, at the prompt, with a line number, in a launcher function, in an rc file
		{"zsh: command not found: cc", "cc", ShellMissNotFound, "zsh"},
		{"zsh:1: command not found: cc", "cc", ShellMissNotFound, "zsh"},
		{"cc:2: command not found: claude", "claude", ShellMissNotFound, ""},
		{"cc: command not found: claude", "claude", ShellMissNotFound, ""},
		{"/home/u/.zshrc:12: command not found: compdef", "compdef", ShellMissNotFound, ""},
		// dash and sh as dash
		{"sh: 1: cc: not found", "cc", ShellMissNotFound, "sh"},
		{"/bin/dash: 4: cc: not found", "cc", ShellMissNotFound, "dash"},
		// a path dash says is "not found" is a file that is not there (a managed launcher's personad)
		{"dash: 2: /opt/p/personad: not found", "/opt/p/personad", ShellMissNoSuchFile, "dash"},
		// ksh, mksh, busybox
		{"ksh: cc: not found", "cc", ShellMissNotFound, "ksh"},
		{"/bin/ksh: cc: not found [No such file or directory]", "cc", ShellMissNotFound, "ksh"},
		{"mksh: cc: not found", "cc", ShellMissNotFound, "mksh"},
		{"ksh: /opt/p/personad: not found", "/opt/p/personad", ShellMissNoSuchFile, "ksh"},
		{"sh: /opt/p/personad: not found", "/opt/p/personad", ShellMissNoSuchFile, "sh"},
		// fish 3 and fish 2
		{"fish: Unknown command: cc", "cc", ShellMissNotFound, "fish"},
		{"fish: Unknown command 'cc'", "cc", ShellMissNotFound, "fish"},
		// Ubuntu's handler, without and with a suggestion
		{"cc: command not found", "cc", ShellMissNotFound, ""},
		{"Command 'cc' not found, did you mean:", "cc", ShellMissNotFound, ""},
		// personad launch of a Persona-managed launcher, as log.Fatal prints it (date and time first) and without them
		{"2026/11/09 02:13:19 personad launch: claude not found in PATH or the usual install locations", "claude", ShellMissNotFound, ""},
		{"personad launch: claude not found in PATH or the usual install locations", "claude", ShellMissNotFound, ""},
		// a path that is not there
		{"bash: /opt/p/personad: No such file or directory", "/opt/p/personad", ShellMissNoSuchFile, "bash"},
		{"sh: 1: /opt/p/personad: No such file or directory", "/opt/p/personad", ShellMissNoSuchFile, "sh"},
		{"zsh: no such file or directory: /opt/p/personad", "/opt/p/personad", ShellMissNoSuchFile, "zsh"},
		{"zsh:1: no such file or directory: /opt/p/personad", "/opt/p/personad", ShellMissNoSuchFile, "zsh"},
		{"bash: /home/u/bin/cc: /usr/bin/python9: bad interpreter: No such file or directory", "/home/u/bin/cc", ShellMissNoSuchFile, "bash"},
		{"zsh: /home/u/bin/cc: bad interpreter: /usr/bin/python9: no such file or directory", "/home/u/bin/cc", ShellMissNoSuchFile, "zsh"},
		// a path that cannot be run
		{"bash: /opt/p/personad: Permission denied", "/opt/p/personad", ShellMissPermission, "bash"},
		{"/bin/dash: 3: /opt/p/personad: Permission denied", "/opt/p/personad", ShellMissPermission, "dash"},
		{"zsh: permission denied: /opt/p/personad", "/opt/p/personad", ShellMissPermission, "zsh"},
		{"ksh: /opt/p/personad: cannot execute [Permission denied]", "/opt/p/personad", ShellMissPermission, "ksh"},
		{"fish: The file '/opt/p/personad' is not executable by this user", "/opt/p/personad", ShellMissPermission, "fish"},
	} {
		word, kind, shell, ok := ParseShellMiss(tc.line)
		if !ok || word != tc.word || kind != tc.kind || shell != tc.shell {
			t.Errorf("ParseShellMiss(%q) = %q %q %q %v, want word %q kind %q shell %q", tc.line, word, kind, shell, ok, tc.word, tc.kind, tc.shell)
		}
	}
	// Not a shell's own line: Claude's output quoting one, prose, a prompt, the command itself.
	for _, line := range []string{
		"",
		"  ⎿  zsh: command not found: cc",
		"● The build failed: bash: cc: command not found",
		"Error: unknown option '--plugin-dir'",
		"~/proj % cc --session-id 0e000000-0000-4000-8000-000000000001",
		"the file was not found",
		"Permission denied (publickey).",
		"Claude Code v2.1.318",
		"2026/11/09 02:13:19 personad launch work: no persona node: dial unix /home/u/.persona/node.sock: connect: no such file",
		"in function 'cc' with arguments '--session-id " + probeID + "'",
	} {
		if word, kind, shell, ok := ParseShellMiss(line); ok {
			t.Errorf("ParseShellMiss(%q) = %q %q %q, want none", line, word, kind, shell)
		}
	}
}

// What a failed start was missing, by what the shell or personad launch printed.
func TestMissingFrom(t *testing.T) {
	for _, tc := range []struct {
		launcher string
		lines    []string
		notFound bool
		want     string
	}{
		{"claude", []string{"zsh:1: command not found: claude"}, true, proto.CodeClaudeMissing},
		{"cc_work", []string{"cc_work:1: command not found: claude"}, true, proto.CodeClaudeMissing}, // a ~/.zshrc function calling claude
		{"cc_gone", []string{"zsh:1: command not found: cc_gone"}, true, proto.CodeLauncherMissing},
		{"cc_gone", []string{"bash: line 1: cc_gone: command not found"}, true, proto.CodeLauncherMissing},
		{"claude", []string{"bash: claude: command not found"}, true, proto.CodeClaudeMissing},
		{"work", []string{"personad launch: claude not found in PATH or the usual install locations"}, false, proto.CodeClaudeMissing},
		{"claude", nil, true, proto.CodeClaudeMissing},
		{"cc_gone", nil, true, proto.CodeLauncherMissing},
		{"claude", []string{"Error: unknown option '--plugin-dir'"}, false, ""},
		// ~/.zshrc noise under zsh -ic says nothing about why the start failed
		{"cc_work", []string{"/home/u/.zshrc:12: command not found: compdef", "Error: unknown option '--plugin-dir'"}, false, ""},
		{"cc_work", []string{"/home/u/.zshrc:12: command not found: compdef", "zsh:1: command not found: nvm"}, true, ""},
		{"cc_gone", []string{"/home/u/.zshrc:12: command not found: compdef", "zsh:1: command not found: cc_gone"}, true, proto.CodeLauncherMissing},
		{"cc_work", []string{"/home/u/.zshrc:12: command not found: compdef", "cc_work:1: command not found: claude"}, true, proto.CodeClaudeMissing},
	} {
		if got := MissingFrom(tc.launcher, tc.lines, tc.notFound); got != tc.want {
			t.Errorf("MissingFrom(%s, %q, %v) = %q, want %q", tc.launcher, tc.lines, tc.notFound, got, tc.want)
		}
	}
}

// The assistant's headless start reads the same lines: dash, ksh and fish name the missing command too.
func TestMissingFromOtherShells(t *testing.T) {
	for _, tc := range []struct {
		launcher string
		line     string
		want     string
	}{
		{"cc_gone", "sh: 1: cc_gone: not found", proto.CodeLauncherMissing},
		{"cc_gone", "ksh: cc_gone: not found", proto.CodeLauncherMissing},
		{"cc_gone", "fish: Unknown command: cc_gone", proto.CodeLauncherMissing},
		{"cc_work", "fish: Unknown command: claude", proto.CodeClaudeMissing},
		{"cc_work", "bash: /opt/x/claude: No such file or directory", proto.CodeClaudeMissing},
	} {
		if got := MissingFrom(tc.launcher, []string{tc.line}, true); got != tc.want {
			t.Errorf("MissingFrom(%s, %q) = %q, want %q", tc.launcher, tc.line, got, tc.want)
		}
	}
}
