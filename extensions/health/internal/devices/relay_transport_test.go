package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
)

type fakeRelayHub struct {
	mu          sync.Mutex
	devices     []wire.DeviceRelayDevice
	calls       []wire.DeviceRelayCallParams
	cancels     []wire.DeviceRelayCancelParams
	handle      func(context.Context, wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error)
	callStarted chan string
}

func (f *fakeRelayHub) DeviceRelayDevices(context.Context, wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return wire.DeviceRelayDevicesResult{Devices: append([]wire.DeviceRelayDevice(nil), f.devices...)}, nil
}

func (f *fakeRelayHub) DeviceRelayCall(ctx context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, p)
	handle := f.handle
	started := f.callStarted
	f.mu.Unlock()
	if started != nil {
		select {
		case started <- string(p.CallID):
		default:
		}
	}
	if handle != nil {
		return handle(ctx, p)
	}
	return wire.DeviceRelayCallResult{}, errors.New("no fake relay handler")
}

func (f *fakeRelayHub) DeviceRelayCancel(_ context.Context, p wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, p)
	return wire.DeviceRelayCancelResult{Cancelled: true}, nil
}

func (f *fakeRelayHub) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func relayDiscovery(id string, origin bool) wire.DeviceRelayDevice {
	device := wire.DeviceRelayDevice{
		DeviceID: wire.DeviceRelayDeviceID(id), Name: "Test Phone", Online: true, Primary: true,
		Channel: RelayChannel, ProtocolVersion: 2,
		Meta: wire.DeviceRelayMeta(`{"protocol_versions":[1],"read_only":true}`),
	}
	if origin {
		device.OriginBinding = &wire.DeviceRelayOriginSupport{Version: 1, Required: true}
	}
	return device
}

func relayResult(callID, deviceID string, payload string) wire.DeviceRelayCallResult {
	return wire.DeviceRelayCallResult{
		CallID: wire.DeviceRelayCallID(callID), DeviceID: wire.DeviceRelayDeviceID(deviceID),
		Channel: RelayChannel, Ok: true, Result: wire.DeviceRelayResult(payload),
	}
}

func TestRelayListDevicesNegotiatesOriginAndFillsCapabilities(t *testing.T) {
	hub := &fakeRelayHub{devices: []wire.DeviceRelayDevice{
		relayDiscovery("phone-a", true), relayDiscovery("phone-old", false),
	}}
	hub.devices[0].Meta = nil
	hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
		var request relayRequest
		if err := json.Unmarshal(p.Payload, &request); err != nil {
			t.Fatal(err)
		}
		if request.Op != relayOpCapabilities || request.ProtocolVersion != 1 {
			t.Fatalf("capability request = %+v", request)
		}
		if p.OriginBinding == nil || p.OriginBinding.Version != 1 {
			t.Fatalf("call did not request origin v1: %+v", p.OriginBinding)
		}
		return relayResult(string(p.CallID), string(p.DeviceID), `{
			"protocol_version":1,"protocol_versions":[1],"device_id":"phone-a","online":true,
			"permission":"granted","availability":"ready","snapshot_at":"2026-12-23T12:00:00Z",
			"types":[{"type":"steps","unit":"steps","read":true,"write":false},
			         {"type":"heart_rate","unit":"bpm","read":true,"write":false}]
		}`), nil
	}
	transport := NewRelayTransport(hub)
	devices, err := transport.ListDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 2 {
		t.Fatalf("devices=%d", len(devices))
	}
	byID := map[string]Device{}
	for _, device := range devices {
		byID[device.ID] = device
	}
	ready := byID["phone-a"]
	if !ready.Online || ready.Permission != PermissionGranted || !ready.SupportsProtocol() || !ready.Availability().Ready() {
		t.Fatalf("phone-a not honestly ready: %+v availability=%s", ready, ready.Availability())
	}
	if len(ready.Types) != 2 || ready.Types[0].Write {
		t.Fatalf("types=%+v, writes must be false", ready.Types)
	}
	old := byID["phone-old"]
	if old.Availability() != AvailabilityUnsupported {
		t.Fatalf("old origin availability=%s, want unsupported", old.Availability())
	}
	if hub.callCount() != 1 {
		t.Fatalf("capability calls=%d, old unnegotiated device must not be queried", hub.callCount())
	}
	if _, err := transport.WriteSamples(context.Background(), WriteRequest{DeviceID: "phone-a"}); !errors.Is(err, ErrWriteDenied) {
		t.Fatalf("write error=%v, want ErrWriteDenied", err)
	}
}

func TestRelayListDevicesPermissionFailureIsNotReady(t *testing.T) {
	hub := &fakeRelayHub{devices: []wire.DeviceRelayDevice{relayDiscovery("phone-a", true)}}
	hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
		return wire.DeviceRelayCallResult{
			CallID: wire.DeviceRelayCallID(p.CallID), DeviceID: p.DeviceID, Channel: RelayChannel,
			Ok: false, Error: &wire.DeviceRelayError{Code: "permission_denied", Message: "revoked"},
		}, nil
	}
	devices, err := NewRelayTransport(hub).ListDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].Availability() != AvailabilityPermissionDenied {
		t.Fatalf("devices=%+v availability=%v", devices, devices[0].Availability())
	}
}

func TestRelayReadNormalizesAndroidHarmonyAndApplePages(t *testing.T) {
	const start = "2026-12-23T00:00:00Z"
	const end = "2026-12-23T12:00:00Z"
	tests := []struct {
		name    string
		payload string
	}{
		{"android", `{
			"protocol_version":1,"version":1,"device_id":"phone-a","availability":"ready",
			"items":[{"id":"sample-1","device_id":"phone-a","type":"steps","unit":"steps","value":42,
			          "start":"2026-12-23T01:00:00Z","end":"2026-12-23T01:01:00Z",
			          "snapshot_at":"2026-12-23T12:00:00Z"}],
			"start":"` + start + `","end":"` + end + `","has_more":false,
			"source":"health_connect","snapshot_at":"2026-12-23T12:00:00Z"}`},
		{"harmony-sparse", `{
			"protocol_version":1,
			"items":[{"id":"sample-1","type":"steps","unit":"steps","value":42,
			          "start":"2026-12-23T01:00:00Z","end":"2026-12-23T01:01:00Z"}],
			"has_more":false,"snapshot_at":"2026-12-23T12:00:00Z"}`},
		{"apple", `{
			"protocol_version":1,"version":1,"device_id":"phone-a","availability":"ready",
			"items":[{"id":"sample-1","device_id":"phone-a","type":"steps","unit":"steps","value":42,
			          "start":"2026-12-23T01:00:00Z","end":"2026-12-23T01:01:00Z",
			          "source":"healthkit","snapshot_at":"2026-12-23T12:00:00Z"}],
			"start":"` + start + `","end":"` + end + `","has_more":false,
			"source":"healthkit","snapshot_at":"2026-12-23T12:00:00Z"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hub := &fakeRelayHub{}
			hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
				var request relayRequest
				if err := json.Unmarshal(p.Payload, &request); err != nil {
					t.Fatal(err)
				}
				if request.Op != relayOpRecords || request.Limit != 20 || len(request.Types) != 1 || request.Types[0] == "device_id" {
					t.Fatalf("request=%+v", request)
				}
				var raw map[string]any
				if err := json.Unmarshal(p.Payload, &raw); err != nil {
					t.Fatal(err)
				}
				if _, exists := raw["device_id"]; exists {
					t.Fatal("target device must be in the relay route, not the health payload")
				}
				return relayResult(string(p.CallID), "phone-a", tc.payload), nil
			}
			transport := NewRelayTransport(hub)
			page, err := transport.ReadRecords(context.Background(), Query{
				DeviceID: "phone-a", Types: []DataType{TypeSteps},
				Start: time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC),
				End:   time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC), Limit: 20,
			})
			if err != nil {
				t.Fatal(err)
			}
			if page.Version != 1 || page.DeviceID != "phone-a" || page.Availability != AvailabilityReady || len(page.Items) != 1 {
				t.Fatalf("page=%+v", page)
			}
			if page.Start.Format(time.RFC3339) != start || page.End.Format(time.RFC3339) != end {
				t.Fatalf("window=%s..%s", page.Start, page.End)
			}
			item := page.Items[0]
			if item.DeviceID != "phone-a" || item.Type != TypeSteps || item.SnapshotAt.IsZero() {
				t.Fatalf("item=%+v", item)
			}
		})
	}
}

func TestRelayOnlyExposesTheFiveReadOperations(t *testing.T) {
	var ops []string
	hub := &fakeRelayHub{}
	hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
		var request relayRequest
		if err := json.Unmarshal(p.Payload, &request); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, request.Op)
		return relayResult(string(p.CallID), "phone-a", `{"protocol_version":1,"items":[],"has_more":false}`), nil
	}
	transport := NewRelayTransport(hub)
	ctx := context.Background()
	q := Query{DeviceID: "phone-a"}
	if _, err := transport.ReadSummaries(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.ReadRecords(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.ReadChanges(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.ReadWorkouts(ctx, q); err != nil {
		t.Fatal(err)
	}
	want := []string{relayOpSummaries, relayOpRecords, relayOpChanges, relayOpWorkouts}
	if len(ops) != len(want) {
		t.Fatalf("ops=%v want %v", ops, want)
	}
	for i := range want {
		if ops[i] != want[i] {
			t.Fatalf("ops=%v want %v", ops, want)
		}
	}
	if _, err := transport.ReadWorkouts(ctx, Query{DeviceID: "phone-a", Types: []DataType{TypeSteps}}); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("mixed workout query error=%v", err)
	}
}

func TestRelayRejectsIdentityAndProtocolConflicts(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    error
	}{
		{"route identity", `{"protocol_version":1,"device_id":"phone-b","items":[],"has_more":false}`, ErrDeviceMismatch},
		{"record identity", `{"protocol_version":1,"items":[{"id":"sample-1","device_id":"phone-b","type":"steps","value":1,"start":"2026-12-23T01:00:00Z","end":"2026-12-23T01:01:00Z"}],"has_more":false}`, ErrDeviceMismatch},
		{"response version", `{"protocol_version":2,"items":[],"has_more":false}`, ErrUnsupported},
		{"envelope version", `{"protocol_version":1,"version":2,"items":[],"has_more":false}`, ErrUnsupported},
		{"versions without v1", `{"protocol_version":1,"protocol_versions":[2],"items":[],"has_more":false}`, ErrUnsupported},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hub := &fakeRelayHub{}
			hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
				return relayResult(string(p.CallID), "phone-a", tc.payload), nil
			}
			_, err := NewRelayTransport(hub).ReadRecords(context.Background(), Query{DeviceID: "phone-a"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
			if hub.callCount() != 1 {
				t.Fatalf("calls=%d, conflicting response must not fall back to another device", hub.callCount())
			}
		})
	}
}

func TestRelayRequiresExplicitDeviceAndCancelsSameCall(t *testing.T) {
	transport := NewRelayTransport(&fakeRelayHub{})
	if _, err := transport.ReadRecords(context.Background(), Query{}); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("empty target error=%v, want no_device", err)
	}

	started := make(chan string, 1)
	hub := &fakeRelayHub{callStarted: started}
	hub.handle = func(ctx context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
		<-ctx.Done()
		return wire.DeviceRelayCallResult{}, ctx.Err()
	}
	transport = NewRelayTransport(hub)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := transport.ReadRecords(ctx, Query{DeviceID: "phone-a"})
		done <- err
	}()
	callID := <-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("read err=%v, want context canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read did not return after cancellation")
	}
	hub.mu.Lock()
	cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
	hub.mu.Unlock()
	if len(cancels) != 1 || string(cancels[0].CallID) != callID || cancels[0].OriginBinding == nil ||
		cancels[0].OriginBinding.Version != 1 || cancels[0].Reason != "caller_cancelled" {
		t.Fatalf("cancels=%+v callID=%s", cancels, callID)
	}
}

func TestRelayCursorContinuationOmitsSyntheticWindow(t *testing.T) {
	hub := &fakeRelayHub{devices: []wire.DeviceRelayDevice{relayDiscovery("phone-selected", true)}}
	requests := make(chan relayRequest, 8)
	hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
		var request relayRequest
		if err := json.Unmarshal(p.Payload, &request); err != nil {
			t.Fatal(err)
		}
		switch request.Op {
		case relayOpCapabilities:
			return relayResult(string(p.CallID), string(p.DeviceID), `{
				"protocol_version":1,"device_id":"phone-selected","online":true,
				"permission":"granted","availability":"ready","types":[]
			}`), nil
		case relayOpRecords:
			requests <- request
			return relayResult(string(p.CallID), string(p.DeviceID), `{
				"protocol_version":1,"device_id":"phone-selected","availability":"ready",
				"items":[],"next_cursor":"cursor-next","has_more":true
			}`), nil
		default:
			t.Fatalf("unexpected op %q", request.Op)
			return wire.DeviceRelayCallResult{}, nil
		}
	}
	clock := healthtest.NewClock(testNow)
	env := newTestEnv(t, func(options *Options) {
		options.Transport = NewRelayTransport(hub)
		options.Clock = clock
	})
	ctx := context.Background()

	first, err := env.devices.Records(ctx, Query{DeviceID: "phone-selected"})
	if err != nil {
		t.Fatal(err)
	}
	firstRequest := <-requests
	if firstRequest.Start == "" || firstRequest.End == "" {
		t.Fatalf("first page must keep its explicit default window: %+v", firstRequest)
	}
	if first.NextCursor == "" {
		t.Fatal("first page did not return a cursor")
	}

	// Time advances beyond the first page's default window. A cursor-only continuation must not receive a freshly
	// synthesized window: Apple binds the cursor to the first page's fixed start/end and rejects changed values.
	clock.Set(testNow.Add(2 * time.Hour))
	if _, err := env.devices.Records(ctx, Query{DeviceID: "phone-selected", Cursor: first.NextCursor}); err != nil {
		t.Fatal(err)
	}
	continuation := <-requests
	if continuation.Cursor != first.NextCursor {
		t.Fatalf("cursor = %q, want %q", continuation.Cursor, first.NextCursor)
	}
	if continuation.Start != "" || continuation.End != "" {
		t.Fatalf("cursor continuation synthesized a drifting window: start=%q end=%q (first start=%q end=%q)",
			continuation.Start, continuation.End, firstRequest.Start, firstRequest.End)
	}

	// One explicitly repeated bound is still sent; only the omitted side stays absent. The old start also must not
	// be range-checked against a freshly synthesized end, because the cursor supplies the original end.
	explicitStart := testNow.Add(-365 * 24 * time.Hour)
	if _, err := env.devices.Records(ctx, Query{
		DeviceID: "phone-selected", Cursor: "cursor-next", Start: explicitStart,
	}); err != nil {
		t.Fatal(err)
	}
	partial := <-requests
	wantStart := explicitStart.UTC().Format(time.RFC3339Nano)
	if partial.Start != wantStart || partial.End != "" {
		t.Fatalf("partial explicit window = start %q end %q, want start %q and no end",
			partial.Start, partial.End, wantStart)
	}
}

func TestRelayListDevicesAcceptsUnavailableCapability(t *testing.T) {
	hub := &fakeRelayHub{devices: []wire.DeviceRelayDevice{
		relayDiscovery("phone-apple", true), relayDiscovery("phone-harmony", true), relayDiscovery("phone-ready", true),
	}}
	hub.handle = func(_ context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
		permission, availability := "granted", "ready"
		switch string(p.DeviceID) {
		case "phone-apple":
			// Locked Apple Health reports unavailable for both fields.
			permission, availability = "unavailable", "unavailable"
		case "phone-harmony":
			// Harmony keeps the unknown permission and reports the source failure as unavailable availability.
			permission, availability = "unknown", "unavailable"
		}
		payload := fmt.Sprintf(`{
			"protocol_version":1,"device_id":%q,"online":true,
			"permission":%q,"availability":%q,"types":[]
		}`, string(p.DeviceID), permission, availability)
		return relayResult(string(p.CallID), string(p.DeviceID), payload), nil
	}
	devices, err := NewRelayTransport(hub).ListDevices(context.Background())
	if err != nil {
		t.Fatalf("one unavailable phone must not fail the whole discovery: %v", err)
	}
	if len(devices) != 3 {
		t.Fatalf("devices=%d, want all three retained: %+v", len(devices), devices)
	}
	byID := map[string]Device{}
	for _, device := range devices {
		byID[device.ID] = device
	}
	for _, id := range []string{"phone-apple", "phone-harmony"} {
		device := byID[id]
		if !device.Online || device.Permission != PermissionUnknown {
			t.Fatalf("%s was not retained with an unavailable, non-ready state: %+v", id, device)
		}
		if state := device.Availability(); state != AvailabilityUnknown {
			t.Fatalf("%s availability=%q, want per-device %q", id, state, AvailabilityUnknown)
		}
	}
	if ready := byID["phone-ready"]; !ready.Availability().Ready() {
		t.Fatalf("unavailable peers affected ready phone: %+v", ready)
	}
}
