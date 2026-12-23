package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

func quickTestExtension(t *testing.T, audience string, sources ...string) (*extension.Manifest, *extension.Extension) {
	t.Helper()
	raw, _ := json.Marshal([]map[string]any{{
		"id": "water", "title": "Water",
		"quick": map[string]any{
			"input_kind": "none", "audience": audience, "sources": sources,
		},
	}})
	m := &extension.Manifest{Contributes: map[string]json.RawMessage{"shortcuts": raw}}
	p := &extension.Extension{Full: m, Manifest: m, Record: extension.Record{ID: "example", GrantedDigest: extension.Digest(m)}}
	return m, p
}

func quickTestManager(t *testing.T) *Manager {
	return &Manager{extensions: &extensions{reg: extension.NewRegistry(t.TempDir(), nil, nil, 0)}}
}

func TestQuickDiscoveryAndDirectCallShareApprovalAndAudience(t *testing.T) {
	m, p := quickTestExtension(t, wire.QuickAudienceFull, wire.QuickSourceNotification)
	sc := m.Shortcuts()[0]
	if !quickAllowed(p, sc, roleFull) {
		t.Fatal("full device should see an approved full action")
	}
	if quickAllowed(p, sc, roleAnswer) {
		t.Fatal("answer device must not see or call a full-only action")
	}
	p.Record.GrantedDigest = "not-the-approved-digest"
	if quickAllowed(p, sc, roleFull) {
		t.Fatal("an action whose declaration is not approved must stay hidden and denied")
	}

	changedRaw, _ := json.Marshal([]map[string]any{{"id": "water", "title": "Water", "quick": map[string]any{
		"input_kind": "none", "audience": "answer", "sources": []string{"watch", "shortcut"},
	}}})
	changed := &extension.Manifest{Contributes: map[string]json.RawMessage{"shortcuts": changedRaw}}
	p.Full = changed
	p.Manifest = changed
	p.Record.GrantedDigest = extension.Digest(m)
	if quickAllowed(p, changed.Shortcuts()[0], roleAnswer) {
		t.Fatal("widening sources/audience without renewed consent must not inherit the old digest")
	}
}

func TestQuickCallRejectsLegacyValuesForgedIdentityAndWrongSource(t *testing.T) {
	_, watchOnly := quickTestExtension(t, wire.QuickAudienceAnswer, wire.QuickSourceShortcut)
	h := quickTestManager(t)
	identity := quickIdentity{device: "watch-1", role: roleAnswer, hub: "hub-1"}
	ctx := context.Background()

	if _, err := h.quickCall(ctx, watchOnly, nil, watchOnly.Full.Shortcuts()[0],
		wire.ShortcutRequest{Values: map[string]string{"amount": "250"}}, identity); !errors.Is(err, errQuickRequest) {
		t.Fatalf("legacy values without quick: %v", err)
	}
	if _, err := h.quickCall(ctx, watchOnly, nil, watchOnly.Full.Shortcuts()[0],
		wire.ShortcutRequest{Quick: &wire.QuickRequest{Mode: wire.QuickModeSnapshot}}, identity); !errors.Is(err, errQuickDenied) {
		t.Fatalf("watch caller on a shortcut-only source: %v", err)
	}

	_, fullOnly := quickTestExtension(t, wire.QuickAudienceFull, wire.QuickSourceWatch)
	forged := &wire.QuickRequest{Mode: wire.QuickModeSnapshot, Caller: &wire.QuickCaller{
		DeviceID: "phone", Role: roleFull, Source: wire.QuickSourceShortcut, Installation: "fake", Owner: "fake",
	}}
	if _, err := h.quickCall(ctx, fullOnly, nil, fullOnly.Full.Shortcuts()[0],
		wire.ShortcutRequest{Quick: forged}, identity); !errors.Is(err, errQuickDenied) {
		t.Fatalf("forged full role must not override the authenticated answer role: %v", err)
	}
}

func TestQuickCallerRequiresRealPrincipal(t *testing.T) {
	if _, err := quickCallerFromContext(context.Background()); !errors.Is(err, errQuickDenied) {
		t.Fatalf("missing principal: %v", err)
	}
	for _, p := range []principal{
		{Role: roleFull, Hub: "hub"},
		{ID: "dev", Role: roleFull},
		{ID: "dev", Hub: "hub", Role: "readonly"},
		{ID: "dev", Hub: "hub", Role: roleAnswer, Paired: true},
		{ID: "dev", Hub: "hub", Role: roleAnswer, Extension: "other"},
	} {
		if _, err := quickCallerFromContext(withPrincipal(context.Background(), p)); !errors.Is(err, errQuickDenied) {
			t.Fatalf("principal %+v accepted", p)
		}
	}
	got, err := quickCallerFromContext(withPrincipal(context.Background(), principal{ID: "dev", Hub: "hub", Role: roleAnswer}))
	if err != nil || got.device != "dev" || got.role != roleAnswer {
		t.Fatalf("valid principal=%+v err=%v", got, err)
	}
}

func TestQuickInputBoundsAndSingleValue(t *testing.T) {
	min, max := 1, 3000
	q := &wire.QuickActionSpec{InputKind: wire.QuickInputKindInteger, Min: &min, Max: &max}
	v := int64(250)
	if _, err := validateQuickInput(q, &wire.QuickInput{Integer: &v}); err != nil {
		t.Fatalf("valid integer: %v", err)
	}
	zero := int64(0)
	if _, err := validateQuickInput(q, &wire.QuickInput{Integer: &zero}); !errors.Is(err, errQuickRequest) {
		t.Fatal("below-minimum integer accepted")
	}
	text := "x"
	if _, err := validateQuickInput(q, &wire.QuickInput{Integer: &v, Text: text}); !errors.Is(err, errQuickRequest) {
		t.Fatal("mixed input accepted")
	}
	q = &wire.QuickActionSpec{InputKind: wire.QuickInputKindText, MaxTextBytes: 4}
	if _, err := validateQuickInput(q, &wire.QuickInput{Text: "abcdef"}); !errors.Is(err, errQuickRequest) {
		t.Fatal("oversized text accepted")
	}
}

func TestQuickTicketIsBoundAndExpires(t *testing.T) {
	h := quickTestManager(t)
	now := time.Now()
	token, expires, err := h.extensions.quickTickets.issue(now, quickTicket{
		extension: "example", shortcut: "water", device: "dev", role: roleAnswer, source: wire.QuickSourceShortcut,
		operation: "operation-0001", installation: "install-1",
	})
	if err != nil || time.Until(expires) > 6*time.Minute {
		t.Fatalf("issue token=%q expires=%v err=%v", token, expires, err)
	}
	got, ok := h.extensions.quickTickets.take(token)
	if !ok || got.operation != "operation-0001" {
		t.Fatalf("take ok=%v ticket=%+v", ok, got)
	}
	h.extensions.quickTickets.mu.Lock()
	expired := h.extensions.quickTickets.byToken[token]
	expired.expires = time.Now().Add(-time.Second)
	h.extensions.quickTickets.byToken[token] = expired
	h.extensions.quickTickets.mu.Unlock()
	if _, ok := h.extensions.quickTickets.take(token); ok {
		t.Fatal("expired ticket accepted")
	}
}

func TestQuickSnapshotIsBoundedAndDayEndCapsValidity(t *testing.T) {
	dayEnd := time.Now().Add(time.Minute)
	s := &wire.QuickSnapshot{
		ValidUntil: time.Now().Add(time.Hour), DayEnd: dayEnd,
		Metrics: make([]wire.QuickMetric, 40), Options: make([]wire.QuickOption, 20),
	}
	for i := range s.Metrics {
		s.Metrics[i] = wire.QuickMetric{ID: "water_today", Unit: "ml", Scale: 1}
	}
	for i := range s.Options {
		s.Options[i] = wire.QuickOption{ID: "cup", Label: "Cup"}
	}
	capQuickSnapshot(s, time.Now())
	if len(s.Metrics) != 32 || len(s.Options) != 16 || s.ValidUntil.After(dayEnd) {
		t.Fatalf("snapshot bounds metrics=%d options=%d until=%v dayEnd=%v", len(s.Metrics), len(s.Options), s.ValidUntil, dayEnd)
	}
}
