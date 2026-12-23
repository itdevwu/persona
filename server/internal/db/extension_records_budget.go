package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/extension"
)

// checkRecordStagingBudget reserves the declared normalized batch size at
// first-part admission. The global extension budget lock serializes creations
// across managers, so the manager-wide sum cannot miss an in-flight reservation.
// The caller already holds this installation's space row.
func checkRecordStagingBudget(ctx context.Context, tx pgx.Tx, spaceID string, totalBytes int64, now time.Time) error {
	if err := storageBudget(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM extension_record_batches
		WHERE space_id=$1 AND state='staging' AND expires_at <= $2`, spaceID, now); err != nil {
		return err
	}
	var batches, spaceBytes int64
	err := tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(total_bytes),0) FROM extension_record_batches
		WHERE space_id=$1 AND state='staging' AND expires_at > $2`, spaceID, now).Scan(&batches, &spaceBytes)
	if err != nil {
		return err
	}
	if batches >= extension.RecordStagingBatches || spaceBytes+totalBytes > extension.RecordStagingSpaceBytes {
		return extension.ErrStorageQuota
	}
	var managerBytes int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(total_bytes),0) FROM extension_record_batches
		WHERE state='staging' AND expires_at > $1`, now).Scan(&managerBytes); err != nil {
		return err
	}
	if managerBytes+totalBytes > extension.RecordStagingManagerBytes {
		return extension.ErrStorageQuota
	}
	return nil
}

// checkRecordCommittedBudget runs after this transaction's head updates and
// before commit. Taking the same short global budget lock as KV storage makes
// the final aggregate see every earlier committed record write.
func checkRecordCommittedBudget(ctx context.Context, tx pgx.Tx, spaceID string) error {
	if err := storageBudget(ctx, tx); err != nil {
		return err
	}
	var spaceBytes, managerBytes int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(used_bytes),0) FROM extension_record_heads WHERE space_id=$1`,
		spaceID).Scan(&spaceBytes); err != nil {
		return err
	}
	if spaceBytes > extension.RecordSpaceBytes {
		return extension.ErrStorageQuota
	}
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(used_bytes),0) FROM extension_record_heads`).Scan(&managerBytes); err != nil {
		return err
	}
	if managerBytes > extension.RecordManagerBytes {
		return extension.ErrStorageQuota
	}
	return nil
}

// GCExpiredExtensionRecordBatches removes a bounded number of expired staging
// batches and committed receipts. Part rows cascade. Manager maintenance calls
// this periodically; write admission also reclaims the current space's expired
// staging rows.
func (d *DB) GCExpiredExtensionRecordBatches(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 1000 {
		return 0, extension.ErrRecordInvalid
	}
	now := d.recordNow()
	tag, err := d.pool.Exec(WithRole(ctx, PoolExtension), `WITH expired AS (
		SELECT space_id,installed_at,request_id FROM extension_record_batches
		WHERE expires_at <= $2 ORDER BY expires_at LIMIT $1
	)
	DELETE FROM extension_record_batches b USING expired e
	WHERE b.space_id=e.space_id AND b.installed_at=e.installed_at AND b.request_id=e.request_id`, limit, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func recordCommitError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505", "23503":
			return extension.ErrRecordConflict
		case "23514", "22001", "22003":
			return extension.ErrRecordInvalid
		}
	}
	return err
}
