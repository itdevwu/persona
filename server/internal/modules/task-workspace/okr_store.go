package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	okrStateCollection       = "okr_state"
	okrObservationCollection = "okr_observations"
	okrEvidenceCollection    = "okr_evidence"
	okrRollupCollection      = "okr_rollups"
	okrInitialTenure         = "current"
	okrRecentEntries         = 8
	okrHistoryDefaultLimit   = 20
	okrHistoryMaxLimit       = 100
	okrObservationBodyLimit  = 512 << 10
	okrCycleBodyLimit        = 512 << 10
	okrControlsBodyLimit     = 64 << 10
	okrFixedNanoTimeLayout   = "2006-01-02T15:04:05.000000000Z"
)

var (
	errOKRInvalid     = errors.New("invalid OKR request")
	errOKRNotFound    = errors.New("OKR record not found")
	errOKRConflict    = errors.New("OKR record conflict")
	errOKRForbidden   = errors.New("OKR operation is not permitted by the direction controls")
	errOKRUnavailable = modapi.ErrRecordUnavailable
)

// okrStore owns the four declared record collections. It has no database or Core dependency beyond the narrow
// RecordsPort; every identity in a key is hashed to stay inside the record key bound while the stored value keeps
// the stable identifiers for validation and display.
type okrStore struct {
	records            modapi.RecordsPort
	directions         okrDirectionReader
	directionsRequired bool
	now                func() time.Time
}

func newOKRStore(records modapi.RecordsPort) *okrStore {
	return &okrStore{records: records, now: time.Now}
}

func (s *okrStore) ready() error {
	if s == nil || s.records == nil {
		return errOKRUnavailable
	}
	return nil
}

func okrInvalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRInvalid, fmt.Sprintf(format, args...))
}

func okrConflictf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRConflict, fmt.Sprintf(format, args...))
}

func okrNotFoundf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRNotFound, fmt.Sprintf(format, args...))
}

func classifyOKRRecordError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		return fmt.Errorf("%w: %v", errOKRUnavailable, err)
	case errors.Is(err, modapi.ErrRecordConflict):
		return fmt.Errorf("%w: %v", errOKRConflict, err)
	case errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordQuota), errors.Is(err, modapi.ErrRecordCursor):
		return fmt.Errorf("%w: %v", errOKRInvalid, err)
	default:
		return err
	}
}

func okrIDHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func okrReceiptHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func okrKey(value string) modapi.RecordLogicalKey { return modapi.RecordLogicalKey(value) }

func okrPrefixEnd(prefix []byte) []byte {
	end := append([]byte(nil), prefix...)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] < 0xff {
			end[i]++
			return end[:i+1]
		}
	}
	return nil
}

func okrTimeKey(t time.Time) string {
	if t.IsZero() {
		return "0001-01-01T00:00:00.000000000Z"
	}
	return t.UTC().Format(okrFixedNanoTimeLayout)
}

func okrActiveKey(direction, tenure string) string {
	return "a/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrActivePrefix(direction string) []byte {
	return []byte("a/" + okrIDHash(direction) + "/")
}

func okrActiveSortKey(direction, tenure string) []byte {
	return []byte("a/" + okrIDHash(direction) + "/" + okrIDHash(tenure))
}

func okrCycleKey(direction, tenure, cycle string) string {
	return "c/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle)
}

func okrCyclePrefix(direction, tenure string) []byte {
	return []byte("c/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

func okrDirectionCyclePrefix(direction string) []byte {
	return []byte("c/" + okrIDHash(direction) + "/")
}

func okrControlsKey(direction, tenure string) string {
	return "p/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrControlsPrefix(direction string) []byte {
	return []byte("p/" + okrIDHash(direction) + "/")
}

func okrReceiptKey(direction, tenure, idempotencyKey string) string {
	return "r/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrReceiptHash(idempotencyKey)
}

func okrObservationKey(direction, tenure, cycle, observation string) string {
	return "o/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(observation)
}

func okrObservationPrefix(direction, tenure, cycle string) []byte {
	return []byte("o/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrEvidenceKey(direction, tenure, cycle, evidence string) string {
	return "e/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(evidence)
}

func okrEvidencePrefix(direction, tenure, cycle string) []byte {
	return []byte("e/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrRollupKey(direction, tenure, cycle, series string) string {
	return "l/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(series)
}

func okrRollupPrefix(direction, tenure, cycle string) []byte {
	return []byte("l/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

type okrActivePointer struct {
	DirectionID okrwire.DirectionID `json:"direction_id"`
	TenureID    okrwire.TenureID    `json:"tenure_id"`
	CycleID     okrwire.CycleID     `json:"cycle_id"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

type okrObservationReceipt struct {
	Fingerprint string                         `json:"fingerprint"`
	Result      okrwire.ObservationWriteResult `json:"result"`
}

func okrEncode(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, okrInvalidf("encode record: %v", err)
	}
	return data, nil
}

func okrDecode[T any](record *modapi.StorageRecord) (T, error) {
	var value T
	if record == nil {
		return value, nil
	}
	if err := json.Unmarshal(record.Data, &value); err != nil {
		return value, fmt.Errorf("okr: decode stored record %q: %w", record.Key, err)
	}
	return value, nil
}

func (s *okrStore) get(ctx context.Context, collection, key string) (*modapi.StorageRecord, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	result, err := s.records.Get(ctx, modapi.RecordGetQuery{
		Collection: modapi.RecordCollection(collection),
		Keys:       []modapi.RecordLogicalKey{okrKey(key)},
	})
	if err != nil {
		return nil, classifyOKRRecordError(err)
	}
	if len(result.Results) == 0 || !result.Results[0].Found {
		return nil, nil
	}
	return result.Results[0].Record, nil
}

func (s *okrStore) scanPage(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if err := s.ready(); err != nil {
		return modapi.RecordScanResult{}, err
	}
	if query.Limit <= 0 || query.Limit > modapi.RecordScanLimit {
		query.Limit = modapi.RecordScanLimit
	}
	result, err := s.records.Scan(ctx, query)
	if err != nil {
		return modapi.RecordScanResult{}, classifyOKRRecordError(err)
	}
	return result, nil
}

func (s *okrStore) scanAll(ctx context.Context, collection string, order modapi.RecordScanOrder, lower, upper []byte) ([]modapi.StorageRecord, error) {
	var records []modapi.StorageRecord
	cursor := ""
	for {
		page, err := s.scanPage(ctx, modapi.RecordScanQuery{
			Collection: modapi.RecordCollection(collection),
			Order:      order,
			Lower:      lower,
			Upper:      upper,
			Cursor:     cursor,
		})
		if err != nil {
			return nil, err
		}
		records = append(records, page.Records...)
		if !page.HasMore || page.NextCursor == "" || page.NextCursor == cursor {
			return records, nil
		}
		cursor = page.NextCursor
	}
}

func okrPut(collection, key string, expected modapi.RecordRevision, sortKey []byte, value any) (modapi.RecordOperation, error) {
	data, err := okrEncode(value)
	if err != nil {
		return modapi.RecordOperation{}, err
	}
	if sortKey == nil {
		sortKey = []byte{}
	}
	return modapi.RecordOperation{
		Op:         modapi.RecordOpPut,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   expected,
		SortKey:    sortKey,
		Data:       data,
	}, nil
}

func okrRemove(collection, key string, expected modapi.RecordRevision) modapi.RecordOperation {
	return modapi.RecordOperation{
		Op:         modapi.RecordOpRemove,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   expected,
	}
}

func (s *okrStore) commit(ctx context.Context, ops []modapi.RecordOperation) error {
	if len(ops) == 0 {
		return nil
	}
	if _, err := s.records.Commit(ctx, modapi.RecordCommitRequest{Ops: ops}); err != nil {
		return classifyOKRRecordError(err)
	}
	return nil
}

func (s *okrStore) resolveTenure(ctx context.Context, direction, requested string) (string, error) {
	if requested != "" {
		return requested, nil
	}
	records, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrActivePrefix(direction), okrPrefixEnd(okrActivePrefix(direction)))
	if err != nil {
		return "", err
	}
	var latest *okrActivePointer
	for i := range records {
		pointer, err := okrDecode[okrActivePointer](&records[i])
		if err != nil {
			return "", err
		}
		if pointer.TenureID == "" {
			continue
		}
		if latest == nil || pointer.UpdatedAt.After(latest.UpdatedAt) {
			copy := pointer
			latest = &copy
		}
	}
	if latest != nil {
		return string(latest.TenureID), nil
	}
	// Before the first cycle there may already be an explicit controls record. When it is unambiguous, keep using
	// that tenure for subsequent writes that omit tenure_id.
	controlRecords, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrControlsPrefix(direction), okrPrefixEnd(okrControlsPrefix(direction)))
	if err != nil {
		return "", err
	}
	tenures := map[okrwire.TenureID]struct{}{}
	for i := range controlRecords {
		controls, err := okrDecode[okrwire.ControlsState](&controlRecords[i])
		if err != nil {
			return "", err
		}
		if controls.TenureID != "" {
			tenures[controls.TenureID] = struct{}{}
		}
	}
	if len(tenures) == 1 {
		for tenure := range tenures {
			return string(tenure), nil
		}
	}
	cycleRecords, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrDirectionCyclePrefix(direction), okrPrefixEnd(okrDirectionCyclePrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range cycleRecords {
		cycle, err := okrDecode[okrwire.CycleSnapshot](&cycleRecords[i])
		if err != nil {
			return "", err
		}
		if cycle.Cycle.TenureID != "" {
			tenures[cycle.Cycle.TenureID] = struct{}{}
		}
	}
	if len(tenures) == 1 {
		for tenure := range tenures {
			return string(tenure), nil
		}
	}
	return okrInitialTenure, nil
}

func (s *okrStore) controls(ctx context.Context, direction, tenure string) (okrwire.ControlsState, modapi.RecordRevision, error) {
	state := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
	}
	record, err := s.get(ctx, okrStateCollection, okrControlsKey(direction, tenure))
	if err != nil {
		return state, 0, err
	}
	if record == nil {
		return state, 0, nil
	}
	stored, err := okrDecode[okrwire.ControlsState](record)
	if err != nil {
		return state, 0, err
	}
	stored.DirectionID = state.DirectionID
	stored.TenureID = state.TenureID
	return stored, modapi.RecordRevision(record.Revision), nil
}

func (s *okrStore) setControls(ctx context.Context, in okrwire.ControlsPatch) (okrwire.ControlsState, error) {
	if err := s.ready(); err != nil {
		return okrwire.ControlsState{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrwire.ControlsState{}, okrInvalidf("direction id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.ControlsState{}, err
	}
	if in.Controls != nil {
		if in.UIVisible != nil || in.TargetAccepted != nil || in.CollectionAuthorized != nil || in.AlertsSubscribed != nil || in.Unmute != nil {
			return okrwire.ControlsState{}, okrInvalidf("use either controls or individual fields, not both")
		}
		controls := *in.Controls
		in.UIVisible = &controls.UIVisible
		in.TargetAccepted = &controls.TargetAccepted
		in.CollectionAuthorized = &controls.CollectionAuthorized
		in.AlertsSubscribed = &controls.AlertsSubscribed
	}
	hasControlPatch := in.UIVisible != nil || in.TargetAccepted != nil || in.CollectionAuthorized != nil || in.AlertsSubscribed != nil
	if !hasControlPatch && (in.Unmute == nil || !*in.Unmute) {
		return okrwire.ControlsState{}, okrInvalidf("at least one control field or the explicit unmute command is required")
	}
	if !hasControlPatch && in.Unmute != nil && *in.Unmute {
		if _, err := s.unmute(ctx, direction, tenure); err != nil {
			return okrwire.ControlsState{}, err
		}
		current, _, err := s.controls(ctx, direction, tenure)
		return current, err
	}

	current, expected, err := s.controls(ctx, direction, tenure)
	if err != nil {
		return okrwire.ControlsState{}, err
	}
	if in.ExpectedRevision != 0 && in.ExpectedRevision != current.Revision {
		return okrwire.ControlsState{}, okrConflictf("controls revision %d does not match expected %d", current.Revision, in.ExpectedRevision)
	}
	if in.UIVisible != nil {
		current.UIVisible = *in.UIVisible
	}
	if in.TargetAccepted != nil {
		current.TargetAccepted = *in.TargetAccepted
	}
	if in.CollectionAuthorized != nil {
		current.CollectionAuthorized = *in.CollectionAuthorized
	}
	if in.AlertsSubscribed != nil {
		current.AlertsSubscribed = *in.AlertsSubscribed
	}
	current.Revision++
	op, err := okrPut(okrStateCollection, okrControlsKey(direction, tenure), expected, append(okrControlsPrefix(direction), []byte(okrIDHash(tenure))...), current)
	if err != nil {
		return okrwire.ControlsState{}, err
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		return okrwire.ControlsState{}, err
	}
	if in.Unmute != nil && *in.Unmute {
		if _, err := s.unmute(ctx, direction, tenure); err != nil {
			return okrwire.ControlsState{}, err
		}
	}
	return current, nil
}

func (s *okrStore) cycle(ctx context.Context, direction, tenure, cycleID string) (okrwire.CycleSnapshot, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, okrStateCollection, okrCycleKey(direction, tenure, cycleID))
	if err != nil {
		return okrwire.CycleSnapshot{}, nil, err
	}
	if record == nil {
		return okrwire.CycleSnapshot{}, nil, nil
	}
	snapshot, err := okrDecode[okrwire.CycleSnapshot](record)
	if err != nil {
		return okrwire.CycleSnapshot{}, nil, err
	}
	return snapshot, record, nil
}

type okrCyclePrepareOptions struct {
	// acceptTarget records the user's explicit proposal acceptance in the same commit as the new active cycle.
	acceptTarget bool
	// skipPointer lets rollover prepare the old and new cycles before writing one explicitly checked pointer op.
	skipPointer bool
}

type okrCyclePreparation struct {
	result okrwire.CycleSaveResult
	ops    []modapi.RecordOperation
	states []okrwire.SeriesState
}

func (s *okrStore) saveCycle(ctx context.Context, in okrwire.CycleSaveRequest) (okrwire.CycleSaveResult, error) {
	prepared, err := s.prepareCycleSave(ctx, in, time.Time{}, okrCyclePrepareOptions{})
	if err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	if err := s.commit(ctx, prepared.ops); err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	return prepared.result, nil
}

// prepareCycleSave validates a complete cycle and reads every compare-and-swap revision, but writes nothing. The
// caller can append proposal, decision or rollover operations and commit the whole batch atomically.
func (s *okrStore) prepareCycleSave(ctx context.Context, in okrwire.CycleSaveRequest, now time.Time, opts okrCyclePrepareOptions) (okrCyclePreparation, error) {
	if err := s.ready(); err != nil {
		return okrCyclePreparation{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrCyclePreparation{}, okrInvalidf("direction id is required")
	}
	cycle, metrics, series, expected := in.Normalize()
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	if cycle.DirectionID != "" && string(cycle.DirectionID) != direction {
		return okrCyclePreparation{}, okrInvalidf("cycle direction does not match the path direction")
	}
	if cycle.TenureID != "" && string(cycle.TenureID) != tenure {
		return okrCyclePreparation{}, okrInvalidf("cycle tenure does not match the requested tenure")
	}
	cycle.DirectionID = okrwire.DirectionID(direction)
	cycle.TenureID = okrwire.TenureID(tenure)
	if err := cycle.Validate(); err != nil {
		return okrCyclePreparation{}, okrInvalidf("%v", err)
	}
	var controlsOp *modapi.RecordOperation
	if cycle.Status == okr.CycleStatusActive {
		permissions, controlsRevision, err := s.controls(ctx, direction, tenure)
		if err != nil {
			return okrCyclePreparation{}, err
		}
		if !permissions.TargetAccepted {
			if !opts.acceptTarget {
				return okrCyclePreparation{}, fmt.Errorf("%w: target acceptance is required before activating a cycle", errOKRForbidden)
			}
			accepted := permissions
			accepted.TargetAccepted = true
			accepted.Revision++
			op, err := okrPut(okrStateCollection, okrControlsKey(direction, tenure), controlsRevision,
				append(okrControlsPrefix(direction), []byte(okrIDHash(tenure))...), accepted)
			if err != nil {
				return okrCyclePreparation{}, err
			}
			controlsOp = &op
		}
	}

	metricIDs := make(map[okrwire.MetricID]struct{}, len(metrics))
	for i := range metrics {
		if metrics[i].DirectionID != "" && metrics[i].DirectionID != okrwire.DirectionID(direction) {
			return okrCyclePreparation{}, okrInvalidf("metric %s belongs to another direction", metrics[i].ID)
		}
		metrics[i].DirectionID = okrwire.DirectionID(direction)
		if err := metrics[i].Validate(); err != nil {
			return okrCyclePreparation{}, okrInvalidf("%v", err)
		}
		if _, duplicate := metricIDs[metrics[i].ID]; duplicate {
			return okrCyclePreparation{}, okrInvalidf("duplicate metric id %q", metrics[i].ID)
		}
		metricIDs[metrics[i].ID] = struct{}{}
	}
	seriesIDs := make(map[okrwire.SeriesID]struct{}, len(series))
	for i := range series {
		if err := series[i].Validate(); err != nil {
			return okrCyclePreparation{}, okrInvalidf("%v", err)
		}
		if _, ok := metricIDs[series[i].MetricID]; !ok {
			return okrCyclePreparation{}, okrInvalidf("series %s refers to unknown metric %s", series[i].ID, series[i].MetricID)
		}
		if _, duplicate := seriesIDs[series[i].ID]; duplicate {
			return okrCyclePreparation{}, okrInvalidf("duplicate series id %q", series[i].ID)
		}
		seriesIDs[series[i].ID] = struct{}{}
	}

	existing, existingRecord, err := s.cycle(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	if expected == 0 && existingRecord != nil {
		return okrCyclePreparation{}, okrConflictf("cycle %q already exists at revision %d", cycle.ID, existing.Revision)
	}
	if expected > 0 {
		if existingRecord == nil {
			return okrCyclePreparation{}, okrNotFoundf("cycle %q does not exist", cycle.ID)
		}
		if existing.Revision != expected {
			return okrCyclePreparation{}, okrConflictf("cycle revision %d does not match expected %d", existing.Revision, expected)
		}
	}

	if now.IsZero() {
		now = s.now()
	}
	now = now.UTC()
	cycle.Revision = expected + 1
	snapshot := okrwire.CycleSnapshot{
		Cycle:     cycle,
		Metrics:   metrics,
		Series:    series,
		Revision:  cycle.Revision,
		UpdatedAt: now,
	}
	if snapshot.Metrics == nil {
		snapshot.Metrics = []okrwire.MetricSpec{}
	}
	if snapshot.Series == nil {
		snapshot.Series = []okrwire.MetricSeries{}
	}

	observations, err := s.loadObservations(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	changes, err := s.loadChanges(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	states, err := s.reconcileAll(snapshot, observations, changes, now)
	if err != nil {
		return okrCyclePreparation{}, err
	}
	rollupRevisions, err := s.rollupRevisions(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}

	cycleOp, err := okrPut(okrStateCollection, okrCycleKey(direction, tenure, string(cycle.ID)), revisionOf(existingRecord), okrCycleSortKey(direction, tenure, snapshot), snapshot)
	if err != nil {
		return okrCyclePreparation{}, err
	}
	ops := []modapi.RecordOperation{cycleOp}
	if controlsOp != nil {
		ops = append(ops, *controlsOp)
	}
	if !opts.skipPointer {
		pointerOp, err := s.cyclePointerOperation(ctx, direction, tenure, snapshot, now)
		if err != nil {
			return okrCyclePreparation{}, err
		}
		if pointerOp != nil {
			ops = append(ops, *pointerOp)
		}
	}
	for _, state := range states {
		expectedRollup := rollupRevisions[state.Series.ID]
		op, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, string(cycle.ID), string(state.Series.ID)), expectedRollup, okrRollupSortKey(direction, tenure, string(cycle.ID), string(state.Series.ID)), state)
		if err != nil {
			return okrCyclePreparation{}, err
		}
		ops = append(ops, op)
	}
	return okrCyclePreparation{
		result: okrwire.CycleSaveResult{
			DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), CycleSnapshot: snapshot,
		},
		ops: ops, states: states,
	}, nil
}

func revisionOf(record *modapi.StorageRecord) modapi.RecordRevision {
	if record == nil {
		return 0
	}
	return modapi.RecordRevision(record.Revision)
}

func okrCycleSortKey(direction, tenure string, snapshot okrwire.CycleSnapshot) []byte {
	return append(okrCyclePrefix(direction, tenure), []byte(okrTimeKey(snapshot.Cycle.PeriodStart)+"/"+okrIDHash(string(snapshot.Cycle.ID)))...)
}

func okrRollupSortKey(direction, tenure, cycle, series string) []byte {
	return append(okrRollupPrefix(direction, tenure, cycle), []byte(okrIDHash(series))...)
}

// cyclePointerOperation enforces the single-current-cycle invariant. The pointer record's expected storage revision
// is the compare-and-swap point: two concurrently activating cycles cannot both replace an absent or stale pointer.
func (s *okrStore) cyclePointerOperation(ctx context.Context, direction, tenure string, snapshot okrwire.CycleSnapshot, now time.Time) (*modapi.RecordOperation, error) {
	key := okrActiveKey(direction, tenure)
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil {
		return nil, err
	}
	var pointer *okrActivePointer
	if record != nil {
		stored, err := okrDecode[okrActivePointer](record)
		if err != nil {
			return nil, err
		}
		pointer = &stored
	}
	closed := snapshot.Cycle.Status == okr.CycleStatusCompleted || snapshot.Cycle.Status == okr.CycleStatusArchived
	if pointer != nil && pointer.CycleID == snapshot.Cycle.ID {
		if closed {
			op := okrRemove(okrStateCollection, key, revisionOf(record))
			return &op, nil
		}
		value := *pointer
		value.UpdatedAt = now
		op, err := okrPut(okrStateCollection, key, revisionOf(record), okrActiveSortKey(direction, tenure), value)
		if err != nil {
			return nil, err
		}
		return &op, nil
	}
	if closed {
		return nil, nil
	}
	if pointer != nil && (snapshot.Cycle.Status == okr.CycleStatusDraft || snapshot.Cycle.Status == okr.CycleStatusPaused) {
		other, _, err := s.cycle(ctx, direction, tenure, string(pointer.CycleID))
		if err != nil {
			return nil, err
		}
		if other.Cycle.Status == okr.CycleStatusActive {
			// A draft or paused sibling never hides the active cycle.
			return nil, nil
		}
	}
	if pointer != nil && snapshot.Cycle.Status == okr.CycleStatusActive {
		other, _, err := s.cycle(ctx, direction, tenure, string(pointer.CycleID))
		if err != nil {
			return nil, err
		}
		if other.Cycle.Status == okr.CycleStatusActive {
			return nil, okrConflictf("cycle %q is already active for this direction tenure; complete or archive it first", other.Cycle.ID)
		}
	}
	value := okrActivePointer{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		CycleID:     snapshot.Cycle.ID,
		UpdatedAt:   now,
	}
	op, err := okrPut(okrStateCollection, key, revisionOf(record), okrActiveSortKey(direction, tenure), value)
	if err != nil {
		return nil, err
	}
	return &op, nil
}

func (s *okrStore) rollupRevisions(ctx context.Context, direction, tenure, cycle string) (map[okrwire.SeriesID]modapi.RecordRevision, error) {
	records, err := s.scanAll(ctx, okrRollupCollection, modapi.RecordScanSortAsc, okrRollupPrefix(direction, tenure, cycle), okrPrefixEnd(okrRollupPrefix(direction, tenure, cycle)))
	if err != nil {
		return nil, err
	}
	out := make(map[okrwire.SeriesID]modapi.RecordRevision, len(records))
	for i := range records {
		state, err := okrDecode[okrwire.SeriesState](&records[i])
		if err != nil {
			return nil, err
		}
		out[state.Series.ID] = modapi.RecordRevision(records[i].Revision)
	}
	return out, nil
}
