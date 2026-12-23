package integration_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"sync/atomic"
)

type memEntry struct {
	rev int64
	raw json.RawMessage
}

type memRelayStore struct {
	assistant.Store
	mu              sync.Mutex
	entries         map[string]memEntry
	singleWrites    []string
	multiWrites     [][]string
	writeCh         chan string
	onCompareSingle func(key string, expected int64, val any) (handled bool, rev int64, saved bool, err error)
	onCompareMulti  func(expected map[string]int64, vals map[string]any) (handled bool, revs map[string]int64, saved bool, err error)
}

func newMemRelayStore() *memRelayStore {
	return &memRelayStore{entries: map[string]memEntry{}, writeCh: make(chan string, 64)}
}

func (m *memRelayStore) notifyWrite(key string) {
	select {
	case m.writeCh <- key:
	default:
	}
}

func (m *memRelayStore) putRaw(key string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[key]
	e.rev++
	e.raw = raw
	m.entries[key] = e
}

func (m *memRelayStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	e, ok := m.entries[key]
	m.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(e.raw, out)
}

func (m *memRelayStore) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[key]
	e.rev++
	e.raw = raw
	m.entries[key] = e
	m.singleWrites = append(m.singleWrites, key)
	return nil
}

func (m *memRelayStore) DeleteSetting(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
	return nil
}

func (m *memRelayStore) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]json.RawMessage{}
	for k, e := range m.entries {
		if strings.HasPrefix(k, prefix) {
			out[k] = slices.Clone(e.raw)
		}
	}
	return out, nil
}

func (m *memRelayStore) SettingsWithRevisions(_ context.Context, dest map[string]any) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	revs := make(map[string]int64, len(dest))
	for k, target := range dest {
		if e, ok := m.entries[k]; ok {
			revs[k] = e.rev
			if err := json.Unmarshal(e.raw, target); err != nil {
				return nil, err
			}
		}
	}
	return revs, nil
}

func (m *memRelayStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	m.mu.Lock()
	e, ok := m.entries[key]
	m.mu.Unlock()
	if !ok {
		return 0, false, nil
	}
	return e.rev, true, json.Unmarshal(e.raw, out)
}

func (m *memRelayStore) CompareSettingRevision(_ context.Context, key string, expected int64, value any) (int64, bool, error) {
	m.mu.Lock()
	hook := m.onCompareSingle
	m.mu.Unlock()
	if hook != nil {
		if handled, rev, saved, err := hook(key, expected, value); handled {
			return rev, saved, err
		}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[key]
	if e.rev != expected {
		return 0, false, nil
	}
	e.rev++
	e.raw = raw
	m.entries[key] = e
	m.singleWrites = append(m.singleWrites, key)
	m.notifyWrite(key)
	return e.rev, true, nil
}

func (m *memRelayStore) CompareSettingsRevisions(_ context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	m.mu.Lock()
	hook := m.onCompareMulti
	m.mu.Unlock()
	if hook != nil {
		if handled, revs, saved, err := hook(expected, values); handled {
			return revs, saved, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, want := range expected {
		if m.entries[k].rev != want {
			return nil, false, nil
		}
	}
	revs := make(map[string]int64, len(values))
	for k, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, false, err
		}
		e := m.entries[k]
		e.rev++
		e.raw = raw
		m.entries[k] = e
		revs[k] = e.rev
	}
	m.multiWrites = append(m.multiWrites, slices.Sorted(maps.Keys(values)))
	m.notifyWrite(relayKey)
	return revs, true, nil
}

func (m *memRelayStore) resetWriteLog() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.singleWrites = nil
	m.multiWrites = nil
}

func (m *memRelayStore) writeLog() (single []string, multi [][]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	single = slices.Clone(m.singleWrites)
	for _, g := range m.multiWrites {
		multi = append(multi, slices.Clone(g))
	}
	return single, multi
}

type sendCapturingHub struct {
	hub
	mu        sync.Mutex
	sent      []string
	delivered chan string
	onSend    func()
}

func (h *sendCapturingHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == "assistant.send" {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		if h.onSend != nil {
			h.onSend()
		}
		h.mu.Lock()
		h.sent = append(h.sent, p.SessionID)
		h.mu.Unlock()
		select {
		case h.delivered <- p.SessionID:
		default:
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func TestServiceSuperviseAdmitAndRowModes(t *testing.T) {
	for _, rowWrites := range []string{"", "1"} {
		name := "whole_doc_default"
		if rowWrites == "1" {
			name = "row_writes_enabled"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv(cutover, rowWrites)
			st := newMemRelayStore()
			now := time.Now().UTC()
			// Seed existing conversations so migration completes on first warm write when row writes are on.
			st.putRaw(relayKey, map[string]any{
				"queue": map[string]any{
					"conv-other": []any{map[string]any{"once_id": "o1", "from": "peer", "tool": "conversation_send", "text": "unrelated", "at": now, "queued_at": now}},
				},
			})
			svc := assistant.New(assistant.Options{
				Hub:     hub{},
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})
			t.Cleanup(svc.Close)

			// Warm up migration (in row-writes mode, first whole-state write migrates rows).
			spoke(svc, "warm")
			st.resetWriteLog()

			// QueueWake with supervise tool must use single-row write when row writes are enabled,
			// and single-document write when row writes are off.
			if _, err := svc.QueueWake(context.Background(), "conv-sup", "supervisor", "Persona", "supervise", "review", "supervise wake body", now); err != nil {
				t.Fatalf("QueueWake supervise: %v", err)
			}
			single, multi := st.writeLog()
			if rowWrites == "1" {
				if len(multi) != 0 {
					t.Fatalf("expected no whole-doc multi write for supervise without head change, got %v", multi)
				}
				if !slices.Equal(single, []string{rowPrefix + "conv-sup"}) {
					t.Fatalf("expected single-row write for conv-sup only, got %v", single)
				}
			} else {
				if !slices.Equal(single, []string{relayKey}) {
					t.Fatalf("expected whole-doc write to %s, got single=%v multi=%v", relayKey, single, multi)
				}
			}

			// Verify unrelated conv-other was never dropped or corrupted.
			st.resetWriteLog()
			if _, err := svc.QueueWake(context.Background(), "conv-sup", "supervisor", "Persona", "supervise", "review", "supervise wake body updated", now.Add(time.Second)); err != nil {
				t.Fatalf("QueueWake coalesced supervise: %v", err)
			}
			if rowWrites == "1" {
				stored, err := st.SettingsPrefix(context.Background(), rowPrefix)
				if err != nil {
					t.Fatal(err)
				}
				var otherRow row
				if err := json.Unmarshal(stored[rowPrefix+"conv-other"], &otherRow); err != nil {
					t.Fatal(err)
				}
				if texts(otherRow.Queue) != "unrelated" {
					t.Fatalf("unrelated row altered: %+v", otherRow)
				}
				var supRow row
				if err := json.Unmarshal(stored[rowPrefix+"conv-sup"], &supRow); err != nil {
					t.Fatal(err)
				}
				if len(supRow.Queue) != 1 || supRow.Queue[0].Text != "supervise wake body updated" {
					t.Fatalf("expected coalesced supervise row, got %+v", supRow.Queue)
				}
			} else {
				var doc document
				if ok, err := st.Setting(context.Background(), relayKey, &doc); err != nil || !ok {
					t.Fatalf("read whole doc: ok=%v err=%v", ok, err)
				}
				if texts(doc.Queue["conv-other"]) != "unrelated" {
					t.Fatalf("unrelated conv lost in whole doc: %+v", doc.Queue)
				}
				if len(doc.Queue["conv-sup"]) != 1 || doc.Queue["conv-sup"][0].Text != "supervise wake body updated" {
					t.Fatalf("expected coalesced supervise entry in whole doc, got %+v", doc.Queue["conv-sup"])
				}
			}
		})
	}
}

func TestServiceQueueRetirementUsesSingleRowWhenEnabled(t *testing.T) {
	for _, rowWrites := range []string{"", "1"} {
		name := "whole_doc_default"
		if rowWrites == "1" {
			name = "row_writes_enabled"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv(cutover, rowWrites)
			st := newMemRelayStore()
			now := time.Now().UTC()
			st.putRaw(relayKey, map[string]any{
				"queue": map[string]any{
					"conv-other": []any{map[string]any{"once_id": "o1", "from": "peer", "tool": "conversation_send", "text": "unrelated", "at": now, "queued_at": now}},
				},
			})
			h := &sendCapturingHub{delivered: make(chan string, 4), onSend: st.resetWriteLog}
			svc := assistant.New(assistant.Options{
				Hub:     h,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})
			t.Cleanup(svc.Close)

			spoke(svc, "warm")
			if _, err := svc.QueueWake(context.Background(), "conv-retire", "peer", "Peer", "conversation_send", "", "deliver me", now); err != nil {
				t.Fatalf("QueueWake: %v", err)
			}
			st.resetWriteLog()

			// Trigger idle drain of conv-retire on machine "server".
			svc.SessionsChanged(context.Background(), assistant.DeviceSessions{
				MachineID: "server",
				Sessions: []proto.Session{
					{SessionID: "conv-retire", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				},
			})
			select {
			case got := <-h.delivered:
				if got != "conv-retire" {
					t.Fatalf("delivered to %q, want conv-retire", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for conv-retire delivery")
			}

			// Wait for retirement save to settle after delivery.
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			for {
				if rowWrites == "1" {
					var r row
					if ok, _ := st.Setting(context.Background(), rowPrefix+"conv-retire", &r); ok && len(r.Queue) == 0 {
						break
					}
				} else {
					var doc document
					if ok, _ := st.Setting(context.Background(), relayKey, &doc); ok && len(doc.Queue["conv-retire"]) == 0 {
						break
					}
				}
				select {
				case <-st.writeCh:
				case <-timer.C:
					t.Fatal("timed out waiting for retirement persistence")
				}
			}

			single, multi := st.writeLog()
			if rowWrites == "1" {
				if len(multi) != 0 {
					t.Fatalf("expected retirement to avoid whole-doc multi writes, got %v", multi)
				}
				var relayWrites []string
				for _, k := range single {
					if strings.HasPrefix(k, relayKey) {
						relayWrites = append(relayWrites, k)
					}
				}
				if len(relayWrites) == 0 {
					t.Fatalf("expected single-row relay write for conv-retire retirement, got single=%v", single)
				}
				for _, k := range relayWrites {
					if k != rowPrefix+"conv-retire" {
						t.Fatalf("retirement touched unexpected relay key %q (relayWrites=%v)", k, relayWrites)
					}
				}
				var r row
				if ok, err := st.Setting(context.Background(), rowPrefix+"conv-retire", &r); err != nil || !ok || len(r.Queue) != 0 {
					t.Fatalf("expected conv-retire retired cleanly, ok=%v err=%v queue=%+v", ok, err, r.Queue)
				}
			} else {
				var doc document
				if ok, err := st.Setting(context.Background(), relayKey, &doc); err != nil || !ok || len(doc.Queue["conv-retire"]) != 0 {
					t.Fatalf("expected conv-retire retired in whole doc, ok=%v err=%v queue=%+v", ok, err, doc.Queue["conv-retire"])
				}
				if texts(doc.Queue["conv-other"]) != "unrelated" {
					t.Fatalf("unrelated conv lost after retirement: %+v", doc.Queue)
				}
			}
		})
	}
}

type memLaterRelayStore struct {
	*memRelayStore
	lmu         sync.Mutex
	nextID      int64
	laterRows   map[int64]db.RelayLaterRow
	laterSends  map[string]db.RelayLaterSendRow
	importCalls atomic.Int64
	settleCalls atomic.Int64
}

func newMemLaterRelayStore() *memLaterRelayStore {
	return &memLaterRelayStore{
		memRelayStore: newMemRelayStore(),
		laterRows:     map[int64]db.RelayLaterRow{},
		laterSends:    map[string]db.RelayLaterSendRow{},
	}
}

func (s *memLaterRelayStore) LoadRelayLater(context.Context) ([]db.RelayLaterRow, []db.RelayLaterSendRow, error) {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	items := make([]db.RelayLaterRow, 0, len(s.laterRows))
	for _, r := range s.laterRows {
		items = append(items, r)
	}
	sends := make([]db.RelayLaterSendRow, 0, len(s.laterSends))
	for _, r := range s.laterSends {
		sends = append(sends, r)
	}
	return items, sends, nil
}

func (s *memLaterRelayStore) AppendRelayLater(_ context.Context, row db.RelayLaterRow, evictIDs []int64) (int64, error) {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	for _, id := range evictIDs {
		delete(s.laterRows, id)
	}
	s.nextID++
	row.ID = s.nextID
	row.Payload = slices.Clone(row.Payload)
	s.laterRows[row.ID] = row
	return row.ID, nil
}

func (s *memLaterRelayStore) PutRelayLaterSend(_ context.Context, row db.RelayLaterSendRow) error {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	row.Payload = slices.Clone(row.Payload)
	s.laterSends[row.CarryKey] = row
	return nil
}

func (s *memLaterRelayStore) SettleRelayLater(_ context.Context, conv string, deleteItemIDs []int64, dropCarryKey string) error {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	for _, id := range deleteItemIDs {
		if cur, ok := s.laterRows[id]; ok && cur.ConversationID == conv {
			delete(s.laterRows, id)
		}
	}
	if dropCarryKey != "" {
		delete(s.laterSends, dropCarryKey)
	}
	s.settleCalls.Add(1)
	return nil
}

func (s *memLaterRelayStore) UpdateRelayLaterItems(_ context.Context, updates []db.RelayLaterRow) error {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	for _, u := range updates {
		if _, ok := s.laterRows[u.ID]; ok {
			u.Payload = slices.Clone(u.Payload)
			s.laterRows[u.ID] = u
		}
	}
	return nil
}

func (s *memLaterRelayStore) DeleteRelayLaterItems(_ context.Context, deleteItemIDs []int64, dropCarryKeys []string) error {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	for _, id := range deleteItemIDs {
		delete(s.laterRows, id)
	}
	for _, k := range dropCarryKeys {
		delete(s.laterSends, k)
	}
	return nil
}

func (s *memLaterRelayStore) ImportLegacyRelayLater(_ context.Context, items []db.RelayLaterRow, sends []db.RelayLaterSendRow) ([]db.RelayLaterRow, error) {
	s.importCalls.Add(1)
	s.lmu.Lock()
	defer s.lmu.Unlock()
	out := make([]db.RelayLaterRow, 0, len(items))
	for _, r := range items {
		s.nextID++
		r.ID = s.nextID
		r.Payload = slices.Clone(r.Payload)
		s.laterRows[r.ID] = r
		out = append(out, r)
	}
	for _, r := range sends {
		r.Payload = slices.Clone(r.Payload)
		s.laterSends[r.CarryKey] = r
	}
	return out, nil
}

var _ keptwatch.LaterStore = (*memLaterRelayStore)(nil)

type sessionListingHub struct {
	hub
	mu        sync.Mutex
	sessions  []proto.Session
	sentTexts map[string][]string
	delivered chan string
}

func (h *sessionListingHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		for _, sess := range h.sessions {
			if sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistantwire.DeviceAssistantSend:
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		if h.sentTexts == nil {
			h.sentTexts = map[string][]string{}
		}
		h.sentTexts[in.SessionID] = append(h.sentTexts[in.SessionID], in.Text)
		h.mu.Unlock()
		if h.delivered != nil {
			select {
			case h.delivered <- in.SessionID:
			default:
			}
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func TestServiceSuperviseHeadWithDedicatedLaterStoreAndKeptNotes(t *testing.T) {
	for _, injectConflict := range []bool{false, true} {
		name := "cas_success"
		if injectConflict {
			name = "cas_conflict_retry"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv(cutover, "1")
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			st := newMemLaterRelayStore()

			// Seed dedicated LaterStore tables so live Later and LaterSends are non-empty.
			laterPayload, _ := json.Marshal(map[string]any{
				"from":       "peer-a",
				"from_title": "Peer A",
				"tool":       "conversation_send",
				"text":       "live quiet message from dedicated table",
				"at":         now.Add(-time.Minute),
				"queued_at":  now.Add(-time.Minute),
				"no_wake":    true,
			})
			if _, err := st.AppendRelayLater(ctx, db.RelayLaterRow{
				ConversationID: "conv-quiet",
				Tool:           "conversation_send",
				QueuedAt:       now.Add(-time.Minute),
				Payload:        laterPayload,
			}, nil); err != nil {
				t.Fatal(err)
			}
			reservedKey := keptwatch.CarryKey("conv-quiet", keptwatch.OwnerOnce("cm-reserved"))
			sendPayload, _ := json.Marshal(map[string]any{
				"at":   now.Add(-time.Minute),
				"text": "reserved carry context from dedicated table",
			})
			if err := st.PutRelayLaterSend(ctx, db.RelayLaterSendRow{
				CarryKey:       reservedKey,
				ConversationID: "conv-quiet",
				OwnerScoped:    true,
				ReservedAt:     now.Add(-time.Minute),
				ExpiresAt:      now.Add(time.Hour),
				Payload:        sendPayload,
			}); err != nil {
				t.Fatal(err)
			}

			// Seed settings['assistant.relay'] with supervise_pending and kept_notes (no legacy later).
			noteOrig := keptwatch.NewNote(keptwatch.Expired, "conv-other", "conv-sender", "Sender", now.Add(-2*time.Minute), time.Time{}, "", "original kept note")
			noteRemote := keptwatch.NewNote(keptwatch.Overflow, "conv-other", "conv-sender2", "Sender2", now.Add(-time.Minute), time.Time{}, "", "remote kept note")
			st.putRaw(relayKey, map[string]any{
				"queue": map[string]any{
					"conv-other": []any{map[string]any{"once_id": "o1", "from": "peer", "tool": "conversation_send", "text": "unrelated", "at": now, "queued_at": now}},
				},
				"supervise_pending": map[string]any{
					"t1|review": map[string]any{"Todo": "t1", "Kind": "review", "Key": "k1"},
					"t2|review": map[string]any{"Todo": "t2", "Kind": "review", "Key": "k2"},
				},
				"kept_notes": []keptwatch.Note{noteOrig},
			})

			sh := &sessionListingHub{
				sessions: []proto.Session{
					{SessionID: "conv-quiet", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Quiet Conv"},
				},
				delivered: make(chan string, 4),
			}
			svc := assistant.New(assistant.Options{
				Hub:     sh,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})
			t.Cleanup(svc.Close)

			// Warm up migration to per-conversation rows.
			spoke(svc, "warm")
			if st.importCalls.Load() != 0 {
				t.Fatalf("unexpected legacy import during warmup: %d", st.importCalls.Load())
			}

			if injectConflict {
				var fired atomic.Bool
				st.onCompareMulti = func(expected map[string]int64, vals map[string]any) (bool, map[string]int64, bool, error) {
					if fired.CompareAndSwap(false, true) {
						// Concurrent remote node updates assistant.relay head with a new pending signal and kept note.
						st.mu.Lock()
						var head map[string]any
						_ = json.Unmarshal(st.entries[relayKey].raw, &head)
						sp, _ := head["supervise_pending"].(map[string]any)
						if sp == nil {
							sp = map[string]any{}
						}
						sp["t3|review"] = map[string]any{"Todo": "t3", "Kind": "review", "Key": "k3"}
						head["supervise_pending"] = sp
						var existingNotes []keptwatch.Note
						if rawNotes, err := json.Marshal(head["kept_notes"]); err == nil {
							_ = json.Unmarshal(rawNotes, &existingNotes)
						}
						head["kept_notes"] = append(existingNotes, noteRemote)
						updated, _ := json.Marshal(head)
						e := st.entries[relayKey]
						e.rev++
						e.raw = updated
						st.entries[relayKey] = e
						st.mu.Unlock()
						return true, nil, false, nil
					}
					return false, nil, false, nil
				}
			}

			st.resetWriteLog()
			sig1, _ := json.Marshal([]map[string]any{{"Todo": "t1", "Kind": "review", "Key": "k1"}})
			if _, err := svc.QueueWake(ctx, "conv-sup", "supervisor", "Persona", "supervise", "review", "digest ack t1", now, string(sig1)); err != nil {
				t.Fatalf("QueueWake supervise ack t1: %v", err)
			}

			_, multi := st.writeLog()
			if len(multi) != 1 || !slices.Equal(multi[0], []string{relayKey, rowPrefix + "conv-sup"}) {
				t.Fatalf("expected atomic 2-row write for head + conv-sup, got multi=%v", multi)
			}

			// Trigger a second supervise head write acking t2 so any in-memory wipe of live.KeptNotes
			// from the first write would be persisted to head JSON here.
			sig2, _ := json.Marshal([]map[string]any{{"Todo": "t2", "Kind": "review", "Key": "k2"}})
			if _, err := svc.QueueWake(ctx, "conv-sup", "supervisor", "Persona", "supervise", "review", "digest ack t2", now.Add(time.Second), string(sig2)); err != nil {
				t.Fatalf("QueueWake supervise ack t2: %v", err)
			}

			// Verify persisted head JSON has zero later/later_sends and intact kept_notes & supervise_pending.
			st.mu.Lock()
			headRaw := slices.Clone(st.entries[relayKey].raw)
			st.mu.Unlock()
			var top map[string]json.RawMessage
			if err := json.Unmarshal(headRaw, &top); err != nil {
				t.Fatalf("unmarshal head JSON: %v", err)
			}
			if _, hasLater := top["later"]; hasLater {
				t.Fatalf("assistant.relay head leaked legacy later key: %s", string(headRaw))
			}
			if _, hasLaterSends := top["later_sends"]; hasLaterSends {
				t.Fatalf("assistant.relay head leaked legacy later_sends key: %s", string(headRaw))
			}
			var headState struct {
				SupervisePending map[string]json.RawMessage `json:"supervise_pending"`
				KeptNotes        []keptwatch.Note           `json:"kept_notes"`
			}
			if err := json.Unmarshal(headRaw, &headState); err != nil {
				t.Fatalf("unmarshal headState: %v", err)
			}
			if _, stillT1 := headState.SupervisePending["t1|review"]; stillT1 {
				t.Fatalf("t1|review should be acknowledged: %s", string(headRaw))
			}
			if _, stillT2 := headState.SupervisePending["t2|review"]; stillT2 {
				t.Fatalf("t2|review should be acknowledged: %s", string(headRaw))
			}
			wantNotes := 1
			if injectConflict {
				wantNotes = 2
				if _, keptT3 := headState.SupervisePending["t3|review"]; !keptT3 {
					t.Fatalf("remote t3|review lost on conflict retry: %s", string(headRaw))
				}
			}
			if len(headState.KeptNotes) != wantNotes {
				t.Fatalf("head kept_notes count = %d, want %d (raw=%s)", len(headState.KeptNotes), wantNotes, string(headRaw))
			}
			notesJSON, _ := json.Marshal(headState.KeptNotes)
			if !strings.Contains(string(notesJSON), "original kept note") {
				t.Fatalf("original kept note lost: %s", string(notesJSON))
			}
			if injectConflict && !strings.Contains(string(notesJSON), "remote kept note") {
				t.Fatalf("remote kept note lost on conflict retry: %s", string(notesJSON))
			}

			// Verify live in-memory LaterSends reservation is preserved (ConversationSent only settles when present in b.st.LaterSends).
			svc.ConversationSent(ctx, assistant.ConversationSent{
				MachineID:   "server",
				SessionID:   "conv-quiet",
				ClientMsgID: "cm-reserved",
				Outcome:     assistantwire.ConversationDelivered,
			})
			if st.settleCalls.Load() == 0 {
				t.Fatalf("live LaterSends was clobbered in memory; ConversationSent did not settle %s", reservedKey)
			}
			st.lmu.Lock()
			_, stillReserved := st.laterSends[reservedKey]
			st.lmu.Unlock()
			if stillReserved {
				t.Fatalf("expected %s settled from LaterStore after ConversationSent", reservedKey)
			}

			// Verify live in-memory Later queue is preserved (queued delivery into conv-quiet carries the live quiet message).
			if _, err := svc.QueueWake(ctx, "conv-quiet", "peer-b", "Peer B", "conversation_send", "", "wake triggering carry", now.Add(2*time.Second)); err != nil {
				t.Fatalf("QueueWake conv-quiet: %v", err)
			}
			svc.SessionsChanged(ctx, assistant.DeviceSessions{
				MachineID: "server",
				Sessions: []proto.Session{
					{SessionID: "conv-quiet", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Quiet Conv"},
				},
			})
			select {
			case got := <-sh.delivered:
				if got != "conv-quiet" {
					t.Fatalf("delivered to %q, want conv-quiet", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for conv-quiet delivery")
			}
			sh.mu.Lock()
			sentList := slices.Clone(sh.sentTexts["conv-quiet"])
			sh.mu.Unlock()
			if len(sentList) == 0 || !strings.Contains(sentList[0], "live quiet message from dedicated table") {
				t.Fatalf("live Later was clobbered in memory; delivered text = %q", sentList)
			}

			// Verify reloading into a fresh Service never triggers legacy Later import.
			svc2 := assistant.New(assistant.Options{
				Hub:     hub{},
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})
			t.Cleanup(svc2.Close)
			spoke(svc2, "reload-check")
			if st.importCalls.Load() != 0 {
				t.Fatalf("reloading head re-triggered legacy import: %d", st.importCalls.Load())
			}
		})
	}
}
