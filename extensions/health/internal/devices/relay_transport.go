package devices

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// RelayChannel is the only phone channel Health may request. The Manager grant is exactly
	// device.relay:health-read; no generic device-command scope is involved.
	RelayChannel = "health-read"

	relayOpCapabilities = "capabilities"
	relayOpSummaries    = "summaries"
	relayOpRecords      = "records"
	relayOpChanges      = "changes"
	relayOpWorkouts     = "workouts"

	defaultRelayCallTimeout = 20 * time.Second
)

// RelayHub is the narrow subset of the extension Hub used by the transport. Tests can provide it without opening a
// stdio RPC connection.
type RelayHub interface {
	DeviceRelayDevices(context.Context, wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error)
	DeviceRelayCall(context.Context, wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error)
	DeviceRelayCancel(context.Context, wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error)
}

// RelayTransport implements DeviceTransport over the authenticated Manager → Hub → phone relay. Every call targets
// one explicit device and requests a negotiated origin_binding v1; there is deliberately no device fallback.
type RelayTransport struct {
	hub         RelayHub
	callTimeout time.Duration
	now         func() time.Time
}

var _ DeviceTransport = (*RelayTransport)(nil)

// NewRelayTransport constructs the read-only Health relay adapter. A nil hub fails closed on every operation.
func NewRelayTransport(hub RelayHub) *RelayTransport {
	return &RelayTransport{hub: hub, callTimeout: defaultRelayCallTimeout, now: time.Now}
}

type relayRequest struct {
	ProtocolVersion int        `json:"protocol_version"`
	Op              string     `json:"op"`
	Types           []DataType `json:"types,omitempty"`
	Start           string     `json:"start,omitempty"`
	End             string     `json:"end,omitempty"`
	Limit           int        `json:"limit,omitempty"`
	Cursor          string     `json:"cursor,omitempty"`
}

type relayMeta struct {
	ProtocolVersions []int `json:"protocol_versions"`
}

type relayCapabilities struct {
	ProtocolVersion  *int               `json:"protocol_version"`
	Version          *int               `json:"version"`
	ProtocolVersions []int              `json:"protocol_versions"`
	DeviceID         string             `json:"device_id"`
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Online           *bool              `json:"online"`
	Permission       string             `json:"permission"`
	Availability     string             `json:"availability"`
	Types            []relayTypeSupport `json:"types"`
	SnapshotAt       time.Time          `json:"snapshot_at"`
}

type relayTypeSupport struct {
	Type  DataType `json:"type"`
	Unit  string   `json:"unit"`
	Read  bool     `json:"read"`
	Write bool     `json:"write"`
}

type relayPageHead struct {
	ProtocolVersion  *int            `json:"protocol_version"`
	Version          *int            `json:"version"`
	ProtocolVersions []int           `json:"protocol_versions"`
	DeviceID         string          `json:"device_id"`
	ID               string          `json:"id"`
	Availability     string          `json:"availability"`
	Items            json.RawMessage `json:"items"`
	Start            *time.Time      `json:"start"`
	End              *time.Time      `json:"end"`
	NextCursor       string          `json:"next_cursor"`
	HasMore          bool            `json:"has_more"`
	Source           string          `json:"source"`
	SnapshotAt       time.Time       `json:"snapshot_at"`
}

// ListDevices discovers channels with origin binding v1 and queries each phone's actual Health capabilities. Online,
// permission and protocol state are kept separate; a failed capability read never becomes an empty ready device.
func (t *RelayTransport) ListDevices(ctx context.Context) ([]Device, error) {
	if t == nil || t.hub == nil {
		return nil, ErrUnavailable
	}
	discovered, err := t.hub.DeviceRelayDevices(ctx, wire.DeviceRelayDevicesParams{Channel: RelayChannel})
	if err != nil {
		return nil, mapRelayHubError(err)
	}
	devices := make([]Device, 0, len(discovered.Devices))
	for _, item := range discovered.Devices {
		target := string(item.DeviceID)
		if !validRoutingValue(target, 128) {
			return nil, ErrDeviceMismatch
		}
		device := Device{
			ID: target, Name: item.Name, Online: item.Online,
			ProtocolVersions: metaProtocolVersions(item.Meta),
			SnapshotAt:       item.LastSeen,
			originChecked:    true,
			originNegotiated: item.OriginBinding != nil && item.OriginBinding.Version == 1,
		}
		if !device.originNegotiated || !device.Online {
			devices = append(devices, device)
			continue
		}
		raw, err := t.invoke(ctx, target, relayRequest{ProtocolVersion: ProtocolVersion, Op: relayOpCapabilities})
		if err != nil {
			applyCapabilityError(&device, err)
			devices = append(devices, device)
			continue
		}
		var caps relayCapabilities
		if err := decodeJSON(raw, &caps); err != nil {
			return nil, ErrUnavailable
		}
		if err := checkRelayIdentity(target, caps.DeviceID, caps.ID); err != nil {
			return nil, err
		}
		versions, err := checkedProtocolVersions(caps.ProtocolVersion, caps.Version, caps.ProtocolVersions)
		if err != nil {
			return nil, err
		}
		device.ProtocolVersions = mergeProtocolVersions(device.ProtocolVersions, versions)
		if caps.Online != nil {
			device.Online = *caps.Online
		}
		if caps.Name != "" && device.Name == "" {
			device.Name = caps.Name
		}
		permission, err := parseRelayPermission(caps.Permission)
		if err != nil {
			return nil, err
		}
		device.Permission = permission
		if caps.Availability != "" {
			state, err := parseRelayAvailability(caps.Availability)
			if err != nil {
				return nil, err
			}
			device.reported = state
			if state == AvailabilityPermissionDenied {
				device.Permission = PermissionDenied
			}
		}
		if !caps.SnapshotAt.IsZero() {
			device.SnapshotAt = caps.SnapshotAt
		}
		device.Types = make([]TypeSupport, 0, len(caps.Types))
		for _, support := range caps.Types {
			if !support.Type.Valid() {
				return nil, ErrUnsupported
			}
			unit := support.Unit
			if unit == "" {
				unit = support.Type.Unit()
			}
			// The channel is read-only no matter what a future or modified phone claims.
			device.Types = append(device.Types, TypeSupport{
				Type: support.Type, Unit: unit, Read: support.Read, Write: false,
			})
		}
		devices = append(devices, device)
	}
	return devices, nil
}

func metaProtocolVersions(raw wire.DeviceRelayMeta) []int {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var meta relayMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil
	}
	return uniqueVersions(meta.ProtocolVersions)
}

func applyCapabilityError(device *Device, err error) {
	var unavailable *UnavailableError
	if errors.As(err, &unavailable) {
		device.reported = unavailable.Availability
		switch unavailable.Availability {
		case AvailabilityOffline:
			device.Online = false
		case AvailabilityPermissionDenied:
			device.Permission = PermissionDenied
		case AvailabilityPermissionRequired:
			device.Permission = PermissionUnknown
		}
		return
	}
	switch {
	case errors.Is(err, ErrOffline):
		device.Online = false
		device.reported = AvailabilityOffline
	case errors.Is(err, ErrPermission):
		device.Permission = PermissionUnknown
		device.reported = AvailabilityPermissionRequired
	case errors.Is(err, ErrUnsupported):
		device.reported = AvailabilityUnsupported
	default:
		// A discovery or transient call failure must never look like a ready phone.
		device.reported = AvailabilityUnknown
	}
}

// ReadSummaries implements DeviceTransport.
func (t *RelayTransport) ReadSummaries(ctx context.Context, q Query) (Page[Summary], error) {
	var page Page[Summary]
	err := t.read(ctx, relayOpSummaries, q, &page)
	return page, err
}

// ReadRecords implements DeviceTransport.
func (t *RelayTransport) ReadRecords(ctx context.Context, q Query) (Page[Record], error) {
	var page Page[Record]
	err := t.read(ctx, relayOpRecords, q, &page)
	return page, err
}

// ReadChanges implements DeviceTransport.
func (t *RelayTransport) ReadChanges(ctx context.Context, q Query) (Page[Change], error) {
	var page Page[Change]
	err := t.read(ctx, relayOpChanges, q, &page)
	return page, err
}

// ReadWorkouts implements DeviceTransport.
func (t *RelayTransport) ReadWorkouts(ctx context.Context, q Query) (Page[WorkoutReport], error) {
	var page Page[WorkoutReport]
	if len(q.Types) == 0 {
		q.Types = []DataType{TypeWorkout}
	}
	if len(q.Types) != 1 || q.Types[0] != TypeWorkout {
		return Page[WorkoutReport]{}, ErrInvalidQuery
	}
	err := t.read(ctx, relayOpWorkouts, q, &page)
	return page, err
}

// WriteSamples is permanently denied on the health-read channel.
func (t *RelayTransport) WriteSamples(context.Context, WriteRequest) (WriteReceipt, error) {
	return WriteReceipt{}, ErrWriteDenied
}

func (t *RelayTransport) read(ctx context.Context, op string, q Query, target any) error {
	if t == nil || t.hub == nil {
		return ErrUnavailable
	}
	if q.DeviceID == "" {
		return ErrNoDevice
	}
	normalized, err := normalizeQuery(q, t.nowUTC())
	if err != nil {
		return err
	}
	q = normalized
	request := relayRequest{
		ProtocolVersion: ProtocolVersion, Op: op, Types: q.Types,
		Limit: q.Limit, Cursor: q.Cursor,
	}
	if q.Cursor == "" || q.startSpecified {
		request.Start = q.Start.UTC().Format(time.RFC3339Nano)
	}
	if q.Cursor == "" || q.endSpecified {
		request.End = q.End.UTC().Format(time.RFC3339Nano)
	}
	raw, err := t.invoke(ctx, q.DeviceID, request)
	if err != nil {
		return err
	}
	var head relayPageHead
	if err := decodeJSON(raw, &head); err != nil {
		return ErrUnavailable
	}
	if err := checkRelayIdentity(q.DeviceID, head.DeviceID, head.ID); err != nil {
		return err
	}
	if _, err := checkedProtocolVersions(head.ProtocolVersion, head.Version, head.ProtocolVersions); err != nil {
		return err
	}
	if head.Availability != "" && head.Availability != string(AvailabilityReady) {
		state, err := parseRelayAvailability(head.Availability)
		if err != nil {
			return err
		}
		return &UnavailableError{DeviceID: q.DeviceID, Availability: state}
	}
	if len(head.Items) == 0 || string(head.Items) == "null" {
		return ErrUnavailable
	}
	start, end := q.Start, q.End
	if head.Start != nil && !head.Start.IsZero() {
		start = *head.Start
	}
	if head.End != nil && !head.End.IsZero() {
		end = *head.End
	}

	switch page := target.(type) {
	case *Page[Summary]:
		var items []Summary
		if err := json.Unmarshal(head.Items, &items); err != nil {
			return ErrUnavailable
		}
		for i := range items {
			if !items[i].Type.Valid() {
				return ErrUnsupported
			}
			fillSnapshot(&items[i].SnapshotAt, head.SnapshotAt)
		}
		*page = Page[Summary]{Items: items}
	case *Page[Record]:
		var items []Record
		if err := json.Unmarshal(head.Items, &items); err != nil {
			return ErrUnavailable
		}
		for i := range items {
			if !items[i].Type.Valid() {
				return ErrUnsupported
			}
			if err := fillRecordIdentity(items[i].DeviceID, q.DeviceID); err != nil {
				return err
			}
			items[i].DeviceID = q.DeviceID
			fillSnapshot(&items[i].SnapshotAt, head.SnapshotAt)
		}
		*page = Page[Record]{Items: items}
	case *Page[Change]:
		var items []Change
		if err := json.Unmarshal(head.Items, &items); err != nil {
			return ErrUnavailable
		}
		for i := range items {
			if !items[i].Record.Type.Valid() || (items[i].Op != ChangeUpsert && items[i].Op != ChangeDelete) {
				return ErrUnsupported
			}
			if err := fillRecordIdentity(items[i].Record.DeviceID, q.DeviceID); err != nil {
				return err
			}
			items[i].Record.DeviceID = q.DeviceID
			fillSnapshot(&items[i].Record.SnapshotAt, head.SnapshotAt)
		}
		*page = Page[Change]{Items: items}
	case *Page[WorkoutReport]:
		var items []WorkoutReport
		if err := json.Unmarshal(head.Items, &items); err != nil {
			return ErrUnavailable
		}
		for i := range items {
			if !validWorkoutID(items[i].ID) {
				return ErrUnavailable
			}
		}
		*page = Page[WorkoutReport]{Items: items}
	default:
		return ErrUnavailable
	}

	// The service finishes common fields too. The transport preserves explicit phone windows (a cursor continuation
	// may still be bound to its first page) and fills omitted identity/window fields from the verified route/request.
	setPageCommon(target, q.DeviceID, start, end, head)
	return nil
}

func setPageCommon(target any, deviceID string, start, end time.Time, head relayPageHead) {
	switch page := target.(type) {
	case *Page[Summary]:
		page.Version, page.DeviceID, page.Availability = ProtocolVersion, deviceID, AvailabilityReady
		page.Start, page.End, page.NextCursor = start, end, head.NextCursor
		page.HasMore, page.Source, page.SnapshotAt = head.HasMore, head.Source, head.SnapshotAt
		if page.Items == nil {
			page.Items = []Summary{}
		}
	case *Page[Record]:
		page.Version, page.DeviceID, page.Availability = ProtocolVersion, deviceID, AvailabilityReady
		page.Start, page.End, page.NextCursor = start, end, head.NextCursor
		page.HasMore, page.Source, page.SnapshotAt = head.HasMore, head.Source, head.SnapshotAt
		if page.Items == nil {
			page.Items = []Record{}
		}
	case *Page[Change]:
		page.Version, page.DeviceID, page.Availability = ProtocolVersion, deviceID, AvailabilityReady
		page.Start, page.End, page.NextCursor = start, end, head.NextCursor
		page.HasMore, page.Source, page.SnapshotAt = head.HasMore, head.Source, head.SnapshotAt
		if page.Items == nil {
			page.Items = []Change{}
		}
	case *Page[WorkoutReport]:
		page.Version, page.DeviceID, page.Availability = ProtocolVersion, deviceID, AvailabilityReady
		page.Start, page.End, page.NextCursor = start, end, head.NextCursor
		page.HasMore, page.Source, page.SnapshotAt = head.HasMore, head.Source, head.SnapshotAt
		if page.Items == nil {
			page.Items = []WorkoutReport{}
		}
	}
}

func fillRecordIdentity(reported, routed string) error {
	if reported != "" && reported != routed {
		return ErrDeviceMismatch
	}
	return nil
}

func fillSnapshot(target *time.Time, snapshot time.Time) {
	if target.IsZero() && !snapshot.IsZero() {
		*target = snapshot
	}
}

func checkRelayIdentity(target, deviceID, id string) error {
	if deviceID != "" && deviceID != target {
		return ErrDeviceMismatch
	}
	if id != "" && id != target {
		return ErrDeviceMismatch
	}
	return nil
}

func checkedProtocolVersions(protocolVersion, version *int, listed []int) ([]int, error) {
	if protocolVersion != nil && *protocolVersion != ProtocolVersion {
		return nil, ErrUnsupported
	}
	if version != nil && *version != ProtocolVersion {
		return nil, ErrUnsupported
	}
	if protocolVersion != nil && version != nil && *protocolVersion != *version {
		return nil, ErrUnsupported
	}
	for _, value := range listed {
		if value <= 0 {
			return nil, ErrUnsupported
		}
	}
	if len(listed) > 0 && !slices.Contains(listed, ProtocolVersion) {
		return nil, ErrUnsupported
	}
	versions := uniqueVersions(listed)
	if (protocolVersion != nil || version != nil) && !slices.Contains(versions, ProtocolVersion) {
		versions = append(versions, ProtocolVersion)
	}
	return versions, nil
}

func mergeProtocolVersions(current, response []int) []int {
	return uniqueVersions(append(append([]int(nil), current...), response...))
}

func uniqueVersions(values []int) []int {
	out := make([]int, 0, len(values))
	for _, value := range values {
		if value > 0 && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func parseRelayPermission(raw string) (Permission, error) {
	switch raw {
	case "":
		return PermissionUnknown, nil
	case string(PermissionGranted):
		return PermissionGranted, nil
	case string(PermissionDenied):
		return PermissionDenied, nil
	case string(PermissionUnknown):
		return PermissionUnknown, nil
	case "unavailable":
		// Locked Apple Health reports this instead of unknown/denied; availability carries the per-device state.
		return PermissionUnknown, nil
	default:
		return "", ErrUnavailable
	}
}

func parseRelayAvailability(raw string) (Availability, error) {
	if raw == "unavailable" {
		// Locked HealthKit and Harmony source failures are temporarily unavailable, not a malformed response.
		return AvailabilityUnknown, nil
	}
	state := Availability(raw)
	switch state {
	case AvailabilityReady, AvailabilityOffline, AvailabilityPermissionRequired, AvailabilityPermissionDenied,
		AvailabilityUnsupported, AvailabilityNoDevice, AvailabilityUnpaired, AvailabilityUnknown:
		return state, nil
	default:
		return "", ErrUnavailable
	}
}

func (t *RelayTransport) nowUTC() time.Time {
	if t.now != nil {
		return t.now().UTC()
	}
	return time.Now().UTC()
}

type relayCallOutcome struct {
	result wire.DeviceRelayCallResult
	err    error
}

func (t *RelayTransport) invoke(ctx context.Context, deviceID string, request relayRequest) (json.RawMessage, error) {
	if !validRoutingValue(deviceID, 128) {
		return nil, ErrNoDevice
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	callID, err := newRelayCallID()
	if err != nil {
		return nil, err
	}
	timeout := t.callTimeout
	if timeout <= 0 {
		timeout = defaultRelayCallTimeout
	}
	timeoutMS := int(timeout / time.Millisecond)
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeoutMS = max(1, int(remaining/time.Millisecond))
		}
	}
	callCtx := ctx
	cancelTimeout := func() {}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		cancelTimeout = cancel
	}
	defer cancelTimeout()

	params := wire.DeviceRelayCallParams{
		DeviceID: wire.DeviceRelayDeviceID(deviceID), Channel: RelayChannel, CallID: wire.DeviceRelayCallID(callID),
		TimeoutMs: timeoutMS, OriginBinding: &wire.DeviceRelayOriginRequest{Version: 1},
		Payload: wire.DeviceRelayPayload(payload),
	}
	outcome := make(chan relayCallOutcome, 1)
	go func() {
		result, callErr := t.hub.DeviceRelayCall(callCtx, params)
		outcome <- relayCallOutcome{result: result, err: callErr}
	}()
	select {
	case <-callCtx.Done():
		reason := "caller_cancelled"
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			reason = "timeout"
		}
		cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = t.hub.DeviceRelayCancel(cancelCtx, wire.DeviceRelayCancelParams{
			DeviceID: params.DeviceID, Channel: RelayChannel, CallID: params.CallID,
			OriginBinding: &wire.DeviceRelayOriginRequest{Version: 1}, Reason: reason,
		})
		return nil, callCtx.Err()
	case answer := <-outcome:
		if answer.err != nil {
			return nil, mapRelayHubError(answer.err)
		}
		result := answer.result
		if result.CallID != "" && string(result.CallID) != callID {
			return nil, ErrUnavailable
		}
		if result.DeviceID != "" && string(result.DeviceID) != deviceID {
			return nil, ErrDeviceMismatch
		}
		if result.Channel != "" && result.Channel != RelayChannel {
			return nil, ErrUnavailable
		}
		if !result.Ok {
			if result.Error == nil {
				return nil, ErrUnavailable
			}
			return nil, mapRelayCode(result.Error.Code, deviceID)
		}
		if len(result.Result) == 0 {
			return nil, ErrUnavailable
		}
		return json.RawMessage(result.Result), nil
	}
}

func newRelayCallID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "health-" + hex.EncodeToString(raw[:]), nil
}

func mapRelayHubError(err error) error {
	var coded *ext.Error
	if errors.As(err, &coded) {
		return mapRelayCode(coded.Code, "")
	}
	return err
}

func mapRelayCode(code, deviceID string) error {
	switch code {
	case "permission_denied":
		return &UnavailableError{DeviceID: deviceID, Availability: AvailabilityPermissionDenied}
	case "permission_required":
		return &UnavailableError{DeviceID: deviceID, Availability: AvailabilityPermissionRequired}
	case "device_not_found":
		return &UnavailableError{DeviceID: deviceID, Availability: AvailabilityUnpaired}
	case "device_offline", "assistant_offline", "device_disconnected":
		return &UnavailableError{DeviceID: deviceID, Availability: AvailabilityOffline}
	case "unsupported", "origin_binding_unsupported":
		return &UnavailableError{DeviceID: deviceID, Availability: AvailabilityUnsupported}
	case "origin_binding_required", "origin_binding_invalid", "origin_binding_expired", "origin_binding_stale",
		"origin_binding_unavailable":
		// Never downgrade a missing/stale installation origin to an unauthenticated call.
		return ErrUnverifiedCaller
	case "write_denied":
		return ErrWriteDenied
	case "invalid_params", "invalid_query":
		return ErrInvalidQuery
	case "cursor_expired":
		return ErrCursorExpired
	case "timeout", "busy", "unavailable", "cancelled", "channel_unavailable", "response_too_large":
		return ErrUnavailable
	default:
		return ErrUnavailable
	}
}
