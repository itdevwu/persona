package integration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type agySpaceTrackStore struct {
	*platformtest.MemStore
	tracks []db.Track
}

func (s *agySpaceTrackStore) Tracks(context.Context) ([]db.Track, error) {
	return slices.Clone(s.tracks), nil
}

func (s *agySpaceTrackStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	cfg, err := json.Marshal(assistantwire.TrackKindConfig{
		Schema:            assistantwire.TrackKindSchema,
		Template:          "space",
		Context:           "track",
		DefaultCategories: []string{},
		TagFocus:          []string{},
		Rhythms:           []assistantwire.TrackRhythm{},
		Attention:         assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
		Supervision:       "none",
		Usage:             []assistantwire.TrackUsageRule{},
		Assembly:          "track",
		Channels:          []string{},
	})
	if err != nil {
		return nil, err
	}
	return []db.TrackKind{{Slug: "space", Title: "Space", Config: cfg}}, nil
}

// TestAgySpaceFirstToolsBeforeSessionPublicationResolvesSceneSpace verifies the hub side of the
// unpublished Antigravity Space first-turn discovery path: when the node attests the Space
// launch directory in caller_cwd, tool folding resolves SceneSpace and keeps both
// decisions_query and space_state_update directly exposed (not deferred); when caller_cwd is
// empty, the hub degrades to SceneOrdinary, deferring decisions_query and omitting
// space_state_update.
func TestAgySpaceFirstToolsBeforeSessionPublicationResolvesSceneSpace(t *testing.T) {
	ctx := t.Context()
	store := &agySpaceTrackStore{
		MemStore: &platformtest.MemStore{},
		tracks: []db.Track{
			{Slug: "qa-space", Kind: "space", Title: "QA Space", Template: "space"},
		},
	}
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server",
	}); err != nil {
		t.Fatal(err)
	}
	node := grouptest.Inventory("server")
	s := assistant.New(assistant.Options{
		Hub:     node,
		Devices: node.Fleet(),
		Store:   func() assistant.Store { return store },
		KB:      &knowledge.Options{Dir: t.TempDir()},
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(s.Close)

	const sid = "agy-unpublished-space-session"
	spaceCwd := filepath.Join(t.TempDir(), ".persona", "tracks", "qa-space")

	discover := func(callerCwd string) assistantwire.MCPToolsReply {
		t.Helper()
		params := map[string]any{
			"session_id":      sid,
			"assistant":       true,
			"with_visibility": true,
		}
		if callerCwd != "" {
			params["caller_cwd"] = callerCwd
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := s.NodeRequest(ctx, "server", assistantwire.NodeMCPTools, raw)
		if err != nil || !handled {
			t.Fatalf("NodeRequest(mcp.tools) handled=%v err=%v", handled, err)
		}
		body, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var reply assistantwire.MCPToolsReply
		if err := json.Unmarshal(body, &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}

	findTool := func(tools []proto.Tool, name string) (proto.Tool, bool) {
		for _, tool := range tools {
			if tool.Name == name {
				return tool, true
			}
		}
		return proto.Tool{}, false
	}

	// Attested Space caller_cwd before session publication: resolves SceneSpace under tool folding
	// so both decisions_query and space_state_update are directly exposed (DeferLoading == false).
	spaceReply := discover(spaceCwd)
	if !spaceReply.Folding {
		t.Fatalf("expected tool folding enabled on SceneSpace discovery: %+v", spaceReply)
	}
	for _, want := range []string{"decisions_query", "space_state_update", "kb_search", "kb_get"} {
		tool, ok := findTool(spaceReply.Tools, want)
		if !ok {
			t.Fatalf("attested SceneSpace catalog omitted %s", want)
		}
		if tool.DeferLoading {
			t.Fatalf("attested SceneSpace catalog deferred %s instead of keeping it direct", want)
		}
	}

	// Without caller_cwd (the pre-fix bug), the unpublished session degrades to SceneOrdinary:
	// space_state_update is omitted and decisions_query is deferred out of the direct surface.
	ordinaryReply := discover("")
	if !ordinaryReply.Folding {
		t.Fatalf("expected tool folding enabled on SceneOrdinary discovery: %+v", ordinaryReply)
	}
	if _, ok := findTool(ordinaryReply.Tools, "space_state_update"); ok {
		t.Fatal("empty caller_cwd unexpectedly exposed space_state_update")
	}
	if dec, ok := findTool(ordinaryReply.Tools, "decisions_query"); ok && !dec.DeferLoading {
		t.Fatal("empty caller_cwd kept decisions_query direct instead of folding it as SceneOrdinary")
	}
}
