package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

// recordInitializationRefs returns manager-generated stable data pseudonyms. The storage key is deliberately not an
// installation timestamp: explicit restore rebinds the same stable space, so plugin business keys remain readable.
// These values are not the current installation generation (db.ExtensionInstallationScope / quickInstallation), the
// phone-visible deviceRelayInstallationID, or the process run checked by the RecordStore; each has its own lifetime.
func recordInitializationRefs(managerID, storageKey string) (ownerRef, installationRef string) {
	if managerID == "" {
		managerID = "local"
	}
	owner := sha256.Sum256([]byte("persona-records-owner/v1\x00" + managerID))
	ownerRef = hex.EncodeToString(owner[:])
	installation := sha256.Sum256([]byte("persona-records-installation/v1\x00" + ownerRef + "\x00" + storageKey))
	return ownerRef, hex.EncodeToString(installation[:])
}

type businessRecordStorage interface {
	ExtensionRecordsGet(context.Context, extension.StorageScope, extension.RecordGetQuery) (extension.RecordGetResult, error)
	ExtensionRecordsScan(context.Context, extension.StorageScope, extension.RecordScanQuery) (extension.RecordScanResult, error)
	ExtensionRecordsCommitPart(context.Context, extension.StorageScope, extension.RecordPartRequest) (extension.RecordCommitResult, error)
}

// recordsCall is the only public dispatch for structured records. The method,
// exact collection grants, installation epoch, grant digest and active run are
// checked before the database receives a typed command. Request bodies never
// choose a space, installation, SQL statement or partition.
func (ps *extensions) recordsCall(ctx context.Context, p *extension.Extension, method string, params json.RawMessage) (any, error) {
	if ps.h == nil {
		return nil, storeError(ctx, storage.ErrUnavailable)
	}
	backend, ok := ps.h.opts.Store.(businessRecordStorage)
	if !ok {
		return nil, storeError(ctx, storage.ErrUnavailable)
	}
	scope, err := ps.storageScope(p, host.InvocationRun(ctx))
	if err != nil || scope.Granted == nil {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	if err := wire.ValidateParams(method, params); err != nil {
		return nil, storeError(ctx, storage.ErrInvalid)
	}

	write := method == "storage.records.commit"
	if write && !ps.h.healthFormalCallAllowed(ctx, p, true) {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	release, err := ps.storageGate.Acquire(ctx, scope.Plugin, write)
	if err != nil {
		return nil, storeError(ctx, storage.MapRecordError(err))
	}
	defer release()
	timeout := 5 * time.Second
	if write {
		// The final part can publish thousands of rows in one transaction.
		timeout = 30 * time.Second
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var result any
	switch method {
	case "storage.records.get":
		var in wire.RecordsGetParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		if !scope.Granted.AllowsRecord(extension.RecordCollection(in.Collection)) {
			return nil, storeError(ctx, storage.ErrDenied)
		}
		query := extension.RecordGetQuery{Collection: extension.RecordCollection(in.Collection)}
		for _, key := range in.Keys {
			query.Keys = append(query.Keys, extension.RecordLogicalKey(key))
		}
		if err := storage.ValidateRecordGet(query); err != nil {
			return nil, storeError(ctx, err)
		}
		value, err := backend.ExtensionRecordsGet(call, scope, query)
		if err != nil {
			return nil, storeError(ctx, storage.MapRecordError(err))
		}
		result = recordGetWire(value)
	case "storage.records.scan":
		var in wire.RecordsScanParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		if !scope.Granted.AllowsRecord(extension.RecordCollection(in.Collection)) {
			return nil, storeError(ctx, storage.ErrDenied)
		}
		query, err := recordScanQuery(in)
		if err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		if err := storage.ValidateRecordScan(query); err != nil {
			return nil, storeError(ctx, err)
		}
		value, err := backend.ExtensionRecordsScan(call, scope, query)
		if err != nil {
			return nil, storeError(ctx, storage.MapRecordError(err))
		}
		result = recordScanWire(value)
	case "storage.records.commit":
		var in wire.RecordsCommitParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		req, err := recordCommitRequest(in, scope.Granted)
		if err != nil {
			return nil, storeError(ctx, err)
		}
		if !recordGuardsAllowed(scope.Granted, req.Guards) {
			return nil, storeError(ctx, storage.ErrDenied)
		}
		if err := storage.ValidateRecordRequest(in.RequestID, time.Now()); err != nil {
			return nil, storeError(ctx, err)
		}
		value, err := backend.ExtensionRecordsCommitPart(call, scope, req)
		if err != nil {
			return nil, storeError(ctx, storage.MapRecordError(err))
		}
		result = recordCommitWire(value)
	default:
		return nil, storeError(ctx, storage.ErrInvalid)
	}
	encoded, err := json.Marshal(result)
	if err != nil || wire.ValidateResult(method, encoded) != nil {
		return nil, storeError(ctx, storage.ErrCorrupt)
	}
	return result, nil
}

func recordScanQuery(in wire.RecordsScanParams) (extension.RecordScanQuery, error) {
	query := extension.RecordScanQuery{
		Collection: extension.RecordCollection(in.Collection), Order: extension.RecordScanOrder(in.Order),
		Cursor: in.Cursor, Limit: in.Limit,
	}
	var err error
	if in.LowerB64 != "" {
		if query.Lower, err = decodeRecordWireBytes(in.LowerB64, extension.RecordSortKeyBytes); err != nil {
			return query, err
		}
	}
	if in.UpperB64 != "" {
		if query.Upper, err = decodeRecordWireBytes(in.UpperB64, extension.RecordSortKeyBytes); err != nil {
			return query, err
		}
	}
	if in.AfterSeq != "" {
		if query.AfterSeq, err = parseRecordWireSequence(in.AfterSeq); err != nil {
			return query, err
		}
	}
	return query, nil
}

func recordCommitRequest(in wire.RecordsCommitParams, grant *extension.StoragePermission) (extension.RecordPartRequest, error) {
	fingerprint, err := extension.ParseRecordFingerprint(in.Fingerprint)
	if err != nil {
		return extension.RecordPartRequest{}, storage.MapRecordError(err)
	}
	guards := make([]extension.RecordGuard, 0, len(in.Guards))
	for _, guard := range in.Guards {
		seq, err := parseRecordWireSequence(guard.ExpectedHighSeq)
		if err != nil {
			return extension.RecordPartRequest{}, storage.ErrInvalid
		}
		guards = append(guards, extension.RecordGuard{
			Collection: extension.RecordCollection(guard.Collection), ExpectedHighSeq: seq,
		})
	}
	guards, err = extension.NormalizeGuards(guards)
	if err != nil {
		return extension.RecordPartRequest{}, storage.MapRecordError(err)
	}
	ops := make([]extension.RecordOperation, 0, len(in.Ops))
	for _, op := range in.Ops {
		expected, err := parseRecordWireSequence(op.ExpectedRevision)
		if err != nil {
			return extension.RecordPartRequest{}, storage.ErrInvalid
		}
		item := extension.RecordOperation{
			Collection: extension.RecordCollection(op.Collection), Key: extension.RecordLogicalKey(op.Key), Expected: extension.RecordRevision(expected),
		}
		switch op.Op {
		case "check":
			item.Op = extension.RecordOpCheck
			if op.SortKeyB64 != nil || op.DataB64 != nil {
				return extension.RecordPartRequest{}, storage.ErrInvalid
			}
		case "put":
			item.Op = extension.RecordOpPut
			if op.SortKeyB64 == nil || op.DataB64 == nil {
				return extension.RecordPartRequest{}, storage.ErrInvalid
			}
			if item.SortKey, err = decodeRecordWireBytes(*op.SortKeyB64, extension.RecordSortKeyBytes); err != nil {
				return extension.RecordPartRequest{}, storage.ErrInvalid
			}
			if item.Data, err = decodeRecordWireBytes(*op.DataB64, extension.RecordValueBytes); err != nil {
				return extension.RecordPartRequest{}, storage.ErrInvalid
			}
		case "remove":
			item.Op = extension.RecordOpRemove
			if op.SortKeyB64 != nil || op.DataB64 != nil {
				return extension.RecordPartRequest{}, storage.ErrInvalid
			}
		default:
			return extension.RecordPartRequest{}, storage.ErrInvalid
		}
		if !grant.AllowsRecord(item.Collection) {
			return extension.RecordPartRequest{}, storage.ErrDenied
		}
		if err := extension.ValidateOperation(item); err != nil {
			return extension.RecordPartRequest{}, storage.MapRecordError(err)
		}
		ops = append(ops, item)
	}
	body, err := extension.EncodeRecordPart(ops)
	if err != nil {
		return extension.RecordPartRequest{}, storage.MapRecordError(err)
	}
	return extension.RecordPartRequest{
		RequestID: extension.RecordRequestID(in.RequestID), Fingerprint: fingerprint,
		PartIndex: in.PartIndex, PartCount: in.PartCount, OpCount: in.OpCount, TotalBytes: in.TotalBytes,
		Guards: guards, Body: body,
	}, nil
}

func recordGuardsAllowed(grant *extension.StoragePermission, guards []extension.RecordGuard) bool {
	for _, guard := range guards {
		if !grant.AllowsRecord(guard.Collection) {
			return false
		}
	}
	return true
}

func parseRecordWireSequence(text string) (extension.RecordSequence, error) {
	if text == "" || text != "0" && strings.HasPrefix(text, "0") {
		return 0, extension.ErrRecordInvalid
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < 0 || strconv.FormatInt(value, 10) != text {
		return 0, extension.ErrRecordInvalid
	}
	return extension.RecordSequence(value), nil
}

func decodeRecordWireBytes(text string, limit int) ([]byte, error) {
	if len(text) > base64.StdEncoding.EncodedLen(limit) {
		return nil, extension.ErrRecordInvalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || base64.StdEncoding.EncodeToString(data) != text || len(data) > limit {
		return nil, extension.ErrRecordInvalid
	}
	return data, nil
}

func recordWire(item extension.StorageRecord) wire.StorageRecord {
	return wire.StorageRecord{
		Key: string(item.Key), Revision: strconv.FormatInt(int64(item.Revision), 10),
		Seq:        strconv.FormatInt(int64(item.Seq), 10),
		SortKeyB64: base64.StdEncoding.EncodeToString(item.SortKey),
		DataB64:    base64.StdEncoding.EncodeToString(item.Data),
	}
}

func recordGetWire(value extension.RecordGetResult) wire.RecordsGetResult {
	out := wire.RecordsGetResult{HighSeq: strconv.FormatInt(int64(value.HighSeq), 10), Consumed: value.Consumed}
	out.Results = make([]wire.RecordLookup, 0, len(value.Results))
	for _, lookup := range value.Results {
		item := wire.RecordLookup{Key: string(lookup.Key), Found: lookup.Found}
		if lookup.Record != nil {
			record := recordWire(*lookup.Record)
			item.Record = &record
		}
		out.Results = append(out.Results, item)
	}
	return out
}

func recordScanWire(value extension.RecordScanResult) wire.RecordsScanResult {
	out := wire.RecordsScanResult{
		HighSeq: strconv.FormatInt(int64(value.HighSeq), 10), NextCursor: value.NextCursor, HasMore: value.HasMore,
		Records: make([]wire.StorageRecord, 0, len(value.Records)),
	}
	for _, item := range value.Records {
		out.Records = append(out.Records, recordWire(item))
	}
	return out
}

func recordCommitWire(value extension.RecordCommitResult) wire.RecordsCommitResult {
	out := wire.RecordsCommitResult{RequestID: string(value.RequestID), State: string(value.State), NextPart: value.NextPart}
	for _, head := range value.Heads {
		item := wire.RecordCommitHead{
			Collection: string(head.Collection), HighSeq: strconv.FormatInt(int64(head.HighSeq), 10), Changed: head.Changed,
		}
		if head.FirstSeq > 0 {
			item.FirstSeq = strconv.FormatInt(int64(head.FirstSeq), 10)
		}
		out.Heads = append(out.Heads, item)
	}
	return out
}
