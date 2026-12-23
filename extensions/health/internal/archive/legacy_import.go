package archive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

// LegacyDomain is the root migration registry name for Archive.
const LegacyDomain = "archive"

// LegacyStreamRow is one health_archive_streams row.
type LegacyStreamRow struct {
	ID          string     `json:"id"`
	DeviceModel string     `json:"device_model"`
	OSVersion   string     `json:"os_version"`
	AppVersion  string     `json:"app_version"`
	TimeZone    string     `json:"time_zone"`
	CreatedAt   time.Time  `json:"created_at"`
	LastBatchAt *time.Time `json:"last_batch_at,omitempty"`
}

// LegacySourceRow is one health_archive_sources row. ID is the database
// bigint reference; Digest is retained as source evidence.
type LegacySourceRow struct {
	ID       int64  `json:"id"`
	Digest   []byte `json:"digest,omitempty"`
	BundleID string `json:"bundle_id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
}

// LegacyDeviceRow is one health_archive_devices row.
type LegacyDeviceRow struct {
	ID          int64  `json:"id"`
	Digest      []byte `json:"digest,omitempty"`
	Name        string `json:"name"`
	Model       string `json:"model"`
	Hardware    string `json:"hardware"`
	ProductType string `json:"product_type"`
}

// LegacySampleRow is one health_archive_samples row. Metadata/Extra are the
// exact original JSON object bytes (json, not jsonb, in the old schema) and
// Associations is the original array. ContentSHA is retained for audit only;
// the target digest is rebuilt with current canonicalization.
type LegacySampleRow struct {
	UUID         string          `json:"uuid"`
	Seq          int64           `json:"seq"`
	Revision     int             `json:"revision"`
	Type         SampleType      `json:"type"`
	Kind         Kind            `json:"kind"`
	StartAt      *time.Time      `json:"start_at,omitempty"`
	EndAt        *time.Time      `json:"end_at,omitempty"`
	TZ           string          `json:"tz"`
	TZSource     TZSource        `json:"tz_source"`
	Value        *float64        `json:"value,omitempty"`
	ValueLabel   string          `json:"value_label"`
	Unit         string          `json:"unit"`
	SourceID     *int64          `json:"source_id,omitempty"`
	DeviceID     *int64          `json:"device_id,omitempty"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	Extra        json.RawMessage `json:"extra,omitempty"`
	Associations json.RawMessage `json:"associations,omitempty"`
	ContentSHA   []byte          `json:"content_sha,omitempty"`
	StreamID     string          `json:"stream_id"`
	Generation   int             `json:"generation"`
	ReceivedAt   time.Time       `json:"received_at"`
	DeletedAt    *time.Time      `json:"deleted_at,omitempty"`
	DeleteReason DeleteReason    `json:"delete_reason"`
}

// LegacyBatchRow is one health_archive_batches row. Result is the original
// JSONB answer object; it is embedded verbatim as private legacy evidence.
type LegacyBatchRow struct {
	BatchID    string          `json:"batch_id"`
	StreamID   string          `json:"stream_id"`
	Type       SampleType      `json:"type"`
	Trigger    string          `json:"trigger"`
	Result     json.RawMessage `json:"result"`
	ReceivedAt time.Time       `json:"received_at"`
}

// LegacyProgressRow is one health_archive_progress row.
type LegacyProgressRow struct {
	StreamID    string     `json:"stream_id"`
	Type        SampleType `json:"type"`
	Kind        Kind       `json:"kind"`
	Phase       Phase      `json:"phase"`
	Generation  int        `json:"generation"`
	Anchor      string     `json:"anchor"`
	Samples     int64      `json:"samples"`
	CompleteAt  *time.Time `json:"complete_at,omitempty"`
	Reconcile   Reconcile  `json:"reconcile"`
	LastBatchAt *time.Time `json:"last_batch_at,omitempty"`
}

// LegacyInput is the complete frozen Archive source slice.
type LegacyInput struct {
	Streams  []LegacyStreamRow   `json:"streams"`
	Sources  []LegacySourceRow   `json:"sources"`
	Devices  []LegacyDeviceRow   `json:"devices"`
	Samples  []LegacySampleRow   `json:"samples"`
	Batches  []LegacyBatchRow    `json:"batches"`
	Progress []LegacyProgressRow `json:"progress"`
	// Settings is the health.archive value when present.
	Settings *struct {
		Enabled  bool  `json:"enabled"`
		Revision int64 `json:"revision"`
	} `json:"settings,omitempty"`
}

// ConvertLegacy encodes frozen Archive rows. It performs no backfill, sweep or
// reconciliation and never truncates an oversized field: fields move to the
// existing archive_parts representation; an irreducible record error aborts
// the whole batch.
func ConvertLegacy(raw json.RawMessage) (legacyio.DomainResult, error) {
	var in LegacyInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return legacyio.DomainResult{}, fmt.Errorf("%w: archive input: %v", legacyio.ErrInvalidSource, err)
	}
	sources := make(map[int64]LegacySourceRow, len(in.Sources))
	for _, source := range in.Sources {
		if _, exists := sources[source.ID]; exists {
			return legacyio.DomainResult{}, fmt.Errorf("%w: duplicate source id %d", legacyio.ErrInvalidSource, source.ID)
		}
		sources[source.ID] = source
	}
	devices := make(map[int64]LegacyDeviceRow, len(in.Devices))
	for _, device := range in.Devices {
		if _, exists := devices[device.ID]; exists {
			return legacyio.DomainResult{}, fmt.Errorf("%w: duplicate device id %d", legacyio.ErrInvalidSource, device.ID)
		}
		devices[device.ID] = device
	}

	ops := make([]legacyio.Op, 0, len(in.Samples)*2+len(in.Streams)+len(in.Batches)+len(in.Progress)+2)
	refs := make(map[string][]byte)
	// Content-addressed chunks are shared across every row: identical large
	// fields must produce one archive_parts operation in the final batch.
	parts := make(map[string][]byte)
	for _, row := range in.Sources {
		source := Source{BundleID: BundleID(row.BundleID), Name: row.Name, Version: row.Version}
		key, data, err := refKey("src_", source)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		if len(row.Digest) > 0 {
			data, err = json.Marshal(struct {
				Source
				LegacyDigest []byte `json:"legacy_digest,omitempty"`
			}{Source: source, LegacyDigest: row.Digest})
			if err != nil {
				return legacyio.DomainResult{}, err
			}
		}
		refs[key] = data
	}
	for _, row := range in.Devices {
		device := Device{Name: row.Name, Model: row.Model, Hardware: row.Hardware, ProductType: ProductType(row.ProductType)}
		key, data, err := refKey("dev_", device)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		if len(row.Digest) > 0 {
			data, err = json.Marshal(struct {
				Device
				LegacyDigest []byte `json:"legacy_digest,omitempty"`
			}{Device: device, LegacyDigest: row.Digest})
			if err != nil {
				return legacyio.DomainResult{}, err
			}
		}
		refs[key] = data
	}
	for _, row := range in.Samples {
		sampleOps, err := convertLegacySample(row, sources, devices, refs, parts)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, sampleOps...)
	}
	for key, data := range refs {
		op, err := legacyio.RawPut(LegacyDomain, colRefs, key, []byte(key), data, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	for _, row := range in.Streams {
		op, err := convertLegacyStream(row, in.Progress)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	for _, row := range in.Progress {
		progressOps, err := convertLegacyProgress(row, parts)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, progressOps...)
	}
	for key, data := range parts {
		op, err := legacyio.RawPut(LegacyDomain, colParts, key, []byte(key), data, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	for _, row := range in.Batches {
		op, err := convertLegacyBatch(row)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	if in.Settings != nil {
		if in.Settings.Revision < 0 {
			return legacyio.DomainResult{}, fmt.Errorf("%w: negative archive settings revision", legacyio.ErrInvalidSource)
		}
		op, err := legacyio.Put(LegacyDomain, colSettings, settingsKey, []byte(settingsKey),
			storedSettings{Enabled: in.Settings.Enabled, Revision: in.Settings.Revision}, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	return legacyio.Finalize(LegacyDomain, ops, nil)
}

func convertLegacySample(
	row LegacySampleRow, sources map[int64]LegacySourceRow, devices map[int64]LegacyDeviceRow,
	refs map[string][]byte, parts map[string][]byte,
) ([]legacyio.Op, error) {
	if row.UUID == "" || row.Seq <= 0 || row.ReceivedAt.IsZero() {
		return nil, fmt.Errorf("%w: archive sample %q missing seq/received_at", legacyio.ErrInvalidSource, row.UUID)
	}
	if row.Revision < 1 {
		return nil, fmt.Errorf("%w: archive sample %q revision %d", legacyio.ErrInvalidSource, row.UUID, row.Revision)
	}
	dto := sampleDTO{
		UUID: SampleUUID(row.UUID), Revision: row.Revision, Of: row.Type, Class: row.Kind,
		TZ: row.TZ, TZSource: row.TZSource, Value: row.Value, ValueLabel: row.ValueLabel, Unit: row.Unit,
		Generation: row.Generation, ReceivedAt: At(row.ReceivedAt),
		LegacySourceID: row.SourceID, LegacyDeviceID: row.DeviceID,
		LegacyContentSHA: append([]byte(nil), row.ContentSHA...),
	}
	if row.StartAt != nil {
		dto.Start = At(*row.StartAt)
	}
	if row.EndAt != nil {
		dto.End = At(*row.EndAt)
	}
	dto.LegacyTimes = &legacySampleTimes{Received: row.ReceivedAt.UTC()}
	if row.StartAt != nil {
		start := row.StartAt.UTC()
		dto.LegacyTimes.Start = &start
	}
	if row.EndAt != nil {
		end := row.EndAt.UTC()
		dto.LegacyTimes.End = &end
	}
	if row.DeletedAt != nil {
		deleted := row.DeletedAt.UTC()
		dto.LegacyTimes.Deleted = &deleted
	}
	if row.DeletedAt != nil {
		dto.Op = OpDelete
		dto.DeletedAt = At(*row.DeletedAt)
		dto.Reason = row.DeleteReason
		if dto.Reason != DeletedByHealthKit && dto.Reason != DeletedByReconcile {
			return nil, fmt.Errorf("%w: archive sample %q delete reason %q", legacyio.ErrInvalidSource, row.UUID, row.DeleteReason)
		}
	} else {
		dto.Op = OpUpsert
		if row.DeleteReason != "" {
			return nil, fmt.Errorf("%w: live sample %q has delete reason", legacyio.ErrInvalidSource, row.UUID)
		}
	}

	var resolvedSource Source
	if row.SourceID != nil {
		source, ok := sources[*row.SourceID]
		if !ok {
			return nil, fmt.Errorf("%w: sample %q references missing source %d", legacyio.ErrInvalidSource, row.UUID, *row.SourceID)
		}
		resolvedSource = Source{BundleID: BundleID(source.BundleID), Name: source.Name, Version: source.Version}
		key, data, err := refKey("src_", resolvedSource)
		if err != nil {
			return nil, err
		}
		dto.SourceRef = key
		if _, exists := refs[key]; !exists {
			refs[key] = data
		}
	}
	var resolvedDevice Device
	if row.DeviceID != nil {
		device, ok := devices[*row.DeviceID]
		if !ok {
			return nil, fmt.Errorf("%w: sample %q references missing device %d", legacyio.ErrInvalidSource, row.UUID, *row.DeviceID)
		}
		resolvedDevice = Device{Name: device.Name, Model: device.Model, Hardware: device.Hardware, ProductType: ProductType(device.ProductType)}
		key, data, err := refKey("dev_", resolvedDevice)
		if err != nil {
			return nil, err
		}
		dto.DeviceRef = key
		if _, exists := refs[key]; !exists {
			refs[key] = data
		}
	}

	if err := attachLegacyField(&dto.Metadata, &dto.MetadataPart, row.Metadata, parts); err != nil {
		return nil, fmt.Errorf("sample %q metadata: %w", row.UUID, err)
	}
	if err := attachLegacyField(&dto.Extra, &dto.ExtraPart, row.Extra, parts); err != nil {
		return nil, fmt.Errorf("sample %q extra: %w", row.UUID, err)
	}
	if len(row.Associations) > 0 && !bytes.Equal(bytes.TrimSpace(row.Associations), []byte("null")) {
		var associations []Association
		if err := json.Unmarshal(row.Associations, &associations); err != nil {
			return nil, fmt.Errorf("%w: sample %q associations: %v", legacyio.ErrInvalidSource, row.UUID, err)
		}
		raw, _ := json.Marshal(associations)
		if len(raw) <= inlineFieldBytes {
			dto.Associations = associations
		} else {
			part, chunks := chunkStoredField(raw)
			dto.AssociationsPart = part
			for key, data := range chunks {
				parts[key] = data
			}
		}
	}

	// Rebuild the target content digest with the same canonicalization and
	// resolved Source/Device the normal upload path uses.
	content := resolvedContent{
		Of: dto.Of, Class: dto.Class, Start: dto.Start, End: dto.End,
		TZ: dto.TZ, TZSource: dto.TZSource, Value: cloneFloat(dto.Value),
		ValueLabel: dto.ValueLabel, Unit: dto.Unit, Source: resolvedSource, Device: resolvedDevice,
		Metadata: canonicalObject(row.Metadata), Extra: canonicalObject(row.Extra),
		Associations: dto.Associations,
	}
	if dto.AssociationsPart != nil {
		_ = json.Unmarshal(row.Associations, &content.Associations)
	}
	digest := content.digest()
	dto.Digest = fmt.Sprintf("%x", digest)
	if err := fitSampleDTO(&dto, parts); err != nil {
		return nil, fmt.Errorf("%w: sample %q cannot fit: %v", legacyio.ErrInvalidSource, row.UUID, err)
	}

	key := string(dto.UUID)
	sortKey := sampleSortKey(dto.Of, dto.Start, dto.UUID)
	sampleOp, err := legacyio.Put(LegacyDomain, colSamples, key, sortKey, dto, row.Seq)
	if err != nil {
		return nil, err
	}
	observation := observationDTO{Stream: StreamID(row.StreamID), Generation: row.Generation}
	obsKey := observationKey(dto.UUID)
	obsOp, err := legacyio.Put(LegacyDomain, colObservations, obsKey, []byte(obsKey), observation, 0)
	if err != nil {
		return nil, err
	}
	return []legacyio.Op{sampleOp, obsOp}, nil
}

func attachLegacyField(inline *json.RawMessage, part **fieldParts, raw json.RawMessage, parts map[string][]byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if !json.Valid(trimmed) || trimmed[0] != '{' {
		return fmt.Errorf("%w: field must be a JSON object", legacyio.ErrInvalidSource)
	}
	if len(trimmed) <= inlineFieldBytes {
		*inline = append(json.RawMessage(nil), trimmed...)
		return nil
	}
	descriptor, chunks := chunkStoredField(trimmed)
	*part = descriptor
	for key, data := range chunks {
		parts[key] = data
	}
	return nil
}

func convertLegacyStream(row LegacyStreamRow, progress []LegacyProgressRow) (legacyio.Op, error) {
	if row.ID == "" || row.CreatedAt.IsZero() {
		return legacyio.Op{}, fmt.Errorf("%w: archive stream missing id/created_at", legacyio.ErrInvalidSource)
	}
	status := StreamStatus{
		Stream: StreamID(row.ID), DeviceModel: row.DeviceModel, OSVersion: row.OSVersion,
		AppVersion: row.AppVersion, TimeZone: row.TimeZone, CreatedAt: At(row.CreatedAt),
		Types: []TypeProgress{},
	}
	if row.LastBatchAt != nil {
		status.LastBatchAt = At(*row.LastBatchAt)
	}
	key := streamKey(StreamID(row.ID))
	times := &legacyProgressTimes{}
	created := row.CreatedAt.UTC()
	times.CreatedAt = &created
	if row.LastBatchAt != nil {
		last := row.LastBatchAt.UTC()
		times.LastBatchAt = &last
	}
	return legacyio.Put(LegacyDomain, colProgress, key, []byte(key),
		progressDTO{Kind: "stream", StreamID: StreamID(row.ID), Stream: status, LegacyTimes: times}, 0)
}

func convertLegacyProgress(row LegacyProgressRow, parts map[string][]byte) ([]legacyio.Op, error) {
	if row.StreamID == "" || row.Type == "" || !row.Phase.Valid() {
		return nil, fmt.Errorf("%w: archive progress %s/%s", legacyio.ErrInvalidSource, row.StreamID, row.Type)
	}
	progress := TypeProgress{
		Of: row.Type, Class: row.Kind, Phase: row.Phase, Generation: row.Generation,
		Anchor: Anchor(row.Anchor), Samples: row.Samples, Reconcile: row.Reconcile,
	}
	if row.CompleteAt != nil {
		progress.CompleteAt = At(*row.CompleteAt)
	}
	if row.LastBatchAt != nil {
		progress.LastBatchAt = At(*row.LastBatchAt)
	}
	key := progressRecordKey(StreamID(row.StreamID), row.Type)
	dto := progressDTO{Kind: "progress", StreamID: StreamID(row.StreamID), Progress: progress}
	times := &legacyProgressTimes{}
	if row.CompleteAt != nil {
		complete := row.CompleteAt.UTC()
		times.CompleteAt = &complete
	}
	if row.LastBatchAt != nil {
		last := row.LastBatchAt.UTC()
		times.LastBatchAt = &last
	}
	if times.CompleteAt != nil || times.LastBatchAt != nil {
		dto.LegacyTimes = times
	}
	if len(mustJSON(dto)) >= extRecordValueBytes && progress.Anchor != "" {
		descriptor, chunks := chunkStoredField([]byte(progress.Anchor))
		dto.AnchorPart = descriptor
		dto.Progress.Anchor = ""
		for partKey, data := range chunks {
			parts[partKey] = data
		}
	}
	if len(mustJSON(dto)) >= extRecordValueBytes {
		return nil, fmt.Errorf("%w: progress %s/%s cannot fit", legacyio.ErrInvalidSource, row.StreamID, row.Type)
	}
	op, err := legacyio.Put(LegacyDomain, colProgress, key, []byte(key), dto, 0)
	if err != nil {
		return nil, err
	}
	return []legacyio.Op{op}, nil
}

// extRecordValueBytes mirrors the public limit without importing ext solely
// for a constant in this file's hot path.
const extRecordValueBytes = 96 << 10

func convertLegacyBatch(row LegacyBatchRow) (legacyio.Op, error) {
	if row.BatchID == "" || row.StreamID == "" || row.Type == "" || row.ReceivedAt.IsZero() {
		return legacyio.Op{}, fmt.Errorf("%w: archive batch missing id/stream/type/time", legacyio.ErrInvalidSource)
	}
	if !json.Valid(row.Result) {
		return legacyio.Op{}, fmt.Errorf("%w: batch %q result is not JSON", legacyio.ErrInvalidSource, row.BatchID)
	}
	var result Result
	if err := json.Unmarshal(row.Result, &result); err != nil {
		return legacyio.Op{}, fmt.Errorf("%w: batch %q result: %v", legacyio.ErrInvalidSource, row.BatchID, err)
	}
	// The original answer is authoritative for retries; retain it verbatim in
	// a private field as well as decoding the queryable result.
	status := legacyBatchStatus{
		BatchStatus: BatchStatus{
			Result: result, Stream: StreamID(row.StreamID), Of: row.Type,
			Trigger: Trigger(row.Trigger), ReceivedAt: At(row.ReceivedAt),
		},
		LegacyResult:     append(json.RawMessage(nil), row.Result...),
		LegacyReceivedAt: row.ReceivedAt.UTC(),
	}
	key := batchKey(BatchID(row.BatchID))
	return legacyio.Put(LegacyDomain, colBatches, key, []byte(key), status, 0)
}

// legacyBatchStatus keeps the original JSONB answer byte-for-byte as evidence
// while the embedded fields remain readable through BatchReceipt.
type legacyBatchStatus struct {
	BatchStatus
	LegacyResult     json.RawMessage `json:"legacy_result,omitempty"`
	LegacyReceivedAt time.Time       `json:"legacy_received_at"`
}
