package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	protobuf "google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// phaseSpans runs telemetry against a fake Collector. stop ends it and gives the spans it was sent.
func phaseSpans(t *testing.T) (stop func() []*tracepb.Span) {
	t.Helper()
	for _, name := range []string{"OTEL_SDK_DISABLED", "OTEL_RESOURCE_ATTRIBUTES", "OTEL_SERVICE_NAME", "OTEL_EXPORTER_OTLP_PROTOCOL",
		"OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_TRACES_SAMPLER_ARG"} {
		t.Setenv(name, "")
	}
	var mu sync.Mutex
	var spans []*tracepb.Span
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var in coltrace.ExportTraceServiceRequest
		if r.URL.Path == "/v1/traces" && protobuf.Unmarshal(body, &in) == nil {
			mu.Lock()
			for _, rs := range in.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					spans = append(spans, ss.Spans...)
				}
			}
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(collector.Close)
	run := telemetry.Start("persona-manager", "v1", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
		"OTEL_TRACES_SAMPLER": "parentbased_traceidratio", "OTEL_TRACES_SAMPLER_ARG": "0"}, nil, t.Logf)
	if run == nil {
		t.Fatal("telemetry did not start")
	}
	return func() []*tracepb.Span {
		run.Stop()
		mu.Lock()
		defer mu.Unlock()
		return spans
	}
}

// linkedStore keeps no database: enough of a store for the list to have a projection to read.
type linkedStore struct{ *platformtest.MemStore }

func (linkedStore) InboxTodoLinks(context.Context, []string) ([]db.InboxTodoLink, error) {
	return nil, nil
}

// oneScope is an extension manager that offers one Inbox scope, of the channel "team".
type oneScope struct{ assistant.ExtensionTools }

func (oneScope) ConnectorTool(string) bool { return false }

func (oneScope) InboxScopes(context.Context) ([]modapi.InboxScope, []modapi.InboxScopeProvider) {
	return []modapi.InboxScope{{ID: "team", Name: "Team"}}, nil
}

func (oneScope) InboxScopeChannels(context.Context, modapi.InboxScopeID) (modapi.InboxScope, []modapi.InboxScopeChannel, error) {
	return modapi.InboxScope{ID: "team", Name: "Team"}, []modapi.InboxScopeChannel{{Source: "example", ID: "team"}}, nil
}

// Every way GET /api/v1/inbox lists its items has the same two phases in a traced request, collecting the rows and
// projecting them, each under the request's own span with the rows it saw. Reading one item is no list and has none.
func TestEveryInboxListHasItsPhases(t *testing.T) {
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	st := linkedStore{&platformtest.MemStore{}}
	s := assistant.New(assistant.Options{Hub: testHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	s.SetExtensions(oneScope{})
	at := time.Now().UTC()
	inTeam := foldedTestItem("one", connectorwire.TierAction, at)
	inTeam.Channel = &connectorwire.ThingChannel{ID: "team", Kind: connectorwire.ChannelGroup, Name: "Team"}
	collectFoldedTestItems(t, s, inTeam, foldedTestItem("two", connectorwire.TierFYI, at))
	list := request[foldedPage](t, s, "GET", foldedListPath+"&since=0", "", "full", 200)
	if len(list.Items) != 2 || list.Cursor == "" {
		t.Fatalf("%d items listed, cursor %q", len(list.Items), list.Cursor)
	}
	one := readFoldedRow(t, list.Items[0])
	both := []string{"list.collect inbox 2", "list.project inbox 2"}
	for _, tc := range []struct {
		name, path string
		phases     []string
	}{
		{"whole", foldedListPath, both},
		{"from nothing", foldedListPath + "&since=0", both},
		{"since a cursor", foldedListPath + "&since=" + list.Cursor, both},
		{"one source", foldedListPath + "&source=" + one.Source, both},
		{"what the assistant may see", foldedListPath + "&ai_visible=1", both},
		{"one scope", foldedListPath + "&scope=team", []string{"list.collect inbox 1", "list.project inbox 1"}},
		{"one item", "/api/v1/inbox/" + one.ID, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop := phaseSpans(t)
			ctx, done := telemetry.Relayed(t.Context(), parent)
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, tc.path, nil)
			r.Header.Set(assistant.RoleHeader, "full")
			res := httptest.NewRecorder()
			s.ServeHTTP(res, r)
			done(res.Code)
			if res.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", tc.path, res.Code, res.Body)
			}
			spans := stop()
			i := slices.IndexFunc(spans, func(span *tracepb.Span) bool { return span.Kind == tracepb.Span_SPAN_KIND_SERVER })
			if i < 0 {
				t.Fatalf("no span of the request among %d", len(spans))
			}
			var got []string
			for _, span := range spans {
				if !strings.HasPrefix(span.Name, "list.") {
					continue
				}
				var list string
				var rows int64
				for _, kv := range span.Attributes {
					switch kv.Key {
					case "persona.list":
						list = kv.Value.GetStringValue()
					case "persona.list.rows":
						rows = kv.Value.GetIntValue()
					}
				}
				if !bytes.Equal(span.ParentSpanId, spans[i].SpanId) {
					t.Errorf("%s is not under the request's span", span.Name)
				}
				got = append(got, fmt.Sprintf("%s %s %d", span.Name, list, rows))
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.phases) {
				t.Errorf("phases %q, want %q", got, tc.phases)
			}
		})
	}
}
