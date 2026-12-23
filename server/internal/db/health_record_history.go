package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// HealthRecordHistory is the host's read-only projection of the claimed Health RecordStore space. One value is
// opened per HTTP request or NDJSON export and keeps the same repeatable-read transaction for every page, so source
// selection and the visible records cannot change midway through. It never opens an extension runtime.
type HealthRecordHistory struct {
	tx      pgx.Tx
	claimed bool
	spaceID string
}

const (
	healthRecordExtension    = "health"
	healthRecordEntries      = "entries"
	healthRecordSets         = "strength_sets"
	healthRecordExercises    = "strength_exercises"
	healthRecordWorkouts     = "strength_workouts"
	healthRecordSamples      = "archive_samples"
	healthRecordObservations = "archive_observations"
	healthRecordRefs         = "archive_refs"
	healthRecordParts        = "archive_parts"
	healthRecordReadBatch    = 256
)

// OpenHealthRecordHistory fixes the persisted authority and the database snapshot for one history read. LEGACY and
// FROZEN read the old tables. CLAIMED requires an intact target identity; a missing or mismatched stable space fails
// closed instead of falling back to the old tables.
func (d *DB) OpenHealthRecordHistory(ctx context.Context) (_ assistantwire.HealthHistorySource, err error) {
	if d.sets == HubSet {
		return nil, fmt.Errorf("%w: health history requires the manager database", ErrHealthAuthorityUnavailable)
	}
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
		}
	}()
	authority, err := readHealthAuthority(ctx, tx)
	if err != nil {
		return nil, err
	}
	source := &HealthRecordHistory{tx: tx}
	switch authority.State {
	case HealthAuthorityLegacy, HealthAuthorityFrozen:
		return source, nil
	case HealthAuthorityClaimed:
		target := authority.Target
		if target.Extension != healthRecordExtension || target.StorageKey == "" || target.SpaceID == "" ||
			target.InstallationGeneration <= 0 {
			return nil, fmt.Errorf("%w: incomplete claimed target", ErrHealthAuthorityUnavailable)
		}
		var extensionKey string
		err := tx.QueryRow(ctx, `SELECT extension_key FROM extension_storage_spaces WHERE id = $1`, target.SpaceID).Scan(&extensionKey)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: claimed space is gone", ErrHealthAuthorityUnavailable)
		}
		if err != nil {
			return nil, err
		}
		if extensionKey != target.Extension {
			return nil, fmt.Errorf("%w: claimed space belongs to another extension", ErrHealthAuthorityUnavailable)
		}
		source.claimed, source.spaceID = true, target.SpaceID
		return source, nil
	default:
		return nil, fmt.Errorf("%w: unknown state %q", ErrHealthAuthorityUnavailable, authority.State)
	}
}

// Close ends the read snapshot. It is safe to call after a completed export or a client disconnect.
func (s *HealthRecordHistory) Close() error {
	if s == nil || s.tx == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := s.tx.Rollback(ctx)
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return err
}

// HealthIntakeChanges reads intake records in their preserved sequence order.
func (s *HealthRecordHistory) HealthIntakeChanges(ctx context.Context, after int64, limit int) ([]assistantwire.HealthIntakeRow, error) {
	if !s.claimed {
		return healthIntakeChanges(ctx, s.tx, after, limit)
	}
	rows, err := s.listValues(ctx, healthRecordEntries, after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]assistantwire.HealthIntakeRow, 0, len(rows))
	for _, item := range rows {
		var dto struct {
			ID           string     `json:"id"`
			Kind         string     `json:"kind"`
			AmountTenths int64      `json:"amount_tenths"`
			At           time.Time  `json:"at"`
			Note         string     `json:"note"`
			CreatedAt    time.Time  `json:"created_at"`
			DeletedAt    *time.Time `json:"deleted_at"`
		}
		if err := json.Unmarshal(item.data, &dto); err != nil {
			return nil, fmt.Errorf("decode claimed intake record: %w", err)
		}
		row := assistantwire.HealthIntakeRow{
			ID: dto.ID, Kind: dto.Kind, Amount: float64(dto.AmountTenths) / 10,
			At: dto.At.UTC(), Note: dto.Note, Seq: item.seq, CreatedAt: dto.CreatedAt.UTC(),
		}
		if dto.DeletedAt != nil {
			deleted := dto.DeletedAt.UTC()
			row.DeletedAt = &deleted
		}
		out = append(out, row)
	}
	return out, nil
}

// HealthStrengthHistory reads sets with the exercise name and workout window joined from the same claimed space.
func (s *HealthRecordHistory) HealthStrengthHistory(ctx context.Context, after int64, limit int) ([]assistantwire.HealthStrengthHistoryRow, error) {
	if !s.claimed {
		return healthStrengthHistory(ctx, s.tx, after, limit)
	}
	rows, err := s.listValues(ctx, healthRecordSets, after, limit)
	if err != nil {
		return nil, err
	}
	type setDTO struct {
		ID               string     `json:"id"`
		ExerciseID       string     `json:"exercise_id"`
		WeightKg         float64    `json:"weight_kg"`
		WeightHundredths *int64     `json:"weight_hundredths,omitempty"`
		Reps             int        `json:"reps"`
		Warmup           bool       `json:"warmup"`
		At               time.Time  `json:"at"`
		WorkoutID        string     `json:"workout_id,omitempty"`
		DraftID          string     `json:"draft_id,omitempty"`
		CreatedAt        time.Time  `json:"created_at"`
		DeletedAt        *time.Time `json:"deleted_at,omitempty"`
	}
	dtos := make([]setDTO, 0, len(rows))
	exerciseKeys, workoutKeys := []string{}, []string{}
	for _, item := range rows {
		var dto setDTO
		if err := json.Unmarshal(item.data, &dto); err != nil {
			return nil, fmt.Errorf("decode claimed strength set: %w", err)
		}
		dtos = append(dtos, dto)
		exerciseKeys = append(exerciseKeys, "ex_"+dto.ExerciseID)
		if dto.WorkoutID != "" {
			workoutKeys = append(workoutKeys, "workout_"+dto.WorkoutID)
		}
	}
	exercises, err := s.readRecordBytes(ctx, healthRecordExercises, exerciseKeys)
	if err != nil {
		return nil, err
	}
	workouts, err := s.readRecordBytes(ctx, healthRecordWorkouts, workoutKeys)
	if err != nil {
		return nil, err
	}
	out := make([]assistantwire.HealthStrengthHistoryRow, 0, len(dtos))
	for i, dto := range dtos {
		weight := dto.WeightKg
		if dto.WeightHundredths != nil {
			weight = float64(*dto.WeightHundredths) / 100
		}
		row := assistantwire.HealthStrengthHistoryRow{StrengthSet: assistantwire.StrengthSet{
			ID: dto.ID, ExerciseID: dto.ExerciseID, Weight: weight, Reps: dto.Reps, Warmup: dto.Warmup,
			At: dto.At.UTC(), Seq: rows[i].seq, CreatedAt: dto.CreatedAt.UTC(),
		}}
		if dto.WorkoutID != "" {
			row.WorkoutID = healthStringPointer(dto.WorkoutID)
			var workout struct {
				Start *time.Time `json:"start"`
				End   *time.Time `json:"end"`
			}
			if raw, ok := workouts["workout_"+dto.WorkoutID]; ok {
				if err := json.Unmarshal(raw, &workout); err != nil {
					return nil, fmt.Errorf("decode claimed workout: %w", err)
				}
				if workout.Start != nil && !workout.Start.IsZero() {
					row.WorkoutStart = workout.Start.UTC()
				}
				if workout.End != nil && !workout.End.IsZero() {
					row.WorkoutEnd = workout.End.UTC()
				}
			}
		}
		if dto.DraftID != "" {
			row.DraftID = healthStringPointer(dto.DraftID)
		}
		if dto.DeletedAt != nil {
			deleted := dto.DeletedAt.UTC()
			row.DeletedAt = &deleted
		}
		if raw, ok := exercises["ex_"+dto.ExerciseID]; ok {
			var exercise struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &exercise); err != nil {
				return nil, fmt.Errorf("decode claimed exercise: %w", err)
			}
			row.ExerciseName = exercise.Name
		}
		out = append(out, row)
	}
	return out, nil
}

// HealthArchiveChanges reads archive samples, resolving source/device references and reassembling large fields from
// archive_parts. The head high water and every page come from the same snapshot.
func (s *HealthRecordHistory) HealthArchiveChanges(ctx context.Context, after assistantwire.HealthArchiveSeq, limit int,
	types []assistantwire.HealthArchiveSampleType) (assistantwire.HealthArchiveChanges, error) {
	if !s.claimed {
		var high int64
		if err := s.tx.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM health_archive_samples`).Scan(&high); err != nil {
			return assistantwire.HealthArchiveChanges{}, err
		}
		return healthArchiveChanges(ctx, s.tx, high, after, limit, types)
	}
	var high int64
	err := s.tx.QueryRow(ctx, `SELECT high_seq FROM extension_record_heads
		WHERE space_id = $1 AND collection = $2`, s.spaceID, healthRecordSamples).Scan(&high)
	if errors.Is(err, pgx.ErrNoRows) {
		high = 0
	} else if err != nil {
		return assistantwire.HealthArchiveChanges{}, err
	}
	names := make([]string, len(types))
	for i, of := range types {
		names[i] = string(of)
	}
	rows, err := s.tx.Query(ctx, `SELECT seq, value_bytes FROM extension_records
		WHERE space_id = $1 AND collection = $2 AND seq > $3 AND seq <= $4
		AND (cardinality($5::text[]) = 0 OR convert_from(value_bytes, 'UTF8')::jsonb ->> 'type' = ANY($5::text[]))
		ORDER BY seq LIMIT $6`, s.spaceID, healthRecordSamples, int64(after), high, names, limit+1)
	if err != nil {
		return assistantwire.HealthArchiveChanges{}, err
	}
	items := []healthArchiveSampleItem{}
	for rows.Next() {
		var item healthArchiveSampleItem
		var raw []byte
		if err := rows.Scan(&item.seq, &raw); err != nil {
			rows.Close()
			return assistantwire.HealthArchiveChanges{}, err
		}
		if err := json.Unmarshal(raw, &item.dto); err != nil {
			rows.Close()
			return assistantwire.HealthArchiveChanges{}, fmt.Errorf("decode claimed archive sample: %w", err)
		}
		items = append(items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return assistantwire.HealthArchiveChanges{}, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	changes, err := s.hydrateArchiveSamples(ctx, items)
	if err != nil {
		return assistantwire.HealthArchiveChanges{}, err
	}
	next := max(int64(after), high)
	if hasMore && len(changes) > 0 {
		next = int64(changes[len(changes)-1].Seq)
	}
	return assistantwire.HealthArchiveChanges{
		Changes: changes, Next: strconv.FormatInt(next, 10), HasMore: hasMore, HighWater: strconv.FormatInt(high, 10),
	}, nil
}

type healthSeqValue struct {
	seq  int64
	data []byte
}

func (s *HealthRecordHistory) listValues(ctx context.Context, collection string, after int64, limit int) ([]healthSeqValue, error) {
	rows, err := s.tx.Query(ctx, `SELECT seq, value_bytes FROM extension_records
		WHERE space_id = $1 AND collection = $2 AND seq > $3 ORDER BY seq LIMIT $4`,
		s.spaceID, collection, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []healthSeqValue{}
	for rows.Next() {
		var item healthSeqValue
		if err := rows.Scan(&item.seq, &item.data); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *HealthRecordHistory) readRecordBytes(ctx context.Context, collection string, keys []string) (map[string][]byte, error) {
	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, key)
	}
	out := make(map[string][]byte, len(unique))
	for start := 0; start < len(unique); start += healthRecordReadBatch {
		end := min(start+healthRecordReadBatch, len(unique))
		rows, err := s.tx.Query(ctx, `SELECT record_key, value_bytes FROM extension_records
			WHERE space_id = $1 AND collection = $2 AND record_key = ANY($3::text[])`,
			s.spaceID, collection, unique[start:end])
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key string
			var data []byte
			if err := rows.Scan(&key, &data); err != nil {
				rows.Close()
				return nil, err
			}
			out[key] = data
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type healthFieldParts struct {
	Digest string   `json:"digest"`
	Size   int      `json:"size"`
	Keys   []string `json:"keys"`
}

type healthArchiveSampleItem struct {
	seq int64
	dto healthArchiveSampleDTO
}

type healthArchiveSampleDTO struct {
	UUID             string                                   `json:"uuid"`
	Op               string                                   `json:"op"`
	Revision         int                                      `json:"revision"`
	Of               string                                   `json:"type"`
	Class            string                                   `json:"class"`
	Start            *time.Time                               `json:"start"`
	End              *time.Time                               `json:"end"`
	TZ               string                                   `json:"tz"`
	TZSource         string                                   `json:"tz_source"`
	Value            *float64                                 `json:"value"`
	ValueLabel       string                                   `json:"value_label"`
	Unit             string                                   `json:"unit"`
	SourceRef        string                                   `json:"source_ref"`
	DeviceRef        string                                   `json:"device_ref"`
	Metadata         json.RawMessage                          `json:"metadata"`
	Extra            json.RawMessage                          `json:"extra"`
	MetadataPart     *healthFieldParts                        `json:"metadata_part"`
	ExtraPart        *healthFieldParts                        `json:"extra_part"`
	Associations     []assistantwire.HealthArchiveAssociation `json:"associations"`
	AssociationsPart *healthFieldParts                        `json:"associations_part"`
	Generation       int                                      `json:"generation"`
	ReceivedAt       *time.Time                               `json:"received_at"`
	DeletedAt        *time.Time                               `json:"deleted_at"`
	Reason           string                                   `json:"reason"`
}

func (s *HealthRecordHistory) hydrateArchiveSamples(ctx context.Context, items []healthArchiveSampleItem) ([]assistantwire.HealthArchiveSample, error) {
	if len(items) == 0 {
		return []assistantwire.HealthArchiveSample{}, nil
	}
	observationKeys, refKeys, partKeys := []string{}, []string{}, []string{}
	for _, item := range items {
		dto := &item.dto
		observationKeys = append(observationKeys, "obs_"+dto.UUID)
		refKeys = append(refKeys, dto.SourceRef, dto.DeviceRef)
		partKeys = appendHealthPartKeys(partKeys, dto.MetadataPart, dto.ExtraPart, dto.AssociationsPart)
	}
	observations, err := s.readRecordBytes(ctx, healthRecordObservations, observationKeys)
	if err != nil {
		return nil, err
	}
	refs, err := s.readRecordBytes(ctx, healthRecordRefs, refKeys)
	if err != nil {
		return nil, err
	}
	parts, err := s.readRecordBytes(ctx, healthRecordParts, partKeys)
	if err != nil {
		return nil, err
	}
	out := make([]assistantwire.HealthArchiveSample, 0, len(items))
	for _, item := range items {
		dto := &item.dto
		op := assistantwire.HealthArchiveOp(dto.Op)
		if !op.Valid() {
			return nil, fmt.Errorf("decode claimed archive sample: invalid op %q", dto.Op)
		}
		metadata, err := restoreHealthField(dto.Metadata, dto.MetadataPart, parts)
		if err != nil {
			return nil, err
		}
		extra, err := restoreHealthField(dto.Extra, dto.ExtraPart, parts)
		if err != nil {
			return nil, err
		}
		associations := append([]assistantwire.HealthArchiveAssociation(nil), dto.Associations...)
		if dto.AssociationsPart != nil {
			raw, err := restoreHealthField(nil, dto.AssociationsPart, parts)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &associations); err != nil {
				return nil, fmt.Errorf("decode claimed archive associations: %w", err)
			}
		}
		sample := assistantwire.HealthArchiveSample{
			Seq: assistantwire.HealthArchiveSeq(item.seq), Op: op, UUID: assistantwire.HealthArchiveSampleUUID(dto.UUID),
			Revision: dto.Revision, Of: assistantwire.HealthArchiveSampleType(dto.Of),
			Class: assistantwire.HealthArchiveSampleKind(dto.Class), Start: healthArchiveHistoryTime(dto.Start),
			End: healthArchiveHistoryTime(dto.End), TZ: dto.TZ,
			TZSource: assistantwire.HealthArchiveTZSource(dto.TZSource), Value: dto.Value,
			ValueLabel: dto.ValueLabel, Unit: dto.Unit, Metadata: assistantwire.HealthArchiveMetadata(healthNullableJSON(metadata)),
			Extra: assistantwire.HealthArchiveExtra(healthNullableJSON(extra)), Associations: associations,
			Generation: dto.Generation, ReceivedAt: healthArchiveHistoryTime(dto.ReceivedAt),
			DeletedAt: healthArchiveHistoryTime(dto.DeletedAt), Reason: assistantwire.HealthArchiveDeleteReason(dto.Reason),
		}
		if dto.SourceRef != "" {
			raw, ok := refs[dto.SourceRef]
			if !ok {
				return nil, errors.New("claimed archive source reference is missing")
			}
			var source assistantwire.HealthArchiveSource
			if err := json.Unmarshal(raw, &source); err != nil {
				return nil, fmt.Errorf("decode claimed archive source: %w", err)
			}
			sample.SourceBundle, sample.SourceName, sample.SourceVer = source.BundleID, source.Name, source.Version
		}
		if dto.DeviceRef != "" {
			raw, ok := refs[dto.DeviceRef]
			if !ok {
				return nil, errors.New("claimed archive device reference is missing")
			}
			if err := json.Unmarshal(raw, &sample.Device); err != nil {
				return nil, fmt.Errorf("decode claimed archive device: %w", err)
			}
		}
		if raw, ok := observations["obs_"+dto.UUID]; ok {
			var observation struct {
				Stream     string `json:"stream"`
				Generation int    `json:"generation"`
			}
			if err := json.Unmarshal(raw, &observation); err != nil {
				return nil, fmt.Errorf("decode claimed archive observation: %w", err)
			}
			sample.Stream = assistantwire.HealthArchiveStreamID(observation.Stream)
			sample.Generation = observation.Generation
		}
		out = append(out, sample)
	}
	return out, nil
}

func appendHealthPartKeys(keys []string, parts ...*healthFieldParts) []string {
	for _, part := range parts {
		if part != nil {
			keys = append(keys, part.Keys...)
		}
	}
	return keys
}

func restoreHealthField(inline json.RawMessage, part *healthFieldParts, stored map[string][]byte) ([]byte, error) {
	if part == nil {
		return append([]byte(nil), inline...), nil
	}
	raw := make([]byte, 0, part.Size)
	for _, key := range part.Keys {
		chunk, ok := stored[key]
		if !ok {
			return nil, errors.New("claimed archive field part is missing")
		}
		raw = append(raw, chunk...)
	}
	if len(raw) != part.Size {
		return nil, errors.New("claimed archive field part size mismatch")
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != part.Digest {
		return nil, errors.New("claimed archive field part digest mismatch")
	}
	return raw, nil
}

func healthNullableJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return raw
}

func healthArchiveHistoryTime(value *time.Time) assistantwire.HealthArchiveTime {
	if value == nil || value.IsZero() {
		return assistantwire.HealthArchiveTime{}
	}
	return assistantwire.HealthArchiveAt(value.UTC())
}

func healthStringPointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
