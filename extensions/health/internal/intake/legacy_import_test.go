package intake

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func TestLegacyConvertGoldenAndDeterministic(t *testing.T) {
	original := []LegacyEntry{
		{
			ID: "11111111-1111-5111-8111-111111111111", Kind: "water",
			Amount: json.RawMessage(`250.0`), At: time.Date(2026, 12, 20, 1, 3, 4, 0, time.FixedZone("x", 8*3600)), Note: "tea", Seq: 42, CreatedAt: time.Date(2026, 12, 20, 2, 3, 4, 0, time.UTC),
		},
		{
			ID: "22222222-2222-5222-8222-222222222222", Kind: "protein",
			Amount: json.RawMessage(`"30.7"`), At: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
			Seq: 9, CreatedAt: time.Date(2026, 12, 19, 12, 1, 0, 0, time.UTC),
			DeletedAt: timePointer(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)),
		},
	}
	input := LegacyInput{
		Entries: original,
		Settings: func() *LegacySettings {
			var settings LegacySettings
			settings.Water.Goal = intPointer(2200)
			settings.Water.Remind = boolPointer(true)
			settings.Water.Interval = intPointer(30)
			settings.Protein.Goal = intPointer(70)
			return &settings
		}(),
		Items: &LegacyItems{Items: []ItemID{ItemProtein, "future.item", ItemWater}, Revision: 3},
		Reminder: &LegacyReminder{
			Last: time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC), Reason: ReasonHeld,
		},
		WaterImport: &LegacyWaterReceipt{
			At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Records: 12, Version: "1.4.0",
		},
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if result.MaxSeq != 42 || result.Counts[recordCollectionEntries] != 2 {
		t.Fatalf("seq/count not preserved: %+v", result)
	}
	byKey := opsByKey(result.Ops)
	entry := decodeRecord[recordEntryDTO](t, byKey["11111111-1111-5111-8111-111111111111"])
	if entry.AmountTenths != 2500 || entry.At.Location() != time.UTC || entry.Note != "tea" {
		t.Fatalf("water entry = %+v", entry)
	}
	tombstone := decodeRecord[recordEntryDTO](t, byKey["22222222-2222-5222-8222-222222222222"])
	if tombstone.AmountTenths != 307 || tombstone.DeletedAt == nil {
		t.Fatalf("tombstone = %+v", tombstone)
	}
	items := decodeRecord[ItemState](t, byKey[recordStateItems])
	if len(items.Items) != 2 || len(items.Unknown) != 1 || items.Unknown[0] != "future.item" || !items.Saved {
		t.Fatalf("items = %+v", items)
	}
	if items.StoredItems()[0] != ItemProtein || items.StoredItems()[1] != ItemWater || items.StoredItems()[2] != "future.item" {
		t.Fatalf("item order changed: %v", items.StoredItems())
	}
	marker := decodeRecord[legacyDefaultsDTO](t, byKey[legacyDefaultsKey])
	if got, want := marker.Items, []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}; !equalIDs(got, want) {
		t.Fatalf("defaults = %v, want %v", got, want)
	}

	reordered := input
	reordered.Entries = []LegacyEntry{original[1], original[0]}
	rawReordered, _ := json.Marshal(reordered)
	second, err := ConvertLegacy(rawReordered)
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest != result.Digest {
		t.Fatalf("input order changed digest: %s vs %s", second.Digest, result.Digest)
	}
	legacyio.CheckGolden(t, "intake", result)
	assertFactsRoundTrip(t, result)
}

// assertFactsRoundTrip decodes the normalized records through the independent
// fact path (the same path the Manager uses after reading the target).
func assertFactsRoundTrip(t *testing.T, result legacyio.DomainResult) {
	t.Helper()
	stored := make(map[string]map[string][]byte)
	for _, op := range result.Ops {
		if stored[op.Collection] == nil {
			stored[op.Collection] = make(map[string][]byte)
		}
		stored[op.Collection][op.Key] = op.Value
	}
	facts, err := legacyio.NormalizeFacts(stored)
	if err != nil {
		t.Fatal(err)
	}
	want := legacyio.FromOps(result.Ops)
	if len(facts) != len(want) {
		t.Fatalf("facts = %d, want %d", len(facts), len(want))
	}
	for i := range want {
		if facts[i].Collection != want[i].Collection || facts[i].Key != want[i].Key ||
			!legacyio.JSONEqual(facts[i].Value, want[i].Value) {
			t.Fatalf("fact %d changed on reverse normalization: %+v vs %+v", i, facts[i], want[i])
		}
	}
}

func TestComputeDefaultItemsLegacyRule(t *testing.T) {
	cases := []struct {
		name                    string
		settings, entries, pend bool
		want                    []ItemID
	}{
		{"brand new", false, false, false, []ItemID{ItemActivity, ItemTrends}},
		{"existing setting", true, false, false, []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}},
		{"tombstone counts", false, true, false, []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}},
		{"pending import", false, false, true, []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComputeDefaultItems(tc.settings, tc.entries, tc.pend); !equalIDs(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestLegacyInvalidSettingsFallBackToDefaults(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	entries, err := json.Marshal([]LegacyEntry{{
		ID: "11111111-1111-5111-8111-111111111111", Kind: "water",
		Amount: json.RawMessage(`250.0`), At: now, CreatedAt: now, Seq: 7,
	}})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		settings string
		last     bool
	}{
		// The frozen envelope itself contains an unfinished settings value.
		{"syntax error", `{"water":`, false},
		{"syntax error as last member", `{"water":`, true},
		// The setting was stored as a JSON string whose contents are not JSON.
		{"encoded malformed JSON", `"{\"water\":"`, false},
		{"wrong field type", `{"water":{"goal_ml":"2200"}}`, false},
		{"wrong shape", `[]`, false},
		{"semantic validation", `{"water":{"goal_ml":100}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Items follows settings so the recovery path must not discard the
			// rest of the frozen Intake domain, except in the explicit
			// last-member variant.
			var raw []byte
			if tc.last {
				raw = []byte(fmt.Sprintf(`{"entries":%s,"settings":%s}`, entries, tc.settings))
			} else {
				raw = []byte(fmt.Sprintf(
					`{"entries":%s,"settings":%s,"items":{"items":["water"],"revision":1}}`,
					entries, tc.settings))
			}
			result, err := ConvertLegacy(raw)
			if err != nil {
				t.Fatalf("invalid health.intake setting aborted migration: %v", err)
			}
			if result.Counts[recordCollectionEntries] != 1 {
				t.Fatalf("entries migrated = %d, want 1", result.Counts[recordCollectionEntries])
			}
			byKey := opsByKey(result.Ops)
			settings := decodeRecord[Settings](t, byKey[recordStateSettings])
			if settings != DefaultSettings() {
				t.Fatalf("settings = %+v, want defaults %+v", settings, DefaultSettings())
			}
			if !tc.last {
				if _, ok := byKey[recordStateItems]; !ok {
					t.Fatal("health.items was not migrated after invalid settings")
				}
			}
			marker := decodeRecord[legacyDefaultsDTO](t, byKey[legacyDefaultsKey])
			want := []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}
			if !equalIDs(marker.Items, want) {
				t.Fatalf("default items = %v, want %v", marker.Items, want)
			}
		})
	}
}

func TestLegacyAmountRejectsRounding(t *testing.T) {
	for _, raw := range []string{`250.01`, `"1e2"`, `"abc"`, `null`} {
		row := LegacyEntry{
			ID: "11111111-1111-5111-8111-111111111111", Kind: "water", Amount: json.RawMessage(raw),
			At: time.Now().UTC(), CreatedAt: time.Now().UTC(), Seq: 1,
		}
		encoded, _ := json.Marshal(LegacyInput{Entries: []LegacyEntry{row}})
		if _, err := ConvertLegacy(encoded); err == nil {
			t.Fatalf("amount %s was accepted", raw)
		}
	}
}

func TestMigratedDefaultItemsApplyOnlyWhileUnsaved(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	store := newFakeStore(clock)
	store.legacyDefaults = &legacyDefaultsDTO{Items: []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}}
	in, err := New(Options{Store: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	items, err := in.Items(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := items.Items, []ItemID{ItemWater, ItemProtein, ItemActivity, ItemTrends}; !equalIDs(got, want) || items.Saved {
		t.Fatalf("computed migrated defaults = %+v", items)
	}
	if store.itemWrites != 0 {
		t.Fatal("reading defaults wrote an explicit items record")
	}

	store.items = ItemState{Items: []ItemID{ItemTrends}, Revision: 1, Saved: true}
	items, err = in.Items(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 || items.Items[0] != ItemTrends {
		t.Fatalf("explicit saved items were overridden: %+v", items)
	}
}

func opsByKey(ops []legacyio.Op) map[string]legacyio.Op {
	out := make(map[string]legacyio.Op, len(ops))
	for _, op := range ops {
		out[op.Key] = op
	}
	return out
}

func decodeRecord[T any](t *testing.T, op legacyio.Op) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(op.Value, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func intPointer(v int) *int              { return &v }
func boolPointer(v bool) *bool           { return &v }
func timePointer(v time.Time) *time.Time { return &v }

func equalIDs(a, b []ItemID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
