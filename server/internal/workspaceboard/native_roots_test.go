package workspaceboard

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkspaceProjectNativeRootsHaveDistinctStableIdentities(t *testing.T) {
	for _, source := range []string{"codex_app", proto.SourceClaudeDesktop} {
		t.Run(source, func(t *testing.T) {
			first := proto.Workspace{Source: source, SourceID: source + ":profile:one", Cwd: `C:\Projects\One`}
			second := first
			second.Cwd = `C:\Projects\Two`
			a, b := Qualify("computer", first), Qualify("computer", second)
			if a.ID == b.ID || a.SourceID != b.SourceID || Qualify("computer", a).ID != a.ID {
				t.Fatalf("native multi-root project identities: %+v %+v", a, b)
			}
			second.Cwd, second.SourceID = first.Cwd, source+":profile:two"
			if Qualify("computer", second).ID == a.ID {
				t.Fatal("projects sharing a directory collapsed")
			}
		})
	}
}
