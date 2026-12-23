package logicalhistory

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	_ bus.NodeTraceQuerier = (*LogicalDevices)(nil)
	_ bus.NodeTraceQuerier = (*devices.Devices)(nil)
)

type traceCapableDevices struct {
	ports.Devices
	seenQuery assistantwire.TraceQuery
	spans     []assistantwire.TraceSpan
	sources   []assistantwire.TraceSourceStatus
	truncated bool
}

func (d *traceCapableDevices) QueryNodeTraces(_ context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
	d.seenQuery = q
	return d.spans, d.sources, d.truncated
}

type traceIncapableDevices struct {
	ports.Devices
}

func TestLogicalDevicesForwardsNodeTraceQuerier(t *testing.T) {
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		lineage = rpc.LineageID("lin_logical_nodes")
	)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	phys := &traceCapableDevices{
		spans: []assistantwire.TraceSpan{{
			TraceID:    assistantwire.TraceQueryID(traceID),
			SpanID:     "1111222233334444",
			LineageID:  lineage,
			Process:    assistantwire.TraceProcessNode,
			Instance:   "node-online",
			Component:  "node",
			Method:     "session.send",
			StartedAt:  now,
			DurationMS: 9,
			Status:     assistantwire.TraceSpanOK,
		}},
		sources: []assistantwire.TraceSourceStatus{
			{Process: assistantwire.TraceProcessNode, Instance: "node-offline", Outcome: assistantwire.TraceSourceOffline},
			{Process: assistantwire.TraceProcessNode, Instance: "node-old", Outcome: assistantwire.TraceSourceUnsupported},
			{Process: assistantwire.TraceProcessNode, Instance: "node-online", Outcome: assistantwire.TraceSourceOK, SpanCount: 1},
		},
		truncated: true,
	}

	var devs ports.Devices = NewLogicalDevices(phys, nil)
	queryFn := bus.NodeTraceQuerierFrom(func() any { return devs })
	wantQuery := assistantwire.TraceQuery{
		ID:           assistantwire.TraceQueryID(lineage),
		Limit:        50,
		IncludeNodes: true,
	}

	spans, sources, trunc := queryFn(t.Context(), wantQuery)
	if phys.seenQuery != wantQuery {
		t.Fatalf("forwarded query = %+v, want %+v", phys.seenQuery, wantQuery)
	}
	if !trunc {
		t.Fatalf("truncated = false, want true")
	}
	if len(spans) != 1 || spans[0].Instance != "node-online" || spans[0].LineageID != lineage {
		t.Fatalf("spans = %+v, want 1 span from node-online", spans)
	}
	if len(sources) != 3 {
		t.Fatalf("sources = %+v, want 3 explicit node source statuses", sources)
	}
	outcomes := map[string]assistantwire.TraceSourceOutcome{}
	for _, s := range sources {
		outcomes[s.Instance] = s.Outcome
	}
	if outcomes["node-online"] != assistantwire.TraceSourceOK ||
		outcomes["node-old"] != assistantwire.TraceSourceUnsupported ||
		outcomes["node-offline"] != assistantwire.TraceSourceOffline {
		t.Fatalf("unexpected node source outcomes: %+v", outcomes)
	}
}

func TestLogicalDevicesQueryNodeTracesFallbackAndNilSafety(t *testing.T) {
	query := assistantwire.TraceQuery{ID: "lin_none", Limit: 10, IncludeNodes: true}

	var plain ports.Devices = NewLogicalDevices(&traceIncapableDevices{}, nil)
	spans, sources, trunc := bus.NodeTraceQuerierFrom(func() any { return plain })(t.Context(), query)
	if spans != nil || sources != nil || trunc {
		t.Fatalf("non-querier physical devices returned (%+v, %+v, %v), want (nil, nil, false)", spans, sources, trunc)
	}

	var typedNil *LogicalDevices
	spans, sources, trunc = bus.NodeTraceQuerierFrom(func() any { return typedNil })(t.Context(), query)
	if spans != nil || sources != nil || trunc {
		t.Fatalf("typed-nil logicalDevices returned (%+v, %+v, %v), want (nil, nil, false)", spans, sources, trunc)
	}
}
