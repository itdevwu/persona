package models

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func editPickFixture(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, h := pickFixtureM8(t)
	h.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "claude"}, proto.Session{SessionID: "side", Assistant: true, Launcher: "cx", Model: "gpt-5"})
	return s, h
}

func putPick(t *testing.T, s *Component, sid, body string) *httptest.ResponseRecorder {
	t.Helper()
	return appRequestM8(t, s, "PUT", "/api/v1/assistant/conversations/"+sid+"/model", body, "en")
}

func TestConversationEditValidatesSelectedModel(t *testing.T) {
	s, f := editPickFixture(t)
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{ID: "gpt-5", Default: true, Efforts: []string{"low", "high"}}, {ID: "other", Efforts: []string{"minimal"}}}}, nil
	})
	if r := putPick(t, s, "side", `{"machine_id":"server","change":"effort","effort":"high"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	for _, body := range []string{`{"machine_id":"server","change":"effort","effort":"minimal"}`, `{"machine_id":"server","change":"model","launcher":"cx","model":"other"}`} {
		if r := putPick(t, s, "side", body); r.Code != 400 {
			t.Fatalf("incompatible edit: %d %s", r.Code, r.Body.String())
		}
	}
	p, ok := s.ModelPickOf(t.Context(), "server", "side")
	if !ok || p.Launcher != "cx" || p.Model != "gpt-5" || p.Effort != "high" {
		t.Fatalf("lost previous choice: %+v", p)
	}
}

func TestConversationTypedClaudeEffort(t *testing.T) {
	s, f := editPickFixture(t)
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", ModelPolicy: proto.ModelPolicyPassthrough}, nil
	})
	if r := putPick(t, s, "main", `{"launcher":"claude","model":"claude-sonnet-4-6","effort":"high"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if r := putPick(t, s, "main", `{"change":"effort","effort":"xhigh"}`); r.Code != 400 {
		t.Fatalf("silent CLI downgrade: %d %s", r.Code, r.Body.String())
	}
	if release, _, err := s.BeginPickEffort(t.Context(), "server", json.RawMessage(`{"session_id":"main","effort":"xhigh"}`)); err == nil || release != nil {
		t.Fatal("legacy edit accepted a silently downgraded effort")
	}
	if r := putPick(t, s, "main", `{"change":"effort","effort":"max"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
}

func TestConversationResolvedClaudeEffort(t *testing.T) {
	s, f := editPickFixture(t)
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", ModelPolicy: proto.ModelPolicyPassthrough, Models: []proto.AgentModel{
			{ID: "haiku", Resolved: "claude-haiku-4-5", Default: true},
			{ID: "opus", Resolved: "claude-opus-4-6", Efforts: []string{"high", "xhigh"}},
		}}, nil
	})
	for _, body := range []string{
		`{"launcher":"claude","model":"claude-haiku-4-5","effort":"high"}`,
		`{"launcher":"claude","model":"haiku","effort":"high"}`,
		`{"launcher":"claude","effort":"high"}`,
		`{"launcher":"claude","model":"opus","effort":"xhigh"}`,
	} {
		if r := putPick(t, s, "main", body); r.Code != 400 {
			t.Errorf("unsupported effort: %s: %d %s", body, r.Code, r.Body.String())
		}
	}
	if _, ok := s.ModelPickOf(t.Context(), "server", "main"); ok {
		t.Fatal("saved an unsupported choice")
	}
	if r := putPick(t, s, "main", `{"launcher":"claude","model":"haiku","effort":"auto"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
}
