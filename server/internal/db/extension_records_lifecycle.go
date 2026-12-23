package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ExtensionRecordUsage is the committed and short-term staging footprint of
// one stable storage space. D2 adds it to retained-space metadata and the
// restore/empty checks; the accounting lives here so those callers do not
// derive bytes from record payloads in Go.
type ExtensionRecordUsage struct {
	Collections    int64
	Rows           int64
	UsedBytes      int64
	StagingBatches int64
	StagingBytes   int64
}

type recordUsageQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func extensionRecordUsageTx(ctx context.Context, q recordUsageQuerier, spaceID string, now time.Time) (ExtensionRecordUsage, error) {
	var usage ExtensionRecordUsage
	err := q.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM extension_record_heads WHERE space_id=$1),
		(SELECT coalesce(sum(row_count),0) FROM extension_record_heads WHERE space_id=$1),
		(SELECT coalesce(sum(used_bytes),0) FROM extension_record_heads WHERE space_id=$1),
		(SELECT count(*) FROM extension_record_batches
			WHERE space_id=$1 AND state='staging' AND expires_at > $2),
		(SELECT coalesce(sum(total_bytes),0) FROM extension_record_batches
			WHERE space_id=$1 AND state='staging' AND expires_at > $2)`, spaceID, now).
		Scan(&usage.Collections, &usage.Rows, &usage.UsedBytes, &usage.StagingBatches, &usage.StagingBytes)
	return usage, err
}

// ExtensionRecordUsage reports a space's record footprint. It is owner/host
// metadata, not an extension capability.
func (d *DB) ExtensionRecordUsage(ctx context.Context, spaceID string) (ExtensionRecordUsage, error) {
	return extensionRecordUsageTx(WithRole(ctx, PoolExtension), d.pool, spaceID, d.recordNow())
}

// extensionRecordsPresentTx prevents restore from treating a space with any
// collection high-water row or unexpired staging batch as pristine. A head
// remains after the last record is removed so sequence numbers never regress.
func extensionRecordsPresentTx(ctx context.Context, tx pgx.Tx, spaceID string, now time.Time) (bool, error) {
	var present bool
	err := tx.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM extension_record_heads WHERE space_id=$1)
		OR EXISTS(SELECT 1 FROM extension_record_batches
			WHERE space_id=$1 AND state='staging' AND expires_at > $2)`, spaceID, now).Scan(&present)
	return present, err
}

// discardExtensionRecordBatchesTx drops all short-term transfer state while
// preserving committed records, high-water rows and plugin-owned business
// receipts. Restore calls this after rebinding the same stable space.
func discardExtensionRecordBatchesTx(ctx context.Context, tx pgx.Tx, spaceID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM extension_record_batches WHERE space_id=$1`, spaceID)
	return err
}

// discardExtensionRecordStagingTx fences every unfinished upload when a new
// process binds the space. Committed receipts remain available to idempotent
// replay until their normal expiry.
func discardExtensionRecordStagingTx(ctx context.Context, tx pgx.Tx, spaceID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM extension_record_batches WHERE space_id=$1 AND state='staging'`, spaceID)
	return err
}

// clearExtensionRecordsTx removes the complete record subtree before an
// explicit purge deletes extension_storage_spaces. Heads cascade to records and
// batches cascade to parts, so no row can outlive its space.
func clearExtensionRecordsTx(ctx context.Context, tx pgx.Tx, spaceID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM extension_record_batches WHERE space_id=$1`, spaceID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM extension_record_heads WHERE space_id=$1`, spaceID); err != nil {
		return err
	}
	return nil
}

func clearExtensionRecordSpacesTx(ctx context.Context, tx pgx.Tx, spaceIDs []string) error {
	for _, spaceID := range spaceIDs {
		if err := clearExtensionRecordsTx(ctx, tx, spaceID); err != nil {
			return err
		}
	}
	return nil
}
