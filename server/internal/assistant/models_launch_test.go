//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestConversationStartRequiresHeadless(t *testing.T) {
	s, f, _ := modelService(t)
	f.voice = []assistantwire.VoicePlugin{{ID: "voice", Name: "Voice", Default: "v1", Models: []models.ModelChoice{{ID: "v1"}}}}
	for _, id := range []string{"agent.new", "kb", "plugin.voice"} {
		setModel(t, s, models.ModelCategoryID(id), ModelBinding{Provider: "launcher.claude"})
		if _, err := s.startOn(context.Background(), "server", StartParams{Purpose: id}, false); err == nil || !strings.Contains(err.Error(), "headless") {
			t.Fatalf("%s entered assistant.send: %v", id, err)
		}
	}
	if f.sent() != 0 {
		t.Fatal("a rejected purpose reached the node")
	}
	for _, id := range []string{"", "inbox.agent", "lark.agent", "schedule"} {
		if _, err := s.startOn(context.Background(), "server", StartParams{Purpose: id}, false); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if send := f.lastSend(t); send["launch"] != "headless" {
			t.Fatalf("%s: headless launch missing: %v", id, send)
		}
	}
}

func TestAgentStartRequiresEngine(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	params, err := s.AgentStartParams(ctx, AgentStartParams{Params: map[string]any{"launch": "headless"}})
	if err != nil || params["launch"] != "engine" {
		t.Fatalf("engine launch missing: %v %v", params, err)
	}
	// A catalog regression must not send an API/plugin purpose into session.start,
	// even with a launcher binding that finishModel can otherwise apply.
	before := models.ModelPurposes
	models.ModelPurposes = append([]models.ModelPurpose(nil), models.ModelPurposes...)
	t.Cleanup(func() { models.ModelPurposes = before })
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.claude"})
	for _, kind := range []string{"api", "plugin"} {
		for i := range models.ModelPurposes {
			if models.ModelPurposes[i].ID == "agent.new" {
				models.ModelPurposes[i].Kind = kind
			}
		}
		if _, err := s.AgentStartParams(ctx, AgentStartParams{}); err == nil || !strings.Contains(err.Error(), "engine") {
			t.Fatalf("%s entered session.start: %v", kind, err)
		}
	}
}
