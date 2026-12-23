package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The Health archive's store (docs/assistant/health-archive.md "Storage semantics", #18136): one row per HealthKit
// UUID, its latest state or its tombstone. The Health module reaches it through internal/healthhost.

// healthArchiveLock is the archive's one transaction lock: every writer takes it before nextval, so seq order is
// commit order, across manager processes sharing this database too, and a cursor reader never skips a late commit.
const healthArchiveLock = `SELECT pg_advisory_xact_lock(hashtextextended('health_archive', 0))`

// healthArchiveReceiptDays is how long a batch's answer is kept for its retries.
const healthArchiveReceiptDays = 30

// ErrHealthArchiveCursor is a samples cursor this store did not write.
var ErrHealthArchiveCursor = errors.New("health archive: invalid cursor")

// healthArchiveSeen is what the write needs to know of a stored row.
type healthArchiveSeen struct {
	sha      []byte
	deleted  bool
	reason   assistantwire.HealthArchiveDeleteReason
	revision int
}

// healthArchiveContent is what makes two uploads of one uuid the same sample (its content digest).
type healthArchiveContent struct {
	Of           assistantwire.HealthArchiveSampleType    `json:"t"`
	Class        assistantwire.HealthArchiveSampleKind    `json:"k"`
	Start        assistantwire.HealthArchiveTime          `json:"s"`
	End          assistantwire.HealthArchiveTime          `json:"e"`
	TZ           string                                   `json:"z"`
	TZSource     assistantwire.HealthArchiveTZSource      `json:"zs"`
	Value        *float64                                 `json:"v"`
	ValueLabel   string                                   `json:"vl"`
	Unit         string                                   `json:"u"`
	Source       assistantwire.HealthArchiveSource        `json:"src"`
	Device       assistantwire.HealthArchiveDevice        `json:"dev"`
	Metadata     assistantwire.HealthArchiveMetadata      `json:"m"`
	Extra        assistantwire.HealthArchiveExtra         `json:"x"`
	Associations []assistantwire.HealthArchiveAssociation `json:"a"`
}

func (c healthArchiveContent) digest() []byte {
	b, _ := json.Marshal(c) // only marshalable fields
	sum := sha256.Sum256(b)
	return sum[:]
}

func healthArchiveDigest(parts ...string) []byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(strconv.Itoa(len(p))))
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return h.Sum(nil)
}

// archiveJSON is raw JSON for a json column: nil (SQL NULL) when there is none.
func archiveJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// HealthArchiveWrite stores one batch in one transaction and returns its answer; a batch id seen before returns its
// first answer, with Duplicate set, and changes nothing. A sample already stored with the same content takes no new
// sequence number (only the round that saw it moves); different content raises its revision; a tombstone stays one,
// except that one the reconcile made is revived by a new upload. A deletion of an unknown uuid stores a tombstone. A
// batch with Complete ends its stream's round of the type and runs the reconcile, held when the round saw no live
// rows or fewer than half of them. The caller has checked the batch's shape; now is the hub's clock.
func (d *DB) HealthArchiveWrite(ctx context.Context, b assistantwire.HealthArchiveBatch, now time.Time) (res assistantwire.HealthArchiveBatchResult, err error) {
	now = now.UTC()
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.checkHealthWriteTx(ctx, tx); err != nil {
			return err
		}
		res = assistantwire.HealthArchiveBatchResult{Batch: b.Batch, Reconcile: assistantwire.HealthArchiveReconcileNone}
		if _, err := tx.Exec(ctx, healthArchiveLock); err != nil {
			return err
		}
		var stored []byte
		switch err := tx.QueryRow(ctx, `SELECT result FROM health_archive_batches WHERE batch_id = $1`, string(b.Batch)).Scan(&stored); {
		case err == nil:
			if err := json.Unmarshal(stored, &res); err != nil {
				return err
			}
			res.Duplicate = true
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		stream := string(b.Stream.Install)
		if _, err := tx.Exec(ctx, `INSERT INTO health_archive_streams (id, device_model, os_version, app_version, time_zone, created_at, last_batch_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)
			ON CONFLICT (id) DO UPDATE SET device_model = EXCLUDED.device_model, os_version = EXCLUDED.os_version,
				app_version = EXCLUDED.app_version, time_zone = EXCLUDED.time_zone, last_batch_at = EXCLUDED.last_batch_at`,
			stream, b.Stream.DeviceModel, b.Stream.OSVersion, b.Stream.AppVersion, b.Stream.TimeZone, now); err != nil {
			return err
		}
		sourceIDs, err := healthArchiveSourceIDs(ctx, tx, b.Sources)
		if err != nil {
			return err
		}
		deviceIDs, err := healthArchiveDeviceIDs(ctx, tx, b.Devices)
		if err != nil {
			return err
		}
		seen, err := healthArchiveStored(ctx, tx, b)
		if err != nil {
			return err
		}
		var batch pgx.Batch
		for _, s := range b.Samples {
			c, srcID, devID := healthArchiveContentOf(b, s, sourceIDs, deviceIDs)
			sha := c.digest()
			ex, ok := seen[s.UUID]
			args := []any{string(s.UUID), string(c.Of), string(c.Class), nullTime(c.Start), nullTime(c.End), c.TZ, string(c.TZSource),
				c.Value, c.ValueLabel, c.Unit, srcID, devID, archiveJSON(c.Metadata), archiveJSON(c.Extra), healthArchiveAssociations(c.Associations),
				sha, stream, b.Generation, now}
			switch {
			case !ok:
				batch.Queue(`INSERT INTO health_archive_samples (uuid, seq, type, kind, start_at, end_at, tz, tz_source, value, value_label,
					unit, source_id, device_id, metadata, extra, associations, content_sha, stream_id, generation, received_at)
					VALUES ($1, nextval('health_archive_seq'), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`, args...)
				res.Inserted++
				seen[s.UUID] = healthArchiveSeen{sha: sha, revision: 1}
			case ex.deleted && ex.reason != assistantwire.HealthArchiveDeletedByReconcile:
				res.Unchanged++ // HealthKit never reuses a deleted uuid
			case !ex.deleted && bytes.Equal(ex.sha, sha):
				batch.Queue(`UPDATE health_archive_samples SET stream_id = $2, generation = $3 WHERE uuid = $1`, string(s.UUID), stream, b.Generation)
				res.Unchanged++
			default:
				batch.Queue(`UPDATE health_archive_samples SET seq = nextval('health_archive_seq'), revision = revision + 1, type = $2, kind = $3,
					start_at = $4, end_at = $5, tz = $6, tz_source = $7, value = $8, value_label = $9, unit = $10, source_id = $11,
					device_id = $12, metadata = $13, extra = $14, associations = $15, content_sha = $16, stream_id = $17,
					generation = $18, received_at = $19, deleted_at = NULL, delete_reason = '' WHERE uuid = $1`, args...)
				if ex.deleted {
					res.Revived++
				} else {
					res.Revised++
				}
				seen[s.UUID] = healthArchiveSeen{sha: sha, revision: ex.revision + 1}
			}
		}
		for _, u := range b.Deleted {
			ex, ok := seen[u]
			switch {
			case !ok:
				batch.Queue(`INSERT INTO health_archive_samples (uuid, seq, type, kind, stream_id, generation, received_at, deleted_at, delete_reason)
					VALUES ($1, nextval('health_archive_seq'), $2, $3, $4, $5, $6, $6, 'healthkit')`,
					string(u), string(b.Of), string(b.Class), stream, b.Generation, now)
			case !ex.deleted:
				batch.Queue(`UPDATE health_archive_samples SET seq = nextval('health_archive_seq'), received_at = $2, deleted_at = $2,
					delete_reason = 'healthkit' WHERE uuid = $1`, string(u), now)
			default:
				continue
			}
			res.Deleted++
			seen[u] = healthArchiveSeen{deleted: true, reason: assistantwire.HealthArchiveDeletedByHealthKit}
		}
		if batch.Len() > 0 {
			if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
				return err
			}
		}
		phase, complete := b.Phase, any(nil)
		if b.Complete && b.Phase == assistantwire.HealthArchiveBackfill {
			if res.Reconcile, res.Swept, err = healthArchiveReconcile(ctx, tx, b, now); err != nil {
				return err
			}
			phase, complete = assistantwire.HealthArchiveIncremental, now
		}
		if _, err := tx.Exec(ctx, `INSERT INTO health_archive_progress AS p (stream_id, type, kind, phase, generation, anchor, samples,
				complete_at, reconcile, last_batch_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (stream_id, type) DO UPDATE SET kind = EXCLUDED.kind, phase = EXCLUDED.phase,
				anchor = CASE WHEN EXCLUDED.anchor <> '' THEN EXCLUDED.anchor ELSE p.anchor END,
				samples = CASE WHEN p.generation = EXCLUDED.generation THEN p.samples + EXCLUDED.samples ELSE EXCLUDED.samples END,
				complete_at = CASE WHEN EXCLUDED.complete_at IS NOT NULL THEN EXCLUDED.complete_at
					WHEN p.generation <> EXCLUDED.generation THEN NULL ELSE p.complete_at END,
				reconcile = CASE WHEN EXCLUDED.reconcile <> 'none' THEN EXCLUDED.reconcile
					WHEN p.generation <> EXCLUDED.generation THEN 'none' ELSE p.reconcile END,
				generation = EXCLUDED.generation, last_batch_at = EXCLUDED.last_batch_at`,
			stream, string(b.Of), string(b.Class), string(phase), b.Generation, string(b.Anchor), len(b.Samples), complete,
			string(res.Reconcile), now); err != nil {
			return err
		}
		var seqMax int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM health_archive_samples`).Scan(&seqMax); err != nil {
			return err
		}
		res.SeqMax = assistantwire.HealthArchiveSeq(seqMax)
		result, err := json.Marshal(res)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO health_archive_batches (batch_id, stream_id, type, trigger, result, received_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, string(b.Batch), stream, string(b.Of), string(b.Trigger), result, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM health_archive_batches WHERE received_at < $1`, now.AddDate(0, 0, -healthArchiveReceiptDays))
		return err
	})
	return
}

// healthArchiveReconcile ends a stream's round of a type: live rows of the type the round did not see are tombstoned
// with reason reconcile, unless the round saw none or fewer than half of the live rows (held: revoked read access
// makes HealthKit return nothing, and that must never erase the history).
func healthArchiveReconcile(ctx context.Context, tx pgx.Tx, b assistantwire.HealthArchiveBatch, now time.Time) (assistantwire.HealthArchiveReconcile, int, error) {
	var round, live int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE stream_id = $2 AND generation = $3), count(*)
		FROM health_archive_samples WHERE type = $1 AND deleted_at IS NULL`, string(b.Of), string(b.Stream.Install), b.Generation).Scan(&round, &live); err != nil {
		return "", 0, err
	}
	if !HealthArchiveSweepAllowed(round, live) {
		return assistantwire.HealthArchiveReconcileHeld, 0, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE health_archive_samples SET seq = nextval('health_archive_seq'), received_at = $4, deleted_at = $4,
		delete_reason = 'reconcile' WHERE type = $1 AND deleted_at IS NULL AND NOT (stream_id = $2 AND generation = $3)`,
		string(b.Of), string(b.Stream.Install), b.Generation, now)
	if err != nil {
		return "", 0, err
	}
	return assistantwire.HealthArchiveReconcileSwept, int(tag.RowsAffected()), nil
}

// HealthArchiveSweepAllowed is the reconcile's guard: a complete round that saw round of a type's live rows may sweep
// the others only when it saw some and at least half of them.
func HealthArchiveSweepAllowed(round, live int64) bool { return round > 0 && round*2 >= live }

func nullTime(t assistantwire.HealthArchiveTime) any {
	if t.IsZero() {
		return nil
	}
	return t.Time()
}

func healthArchiveAssociations(a []assistantwire.HealthArchiveAssociation) any {
	if len(a) == 0 {
		return nil
	}
	b, _ := json.Marshal(a)
	return string(b)
}

// healthArchiveContentOf is sample s of batch b as stored: its batch's type, its source and device, and its zone
// (the sample's own, else the stream's).
func healthArchiveContentOf(b assistantwire.HealthArchiveBatch, s assistantwire.HealthArchiveUploadSample, sourceIDs, deviceIDs []int64) (healthArchiveContent, any, any) {
	c := healthArchiveContent{Of: b.Of, Class: b.Class, Start: s.Start, End: s.End, TZ: s.TZ, Value: s.Value, ValueLabel: s.ValueLabel,
		Unit: s.Unit, Metadata: s.Metadata, Extra: s.Extra, Associations: s.Associations}
	switch {
	case s.TZ != "":
		c.TZSource = assistantwire.HealthArchiveTZFromSample
	case b.Stream.TimeZone != "":
		c.TZ, c.TZSource = b.Stream.TimeZone, assistantwire.HealthArchiveTZFromStream
	}
	var src, dev any
	if s.Source != nil && *s.Source >= 0 && *s.Source < len(sourceIDs) {
		c.Source, src = b.Sources[*s.Source], sourceIDs[*s.Source]
	}
	if s.Device != nil && *s.Device >= 0 && *s.Device < len(deviceIDs) {
		c.Device, dev = b.Devices[*s.Device], deviceIDs[*s.Device]
	}
	return c, src, dev
}

func healthArchiveSourceIDs(ctx context.Context, tx pgx.Tx, sources []assistantwire.HealthArchiveSource) ([]int64, error) {
	out := make([]int64, len(sources))
	for i, s := range sources {
		if err := tx.QueryRow(ctx, `INSERT INTO health_archive_sources (digest, bundle_id, name, version) VALUES ($1, $2, $3, $4)
			ON CONFLICT (digest) DO UPDATE SET bundle_id = EXCLUDED.bundle_id RETURNING id`,
			healthArchiveDigest(string(s.BundleID), s.Name, s.Version), string(s.BundleID), s.Name, s.Version).Scan(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func healthArchiveDeviceIDs(ctx context.Context, tx pgx.Tx, devices []assistantwire.HealthArchiveDevice) ([]int64, error) {
	out := make([]int64, len(devices))
	for i, d := range devices {
		if err := tx.QueryRow(ctx, `INSERT INTO health_archive_devices (digest, name, model, hardware, product_type) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (digest) DO UPDATE SET name = EXCLUDED.name RETURNING id`,
			healthArchiveDigest(d.Name, d.Model, d.Hardware, string(d.ProductType)), d.Name, d.Model, d.Hardware, string(d.ProductType)).Scan(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// healthArchiveStored locks and reads the stored rows of the batch's uuids.
func healthArchiveStored(ctx context.Context, tx pgx.Tx, b assistantwire.HealthArchiveBatch) (map[assistantwire.HealthArchiveSampleUUID]healthArchiveSeen, error) {
	ids := make([]string, 0, len(b.Samples)+len(b.Deleted))
	for _, s := range b.Samples {
		ids = append(ids, string(s.UUID))
	}
	for _, u := range b.Deleted {
		ids = append(ids, string(u))
	}
	out := map[assistantwire.HealthArchiveSampleUUID]healthArchiveSeen{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT uuid, content_sha, deleted_at IS NOT NULL, delete_reason, revision
		FROM health_archive_samples WHERE uuid = ANY($1::text[]) ORDER BY uuid FOR UPDATE`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, reason string
		var v healthArchiveSeen
		if err := rows.Scan(&id, &v.sha, &v.deleted, &reason, &v.revision); err != nil {
			return nil, err
		}
		v.reason = assistantwire.HealthArchiveDeleteReason(reason)
		out[assistantwire.HealthArchiveSampleUUID(id)] = v
	}
	return out, rows.Err()
}

// HealthArchiveBatchStatus is a stored batch's answer; false when it is unknown (or older than its receipt is kept).
func (d *DB) HealthArchiveBatchStatus(ctx context.Context, id assistantwire.HealthArchiveBatchID) (assistantwire.HealthArchiveBatchStatus, bool, error) {
	var out assistantwire.HealthArchiveBatchStatus
	var result []byte
	var stream, of, trigger string
	var at time.Time
	err := d.pool.QueryRow(ctx, `SELECT result, stream_id, type, trigger, received_at FROM health_archive_batches WHERE batch_id = $1`,
		string(id)).Scan(&result, &stream, &of, &trigger, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if err := json.Unmarshal(result, &out.HealthArchiveBatchResult); err != nil {
		return out, false, err
	}
	out.Stream, out.Of = assistantwire.HealthArchiveStreamID(stream), assistantwire.HealthArchiveSampleType(of)
	out.Trigger, out.ReceivedAt = assistantwire.HealthArchiveTrigger(trigger), assistantwire.HealthArchiveAt(at)
	return out, true, nil
}

const healthArchiveColumns = `s.seq, s.uuid, s.revision, s.type, s.kind, s.start_at, s.end_at, s.tz, s.tz_source, s.value, s.value_label,
	s.unit, COALESCE(src.bundle_id, ''), COALESCE(src.name, ''), COALESCE(src.version, ''), COALESCE(dev.name, ''),
	COALESCE(dev.model, ''), COALESCE(dev.hardware, ''), COALESCE(dev.product_type, ''), s.metadata::text, s.extra::text,
	s.associations::text, s.stream_id, s.generation, s.received_at, s.deleted_at, s.delete_reason
	FROM health_archive_samples s
	LEFT JOIN health_archive_sources src ON src.id = s.source_id
	LEFT JOIN health_archive_devices dev ON dev.id = s.device_id`

func scanHealthArchive(row pgx.Row) (assistantwire.HealthArchiveSample, error) {
	var v assistantwire.HealthArchiveSample
	var seq int64
	var id, of, kind, tzSource, bundle, product, stream, reason string
	var start, end, deleted *time.Time
	var metadata, extra, associations *string
	var received time.Time
	if err := row.Scan(&seq, &id, &v.Revision, &of, &kind, &start, &end, &v.TZ, &tzSource, &v.Value, &v.ValueLabel, &v.Unit,
		&bundle, &v.SourceName, &v.SourceVer, &v.Device.Name, &v.Device.Model, &v.Device.Hardware, &product,
		&metadata, &extra, &associations, &stream, &v.Generation, &received, &deleted, &reason); err != nil {
		return v, err
	}
	v.Seq, v.UUID = assistantwire.HealthArchiveSeq(seq), assistantwire.HealthArchiveSampleUUID(id)
	v.Of, v.Class = assistantwire.HealthArchiveSampleType(of), assistantwire.HealthArchiveSampleKind(kind)
	v.TZSource, v.SourceBundle = assistantwire.HealthArchiveTZSource(tzSource), assistantwire.HealthArchiveBundleID(bundle)
	v.Device.ProductType, v.Stream = assistantwire.HealthArchiveProductType(product), assistantwire.HealthArchiveStreamID(stream)
	v.ReceivedAt, v.Op = assistantwire.HealthArchiveAt(received), assistantwire.HealthArchiveUpsert
	if start != nil {
		v.Start = assistantwire.HealthArchiveAt(*start)
	}
	if end != nil {
		v.End = assistantwire.HealthArchiveAt(*end)
	}
	if deleted != nil {
		v.Op, v.DeletedAt, v.Reason = assistantwire.HealthArchiveDelete, assistantwire.HealthArchiveAt(*deleted), assistantwire.HealthArchiveDeleteReason(reason)
	}
	if metadata != nil {
		v.Metadata = assistantwire.HealthArchiveMetadata(*metadata)
	}
	if extra != nil {
		v.Extra = assistantwire.HealthArchiveExtra(*extra)
	}
	if associations != nil {
		if err := json.Unmarshal([]byte(*associations), &v.Associations); err != nil {
			return v, err
		}
	}
	return v, nil
}

func scanHealthArchiveRows(rows pgx.Rows) ([]assistantwire.HealthArchiveSample, error) {
	defer rows.Close()
	out := []assistantwire.HealthArchiveSample{}
	for rows.Next() {
		v, err := scanHealthArchive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// readArchive runs fn in one read-only snapshot, with the archive's high water in it: every seq up to it has
// committed (writers commit in seq order), so a page and its high water agree.
func (d *DB) readArchive(ctx context.Context, fn func(tx pgx.Tx, high int64) error) error {
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var high int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM health_archive_samples`).Scan(&high); err != nil {
			return err
		}
		return fn(tx, high)
	})
}

// HealthArchiveChanges is the latest state of every row whose seq is after the cursor, in seq order, at most limit,
// only of types when some are named. Next is the last row's seq while more follow, else the high water, so rows of
// other types are passed over.
func (d *DB) HealthArchiveChanges(ctx context.Context, after assistantwire.HealthArchiveSeq, limit int, types []assistantwire.HealthArchiveSampleType) (assistantwire.HealthArchiveChanges, error) {
	var out assistantwire.HealthArchiveChanges
	err := d.readArchive(ctx, func(tx pgx.Tx, high int64) error {
		var err error
		out, err = healthArchiveChanges(ctx, tx, high, after, limit, types)
		return err
	})
	return out, err
}

func healthArchiveChanges(ctx context.Context, q rowQuerier, high int64, after assistantwire.HealthArchiveSeq,
	limit int, types []assistantwire.HealthArchiveSampleType) (assistantwire.HealthArchiveChanges, error) {
	out := assistantwire.HealthArchiveChanges{Changes: []assistantwire.HealthArchiveSample{}}
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = string(t)
	}
	rows, err := q.Query(ctx, `SELECT `+healthArchiveColumns+` WHERE s.seq > $1 AND s.seq <= $2
		AND (cardinality($3::text[]) = 0 OR s.type = ANY($3::text[])) ORDER BY s.seq LIMIT $4`, int64(after), high, names, limit+1)
	if err != nil {
		return out, err
	}
	page, err := scanHealthArchiveRows(rows)
	if err != nil {
		return out, err
	}
	next := max(int64(after), high)
	if len(page) > limit {
		page, out.HasMore = page[:limit], true
		next = int64(page[limit-1].Seq)
	}
	out.Changes, out.Next, out.HighWater = page, strconv.FormatInt(next, 10), strconv.FormatInt(high, 10)
	return out, nil
}

// HealthArchiveSamples is a page of one type's stored samples by start, then uuid (keyset), live ones only unless
// q.IncludeDeleted; a tombstone of a sample never stored has no start and is only in the change feed. A cursor it did
// not write is ErrHealthArchiveCursor.
func (d *DB) HealthArchiveSamples(ctx context.Context, q assistantwire.HealthArchiveSampleQuery) (assistantwire.HealthArchiveSamplePage, error) {
	out := assistantwire.HealthArchiveSamplePage{Samples: []assistantwire.HealthArchiveSample{}}
	afterAt, afterID := time.Time{}, ""
	if q.Cursor != "" {
		at, id, ok := assistantwire.ParseHealthArchiveCursor(q.Cursor)
		if !ok {
			return out, ErrHealthArchiveCursor
		}
		afterAt, afterID = at, string(id)
	}
	err := d.readArchive(ctx, func(tx pgx.Tx, high int64) error {
		rows, err := tx.Query(ctx, `SELECT `+healthArchiveColumns+` WHERE s.type = $1 AND s.start_at IS NOT NULL
			AND ($2::timestamptz IS NULL OR s.start_at >= $2) AND ($3::timestamptz IS NULL OR s.start_at < $3)
			AND ($4::timestamptz IS NULL OR (s.start_at, s.uuid) > ($4, $5::text))
			AND ($6 OR s.deleted_at IS NULL) ORDER BY s.start_at, s.uuid LIMIT $7`,
			string(q.Of), healthArchiveBound(q.From), healthArchiveBound(q.Until), healthArchiveBound(afterAt), afterID, q.IncludeDeleted, q.Limit+1)
		if err != nil {
			return err
		}
		page, err := scanHealthArchiveRows(rows)
		if err != nil {
			return err
		}
		if len(page) > q.Limit {
			page, out.HasMore = page[:q.Limit], true
			last := page[q.Limit-1]
			out.NextCursor = assistantwire.HealthArchiveCursorAt(last.Start.Time(), last.UUID)
		}
		out.Samples, out.HighWater = page, strconv.FormatInt(high, 10)
		return nil
	})
	return out, err
}

func healthArchiveBound(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// HealthArchiveStatus is the stored totals per type and every stream's progress (Enabled and Revision are the
// caller's: the switch is a setting).
func (d *DB) HealthArchiveStatus(ctx context.Context) (assistantwire.HealthArchiveStatus, error) {
	out := assistantwire.HealthArchiveStatus{Types: []assistantwire.HealthArchiveTypeTotal{}, Streams: []assistantwire.HealthArchiveStreamStatus{}}
	err := d.readArchive(ctx, func(tx pgx.Tx, high int64) error {
		out.HighWater = strconv.FormatInt(high, 10)
		rows, err := tx.Query(ctx, `SELECT type, max(kind), count(*) FILTER (WHERE deleted_at IS NULL), count(*) FILTER (WHERE deleted_at IS NOT NULL),
			min(start_at) FILTER (WHERE deleted_at IS NULL), max(end_at) FILTER (WHERE deleted_at IS NULL)
			FROM health_archive_samples GROUP BY type ORDER BY type`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t assistantwire.HealthArchiveTypeTotal
			var of, kind string
			var first, last *time.Time
			if err := rows.Scan(&of, &kind, &t.Live, &t.Deleted, &first, &last); err != nil {
				rows.Close()
				return err
			}
			t.Of, t.Class = assistantwire.HealthArchiveSampleType(of), assistantwire.HealthArchiveSampleKind(kind)
			if first != nil {
				t.FirstStart = assistantwire.HealthArchiveAt(*first)
			}
			if last != nil {
				t.LastEnd = assistantwire.HealthArchiveAt(*last)
			}
			out.Live, out.Deleted = out.Live+t.Live, out.Deleted+t.Deleted
			out.Types = append(out.Types, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		streams, err := tx.Query(ctx, `SELECT id, device_model, os_version, app_version, time_zone, created_at, last_batch_at
			FROM health_archive_streams ORDER BY created_at, id`)
		if err != nil {
			return err
		}
		index := map[string]int{}
		for streams.Next() {
			var s assistantwire.HealthArchiveStreamStatus
			var id string
			var created time.Time
			var last *time.Time
			if err := streams.Scan(&id, &s.DeviceModel, &s.OSVersion, &s.AppVersion, &s.TimeZone, &created, &last); err != nil {
				streams.Close()
				return err
			}
			s.Stream, s.CreatedAt, s.Types = assistantwire.HealthArchiveStreamID(id), assistantwire.HealthArchiveAt(created), []assistantwire.HealthArchiveTypeProgress{}
			if last != nil {
				s.LastBatchAt = assistantwire.HealthArchiveAt(*last)
			}
			index[id] = len(out.Streams)
			out.Streams = append(out.Streams, s)
		}
		streams.Close()
		if err := streams.Err(); err != nil {
			return err
		}
		progress, err := tx.Query(ctx, `SELECT stream_id, type, kind, phase, generation, anchor, samples, complete_at, reconcile, last_batch_at
			FROM health_archive_progress ORDER BY stream_id, type`)
		if err != nil {
			return err
		}
		defer progress.Close()
		for progress.Next() {
			var p assistantwire.HealthArchiveTypeProgress
			var stream, of, kind, phase, anchor, reconcile string
			var complete, last *time.Time
			if err := progress.Scan(&stream, &of, &kind, &phase, &p.Generation, &anchor, &p.Samples, &complete, &reconcile, &last); err != nil {
				return err
			}
			p.Of, p.Class, p.Phase = assistantwire.HealthArchiveSampleType(of), assistantwire.HealthArchiveSampleKind(kind), assistantwire.HealthArchivePhase(phase)
			p.Anchor, p.Reconcile = assistantwire.HealthArchiveAnchor(anchor), assistantwire.HealthArchiveReconcile(reconcile)
			if complete != nil {
				p.CompleteAt = assistantwire.HealthArchiveAt(*complete)
			}
			if last != nil {
				p.LastBatchAt = assistantwire.HealthArchiveAt(*last)
			}
			if i, ok := index[stream]; ok {
				out.Streams[i].Types = append(out.Streams[i].Types, p)
			}
		}
		return progress.Err()
	})
	return out, err
}
