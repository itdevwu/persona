package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestEventQueueConsecutiveSnapshots(t *testing.T) {
	const first = `{"sessions":[{"session_id":"a","status":"working","title":"old"}]}`
	const last = `{"sessions":[{"session_id":"a","status":"working","title":"new","rev":3}]}`
	q := &machineEventQueue{maxDepth: 1, maxBytes: len(last)}
	q.enqueue(nil, "sessions.changed", []byte(first))
	raw := []byte(last)
	for range 100 {
		if !q.enqueue(nil, "sessions.changed", raw) {
			t.Fatal("snapshot replacement requested handoff")
		}
	}
	clear(raw)
	if len(q.items) != 1 || string(q.items[0].params) != last || q.load.bytes != len(last) || q.coalesced != 100 || q.dropped.Load() != 0 {
		t.Fatalf("pending=%+v bytes=%d coalesced=%d", q.items, q.load.bytes, q.coalesced)
	}
	ev, _ := q.popLocked()
	if ev.barrierSeq != 1 || ev.seq != 101 || q.doneUpToLocked(1) {
		t.Fatal("replacement lost the earliest flush barrier")
	}

	for _, next := range []string{
		`{"sessions":[{"session_id":"a","status":"done"}]}`,
		`{"sessions":[{"session_id":"a","status":"working","queued":["yes"]}]}`,
		`{"sessions":[{"session_id":"b","status":"working"}]}`,
		`{"sessions":[{"session_id":"a","status":"working"}],"incomplete":true}`,
		`{"sessions":null}`,
	} {
		q := &machineEventQueue{}
		for _, body := range []string{first, next, last} {
			q.enqueue(nil, "sessions.changed", []byte(body))
		}
		if len(q.items) != 3 {
			t.Fatalf("merged across %s", next)
		}
	}
	for _, event := range []string{"state.put", "session.items", "session.turn", "sessions.revs", nodeproto.EventSessionsPatch, proto.EventLiveRate, "interaction.cancel"} {
		q := &machineEventQueue{}
		q.enqueue(nil, "sessions.changed", []byte(first))
		q.enqueue(nil, event, []byte(`{}`))
		q.enqueue(nil, "sessions.changed", []byte(last))
		if q.coalesced != 0 || q.load.bytes != len(first)+len(last)+2 {
			t.Fatalf("merged across %s", event)
		}
	}
	// Health and usage have lanes of their own and no order with the session lane.
	for _, event := range []string{"usage", "metrics"} {
		q := &machineEventQueue{}
		q.enqueue(nil, "sessions.changed", []byte(first))
		q.enqueue(nil, event, []byte(`{}`))
		q.enqueue(nil, "sessions.changed", []byte(last))
		if len(q.items) != 1 || q.coalesced != 1 || q.items[0].barrierSeq != 1 || q.doneUpToLocked(1) {
			t.Fatalf("%s kept two snapshots apart: %+v", event, q.items)
		}
	}
	q = &machineEventQueue{}
	peer := new(rpc.Peer)
	q.enqueueWithEpoch(peer, 1, "sessions.changed", []byte(first))
	q.enqueueWithEpoch(peer, 2, "sessions.changed", []byte(first))
	q.enqueueWithEpoch(new(rpc.Peer), 2, "sessions.changed", []byte(last))
	if len(q.items) != 3 {
		t.Fatal("merged across peers or epochs")
	}
	for event, payload := range map[string]string{
		proto.EventEnginesChanged: `{"engines":[{"id":"test"}]}`,
		"claude.plugin":           `{"state":"installed"}`,
	} {
		q := &machineEventQueue{}
		q.enqueue(nil, event, []byte(payload))
		q.enqueue(nil, event, []byte(payload))
		q.enqueue(nil, event, []byte(`{}`))
		if len(q.items) != 2 || q.coalesced != 1 {
			t.Fatalf("%s must only replace with a valid snapshot", event)
		}
	}
}

func TestEventQueueBytePressureResync(t *testing.T) {
	for _, patch := range []bool{false, true} {
		t.Run(fmt.Sprint(patch), func(t *testing.T) {
			m, sent, notes := patchedMachine(t)
			m.info.Capabilities = []string{nodeproto.SessionListPatch}
			m.onEvent("sessions.changed", []byte(`{"sessions":[{"session_id":"a"}]}`))
			q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
			full := []byte(`{"sessions":[{"session_id":"a","title":"new"}]}`)
			q.maxBytes = len(full)
			q.enqueue(m.peer, "sessions.changed", full)
			q.enqueue(nil, "metrics", []byte(`{}`))
			q.enqueue(nil, "usage", []byte(`{}`))
			if q.load.bytes != q.maxBytes || q.usageLoad.bytes != 2 || !q.hasMetrics || q.dropped.Load() != 0 {
				t.Fatal("a full session lane must leave health and usage their own room")
			}
			if !q.enqueue(nil, "interaction.cancel", []byte(`{}`)) || q.load.bytes != 2 || q.dropped.Load() != 1 || !q.items[0].resync || q.items[0].params != nil {
				t.Fatalf("expected recovery marker, queued=%+v bytes=%d", q.items, q.load.bytes)
			}
			if patch {
				q.enqueue(nil, nodeproto.EventSessionsPatch, []byte(`{"base":0,"rows":{}}`))
			}
			q.drain()
			notes.resyncs(t, 1)
			if len(*sent) != 2 || (*sent)[1].event != "interaction.cancel" || q.load != (laneLoad{}) {
				t.Fatalf("unexpected events after eviction: %+v", *sent)
			}
			m.onEvent("sessions.changed", full)
			m.onEvent(nodeproto.EventSessionsPatch, []byte(`{"base":0,"rows":{}}`))
			if len(*sent) != 4 || !bytes.Equal((*sent)[3].params, full) {
				t.Fatal("patch did not use the recovered baseline")
			}
		})
	}
}

func TestEventQueuePressureWithOnlyControlBacklog(t *testing.T) {
	m, _, notes := patchedMachine(t)
	q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
	full := []byte(`{"sessions":[]}`)
	q.maxBytes = len(full)
	q.enqueue(nil, "interaction.cancel", []byte(`{}`))
	if q.enqueue(m.peer, "sessions.changed", full) || q.load.bytes != 2 {
		t.Fatal("legacy peer must wait without evicting control traffic")
	}
	m.info.Capabilities = []string{nodeproto.SessionListPatch}
	if !q.enqueue(m.peer, "sessions.changed", full) || q.load.bytes != 2 || !q.items[1].resync {
		t.Fatal("incoming list needs a payload-free recovery marker")
	}
	if q.enqueue(m.peer, "sessions.changed", full); len(q.items) != 2 {
		t.Fatal("recovery markers of one connection must share a slot")
	}
	q.drain()
	notes.resyncs(t, 1)
	if m.canResyncSessionList(m.peer) {
		t.Fatal("the reply to a pending resync must be protected")
	}
}

func TestEventQueueReleasesBurstStorage(t *testing.T) {
	for _, event := range []string{"usage", "session.items"} {
		q := &machineEventQueue{handle: func(*rpc.Peer, string, json.RawMessage) {}}
		lane, load := &q.items, &q.load
		if event == "usage" {
			lane, load = &q.usageItems, &q.usageLoad
		}
		for range 256 {
			q.enqueue(new(rpc.Peer), event, []byte(`{"x":1}`))
		}
		burst := *lane
		for len(*lane) > 16 {
			ev, _ := q.popLocked()
			q.dispatch(ev)
		}
		if cap(*lane) >= cap(burst) || load.bytes != 16*7 {
			t.Fatalf("%s retained capacity=%d bytes=%d", event, cap(*lane), load.bytes)
		}
		tail := *lane
		q.drain()
		if *lane != nil || load.bytes != 0 {
			t.Fatalf("%s retained storage on drain", event)
		}
		for _, slot := range slices.Concat(burst, tail) {
			if !reflect.ValueOf(slot).IsZero() {
				t.Fatalf("%s left a reference in a consumed slot", event)
			}
		}
	}
}

func TestEventQueueExpiredDrainReleasesReferences(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		q := &machineEventQueue{drainWait: time.Second, handle: func(*rpc.Peer, string, json.RawMessage) { <-gate }}
		for _, event := range []string{"metrics", "usage", "session.items"} {
			q.enqueue(new(rpc.Peer), event, []byte(`{}`))
		}
		go q.drain()
		synctest.Wait()
		<-time.After(2 * time.Second)
		close(gate)
		synctest.Wait()
		if q.flush(t.Context()) || !q.emptyLocked() || q.load != (laneLoad{}) || q.usageLoad != (laneLoad{}) || q.items != nil || q.usageItems != nil || q.dropped.Load() != 2 {
			t.Fatal("expired drain retained payloads or claimed completion")
		}
	})
}

func TestEventQueueConcurrentControlPressure(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "1")
	const producers, count = 4, 128
	got := make([][]string, producers)
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Logf: func(string, ...any) {},
		OnEvent: func(_ string, event string, raw json.RawMessage) bool {
			var id, n int
			if _, err := fmt.Sscanf(string(raw), "[%d,%d]", &id, &n); err != nil {
				t.Error(err)
				return true
			}
			got[id] = append(got[id], fmt.Sprintf("%s/%d", event, n))
			return true
		}})
	m := newMachine(d, MachineConfig{ID: "test"})
	m.ctx, m.stop = context.WithCancel(t.Context())
	defer m.stop()
	q := m.ensureEventQueue()
	q.mu.Lock()
	q.maxBytes, q.maxDepth, q.stallWait = 6, 2, time.Minute
	q.mu.Unlock()
	events := []string{"interaction.cancel", "session.turn", "session.items", "terminal.end"}
	var wg sync.WaitGroup
	for id := range producers {
		wg.Go(func() {
			for n := range count {
				m.dispatchPeerEvent(nil, events[n%len(events)], json.RawMessage(fmt.Sprintf("[%d,%d]", id, n)))
			}
		})
	}
	wg.Wait()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !q.flush(ctx) {
		t.Fatal("control backlog did not flush")
	}
	m.stop()
	if !q.waitDone(time.Second) || q.dropped.Load() != 0 || q.pressure == 0 || q.load != (laneLoad{}) {
		t.Fatal("expected lossless waiting and empty queue")
	}
	for id, stream := range got {
		if len(stream) != count {
			t.Fatalf("producer %d delivered %d", id, len(stream))
		}
		for n, entry := range stream {
			if entry != fmt.Sprintf("%s/%d", events[n%len(events)], n) {
				t.Fatalf("producer %d at %d: %s", id, n, entry)
			}
		}
	}
}
