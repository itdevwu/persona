// Package legacyio contains the deterministic encoding rules shared by the
// Health legacy migration codecs. It has no hub, network, clock or storage
// dependency: the Manager supplies frozen source rows and owns every identity
// and destination decision.
package legacyio

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// FormatVersion is the migration input/output contract version. A codec and
// its digest change together, so the Manager can refuse a different format.
const FormatVersion = 1

// ErrInvalidSource rejects an ambiguous or unrepresentable source row. Codecs
// never truncate a value to make it fit.
var ErrInvalidSource = errors.New("health legacy import: invalid source")

// Op is one normalized record write. Expected is always zero for frozen
// migration batches: the destination keys are new and the Manager replays a
// batch only before that key was committed. Seq preserves the legacy business
// sequence separately from the host-assigned storage revision.
type Op struct {
	Domain     string `json:"-"`
	Collection string `json:"collection"`
	Key        string `json:"key"`
	SortKey    []byte `json:"-"`
	// Value is the exact stored bytes. Name indexes intentionally contain the
	// raw exercise id rather than a JSON string, so this is not always JSON.
	Value []byte `json:"-"`
	// SourceSeq is the original table seq for collections whose change cursor
	// must survive the move. Zero means the source had no seq.
	SourceSeq int64 `json:"source_seq,omitempty"`
}

// Counts is the per-collection row reconciliation summary.
type Counts map[string]int64

// DomainResult is one domain's complete deterministic conversion.
type DomainResult struct {
	Domain   string            `json:"domain"`
	Version  int               `json:"version"`
	Ops      []Op              `json:"-"`
	Counts   Counts            `json:"counts"`
	MaxSeq   int64             `json:"max_seq"`
	Digest   string            `json:"digest"`
	Warnings []string          `json:"warnings,omitempty"`
	Evidence map[string]string `json:"evidence,omitempty"`
}

// Batch is the bounded input envelope. Domain selects exactly one codec; the
// Manager never asks the plugin to choose a source table, database or space.
type Batch struct {
	Version int             `json:"version"`
	Domain  string          `json:"domain"`
	Rows    json.RawMessage `json:"rows"`
}

// CanonicalJSON uses the same encoding/json field order and escaping as
// ordinary record writes, so imported DTO bytes match what the plugin writes
// after a read-modify-write cycle.
func CanonicalJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// Collections is exactly the twenty collections declared by the Health
// manifest. Migration output cannot name another collection.
var Collections = map[string]bool{
	"entries": true, "operations": true, "state": true,
	"archive_samples": true, "archive_observations": true, "archive_progress": true,
	"archive_batches": true, "archive_settings": true, "archive_refs": true,
	"archive_parts": true, "archive_sweeps": true,
	"strength_exercises": true, "strength_sets": true, "strength_workouts": true,
	"strength_plans": true, "strength_drafts": true, "strength_receipts": true,
	"devices_tells": true, "devices_clients": true, "devices_workouts": true,
}

func validateDestination(collection, key string, sortKey []byte) error {
	if !Collections[collection] {
		return fmt.Errorf("%w: collection %q is not one of the twenty Health collections", ErrInvalidSource, collection)
	}
	if len(key) == 0 || len(key) > ext.RecordKeyBytes {
		return fmt.Errorf("%w: invalid record key length %d", ErrInvalidSource, len(key))
	}
	if len(sortKey) > ext.RecordSortKeyBytes {
		return fmt.Errorf("%w: %s/%s sort key too long", ErrInvalidSource, collection, key)
	}
	return nil
}

// Put builds a record operation and enforces the public key/sort/value limits
// before anything can be staged.
func Put(domain, collection, key string, sortKey []byte, value any, sourceSeq int64) (Op, error) {
	data, err := CanonicalJSON(value)
	if err != nil {
		return Op{}, fmt.Errorf("%w: %s: %v", ErrInvalidSource, key, err)
	}
	if len(data) > ext.RecordValueBytes {
		return Op{}, fmt.Errorf("%w: %s/%s encodes to %d bytes, over the %d-byte record limit",
			ErrInvalidSource, collection, key, len(data), ext.RecordValueBytes)
	}
	if err := validateDestination(collection, key, sortKey); err != nil {
		return Op{}, err
	}
	return Op{
		Domain: domain, Collection: collection, Key: key, SortKey: append([]byte(nil), sortKey...),
		Value: append([]byte(nil), data...), SourceSeq: sourceSeq,
	}, nil
}

// RawPut is Put for an already encoded value, including raw index payloads.
func RawPut(domain, collection, key string, sortKey, data []byte, sourceSeq int64) (Op, error) {
	if len(data) == 0 || len(data) > ext.RecordValueBytes {
		return Op{}, fmt.Errorf("%w: %s/%s value length %d outside 1..%d",
			ErrInvalidSource, collection, key, len(data), ext.RecordValueBytes)
	}
	if err := validateDestination(collection, key, sortKey); err != nil {
		return Op{}, err
	}
	return Op{
		Domain: domain, Collection: collection, Key: key, SortKey: append([]byte(nil), sortKey...),
		Value: append([]byte(nil), data...), SourceSeq: sourceSeq,
	}, nil
}

// WireOp is the JSON-safe form returned through the private namespace. The
// Manager decodes these bytes and replays them through the frozen-import
// seamer; the plugin never publishes them itself.
type WireOp struct {
	Collection string `json:"collection"`
	Key        string `json:"key"`
	SortKeyB64 string `json:"sort_key_b64,omitempty"`
	DataB64    string `json:"data_b64"`
	SourceSeq  int64  `json:"source_seq,omitempty"`
}

// WireOps encodes ops for transport in canonical order.
func WireOps(ops []Op) []WireOp {
	out := make([]WireOp, len(ops))
	for i, op := range ops {
		out[i] = WireOp{
			Collection: op.Collection, Key: op.Key,
			SortKeyB64: base64.StdEncoding.EncodeToString(op.SortKey),
			DataB64:    base64.StdEncoding.EncodeToString(op.Value), SourceSeq: op.SourceSeq,
		}
	}
	return out
}

// RecordOperation converts a normalized op to the public commit wire form.
// Migration seeding uses the preserved seq separately at the host boundary;
// the ordinary expected revision remains an absence check.
func (o Op) RecordOperation() (wire.RecordOperation, error) {
	return ext.RecordPut(o.Collection, o.Key, 0, o.SortKey, o.Value)
}

// ScaledDecimal parses a plain decimal JSON number or string and multiplies it
// by scale without float64. Values not exactly representable at that scale,
// exponents and overflowing results are rejected rather than rounded.
func ScaledDecimal(raw json.RawMessage, scale int64) (int64, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return 0, fmt.Errorf("number is missing")
	}
	if len(text) >= 2 && text[0] == '"' {
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return 0, err
		}
		text = strings.TrimSpace(decoded)
	}
	if text == "" || strings.ContainsAny(text, "eE") {
		return 0, fmt.Errorf("value %q is not a plain decimal", text)
	}
	r, ok := new(big.Rat).SetString(text)
	if !ok {
		return 0, fmt.Errorf("value %q is not a decimal", text)
	}
	r.Mul(r, big.NewRat(scale, 1))
	if !r.IsInt() || r.Num().BitLen() > 63 {
		return 0, fmt.Errorf("value %q is not exact at scale %d", text, scale)
	}
	return r.Num().Int64(), nil
}

// Finalize sorts ops into canonical commit order (collection, key), aggregates
// counts and computes a digest over the exact normalized records and their
// source sequences. Sorting by key makes map iteration and input order
// irrelevant; arrays whose order is meaningful stay inside the value.
func Finalize(domain string, ops []Op, warnings []string) (DomainResult, error) {
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].Collection != ops[j].Collection {
			return ops[i].Collection < ops[j].Collection
		}
		return ops[i].Key < ops[j].Key
	})
	counts := make(Counts, len(ops))
	var maxSeq int64
	for i := range ops {
		counts[ops[i].Collection]++
		if ops[i].SourceSeq > maxSeq {
			maxSeq = ops[i].SourceSeq
		}
		if i > 0 && ops[i].Collection == ops[i-1].Collection && ops[i].Key == ops[i-1].Key {
			return DomainResult{}, fmt.Errorf("%w: duplicate target %s/%s", ErrInvalidSource, ops[i].Collection, ops[i].Key)
		}
	}
	sort.Strings(warnings)
	result := DomainResult{Domain: domain, Version: FormatVersion, Ops: ops, Counts: counts, MaxSeq: maxSeq, Warnings: warnings}
	digest, err := Digest(result)
	if err != nil {
		return DomainResult{}, err
	}
	result.Digest = digest
	return result, nil
}

// Digest hashes the canonical normalized form, never raw legacy JSON bytes:
// equivalent timestamps and numbers therefore produce the same digest while
// omitted/empty/zero/deleted distinctions remain in the DTO.
func Digest(result DomainResult) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "health-legacy-v%d\x00%s\x00", FormatVersion, result.Domain)
	for _, op := range result.Ops {
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00", op.Collection, op.Key, op.SourceSeq)
		h.Write(op.SortKey)
		h.Write([]byte{0})
		h.Write(op.Value)
		h.Write([]byte{0})
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(h, "warning\x00%s\x00", warning)
	}
	evidenceKeys := make([]string, 0, len(result.Evidence))
	for key := range result.Evidence {
		evidenceKeys = append(evidenceKeys, key)
	}
	sort.Strings(evidenceKeys)
	for _, key := range evidenceKeys {
		fmt.Fprintf(h, "evidence\x00%s\x00%s\x00", key, result.Evidence[key])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SealEvidence attaches non-record reconciliation evidence (for example the
// hashes of host-retained session pointers) and recomputes the domain digest.
func SealEvidence(result *DomainResult, evidence map[string]string) error {
	if len(evidence) == 0 {
		return nil
	}
	if result.Evidence == nil {
		result.Evidence = make(map[string]string, len(evidence))
	}
	for key, value := range evidence {
		result.Evidence[key] = value
	}
	digest, err := Digest(*result)
	if err != nil {
		return err
	}
	result.Digest = digest
	return nil
}

// Summary is the transport-safe reconciliation view. Ops remain in the
// program response for the Manager; Summary exists for logs and tests.
type Summary struct {
	Domain   string            `json:"domain"`
	Version  int               `json:"version"`
	Counts   Counts            `json:"counts"`
	MaxSeq   int64             `json:"max_seq"`
	Digest   string            `json:"digest"`
	Warnings []string          `json:"warnings,omitempty"`
	Evidence map[string]string `json:"evidence,omitempty"`
}

// Summary returns the op-free view.
func (r DomainResult) Summary() Summary {
	return Summary{
		Domain: r.Domain, Version: r.Version, Counts: r.Counts, MaxSeq: r.MaxSeq,
		Digest: r.Digest, Warnings: r.Warnings, Evidence: r.Evidence,
	}
}
