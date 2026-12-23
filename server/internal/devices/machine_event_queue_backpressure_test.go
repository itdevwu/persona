package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// stalledMachine is a machine whose worker is held in its first event until release. got is every later event the
// worker handled, in order.
type stalledMachine struct {
	*Machine
	queue   *machineEventQueue
	release func()
	mu      sync.Mutex
	got     []string
}

func newStalledMachine(t *testing.T) *stalledMachine {
	t.Helper()
	t.Setenv(EnvAsyncEventQueue, "1")
	entered, gate := make(chan struct{}), make(chan struct{})
	s := &stalledMachine{release: sync.OnceFunc(func() { close(gate) })}
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Logf: func(string, ...any) {},
		OnEvent: func(_, event string, params json.RawMessage) bool {
			if event == "slow.gate" {
				close(entered)
				<-gate
				return true
			}
			s.mu.Lock()
			s.got = append(s.got, fmt.Sprintf("%s/%d", event, len(params)))
			s.mu.Unlock()
			return true
		}})
	s.Machine = newMachine(d, MachineConfig{ID: "stalled", Kind: "ssh"})
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.queue = s.ensureEventQueue()
	t.Cleanup(func() {
		s.release()
		s.stop()
		if !s.queue.waitDone(10 * time.Second) {
			t.Error("event queue worker did not exit")
		}
	})
	s.dispatchPeerEvent(nil, "slow.gate", json.RawMessage(`{}`))
	<-entered
	return s
}

func (s *stalledMachine) handled() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

func (s *stalledMachine) flushed(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if !s.queue.flush(ctx) {
		t.Fatal("event queue did not flush")
	}
}

// attach connects a node over real framed lanes and makes it the machine's current connection.
func (s *stalledMachine) attach(t *testing.T) (hub, node *rpc.Peer) {
	t.Helper()
	hubConn, nodeConn := net.Pipe()
	hub, node = rpc.New("hub", hubConn), rpc.New("node", nodeConn)
	for _, p := range []*rpc.Peer{hub, node} {
		p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	}
	hub.OnEvent = func(event string, params json.RawMessage) { s.dispatchPeerEvent(hub, event, params) }
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	var served sync.WaitGroup
	served.Go(func() { _ = hub.Serve(ctx, hubConn) })
	served.Go(func() { _ = node.Serve(ctx, nodeConn) })
	t.Cleanup(func() {
		cancel()
		hub.Close(context.Canceled)
		node.Close(context.Canceled)
		_ = hubConn.Close()
		_ = nodeConn.Close()
		served.Wait()
	})
	if err := hub.UpgradeLanes(ctx); err != nil || !hub.Framed() {
		t.Fatalf("framed lanes: %v", err)
	}
	s.Machine.mu.Lock()
	s.peer = hub
	s.info.Capabilities = []string{nodeproto.SessionListPatch}
	s.listBase.attached()
	s.Machine.mu.Unlock()
	return hub, node
}

func notifyNode(t *testing.T, node *rpc.Peer, event string, params string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := node.NotifyContext(ctx, event, json.RawMessage(params)); err != nil {
		t.Fatalf("notify %s: %v", event, err)
	}
}

func pingHub(t *testing.T, node *rpc.Peer) {
	t.Helper()
	// Generous for a loaded machine decoding large frames: a held reader loses its connection or never answers.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := node.Call(ctx, "ping", struct{}{}, nil); err != nil {
		t.Fatalf("the read loop is held: %v", err)
	}
}

// A stalled worker, a full session lane, floods of telemetry and lists and a frame larger than the whole queue leave
// the connection answering, and every control event arrives in order afterwards.
func TestFramedReaderAnswersWhileTheQueueIsFull(t *testing.T) {
	s := newStalledMachine(t)
	hub, node := s.attach(t)
	control := `{"x":"` + strings.Repeat("c", 1<<20) + `"}`
	for range defaultEventQueueMaxBytes / len(control) {
		notifyNode(t, node, "session.items", control)
	}
	huge := `{"x":"` + strings.Repeat("h", 17<<20) + `"}`
	notifyNode(t, node, "session.turn", huge)
	pingHub(t, node)
	reading := `{"x":"` + strings.Repeat("r", 512<<10) + `"}`
	for i := range 16 {
		notifyNode(t, node, "sessions.revs", reading)
		notifyNode(t, node, proto.EventLiveRate, reading)
		notifyNode(t, node, "sessions.changed", fmt.Sprintf(`{"sessions":[{"session_id":"%d","title":%q}]}`, i, strings.Repeat("t", 1<<20)))
		notifyNode(t, node, "metrics", `{}`)
	}
	notifyNode(t, node, "usage", `{}`)
	pingHub(t, node)

	s.queue.mu.Lock()
	load, usage, metrics := s.queue.load, len(s.queue.usageItems), s.queue.hasMetrics
	s.queue.mu.Unlock()
	if load.bytes > defaultEventQueueMaxBytes || !load.oversized || usage != 1 || !metrics {
		t.Fatalf("load=%+v usage=%d metrics=%t", load, usage, metrics)
	}
	s.release()
	s.flushed(t)
	var want, got []string
	for range defaultEventQueueMaxBytes / len(control) {
		want = append(want, fmt.Sprintf("session.items/%d", len(control)))
	}
	want = append(want, fmt.Sprintf("session.turn/%d", len(huge)))
	for _, e := range s.handled() {
		if strings.HasPrefix(e, "session.") {
			got = append(got, e)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("control events = %v, want %v", got, want)
	}
	if hub.Err() != nil {
		t.Fatalf("connection ended: %v", hub.Err())
	}
}

// A reader waiting for room lets go as soon as its connection ends, and the events that connection left do not take
// the next one's room.
func TestReaderWaitEndsWithItsConnection(t *testing.T) {
	s := newStalledMachine(t)
	s.queue.maxBytes, s.queue.stallWait = 64, time.Hour
	old, oldNode := s.attach(t)
	control := `{"x":"` + strings.Repeat("c", 40) + `"}`
	notifyNode(t, oldNode, "session.items", control)
	notifyNode(t, oldNode, "session.items", control)
	waitPressure(t, s.queue, 1)

	next, nextNode := s.attach(t)
	old.Close(errors.New("cut"))
	notifyNode(t, nextNode, "session.turn", control)
	pingHub(t, nextNode)
	if next.Err() != nil {
		t.Fatalf("new connection ended: %v", next.Err())
	}
	s.release()
	s.flushed(t)
	if got, want := s.handled(), []string{fmt.Sprintf("session.turn/%d", len(control))}; !slices.Equal(got, want) {
		t.Fatalf("handled %v, want %v", got, want)
	}
}

// A worker that stays stalled costs the connection, never an event dropped in silence.
func TestReaderWaitIsBounded(t *testing.T) {
	s := newStalledMachine(t)
	s.queue.maxDepth, s.queue.stallWait = 1, 50*time.Millisecond
	hub, node := s.attach(t)
	notifyNode(t, node, "session.items", `{}`)
	notifyNode(t, node, "interaction.cancel", `{}`)
	select {
	case <-hub.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the reader still waits")
	}
	if !errors.Is(hub.Err(), errEventQueueStalled) || s.queue.dropped.Load() != 1 {
		t.Fatalf("err=%v dropped=%d", hub.Err(), s.queue.dropped.Load())
	}
}

func waitPressure(t *testing.T, q *machineEventQueue, want uint64) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		q.mu.Lock()
		got := q.pressure
		q.mu.Unlock()
		if got >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pressure=%d, want %d", got, want)
		}
		time.Sleep(time.Millisecond) // sleep-ok: bounded 1ms poll for the reader to start waiting; the loop enforces a 10s deadline
	}
}

// A replaced connection's marker neither asks nor touches the list its successor sent.
func TestResyncMarkerOfAReplacedConnection(t *testing.T) {
	m, sent, notes := patchedMachine(t)
	m.info.Capabilities = []string{nodeproto.SessionListPatch}
	q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
	full := []byte(`{"sessions":[{"session_id":"a"}]}`)
	q.maxBytes = len(full)
	q.enqueue(m.peer, "sessions.changed", full)
	q.enqueue(m.peer, "interaction.cancel", []byte(`{}`))
	if len(q.items) != 2 || !q.items[0].resync || q.items[0].peer != m.peer {
		t.Fatalf("want a marker of its connection first: %+v", q.items)
	}
	m.mu.Lock()
	m.peer = rpc.New("next", notes)
	m.listBase.attached()
	m.mu.Unlock()
	m.onEvent("sessions.changed", full)
	*sent = nil
	q.drain()
	m.onEvent(nodeproto.EventSessionsPatch, []byte(`{"base":0,"rows":{}}`))
	waitNotesStopped(t, m)
	notes.resyncs(t, 0)
	if n := len(*sent); n != 2 || string((*sent)[1].params) != string(full) {
		t.Fatalf("the successor's list was lost: %+v", *sent)
	}
}

// With a later whole list queued, the marker only keeps patches off the old list.
func TestResyncMarkerBeforeAQueuedList(t *testing.T) {
	m, sent, notes := patchedMachine(t)
	m.info.Capabilities = []string{nodeproto.SessionListPatch}
	m.onEvent("sessions.changed", []byte(`{"sessions":[{"session_id":"a"}]}`))
	*sent = nil
	q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
	full := []byte(`{"sessions":[{"session_id":"b"}]}`)
	q.maxBytes = 2 * len(full)
	q.enqueue(m.peer, "sessions.changed", []byte(`{"sessions":[{"session_id":"a","title":"1"}]}`))
	q.enqueue(m.peer, nodeproto.EventSessionsPatch, []byte(`{"base":0}`))
	q.enqueue(m.peer, "sessions.changed", full)
	if len(q.items) != 3 || !q.items[0].resync || !q.items[2].whole {
		t.Fatalf("queued %+v", q.items)
	}
	q.drain()
	waitNotesStopped(t, m)
	notes.resyncs(t, 0)
	if len(*sent) != 1 || string((*sent)[0].params) != string(full) || m.listBase.asked {
		t.Fatalf("sent=%+v asked=%t", *sent, m.listBase.asked)
	}
}

// A request that gets no answer is repeated until a whole list comes or the connection is replaced.
func TestUnansweredResyncIsAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, notes := patchedMachine(t)
		patch := []byte(`{"base":0,"rows":{}}`)
		m.onEvent(nodeproto.EventSessionsPatch, patch)
		m.onEvent(nodeproto.EventSessionsPatch, patch)
		notes.resyncs(t, 1)
		time.Sleep(listResyncRetry) // sleep-ok: the bubble's virtual clock
		synctest.Wait()
		notes.resyncs(t, 2)
		m.onEvent("sessions.changed", []byte(`{"sessions":[{"session_id":"a"}]}`))
		time.Sleep(3 * listResyncRetry) // sleep-ok: the bubble's virtual clock
		synctest.Wait()
		notes.resyncs(t, 2)

		m.onEvent(nodeproto.EventSessionsPatch, []byte(`{"base":7,"rows":{}}`))
		notes.resyncs(t, 3)
		m.mu.Lock()
		m.peer = rpc.New("next", notes)
		m.listBase.attached()
		m.mu.Unlock()
		time.Sleep(3 * listResyncRetry) // sleep-ok: the bubble's virtual clock
		synctest.Wait()
		notes.resyncs(t, 3)
		m.onEvent(nodeproto.EventSessionsPatch, []byte(`{"base":7,"rows":{}}`))
		notes.resyncs(t, 4)
	})
}

// An event still waiting when the drain gives up on its predecessors must not run ahead of them, and no later patch
// applies to the list before the abandoned one.
func TestExpiredDrainDropsWaitingEvents(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "1")
	synctest.Test(t, func(t *testing.T) {
		m, sent, _ := patchedMachine(t)
		gate := make(chan struct{})
		m.d.opts.OnEvent = func(_, event string, _ json.RawMessage) bool {
			if event == "slow.gate" {
				<-gate
			}
			return event == "slow.gate"
		}
		m.onEvent("sessions.changed", []byte(`{"sessions":[{"session_id":"a"}]}`))
		*sent = nil
		m.ctx, m.stop = context.WithCancel(t.Context())
		q := m.ensureEventQueue()
		q.mu.Lock()
		q.maxDepth, q.stallWait = 2, time.Hour
		q.mu.Unlock()
		m.dispatchPeerEvent(nil, "slow.gate", []byte(`{}`))
		synctest.Wait()
		m.dispatchPeerEvent(nil, "slow.gate", []byte(`{}`))
		m.dispatchPeerEvent(nil, "sessions.changed", []byte(`{"sessions":[{"session_id":"b"}]}`))
		// The drain's first event frees one place, so one of the two still waits when the drain expires.
		for range 2 {
			go m.dispatchPeerEvent(nil, "interaction.cancel", []byte(`{}`))
		}
		synctest.Wait()
		m.stop()
		gate <- struct{}{}
		time.Sleep(2 * eventQueueDrainWait) // sleep-ok: the bubble's virtual clock
		close(gate)
		synctest.Wait()
		if !q.waitDone(time.Second) || len(*sent) != 0 || q.dropped.Load() != 3 || m.listBase.known {
			t.Fatalf("sent=%+v dropped=%d known=%t", *sent, q.dropped.Load(), m.listBase.known)
		}
		m.dispatchPeerEvent(nil, "interaction.cancel", []byte(`{}`))
		if len(*sent) != 0 || q.dropped.Load() != 4 {
			t.Fatal("a later event ran past the abandoned ones")
		}
	})
}
