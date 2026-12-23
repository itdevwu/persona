package storage

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// ValidateRecordRequest applies the same timestamp window as KV request IDs.
// The database stores the exact first-seen expiry; this check rejects an old
// operation number even after its row was reclaimed.
func ValidateRecordRequest(requestID string, now time.Time) error {
	created, err := requestTime(requestID)
	if err != nil {
		return err
	}
	if created.After(now.Add(ClockSkew)) {
		return ErrInvalid
	}
	if created.Before(now.Add(-ReceiptLifetime)) {
		return ErrExpired
	}
	return nil
}

// ValidateRecordGet checks the bounded point-read command before it reaches
// the database. Keys stay in request order and may not repeat.
func ValidateRecordGet(query extension.RecordGetQuery) error {
	if !query.Collection.Valid() || len(query.Keys) < 1 || len(query.Keys) > extension.RecordGetKeys {
		return ErrInvalid
	}
	seen := make(map[extension.RecordLogicalKey]struct{}, len(query.Keys))
	for _, key := range query.Keys {
		if !key.Valid() {
			return ErrInvalid
		}
		if _, exists := seen[key]; exists {
			return ErrInvalid
		}
		seen[key] = struct{}{}
	}
	return nil
}

// ValidateRecordScan checks order-specific bounds. Cursor binding is verified
// by the database alongside the authenticated space and snapshot high water.
func ValidateRecordScan(query extension.RecordScanQuery) error {
	if !query.Collection.Valid() || !query.Order.Valid() || query.Limit < 1 || query.Limit > extension.RecordScanLimit ||
		len(query.Lower) > extension.RecordSortKeyBytes || len(query.Upper) > extension.RecordSortKeyBytes || query.AfterSeq < 0 {
		return ErrInvalid
	}
	if query.Order == extension.RecordScanSeqAsc {
		if query.Lower != nil || query.Upper != nil {
			return ErrInvalid
		}
	} else if query.AfterSeq != 0 {
		return ErrInvalid
	}
	return nil
}

// MapRecordError translates the shared database boundary into the existing
// extension storage error vocabulary. Unknown commit outcomes stay unknown:
// callers must retry the same operation number, never substitute a new one.
func MapRecordError(err error) error {
	if err == nil {
		return nil
	}
	var unknown *extension.CommitUnknownError
	switch {
	case errors.As(err, &unknown):
		return ErrUnknown
	case errors.Is(err, extension.ErrRecordInvalid):
		return ErrInvalid
	case errors.Is(err, extension.ErrRecordConflict), errors.Is(err, extension.ErrRecordCursor):
		return ErrConflict
	case errors.Is(err, extension.ErrRecordExpired):
		return ErrExpired
	case errors.Is(err, extension.ErrStorageQuota):
		return ErrQuota
	case errors.Is(err, extension.ErrStorageScope):
		return ErrStale
	case errors.Is(err, extension.ErrStorageDenied):
		return ErrDenied
	default:
		return err
	}
}
