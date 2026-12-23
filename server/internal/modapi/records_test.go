package modapi

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestInfoRecordCollectionsJSON(t *testing.T) {
	var info Info
	if err := json.Unmarshal([]byte(`{"id":"records","api":1,"origin":"builtin","record_collections":["entries","ops"]}`), &info); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info.RecordCollections, []string{"entries", "ops"}) {
		t.Fatalf("record_collections = %v", info.RecordCollections)
	}
	raw, err := json.Marshal(Info{ID: "records"})
	if err != nil {
		t.Fatal(err)
	}
	var omitted map[string]json.RawMessage
	if err := json.Unmarshal(raw, &omitted); err != nil {
		t.Fatal(err)
	}
	if _, present := omitted["record_collections"]; present {
		t.Fatalf("empty record_collections was not omitted: %s", raw)
	}
}
