package nodekit

import (
	"path/filepath"
	"slices"
	"strings"
)

// WindowsInlinePromptMax is the longest system layer (in bytes) a Windows start passes on the command line. npm's
// claude.cmd runs through cmd.exe, whose whole command line ends at 8191 characters; a longer text goes in a file.
const WindowsInlinePromptMax = 2 << 10

// LauncherArgsBesidePromptFile is a managed launcher's own Claude arguments for a start with args. Claude Code before
// 2.1.283 refuses an inline prompt beside a prompt file, so the launcher's is left out of a conversation Persona starts
// on Windows with its own file (WriteTaskInstructionFile); beside Persona's inline prompt, which comes last, it never
// counted. Any other start keeps the launcher's arguments.
func LauncherArgsBesidePromptFile(goos, dataDir string, launcherArgs, args []string) []string {
	i := slices.Index(args, "--append-system-prompt-file")
	if goos != "windows" || i < 0 || i+1 >= len(args) || !slices.Contains(args[:i], "-p") ||
		filepath.Dir(args[i+1]) != taskInstructionDir(dataDir) {
		return launcherArgs
	}
	out := make([]string, 0, len(launcherArgs))
	for i := 0; i < len(launcherArgs); i++ {
		arg := launcherArgs[i]
		switch {
		case arg == "--":
			return append(out, launcherArgs[i:]...)
		case arg == "--append-system-prompt":
			if i+1 < len(launcherArgs) && launcherArgs[i+1] != "--" {
				i++
			}
		case strings.HasPrefix(arg, "--append-system-prompt="):
		default:
			out = append(out, arg)
		}
	}
	return out
}
