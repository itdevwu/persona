package taskapp

import "github.com/nwverse/persona/server/internal/proto"

// workTools are the tools that edit files, run commands or hand work to subagents, by the names Claude Code and
// Codex write them: a turn that calls one did work (TurnDidWork).
var workTools = map[string]bool{
	"Edit": true, "MultiEdit": true, "Write": true, "NotebookEdit": true, "apply_patch": true,
	"Bash": true, "shell": true, "exec_command": true, "local_shell": true, "shell_command": true,
	"Task": true, "Agent": true,
}

// TurnDidWork: the turn's items have an edit, a command or a subagent (workTools). A turn that only read, searched
// and answered is a question and its answer.
func TurnDidWork(items []proto.Item) bool {
	for _, it := range items {
		if it.Kind == proto.KindToolUse && workTools[it.ToolName] {
			return true
		}
	}
	return false
}
