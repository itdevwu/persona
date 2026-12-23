package db

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func insertHealthHistorySpace(t *testing.T, d *DB, extensionKey string) string {
	t.Helper()
	spaceID := "health-history-space-" + extensionKey
	_, err := d.pool.Exec(t.Context(), `INSERT INTO extension_storage_spaces
		(id, plugin, extension_key, installed_at, retained, retired_at, state)
		VALUES ($1, NULL, $2, NULL, true, now(), '{}'::jsonb)`, spaceID, extensionKey)
	if err != nil {
		t.Fatal(err)
	}
	return spaceID
}

func putHealthHistoryRecord(t *testing.T, d *DB, spaceID, collection, key string, seq int64, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	putHealthHistoryRawRecord(t, d, spaceID, collection, key, seq, raw)
}

func putHealthHistoryRawRecord(t *testing.T, d *DB, spaceID, collection, key string, seq int64, raw []byte) {
	t.Helper()
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_record_heads (space_id, collection, high_seq)
		VALUES ($1, $2, $3)
		ON CONFLICT (space_id, collection) DO UPDATE
		SET high_seq = greatest(extension_record_heads.high_seq, EXCLUDED.high_seq)`, spaceID, collection, seq); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_records
		(space_id, collection, record_key, sort_key, seq, value_bytes)
		VALUES ($1, $2, $3, $4, $5, $6)`, spaceID, collection, key, []byte(key), seq, raw); err != nil {
		t.Fatal(err)
	}
}

func freezeHealthHistoryAuthority(t *testing.T, d *DB) {
	t.Helper()
	tag, err := d.pool.Exec(t.Context(), `UPDATE health_authority SET state = 'FROZEN', epoch = 2
		WHERE singleton = 1 AND state = 'LEGACY' AND epoch = 1`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("freeze authority: %v (%d rows)", err, tag.RowsAffected())
	}
}

func claimHealthHistoryAuthority(t *testing.T, d *DB, spaceID, storageKey string) {
	t.Helper()
	tag, err := d.pool.Exec(t.Context(), `UPDATE health_authority SET state = 'CLAIMED', epoch = 3,
		target_extension = 'health', target_storage_key = $2, target_space_id = $1,
		installation_generation = 1, claim_evidence = '{"source":"test"}'::jsonb
		WHERE singleton = 1 AND state = 'FROZEN' AND epoch = 2`, spaceID, storageKey)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("claim authority: %v (%d rows)", err, tag.RowsAffected())
	}
}

func openHealthHistory(t *testing.T, d *DB) assistantwire.HealthHistorySource {
	t.Helper()
	source, err := d.OpenHealthRecordHistory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	return source
}

const (
	healthHistoryOldEntry = "00000000-0000-4000-8000-000000000001"
	healthHistoryNewEntry = "claimed-entry-0001"
)

func TestHealthRecordHistoryAuthorityRoutingAndFailClosed(t *testing.T) {
	d, ctx := open(t), t.Context()
	resetHealthAuthorityFixture(t, d)
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if _, _, err := d.HealthIntakeAdd(ctx, assistantwire.HealthIntakeRow{
		ID: healthHistoryOldEntry, Kind: "water", Amount: 250, At: at,
	}); err != nil {
		t.Fatal(err)
	}
	spaceID := insertHealthHistorySpace(t, d, "health")
	putHealthHistoryRecord(t, d, spaceID, healthRecordEntries, healthHistoryNewEntry, 42, map[string]any{
		"id": healthHistoryNewEntry, "kind": "water", "amount_tenths": 300,
		"at": at, "created_at": at,
	})

	for _, state := range []string{"LEGACY", "FROZEN"} {
		if state == "FROZEN" {
			freezeHealthHistoryAuthority(t, d)
		}
		source := openHealthHistory(t, d)
		rows, err := source.HealthIntakeChanges(ctx, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != healthHistoryOldEntry {
			t.Fatalf("%s read %+v, want only the legacy entry", state, rows)
		}
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
	}

	claimHealthHistoryAuthority(t, d, spaceID, "health")
	source := openHealthHistory(t, d)
	rows, err := source.HealthIntakeChanges(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != healthHistoryNewEntry || rows[0].Seq != 42 || rows[0].Amount != 30 {
		t.Fatalf("CLAIMED read %+v, want only the claimed entry", rows)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	missing := "health-history-missing-space-0001"
	// The row guard correctly forbids changing a CLAIMED target; disable it only to synthesize durable corruption.
	if _, err := d.pool.Exec(ctx, `ALTER TABLE health_authority DISABLE TRIGGER health_authority_row_guard`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE health_authority SET target_space_id = $1 WHERE singleton = 1`, missing); err != nil {
		t.Fatal(err)
	}
	if _, err := d.OpenHealthRecordHistory(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("missing claimed space error = %v, want ErrHealthAuthorityUnavailable", err)
	}

	other := insertHealthHistorySpace(t, d, "other-extension")
	_, err = d.pool.Exec(ctx, `UPDATE health_authority SET target_space_id = $1 WHERE singleton = 1`, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.OpenHealthRecordHistory(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("mismatched claimed space error = %v, want ErrHealthAuthorityUnavailable", err)
	}

	if _, err = d.pool.Exec(ctx, `DELETE FROM health_authority`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.OpenHealthRecordHistory(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("missing authority error = %v, want ErrHealthAuthorityUnavailable", err)
	}
}

func TestHealthRecordHistoryClaimedProjection(t *testing.T) {
	d, ctx := open(t), t.Context()
	resetHealthAuthorityFixture(t, d)
	spaceID := insertHealthHistorySpace(t, d, "health")
	freezeHealthHistoryAuthority(t, d)
	claimHealthHistoryAuthority(t, d, spaceID, "health")
	at := time.Date(2026, 12, 23, 10, 0, 0, 123000000, time.UTC)
	deletedAt := at.Add(time.Hour)

	putHealthHistoryRecord(t, d, spaceID, healthRecordEntries, "entry-live", 42, map[string]any{
		"id": "entry-live", "kind": "water", "amount_tenths": 255, "at": at,
		"note": "hello", "created_at": at,
	})
	putHealthHistoryRecord(t, d, spaceID, healthRecordEntries, "entry-deleted", 43, map[string]any{
		"id": "entry-deleted", "kind": "protein", "amount_tenths": 120, "at": at,
		"created_at": at, "deleted_at": deletedAt,
	})

	putHealthHistoryRecord(t, d, spaceID, healthRecordExercises, "ex_exercise-1", 1, map[string]any{
		"id": "exercise-1", "name": "History Press", "created_at": at, "updated_at": at,
	})
	putHealthHistoryRecord(t, d, spaceID, healthRecordWorkouts, "workout_workout-1", 1, map[string]any{
		"id": "workout-1", "start": at, "end": at.Add(45 * time.Minute), "created_at": at,
	})
	putHealthHistoryRecord(t, d, spaceID, healthRecordSets, "set-1", 42, map[string]any{
		"id": "set-1", "exercise_id": "exercise-1", "weight_kg": 40.25, "weight_hundredths": 4025,
		"reps": 10, "warmup": false, "at": at, "workout_id": "workout-1", "draft_id": "draft-1",
		"created_at": at,
	})
	putHealthHistoryRecord(t, d, spaceID, healthRecordSets, "set-2", 43, map[string]any{
		"id": "set-2", "exercise_id": "exercise-1", "weight_kg": 35, "reps": 12,
		"at": at, "created_at": at, "deleted_at": deletedAt,
	})

	metadata := []byte(`{"source":"device","blob":"` + strings.Repeat("m", 96) + `"}`)
	metadataDigest := sha256.Sum256(metadata)
	metaCut := len(metadata) / 2
	metaParts := &healthFieldParts{
		Digest: hex.EncodeToString(metadataDigest[:]), Size: len(metadata),
		Keys: []string{"part-meta-0", "part-meta-1"},
	}
	putHealthHistoryRawRecord(t, d, spaceID, healthRecordParts, metaParts.Keys[0], 1, metadata[:metaCut])
	putHealthHistoryRawRecord(t, d, spaceID, healthRecordParts, metaParts.Keys[1], 2, metadata[metaCut:])

	associations := []byte(`[{"uuid":"00000000-0000-4000-8000-000000000009","type":"heart_rate"}]`)
	assocDigest := sha256.Sum256(associations)
	assocParts := &healthFieldParts{
		Digest: hex.EncodeToString(assocDigest[:]), Size: len(associations), Keys: []string{"part-assoc-0"},
	}
	putHealthHistoryRawRecord(t, d, spaceID, healthRecordParts, assocParts.Keys[0], 3, associations)

	putHealthHistoryRecord(t, d, spaceID, healthRecordRefs, "src-1", 1, map[string]any{
		"bundle_id": "com.example.health", "name": "Test Source", "version": "7",
	})
	putHealthHistoryRecord(t, d, spaceID, healthRecordRefs, "dev-1", 2, map[string]any{
		"name": "Test Phone", "model": "TestModel", "hardware": "hw", "product_type": "iPhone17,1",
	})
	sampleUUID := "00000000-0000-4000-8000-000000000002"
	putHealthHistoryRecord(t, d, spaceID, healthRecordSamples, sampleUUID, 42, map[string]any{
		"uuid": sampleUUID, "op": "upsert", "revision": 3, "type": "heart_rate", "class": "quantity",
		"start": at, "end": at.Add(time.Minute), "tz": "Asia/Shanghai", "tz_source": "iana",
		"value": 62.5, "unit": "count/min", "source_ref": "src-1", "device_ref": "dev-1",
		"metadata_part": metaParts, "extra": map[string]any{"session": "abc"},
		"associations_part": assocParts, "generation": 2, "received_at": at,
	})
	putHealthHistoryRecord(t, d, spaceID, healthRecordObservations, "obs_"+sampleUUID, 42, map[string]any{
		"stream": "stream-1", "generation": 9,
	})
	deletedUUID := "00000000-0000-4000-8000-000000000003"
	putHealthHistoryRecord(t, d, spaceID, healthRecordSamples, deletedUUID, 43, map[string]any{
		"uuid": deletedUUID, "op": "delete", "revision": 4, "type": "heart_rate", "class": "quantity",
		"start": at, "end": at, "value": 61, "unit": "count/min", "generation": 2,
		"received_at": at, "deleted_at": deletedAt, "reason": "healthkit",
	})
	stepsUUID := "00000000-0000-4000-8000-000000000004"
	putHealthHistoryRecord(t, d, spaceID, healthRecordSamples, stepsUUID, 44, map[string]any{
		"uuid": stepsUUID, "op": "upsert", "revision": 1, "type": "steps", "class": "quantity",
		"start": at, "end": at, "value": 100, "unit": "count", "received_at": at,
	})

	source := openHealthHistory(t, d)
	intake, err := source.HealthIntakeChanges(ctx, 41, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(intake) != 2 || intake[0].Seq != 42 || intake[0].Amount != 25.5 || intake[0].Note != "hello" ||
		intake[1].DeletedAt == nil || !intake[1].DeletedAt.Equal(deletedAt) {
		t.Fatalf("intake projection = %+v", intake)
	}

	strength, err := source.HealthStrengthHistory(ctx, 41, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(strength) != 2 || strength[0].ExerciseName != "History Press" || strength[0].Weight != 40.25 ||
		strength[0].WorkoutID == nil || *strength[0].WorkoutID != "workout-1" ||
		strength[0].DraftID == nil || *strength[0].DraftID != "draft-1" ||
		!strength[0].WorkoutStart.Equal(at) || !strength[0].WorkoutEnd.Equal(at.Add(45*time.Minute)) ||
		strength[1].DeletedAt == nil {
		t.Fatalf("strength projection = %+v", strength)
	}

	page, err := source.HealthArchiveChanges(ctx, 41, 1, []assistantwire.HealthArchiveSampleType{"heart_rate"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Changes) != 1 || !page.HasMore || page.Next != "42" || page.HighWater != "44" {
		t.Fatalf("archive first page = %+v", page)
	}
	sample := page.Changes[0]
	if sample.UUID != assistantwire.HealthArchiveSampleUUID(sampleUUID) || sample.Seq != 42 ||
		sample.SourceBundle != "com.example.health" || sample.SourceName != "Test Source" || sample.SourceVer != "7" ||
		sample.Device.Name != "Test Phone" || sample.Device.ProductType != "iPhone17,1" ||
		sample.Stream != "stream-1" || sample.Generation != 9 || sample.Value == nil || *sample.Value != 62.5 {
		t.Fatalf("archive sample refs = %+v", sample)
	}
	var metadataObject map[string]any
	if err := json.Unmarshal(sample.Metadata, &metadataObject); err != nil || metadataObject["source"] != "device" {
		t.Fatalf("rebuilt metadata = %s, err=%v", sample.Metadata, err)
	}
	var extraObject map[string]any
	if err := json.Unmarshal(sample.Extra, &extraObject); err != nil || extraObject["session"] != "abc" {
		t.Fatalf("extra = %s, err=%v", sample.Extra, err)
	}
	if len(sample.Associations) != 1 || sample.Associations[0].UUID != "00000000-0000-4000-8000-000000000009" {
		t.Fatalf("rebuilt associations = %+v", sample.Associations)
	}

	page, err = source.HealthArchiveChanges(ctx, 42, 1, []assistantwire.HealthArchiveSampleType{"heart_rate"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Changes) != 1 || page.Changes[0].Op != assistantwire.HealthArchiveDelete ||
		page.Changes[0].Reason != assistantwire.HealthArchiveDeletedByHealthKit || page.Changes[0].DeletedAt.IsZero() ||
		page.HasMore || page.Next != "44" {
		t.Fatalf("archive tombstone page = %+v", page)
	}
	page, err = source.HealthArchiveChanges(ctx, 43, 10, []assistantwire.HealthArchiveSampleType{"steps"})
	if err != nil || len(page.Changes) != 1 || page.Changes[0].UUID != assistantwire.HealthArchiveSampleUUID(stepsUUID) {
		t.Fatalf("archive type filter skipped steps: %+v %v", page, err)
	}
}

func TestHealthRecordHistorySnapshotIsFixedForOneSource(t *testing.T) {
	d, ctx := open(t), t.Context()
	resetHealthAuthorityFixture(t, d)
	spaceID := insertHealthHistorySpace(t, d, "health")
	freezeHealthHistoryAuthority(t, d)
	claimHealthHistoryAuthority(t, d, spaceID, "health")
	for seq := int64(1); seq <= 3; seq++ {
		putHealthHistoryRecord(t, d, spaceID, healthRecordEntries, "entry-"+string(rune('0'+seq)), seq,
			map[string]any{"id": "entry", "kind": "water", "amount_tenths": 10})
	}
	source := openHealthHistory(t, d)
	first, err := source.HealthIntakeChanges(ctx, 0, 1)
	if err != nil || len(first) != 1 || first[0].Seq != 1 {
		t.Fatalf("first page = %+v %v", first, err)
	}
	putHealthHistoryRecord(t, d, spaceID, healthRecordEntries, "entry-4", 4,
		map[string]any{"id": "entry-4", "kind": "water", "amount_tenths": 10})
	second, err := source.HealthIntakeChanges(ctx, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 2 || second[0].Seq != 2 || second[1].Seq != 3 {
		t.Fatalf("second page changed source snapshot: %+v", second)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openHealthHistory(t, d)
	third, err := reopened.HealthIntakeChanges(ctx, 3, 10)
	if err != nil || len(third) != 1 || third[0].Seq != 4 {
		t.Fatalf("new source did not see the committed record: %+v %v", third, err)
	}
}

func TestHealthRecordHistoryRetainedRestoreAndExplicitPurge(t *testing.T) {
	d, ctx := open(t), t.Context()
	resetHealthAuthorityFixture(t, d)
	fixture := newRecordFixtureSpace(t, d, "health")
	putHealthHistoryRecord(t, d, fixture.spaceID, healthRecordEntries, "retained-entry", 7,
		map[string]any{"id": "retained-entry", "kind": "water", "amount_tenths": 10})
	freezeHealthHistoryAuthority(t, d)
	claimHealthHistoryAuthority(t, d, fixture.spaceID, fixture.row.StorageKey())

	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET enabled = false WHERE id = $1`, fixture.row.ID); err != nil {
		t.Fatal(err)
	}
	assertReadable := func(stage string) {
		t.Helper()
		source, err := d.OpenHealthRecordHistory(ctx)
		if err != nil {
			t.Fatalf("%s: open: %v", stage, err)
		}
		defer source.Close()
		rows, err := source.HealthIntakeChanges(ctx, 0, 10)
		if err != nil || len(rows) != 1 || rows[0].ID != "retained-entry" {
			t.Fatalf("%s: rows=%+v err=%v", stage, rows, err)
		}
	}
	assertReadable("disabled")

	if err := d.DeleteExtensionRecordRetainingData(ctx, fixture.row, true); err != nil {
		t.Fatalf("retained uninstall: %v", err)
	}
	assertReadable("retained uninstall")

	reinstalled := newRecordFixtureSpace(t, d, "health")
	if _, err := d.ExtensionStorage(ctx, reinstalled.scope, fixtureInitial(), fixtureStorageUpdate("")); err != nil {
		t.Fatalf("reset reinstalled target to its pristine state: %v", err)
	}
	owner := reinstalled.scope
	owner.Owner = true
	if err := d.RestoreExtensionStorage(ctx, owner, fixture.spaceID, "restore-request", "restore-fingerprint",
		fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatalf("explicit restore: %v", err)
	}
	assertReadable("explicit restore")

	if err := d.DeleteExtensionRecordRetainingData(ctx, reinstalled.row, false); err != nil {
		t.Fatalf("explicit permanent purge: %v", err)
	}
	if _, err := d.OpenHealthRecordHistory(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("purged target error = %v, want unavailable without legacy fallback", err)
	}
}
