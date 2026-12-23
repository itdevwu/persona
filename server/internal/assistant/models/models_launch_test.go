package models

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestModelPurposeLaunch(t *testing.T) {
	for _, tc := range []struct {
		id, parent, want string
	}{
		{"assistant", "", "headless"},
		{"schedule", "assistant", "headless"},
		{"task.example", "assistant", "headless"},
		{"agent.new", "", "engine"},
		{"inbox.agent", "agent.new", "headless"},
		{"lark.agent", "agent.new", "headless"},
		{kb.PurposeMeetingRoom, "assistant", "headless"},
		{"child", "assistant", "headless"},
		{"child", "agent.new", "engine"},
		{"unknown", "", ""},
		{"kb", "", ""},
		{"inbox.triage", "", ""},
		{"agent.delegate", "", ""},
		{"plugin.voice", "", ""},
		{"extension.example", "kb", ""},
		{kb.PurposeMeetingMinutes, "kb", ""},
	} {
		for _, kind := range []string{"launcher", "api", "plugin", ""} {
			p := ModelPurpose{ID: tc.id, Parent: tc.parent, Kind: kind}
			want := tc.want
			if kind != "launcher" {
				want = ""
			}
			if got := p.LaunchForm(); got != want {
				t.Errorf("%s (%s, parent %s): launch %q, want %q", tc.id, kind, tc.parent, got, want)
			}
		}
	}
}

func TestApplyModelOverwritesCallerLaunchWithoutChangingPicks(t *testing.T) {
	s, f, _ := modelService(t)
	h := useHostM7(s, f)
	ctx := context.Background()
	for id, want := range map[string]string{"assistant": "headless", "schedule": "headless", "inbox.agent": "headless", "agent.new": "engine", "lark.agent": "headless"} {
		params := map[string]any{"launch": "caller", "launcher": "picked", "model": "picked-model", "effort": "high"}
		if err := s.ApplyModel(ctx, id, params); err != nil {
			t.Fatal(err)
		}
		if params["launch"] != want || params["launcher"] != "picked" || params["model"] != "picked-model" || params["effort"] != "high" {
			t.Fatalf("%s: %v", id, params)
		}
	}
	h.voice = []assistantwire.VoicePlugin{{ID: "voice", Name: "Voice", Default: "v1", Models: []ModelChoice{{ID: "v1"}}}}
	setModel(t, s, "plugin.voice", assistantwire.ModelBinding{Model: "v1"})
	params := map[string]any{"launch": "engine"}
	if err := s.ApplyModel(ctx, "plugin.voice", params); err != nil || params["launch"] != "" || params["model"] != "v1" {
		t.Fatalf("plugin took caller launch: %v %v", params, err)
	}
}

func TestModelLaunchJSONIsDerivedAndReadOnly(t *testing.T) {
	s, _, _ := modelService(t)
	r := modelRequest(s, "GET", "", "")
	var list struct {
		Purposes []map[string]any `json:"purposes"`
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &list) != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	var sample []map[string]any
	for _, p := range list.Purposes {
		item := map[string]any{"id": p["id"], "kind": p["kind"]}
		if launch, ok := p["launch"]; ok {
			item["launch"] = launch
		}
		sample = append(sample, item)
		want := map[string]string{"assistant": "headless", "agent.new": "engine", "inbox.agent": "headless", "lark.agent": "headless", PurposeLarkxGuest: "headless", PurposeMain: "headless", PurposeSupervise: "headless", kb.PurposeMeetingRoom: "headless", PurposeReviewCode: "engine"}[p["id"].(string)]
		if want == "" {
			if _, ok := p["launch"]; ok {
				t.Fatalf("non-launcher serialized launch: %v", p)
			}
		} else if p["launch"] != want {
			t.Fatalf("catalog: %v, want %s", p, want)
		}
		detail := purposeOf(t, s, p["id"].(string))
		if detail.Launch != want {
			t.Fatalf("detail: %+v, want %s", detail, want)
		}
	}
	raw, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("GET /api/v1/model-config: purposes=%s", raw)
	for _, verb := range []string{"PATCH", "PUT"} {
		if r := modelRequest(s, verb, "assistant", `{"revision":0,"launch":"engine"}`); r.Code != 400 {
			t.Fatalf("%s accepted a derived field: %d %s", verb, r.Code, r.Body)
		}
	}
}

func TestBackgroundSupervisorModelPurpose(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	p, err := s.ModelPurposeDef(ctx, PurposeSupervise)
	if err != nil {
		t.Fatal(err)
	}
	if p.Parent != "assistant" || p.CategoryID != "assistant" || p.LaunchForm() != "headless" || ModelRecordID(p) != PurposeSupervise {
		t.Fatalf("purpose = %+v, record %q", p, ModelRecordID(p))
	}
	main, err := s.ResolveModel(ctx, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ResolveModel(ctx, PurposeSupervise); err != nil || got != main {
		t.Fatalf("with nothing saved it runs %+v, the main chat %+v (%v)", got, main, err)
	}
	if got := purposeOf(t, s, PurposeSupervise); len(got.Fields) == 0 || got.Effective != purposeOf(t, s, "assistant").Effective {
		t.Fatalf("the purpose as the apps read it: %+v", got)
	}
	if r := modelRequest(s, "PATCH", PurposeSupervise, `{"revision":0,"model":"small-model"}`); r.Code != 200 {
		t.Fatalf("giving it its own model: %d %s", r.Code, r.Body.String())
	}
	if got, err := s.ResolveModel(ctx, PurposeSupervise); err != nil || got.Model != "small-model" || got.Provider != main.Provider {
		t.Fatalf("its own model: %+v %v", got, err)
	}
	if again, _ := s.ResolveModel(ctx, "assistant"); again != main {
		t.Fatalf("the main chat's model moved with it: %+v", again)
	}
	var catalog struct{ Purposes []ModelPurpose }
	if r := modelRequest(s, "GET", "", ""); r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &catalog) != nil {
		t.Fatalf("catalog: %d %s", r.Code, r.Body.String())
	}
	listed := slices.DeleteFunc(slices.Clone(catalog.Purposes), func(p ModelPurpose) bool { return p.ID != PurposeSupervise })
	if len(listed) != 1 || catalog.Purposes[len(catalog.Purposes)-6].ID != PurposeSupervise || catalog.Purposes[len(catalog.Purposes)-5].ID != kb.PurposeMeetingRoom {
		t.Fatalf("the catalog's rows for it: %+v", listed)
	}
	own := purposeOf(t, s, PurposeSupervise)
	own.Inheritance = nil // Compare the legacy fields shared by the catalog and detail.
	if !reflect.DeepEqual(listed[0], own) || own.Description == "" || own.Launch != "headless" {
		t.Fatalf("listed %+v, by its id %+v", listed[0], own)
	}
}
