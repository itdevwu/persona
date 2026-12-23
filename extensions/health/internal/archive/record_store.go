package archive

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

// Archive collections are exact grants in persona-extension.json. Sample
// content, per-sample observation rounds, read progress, batch receipts,
// settings, shared source/device references, large-field chunks and private
// sweep preparation are deliberately separate. The host still owns the
// installation/space partition.
const (
	colSamples      = "archive_samples"
	colObservations = "archive_observations"
	colProgress     = "archive_progress"
	colBatches      = "archive_batches"
	colSettings     = "archive_settings"
	colRefs         = "archive_refs"
	colParts        = "archive_parts"
	colSweeps       = "archive_sweeps"

	settingsKey = "settings"
	probeKey    = "healthprobe"

	inlineFieldBytes = 32 << 10
	partChunkBytes   = 48 << 10
)

// These are variables so the amplification test can force a multi-chunk
// reconcile without manufacturing tens of thousands of samples. Production
// leaves them at the public batch limits.
var (
	archiveMaxBatchOps   = ext.RecordBatchOperations
	archiveMaxBatchBytes = ext.RecordBatchBytes
	sweepChunkOps        = 400
	sweepChunkBytes      = 4 << 20
)

// RecordStore is the production Store and SettingsStore backed by structured
// records. It never falls back to process memory.
type RecordStore struct{ hub *ext.Hub }

// NewRecordStore constructs an archive adapter over an authorized Hub.
func NewRecordStore(hub *ext.Hub) *RecordStore { return &RecordStore{hub: hub} }

var (
	_ Store         = (*RecordStore)(nil)
	_ SettingsStore = (*RecordStore)(nil)
)

type sampleDTO struct {
	UUID             SampleUUID      `json:"uuid"`
	Op               Op              `json:"op"`
	Revision         int             `json:"revision"`
	Of               SampleType      `json:"type"`
	Class            Kind            `json:"class,omitempty"`
	Start            Time            `json:"start,omitempty"`
	End              Time            `json:"end,omitempty"`
	TZ               string          `json:"tz,omitempty"`
	TZSource         TZSource        `json:"tz_source,omitempty"`
	Value            *float64        `json:"value,omitempty"`
	ValueLabel       string          `json:"value_label,omitempty"`
	Unit             string          `json:"unit,omitempty"`
	SourceRef        string          `json:"source_ref,omitempty"`
	DeviceRef        string          `json:"device_ref,omitempty"`
	Metadata         json.RawMessage `json:"metadata,omitempty"`
	Extra            json.RawMessage `json:"extra,omitempty"`
	MetadataPart     *fieldParts     `json:"metadata_part,omitempty"`
	ExtraPart        *fieldParts     `json:"extra_part,omitempty"`
	Associations     []Association   `json:"associations,omitempty"`
	AssociationsPart *fieldParts     `json:"associations_part,omitempty"`
	Generation       int             `json:"generation,omitempty"`
	ReceivedAt       Time            `json:"received_at,omitempty"`
	DeletedAt        Time            `json:"deleted_at,omitempty"`
	Reason           DeleteReason    `json:"reason,omitempty"`
	Digest           string          `json:"digest,omitempty"`
	// Migration evidence: original database references and content hash. They
	// are omitted from ordinary uploads and never participate in the target
	// content digest.
	LegacySourceID   *int64 `json:"legacy_source_id,omitempty"`
	LegacyDeviceID   *int64 `json:"legacy_device_id,omitempty"`
	LegacyContentSHA []byte `json:"legacy_content_sha,omitempty"`
	// LegacyTimes retains microsecond-precision source instants where the
	// ordinary archive projection intentionally writes milliseconds.
	LegacyTimes *legacySampleTimes `json:"legacy_times,omitempty"`
}

// legacySampleTimes uses time.Time's RFC3339Nano encoding, not archive Time.
type legacySampleTimes struct {
	Start    *time.Time `json:"start,omitempty"`
	End      *time.Time `json:"end,omitempty"`
	Received time.Time  `json:"received_at"`
	Deleted  *time.Time `json:"deleted_at,omitempty"`
}

type fieldParts struct {
	Digest string   `json:"digest"`
	Size   int      `json:"size"`
	Keys   []string `json:"keys"`
}

type observationDTO struct {
	Stream     StreamID `json:"stream"`
	Generation int      `json:"generation"`
}

type progressDTO struct {
	Kind       string       `json:"kind"`
	StreamID   StreamID     `json:"stream_id,omitempty"`
	Stream     StreamStatus `json:"stream,omitempty"`
	Progress   TypeProgress `json:"progress,omitempty"`
	AnchorPart *fieldParts  `json:"anchor_part,omitempty"`
	// LegacyTimes preserves exact source instants for migrated rows.
	LegacyTimes *legacyProgressTimes `json:"legacy_times,omitempty"`
}

type legacyProgressTimes struct {
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	LastBatchAt *time.Time `json:"last_batch_at,omitempty"`
	CompleteAt  *time.Time `json:"complete_at,omitempty"`
}

type sweepPrepDTO struct {
	Batch      BatchID    `json:"batch"`
	Stream     StreamID   `json:"stream"`
	Of         SampleType `json:"type"`
	Generation int        `json:"generation"`
	Swept      int        `json:"swept"`
}

type storedSettings struct {
	Enabled  bool  `json:"enabled"`
	Revision int64 `json:"revision"`
}

type batchBase struct {
	sampleOps      []wire.RecordOperation
	observationOps []wire.RecordOperation
	refData        map[string][]byte
	partData       map[string][]byte
	result         Result
	observed       map[SampleUUID]bool
	deleted        map[SampleUUID]bool
	newLive        map[SampleUUID]bool
	sampleWrites   int
}

type staleCandidate struct {
	id  SampleUUID
	rec recordio.Record
	dto sampleDTO
}

type reconcilePlan struct {
	stale            []staleCandidate
	samplesHigh      int64
	observationsHigh int64
	allowed          bool
}

func (s *RecordStore) available() error {
	if s == nil || s.hub == nil {
		return ErrUnavailable
	}
	return nil
}

func batchKey(id BatchID) string { return "batch_" + string(id) }

func hashKey(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + hex.EncodeToString(sum[:])
}

func streamKey(id StreamID) string { return hashKey("stream_", string(id)) }

func progressRecordKey(stream StreamID, of SampleType) string {
	return hashKey("progress_", string(stream)+"\x00"+string(of))
}

func observationKey(id SampleUUID) string { return "obs_" + string(id) }

func refKey(prefix string, value any) (string, []byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(raw)
	return prefix + hex.EncodeToString(sum[:]), raw, nil
}

func partKey(digest string, index int) string {
	return fmt.Sprintf("part_%s_%06d", digest, index)
}

func sampleSortKey(of SampleType, start Time, id SampleUUID) []byte {
	key := append([]byte(nil), []byte(of)...)
	key = append(key, 0)
	if start.IsZero() {
		for range 12 {
			key = append(key, 0xff)
		}
	} else {
		key = append(key, archiveTimeBound(start.Time())...)
	}
	key = append(key, 0)
	key = append(key, id...)
	return key
}

func archiveTimeBound(at time.Time) []byte {
	key := make([]byte, 12)
	seconds := uint64(at.Unix()) ^ (uint64(1) << 63)
	binary.BigEndian.PutUint64(key[:8], seconds)
	binary.BigEndian.PutUint32(key[8:], uint32(at.Nanosecond()))
	return key
}

func sampleTypePrefix(of SampleType) []byte {
	return append([]byte(of), 0)
}

func sampleTypeUpper(of SampleType) []byte {
	return append([]byte(of), 1)
}

// CommitBatch applies one validated batch. Normal batches publish sample
// changes, observation progress, stream progress, anchor and receipt in one
// host transaction. An oversized reconcile is prepared in bounded deletion
// transactions while the old progress/anchor stays untouched; the final
// transaction then publishes the upload, progress, anchor and receipt.
func (s *RecordStore) CommitBatch(ctx context.Context, batch Batch, now time.Time) (Result, error) {
	if err := s.available(); err != nil {
		return Result{}, err
	}
	now = now.UTC()
	if err := ValidateBatch(batch, now); err != nil {
		return Result{}, err
	}

	for attempt := 0; attempt < 8; attempt++ {
		prior, record, found, err := s.batchReceiptRecord(ctx, batch.Batch)
		if err != nil {
			return Result{}, err
		}
		if found && !receiptExpired(prior, now) {
			result := prior.Result
			result.Duplicate = true
			return result, nil
		}
		settings, settingsRec, err := s.enabledSettings(ctx)
		if err != nil {
			return Result{}, err
		}
		if !settings.Enabled {
			return Result{}, ErrDisabled
		}

		result, retry, err := s.commitAttempt(ctx, batch, now, settingsRec, record, found)
		if err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			// A lost response may still have committed the receipt. Prefer the
			// authoritative business answer over an ambiguous transport error.
			if receipt, ok, readErr := s.BatchReceipt(ctx, batch.Batch); readErr == nil && ok && !receiptExpired(receipt, now) {
				out := receipt.Result
				out.Duplicate = true
				return out, nil
			}
			return Result{}, err
		}
		if retry {
			continue
		}
		return result, nil
	}
	return Result{}, ErrUnavailable
}

func receiptExpired(status BatchStatus, now time.Time) bool {
	return status.ReceivedAt.Time().Before(now.AddDate(0, 0, -ReceiptDays))
}

func (s *RecordStore) enabledSettings(ctx context.Context) (storedSettings, recordio.Record, error) {
	record, found, err := recordio.Get(ctx, s.hub, colSettings, settingsKey)
	if err != nil {
		return storedSettings{}, recordio.Record{}, err
	}
	if !found {
		return storedSettings{}, recordio.Record{}, nil
	}
	var settings storedSettings
	if err := json.Unmarshal(record.Data, &settings); err != nil {
		return storedSettings{}, recordio.Record{}, err
	}
	return settings, record, nil
}

func (s *RecordStore) batchReceiptRecord(ctx context.Context, id BatchID) (BatchStatus, recordio.Record, bool, error) {
	record, found, err := recordio.Get(ctx, s.hub, colBatches, batchKey(id))
	if err != nil || !found {
		return BatchStatus{}, recordio.Record{}, false, err
	}
	var status BatchStatus
	if err := json.Unmarshal(record.Data, &status); err != nil {
		return BatchStatus{}, recordio.Record{}, false, err
	}
	return status, record, true, nil
}

func (s *RecordStore) commitAttempt(
	ctx context.Context, batch Batch, now time.Time,
	settingsRec recordio.Record, receiptRec recordio.Record, receiptFound bool,
) (Result, bool, error) {
	samplesHigh, err := s.highSeq(ctx, colSamples)
	if err != nil {
		return Result{}, false, err
	}
	observationsHigh, err := s.highSeq(ctx, colObservations)
	if err != nil {
		return Result{}, false, err
	}

	ids := make([]SampleUUID, 0, len(batch.Samples)+len(batch.Deleted))
	seen := make(map[SampleUUID]struct{}, cap(ids))
	for _, upload := range batch.Samples {
		if _, ok := seen[upload.UUID]; !ok {
			seen[upload.UUID] = struct{}{}
			ids = append(ids, upload.UUID)
		}
	}
	for _, id := range batch.Deleted {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = string(id)
	}
	priorRecords, err := recordio.GetMany(ctx, s.hub, colSamples, keys)
	if err != nil {
		return Result{}, false, err
	}
	obsKeys := make([]string, len(ids))
	for i, id := range ids {
		obsKeys[i] = observationKey(id)
	}
	priorObs, err := recordio.GetMany(ctx, s.hub, colObservations, obsKeys)
	if err != nil {
		return Result{}, false, err
	}

	base, err := s.buildBatchBase(batch, now, priorRecords, priorObs)
	if err != nil {
		return Result{}, false, err
	}

	var reconcile reconcilePlan
	if batch.Complete && batch.Phase == PhaseBackfill {
		reconcile, err = s.scanReconcile(ctx, batch, base)
		if err != nil {
			return Result{}, false, err
		}
	}

	prepKey := hashKey("sweep_", string(batch.Batch))
	prepRec, prepFound, err := recordio.Get(ctx, s.hub, colSweeps, prepKey)
	if err != nil {
		return Result{}, false, err
	}
	var prep sweepPrepDTO
	if prepFound {
		if err := json.Unmarshal(prepRec.Data, &prep); err != nil {
			return Result{}, false, err
		}
		if prep.Batch != batch.Batch || prep.Stream != batch.Stream.Install || prep.Of != batch.Of || prep.Generation != batch.Generation {
			return Result{}, false, ErrUnavailable
		}
	}

	if prepFound {
		// A previously prepared sweep must be allowed to finish even if rows
		// added between chunks changed the original half-set ratio.
		reconcile.allowed = true
	}
	if !reconcile.allowed {
		reconcile.stale = nil
	}

	sampleOps := append([]wire.RecordOperation(nil), base.sampleOps...)
	staleOps := make([]wire.RecordOperation, 0, len(reconcile.stale))
	for _, candidate := range reconcile.stale {
		op, err := staleTombstoneOp(candidate, now)
		if err != nil {
			return Result{}, false, err
		}
		staleOps = append(staleOps, op)
	}

	// If the whole publication fits, including reconciliation deletions, it is
	// one atomic commit. Otherwise prepare one bounded deletion chunk without
	// touching progress, anchor or the receipt and retry the plan.
	probeOps := make([]wire.RecordOperation, 0, len(sampleOps)+len(base.observationOps)+len(staleOps)+8)
	probeOps = append(probeOps, sampleOps...)
	probeOps = append(probeOps, base.observationOps...)
	probeOps = append(probeOps, staleOps...)
	if len(reconcile.stale) > 0 && !planFitsExtra(probeOps, 5) {
		chunk := selectStaleChunk(reconcile.stale, now)
		if len(chunk) == 0 {
			return Result{}, false, ErrPayloadTooLarge
		}
		if err := s.commitSweepChunk(ctx, batch, now, settingsRec, reconcile, prep, prepRec, prepFound, chunk); err != nil {
			if recordio.IsConflict(err) {
				return Result{}, true, nil
			}
			return Result{}, false, err
		}
		return Result{}, true, nil
	}

	result := base.result
	result.Batch = batch.Batch
	result.Reconcile = ReconcileNone
	if batch.Complete && batch.Phase == PhaseBackfill {
		if reconcile.allowed {
			result.Reconcile = ReconcileSwept
			result.Swept = prep.Swept + len(reconcile.stale)
		} else {
			result.Reconcile = ReconcileHeld
			result.Swept = 0
		}
	}

	streamRec, progressRec, err := s.readProgress(ctx, batch)
	if err != nil {
		return Result{}, false, err
	}
	streamOp, err := s.streamOperation(batch, now, streamRec)
	if err != nil {
		return Result{}, false, err
	}
	progressOp, err := s.progressOperation(batch, now, progressRec, result.Reconcile, base.partData)
	if err != nil {
		return Result{}, false, err
	}

	allOps := make([]wire.RecordOperation, 0, len(base.refData)+len(base.partData)+len(base.sampleOps)+len(base.observationOps)+len(staleOps)+6)
	refOps, err := s.referenceAndPartOps(ctx, base)
	if err != nil {
		return Result{}, false, err
	}
	allOps = append(allOps, refOps...)
	allOps = append(allOps, base.sampleOps...)
	allOps = append(allOps, base.observationOps...)
	allOps = append(allOps, staleOps...)
	allOps = append(allOps, streamOp, progressOp)

	result.SeqMax = Seq(samplesHigh + int64(len(base.sampleOps)+len(staleOps)))
	if batch.Complete && batch.Phase == PhaseBackfill {
		result.SeqMax = Seq(reconcile.samplesHigh + int64(len(base.sampleOps)+len(staleOps)))
	}

	storedResult := result
	storedResult.Duplicate = false
	receiptData, err := json.Marshal(BatchStatus{
		Result: storedResult, Stream: batch.Stream.Install, Of: batch.Of,
		Trigger: batch.Trigger, ReceivedAt: At(now),
	})
	if err != nil {
		return Result{}, false, err
	}
	receiptOp, err := ext.RecordPut(colBatches, batchKey(batch.Batch), revision(receiptRec, receiptFound), []byte(batchKey(batch.Batch)), receiptData)
	if err != nil {
		return Result{}, false, err
	}
	allOps = append(allOps, receiptOp)
	allOps = append(allOps, recordio.Check(colSettings, settingsKey, settingsRec.Seq))
	if prepFound {
		allOps = append(allOps, recordio.Remove(colSweeps, prepKey, prepRec.Seq))
	}
	if !planFits(allOps) {
		return Result{}, false, ErrPayloadTooLarge
	}

	guards := []wire.RecordGuard{
		{Collection: colSamples, ExpectedHighSeq: ext.RecordSequence(samplesHigh)},
		{Collection: colObservations, ExpectedHighSeq: ext.RecordSequence(observationsHigh)},
	}
	if batch.Complete && batch.Phase == PhaseBackfill {
		guards[0].ExpectedHighSeq = ext.RecordSequence(reconcile.samplesHigh)
		guards[1].ExpectedHighSeq = ext.RecordSequence(reconcile.observationsHigh)
	}
	if err := recordio.Commit(ctx, s.hub, allOps, guards...); err != nil {
		return Result{}, false, err
	}
	return result, false, nil
}

func revision(record recordio.Record, found bool) int64 {
	if !found {
		return 0
	}
	return record.Seq
}

func (s *RecordStore) highSeq(ctx context.Context, collection string) (int64, error) {
	_, high, err := recordio.ReadMany(ctx, s.hub, collection, []string{probeKey})
	return high, err
}

func (s *RecordStore) buildBatchBase(
	batch Batch, now time.Time,
	priorRecords map[string]recordio.Record, priorObs map[string]recordio.Record,
) (*batchBase, error) {
	base := &batchBase{
		refData: make(map[string][]byte), partData: make(map[string][]byte),
		observed: make(map[SampleUUID]bool), deleted: make(map[SampleUUID]bool),
		newLive: make(map[SampleUUID]bool),
		result:  Result{Batch: batch.Batch, Reconcile: ReconcileNone},
	}

	working := make(map[SampleUUID]sampleDTO)
	workingRec := make(map[SampleUUID]recordio.Record)
	for id, rec := range priorRecords {
		var dto sampleDTO
		if err := json.Unmarshal(rec.Data, &dto); err != nil {
			return nil, err
		}
		uid := SampleUUID(id)
		working[uid] = dto
		workingRec[uid] = rec
	}

	sampleOps := make(map[SampleUUID]wire.RecordOperation)
	sampleOrder := make([]SampleUUID, 0, len(batch.Samples)+len(batch.Deleted))
	obsChanges := make(map[SampleUUID]observationDTO)

	for i := range batch.Samples {
		upload := &batch.Samples[i]
		content := resolveContent(batch, upload)
		digest := content.digest()
		digestHex := hex.EncodeToString(digest[:])
		prior, priorExists := working[upload.UUID]

		if priorExists && prior.Op == OpDelete && prior.Reason == DeletedByHealthKit {
			base.result.Unchanged++
			continue
		}
		if priorExists && prior.Op != OpDelete && prior.Digest == digestHex {
			base.result.Unchanged++
		} else {
			revived := priorExists && prior.Op == OpDelete
			dto, refs, parts, err := uploadDTO(content, upload.UUID, digestHex, now)
			if err != nil {
				return nil, err
			}
			dto.Revision = 1
			if priorExists {
				dto.Revision = prior.Revision + 1
			}
			// Fit only after the final revision is set: the revision digits
			// themselves count against RecordValueBytes, and fitting at
			// revision 0 could leave a near-limit record invalid at 9→10.
			if err := fitSampleDTO(&dto, parts); err != nil {
				return nil, err
			}
			for key, data := range refs {
				base.refData[key] = data
			}
			for key, data := range parts {
				base.partData[key] = data
			}
			expected := int64(0)
			if priorExists {
				expected = workingRec[upload.UUID].Seq
			}
			op, err := ext.RecordPut(colSamples, string(upload.UUID), expected,
				sampleSortKey(batch.Of, dto.Start, upload.UUID), mustJSON(dto))
			if err != nil {
				return nil, err
			}
			if _, planned := sampleOps[upload.UUID]; !planned {
				sampleOrder = append(sampleOrder, upload.UUID)
			}
			sampleOps[upload.UUID] = op
			base.sampleWrites++
			if !priorExists {
				base.result.Inserted++
				base.newLive[upload.UUID] = true
			} else if revived {
				base.result.Revived++
				base.newLive[upload.UUID] = true
			} else {
				base.result.Revised++
			}
			working[upload.UUID] = dto
		}

		// Every accepted upload except an immutable HealthKit tombstone moves
		// the observing round, even when its content did not change.
		base.observed[upload.UUID] = true
		obsChanges[upload.UUID] = observationDTO{Stream: batch.Stream.Install, Generation: batch.Generation}
	}

	for _, id := range batch.Deleted {
		base.deleted[id] = true
		prior, priorExists := working[id]
		if priorExists && prior.Op == OpDelete && prior.Reason == DeletedByHealthKit {
			continue
		}
		var dto sampleDTO
		if priorExists {
			dto = prior
		} else {
			dto = sampleDTO{UUID: id, Of: batch.Of, Class: batch.Class, Revision: 1}
			obsChanges[id] = observationDTO{Stream: batch.Stream.Install, Generation: batch.Generation}
		}
		dto.Op = OpDelete
		dto.Reason = DeletedByHealthKit
		dto.DeletedAt = At(now)
		dto.ReceivedAt = At(now)
		if err := fitSampleDTO(&dto, base.partData); err != nil {
			return nil, err
		}
		expected := int64(0)
		sortKey := sampleSortKey(batch.Of, dto.Start, id)
		if priorExists {
			expected = workingRec[id].Seq
			if rec, ok := priorRecords[string(id)]; ok {
				sortKey = rec.SortKey
			}
		}
		op, err := ext.RecordPut(colSamples, string(id), expected, sortKey, mustJSON(dto))
		if err != nil {
			return nil, err
		}
		if _, planned := sampleOps[id]; !planned {
			sampleOrder = append(sampleOrder, id)
		}
		sampleOps[id] = op
		base.result.Deleted++
		working[id] = dto
	}

	for _, id := range sampleOrder {
		base.sampleOps = append(base.sampleOps, sampleOps[id])
	}

	obsOrder := make([]SampleUUID, 0, len(obsChanges))
	for id := range obsChanges {
		obsOrder = append(obsOrder, id)
	}
	sort.Slice(obsOrder, func(i, j int) bool { return obsOrder[i] < obsOrder[j] })
	for _, id := range obsOrder {
		next := obsChanges[id]
		key := observationKey(id)
		expected := int64(0)
		if prior, ok := priorObs[key]; ok {
			var current observationDTO
			if err := json.Unmarshal(prior.Data, &current); err != nil {
				return nil, err
			}
			if current == next {
				continue
			}
			expected = prior.Seq
		}
		op, err := recordio.PutJSON(colObservations, key, expected, []byte(key), next)
		if err != nil {
			return nil, err
		}
		base.observationOps = append(base.observationOps, op)
	}
	return base, nil
}

func uploadDTO(content resolvedContent, id SampleUUID, digest string, now time.Time) (
	sampleDTO, map[string][]byte, map[string][]byte, error,
) {
	dto := sampleDTO{
		UUID: id, Op: OpUpsert, Of: content.Of, Class: content.Class,
		Start: content.Start, End: content.End, TZ: content.TZ, TZSource: content.TZSource,
		Value: cloneFloat(content.Value), ValueLabel: content.ValueLabel, Unit: content.Unit,
		Associations: append([]Association(nil), content.Associations...),
		ReceivedAt:   At(now), Digest: digest,
	}
	refs := make(map[string][]byte)
	if content.Source.BundleID != "" || content.Source.Name != "" || content.Source.Version != "" {
		key, data, err := refKey("src_", content.Source)
		if err != nil {
			return dto, nil, nil, err
		}
		dto.SourceRef = key
		refs[key] = data
	}
	if content.Device.Name != "" || content.Device.Model != "" || content.Device.Hardware != "" || content.Device.ProductType != "" {
		key, data, err := refKey("dev_", content.Device)
		if err != nil {
			return dto, nil, nil, err
		}
		dto.DeviceRef = key
		refs[key] = data
	}
	parts := make(map[string][]byte)
	metadata, metadataPart, metadataParts, err := encodeStoredField(content.Metadata)
	if err != nil {
		return dto, nil, nil, err
	}
	dto.Metadata, dto.MetadataPart = metadata, metadataPart
	for key, data := range metadataParts {
		parts[key] = data
	}
	extra, extraPart, extraParts, err := encodeStoredField(content.Extra)
	if err != nil {
		return dto, nil, nil, err
	}
	dto.Extra, dto.ExtraPart = extra, extraPart
	for key, data := range extraParts {
		parts[key] = data
	}
	if len(dto.Associations) > 0 {
		raw := mustJSON(dto.Associations)
		if len(raw) > inlineFieldBytes {
			part, data := chunkStoredField(raw)
			dto.Associations = nil
			dto.AssociationsPart = part
			for key, value := range data {
				parts[key] = value
			}
		}
	}
	if err := fitSampleDTO(&dto, parts); err != nil {
		return dto, nil, nil, err
	}
	return dto, refs, parts, nil
}

func encodeStoredField(raw []byte) (json.RawMessage, *fieldParts, map[string][]byte, error) {
	if len(raw) == 0 {
		return nil, nil, nil, nil
	}
	if len(raw) <= inlineFieldBytes {
		return json.RawMessage(append([]byte(nil), raw...)), nil, nil, nil
	}
	parts, data := chunkStoredField(raw)
	return nil, parts, data, nil
}

// chunkStoredField splits one serialized field into content-addressed part
// records. The digest and total size are verified again when it is restored.
func chunkStoredField(raw []byte) (*fieldParts, map[string][]byte) {
	digest := sha256.Sum256(raw)
	digestHex := hex.EncodeToString(digest[:])
	parts := &fieldParts{Digest: digestHex, Size: len(raw)}
	data := make(map[string][]byte)
	for start, index := 0, 0; start < len(raw); start, index = start+partChunkBytes, index+1 {
		end := min(start+partChunkBytes, len(raw))
		key := partKey(digestHex, index)
		parts.Keys = append(parts.Keys, key)
		data[key] = append([]byte(nil), raw[start:end]...)
	}
	return parts, data
}

// fitSampleDTO measures the actual serialized record, including JSON escaping,
// and moves inline fields to content chunks until the value is below the host
// cap. Associations move first because they have no independent inline budget;
// Extra and Metadata follow for pathological escaping in otherwise bounded
// objects. The part operations join the same batch before the final plan check.
func fitSampleDTO(dto *sampleDTO, parts map[string][]byte) error {
	if len(mustJSON(dto)) < ext.RecordValueBytes {
		return nil
	}
	if dto.AssociationsPart == nil && len(dto.Associations) > 0 {
		part, data := chunkStoredField(mustJSON(dto.Associations))
		dto.Associations = nil
		dto.AssociationsPart = part
		for key, value := range data {
			parts[key] = value
		}
		if len(mustJSON(dto)) < ext.RecordValueBytes {
			return nil
		}
	}
	fields := []struct {
		inline *json.RawMessage
		part   **fieldParts
	}{
		{&dto.Extra, &dto.ExtraPart},
		{&dto.Metadata, &dto.MetadataPart},
	}
	for _, field := range fields {
		if *field.part != nil || len(*field.inline) == 0 {
			continue
		}
		part, data := chunkStoredField(*field.inline)
		*field.inline = nil
		*field.part = part
		for key, value := range data {
			parts[key] = value
		}
		if len(mustJSON(dto)) < ext.RecordValueBytes {
			return nil
		}
	}
	if len(mustJSON(dto)) >= ext.RecordValueBytes {
		return ErrPayloadTooLarge
	}
	return nil
}

func mustJSON(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err) // Every stored DTO contains only validated, marshalable fields.
	}
	return raw
}

func (s *RecordStore) referenceAndPartOps(ctx context.Context, base *batchBase) ([]wire.RecordOperation, error) {
	refKeys := sortedKeys(base.refData)
	partKeys := sortedKeys(base.partData)
	existingRefs, err := recordio.GetMany(ctx, s.hub, colRefs, refKeys)
	if err != nil {
		return nil, err
	}
	existingParts, err := recordio.GetMany(ctx, s.hub, colParts, partKeys)
	if err != nil {
		return nil, err
	}
	ops := make([]wire.RecordOperation, 0, len(refKeys)+len(partKeys))
	for _, key := range refKeys {
		if _, found := existingRefs[key]; found {
			continue
		}
		op, err := ext.RecordPut(colRefs, key, 0, []byte(key), base.refData[key])
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	for _, key := range partKeys {
		if _, found := existingParts[key]; found {
			continue
		}
		op, err := ext.RecordPut(colParts, key, 0, []byte(key), base.partData[key])
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (s *RecordStore) scanReconcile(ctx context.Context, batch Batch, base *batchBase) (reconcilePlan, error) {
	sampleRecords, samplesHigh, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colSamples, Order: "seq_asc"})
	if err != nil {
		return reconcilePlan{}, err
	}
	obsRecords, observationsHigh, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colObservations, Order: "seq_asc"})
	if err != nil {
		return reconcilePlan{}, err
	}
	obs := make(map[SampleUUID]observationDTO, len(obsRecords))
	for _, record := range obsRecords {
		var current observationDTO
		if err := json.Unmarshal(record.Data, &current); err != nil {
			return reconcilePlan{}, err
		}
		obs[SampleUUID(recordKeyID(record.Key, "obs_"))] = current
	}

	var live, round int64
	stale := make([]staleCandidate, 0)
	for _, record := range sampleRecords {
		var dto sampleDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return reconcilePlan{}, err
		}
		if dto.Of != batch.Of || dto.Op == OpDelete {
			continue
		}
		id := dto.UUID
		if base.deleted[id] {
			continue
		}
		live++
		current := base.observed[id]
		if !current {
			if observation, ok := obs[id]; ok {
				current = observation.Stream == batch.Stream.Install && observation.Generation == batch.Generation
			}
		}
		if current {
			round++
		} else {
			stale = append(stale, staleCandidate{id: id, rec: record, dto: dto})
		}
	}
	for id := range base.newLive {
		live++
		if base.observed[id] {
			round++
		}
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].id < stale[j].id })
	return reconcilePlan{
		stale: stale, samplesHigh: samplesHigh, observationsHigh: observationsHigh,
		allowed: SweepAllowed(round, live),
	}, nil
}

func recordKeyID(key, prefix string) string {
	if len(key) > len(prefix) && key[:len(prefix)] == prefix {
		return key[len(prefix):]
	}
	return key
}

func staleTombstoneOp(candidate staleCandidate, now time.Time) (wire.RecordOperation, error) {
	dto := candidate.dto
	dto.Op = OpDelete
	dto.Reason = DeletedByReconcile
	dto.DeletedAt = At(now)
	dto.ReceivedAt = At(now)
	return ext.RecordPut(colSamples, string(candidate.id), candidate.rec.Seq, candidate.rec.SortKey, mustJSON(dto))
}

func selectStaleChunk(stale []staleCandidate, now time.Time) []staleCandidate {
	chunk := make([]staleCandidate, 0, min(len(stale), sweepChunkOps))
	bytes := 0
	for _, candidate := range stale {
		if len(chunk) >= sweepChunkOps || len(chunk) > 0 && bytes+len(candidate.rec.Data) > sweepChunkBytes {
			break
		}
		chunk = append(chunk, candidate)
		bytes += len(candidate.rec.Data)
	}
	return chunk
}

func (s *RecordStore) commitSweepChunk(
	ctx context.Context, batch Batch, now time.Time, settingsRec recordio.Record,
	reconcile reconcilePlan, prep sweepPrepDTO, prepRec recordio.Record, prepFound bool,
	chunk []staleCandidate,
) error {
	ops := make([]wire.RecordOperation, 0, len(chunk)+2)
	for _, candidate := range chunk {
		op, err := staleTombstoneOp(candidate, now)
		if err != nil {
			return err
		}
		ops = append(ops, op)
	}
	prep.Batch = batch.Batch
	prep.Stream = batch.Stream.Install
	prep.Of = batch.Of
	prep.Generation = batch.Generation
	prep.Swept += len(chunk)
	prepKey := hashKey("sweep_", string(batch.Batch))
	prepOp, err := recordio.PutJSON(colSweeps, prepKey, revision(prepRec, prepFound), []byte(prepKey), prep)
	if err != nil {
		return err
	}
	ops = append(ops, prepOp, recordio.Check(colSettings, settingsKey, settingsRec.Seq))
	return recordio.Commit(ctx, s.hub, ops,
		wire.RecordGuard{Collection: colSamples, ExpectedHighSeq: ext.RecordSequence(reconcile.samplesHigh)},
		wire.RecordGuard{Collection: colObservations, ExpectedHighSeq: ext.RecordSequence(reconcile.observationsHigh)},
	)
}

func (s *RecordStore) readProgress(ctx context.Context, batch Batch) (recordio.Record, recordio.Record, error) {
	records, err := recordio.GetMany(ctx, s.hub, colProgress, []string{streamKey(batch.Stream.Install), progressRecordKey(batch.Stream.Install, batch.Of)})
	if err != nil {
		return recordio.Record{}, recordio.Record{}, err
	}
	return records[streamKey(batch.Stream.Install)], records[progressRecordKey(batch.Stream.Install, batch.Of)], nil
}

func (s *RecordStore) streamOperation(batch Batch, now time.Time, prior recordio.Record) (wire.RecordOperation, error) {
	status := StreamStatus{Stream: batch.Stream.Install, CreatedAt: At(now), Types: []TypeProgress{}}
	if prior.Seq > 0 {
		var stored progressDTO
		if err := json.Unmarshal(prior.Data, &stored); err != nil {
			return wire.RecordOperation{}, err
		}
		status = stored.Stream
	}
	status.DeviceModel = batch.Stream.DeviceModel
	status.OSVersion = batch.Stream.OSVersion
	status.AppVersion = batch.Stream.AppVersion
	status.TimeZone = batch.Stream.TimeZone
	status.LastBatchAt = At(now)
	key := streamKey(batch.Stream.Install)
	return recordio.PutJSON(colProgress, key, prior.Seq, []byte(key), progressDTO{Kind: "stream", StreamID: batch.Stream.Install, Stream: status})
}

func (s *RecordStore) progressOperation(
	batch Batch, now time.Time, prior recordio.Record, reconcile Reconcile,
	partData map[string][]byte,
) (wire.RecordOperation, error) {
	var progress TypeProgress
	var anchorPart *fieldParts
	if prior.Seq > 0 {
		var stored progressDTO
		if err := json.Unmarshal(prior.Data, &stored); err != nil {
			return wire.RecordOperation{}, err
		}
		progress = stored.Progress
		anchorPart = stored.AnchorPart
	}
	oldGeneration := 0
	exists := prior.Seq > 0
	if exists {
		oldGeneration = progress.Generation
	}
	changedGeneration := !exists || oldGeneration != batch.Generation
	progress.Of = batch.Of
	progress.Class = batch.Class
	progress.Phase = batch.Phase
	progress.Generation = batch.Generation
	if batch.Anchor != "" {
		progress.Anchor = batch.Anchor
		anchorPart = nil
	} else if anchorPart != nil {
		// Preserve the previous external representation without reading and
		// re-embedding an anchor that may be larger than the record itself.
		progress.Anchor = ""
	}
	if changedGeneration {
		progress.Samples = int64(len(batch.Samples))
		progress.CompleteAt = Time{}
		progress.Reconcile = ReconcileNone
	} else {
		progress.Samples += int64(len(batch.Samples))
	}
	if batch.Complete && batch.Phase == PhaseBackfill {
		progress.Phase = PhaseIncremental
		progress.CompleteAt = At(now)
	}
	if reconcile != ReconcileNone {
		progress.Reconcile = reconcile
	}
	progress.LastBatchAt = At(now)
	key := progressRecordKey(batch.Stream.Install, batch.Of)
	dto := progressDTO{Kind: "progress", StreamID: batch.Stream.Install, Progress: progress, AnchorPart: anchorPart}
	if len(mustJSON(dto)) >= ext.RecordValueBytes && progress.Anchor != "" {
		part, data := chunkStoredField([]byte(progress.Anchor))
		dto.AnchorPart = part
		dto.Progress.Anchor = ""
		for partKey, value := range data {
			partData[partKey] = value
		}
	}
	if len(mustJSON(dto)) >= ext.RecordValueBytes {
		return wire.RecordOperation{}, ErrPayloadTooLarge
	}
	return recordio.PutJSON(colProgress, key, prior.Seq, []byte(key), dto)
}

func planFits(ops []wire.RecordOperation) bool { return planFitsExtra(ops, 0) }

// planFitsExtra accounts for the small fixed stream/progress/receipt/settings
// operations that are appended after the upload and deletion plan.
func planFitsExtra(ops []wire.RecordOperation, extra int) bool {
	count := len(ops) + extra
	if count == 0 || count > archiveMaxBatchOps {
		return false
	}
	var bytes int64
	for _, op := range ops {
		bytes += 128 + int64(len(op.Collection)+len(op.Key))
		if op.DataB64 != nil {
			bytes += int64(len(*op.DataB64))
		}
		if op.SortKeyB64 != nil {
			bytes += int64(len(*op.SortKeyB64))
		}
	}
	bytes += int64(extra) * 512
	if bytes > archiveMaxBatchBytes {
		return false
	}
	parts := (count+ext.RecordFrameOperations-1)/ext.RecordFrameOperations +
		int((bytes+144<<10-1)/(144<<10))
	return parts <= ext.RecordBatchParts
}

// BatchReceipt returns a retained batch answer. Expiry is applied by Service,
// matching MemoryStore's store-level contract.
func (s *RecordStore) BatchReceipt(ctx context.Context, id BatchID) (BatchStatus, bool, error) {
	if err := s.available(); err != nil {
		return BatchStatus{}, false, err
	}
	status, _, found, err := s.batchReceiptRecord(ctx, id)
	return status, found, err
}

// Changes returns current row states above after in host sequence order.
func (s *RecordStore) Changes(ctx context.Context, after Seq, limit int, types []SampleType) (ChangePage, error) {
	if err := s.available(); err != nil {
		return ChangePage{}, err
	}
	if after < 0 {
		return ChangePage{}, fmt.Errorf("%w: after", ErrInvalidQuery)
	}
	limit, err := normalizeLimit(limit)
	if err != nil {
		return ChangePage{}, err
	}
	if err := validateTypeFilter(types); err != nil {
		return ChangePage{}, err
	}
	selectedRecs := make([]recordio.Record, 0, limit+1)
	selectedDTOs := make([]sampleDTO, 0, limit+1)
	high, err := recordio.ScanEach(ctx, s.hub, wire.RecordsScanParams{
		Collection: colSamples, Order: "seq_asc", AfterSeq: strconv.FormatInt(int64(after), 10),
	}, func() {
		selectedRecs = nil
		selectedDTOs = nil
	}, func(record recordio.Record) (bool, error) {
		var dto sampleDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return false, err
		}
		if len(types) > 0 && !containsType(types, dto.Of) {
			return true, nil
		}
		selectedRecs = append(selectedRecs, record)
		selectedDTOs = append(selectedDTOs, dto)
		return len(selectedRecs) <= limit, nil
	})
	if err != nil {
		return ChangePage{}, err
	}
	hasMore := len(selectedRecs) > limit
	if hasMore {
		selectedRecs = selectedRecs[:limit]
		selectedDTOs = selectedDTOs[:limit]
	}
	samples, err := s.hydrateSamples(ctx, selectedRecs, selectedDTOs)
	if err != nil {
		return ChangePage{}, err
	}
	next := maxSeq(after, Seq(high))
	if hasMore && len(samples) > 0 {
		next = samples[len(samples)-1].Seq
	}
	return ChangePage{Changes: samples, Next: strconv.FormatInt(int64(next), 10), HasMore: hasMore, HighWater: strconv.FormatInt(high, 10)}, nil
}

// Samples returns one type's time-ordered rows using the start/UUID keyset.
func (s *RecordStore) Samples(ctx context.Context, query SampleQuery) (SamplePage, error) {
	if err := s.available(); err != nil {
		return SamplePage{}, err
	}
	if !query.Of.Valid() {
		return SamplePage{}, fmt.Errorf("%w: type", ErrInvalidQuery)
	}
	limit, err := normalizeLimit(query.Limit)
	if err != nil {
		return SamplePage{}, err
	}
	if !query.From.IsZero() && !query.Until.IsZero() && !query.From.Before(query.Until) {
		return SamplePage{}, fmt.Errorf("%w: window", ErrInvalidQuery)
	}
	var afterAt time.Time
	var afterID SampleUUID
	if query.Cursor != "" {
		var ok bool
		afterAt, afterID, ok = ParseCursor(query.Cursor)
		if !ok {
			return SamplePage{}, ErrInvalidCursor
		}
	}
	lower := sampleTypePrefix(query.Of)
	upper := sampleTypeUpper(query.Of)
	if !query.From.IsZero() {
		lower = append([]byte(query.Of), 0)
		lower = append(lower, archiveTimeBound(query.From)...)
	}
	if query.Cursor != "" {
		lower = append([]byte(query.Of), 0)
		lower = append(lower, archiveTimeBound(afterAt)...)
		lower = append(lower, 0)
		lower = append(lower, afterID...)
		lower = append(lower, 0) // strict keyset boundary
	}
	if !query.Until.IsZero() {
		upper = append([]byte(query.Of), 0)
		upper = append(upper, archiveTimeBound(query.Until)...)
	}
	chosenRecs := make([]recordio.Record, 0, limit+1)
	chosenDTOs := make([]sampleDTO, 0, limit+1)
	high, err := recordio.ScanEach(ctx, s.hub, wire.RecordsScanParams{
		Collection: colSamples, Order: "sort_asc", LowerB64: encodeB64(lower), UpperB64: encodeB64(upper),
	}, func() {
		chosenRecs = nil
		chosenDTOs = nil
	}, func(record recordio.Record) (bool, error) {
		var dto sampleDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return false, err
		}
		if dto.Of != query.Of || dto.Start.IsZero() {
			return true, nil
		}
		if !query.IncludeDeleted && dto.Op == OpDelete {
			return true, nil
		}
		start := dto.Start.Time()
		if !query.From.IsZero() && start.Before(query.From) {
			return true, nil
		}
		if !query.Until.IsZero() && !start.Before(query.Until) {
			return true, nil
		}
		if query.Cursor != "" {
			if start.Before(afterAt) || start.Equal(afterAt) && string(dto.UUID) <= string(afterID) {
				return true, nil
			}
		}
		chosenRecs = append(chosenRecs, record)
		chosenDTOs = append(chosenDTOs, dto)
		return len(chosenRecs) <= limit, nil
	})
	if err != nil {
		return SamplePage{}, err
	}
	hasMore := len(chosenRecs) > limit
	if hasMore {
		chosenRecs = chosenRecs[:limit]
		chosenDTOs = chosenDTOs[:limit]
	}
	samples, err := s.hydrateSamples(ctx, chosenRecs, chosenDTOs)
	if err != nil {
		return SamplePage{}, err
	}
	if samples == nil {
		samples = []Sample{}
	}
	page := SamplePage{Samples: samples, HasMore: hasMore, HighWater: strconv.FormatInt(high, 10)}
	if hasMore && len(samples) > 0 {
		last := samples[len(samples)-1]
		page.NextCursor = CursorAt(last.Start.Time(), last.UUID)
	}
	return page, nil
}

func encodeB64(raw []byte) string {
	return base64.StdEncoding.EncodeToString(raw)
}

func (s *RecordStore) hydrateSamples(ctx context.Context, records []recordio.Record, dtos []sampleDTO) ([]Sample, error) {
	if len(records) == 0 {
		return []Sample{}, nil
	}
	obsKeys := make([]string, 0, len(dtos))
	refKeys := make([]string, 0, len(dtos)*2)
	partKeys := make([]string, 0)
	for _, dto := range dtos {
		obsKeys = append(obsKeys, observationKey(dto.UUID))
		if dto.SourceRef != "" {
			refKeys = append(refKeys, dto.SourceRef)
		}
		if dto.DeviceRef != "" {
			refKeys = append(refKeys, dto.DeviceRef)
		}
		if dto.MetadataPart != nil {
			partKeys = append(partKeys, dto.MetadataPart.Keys...)
		}
		if dto.ExtraPart != nil {
			partKeys = append(partKeys, dto.ExtraPart.Keys...)
		}
		if dto.AssociationsPart != nil {
			partKeys = append(partKeys, dto.AssociationsPart.Keys...)
		}
	}
	obs, err := recordio.GetMany(ctx, s.hub, colObservations, uniqueStrings(obsKeys))
	if err != nil {
		return nil, err
	}
	refs, err := recordio.GetMany(ctx, s.hub, colRefs, uniqueStrings(refKeys))
	if err != nil {
		return nil, err
	}
	parts, err := recordio.GetMany(ctx, s.hub, colParts, uniqueStrings(partKeys))
	if err != nil {
		return nil, err
	}
	out := make([]Sample, 0, len(dtos))
	for i, dto := range dtos {
		metadata, err := restoreField(dto.Metadata, dto.MetadataPart, parts)
		if err != nil {
			return nil, err
		}
		extra, err := restoreField(dto.Extra, dto.ExtraPart, parts)
		if err != nil {
			return nil, err
		}
		associations := append([]Association(nil), dto.Associations...)
		if dto.AssociationsPart != nil {
			raw, err := restoreField(nil, dto.AssociationsPart, parts)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &associations); err != nil {
				return nil, err
			}
		}
		sample := Sample{
			Seq: Seq(records[i].Seq), Op: dto.Op, UUID: dto.UUID, Revision: dto.Revision,
			Of: dto.Of, Class: dto.Class, Start: dto.Start, End: dto.End, TZ: dto.TZ,
			TZSource: dto.TZSource, Value: cloneFloat(dto.Value), ValueLabel: dto.ValueLabel,
			Unit: dto.Unit, Metadata: Metadata(metadata), Extra: Extra(extra),
			Associations: append([]Association(nil), associations...),
			Generation:   dto.Generation, ReceivedAt: dto.ReceivedAt, DeletedAt: dto.DeletedAt, Reason: dto.Reason,
		}
		if dto.SourceRef != "" {
			ref, ok := refs[dto.SourceRef]
			if !ok {
				return nil, ErrUnavailable
			}
			var source Source
			if err := json.Unmarshal(ref.Data, &source); err != nil {
				return nil, err
			}
			sample.SourceBundle, sample.SourceName, sample.SourceVer = source.BundleID, source.Name, source.Version
		}
		if dto.DeviceRef != "" {
			ref, ok := refs[dto.DeviceRef]
			if !ok {
				return nil, ErrUnavailable
			}
			if err := json.Unmarshal(ref.Data, &sample.Device); err != nil {
				return nil, err
			}
		}
		if observation, ok := obs[observationKey(dto.UUID)]; ok {
			var current observationDTO
			if err := json.Unmarshal(observation.Data, &current); err != nil {
				return nil, err
			}
			sample.Stream, sample.Generation = current.Stream, current.Generation
		}
		out = append(out, sample)
	}
	return out, nil
}

func restoreField(inline json.RawMessage, parts *fieldParts, records map[string]recordio.Record) ([]byte, error) {
	if parts == nil {
		return append([]byte(nil), inline...), nil
	}
	raw := make([]byte, 0, parts.Size)
	for _, key := range parts.Keys {
		record, ok := records[key]
		if !ok {
			return nil, ErrUnavailable
		}
		raw = append(raw, record.Data...)
	}
	if len(raw) != parts.Size {
		return nil, ErrUnavailable
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != parts.Digest {
		return nil, ErrUnavailable
	}
	return raw, nil
}

func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := values[:0]
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// ArchiveStatus returns totals, streams and progress from record collections.
func (s *RecordStore) ArchiveStatus(ctx context.Context) (Status, error) {
	if err := s.available(); err != nil {
		return Status{}, err
	}
	records, high, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colSamples, Order: "seq_asc"})
	if err != nil {
		return Status{}, err
	}
	out := Status{HighWater: strconv.FormatInt(high, 10), Types: []TypeTotal{}, Streams: []StreamStatus{}}
	totals := make(map[SampleType]*TypeTotal)
	for _, record := range records {
		var dto sampleDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return Status{}, err
		}
		total, ok := totals[dto.Of]
		if !ok {
			total = &TypeTotal{Of: dto.Of}
			totals[dto.Of] = total
		}
		if string(dto.Class) > string(total.Class) {
			total.Class = dto.Class
		}
		if dto.Op == OpDelete {
			total.Deleted++
			out.Deleted++
			continue
		}
		total.Live++
		out.Live++
		if !dto.Start.IsZero() && (total.FirstStart.IsZero() || dto.Start.Time().Before(total.FirstStart.Time())) {
			total.FirstStart = dto.Start
		}
		if !dto.End.IsZero() && (total.LastEnd.IsZero() || dto.End.Time().After(total.LastEnd.Time())) {
			total.LastEnd = dto.End
		}
	}
	for _, total := range totals {
		out.Types = append(out.Types, *total)
	}
	sort.Slice(out.Types, func(i, j int) bool { return out.Types[i].Of < out.Types[j].Of })

	progressRecords, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colProgress, Order: "seq_asc"})
	if err != nil {
		return Status{}, err
	}
	streams := make(map[StreamID]*StreamStatus)
	progress := make(map[StreamID][]TypeProgress)
	storedProgress := make([]progressDTO, 0, len(progressRecords))
	anchorKeys := make([]string, 0)
	for _, record := range progressRecords {
		var stored progressDTO
		if err := json.Unmarshal(record.Data, &stored); err != nil {
			return Status{}, err
		}
		storedProgress = append(storedProgress, stored)
		if stored.AnchorPart != nil {
			anchorKeys = append(anchorKeys, stored.AnchorPart.Keys...)
		}
	}
	anchorParts, err := recordio.GetMany(ctx, s.hub, colParts, uniqueStrings(anchorKeys))
	if err != nil {
		return Status{}, err
	}
	for _, stored := range storedProgress {
		if stored.AnchorPart != nil {
			anchor, err := restoreField(nil, stored.AnchorPart, anchorParts)
			if err != nil {
				return Status{}, err
			}
			stored.Progress.Anchor = Anchor(anchor)
		}
		switch stored.Kind {
		case "stream":
			status := stored.Stream
			status.Types = []TypeProgress{}
			streams[stored.StreamID] = &status
		case "progress":
			progress[stored.StreamID] = append(progress[stored.StreamID], stored.Progress)
		}
	}
	for id, stream := range streams {
		stream.Types = progress[id]
		sort.Slice(stream.Types, func(i, j int) bool { return stream.Types[i].Of < stream.Types[j].Of })
		out.Streams = append(out.Streams, *stream)
	}
	sort.Slice(out.Streams, func(i, j int) bool {
		left, right := out.Streams[i].CreatedAt.Time(), out.Streams[j].CreatedAt.Time()
		if !left.Equal(right) {
			return left.Before(right)
		}
		return out.Streams[i].Stream < out.Streams[j].Stream
	})
	return out, nil
}

// ArchiveSettings returns the explicit switch; new installations are off.
func (s *RecordStore) ArchiveSettings(ctx context.Context) (Settings, error) {
	if err := s.available(); err != nil {
		return Settings{}, err
	}
	settings, _, err := s.enabledSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	return Settings{Enabled: settings.Enabled, Revision: settings.Revision}, nil
}

// CompareAndSetArchiveSettings changes the switch only at the caller's
// revision. Enabling is always an explicit owner action.
func (s *RecordStore) CompareAndSetArchiveSettings(ctx context.Context, expectedRevision int64, enabled bool) (Settings, error) {
	if err := s.available(); err != nil {
		return Settings{}, err
	}
	if expectedRevision < 0 {
		return Settings{}, fmt.Errorf("%w: revision", ErrInvalidQuery)
	}
	for attempt := 0; attempt < 6; attempt++ {
		current, record, err := s.enabledSettings(ctx)
		if err != nil {
			return Settings{}, err
		}
		if current.Revision != expectedRevision {
			return Settings{}, &RevisionConflict{Current: Settings{Enabled: current.Enabled, Revision: current.Revision}}
		}
		if current.Enabled == enabled {
			return Settings{Enabled: current.Enabled, Revision: current.Revision}, nil
		}
		next := current
		next.Enabled = enabled
		next.Revision++
		key := settingsKey
		op, err := recordio.PutJSON(colSettings, key, record.Seq, []byte(key), next)
		if err != nil {
			return Settings{}, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				latest, _, readErr := s.enabledSettings(ctx)
				if readErr == nil && latest.Revision != expectedRevision {
					return Settings{}, &RevisionConflict{Current: Settings{Enabled: latest.Enabled, Revision: latest.Revision}}
				}
				continue
			}
			return Settings{}, err
		}
		return Settings{Enabled: next.Enabled, Revision: next.Revision}, nil
	}
	return Settings{}, ErrUnavailable
}
