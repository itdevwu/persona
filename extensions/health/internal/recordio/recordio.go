// Package recordio contains the Health slices' shared, deliberately small
// wrappers around the public structured-record RPCs. It owns no Health domain
// data: every collection name, key, DTO and index remains private to the slice
// that writes it.
//
//persona:layer application
package recordio

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Record is one decoded stored value. Seq is the host-assigned revision used
// both for compare-and-set and for the collection change order.
type Record struct {
	Key     string
	Seq     int64
	SortKey []byte
	Data    []byte
}

// IsConflict reports whether the host refused a compare-and-set or high-water
// guard. Callers re-read the affected aggregate and decide the domain outcome.
func IsConflict(err error) bool {
	var coded *ext.Error
	return errors.As(err, &coded) && coded.Code == "storage_conflict"
}

// ParseSeq decodes a host sequence.
func ParseSeq(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, ext.ErrRecordInvalid
	}
	return value, nil
}

// PutJSON marshals value and returns a put operation with the expected host
// revision. Zero means the key must not exist.
func PutJSON(collection, key string, expected int64, sortKey []byte, value any) (wire.RecordOperation, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return wire.RecordOperation{}, err
	}
	return ext.RecordPut(collection, key, expected, sortKey, data)
}

// PutRaw is PutJSON for an already encoded value.
func PutRaw(collection, key string, expected int64, sortKey, data []byte) (wire.RecordOperation, error) {
	return ext.RecordPut(collection, key, expected, sortKey, data)
}

// Remove deletes key only at expected revision.
func Remove(collection, key string, expected int64) wire.RecordOperation {
	return ext.RecordRemove(collection, key, expected)
}

// Check verifies expected revision without writing.
func Check(collection, key string, expected int64) wire.RecordOperation {
	return ext.RecordCheck(collection, key, expected)
}

// GetMany reads keys in bounded request chunks and returns only found records.
func GetMany(ctx context.Context, hub *ext.Hub, collection string, keys []string) (map[string]Record, error) {
	out, _, err := ReadMany(ctx, hub, collection, keys)
	return out, err
}

// ReadMany is GetMany plus the collection high sequence from the final read.
// The host's point-read result is a snapshot per request; callers that need one
// coherent multi-key transactional basis add a high-water guard at commit.
func ReadMany(ctx context.Context, hub *ext.Hub, collection string, keys []string) (map[string]Record, int64, error) {
	out := make(map[string]Record, len(keys))
	var high int64
	for len(keys) > 0 {
		n := min(len(keys), ext.RecordGetKeys)
		batch := keys[:n]
		result, err := hub.RecordsGet(ctx, wire.RecordsGetParams{Collection: collection, Keys: batch})
		if err != nil {
			return nil, 0, err
		}
		high, err = ParseSeq(result.HighSeq)
		if err != nil {
			return nil, 0, err
		}
		if result.Consumed < 1 || result.Consumed > len(batch) || result.Consumed > len(result.Results) {
			return nil, 0, ext.ErrRecordInvalid
		}
		for _, lookup := range result.Results[:result.Consumed] {
			record, err := DecodeLookup(lookup)
			if err != nil {
				return nil, 0, err
			}
			if record != nil {
				out[lookup.Key] = *record
			}
		}
		keys = keys[result.Consumed:]
	}
	return out, high, nil
}

// Get returns one record.
func Get(ctx context.Context, hub *ext.Hub, collection, key string) (Record, bool, error) {
	records, err := GetMany(ctx, hub, collection, []string{key})
	if err != nil {
		return Record{}, false, err
	}
	record, ok := records[key]
	return record, ok, nil
}

// DecodeLookup validates and decodes one point-read result.
func DecodeLookup(lookup wire.RecordLookup) (*Record, error) {
	if !lookup.Found || lookup.Record == nil {
		return nil, nil
	}
	seq, err := ParseSeq(lookup.Record.Seq)
	if err != nil || seq <= 0 {
		return nil, ext.ErrRecordInvalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(lookup.Record.DataB64)
	if err != nil {
		return nil, err
	}
	sortKey, err := base64.StdEncoding.Strict().DecodeString(lookup.Record.SortKeyB64)
	if err != nil {
		return nil, err
	}
	return &Record{Key: lookup.Key, Seq: seq, SortKey: sortKey, Data: data}, nil
}

// DecodeRecord decodes one scan result.
func DecodeRecord(record wire.StorageRecord) (Record, error) {
	seq, err := ParseSeq(record.Seq)
	if err != nil || seq <= 0 {
		return Record{}, ext.ErrRecordInvalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(record.DataB64)
	if err != nil {
		return Record{}, err
	}
	sortKey, err := base64.StdEncoding.Strict().DecodeString(record.SortKeyB64)
	if err != nil {
		return Record{}, err
	}
	return Record{Key: record.Key, Seq: seq, SortKey: sortKey, Data: data}, nil
}

// scanConflictRestarts bounds full restarts of a sorted scan after a concurrent
// write invalidates its cursor snapshot.
const scanConflictRestarts = 3

// Scan reads every record matching the parameters, following host cursors.
// Limit is the host page size; zero uses the SDK maximum. HighSeq is the first
// page's snapshot high water.
func Scan(ctx context.Context, hub *ext.Hub, params wire.RecordsScanParams) ([]Record, int64, error) {
	var out []Record
	high, err := ScanEach(ctx, hub, params,
		func() { out = nil },
		func(record Record) (bool, error) {
			out = append(out, record)
			return true, nil
		})
	if err != nil {
		return nil, 0, err
	}
	return out, high, nil
}

// ScanEach pages through a scan and visits decoded records in host order. The
// visitor returns false to stop successfully without requesting another page.
// For a sorted scan, storage_conflict invalidates the cursor snapshot; ScanEach
// then calls reset, which must discard every result from the failed attempt,
// and restarts from the original cursor with bounded retries. HighSeq comes
// from the first page of the successful attempt and is zero when the host omits
// it.
func ScanEach(
	ctx context.Context, hub *ext.Hub, params wire.RecordsScanParams,
	reset func(), visit func(Record) (keepGoing bool, err error),
) (int64, error) {
	if params.Limit <= 0 || params.Limit > ext.RecordScanLimit {
		params.Limit = ext.RecordScanLimit
	}
	initial := params
	restarts := 0

attempt:
	for {
		params = initial
		var high int64
		for {
			page, err := hub.RecordsScan(ctx, params)
			if err != nil {
				sorted := params.Order == "sort_asc" || params.Order == "sort_desc"
				if sorted && IsConflict(err) && restarts < scanConflictRestarts {
					restarts++
					if reset != nil {
						reset()
					}
					continue attempt
				}
				return 0, err
			}
			if high == 0 {
				high, err = ParseSeq(page.HighSeq)
				if err != nil {
					return 0, err
				}
			}
			for i := range page.Records {
				record, err := DecodeRecord(page.Records[i])
				if err != nil {
					return 0, err
				}
				keepGoing, err := visit(record)
				if err != nil {
					return 0, err
				}
				if !keepGoing {
					return high, nil
				}
			}
			if !page.HasMore {
				return high, nil
			}
			if page.NextCursor == "" || page.NextCursor == params.Cursor {
				return 0, ext.ErrRecordInvalid
			}
			params.Cursor = page.NextCursor
		}
	}
}

// Commit atomically applies ops. guards may pin collection high water marks.
// The caller owns retry/reconciliation after an unknown result; this function
// deliberately creates a fresh request ID for each call.
func Commit(ctx context.Context, hub *ext.Hub, ops []wire.RecordOperation, guards ...wire.RecordGuard) error {
	_, err := CommitWithResult(ctx, hub, ops, guards...)
	return err
}

// CommitWithResult is Commit plus the final host result, including collection
// high-water heads.
func CommitWithResult(ctx context.Context, hub *ext.Hub, ops []wire.RecordOperation, guards ...wire.RecordGuard) (wire.RecordsCommitResult, error) {
	if len(ops) == 0 {
		return wire.RecordsCommitResult{}, nil
	}
	request, err := hub.StorageRequest(ctx)
	if err != nil {
		return wire.RecordsCommitResult{}, err
	}
	return hub.RecordsCommit(ctx, ext.RecordBatch{RequestID: request.RequestID, Ops: ops, Guards: guards})
}
