package logicalhistorytest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// SummaryModel checks summary requests or fails the test on any call.
func SummaryModel(t *testing.T, allowCall bool) func(*assistantwire.Hello) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !allowCall {
			t.Error("reference carry called the summary model")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body struct {
			Effort    string `json:"reasoning_effort"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Effort != "none" || body.MaxTokens <= 2048 {
			t.Errorf("handoff request = %+v, want thinking off and headroom for providers that ignore it", body)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Continue the draft\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return func(h *assistantwire.Hello) {
		cfg := h.Models.AI
		cfg.API, cfg.BaseURL, cfg.Model, cfg.ReasoningEffort = "chat", srv.URL, "thinking-model", "high"
		h.Models.KBAI = &cfg
	}
}

// SeedHandoff stores one complete exchange and a known, possibly empty, checkpoint.
func SeedHandoff(t *testing.T, d *db.DB, summary string) {
	t.Helper()
	ctx := t.Context()
	if err := d.PutConversationPage(ctx, db.ConversationPage{MachineID: "server", SessionID: "agy-chat", History: "h1", Revision: 100, ThroughSeq: 2, Tail: true, Items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationSummary(ctx, "server", "agy-chat", "h1", 100, summary); err != nil {
		t.Fatal(err)
	}
}

// ReferenceSource prepares the active segment and the node reply for each summary source.
func ReferenceSource(t *testing.T, d *db.DB, source proto.HandoffSummarySource) (string, func(string, json.RawMessage) (any, error)) {
	t.Helper()
	if err := d.AdoptConversation(t.Context(), "server", "agy-chat", "one", "agy", "h1"); err != nil {
		t.Fatal(err)
	}
	saved, live, want := "", "live", "live"
	switch source {
	case proto.HandoffSummaryPersisted:
		saved, want = "saved", "saved"
	case proto.HandoffSummaryNone:
		live, want = "", ""
	}
	SeedHandoff(t, d, saved)
	return want, func(_ string, raw json.RawMessage) (any, error) {
		if saved == "" && !strings.Contains(string(raw), `"include_reference":true`) {
			t.Errorf("missing runtime summary or reference request: %s", raw)
		}
		return map[string]string{"summary": live, "native_session_id": "previous", "transcript_path": "/previous.jsonl"}, nil
	}
}
