// Extension-record manager commands, results and canonical part encoding.
// These are private manager/database types, not a client RPC schema.
package proto

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// RecordStore is the manager-owned structured data contract for extensions.
// Collections and keys are logical names, never SQL, paths or client-selected
// partitions. A record's sequence is also its current storage revision; there is
// no independent revision counter. These types cross the manager, its storage
// package and the database adapter, so they stay free of manager and SQL types.

const (
	RecordCollectionBytes = 64
	RecordKeyBytes        = 192
	RecordSortKeyBytes    = 256
	RecordValueBytes      = 96 << 10

	RecordGetKeys       = 128
	RecordScanLimit     = 256
	RecordResponseBytes = 256 << 10

	RecordFrameOperations = 128
	RecordPartBodyBytes   = 256 << 10
	RecordBatchParts      = 1024
	RecordBatchOperations = 32768
	RecordBatchBytes      = int64(64 << 20)

	RecordStagingBatches      = 2
	RecordStagingSpaceBytes   = int64(128 << 20)
	RecordStagingManagerBytes = int64(512 << 20)
	RecordSpaceBytes          = int64(1 << 30)
	RecordManagerBytes        = int64(8 << 30)
	RecordReceiptLifetime     = 5 * time.Minute
	RecordCollections         = 32
)

var (
	// ErrRecordInvalid is a malformed command, encoding, cursor or batch layout.
	ErrRecordInvalid = errors.New("invalid record storage request")
	// ErrRecordConflict is a failed expected revision, high-water guard, request
	// fingerprint or ordered-part sequence. No business data is committed.
	ErrRecordConflict = errors.New("record storage conflict")
	// ErrRecordExpired is a staging batch or receipt past its five-minute window.
	ErrRecordExpired = errors.New("record storage request expired")
	// ErrRecordCursor is an authenticated cursor whose query binding no longer
	// matches or whose sort snapshot changed.
	ErrRecordCursor = errors.New("record scan cursor is no longer valid")
	// ErrQuota is an operation or encoded frame above a record value limit.
	ErrQuota = errors.New("record storage quota exceeded")
)

// RecordCollection is the exact authorized collection name.
type RecordCollection string

// RecordLogicalKey is a logical record identifier inside one collection.
type RecordLogicalKey string

// RecordRequestID is the caller-supplied idempotency identity of a batch.
type RecordRequestID string

// RecordRevision is an expected current sequence. Zero means the record must
// not exist; a positive value is the sequence returned by an earlier read.
type RecordRevision int64

// RecordSequence is a per-collection commit position. Zero is the empty high
// water; stored records always have a positive sequence.
type RecordSequence int64

// RecordOpKind is the closed set of commit operations.
type RecordOpKind uint8

const (
	RecordOpCheck RecordOpKind = iota + 1
	RecordOpPut
	RecordOpRemove
)

// RecordScanOrder selects one of the three bounded read orders.
type RecordScanOrder string

const (
	RecordScanSortAsc  RecordScanOrder = "sort_asc"
	RecordScanSortDesc RecordScanOrder = "sort_desc"
	RecordScanSeqAsc   RecordScanOrder = "seq_asc"
)

// Valid reports whether order is one of the three supported read semantics.
func (o RecordScanOrder) Valid() bool {
	return o == RecordScanSortAsc || o == RecordScanSortDesc || o == RecordScanSeqAsc
}

// RecordCommitState is the persisted batch state. Failed or expired attempts
// have no third state: their unpublished rows are simply reclaimed.
type RecordCommitState string

const (
	RecordCommitStaging   RecordCommitState = "staging"
	RecordCommitCommitted RecordCommitState = "committed"
)

// RecordOperation is one check, conditional put or conditional remove.
// SortKey and Data are present only on put; nil means absent.
type RecordOperation struct {
	Op         RecordOpKind
	Collection RecordCollection
	Key        RecordLogicalKey
	Expected   RecordRevision
	SortKey    []byte
	Data       []byte
}

// RecordGuard requires a collection's current high water to equal ExpectedHighSeq.
type RecordGuard struct {
	Collection      RecordCollection
	ExpectedHighSeq RecordSequence
}

// StorageRecord is one current record. Revision and Seq are the same value in
// the public contract; only Seq is persisted.
type StorageRecord struct {
	Key      RecordLogicalKey
	Revision RecordSequence
	Seq      RecordSequence
	SortKey  []byte
	Data     []byte
}

// RecordLookup keeps point-get results in request order.
type RecordLookup struct {
	Key    RecordLogicalKey
	Found  bool
	Record *StorageRecord
}

// RecordGetQuery is a bounded batch point read.
type RecordGetQuery struct {
	Collection RecordCollection
	Keys       []RecordLogicalKey
}

// RecordGetResult returns the consumed key prefix. Consumed lets the caller
// continue with Keys[Consumed:] when the response byte bound was reached.
type RecordGetResult struct {
	HighSeq  RecordSequence
	Results  []RecordLookup
	Consumed int
}

// RecordScanQuery is a keyset or commit-sequence scan. Lower and Upper are
// sort-key bounds in [Lower, Upper); AfterSeq applies to seq_asc. A nonempty
// Cursor replaces the moving position but must retain every query binding.
type RecordScanQuery struct {
	Collection RecordCollection
	Order      RecordScanOrder
	Lower      []byte
	Upper      []byte
	AfterSeq   RecordSequence
	Cursor     string
	Limit      int
}

// RecordScanResult carries the fixed high water of this scan round.
type RecordScanResult struct {
	HighSeq    RecordSequence
	Records    []StorageRecord
	NextCursor string
	HasMore    bool
}

// RecordFingerprint is the SHA-256 of the complete normalized batch: guards,
// layout, totals and every part hash in order.
type RecordFingerprint [sha256.Size]byte

// RecordPartRequest is one ordered, already encoded batch part. The metadata
// describes the whole batch and repeats on every call.
type RecordPartRequest struct {
	RequestID   RecordRequestID
	Fingerprint RecordFingerprint
	PartIndex   int
	PartCount   int
	OpCount     int
	TotalBytes  int64
	Guards      []RecordGuard
	Body        []byte
}

// PlannedBatch is the deterministic split of a complete operation sequence.
// Parts contain canonical internal encodings; the fingerprint covers guards,
// layout, totals and every part hash.
type PlannedBatch struct {
	RequestID   RecordRequestID
	Guards      []RecordGuard
	Fingerprint RecordFingerprint
	PartCount   int
	OpCount     int
	TotalBytes  int64
	Parts       [][]byte
}

// Part returns the typed request for one ordered frame.
func (p *PlannedBatch) Part(index int) (RecordPartRequest, error) {
	if p == nil || index < 0 || index >= len(p.Parts) {
		return RecordPartRequest{}, ErrRecordInvalid
	}
	return RecordPartRequest{
		RequestID: p.RequestID, Fingerprint: p.Fingerprint, PartIndex: index, PartCount: p.PartCount,
		OpCount: p.OpCount, TotalBytes: p.TotalBytes, Guards: p.Guards, Body: p.Parts[index],
	}, nil
}

// RecordCommitHead is the collection-level result; one head per collection
// named by an operation or guard. FirstSeq is omitted when Changed is zero.
type RecordCommitHead struct {
	Collection RecordCollection `json:"collection"`
	FirstSeq   RecordSequence   `json:"first_seq,omitempty"`
	HighSeq    RecordSequence   `json:"high_seq"`
	Changed    int              `json:"changed"`
}

// RecordCommitResult is both the synchronous reply and the bounded JSON receipt
// persisted with a committed batch.
type RecordCommitResult struct {
	RequestID RecordRequestID    `json:"request_id"`
	State     RecordCommitState  `json:"state"`
	NextPart  int                `json:"next_part"`
	Heads     []RecordCommitHead `json:"heads,omitempty"`
}

// ValidCollection applies the public collection grammar. It is deliberately
// narrower than the byte-length CHECK in the new tables.
func (c RecordCollection) Valid() bool {
	s := string(c)
	if len(s) < 1 || len(s) > RecordCollectionBytes || !(s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '_' || ch == '-' {
			continue
		}
		return false
	}
	return true
}

// ValidKey checks the logical record key bound and PostgreSQL text safety.
func (k RecordLogicalKey) Valid() bool {
	s := string(k)
	return len(s) >= 1 && len(s) <= RecordKeyBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// ValidRequestID bounds the caller-supplied idempotency identity.
func ValidRequestID(id RecordRequestID) bool {
	s := string(id)
	return len(s) >= 1 && len(s) <= 80 && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func (o RecordOpKind) valid() bool {
	return o >= RecordOpCheck && o <= RecordOpRemove
}

// ValidateOperation checks the closed operation shape and all decoded byte
// limits. The same validation runs on manager input and on stored part bodies.
func ValidateOperation(op RecordOperation) error {
	if !op.Collection.Valid() || !op.Key.Valid() || !op.Op.valid() || op.Expected < 0 {
		return ErrRecordInvalid
	}
	switch op.Op {
	case RecordOpPut:
		if op.SortKey == nil || op.Data == nil {
			return ErrRecordInvalid
		}
		if len(op.SortKey) > RecordSortKeyBytes || len(op.Data) > RecordValueBytes {
			return ErrQuota
		}
	case RecordOpCheck, RecordOpRemove:
		if op.SortKey != nil || op.Data != nil {
			return ErrRecordInvalid
		}
	}
	return nil
}

// NormalizeGuards sorts guards by collection and rejects duplicates. Sorting
// makes the fingerprint independent of guard order while preserving every
// high-water condition.
func NormalizeGuards(guards []RecordGuard) ([]RecordGuard, error) {
	if len(guards) > RecordCollections {
		return nil, ErrRecordInvalid
	}
	out := append([]RecordGuard(nil), guards...)
	for _, guard := range out {
		if !guard.Collection.Valid() || guard.ExpectedHighSeq < 0 {
			return nil, ErrRecordInvalid
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Collection < out[j].Collection })
	for i := 1; i < len(out); i++ {
		if out[i-1].Collection == out[i].Collection {
			return nil, ErrRecordInvalid
		}
	}
	return out, nil
}

// ParseRecordFingerprint decodes the canonical lowercase hexadecimal form used
// by the private command boundary.
func ParseRecordFingerprint(text string) (RecordFingerprint, error) {
	var out RecordFingerprint
	if len(text) != hex.EncodedLen(sha256.Size) {
		return out, ErrRecordInvalid
	}
	decoded, err := hex.DecodeString(text)
	if err != nil {
		return out, ErrRecordInvalid
	}
	copy(out[:], decoded)
	return out, nil
}

func (f RecordFingerprint) String() string { return hex.EncodeToString(f[:]) }

const (
	recordPartMagic  = "RCD1"
	recordPartHeader = 8
	recordOpFixed    = 1 + 1 + 1 + 8 + 2 + 4
)

// RecordOperationSize is the exact number of bytes EncodeRecordOperation emits.
// The caller has already validated op.
func RecordOperationSize(op RecordOperation) int {
	return recordOpFixed + len(op.Collection) + len(op.Key) + len(op.SortKey) + len(op.Data)
}

// EncodeRecordOperation appends one operation in the fixed internal binary
// encoding. Fixed-width integers and the absence of maps or optional encodings
// make the representation canonical without a JSON normalization pass.
func EncodeRecordOperation(dst []byte, op RecordOperation) ([]byte, error) {
	if err := ValidateOperation(op); err != nil {
		return dst, err
	}
	dst = append(dst, byte(op.Op), byte(len(op.Collection)))
	dst = append(dst, string(op.Collection)...)
	dst = append(dst, byte(len(op.Key)))
	dst = append(dst, string(op.Key)...)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(op.Expected))
	dst = append(dst, buf[:]...)
	binary.BigEndian.PutUint16(buf[:2], uint16(len(op.SortKey)))
	dst = append(dst, buf[:2]...)
	dst = append(dst, op.SortKey...)
	binary.BigEndian.PutUint32(buf[:4], uint32(len(op.Data)))
	dst = append(dst, buf[:4]...)
	dst = append(dst, op.Data...)
	return dst, nil
}

// EncodeRecordPart encodes one frame of at most RecordFrameOperations and
// RecordPartBodyBytes.
func EncodeRecordPart(ops []RecordOperation) ([]byte, error) {
	if len(ops) < 1 || len(ops) > RecordFrameOperations {
		return nil, ErrRecordInvalid
	}
	size := recordPartHeader
	for _, op := range ops {
		if err := ValidateOperation(op); err != nil {
			return nil, err
		}
		size += RecordOperationSize(op)
	}
	if size > RecordPartBodyBytes {
		return nil, ErrRecordInvalid
	}
	body := make([]byte, 0, size)
	body = append(body, recordPartMagic...)
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(len(ops)))
	body = append(body, buf[:]...)
	for _, op := range ops {
		var err error
		body, err = EncodeRecordOperation(body, op)
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// DecodeRecordPart validates and decodes a stored or received part. It rejects
// truncation, trailing bytes, invalid lengths and oversized frames.
func DecodeRecordPart(body []byte) ([]RecordOperation, error) {
	if len(body) < recordPartHeader || len(body) > RecordPartBodyBytes || string(body[:4]) != recordPartMagic {
		return nil, ErrRecordInvalid
	}
	count := int(binary.BigEndian.Uint32(body[4:8]))
	if count < 1 || count > RecordFrameOperations {
		return nil, ErrRecordInvalid
	}
	off := recordPartHeader
	ops := make([]RecordOperation, 0, count)
	for i := 0; i < count; i++ {
		op, next, err := decodeRecordOperation(body, off)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
		off = next
	}
	if off != len(body) || len(ops) != count {
		return nil, ErrRecordInvalid
	}
	return ops, nil
}

func decodeRecordOperation(body []byte, off int) (RecordOperation, int, error) {
	var op RecordOperation
	if len(body)-off < 2 {
		return op, 0, ErrRecordInvalid
	}
	op.Op = RecordOpKind(body[off])
	collectionLen := int(body[off+1])
	off += 2
	if collectionLen < 1 || len(body)-off < collectionLen+1 {
		return op, 0, ErrRecordInvalid
	}
	op.Collection = RecordCollection(body[off : off+collectionLen])
	off += collectionLen
	keyLen := int(body[off])
	off++
	if keyLen < 1 || len(body)-off < keyLen+8+2+4 {
		return op, 0, ErrRecordInvalid
	}
	op.Key = RecordLogicalKey(body[off : off+keyLen])
	off += keyLen
	op.Expected = RecordRevision(int64(binary.BigEndian.Uint64(body[off : off+8])))
	off += 8
	sortLen := int(binary.BigEndian.Uint16(body[off : off+2]))
	off += 2
	if sortLen > RecordSortKeyBytes || len(body)-off < sortLen+4 {
		return op, 0, ErrRecordInvalid
	}
	if sortLen > 0 {
		op.SortKey = body[off : off+sortLen]
	} else if op.Op == RecordOpPut {
		op.SortKey = make([]byte, 0)
	}
	off += sortLen
	dataLen := int(binary.BigEndian.Uint32(body[off : off+4]))
	off += 4
	if dataLen > RecordValueBytes || len(body)-off < dataLen {
		return op, 0, ErrRecordInvalid
	}
	if dataLen > 0 {
		op.Data = body[off : off+dataLen]
	} else if op.Op == RecordOpPut {
		op.Data = make([]byte, 0)
	}
	off += dataLen
	if err := ValidateOperation(op); err != nil {
		return RecordOperation{}, 0, err
	}
	return op, off, nil
}

// RecordBatchDigest hashes normalized guards, layout totals and the ordered
// 32-byte part hashes. partHashes is the concatenation of every SHA-256 digest.
func RecordBatchDigest(guards []RecordGuard, partCount, opCount int, totalBytes int64, partHashes []byte) (RecordFingerprint, error) {
	var out RecordFingerprint
	normalized, err := NormalizeGuards(guards)
	if err != nil || partCount < 1 || partCount > RecordBatchParts || opCount < 1 || opCount > RecordBatchOperations ||
		totalBytes < 1 || totalBytes > RecordBatchBytes || len(partHashes) != sha256.Size*partCount {
		return out, ErrRecordInvalid
	}
	h := sha256.New()
	h.Write([]byte("persona.records.batch.v1"))
	var buf [8]byte
	writeUint32 := func(v int) {
		binary.BigEndian.PutUint32(buf[:4], uint32(v))
		h.Write(buf[:4])
	}
	writeUint64 := func(v uint64) {
		binary.BigEndian.PutUint64(buf[:], v)
		h.Write(buf[:])
	}
	writeUint32(partCount)
	writeUint32(opCount)
	writeUint64(uint64(totalBytes))
	writeUint32(len(normalized))
	for _, guard := range normalized {
		h.Write([]byte{byte(len(guard.Collection))})
		h.Write([]byte(guard.Collection))
		writeUint64(uint64(guard.ExpectedHighSeq))
	}
	h.Write(partHashes)
	copy(out[:], h.Sum(nil))
	return out, nil
}
