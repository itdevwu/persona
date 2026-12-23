package models_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Exercise the manager's HTTP routes and SendParams against a local inventory.
type pickNode struct{ *g.Node }

func (n pickNode) Hello(ctx context.Context) (assistantwire.Hello, error) {
	h, err := n.Node.Hello(ctx)
	h.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{n.Machine: {{Launcher: proto.Launcher{Name: "cx", Agent: "codex"}}}}
	return h, err
}

func (n pickNode) DeviceCall(ctx context.Context, call assistantwire.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{"complete": true, "devices": []assistantwire.Device{{ID: n.Machine, Name: n.Machine, Online: true, Reachable: true, ModelConfiguration: true}}})
	case assistantwire.DeviceLaunchersList:
		return json.Marshal(models.LauncherListing{Launchers: []proto.Launcher{{Name: "claude"}, {Name: "cx", Agent: "codex"}}})
	case assistantwire.DeviceLaunchersModels:
		var args struct{ Name string }
		if err := json.Unmarshal(call.Params, &args); err != nil {
			return nil, err
		}
		if args.Name == "cx" {
			return json.Marshal(proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{ID: "gpt-5", Efforts: []string{"low", "high"}}}})
		}
		return json.Marshal(proto.LauncherModels{Agent: "claude", ModelPolicy: proto.ModelPolicyPassthrough})
	case models.DeviceLaunchersCatalog:
		return nil, assistantwire.ErrNoDevice
	default:
		return n.Node.DeviceCall(ctx, call)
	}
}

func pickFixture(t *testing.T, rows ...proto.Session) (*assistant.Service, *g.Store) {
	t.Helper()
	store := &g.Store{}
	g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main", "launcher": "claude"})
	n := pickNode{g.Inventory("server", "main", "side")}
	n.Rows[0].Launcher = "claude"
	n.Rows[1].Launcher, n.Rows[1].Model = "cx", "gpt-5"
	if len(rows) > 0 {
		n.Rows = rows
	}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: n, Store: func() assistant.Store { return store }})
	return svc, store
}

func putPick(t *testing.T, s *assistant.Service, sid, body string) *httptest.ResponseRecorder {
	t.Helper()
	return g.HTTP(t.Context(), s, "full", "PUT", "/api/v1/assistant/conversations/"+sid+"/model", body)
}

func send(t *testing.T, s *assistant.Service, sid string) (map[string]any, error) {
	t.Helper()
	return s.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: sid, Lang: "en", Params: map[string]any{"text": "hi"}})
}

func TestConversationPickFieldEdits(t *testing.T) {
	for _, sid := range []string{"main", "side"} {
		t.Run(sid, func(t *testing.T) {
			s, _ := pickFixture(t)
			put := func(body string) {
				if r := putPick(t, s, sid, body); r.Code != 200 {
					t.Errorf("%s: %d %s", body, r.Code, r.Body.String())
				}
			}
			put(`{"launcher":"claude","model":"opus","effort":"low"}`)
			var wg sync.WaitGroup
			wg.Go(func() { put(`{"launcher":"claude","model":"haiku","effort":"low","change":"model"}`) })
			wg.Go(func() { put(`{"launcher":"claude","model":"opus","effort":"high","change":"effort"}`) })
			wg.Wait()
			check := func(e string) {
				p, err := send(t, s, sid)
				if err != nil || p["launcher"] != "claude" || p["model"] != "haiku" || p["effort"] != e {
					t.Fatalf("send: %v %v", p, err)
				}
			}
			check("high")
			put(`{"change":"effort","effort":"medium"}`)
			if r := putPick(t, s, sid, `{"change":"typo","launcher":"claude"}`); r.Code != 400 {
				t.Fatalf("invalid edit: %d", r.Code)
			}
			check("medium")
		})
	}
}

func TestConversationPendingEffortBeforeFirstPick(t *testing.T) {
	high := "high"
	s, store := pickFixture(t, proto.Session{SessionID: "side", Assistant: true, Launcher: "cx", Model: "gpt-5", Effort: "low", PendingEffort: &high})
	p, err := send(t, s, "side")
	if err != nil || p["effort"] != "high" {
		t.Fatalf("queued effort: %v %v", p, err)
	}
	if r := putPick(t, s, "side", `{"change":"model","model":"gpt-5"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	pick, ok := g.Read[map[string]models.ModelPick](t, store, models.ModelPicksKey)["side"]
	if !ok || pick.Launcher != "cx" || pick.Effort != "high" {
		t.Fatalf("queued effort lost on model edit: %+v", pick)
	}
}
