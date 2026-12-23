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

func okrObservationSortKey(direction, tenure, cycle string, observation okrwire.Observation) []byte {
	key := okrObservationPrefix(direction, tenure, cycle)
	key = append(key, okrIDHash(string(observation.SeriesID))+"/"...)
	switch {
	case !observation.MeasuredAt.IsZero():
		key = append(key, "t/"+okrTimeKey(observation.MeasuredAt)+"/"...)
	case observation.MainlineOrder != nil:
		key = append(key, fmt.Sprintf("m/%020d/", *observation.MainlineOrder)...)
	}
	return append(key, okrIDHash(string(observation.ID))...)
}

func okrEvidenceSortKey(direction, tenure, cycle string, evidence okrwire.Evidence) []byte {
	key := okrEvidencePrefix(direction, tenure, cycle)
	if evidence.Change != nil {
		key = append(key, fmt.Sprintf("o/%020d/", evidence.Change.Order)...)
	} else {
		key = append(key, "t/"+okrTimeKey(evidence.OccurredAt)+"/"...)
	}
	return append(key, okrIDHash(string(evidence.ID))...)
}

func (s *okrStore) loadObservations(ctx context.Context, direction, tenure, cycle string) ([]okrwire.Observation, error) {
	prefix := okrObservationPrefix(direction, tenure, cycle)
	records, err := s.scanAll(ctx, okrObservationCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return nil, err
	}
	observations := make([]okrwire.Observation, 0, len(records))
	for i := range records {
		observation, err := okrDecode[okrwire.Observation](&records[i])
		if err != nil {
			return nil, err
		}
		observations = append(observations, observation)
	}
	return observations, nil
}

func (s *okrStore) loadEvidence(ctx context.Context, direction, tenure, cycle string) ([]okrwire.Evidence, error) {
	prefix := okrEvidencePrefix(direction, tenure, cycle)
	records, err := s.scanAll(ctx, okrEvidenceCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return nil, err
	}
	items := make([]okrwire.Evidence, 0, len(records))
	for i := range records {
		item, err := okrDecode[okrwire.Evidence](&records[i])
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *okrStore) loadChanges(ctx context.Context, direction, tenure, cycle string) ([]okrwire.Change, error) {
	evidence, err := s.loadEvidence(ctx, direction, tenure, cycle)
	if err != nil {
		return nil, err
	}
	changes := make([]okrwire.Change, 0, len(evidence))
	for _, item := range evidence {
		if item.Kind == okrwire.EvidenceChange && item.Change != nil {
			changes = append(changes, *item.Change)
		}
	}
	return changes, nil
}

func okrMetric(snapshot okrwire.CycleSnapshot, series okrwire.MetricSeries) (okrwire.MetricSpec, error) {
	for _, metric := range snapshot.Metrics {
		if metric.ID == series.MetricID {
			return metric, nil
		}
	}
	return okrwire.MetricSpec{}, okrInvalidf("series %s refers to unknown metric %s", series.ID, series.MetricID)
}

func mapOKRReconcileError(err error) error {
	switch {
	case errors.Is(err, okr.ErrIdempotencyConflict), errors.Is(err, okr.ErrObservationConflict),
		errors.Is(err, okr.ErrBaselineConflict), errors.Is(err, okr.ErrBaselineNotFound):
		return fmt.Errorf("%w: %v", errOKRConflict, err)
	default:
		return okrInvalidf("%v", err)
	}
}

func (s *okrStore) reconcileSeries(snapshot okrwire.CycleSnapshot, series okrwire.MetricSeries, observations []okrwire.Observation, changes []okrwire.Change, now time.Time) (okrwire.SeriesState, error) {
	metric, err := okrMetric(snapshot, series)
	if err != nil {
		return okrwire.SeriesState{}, err
	}
	result, err := okr.Reconcile(metric, series, observations, changes)
	if err != nil {
		return okrwire.SeriesState{}, mapOKRReconcileError(err)
	}
	recent := result.Entries
	if len(recent) > okrRecentEntries {
		recent = recent[len(recent)-okrRecentEntries:]
	}
	return okrwire.SeriesState{
		Series:         series,
		Reconciliation: result.Reconciliation,
		Noise:          result.Noise,
		Migration:      result.Migration,
		RecentEntries:  append([]okrwire.AttributionEntry(nil), recent...),
		UpdatedAt:      now,
	}, nil
}

func (s *okrStore) reconcileAll(snapshot okrwire.CycleSnapshot, observations []okrwire.Observation, changes []okrwire.Change, now time.Time) ([]okrwire.SeriesState, error) {
	states := make([]okrwire.SeriesState, 0, len(snapshot.Series))
	for _, series := range snapshot.Series {
		state, err := s.reconcileSeries(snapshot, series, observations, changes, now)
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, nil
}

func okrObservationFingerprint(cycle string, observation okrwire.Observation) (string, error) {
	observation.MeasuredAt = observation.MeasuredAt.UTC()
	identity := struct {
		CycleID     string              `json:"cycle_id"`
		Observation okrwire.Observation `json:"observation"`
	}{CycleID: cycle, Observation: observation}
	raw, err := json.Marshal(identity)
	if err != nil {
		return "", okrInvalidf("encode observation identity: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (s *okrStore) recordObservation(ctx context.Context, in okrwire.ObservationWriteRequest) (okrwire.ObservationWriteResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.ObservationWriteResult{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrwire.ObservationWriteResult{}, okrInvalidf("direction id is required")
	}
	raw := in.Normalize()
	if err := raw.Validate(); err != nil {
		return okrwire.ObservationWriteResult{}, okrInvalidf("%v", err)
	}
	cycleID := string(in.CycleID)
	if cycleID == "" {
		return okrwire.ObservationWriteResult{}, okrInvalidf("cycle id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.ObservationWriteResult{}, err
	}
	idempotencyKey := raw.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = "observation:" + string(raw.ID)
	}
	fingerprint, err := okrObservationFingerprint(cycleID, raw)
	if err != nil {
		return okrwire.ObservationWriteResult{}, err
	}
	receiptKey := okrReceiptKey(direction, tenure, idempotencyKey)

	for attempt := 0; attempt < 3; attempt++ {
		receiptRecord, err := s.get(ctx, okrStateCollection, receiptKey)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		if receiptRecord != nil {
			receipt, err := okrDecode[okrObservationReceipt](receiptRecord)
			if err != nil {
				return okrwire.ObservationWriteResult{}, err
			}
			if receipt.Fingerprint != fingerprint {
				return okrwire.ObservationWriteResult{}, okrConflictf("idempotency key %q was reused with different observation content", idempotencyKey)
			}
			result := receipt.Result
			result.Replayed = true
			return result, nil
		}

		permissions, _, err := s.controls(ctx, direction, tenure)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		if !permissions.CollectionAuthorized {
			return okrwire.ObservationWriteResult{}, fmt.Errorf("%w: collection authorization is required before recording observations", errOKRForbidden)
		}

		snapshot, _, err := s.cycle(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		if snapshot.Cycle.ID == "" {
			return okrwire.ObservationWriteResult{}, okrNotFoundf("cycle %q does not exist", cycleID)
		}
		if snapshot.Cycle.Status == okr.CycleStatusCompleted || snapshot.Cycle.Status == okr.CycleStatusArchived {
			return okrwire.ObservationWriteResult{}, okrConflictf("cycle %q is closed for new observations", cycleID)
		}
		var series okrwire.MetricSeries
		foundSeries := false
		for _, candidate := range snapshot.Series {
			if candidate.ID == raw.SeriesID {
				series = candidate
				foundSeries = true
				break
			}
		}
		if !foundSeries {
			return okrwire.ObservationWriteResult{}, okrInvalidf("unknown series %q in cycle %q", raw.SeriesID, cycleID)
		}
		metric, err := okrMetric(snapshot, series)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}

		observation := raw
		if observation.EnvFingerprint == "" {
			observation.EnvFingerprint = series.EnvFingerprint
		} else if observation.EnvFingerprint != series.EnvFingerprint {
			return okrwire.ObservationWriteResult{}, okrInvalidf("observation environment does not match series %q", series.ID)
		}
		if observation.DefinitionVersion == "" {
			observation.DefinitionVersion = metric.DefinitionVersion
		}
		if observation.Ratio != nil && metric.RatioScope != nil {
			if observation.Ratio.DenominatorID == "" {
				observation.Ratio.DenominatorID = metric.RatioScope.DenominatorID
			}
			if observation.Ratio.PopulationID == "" {
				observation.Ratio.PopulationID = metric.RatioScope.PopulationID
			}
		}
		if err := observation.Validate(); err != nil {
			return okrwire.ObservationWriteResult{}, okrInvalidf("%v", err)
		}

		observationKey := okrObservationKey(direction, tenure, cycleID, string(observation.ID))
		existing, err := s.get(ctx, okrObservationCollection, observationKey)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		if existing != nil {
			return okrwire.ObservationWriteResult{}, okrConflictf("observation %q already exists; reuse its idempotency key for a replay", observation.ID)
		}

		observations, err := s.loadObservations(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		changes, err := s.loadChanges(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		observations = append(observations, observation)
		now := s.now().UTC()
		state, err := s.reconcileSeries(snapshot, series, observations, changes, now)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		result := okrwire.ObservationWriteResult{
			ObservationID:  observation.ID,
			Reconciliation: state.Reconciliation,
			Noise:          state.Noise,
		}
		receiptData, err := okrEncode(okrObservationReceipt{Fingerprint: fingerprint, Result: result})
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		receiptOp := modapi.RecordOperation{
			Op:         modapi.RecordOpPut,
			Collection: modapi.RecordCollection(okrStateCollection),
			Key:        okrKey(receiptKey),
			Expected:   0,
			SortKey:    []byte("q/" + okrIDHash(direction) + "/" + okrIDHash(tenure)),
			Data:       receiptData,
		}
		observationOp, err := okrPut(okrObservationCollection, observationKey, 0, okrObservationSortKey(direction, tenure, cycleID, observation), observation)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		rollupRecord, err := s.get(ctx, okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(series.ID)))
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		rollupOp, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(series.ID)), revisionOf(rollupRecord), okrRollupSortKey(direction, tenure, cycleID, string(series.ID)), state)
		if err != nil {
			return okrwire.ObservationWriteResult{}, err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{observationOp, receiptOp, rollupOp}); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return okrwire.ObservationWriteResult{}, err
		}
		return result, nil
	}
	return okrwire.ObservationWriteResult{}, okrConflictf("concurrent OKR update; retry with the same idempotency key")
}

// recordEvidence persists an already authenticated mainline change or milestone and then rebuilds every series in the
// cycle. There is deliberately no HTTP or MCP evidence-write request carrying a producer-supplied attribution state:
// callers of this internal boundary are authoritative evidence sources.
func (s *okrStore) recordEvidence(ctx context.Context, direction, tenure, cycleID string, items []okrwire.Evidence) error {
	if err := s.ready(); err != nil {
		return err
	}
	if direction == "" || cycleID == "" || len(items) == 0 {
		return okrInvalidf("direction, cycle and at least one evidence item are required")
	}
	resolvedTenure, err := s.resolveTenure(ctx, direction, tenure)
	if err != nil {
		return err
	}
	tenure = resolvedTenure
	snapshot, _, err := s.cycle(ctx, direction, tenure, cycleID)
	if err != nil {
		return err
	}
	if snapshot.Cycle.ID == "" {
		return okrNotFoundf("cycle %q does not exist", cycleID)
	}

	ops := make([]modapi.RecordOperation, 0, len(items))
	for _, item := range items {
		if item.ID == "" {
			return okrInvalidf("evidence id is required")
		}
		switch item.Kind {
		case okrwire.EvidenceChange:
			if item.Change == nil {
				return okrInvalidf("change evidence %q has no change", item.ID)
			}
			change := *item.Change
			if change.ID == "" {
				change.ID = okrwire.ChangeID(item.ID)
			}
			item.Change = &change
		case okrwire.EvidenceMilestone:
		default:
			return okrInvalidf("evidence %q has invalid kind %q", item.ID, item.Kind)
		}
		key := okrEvidenceKey(direction, tenure, cycleID, string(item.ID))
		existing, err := s.get(ctx, okrEvidenceCollection, key)
		if err != nil {
			return err
		}
		op, err := okrPut(okrEvidenceCollection, key, revisionOf(existing), okrEvidenceSortKey(direction, tenure, cycleID, item), item)
		if err != nil {
			return err
		}
		ops = append(ops, op)
	}
	if err := s.commit(ctx, ops); err != nil {
		return err
	}
	return s.refreshRollups(ctx, direction, tenure, cycleID)
}

func (s *okrStore) refreshRollups(ctx context.Context, direction, tenure, cycleID string) error {
	for attempt := 0; attempt < 3; attempt++ {
		snapshot, _, err := s.cycle(ctx, direction, tenure, cycleID)
		if err != nil {
			return err
		}
		observations, err := s.loadObservations(ctx, direction, tenure, cycleID)
		if err != nil {
			return err
		}
		changes, err := s.loadChanges(ctx, direction, tenure, cycleID)
		if err != nil {
			return err
		}
		states, err := s.reconcileAll(snapshot, observations, changes, s.now().UTC())
		if err != nil {
			return err
		}
		revisions, err := s.rollupRevisions(ctx, direction, tenure, cycleID)
		if err != nil {
			return err
		}
		ops := make([]modapi.RecordOperation, 0, len(states))
		for _, state := range states {
			op, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(state.Series.ID)), revisions[state.Series.ID], okrRollupSortKey(direction, tenure, cycleID, string(state.Series.ID)), state)
			if err != nil {
				return err
			}
			ops = append(ops, op)
		}
		if err := s.commit(ctx, ops); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return okrConflictf("concurrent rollup update; retry the evidence write")
}

func (s *okrStore) seriesStates(ctx context.Context, direction, tenure, cycleID string) ([]okrwire.SeriesState, error) {
	prefix := okrRollupPrefix(direction, tenure, cycleID)
	records, err := s.scanAll(ctx, okrRollupCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return nil, err
	}
	states := make([]okrwire.SeriesState, 0, len(records))
	for i := range records {
		state, err := okrDecode[okrwire.SeriesState](&records[i])
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, nil
}

func (s *okrStore) board(ctx context.Context, query okrwire.DirectionQuery) (okrwire.Board, error) {
	if err := s.ready(); err != nil {
		return okrwire.Board{}, err
	}
	direction := string(query.DirectionID)
	if direction == "" {
		return okrwire.Board{}, okrInvalidf("direction id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(query.TenureID))
	if err != nil {
		return okrwire.Board{}, err
	}
	permissions, _, err := s.controls(ctx, direction, tenure)
	if err != nil {
		return okrwire.Board{}, err
	}
	board := okrwire.Board{
		DirectionID:      query.DirectionID,
		TenureID:         okrwire.TenureID(tenure),
		Controls:         permissions.Controls,
		ControlsRevision: permissions.Revision,
		Metrics:          []okrwire.MetricBoard{},
	}

	pointerRecord, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, tenure))
	if err != nil {
		return okrwire.Board{}, err
	}
	if pointerRecord == nil {
		return board, nil
	}
	pointer, err := okrDecode[okrActivePointer](pointerRecord)
	if err != nil {
		return okrwire.Board{}, err
	}
	snapshot, _, err := s.cycle(ctx, direction, tenure, string(pointer.CycleID))
	if err != nil {
		return okrwire.Board{}, err
	}
	if snapshot.Cycle.ID == "" {
		return board, nil
	}
	board.Cycle = &snapshot
	states, err := s.seriesStates(ctx, direction, tenure, string(snapshot.Cycle.ID))
	if err != nil {
		return okrwire.Board{}, err
	}
	bySeries := make(map[okrwire.SeriesID]okrwire.SeriesState, len(states))
	for _, state := range states {
		bySeries[state.Series.ID] = state
	}

	for _, metric := range snapshot.Metrics {
		metricBoard := okrwire.MetricBoard{Metric: metric, Series: []okrwire.SeriesState{}}
		for _, series := range snapshot.Series {
			if series.MetricID != metric.ID {
				continue
			}
			if metricBoard.PrimarySeriesID == "" || series.Role == okr.SeriesPrimary {
				metricBoard.PrimarySeriesID = series.ID
			}
			state, ok := bySeries[series.ID]
			if !ok {
				state = okrwire.SeriesState{Series: series, UpdatedAt: snapshot.UpdatedAt}
			}
			state.Series = series
			metricBoard.Series = append(metricBoard.Series, state)
			if len(board.RecentChanges) < 12 {
				remaining := 12 - len(board.RecentChanges)
				recent := state.RecentEntries
				if len(recent) > remaining {
					recent = recent[len(recent)-remaining:]
				}
				board.RecentChanges = append(board.RecentChanges, recent...)
			}
		}
		board.Metrics = append(board.Metrics, metricBoard)
	}
	return board, nil
}

func (s *okrStore) history(ctx context.Context, direction, tenure, cycleID, seriesID, cursor string, limit int) (okrwire.HistoryPage, error) {
	if err := s.ready(); err != nil {
		return okrwire.HistoryPage{}, err
	}
	if direction == "" {
		return okrwire.HistoryPage{}, okrInvalidf("direction id is required")
	}
	resolvedTenure, err := s.resolveTenure(ctx, direction, tenure)
	if err != nil {
		return okrwire.HistoryPage{}, err
	}
	tenure = resolvedTenure
	page := okrwire.HistoryPage{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		Cycles:      []okrwire.CycleHistory{},
	}

	if cycleID != "" {
		snapshot, _, err := s.cycle(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		if snapshot.Cycle.ID == "" {
			return okrwire.HistoryPage{}, okrNotFoundf("cycle %q does not exist", cycleID)
		}
		states, err := s.seriesStates(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		historyCycle := okrwire.CycleHistory{CycleSnapshot: snapshot, Series: states}
		page.Cycles = append(page.Cycles, historyCycle)

		observations, err := s.loadObservations(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		changes, err := s.loadChanges(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		page.Entries = []okrwire.AttributionEntry{}
		for _, series := range snapshot.Series {
			if seriesID != "" && string(series.ID) != seriesID {
				continue
			}
			metric, err := okrMetric(snapshot, series)
			if err != nil {
				return okrwire.HistoryPage{}, err
			}
			result, err := okr.Reconcile(metric, series, observations, changes)
			if err != nil {
				return okrwire.HistoryPage{}, mapOKRReconcileError(err)
			}
			page.Entries = append(page.Entries, result.Entries...)
		}
		evidence, err := s.loadEvidence(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		page.Evidence = evidence
		return page, nil
	}

	prefix := okrCyclePrefix(direction, tenure)
	result, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection),
		Order:      modapi.RecordScanSortDesc,
		Lower:      prefix,
		Upper:      okrPrefixEnd(prefix),
		Cursor:     cursor,
		Limit:      limit,
	})
	if err != nil {
		return okrwire.HistoryPage{}, err
	}
	for _, record := range result.Records {
		snapshot, err := okrDecode[okrwire.CycleSnapshot](&record)
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		states, err := s.seriesStates(ctx, direction, tenure, string(snapshot.Cycle.ID))
		if err != nil {
			return okrwire.HistoryPage{}, err
		}
		page.Cycles = append(page.Cycles, okrwire.CycleHistory{CycleSnapshot: snapshot, Series: states})
	}
	page.NextCursor = result.NextCursor
	page.HasMore = result.HasMore
	return page, nil
}
