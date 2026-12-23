package legacyio

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// UpdateGoldens rewrites golden files deliberately. It is never used by the
// normal test command.
var UpdateGoldens = flag.Bool("update-legacy-goldens", false, "rewrite Health legacy migration golden files")

// GoldenRecord is the stable, reviewable projection of one normalized op.
// JSON values are embedded verbatim; raw index payloads use DataB64.
type GoldenRecord struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	SortKey    string          `json:"sort_key_hex"`
	Seq        int64           `json:"source_seq,omitempty"`
	Value      json.RawMessage `json:"value,omitempty"`
	DataB64    string          `json:"data_b64,omitempty"`
}

// GoldenDocument is the complete expected conversion output.
type GoldenDocument struct {
	Version int            `json:"version"`
	Domain  string         `json:"domain"`
	Counts  Counts         `json:"counts"`
	MaxSeq  int64          `json:"max_seq"`
	Digest  string         `json:"digest"`
	Records []GoldenRecord `json:"records"`
}

// GoldenProjects converts a result to the deterministic golden projection.
func GoldenProjects(result DomainResult) GoldenDocument {
	doc := GoldenDocument{
		Version: result.Version, Domain: result.Domain, Counts: result.Counts,
		MaxSeq: result.MaxSeq, Digest: result.Digest,
		Records: make([]GoldenRecord, 0, len(result.Ops)),
	}
	for _, op := range result.Ops {
		record := GoldenRecord{
			Collection: op.Collection, Key: op.Key, Seq: op.SourceSeq,
			SortKey: base64.StdEncoding.EncodeToString(op.SortKey),
		}
		if json.Valid(op.Value) {
			record.Value = append(json.RawMessage(nil), op.Value...)
		} else {
			record.DataB64 = base64.StdEncoding.EncodeToString(op.Value)
		}
		doc.Records = append(doc.Records, record)
	}
	return doc
}

// CheckGolden compares or rewrites testdata/<name>.golden.json.
func CheckGolden(t *testing.T, name string, result DomainResult) {
	t.Helper()
	doc := GoldenProjects(result)
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join("testdata", name+".golden.json")
	if *UpdateGoldens {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run with -update-legacy-goldens to create it)", path, err)
	}
	if string(want) != string(raw) {
		t.Fatalf("golden %s mismatch\n--- want\n%s\n--- got\n%s", path, want, raw)
	}
}
