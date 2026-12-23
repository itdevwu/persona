package extension

import (
	"encoding/json"
	"testing"
)

func quickManifest(t *testing.T, quick string) *Manifest {
	t.Helper()
	item := `{"id":"water","title":"Water"`
	if quick != "" {
		item += `,"quick":` + quick
	}
	item += `}`
	return &Manifest{Contributes: map[string]json.RawMessage{
		"shortcuts": json.RawMessage(`[` + item + `]`),
	}}
}

func TestQuickActionChangesNeedRenewedConsent(t *testing.T) {
	plain := quickManifest(t, "")
	cur := &Extension{Full: plain, Record: Record{Granted: plain.Permissions}}
	limited := quickManifest(t, `{"input_kind":"none","audience":"answer","sources":["watch"]}`)
	if !MorePermissions(cur, limited) {
		t.Fatal("a new quick action must require consent even when the shortcuts surface already existed")
	}
	cur.Full = limited
	expanded := quickManifest(t, `{"input_kind":"none","audience":"answer","sources":["watch","shortcut"]}`)
	if !MorePermissions(cur, expanded) {
		t.Fatal("widening a quick action's sources must require renewed consent")
	}
	if MorePermissions(&Extension{Full: expanded, Record: Record{Granted: expanded.Permissions}}, expanded) {
		t.Fatal("an unchanged quick action should not look like a new permission")
	}
	if Digest(limited) == Digest(expanded) {
		t.Fatal("the approval digest must bind the source list")
	}
}
