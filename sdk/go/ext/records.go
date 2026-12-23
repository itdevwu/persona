package ext

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Structured record collections are independent of the legacy KV store. A
// collection grant never implies KV access, and every write carries an expected
// revision. See docs/extensions/extensions.md (Structured records).
const (
	RecordCollectionBytes = 64
	RecordKeyBytes        = 192
	RecordSortKeyBytes    = 256
	RecordValueBytes      = 96 << 10
	RecordGetKeys         = 128
	RecordScanLimit       = 256
	RecordFrameOperations = 128
	RecordBatchParts      = 1024
	RecordBatchOperations = 32768
	RecordBatchBytes      = int64(64 << 20)
	RecordCollections     = 32

	// Keep the JSON RPC comfortably below its 256 KiB response/request bound
	// after standard base64 expansion and per-operation field names.
	recordSDKPartTarget = 144 << 10
	recordPartHeader    = 8
	recordOpFixed       = 17
)

var (
	ErrRecordInvalid  = errors.New("ext: invalid record operation")
	ErrRecordConflict = errors.New("ext: record storage conflict")
)

// RecordBatch is one complete atomic commit. RequestID must be the stable,
// unexpired ID returned by StorageRequest for the whole attempt; replay the
// same batch after an unknown result instead of changing its operations or ID.
type RecordBatch struct {
	RequestID string
	Guards    []wire.RecordGuard
	Ops       []wire.RecordOperation
}

// RecordSequence formats a nonnegative int64 revision or high-water sequence.
func RecordSequence(value int64) string { return strconv.FormatInt(value, 10) }

// RecordCheck verifies that key currently has expected revision without writing.
// Zero expected means the key must not exist.
func RecordCheck(collection, key string, expected int64) wire.RecordOperation {
	return wire.RecordOperation{Op: "check", Collection: collection, Key: key, ExpectedRevision: RecordSequence(expected)}
}

// RecordRemove deletes an existing key only when expected matches its current
// storage revision. Use expected zero only for a conditional absence check;
// removal of a nonexistent key is not a write.
func RecordRemove(collection, key string, expected int64) wire.RecordOperation {
	return wire.RecordOperation{Op: "remove", Collection: collection, Key: key, ExpectedRevision: RecordSequence(expected)}
}

// RecordPut creates or replaces one key under an expected revision. sortKey is
// ordered as decoded bytes and data is the complete new record value.
func RecordPut(collection, key string, expected int64, sortKey, data []byte) (wire.RecordOperation, error) {
	if expected < 0 || len(sortKey) > RecordSortKeyBytes || len(data) > RecordValueBytes {
		return wire.RecordOperation{}, ErrRecordInvalid
	}
	sortEncoded := base64.StdEncoding.EncodeToString(sortKey)
	dataEncoded := base64.StdEncoding.EncodeToString(data)
	return wire.RecordOperation{
		Op: "put", Collection: collection, Key: key, ExpectedRevision: RecordSequence(expected),
		SortKeyB64: &sortEncoded, DataB64: &dataEncoded,
	}, nil
}

// RecordsGet performs one bounded point read. Results retain request order and
// Consumed identifies the prefix accepted before the response-byte bound.
func (h *Hub) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	return callHub[wire.RecordsGetResult](ctx, h, "storage.records.get", p)
}

// RecordsScan performs one sort or commit-sequence read. A returned cursor is
// bound to this installation, query and snapshot; do not reuse it after a query
// change or across process generations.
func (h *Hub) RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	return callHub[wire.RecordsScanResult](ctx, h, "storage.records.scan", p)
}

// RecordsCommit deterministically splits a complete batch into ordered parts
// and submits them through the same three-RPC public contract. It performs no
// automatic retry: an error may leave staging state or an unknown committed
// outcome, so retain RequestID and Ops and replay the identical batch.
func (h *Hub) RecordsCommit(ctx context.Context, batch RecordBatch) (wire.RecordsCommitResult, error) {
	plan, err := planRecordBatch(batch)
	if err != nil {
		return wire.RecordsCommitResult{}, err
	}
	var result wire.RecordsCommitResult
	for i, ops := range plan.ops {
		result, err = callHub[wire.RecordsCommitResult](ctx, h, "storage.records.commit", wire.RecordsCommitParams{
			RequestID: batch.RequestID, Fingerprint: plan.fingerprint,
			PartIndex: i, PartCount: plan.partCount, OpCount: plan.opCount, TotalBytes: plan.totalBytes,
			Guards: plan.guards, Ops: ops,
		})
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

type recordPreparedOp struct {
	wire     wire.RecordOperation
	kind     byte
	expected int64
	sortKey  []byte
	data     []byte
	size     int
}

type recordBatchPlan struct {
	guards      []wire.RecordGuard
	fingerprint string
	partCount   int
	opCount     int
	totalBytes  int64
	ops         [][]wire.RecordOperation
}

func planRecordBatch(batch RecordBatch) (recordBatchPlan, error) {
	if !validRecordRequestID(batch.RequestID) || len(batch.Ops) == 0 || len(batch.Ops) > RecordBatchOperations {
		return recordBatchPlan{}, ErrRecordInvalid
	}
	guards, err := normalizeRecordGuards(batch.Guards)
	if err != nil {
		return recordBatchPlan{}, err
	}
	prepared := make([]recordPreparedOp, len(batch.Ops))
	collections := make(map[string]struct{}, len(batch.Ops)+len(guards))
	for _, guard := range guards {
		collections[guard.Collection] = struct{}{}
	}
	keys := make(map[string]struct{}, len(batch.Ops))
	for i, op := range batch.Ops {
		item, err := prepareRecordOp(op)
		if err != nil {
			return recordBatchPlan{}, err
		}
		identity := op.Collection + "\x00" + op.Key
		if _, duplicate := keys[identity]; duplicate {
			return recordBatchPlan{}, fmt.Errorf("%w: duplicate key %s", ErrRecordInvalid, op.Key)
		}
		keys[identity] = struct{}{}
		collections[op.Collection] = struct{}{}
		prepared[i] = item
	}
	if len(collections) > RecordCollections {
		return recordBatchPlan{}, ErrRecordInvalid
	}

	groups := make([][]recordPreparedOp, 0, len(prepared)/RecordFrameOperations+1)
	current := make([]recordPreparedOp, 0, RecordFrameOperations)
	currentBytes := 0
	flush := func() {
		if len(current) == 0 {
			return
		}
		groups = append(groups, current)
		current = make([]recordPreparedOp, 0, RecordFrameOperations)
		currentBytes = 0
	}
	for _, op := range prepared {
		if len(current) >= RecordFrameOperations || len(current) > 0 && recordPartHeader+currentBytes+op.size > recordSDKPartTarget {
			flush()
		}
		current = append(current, op)
		currentBytes += op.size
	}
	flush()
	if len(groups) > RecordBatchParts {
		return recordBatchPlan{}, ErrRecordInvalid
	}

	wireGroups := make([][]wire.RecordOperation, len(groups))
	hashes := make([]byte, 0, sha256.Size*len(groups))
	var total int64
	for i, group := range groups {
		body, err := encodeRecordPart(group)
		if err != nil {
			return recordBatchPlan{}, err
		}
		wireGroups[i] = make([]wire.RecordOperation, len(group))
		for j := range group {
			wireGroups[i][j] = group[j].wire
		}
		total += int64(len(body))
		digest := sha256.Sum256(body)
		hashes = append(hashes, digest[:]...)
	}
	if total > RecordBatchBytes {
		return recordBatchPlan{}, ErrRecordInvalid
	}
	fingerprint, err := recordBatchFingerprint(guards, len(groups), len(prepared), total, hashes)
	if err != nil {
		return recordBatchPlan{}, err
	}
	return recordBatchPlan{
		guards: guards, fingerprint: fingerprint, partCount: len(groups), opCount: len(prepared),
		totalBytes: total, ops: wireGroups,
	}, nil
}

func prepareRecordOp(op wire.RecordOperation) (recordPreparedOp, error) {
	expected, err := parseRecordSequence(op.ExpectedRevision)
	if err != nil || !validRecordCollection(op.Collection) || !validRecordKey(op.Key) {
		return recordPreparedOp{}, ErrRecordInvalid
	}
	item := recordPreparedOp{wire: op, expected: expected}
	switch op.Op {
	case "check":
		item.kind = 1
		if op.SortKeyB64 != nil || op.DataB64 != nil {
			return item, ErrRecordInvalid
		}
	case "put":
		item.kind = 2
		if op.SortKeyB64 == nil || op.DataB64 == nil {
			return item, ErrRecordInvalid
		}
		item.sortKey, err = decodeRecordBase64(*op.SortKeyB64, RecordSortKeyBytes)
		if err != nil {
			return item, err
		}
		item.data, err = decodeRecordBase64(*op.DataB64, RecordValueBytes)
		if err != nil {
			return item, err
		}
	case "remove":
		item.kind = 3
		if op.SortKeyB64 != nil || op.DataB64 != nil {
			return item, ErrRecordInvalid
		}
	default:
		return item, ErrRecordInvalid
	}
	item.size = recordOpFixed + len(op.Collection) + len(op.Key) + len(item.sortKey) + len(item.data)
	return item, nil
}

func normalizeRecordGuards(guards []wire.RecordGuard) ([]wire.RecordGuard, error) {
	if len(guards) > RecordCollections {
		return nil, ErrRecordInvalid
	}
	out := append([]wire.RecordGuard(nil), guards...)
	seen := make(map[string]struct{}, len(out))
	for i := range out {
		if !validRecordCollection(out[i].Collection) {
			return nil, ErrRecordInvalid
		}
		seq, err := parseRecordSequence(out[i].ExpectedHighSeq)
		if err != nil {
			return nil, err
		}
		out[i].ExpectedHighSeq = RecordSequence(seq)
		if _, duplicate := seen[out[i].Collection]; duplicate {
			return nil, ErrRecordInvalid
		}
		seen[out[i].Collection] = struct{}{}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Collection < out[j].Collection })
	return out, nil
}

func parseRecordSequence(text string) (int64, error) {
	if text == "" || text != "0" && strings.HasPrefix(text, "0") {
		return 0, ErrRecordInvalid
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < 0 || RecordSequence(value) != text {
		return 0, ErrRecordInvalid
	}
	return value, nil
}

func validRecordCollection(name string) bool {
	if len(name) < 1 || len(name) > RecordCollectionBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validRecordKey(key string) bool {
	return len(key) >= 1 && len(key) <= RecordKeyBytes && utf8.ValidString(key) && !strings.ContainsRune(key, 0)
}

func validRecordRequestID(id string) bool {
	return len(id) >= 1 && len(id) <= 80 && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

func decodeRecordBase64(text string, limit int) ([]byte, error) {
	if len(text) > base64.StdEncoding.EncodedLen(limit) {
		return nil, ErrRecordInvalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || base64.StdEncoding.EncodeToString(data) != text || len(data) > limit {
		return nil, ErrRecordInvalid
	}
	return data, nil
}

func encodeRecordPart(ops []recordPreparedOp) ([]byte, error) {
	if len(ops) < 1 || len(ops) > RecordFrameOperations {
		return nil, ErrRecordInvalid
	}
	size := recordPartHeader
	for _, op := range ops {
		size += op.size
	}
	if size > 256<<10 {
		return nil, ErrRecordInvalid
	}
	body := make([]byte, 0, size)
	body = append(body, "RCD1"...)
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(len(ops)))
	body = append(body, buf[:]...)
	for _, op := range ops {
		body = append(body, op.kind, byte(len(op.wire.Collection)))
		body = append(body, op.wire.Collection...)
		body = append(body, byte(len(op.wire.Key)))
		body = append(body, op.wire.Key...)
		var eight [8]byte
		binary.BigEndian.PutUint64(eight[:], uint64(op.expected))
		body = append(body, eight[:]...)
		var two [2]byte
		binary.BigEndian.PutUint16(two[:], uint16(len(op.sortKey)))
		body = append(body, two[:]...)
		body = append(body, op.sortKey...)
		binary.BigEndian.PutUint32(buf[:], uint32(len(op.data)))
		body = append(body, buf[:]...)
		body = append(body, op.data...)
	}
	return body, nil
}

func recordBatchFingerprint(guards []wire.RecordGuard, partCount, opCount int, totalBytes int64, partHashes []byte) (string, error) {
	if partCount < 1 || partCount > RecordBatchParts || opCount < 1 || opCount > RecordBatchOperations ||
		totalBytes < 1 || totalBytes > RecordBatchBytes || len(partHashes) != sha256.Size*partCount {
		return "", ErrRecordInvalid
	}
	h := sha256.New()
	h.Write([]byte("persona.records.batch.v1"))
	var buf [8]byte
	write32 := func(value int) {
		binary.BigEndian.PutUint32(buf[:4], uint32(value))
		h.Write(buf[:4])
	}
	write64 := func(value uint64) {
		binary.BigEndian.PutUint64(buf[:], value)
		h.Write(buf[:])
	}
	write32(partCount)
	write32(opCount)
	write64(uint64(totalBytes))
	write32(len(guards))
	for _, guard := range guards {
		h.Write([]byte{byte(len(guard.Collection))})
		h.Write([]byte(guard.Collection))
		seq, _ := parseRecordSequence(guard.ExpectedHighSeq)
		write64(uint64(seq))
	}
	h.Write(partHashes)
	return hex.EncodeToString(h.Sum(nil)), nil
}
