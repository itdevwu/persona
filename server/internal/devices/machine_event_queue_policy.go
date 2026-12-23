package devices

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"maps"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// isSnapshotEvent: events that can carry a whole snapshot. In particular, dirs accumulate, net.exposed can revoke
// tunnels, and usage and live_rate can be incremental.
func isSnapshotEvent(event string) bool {
	return event == "sessions.changed" || event == proto.EventEnginesChanged || event == "claude.plugin"
}

// telemetry: high-frequency display readings that may be lost under pressure. The next session list carries every
// revision again (nodekit.SentList), and a live-rate bucket only draws a chart.
func (ev queuedMachineEvent) telemetry() bool {
	return ev.event == "sessions.revs" || ev.event == proto.EventLiveRate
}

// fromClosedPeer: the worker would skip this event (handleQueuedPeerEventWithEpoch).
func (ev queuedMachineEvent) fromClosedPeer() bool {
	if ev.peer == nil || ev.event == "state.put" {
		return false
	}
	select {
	case <-ev.peer.Done():
		return true
	default:
		return false
	}
}

// becomeResync lets the list go and keeps its place, connection and flush barrier.
func (ev *queuedMachineEvent) becomeResync() {
	ev.params, ev.whole, ev.oversized, ev.resync = nil, false, false, true
}

// Only consecutive snapshots from the same connection can share a slot. rows are next's when it is a whole list, which
// also supersedes a pending request for one.
func (ev queuedMachineEvent) replaceableBy(next queuedMachineEvent, rows []jsontext.Value) bool {
	if ev.event != next.event || ev.peer != next.peer || ev.mgrEpoch != next.mgrEpoch {
		return false
	}
	switch next.event {
	case "sessions.changed":
		return next.whole && (ev.resync || ev.whole && replaceableRows(ev.params, rows))
	case proto.EventEnginesChanged:
		var p proto.EnginesChanged
		return json.Unmarshal(next.params, &p) == nil && len(p.Engines) != 0
	case "claude.plugin":
		var p proto.ClaudePlugin
		return json.Unmarshal(next.params, &p) == nil && p.State != ""
	}
	return false
}

// scanWholeList is a complete session list's rows; ok is false for any other event or list.
func scanWholeList(event string, params []byte) (rows []jsontext.Value, ok bool) {
	if event != "sessions.changed" {
		return nil, false
	}
	meta, rows, ok := proto.ScanSessionList(params)
	return rows, ok && len(meta) == 2
}

// The assistant derives turn edges from successive lists. Only let display
// and progress fields change. Keep membership, status, queued input, errors,
// and even unknown fields as barriers. Skip decoding unchanged rows.
func replaceableRows(before []byte, rows []jsontext.Value) bool {
	_, old, ok := proto.ScanSessionList(before)
	if !ok || len(rows) != len(old) {
		return false
	}
	for i, row := range rows {
		if bytes.Equal(old[i], row) {
			continue
		}
		var a, b map[string]jsontext.Value
		if jsonv2.Unmarshal(old[i], &a) != nil || jsonv2.Unmarshal(row, &b) != nil || a == nil || b == nil {
			return false
		}
		for _, key := range [...]string{"title", "rev", "last_text", "updated_at", "activity_at"} {
			delete(a, key)
			delete(b, key)
		}
		if !maps.EqualFunc(a, b, func(x, y jsontext.Value) bool { return bytes.Equal(x, y) }) {
			return false
		}
	}
	return true
}

// At the depth limit only remove a whole list if a following patch can
// carry the gap and request resync. Other events have no replay guarantee.
func eventQueueOverflowVictim(queued []queuedMachineEvent, incoming string) int {
	victim := -1
	for i, item := range queued {
		if item.event == nodeproto.EventSessionsPatch && victim >= 0 {
			return victim
		}
		if item.event == "sessions.changed" {
			victim = -1
			if item.whole {
				victim = i
			}
		}
	}
	if incoming == nodeproto.EventSessionsPatch {
		return victim
	}
	return -1
}
