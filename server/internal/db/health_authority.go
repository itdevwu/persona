package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Health authority states are the only persisted ownership states. Migration progress and verification details
// stay in HealthAuthority.Migration; they are not additional ownership states.
const (
	HealthAuthorityLegacy  = "LEGACY"
	HealthAuthorityFrozen  = "FROZEN"
	HealthAuthorityClaimed = "CLAIMED"
)

var (
	// ErrHealthAuthorityClosed rejects legacy business writes after freeze or claim.
	ErrHealthAuthorityClosed = errors.New("health legacy writes are closed by authority")
	// ErrHealthAuthorityConflict reports a stale epoch or an illegal state transition.
	ErrHealthAuthorityConflict = errors.New("health authority state or epoch conflict")
	// ErrHealthAuthorityUnavailable fails closed when the singleton or its database guard cannot be verified.
	ErrHealthAuthorityUnavailable = errors.New("health authority is unavailable")
)

// HealthAuthorityTarget identifies the exact extension installation and stable RecordStore space.
type HealthAuthorityTarget struct {
	Extension              string `json:"extension"`
	StorageKey             string `json:"storage_key"`
	SpaceID                string `json:"space_id"`
	InstallationGeneration int64  `json:"installation_generation"`
}

// HealthAuthorityEvidence records a confirmed source/package and owner authorization, not a bearer secret.
type HealthAuthorityEvidence struct {
	Source              string `json:"source,omitempty"`
	PackageVersion      string `json:"package_version,omitempty"`
	PackageDigest       string `json:"package_digest,omitempty"`
	AuthorizationDigest string `json:"authorization_digest,omitempty"`
}

// HealthAuthorityMigration is the restricted M4 checkpoint object.
type HealthAuthorityMigration struct {
	MigrationID     string `json:"migration_id,omitempty"`
	FormatVersion   int    `json:"format_version,omitempty"`
	SourceWatermark int64  `json:"source_watermark,omitempty"`
	BatchCursor     string `json:"batch_cursor,omitempty"`
	ChecksumDigest  string `json:"checksum_digest,omitempty"`
}

// HealthAuthority is the durable ownership record. Its zero value is not a valid authority; the migration always
// initializes the singleton to LEGACY.
type HealthAuthority struct {
	State        string
	Epoch        int64
	Target       HealthAuthorityTarget
	Evidence     HealthAuthorityEvidence
	Migration    HealthAuthorityMigration
	FailureStage string
	ErrorClass   string
	UpdatedAt    time.Time
}

// HealthAuthorityClaim is the explicit, owner-confirmed target submitted by M4/X5. M1 performs no discovery,
// installation or migration itself.
type HealthAuthorityClaim struct {
	ExpectedEpoch int64
	Target        HealthAuthorityTarget
	Evidence      HealthAuthorityEvidence
}

type healthAuthorityRuntime struct {
	// guards is set after the serving Manager installs the SQL triggers; required additionally makes a live lease
	// and process admission mandatory. Before either, ordinary tests and maintenance keep their prior behavior.
	guards   atomic.Bool
	required atomic.Bool
	mu       sync.RWMutex
	gate     *healthAdmissionGate
}

type healthAdmissionGate struct {
	closed atomic.Bool
}

func (g *healthAdmissionGate) enter() error {
	if g.closed.Load() {
		return ErrHealthAuthorityClosed
	}
	return nil
}

func (g *healthAdmissionGate) close() { g.closed.Store(true) }

// HealthAuthoritySnapshot reads ownership without changing it.
func (d *DB) HealthAuthoritySnapshot(ctx context.Context) (HealthAuthority, error) {
	var a HealthAuthority
	var evidence, checkpoint []byte
	err := d.pool.QueryRow(ctx, `SELECT state, epoch, target_extension, target_storage_key, target_space_id,
		installation_generation, claim_evidence, migration_checkpoint, failure_stage, error_class, updated_at
		FROM health_authority WHERE singleton = 1`).Scan(
		&a.State, &a.Epoch, &a.Target.Extension, &a.Target.StorageKey, &a.Target.SpaceID,
		&a.Target.InstallationGeneration, &evidence, &checkpoint, &a.FailureStage, &a.ErrorClass, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return HealthAuthority{}, ErrHealthAuthorityUnavailable
	}
	if err != nil {
		return HealthAuthority{}, err
	}
	if a.State != HealthAuthorityLegacy && a.State != HealthAuthorityFrozen && a.State != HealthAuthorityClaimed {
		return HealthAuthority{}, fmt.Errorf("%w: unknown state %q", ErrHealthAuthorityUnavailable, a.State)
	}
	if err := json.Unmarshal(evidence, &a.Evidence); err != nil {
		return HealthAuthority{}, fmt.Errorf("%w: claim evidence: %v", ErrHealthAuthorityUnavailable, err)
	}
	if err := json.Unmarshal(checkpoint, &a.Migration); err != nil {
		return HealthAuthority{}, fmt.Errorf("%w: migration checkpoint: %v", ErrHealthAuthorityUnavailable, err)
	}
	return a, nil
}

// HealthAuthorityState is the narrow state/epoch read used by the healthhost seam.
func (d *DB) HealthAuthorityState(ctx context.Context) (string, int64, error) {
	var state string
	var epoch int64
	err := d.pool.QueryRow(ctx, `SELECT state, epoch FROM health_authority WHERE singleton = 1`).Scan(&state, &epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrHealthAuthorityUnavailable
	}
	return state, epoch, err
}

// InstallHealthAuthorityGuards idempotently installs the conditional triggers without changing lease enforcement.
// It is safe during hot-handover probation: LEGACY remains transparent and FROZEN/CLAIMED remain SQL-enforced.
func (d *DB) InstallHealthAuthorityGuards(ctx context.Context) error {
	if d.sets == HubSet {
		return errors.New("health authority requires a manager database")
	}
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	// Do not lock the authority row here. An old writer may already hold KEY SHARE while holding a table lock;
	// waiting for FOR UPDATE before ACCESS EXCLUSIVE trigger DDL would form a lock cycle. The DDL itself serializes
	// with writes, and Freeze/Claim take the authority lock in their own transactions.
	for _, table := range healthLegacyTables {
		name := pgx.Identifier{healthTriggerName(table)}.Sanitize()
		tableName := pgx.Identifier{table}.Sanitize()
		if _, err := tx.Exec(ctx, `DROP TRIGGER IF EXISTS `+name+` ON `+tableName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TRIGGER `+name+` BEFORE INSERT OR UPDATE OR DELETE ON `+tableName+
			` FOR EACH ROW EXECUTE FUNCTION health_authority_write_guard()`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DROP TRIGGER IF EXISTS health_authority_settings_guard ON settings`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `CREATE TRIGGER health_authority_settings_guard BEFORE INSERT OR UPDATE OR DELETE ON settings
		FOR EACH ROW EXECUTE FUNCTION health_authority_write_guard()`); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_trigger
		WHERE tgname LIKE 'health_authority_%_guard' AND tgname <> 'health_authority_row_guard' AND NOT tgisinternal`).Scan(&count); err != nil {
		return err
	}
	if count != len(healthLegacyTables)+1 {
		return fmt.Errorf("%w: installed %d of %d triggers", ErrHealthAuthorityUnavailable, count, len(healthLegacyTables)+1)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	d.healthAuthority.guards.Store(true)
	return nil
}

// RequireHealthAuthorityLease turns on mandatory live-lease checks and process-local admission for Health writes.
// Call it only after the manager has a normal (non-probation) writer lease.
func (d *DB) RequireHealthAuthorityLease() error {
	if d.WriterLease() == nil {
		return ErrWriterLeaseLost
	}
	d.healthAuthority.mu.Lock()
	if d.healthAuthority.gate == nil {
		d.healthAuthority.gate = &healthAdmissionGate{}
	}
	d.healthAuthority.mu.Unlock()
	d.healthAuthority.required.Store(true)
	return nil
}

// EnableHealthAuthority installs the guards and enables strict lease enforcement for a normal leased manager.
func (d *DB) EnableHealthAuthority(ctx context.Context) error {
	if err := d.InstallHealthAuthorityGuards(ctx); err != nil {
		return err
	}
	return d.RequireHealthAuthorityLease()
}

func healthTriggerName(table string) string { return "health_authority_" + table + "_guard" }

var healthLegacyTables = []string{
	"health_intake",
	"health_strength_exercises",
	"health_strength_sets",
	"health_strength_workouts",
	"health_strength_drafts",
	"health_tells",
	"health_archive_streams",
	"health_archive_sources",
	"health_archive_devices",
	"health_archive_samples",
	"health_archive_batches",
	"health_archive_progress",
}

var healthProtectedSettings = map[string]bool{
	"health.intake":                true,
	"health.items":                 true,
	"health.intake.water_reminder": true,
	"health.intake.water_import":   true,
	"health.archive":               true,
	"health.training_chat":         true,
	"health.main_chat":             true,
}

// HealthSettingProtected reports whether a settings key belongs to the Health write fence.
func HealthSettingProtected(key string) bool {
	return healthProtectedSettings[key] || strings.HasPrefix(key, "health.workout.receipt.")
}

func (d *DB) checkHealthLeaseTx(ctx context.Context, tx pgx.Tx) error {
	if !d.healthAuthority.required.Load() {
		return nil
	}
	lease := d.WriterLease()
	if lease == nil {
		return ErrWriterLeaseLost
	}
	return d.checkWriterLeaseTx(ctx, tx, lease)
}

// checkHealthWriteTx locks the authority row in the same transaction as the write. FOR KEY SHARE excludes Freeze's
// FOR UPDATE and is held through COMMIT, closing the check-to-commit window. The SQL trigger repeats the lock for raw
// SQL and older binaries. When the serving Manager opted in, a missing, probationary or stale lease is rejected.
func (d *DB) checkHealthWriteTx(ctx context.Context, tx pgx.Tx) error {
	if d.sets == HubSet {
		return nil
	}
	if d.healthAuthority.required.Load() {
		d.healthAuthority.mu.RLock()
		gate := d.healthAuthority.gate
		d.healthAuthority.mu.RUnlock()
		if gate == nil {
			return ErrHealthAuthorityUnavailable
		}
		if err := gate.enter(); err != nil {
			return err
		}
		if err := d.checkHealthLeaseTx(ctx, tx); err != nil {
			return err
		}
	} else if !d.healthAuthority.guards.Load() {
		return nil
	}
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM health_authority WHERE singleton = 1 FOR KEY SHARE`).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrHealthAuthorityUnavailable
	}
	if err != nil {
		return err
	}
	if state != HealthAuthorityLegacy {
		return ErrHealthAuthorityClosed
	}
	return nil
}

// checkHealthSettingsTx checks only transactions that actually mutate a protected key. Unrelated settings take no
// authority lock and remain writable in every state.
func (d *DB) checkHealthSettingsTx(ctx context.Context, tx pgx.Tx, keys ...string) error {
	protected := false
	for _, key := range keys {
		if HealthSettingProtected(key) {
			protected = true
			break
		}
	}
	if !protected {
		return nil
	}
	return d.checkHealthWriteTx(ctx, tx)
}

// CloseHealthAdmission stops new Health operations. Freeze then locks the authority row FOR UPDATE to wait for
// already-admitted transactions in this and every other process, including old binaries.
func (d *DB) CloseHealthAdmission() {
	d.healthAuthority.mu.RLock()
	gate := d.healthAuthority.gate
	d.healthAuthority.mu.RUnlock()
	if gate != nil {
		gate.close()
	}
}

func (d *DB) requireAuthorityLease(ctx context.Context, tx pgx.Tx) error {
	lease := d.WriterLease()
	if lease == nil {
		return ErrWriterLeaseLost
	}
	return d.checkWriterLeaseTx(ctx, tx, lease)
}

// FreezeHealthAuthority closes admission and durably moves LEGACY -> FROZEN. The state lock waits for earlier
// trigger-locked writers, so a successful return means no earlier legacy write remains in flight. A repeated freeze
// after a lost response returns the already-frozen successor epoch. Freeze does not advance the data generation: an
// abort can return to LEGACY without making older binaries incompatible.
func (d *DB) FreezeHealthAuthority(ctx context.Context, expectedEpoch int64) (out HealthAuthority, err error) {
	d.CloseHealthAdmission()
	defer func() {
		if err == nil {
			return
		}
		// A rejected attempt (stale epoch or lost lease) must not disable this process if the database is still
		// LEGACY at the same epoch. A successful concurrent freeze stays closed.
		state, epoch, readErr := d.HealthAuthorityState(context.WithoutCancel(ctx))
		if readErr == nil && state == HealthAuthorityLegacy && epoch == expectedEpoch {
			d.healthAuthority.mu.Lock()
			d.healthAuthority.gate = &healthAdmissionGate{}
			d.healthAuthority.mu.Unlock()
		}
	}()
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := d.requireAuthorityLease(ctx, tx); err != nil {
			return err
		}
		var state string
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT state, epoch FROM health_authority WHERE singleton = 1 FOR UPDATE`).Scan(&state, &epoch); err != nil {
			return err
		}
		if state == HealthAuthorityFrozen && epoch == expectedEpoch+1 {
			out.Epoch, out.State = epoch, state
			return nil
		}
		if state != HealthAuthorityLegacy || epoch != expectedEpoch {
			return ErrHealthAuthorityConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE health_authority SET state = 'FROZEN', epoch = epoch + 1
			WHERE singleton = 1 AND state = 'LEGACY' AND epoch = $1`, expectedEpoch); err != nil {
			return err
		}
		out.Epoch, out.State = epoch+1, HealthAuthorityFrozen
		return nil
	})
	return out, err
}

// AbortHealthAuthority returns an unclaimed FROZEN database to LEGACY. It is forbidden after CLAIMED. The epoch
// advances so delayed freeze/claim responses cannot act on the resumed database.
func (d *DB) AbortHealthAuthority(ctx context.Context, expectedEpoch int64) (HealthAuthority, error) {
	var out HealthAuthority
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := d.requireAuthorityLease(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE health_authority SET state = 'LEGACY', epoch = epoch + 1,
			failure_stage = '', error_class = '', updated_at = now()
			WHERE singleton = 1 AND state = 'FROZEN' AND epoch = $1`, expectedEpoch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrHealthAuthorityConflict
		}
		return tx.QueryRow(ctx, `SELECT state, epoch FROM health_authority WHERE singleton = 1`).Scan(&out.State, &out.Epoch)
	})
	if err == nil {
		d.healthAuthority.mu.Lock()
		d.healthAuthority.gate = &healthAdmissionGate{}
		d.healthAuthority.mu.Unlock()
	}
	return out, err
}

// ClaimHealthAuthority atomically commits the selected target and records generation 2. The schema_migrations
// receipt is what an older binary's compatibility policy rejects on rollback. Only FROZEN can be claimed, and only
// at the expected epoch; concurrent claims therefore have one winner. The caller (M4) must already have imported and
// verified the target; M1 performs no import or auto-claim.
func (d *DB) ClaimHealthAuthority(ctx context.Context, claim HealthAuthorityClaim) (HealthAuthority, error) {
	if claim.ExpectedEpoch <= 0 || claim.Target.Extension == "" || claim.Target.StorageKey == "" ||
		claim.Target.SpaceID == "" || claim.Target.InstallationGeneration <= 0 ||
		(claim.Evidence.Source == "" && claim.Evidence.PackageVersion == "" && claim.Evidence.PackageDigest == "" &&
			claim.Evidence.AuthorizationDigest == "") {
		return HealthAuthority{}, ErrHealthAuthorityConflict
	}
	evidence, err := json.Marshal(claim.Evidence)
	if err != nil {
		return HealthAuthority{}, err
	}
	var out HealthAuthority
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.Serializable}, func(tx pgx.Tx) error {
		if err := d.requireAuthorityLease(ctx, tx); err != nil {
			return err
		}
		var state string
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT state, epoch FROM health_authority WHERE singleton = 1 FOR UPDATE`).Scan(&state, &epoch); err != nil {
			return err
		}
		if epoch != claim.ExpectedEpoch || state != HealthAuthorityFrozen {
			return ErrHealthAuthorityConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE health_authority SET state = 'CLAIMED', epoch = epoch + 1,
			target_extension = $2, target_storage_key = $3, target_space_id = $4, installation_generation = $5,
			claim_evidence = $6, failure_stage = '', error_class = '', updated_at = now()
			WHERE singleton = 1 AND state = 'FROZEN' AND epoch = $1`,
			epoch, claim.Target.Extension, claim.Target.StorageKey, claim.Target.SpaceID,
			claim.Target.InstallationGeneration, evidence); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name, part, applied_at)
			VALUES (-3, $1, 'upgrade:manager', now())`, healthAuthorityReceiptName); err != nil {
			return err
		}
		out.State, out.Epoch = HealthAuthorityClaimed, epoch+1
		return nil
	})
	return out, err
}

// HealthAuthorityDataGeneration is the Manager data generation established by an explicit Health CLAIMED transition.
// Generation 2 is already used by the separate Manager-database cutover.
const HealthAuthorityDataGeneration int64 = 3

// HealthAuthorityRollbackReceipt is the durable generation-3 marker understood by the existing ledger. It is not a
// routine installer step: M4/X5 invokes Claim only after owner confirmation and verified migration.
const HealthAuthorityRollbackReceipt = "health-authority-claimed"

const healthAuthorityReceiptName = upgradePrefix + HealthAuthorityRollbackReceipt

// healthAuthorityClaimedOnly permits exactly the Health claim's generation-3 receipt. Any other controlled Manager
// transition keeps the ordinary 1..1 compatibility window, so this exception cannot legitimize an unknown future
// migration or a mixed/cutover database.
func healthAuthorityClaimedOnly(ledger MigrationLedger) bool {
	receipts := ledger.Receipts(ManagerMigrationTrack())
	return len(receipts) == 1 && receipts[0].UnitID == HealthAuthorityRollbackReceipt && receipts[0].Generation == HealthAuthorityDataGeneration
}

// SaveHealthAuthorityMigration stores the M4 checkpoint at an unchanged epoch. It never changes ownership state.
func (d *DB) SaveHealthAuthorityMigration(ctx context.Context, expectedEpoch int64, checkpoint HealthAuthorityMigration) error {
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := d.requireAuthorityLease(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE health_authority SET migration_checkpoint = $2
			WHERE singleton = 1 AND epoch = $1 AND state IN ('FROZEN', 'CLAIMED')`, expectedEpoch, raw)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrHealthAuthorityConflict
		}
		return nil
	})
}

// RecordHealthAuthorityFailure stores only a sanitized stage/error class at an unchanged epoch.
func (d *DB) RecordHealthAuthorityFailure(ctx context.Context, expectedEpoch int64, stage, errorClass string) error {
	if len(stage) > 64 || len(errorClass) > 64 {
		return errors.New("health authority diagnostic is too long")
	}
	tag, err := d.pool.Exec(ctx, `UPDATE health_authority SET failure_stage = $2, error_class = $3
		WHERE singleton = 1 AND epoch = $1`, expectedEpoch, stage, errorClass)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrHealthAuthorityConflict
	}
	return nil
}

// CheckHealthAuthorityStartup fails closed for a claimed database whose guard is incomplete and verifies that the
// persisted state has the expected generation. It never repairs or infers LEGACY from a missing row.
func (d *DB) CheckHealthAuthorityStartup(ctx context.Context) error {
	a, err := d.HealthAuthoritySnapshot(ctx)
	if err != nil {
		return err
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND NOT t.tgisinternal
		AND ((c.relname = ANY($1) AND t.tgname = 'health_authority_' || c.relname || '_guard')
		  OR (c.relname = 'settings' AND t.tgname = 'health_authority_settings_guard'))`, healthLegacyTables).Scan(&count); err != nil {
		return err
	}
	if count != len(healthLegacyTables)+1 {
		return fmt.Errorf("%w: database has %d active guards", ErrHealthAuthorityUnavailable, count)
	}
	if a.State != HealthAuthorityClaimed {
		return nil
	}
	ledger, err := ReadMigrationLedger(ctx, d)
	if err != nil {
		return err
	}
	if ledger.Generation(ManagerMigrationTrack()) < 2 {
		return fmt.Errorf("%w: claimed database lacks rollback-generation receipt", ErrHealthAuthorityUnavailable)
	}
	return nil
}

// PutHealthHostChatSetting is the sole narrow host exception for health.training_chat and health.main_chat after
// CLAIMED. The capability is transaction-local; no generic settings caller can set it through a connection pool.
func (d *DB) PutHealthHostChatSetting(ctx context.Context, key string, value any) error {
	if key != "health.training_chat" && key != "health.main_chat" {
		return ErrHealthAuthorityClosed
	}
	raw, err := marshalSettingJSONB(key, value)
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := d.checkHealthLeaseTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('persona.health_host_chat_write', 'on', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, key, raw)
		return err
	})
}
