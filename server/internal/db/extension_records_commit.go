package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
)

type recordBatchRow struct {
	runtime     string
	updatedAt   time.Time
	grantDigest []byte
	fingerprint []byte
	partCount   int
	opCount     int
	totalBytes  int64
	nextPart    int
	partHashes  []byte
	expiresAt   time.Time
	state       string
	result      []byte
}

type recordKeyRef struct {
	collection string
	key        string
}

type recordHeadState struct {
	highSeq   int64
	rowCount  int64
	usedBytes int64
	firstSeq  int64
	changed   int
	exists    bool
}

type recordWrite struct {
	key      string
	expected int64
	seq      int64
	sortKey  []byte
	data     []byte
}

// ExtensionRecordsCommitPart accepts one ordered canonical part. The last part
// performs the complete atomic publish; earlier parts only stage bytes. A
// committed request always returns its original collection-level receipt after
// revalidating the installation and request fingerprint.
func (d *DB) ExtensionRecordsCommitPart(ctx context.Context, scope extension.StorageScope, req extension.RecordPartRequest) (extension.RecordCommitResult, error) {
	scope = normalizeModuleRecordScope(scope)
	if err := validateRecordScope(scope); err != nil {
		return extension.RecordCommitResult{}, err
	}
	if err := validateRecordPartRequest(req); err != nil {
		return extension.RecordCommitResult{}, err
	}
	installedAt := time.UnixMicro(scope.InstalledAt.UnixMicro()).UTC()
	updatedAt := time.UnixMicro(scope.UpdatedAt.UnixMicro()).UTC()
	grantDigest := recordGrantDigest(scope)

	tx, err := d.beginStorage(ctx)
	if err != nil {
		return extension.RecordCommitResult{}, err
	}
	defer storageRollback(tx)
	spaceID, err := lockRecordSpace(ctx, tx, scope)
	if err != nil {
		return extension.RecordCommitResult{}, err
	}

	now := d.recordNow()
	row, err := loadRecordBatch(ctx, tx, spaceID, installedAt, string(req.RequestID))
	if errors.Is(err, pgx.ErrNoRows) {
		if req.PartIndex != 0 {
			return extension.RecordCommitResult{}, extension.ErrRecordInvalid
		}
		if err := checkRecordStagingBudget(ctx, tx, spaceID, req.TotalBytes, now); err != nil {
			return extension.RecordCommitResult{}, err
		}
		expires := now.Add(extension.RecordReceiptLifetime)
		_, err = tx.Exec(ctx, `INSERT INTO extension_record_batches(
			space_id,installed_at,request_id,runtime,updated_at,grant_digest,fingerprint,
			part_count,op_count,total_bytes,next_part,part_hashes,expires_at,state)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,0,'',$11,'staging')`,
			spaceID, installedAt, req.RequestID, scope.Run, updatedAt, grantDigest[:], req.Fingerprint[:],
			req.PartCount, req.OpCount, req.TotalBytes, expires)
		if err != nil {
			return extension.RecordCommitResult{}, recordCommitError(err)
		}
		row = recordBatchRow{
			runtime: scope.Run, updatedAt: updatedAt, grantDigest: grantDigest[:], fingerprint: req.Fingerprint[:],
			partCount: req.PartCount, opCount: req.OpCount, totalBytes: req.TotalBytes,
			expiresAt: expires, state: string(extension.RecordCommitStaging),
		}
	} else if err != nil {
		return extension.RecordCommitResult{}, err
	} else {
		if row.runtime != scope.Run || row.updatedAt.UnixMicro() != updatedAt.UnixMicro() ||
			!bytes.Equal(row.grantDigest, grantDigest[:]) {
			return extension.RecordCommitResult{}, extension.ErrStorageScope
		}
		if !bytes.Equal(row.fingerprint, req.Fingerprint[:]) || row.partCount != req.PartCount ||
			row.opCount != req.OpCount || row.totalBytes != req.TotalBytes {
			return extension.RecordCommitResult{}, extension.ErrRecordConflict
		}
		if !now.Before(row.expiresAt) {
			return extension.RecordCommitResult{}, extension.ErrRecordExpired
		}
	}

	bodyHash := sha256.Sum256(req.Body)
	if row.state == string(extension.RecordCommitCommitted) {
		if req.PartIndex < 0 || req.PartIndex >= row.partCount || len(row.partHashes) != sha256.Size*row.partCount ||
			!bytes.Equal(row.partHashes[req.PartIndex*sha256.Size:(req.PartIndex+1)*sha256.Size], bodyHash[:]) {
			return extension.RecordCommitResult{}, extension.ErrRecordConflict
		}
		digest, err := extension.RecordBatchDigest(req.Guards, row.partCount, row.opCount, row.totalBytes, row.partHashes)
		if err != nil {
			return extension.RecordCommitResult{}, err
		}
		if digest != req.Fingerprint {
			return extension.RecordCommitResult{}, extension.ErrRecordConflict
		}
		var replay extension.RecordCommitResult
		if err := json.Unmarshal(row.result, &replay); err != nil || replay.RequestID != req.RequestID ||
			replay.State != extension.RecordCommitCommitted || replay.NextPart != row.partCount {
			return extension.RecordCommitResult{}, extension.ErrRecordInvalid
		}
		if err := tx.Commit(ctx); err != nil {
			return extension.RecordCommitResult{}, err
		}
		return replay, nil
	}

	if req.PartIndex < row.nextPart {
		if req.PartIndex >= len(row.partHashes)/sha256.Size ||
			!bytes.Equal(row.partHashes[req.PartIndex*sha256.Size:(req.PartIndex+1)*sha256.Size], bodyHash[:]) {
			return extension.RecordCommitResult{}, extension.ErrRecordConflict
		}
		result := extension.RecordCommitResult{
			RequestID: req.RequestID, State: extension.RecordCommitStaging, NextPart: row.nextPart,
		}
		if err := tx.Commit(ctx); err != nil {
			return extension.RecordCommitResult{}, err
		}
		return result, nil
	}
	if req.PartIndex != row.nextPart {
		return extension.RecordCommitResult{}, extension.ErrRecordConflict
	}

	var receivedBytes int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(octet_length(body)),0) FROM extension_record_parts
		WHERE space_id=$1 AND installed_at=$2 AND request_id=$3`,
		spaceID, installedAt, req.RequestID).Scan(&receivedBytes); err != nil {
		return extension.RecordCommitResult{}, err
	}
	if receivedBytes+int64(len(req.Body)) > req.TotalBytes {
		return extension.RecordCommitResult{}, extension.ErrRecordConflict
	}
	if _, err := tx.Exec(ctx, `INSERT INTO extension_record_parts(space_id,installed_at,request_id,part_index,body)
		VALUES($1,$2,$3,$4,$5)`, spaceID, installedAt, req.RequestID, req.PartIndex, req.Body); err != nil {
		return extension.RecordCommitResult{}, recordCommitError(err)
	}
	hashes := append([]byte(nil), row.partHashes...)
	hashes = append(hashes, bodyHash[:]...)
	nextPart := row.nextPart + 1
	finalPart := nextPart == req.PartCount
	if !finalPart {
		if _, err := tx.Exec(ctx, `UPDATE extension_record_batches
			SET next_part=next_part+1,part_hashes=$4
			WHERE space_id=$1 AND installed_at=$2 AND request_id=$3`,
			spaceID, installedAt, req.RequestID, hashes); err != nil {
			return extension.RecordCommitResult{}, err
		}
		result := extension.RecordCommitResult{
			RequestID: req.RequestID, State: extension.RecordCommitStaging, NextPart: nextPart,
		}
		if err := tx.Commit(ctx); err != nil {
			return extension.RecordCommitResult{}, err
		}
		return result, nil
	}
	if receivedBytes+int64(len(req.Body)) != req.TotalBytes {
		return extension.RecordCommitResult{}, extension.ErrRecordConflict
	}

	ops, err := loadRecordBatchOperations(ctx, tx, spaceID, installedAt, string(req.RequestID), req.PartCount, req.OpCount)
	if err != nil {
		return extension.RecordCommitResult{}, err
	}
	digest, err := extension.RecordBatchDigest(req.Guards, req.PartCount, req.OpCount, req.TotalBytes, hashes)
	if err != nil || digest != req.Fingerprint {
		return extension.RecordCommitResult{}, extension.ErrRecordConflict
	}
	heads, err := publishRecordOperations(ctx, tx, spaceID, req.Guards, ops)
	if err != nil {
		return extension.RecordCommitResult{}, err
	}
	result := extension.RecordCommitResult{
		RequestID: req.RequestID, State: extension.RecordCommitCommitted, NextPart: req.PartCount, Heads: heads,
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > 16384 {
		return extension.RecordCommitResult{}, extension.ErrRecordInvalid
	}
	if _, err := tx.Exec(ctx, `UPDATE extension_record_batches
		SET state='committed',next_part=part_count,part_hashes=$4,result=$5::jsonb
		WHERE space_id=$1 AND installed_at=$2 AND request_id=$3`,
		spaceID, installedAt, req.RequestID, hashes, encoded); err != nil {
		return extension.RecordCommitResult{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM extension_record_parts
		WHERE space_id=$1 AND installed_at=$2 AND request_id=$3`,
		spaceID, installedAt, req.RequestID); err != nil {
		return extension.RecordCommitResult{}, err
	}
	if err := extensionCommitResult(tx.Commit(ctx)); err != nil {
		return extension.RecordCommitResult{}, err
	}
	return result, nil
}

func validateRecordPartRequest(req extension.RecordPartRequest) error {
	if !extension.ValidRequestID(req.RequestID) || req.PartCount < 1 || req.PartCount > extension.RecordBatchParts ||
		req.PartIndex < 0 || req.PartIndex >= req.PartCount || req.OpCount < req.PartCount ||
		req.OpCount > extension.RecordBatchOperations || req.TotalBytes < 1 || req.TotalBytes > extension.RecordBatchBytes ||
		len(req.Body) < 1 || len(req.Body) > extension.RecordPartBodyBytes {
		return extension.ErrRecordInvalid
	}
	if _, err := extension.NormalizeGuards(req.Guards); err != nil {
		return err
	}
	_, err := extension.DecodeRecordPart(req.Body)
	return err
}

func loadRecordBatch(ctx context.Context, tx pgx.Tx, spaceID string, installedAt time.Time, requestID string) (recordBatchRow, error) {
	var row recordBatchRow
	err := tx.QueryRow(ctx, `SELECT runtime,updated_at,grant_digest,fingerprint,part_count,op_count,total_bytes,
		next_part,part_hashes,expires_at,state,result FROM extension_record_batches
		WHERE space_id=$1 AND installed_at=$2 AND request_id=$3 FOR UPDATE`,
		spaceID, installedAt, requestID).Scan(
		&row.runtime, &row.updatedAt, &row.grantDigest, &row.fingerprint, &row.partCount, &row.opCount,
		&row.totalBytes, &row.nextPart, &row.partHashes, &row.expiresAt, &row.state, &row.result)
	return row, err
}

func loadRecordBatchOperations(ctx context.Context, tx pgx.Tx, spaceID string, installedAt time.Time, requestID string, partCount, opCount int) ([]extension.RecordOperation, error) {
	rows, err := tx.Query(ctx, `SELECT part_index,body FROM extension_record_parts
		WHERE space_id=$1 AND installed_at=$2 AND request_id=$3 ORDER BY part_index`,
		spaceID, installedAt, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ops := make([]extension.RecordOperation, 0, opCount)
	expectedIndex := 0
	for rows.Next() {
		var index int
		var body []byte
		if err := rows.Scan(&index, &body); err != nil {
			return nil, err
		}
		if index != expectedIndex {
			return nil, extension.ErrRecordConflict
		}
		partOps, err := extension.DecodeRecordPart(body)
		if err != nil {
			return nil, err
		}
		ops = append(ops, partOps...)
		expectedIndex++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if expectedIndex != partCount || len(ops) != opCount {
		return nil, extension.ErrRecordConflict
	}
	return ops, nil
}

func publishRecordOperations(ctx context.Context, tx pgx.Tx, spaceID string, guards []extension.RecordGuard, ops []extension.RecordOperation) ([]extension.RecordCommitHead, error) {
	collections, err := recordCollectionSet(guards, ops)
	if err != nil {
		return nil, err
	}
	if len(collections) == 0 {
		return nil, extension.ErrRecordInvalid
	}
	heads := make(map[string]*recordHeadState, len(collections))
	rows, err := tx.Query(ctx, `SELECT collection,high_seq,row_count,used_bytes FROM extension_record_heads
		WHERE space_id=$1 AND collection=ANY($2::text[]) ORDER BY collection FOR UPDATE`, spaceID, collections)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var collection string
		var head recordHeadState
		if err := rows.Scan(&collection, &head.highSeq, &head.rowCount, &head.usedBytes); err != nil {
			rows.Close()
			return nil, err
		}
		head.exists = true
		heads[collection] = &head
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, collection := range collections {
		if _, exists := heads[collection]; !exists {
			heads[collection] = &recordHeadState{}
		}
	}
	for _, guard := range guards {
		head := heads[string(guard.Collection)]
		if head == nil || head.highSeq != int64(guard.ExpectedHighSeq) {
			return nil, extension.ErrRecordConflict
		}
	}

	existing, err := loadCurrentRecords(ctx, tx, spaceID, ops)
	if err != nil {
		return nil, err
	}
	seen := make(map[recordKeyRef]struct{}, len(ops))
	writes := make(map[string][]recordWrite)
	for _, op := range ops {
		ref := recordKeyRef{string(op.Collection), string(op.Key)}
		if _, duplicate := seen[ref]; duplicate {
			return nil, extension.ErrRecordInvalid
		}
		seen[ref] = struct{}{}
		head := heads[ref.collection]
		current, found := existing[ref]
		expected := int64(op.Expected)
		if expected == 0 && found || expected > 0 && (!found || current.seq != expected) {
			return nil, extension.ErrRecordConflict
		}
		if op.Op == extension.RecordOpCheck {
			continue
		}
		if op.Op == extension.RecordOpRemove {
			if !found {
				return nil, extension.ErrRecordConflict
			}
			head.highSeq++
			if head.firstSeq == 0 {
				head.firstSeq = head.highSeq
			}
			head.changed++
			head.rowCount--
			head.usedBytes -= recordStoredBytes(ref.key, current.sortKey, current.data)
			writes[ref.collection] = append(writes[ref.collection], recordWrite{
				key: ref.key, expected: expected, seq: head.highSeq,
			})
			continue
		}
		if found && bytes.Equal(current.sortKey, op.SortKey) && bytes.Equal(current.data, op.Data) {
			continue // identical put is an idempotent no-op and consumes no sequence
		}
		head.highSeq++
		if head.firstSeq == 0 {
			head.firstSeq = head.highSeq
		}
		head.changed++
		newBytes := recordStoredBytes(ref.key, op.SortKey, op.Data)
		if found {
			head.usedBytes += newBytes - recordStoredBytes(ref.key, current.sortKey, current.data)
		} else {
			head.rowCount++
			head.usedBytes += newBytes
		}
		writes[ref.collection] = append(writes[ref.collection], recordWrite{
			key: ref.key, expected: expected, seq: head.highSeq, sortKey: op.SortKey, data: op.Data,
		})
	}

	for _, collection := range collections {
		head := heads[collection]
		if head.changed == 0 {
			continue // check-only and no-op batches do not materialize an empty head
		}
		if !head.exists {
			if _, err := tx.Exec(ctx, `INSERT INTO extension_record_heads(space_id,collection) VALUES($1,$2)`,
				spaceID, collection); err != nil {
				return nil, err
			}
			head.exists = true
		}
		if err := applyRecordWrites(ctx, tx, spaceID, collection, writes[collection]); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE extension_record_heads
			SET high_seq=$3,row_count=$4,used_bytes=$5 WHERE space_id=$1 AND collection=$2`,
			spaceID, collection, head.highSeq, head.rowCount, head.usedBytes); err != nil {
			return nil, err
		}
	}
	if err := checkRecordCommittedBudget(ctx, tx, spaceID); err != nil {
		return nil, err
	}

	result := make([]extension.RecordCommitHead, 0, len(collections))
	for _, collection := range collections {
		head := heads[collection]
		result = append(result, extension.RecordCommitHead{
			Collection: extension.RecordCollection(collection), FirstSeq: extension.RecordSequence(head.firstSeq),
			HighSeq: extension.RecordSequence(head.highSeq), Changed: head.changed,
		})
	}
	return result, nil
}

type currentRecord struct {
	seq     int64
	sortKey []byte
	data    []byte
}

func loadCurrentRecords(ctx context.Context, tx pgx.Tx, spaceID string, ops []extension.RecordOperation) (map[recordKeyRef]currentRecord, error) {
	collections := make([]string, len(ops))
	keys := make([]string, len(ops))
	for i, op := range ops {
		collections[i] = string(op.Collection)
		keys[i] = string(op.Key)
	}
	rows, err := tx.Query(ctx, `SELECT r.collection,r.record_key,r.seq,r.sort_key,r.value_bytes
		FROM unnest($2::text[],$3::text[]) AS wanted(collection,record_key)
		JOIN extension_records r ON r.space_id=$1
			AND r.collection=wanted.collection COLLATE "C"
			AND r.record_key=wanted.record_key COLLATE "C"`, spaceID, collections, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[recordKeyRef]currentRecord, len(ops))
	for rows.Next() {
		var ref recordKeyRef
		var current currentRecord
		if err := rows.Scan(&ref.collection, &ref.key, &current.seq, &current.sortKey, &current.data); err != nil {
			return nil, err
		}
		out[ref] = current
	}
	return out, rows.Err()
}

func applyRecordWrites(ctx context.Context, tx pgx.Tx, spaceID, collection string, writes []recordWrite) error {
	var inserts, updates, removes []recordWrite
	for _, write := range writes {
		switch {
		case write.expected == 0:
			inserts = append(inserts, write)
		case write.sortKey == nil && write.data == nil:
			removes = append(removes, write)
		default:
			updates = append(updates, write)
		}
	}
	if len(inserts) > 0 {
		keys := make([]string, len(inserts))
		sortKeys := make([][]byte, len(inserts))
		seqs := make([]int64, len(inserts))
		data := make([][]byte, len(inserts))
		for i, write := range inserts {
			keys[i], sortKeys[i], seqs[i], data[i] = write.key, write.sortKey, write.seq, write.data
		}
		if _, err := tx.Exec(ctx, `INSERT INTO extension_records(space_id,collection,record_key,sort_key,seq,value_bytes)
			SELECT $1,$2,v.key,v.sort_key,v.seq,v.data FROM unnest($3::text[],$4::bytea[],$5::bigint[],$6::bytea[])
			AS v(key,sort_key,seq,data)`, spaceID, collection, keys, sortKeys, seqs, data); err != nil {
			return recordCommitError(err)
		}
	}
	if len(updates) > 0 {
		keys := make([]string, len(updates))
		expected := make([]int64, len(updates))
		sortKeys := make([][]byte, len(updates))
		seqs := make([]int64, len(updates))
		data := make([][]byte, len(updates))
		for i, write := range updates {
			keys[i], expected[i], sortKeys[i], seqs[i], data[i] = write.key, write.expected, write.sortKey, write.seq, write.data
		}
		tag, err := tx.Exec(ctx, `UPDATE extension_records r SET sort_key=v.sort_key,value_bytes=v.data,seq=v.seq
			FROM unnest($3::text[],$4::bigint[],$5::bytea[],$6::bigint[],$7::bytea[])
			AS v(key,expected,sort_key,seq,data)
			WHERE r.space_id=$1 AND r.collection=$2 AND r.record_key=v.key AND r.seq=v.expected`,
			spaceID, collection, keys, expected, sortKeys, seqs, data)
		if err != nil {
			return recordCommitError(err)
		}
		if tag.RowsAffected() != int64(len(updates)) {
			return extension.ErrRecordConflict
		}
	}
	if len(removes) > 0 {
		keys := make([]string, len(removes))
		expected := make([]int64, len(removes))
		for i, write := range removes {
			keys[i], expected[i] = write.key, write.expected
		}
		tag, err := tx.Exec(ctx, `DELETE FROM extension_records r
			USING unnest($3::text[],$4::bigint[]) AS v(key,expected)
			WHERE r.space_id=$1 AND r.collection=$2 AND r.record_key=v.key AND r.seq=v.expected`,
			spaceID, collection, keys, expected)
		if err != nil {
			return recordCommitError(err)
		}
		if tag.RowsAffected() != int64(len(removes)) {
			return extension.ErrRecordConflict
		}
	}
	return nil
}

func recordCollectionSet(guards []extension.RecordGuard, ops []extension.RecordOperation) ([]string, error) {
	set := make(map[string]struct{}, len(guards)+len(ops))
	for _, guard := range guards {
		if !guard.Collection.Valid() || guard.ExpectedHighSeq < 0 {
			return nil, extension.ErrRecordInvalid
		}
		set[string(guard.Collection)] = struct{}{}
	}
	for _, op := range ops {
		if err := extension.ValidateOperation(op); err != nil {
			return nil, err
		}
		set[string(op.Collection)] = struct{}{}
	}
	if len(set) > extension.RecordCollections {
		return nil, extension.ErrRecordInvalid
	}
	out := make([]string, 0, len(set))
	for collection := range set {
		out = append(out, collection)
	}
	sort.Strings(out)
	return out, nil
}

func recordStoredBytes(key string, sortKey, data []byte) int64 {
	return int64(len(key) + len(sortKey) + len(data))
}

func (d *DB) recordNow() time.Time {
	if d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}
