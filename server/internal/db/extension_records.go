package db

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
)

const moduleRecordRun = "builtin-module"

var moduleRecordEpoch = time.Unix(0, 0).UTC()

// normalizeModuleRecordScope pins a built-in module's identity fields. A module space has no plugin installation
// epoch or guest runtime; the manager and module ids alone select it. Extension scopes pass through unchanged.
func normalizeModuleRecordScope(scope extension.StorageScope) extension.StorageScope {
	if scope.ModuleID == "" {
		return scope
	}
	scope.Plugin = "module:" + scope.ModuleID
	scope.PublicID = scope.ModuleID
	scope.InstalledAt = moduleRecordEpoch
	scope.UpdatedAt = moduleRecordEpoch
	scope.Run = moduleRecordRun
	return scope
}

// moduleRecordSpaceID is deterministic and within the storage-space id bound. The manager id keeps two managers
// that share a database apart even though their module ids are the same.
func moduleRecordSpaceID(scope extension.StorageScope) string {
	digest := sha256.Sum256([]byte("persona.module.records/v1\x00" + scope.ManagerID + "\x00" + scope.ModuleID))
	return "module-" + base64.RawURLEncoding.EncodeToString(digest[:])
}

func moduleRecordExtensionKey(scope extension.StorageScope) string {
	return "module:" + scope.ManagerID + ":" + scope.ModuleID
}

// recordReadTx opens a repeatable-read snapshot and validates the exact
// installation epoch, grant content and active runtime in the same snapshot as
// the space lookup. It takes no row lock, so a large scan does not block writes.
func (d *DB) recordReadTx(ctx context.Context, scope extension.StorageScope) (pgx.Tx, string, error) {
	if err := validateRecordScope(scope); err != nil {
		return nil, "", err
	}
	tx, err := d.pool.BeginTx(WithRole(ctx, PoolExtension), pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, "", err
	}
	if scope.ModuleID != "" {
		// A module's first read may precede its first write and therefore its space row. Reads against the
		// deterministic id simply see no heads or records; the first commit creates and locks the space.
		return tx, moduleRecordSpaceID(scope), nil
	}
	var spaceID, run string
	err = scanStorageOwner(tx.QueryRow(ctx, storageOwnerSQL+`, s.id, s.runtime FROM plugins p
		JOIN extension_storage_spaces s ON s.plugin=p.id AND s.installed_at=p.installed_at AND NOT s.retained
		WHERE p.id=$1`, scope.Plugin), scope, &spaceID, &run)
	if errors.Is(err, pgx.ErrNoRows) {
		err = extension.ErrStorageScope
	}
	if err != nil {
		storageRollback(tx)
		return nil, "", err
	}
	if run != scope.Run {
		storageRollback(tx)
		return nil, "", extension.ErrStorageScope
	}
	return tx, spaceID, nil
}

func validateRecordScope(scope extension.StorageScope) error {
	if scope.ModuleID != "" {
		if scope.ManagerID == "" || scope.Granted == nil || scope.Start || scope.Owner {
			return extension.ErrStorageDenied
		}
		return nil
	}
	if scope.Plugin == "" || scope.PublicID == "" || scope.Run == "" || scope.InstalledAt.IsZero() ||
		scope.Granted == nil || scope.Start || scope.Owner {
		return extension.ErrStorageDenied
	}
	return nil
}

func recordGrantDigest(scope extension.StorageScope) [sha256.Size]byte {
	raw, _ := json.Marshal(scope.Granted)
	return sha256.Sum256(raw)
}

// lockRecordSpace revalidates the installation and locks its active space for
// the final commit. The space row serializes all structured writes for one
// installation from validation through commit, so sequence order is commit
// order and expected revisions cannot race.
func lockRecordSpace(ctx context.Context, tx pgx.Tx, scope extension.StorageScope) (string, error) {
	if scope.ModuleID != "" {
		return lockModuleRecordSpace(ctx, tx, scope)
	}
	if err := storageOwner(ctx, tx, scope, false); err != nil {
		return "", err
	}
	var spaceID, run string
	err := tx.QueryRow(ctx, `SELECT id,runtime FROM extension_storage_spaces
		WHERE plugin=$1 AND installed_at=$2 AND NOT retained FOR UPDATE`,
		scope.Plugin, scope.InstalledAt).Scan(&spaceID, &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", extension.ErrStorageScope
	}
	if err != nil {
		return "", err
	}
	if run != scope.Run {
		return "", extension.ErrStorageScope
	}
	return spaceID, nil
}

// lockModuleRecordSpace creates the module's deterministic space on its first write and locks it like an
// installation space. plugin stays NULL and installed_at NULL, which the existing space CHECK permits; retained
// stays false, so extension listing, restore and purge paths never mistake it for an uninstalled extension.
func lockModuleRecordSpace(ctx context.Context, tx pgx.Tx, scope extension.StorageScope) (string, error) {
	spaceID, extensionKey := moduleRecordSpaceID(scope), moduleRecordExtensionKey(scope)
	tag, err := tx.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,state)
		VALUES($1,NULL,$2,'{}'::jsonb) ON CONFLICT (id) DO NOTHING`, spaceID, extensionKey)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 1 {
		if err := checkStorageBudget(ctx, tx); err != nil {
			return "", err
		}
	}
	var storedKey string
	err = tx.QueryRow(ctx, `SELECT extension_key FROM extension_storage_spaces
		WHERE id=$1 AND plugin IS NULL AND installed_at IS NULL AND NOT retained FOR UPDATE`, spaceID).Scan(&storedKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", extension.ErrStorageScope
	}
	if err != nil {
		return "", err
	}
	if storedKey != extensionKey {
		return "", extension.ErrStorageScope
	}
	return spaceID, nil
}

// ExtensionRecordsGet reads an ordered key prefix. Missing keys are explicit
// lookups and a nonexistent collection reports high sequence zero without
// creating a head.
func (d *DB) ExtensionRecordsGet(ctx context.Context, scope extension.StorageScope, query extension.RecordGetQuery) (extension.RecordGetResult, error) {
	scope = normalizeModuleRecordScope(scope)
	if !query.Collection.Valid() || len(query.Keys) < 1 || len(query.Keys) > extension.RecordGetKeys {
		return extension.RecordGetResult{}, extension.ErrRecordInvalid
	}
	keys := make([]string, len(query.Keys))
	seen := make(map[string]struct{}, len(query.Keys))
	for i, key := range query.Keys {
		if !key.Valid() {
			return extension.RecordGetResult{}, extension.ErrRecordInvalid
		}
		if _, exists := seen[string(key)]; exists {
			return extension.RecordGetResult{}, extension.ErrRecordInvalid
		}
		seen[string(key)] = struct{}{}
		keys[i] = string(key)
	}
	tx, spaceID, err := d.recordReadTx(ctx, scope)
	if err != nil {
		return extension.RecordGetResult{}, err
	}
	defer storageRollback(tx)

	rows, err := tx.Query(ctx, `WITH requested AS (
		SELECT key, ord FROM unnest($3::text[]) WITH ORDINALITY AS r(key, ord)
	)
	SELECT COALESCE((SELECT high_seq FROM extension_record_heads WHERE space_id=$1 AND collection=$2),0),
		q.ord, r.record_key, r.seq, r.sort_key, r.value_bytes
	FROM requested q
	LEFT JOIN extension_records r ON r.space_id=$1 AND r.collection=$2 AND r.record_key=q.key
	ORDER BY q.ord`, spaceID, query.Collection, keys)
	if err != nil {
		return extension.RecordGetResult{}, err
	}
	defer rows.Close()

	result := extension.RecordGetResult{Results: make([]extension.RecordLookup, 0, len(keys))}
	used := 512
	for rows.Next() {
		var highSeq, ord int64
		var key *string
		var seq *int64
		var sortKey, data []byte
		if err := rows.Scan(&highSeq, &ord, &key, &seq, &sortKey, &data); err != nil {
			return extension.RecordGetResult{}, err
		}
		if result.HighSeq == 0 {
			result.HighSeq = extension.RecordSequence(highSeq)
		}
		lookup := extension.RecordLookup{Key: query.Keys[ord-1]}
		if key != nil && seq != nil {
			lookup.Found = true
			lookup.Record = &extension.StorageRecord{
				Key: extension.RecordLogicalKey(*key), Revision: extension.RecordSequence(*seq), Seq: extension.RecordSequence(*seq),
				SortKey: sortKey, Data: data,
			}
		}
		cost := recordResponseCost(string(lookup.Key), sortKey, data)
		if len(result.Results) > 0 && used+cost > extension.RecordResponseBytes-4096 {
			break
		}
		used += cost
		result.Results = append(result.Results, lookup)
		result.Consumed++
	}
	if err := rows.Err(); err != nil {
		return extension.RecordGetResult{}, err
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return extension.RecordGetResult{}, err
	}
	return result, nil
}

const recordCursorVersion = 1

type recordCursorPayload struct {
	Version    int    `json:"v"`
	Space      string `json:"s"`
	Installed  int64  `json:"i"`
	Collection string `json:"c"`
	Order      string `json:"o"`
	LowerSet   bool   `json:"ls"`
	UpperSet   bool   `json:"us"`
	Lower      []byte `json:"lo,omitempty"`
	Upper      []byte `json:"up,omitempty"`
	AfterSeq   int64  `json:"a"`
	FirstHigh  int64  `json:"h"`
	HasLast    bool   `json:"hl"`
	LastSort   []byte `json:"ks,omitempty"`
	LastKey    string `json:"kk,omitempty"`
	LastSeq    int64  `json:"q,omitempty"`
}

func recordCursorKey(spaceID string, scope extension.StorageScope) []byte {
	granted, _ := json.Marshal(scope.Granted)
	key := sha256.Sum256(append([]byte("persona.records.cursor.v1\x00"+spaceID+"\x00"), granted...))
	return key[:]
}

func encodeRecordCursor(spaceID string, scope extension.StorageScope, payload recordCursorPayload) (string, error) {
	payload.Version = recordCursorVersion
	payload.Space = spaceID
	payload.Installed = scope.InstalledAt.UnixMicro()
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, recordCursorKey(spaceID, scope))
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func decodeRecordCursor(spaceID string, scope extension.StorageScope, raw string) (recordCursorPayload, error) {
	var out recordCursorPayload
	if raw == "" || len(raw) > 2048 {
		return out, extension.ErrRecordCursor
	}
	encoded, signature, ok := strings.Cut(raw, ".")
	if !ok || encoded == "" || signature == "" {
		return out, extension.ErrRecordCursor
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(payload) > 1400 {
		return out, extension.ErrRecordCursor
	}
	gotMAC, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || len(gotMAC) != sha256.Size {
		return out, extension.ErrRecordCursor
	}
	mac := hmac.New(sha256.New, recordCursorKey(spaceID, scope))
	mac.Write(payload)
	if !hmac.Equal(gotMAC, mac.Sum(nil)) {
		return out, extension.ErrRecordCursor
	}
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return recordCursorPayload{}, extension.ErrRecordCursor
	}
	if out.Version != recordCursorVersion || out.Space != spaceID || out.Installed != scope.InstalledAt.UnixMicro() ||
		out.Collection == "" || out.FirstHigh < 0 || out.AfterSeq < 0 {
		return recordCursorPayload{}, extension.ErrRecordCursor
	}
	return out, nil
}

func recordResponseCost(key string, sortKey, data []byte) int {
	return len(key) + base64.StdEncoding.EncodedLen(len(sortKey)) + base64.StdEncoding.EncodedLen(len(data)) + 128
}

// ExtensionRecordsScan returns one bounded page and an opaque continuation.
// Sort cursors require an unchanged collection high water; sequence cursors
// keep the first round's high water and never revisit updated records.
func (d *DB) ExtensionRecordsScan(ctx context.Context, scope extension.StorageScope, query extension.RecordScanQuery) (extension.RecordScanResult, error) {
	scope = normalizeModuleRecordScope(scope)
	if !query.Collection.Valid() || !query.Order.Valid() || query.Limit < 1 || query.Limit > extension.RecordScanLimit ||
		len(query.Lower) > extension.RecordSortKeyBytes || len(query.Upper) > extension.RecordSortKeyBytes || query.AfterSeq < 0 {
		return extension.RecordScanResult{}, extension.ErrRecordInvalid
	}
	if query.Order == extension.RecordScanSeqAsc && (query.Lower != nil || query.Upper != nil) {
		return extension.RecordScanResult{}, extension.ErrRecordInvalid
	}
	if query.Order != extension.RecordScanSeqAsc && query.AfterSeq != 0 {
		return extension.RecordScanResult{}, extension.ErrRecordInvalid
	}
	tx, spaceID, err := d.recordReadTx(ctx, scope)
	if err != nil {
		return extension.RecordScanResult{}, err
	}
	defer storageRollback(tx)

	var currentHigh int64
	err = tx.QueryRow(ctx, `SELECT high_seq FROM extension_record_heads WHERE space_id=$1 AND collection=$2`,
		spaceID, query.Collection).Scan(&currentHigh)
	if errors.Is(err, pgx.ErrNoRows) {
		currentHigh = 0
	} else if err != nil {
		return extension.RecordScanResult{}, err
	}

	cursor := recordCursorPayload{}
	if query.Cursor != "" {
		cursor, err = decodeRecordCursor(spaceID, scope, query.Cursor)
		if err != nil {
			return extension.RecordScanResult{}, err
		}
		if cursor.Collection != string(query.Collection) || cursor.Order != string(query.Order) ||
			cursor.LowerSet != (query.Lower != nil) || cursor.UpperSet != (query.Upper != nil) ||
			!bytes.Equal(cursor.Lower, query.Lower) || !bytes.Equal(cursor.Upper, query.Upper) ||
			cursor.AfterSeq != int64(query.AfterSeq) {
			return extension.RecordScanResult{}, extension.ErrRecordCursor
		}
	}

	firstHigh := currentHigh
	afterSeq := int64(query.AfterSeq)
	var lastSort []byte
	var lastKey string
	if query.Order == extension.RecordScanSeqAsc {
		if query.Cursor != "" {
			firstHigh = cursor.FirstHigh
			afterSeq = cursor.LastSeq
		}
	} else if query.Cursor != "" {
		if currentHigh != cursor.FirstHigh || !cursor.HasLast || !extension.RecordLogicalKey(cursor.LastKey).Valid() ||
			len(cursor.LastSort) > extension.RecordSortKeyBytes {
			return extension.RecordScanResult{}, extension.ErrRecordCursor
		}
		firstHigh = cursor.FirstHigh
		lastSort = make([]byte, len(cursor.LastSort))
		copy(lastSort, cursor.LastSort)
		lastKey = cursor.LastKey
	}

	limit := query.Limit + 1
	var rows pgx.Rows
	switch query.Order {
	case extension.RecordScanSortAsc:
		rows, err = tx.Query(ctx, `SELECT record_key,seq,sort_key,value_bytes FROM extension_records
			WHERE space_id=$1 AND collection=$2
			AND ($3::bytea IS NULL OR sort_key >= $3)
			AND ($4::bytea IS NULL OR sort_key < $4)
			AND ($5::bytea IS NULL OR sort_key > $5 OR (sort_key = $5 AND record_key > $6::text COLLATE "C"))
			ORDER BY sort_key ASC, record_key ASC LIMIT $7`,
			spaceID, query.Collection, nullableBytes(query.Lower), nullableBytes(query.Upper), nullableBytes(lastSort), lastKey, limit)
	case extension.RecordScanSortDesc:
		rows, err = tx.Query(ctx, `SELECT record_key,seq,sort_key,value_bytes FROM extension_records
			WHERE space_id=$1 AND collection=$2
			AND ($3::bytea IS NULL OR sort_key >= $3)
			AND ($4::bytea IS NULL OR sort_key < $4)
			AND ($5::bytea IS NULL OR sort_key < $5 OR (sort_key = $5 AND record_key < $6::text COLLATE "C"))
			ORDER BY sort_key DESC, record_key DESC LIMIT $7`,
			spaceID, query.Collection, nullableBytes(query.Lower), nullableBytes(query.Upper), nullableBytes(lastSort), lastKey, limit)
	case extension.RecordScanSeqAsc:
		rows, err = tx.Query(ctx, `SELECT record_key,seq,sort_key,value_bytes FROM extension_records
			WHERE space_id=$1 AND collection=$2 AND seq > $3 AND seq <= $4
			ORDER BY seq ASC LIMIT $5`,
			spaceID, query.Collection, afterSeq, firstHigh, limit)
	default:
		return extension.RecordScanResult{}, extension.ErrRecordInvalid
	}
	if err != nil {
		return extension.RecordScanResult{}, err
	}
	defer rows.Close()

	records := make([]extension.StorageRecord, 0, limit)
	for rows.Next() {
		var key string
		var seq int64
		var sortKey, data []byte
		if err := rows.Scan(&key, &seq, &sortKey, &data); err != nil {
			return extension.RecordScanResult{}, err
		}
		records = append(records, extension.StorageRecord{
			Key: extension.RecordLogicalKey(key), Revision: extension.RecordSequence(seq), Seq: extension.RecordSequence(seq),
			SortKey: sortKey, Data: data,
		})
	}
	if err := rows.Err(); err != nil {
		return extension.RecordScanResult{}, err
	}
	rows.Close()

	used := 512
	fit := 0
	for fit < len(records) && fit < query.Limit {
		cost := recordResponseCost(string(records[fit].Key), records[fit].SortKey, records[fit].Data)
		if fit > 0 && used+cost > extension.RecordResponseBytes-4096 {
			break
		}
		used += cost
		fit++
	}
	hasMore := len(records) > fit
	page := records[:fit]
	result := extension.RecordScanResult{HighSeq: extension.RecordSequence(firstHigh), Records: page, HasMore: hasMore}
	if hasMore && fit > 0 {
		last := page[fit-1]
		next := recordCursorPayload{
			Collection: string(query.Collection), Order: string(query.Order),
			LowerSet: query.Lower != nil, UpperSet: query.Upper != nil,
			Lower: query.Lower, Upper: query.Upper, AfterSeq: int64(query.AfterSeq), FirstHigh: firstHigh,
			HasLast: true, LastSort: last.SortKey, LastKey: string(last.Key), LastSeq: int64(last.Seq),
		}
		result.NextCursor, err = encodeRecordCursor(spaceID, scope, next)
		if err != nil {
			return extension.RecordScanResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return extension.RecordScanResult{}, err
	}
	return result, nil
}

func nullableBytes(value []byte) any {
	if value == nil {
		return nil
	}
	return value
}
