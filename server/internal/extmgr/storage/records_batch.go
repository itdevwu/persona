package storage

import (
	"crypto/sha256"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

const recordPartHeaderBytes = 8

// PlannedRecordBatch keeps the manager's planner result name while the typed
// shape belongs to the shared contract package.
type PlannedRecordBatch = proto.PlannedBatch

// PlanRecordBatch validates the complete batch before any bytes are uploaded.
// An extension's import planner can therefore reject an oversized request
// without moving its business anchor, and the SDK can reuse the same split.
func PlanRecordBatch(requestID string, guards []extension.RecordGuard, ops []extension.RecordOperation) (*PlannedRecordBatch, error) {
	if _, err := requestTime(requestID); err != nil {
		return nil, err
	}
	normalizedGuards, err := extension.NormalizeGuards(guards)
	if err != nil {
		return nil, MapRecordError(err)
	}
	if len(ops) < 1 {
		return nil, ErrInvalid
	}
	if len(ops) > extension.RecordBatchOperations {
		return nil, ErrQuota
	}
	collections := make(map[extension.RecordCollection]struct{}, len(ops)+len(normalizedGuards))
	for _, guard := range normalizedGuards {
		collections[guard.Collection] = struct{}{}
	}
	seen := make(map[recordOperationKey]struct{}, len(ops))
	for _, op := range ops {
		if err := extension.ValidateOperation(op); err != nil {
			return nil, MapRecordError(err)
		}
		collections[op.Collection] = struct{}{}
		key := recordOperationKey{op.Collection, op.Key}
		if _, duplicate := seen[key]; duplicate {
			return nil, ErrInvalid
		}
		seen[key] = struct{}{}
	}
	if len(collections) > extension.RecordCollections {
		return nil, ErrQuota
	}

	groups := make([][]extension.RecordOperation, 0, len(ops)/extension.RecordFrameOperations+1)
	current := make([]extension.RecordOperation, 0, extension.RecordFrameOperations)
	currentBytes := 0
	flush := func() {
		if len(current) == 0 {
			return
		}
		groups = append(groups, current)
		current = make([]extension.RecordOperation, 0, extension.RecordFrameOperations)
		currentBytes = 0
	}
	for _, op := range ops {
		size := extension.RecordOperationSize(op)
		if len(current) >= extension.RecordFrameOperations ||
			len(current) > 0 && recordPartHeaderBytes+currentBytes+size > extension.RecordPartBodyBytes {
			flush()
		}
		current = append(current, op)
		currentBytes += size
	}
	flush()
	if len(groups) > extension.RecordBatchParts {
		return nil, ErrQuota
	}

	parts := make([][]byte, len(groups))
	hashes := make([]byte, 0, sha256.Size*len(groups))
	totalBytes := int64(0)
	for i, group := range groups {
		body, err := extension.EncodeRecordPart(group)
		if err != nil {
			return nil, MapRecordError(err)
		}
		parts[i] = body
		totalBytes += int64(len(body))
		hash := sha256.Sum256(body)
		hashes = append(hashes, hash[:]...)
	}
	if totalBytes > extension.RecordBatchBytes {
		return nil, ErrQuota
	}
	fingerprint, err := extension.RecordBatchDigest(normalizedGuards, len(parts), len(ops), totalBytes, hashes)
	if err != nil {
		return nil, MapRecordError(err)
	}
	return &PlannedRecordBatch{
		RequestID: extension.RecordRequestID(requestID), Guards: normalizedGuards, Fingerprint: fingerprint,
		PartCount: len(parts), OpCount: len(ops), TotalBytes: totalBytes, Parts: parts,
	}, nil
}

type recordOperationKey struct {
	collection extension.RecordCollection
	key        extension.RecordLogicalKey
}
