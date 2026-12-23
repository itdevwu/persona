package taskworkspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"sync"

	"github.com/nwverse/persona/server/internal/modapi"
)

// memoryRecords is the small subset of the PostgreSQL record engine the OKR store relies on: point reads, ordered
// keyset scans and atomic compare-and-swap batches. Revisions are collection sequences, as in the real engine.
type memoryRecords struct {
	mu              sync.Mutex
	collections     map[string]map[string]modapi.StorageRecord
	high            map[string]modapi.RecordSequence
	failUnavailable bool
}

func newMemoryRecords() *memoryRecords {
	return &memoryRecords{
		collections: map[string]map[string]modapi.StorageRecord{},
		high:        map[string]modapi.RecordSequence{},
	}
}

func (m *memoryRecords) collection(name string) map[string]modapi.StorageRecord {
	records := m.collections[name]
	if records == nil {
		records = map[string]modapi.StorageRecord{}
		m.collections[name] = records
	}
	return records
}

func (m *memoryRecords) Get(_ context.Context, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUnavailable {
		return modapi.RecordGetResult{}, modapi.ErrRecordUnavailable
	}
	records := m.collections[string(query.Collection)]
	result := modapi.RecordGetResult{HighSeq: m.high[string(query.Collection)], Consumed: len(query.Keys)}
	for _, key := range query.Keys {
		record, ok := records[string(key)]
		lookup := modapi.RecordLookup{Key: key, Found: ok}
		if ok {
			copy := cloneStorageRecord(record)
			lookup.Record = &copy
		}
		result.Results = append(result.Results, lookup)
	}
	return result, nil
}

func (m *memoryRecords) Scan(_ context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUnavailable {
		return modapi.RecordScanResult{}, modapi.ErrRecordUnavailable
	}
	records := m.collections[string(query.Collection)]
	items := make([]modapi.StorageRecord, 0, len(records))
	for _, record := range records {
		if len(query.Lower) > 0 && bytes.Compare(record.SortKey, query.Lower) < 0 {
			continue
		}
		if len(query.Upper) > 0 && bytes.Compare(record.SortKey, query.Upper) >= 0 {
			continue
		}
		items = append(items, cloneStorageRecord(record))
	}
	switch query.Order {
	case modapi.RecordScanSortDesc:
		sort.Slice(items, func(i, j int) bool {
			if c := bytes.Compare(items[i].SortKey, items[j].SortKey); c != 0 {
				return c > 0
			}
			return items[i].Key > items[j].Key
		})
	case modapi.RecordScanSeqAsc:
		sort.Slice(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
	default:
		sort.Slice(items, func(i, j int) bool {
			if c := bytes.Compare(items[i].SortKey, items[j].SortKey); c != 0 {
				return c < 0
			}
			return items[i].Key < items[j].Key
		})
	}
	if query.Cursor != "" {
		sortKey, key, err := decodeMemoryCursor(query.Cursor)
		if err != nil {
			return modapi.RecordScanResult{}, modapi.ErrRecordCursor
		}
		filtered := items[:0]
		for _, item := range items {
			c := bytes.Compare(item.SortKey, sortKey)
			if query.Order == modapi.RecordScanSortDesc {
				if c < 0 || (c == 0 && string(item.Key) < key) {
					filtered = append(filtered, item)
				}
			} else if c > 0 || (c == 0 && string(item.Key) > key) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	limit := query.Limit
	if limit <= 0 {
		limit = modapi.RecordScanLimit
	}
	result := modapi.RecordScanResult{HighSeq: m.high[string(query.Collection)]}
	if len(items) > limit {
		result.HasMore = true
		items = items[:limit]
		last := items[len(items)-1]
		result.NextCursor = encodeMemoryCursor(last.SortKey, string(last.Key))
	}
	result.Records = items
	return result, nil
}

func (m *memoryRecords) Commit(_ context.Context, batch modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUnavailable {
		return modapi.RecordCommitResult{}, modapi.ErrRecordUnavailable
	}
	// Validate the whole batch before changing anything.
	for _, op := range batch.Ops {
		record, exists := m.collections[string(op.Collection)][string(op.Key)]
		if op.Expected == 0 && exists {
			return modapi.RecordCommitResult{}, modapi.ErrRecordConflict
		}
		if op.Expected > 0 && (!exists || modapi.RecordRevision(record.Revision) != op.Expected) {
			return modapi.RecordCommitResult{}, modapi.ErrRecordConflict
		}
	}
	result := modapi.RecordCommitResult{RequestID: batch.RequestID, State: modapi.RecordCommitCommitted}
	heads := map[string]*modapi.RecordCommitHead{}
	for _, op := range batch.Ops {
		name := string(op.Collection)
		records := m.collection(name)
		head := heads[name]
		if head == nil {
			head = &modapi.RecordCommitHead{Collection: op.Collection}
			heads[name] = head
		}
		switch op.Op {
		case modapi.RecordOpPut:
			m.high[name]++
			seq := m.high[name]
			records[string(op.Key)] = modapi.StorageRecord{
				Key: op.Key, Revision: seq, Seq: seq,
				SortKey: append([]byte(nil), op.SortKey...), Data: append([]byte(nil), op.Data...),
			}
			if head.FirstSeq == 0 {
				head.FirstSeq = seq
			}
			head.HighSeq = seq
			head.Changed++
		case modapi.RecordOpRemove:
			delete(records, string(op.Key))
			head.Changed++
		case modapi.RecordOpCheck:
		}
	}
	for _, head := range heads {
		head.HighSeq = m.high[string(head.Collection)]
		result.Heads = append(result.Heads, *head)
	}
	sort.Slice(result.Heads, func(i, j int) bool { return result.Heads[i].Collection < result.Heads[j].Collection })
	return result, nil
}

func cloneStorageRecord(record modapi.StorageRecord) modapi.StorageRecord {
	record.SortKey = append([]byte(nil), record.SortKey...)
	record.Data = append([]byte(nil), record.Data...)
	return record
}

func encodeMemoryCursor(sortKey []byte, key string) string {
	raw, _ := json.Marshal([2]string{string(sortKey), key})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeMemoryCursor(cursor string) ([]byte, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, "", err
	}
	var value [2]string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, "", err
	}
	return []byte(value[0]), value[1], nil
}
