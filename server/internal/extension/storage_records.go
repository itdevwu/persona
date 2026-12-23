package extension

import "github.com/nwverse/persona/server/internal/proto"

// RecordStore's typed commands live in internal/proto, the existing hub-shared
// contract package. The aliases and forwarding helpers below keep the boundary
// next to StorageScope without adding application-package record shapes to the
// domain ratchet or a new package to the hub dependency allowlist.

const (
	RecordCollectionBytes     = proto.RecordCollectionBytes
	RecordKeyBytes            = proto.RecordKeyBytes
	RecordSortKeyBytes        = proto.RecordSortKeyBytes
	RecordValueBytes          = proto.RecordValueBytes
	RecordGetKeys             = proto.RecordGetKeys
	RecordScanLimit           = proto.RecordScanLimit
	RecordResponseBytes       = proto.RecordResponseBytes
	RecordFrameOperations     = proto.RecordFrameOperations
	RecordPartBodyBytes       = proto.RecordPartBodyBytes
	RecordBatchParts          = proto.RecordBatchParts
	RecordBatchOperations     = proto.RecordBatchOperations
	RecordBatchBytes          = proto.RecordBatchBytes
	RecordStagingBatches      = proto.RecordStagingBatches
	RecordStagingSpaceBytes   = proto.RecordStagingSpaceBytes
	RecordStagingManagerBytes = proto.RecordStagingManagerBytes
	RecordSpaceBytes          = proto.RecordSpaceBytes
	RecordManagerBytes        = proto.RecordManagerBytes
	RecordReceiptLifetime     = proto.RecordReceiptLifetime
	RecordCollections         = proto.RecordCollections
)

var (
	ErrRecordInvalid  = proto.ErrRecordInvalid
	ErrRecordConflict = proto.ErrRecordConflict
	ErrRecordExpired  = proto.ErrRecordExpired
	ErrRecordCursor   = proto.ErrRecordCursor
)

type (
	RecordCollection   = proto.RecordCollection
	RecordLogicalKey   = proto.RecordLogicalKey
	RecordRequestID    = proto.RecordRequestID
	RecordRevision     = proto.RecordRevision
	RecordSequence     = proto.RecordSequence
	RecordOpKind       = proto.RecordOpKind
	RecordScanOrder    = proto.RecordScanOrder
	RecordCommitState  = proto.RecordCommitState
	RecordOperation    = proto.RecordOperation
	RecordGuard        = proto.RecordGuard
	StorageRecord      = proto.StorageRecord
	RecordLookup       = proto.RecordLookup
	RecordGetQuery     = proto.RecordGetQuery
	RecordGetResult    = proto.RecordGetResult
	RecordScanQuery    = proto.RecordScanQuery
	RecordScanResult   = proto.RecordScanResult
	RecordFingerprint  = proto.RecordFingerprint
	RecordPartRequest  = proto.RecordPartRequest
	RecordCommitHead   = proto.RecordCommitHead
	RecordCommitResult = proto.RecordCommitResult
)

const (
	RecordOpCheck  = proto.RecordOpCheck
	RecordOpPut    = proto.RecordOpPut
	RecordOpRemove = proto.RecordOpRemove

	RecordScanSortAsc  = proto.RecordScanSortAsc
	RecordScanSortDesc = proto.RecordScanSortDesc
	RecordScanSeqAsc   = proto.RecordScanSeqAsc

	RecordCommitStaging   = proto.RecordCommitStaging
	RecordCommitCommitted = proto.RecordCommitCommitted
)

// ValidRequestID bounds the caller-supplied idempotency identity.
func ValidRequestID(id RecordRequestID) bool { return proto.ValidRequestID(id) }

// ValidateOperation checks one closed operation shape and its byte limits.
func ValidateOperation(op RecordOperation) error {
	return recordQuotaError(proto.ValidateOperation(op))
}

// NormalizeGuards sorts and deduplicates high-water conditions.
func NormalizeGuards(guards []RecordGuard) ([]RecordGuard, error) {
	return proto.NormalizeGuards(guards)
}

// ParseRecordFingerprint decodes the canonical hexadecimal digest.
func ParseRecordFingerprint(text string) (RecordFingerprint, error) {
	return proto.ParseRecordFingerprint(text)
}

// RecordOperationSize is the exact canonical encoded size of op.
func RecordOperationSize(op RecordOperation) int { return proto.RecordOperationSize(op) }

// EncodeRecordOperation appends one canonical operation encoding.
func EncodeRecordOperation(dst []byte, op RecordOperation) ([]byte, error) {
	return proto.EncodeRecordOperation(dst, op)
}

// EncodeRecordPart encodes one bounded frame.
func EncodeRecordPart(ops []RecordOperation) ([]byte, error) {
	body, err := proto.EncodeRecordPart(ops)
	return body, recordQuotaError(err)
}

// DecodeRecordPart validates and decodes one bounded frame.
func DecodeRecordPart(body []byte) ([]RecordOperation, error) {
	ops, err := proto.DecodeRecordPart(body)
	return ops, recordQuotaError(err)
}

func recordQuotaError(err error) error {
	if err == proto.ErrQuota {
		return ErrStorageQuota
	}
	return err
}

// RecordBatchDigest binds guards, layout, totals and ordered part hashes.
func RecordBatchDigest(guards []RecordGuard, partCount, opCount int, totalBytes int64, partHashes []byte) (RecordFingerprint, error) {
	return proto.RecordBatchDigest(guards, partCount, opCount, totalBytes, partHashes)
}
