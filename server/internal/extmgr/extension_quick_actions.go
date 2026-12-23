package extmgr

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Scoped quick actions reuse the existing shortcut route. Everything in this file is generic: the Manager decides
// who may call which declared action, binds short-lived tickets to the authenticated device and installation, and
// holds the plugin's answer to a snapshot/ticket/receipt shape. Business amounts, occurrences and receipts stay in
// the extension.

const (
	quickTicketTTL      = 5 * time.Minute
	quickSnapshotTTL    = 5 * time.Minute
	quickTicketMost     = 4096
	quickIntegerAbsMost = 1_000_000_000
)

var (
	errQuickDenied   = errors.New("quick action is not allowed for this device and declaration")
	errQuickRequest  = errors.New("invalid quick action request")
	errQuickTicket   = errors.New("quick action ticket is expired or does not match this call")
	errQuickConflict = errors.New("quick action operation was committed with different input")
	errQuickNotFound = errors.New("quick action receipt was not found")
	errQuickResult   = errors.New("extension returned an invalid quick action result")

	quickOperationPattern  = lazyre.New(`^[A-Za-z0-9._:-]{8,128}$`)
	quickOccurrencePattern = lazyre.New(`^[A-Za-z0-9._:-]{8,192}$`)
	quickOptionPattern     = lazyre.New(`^[A-Za-z0-9._:-]{1,64}$`)
	quickMetricIDPattern   = lazyre.New(`^[a-z][a-z0-9_]{0,31}$`)
)

// quickIdentity is the authenticated caller. It exists only when the hub's trusted headers produced the context
// principal; principalOf's missing-context full-role default is deliberately not used here.
type quickIdentity struct {
	device       string
	role         string
	hub          string
	source       string
	installation string
}

func quickCallerFromContext(ctx context.Context) (quickIdentity, error) {
	p, ok := ctx.Value(principalKey{}).(principal)
	if !ok || p.ID == "" || len(p.ID) > 128 || p.Hub == "" || p.Paired || p.Extension != "" {
		return quickIdentity{}, errQuickDenied
	}
	if p.Role != roleFull && p.Role != roleAnswer {
		return quickIdentity{}, errQuickDenied
	}
	return quickIdentity{device: p.ID, role: p.Role, hub: p.Hub}, nil
}

func quickInstallation(p *extension.Extension) string {
	// The same storage@installed-microsecond generation as extension installation bindings. Reinstalling the same
	// logical id gets a new value even when retained business data is still readable.
	scope := p.Record.StorageKey() + "@" + strconv.FormatInt(p.Record.InstalledAt.UTC().UnixMicro(), 10)
	if len(scope) <= 128 {
		return scope
	}
	sum := sha256.Sum256([]byte(scope))
	return hex.EncodeToString(sum[:])
}

func quickOwner(hub string) string {
	sum := sha256.Sum256([]byte("owner\x00" + hub))
	return hex.EncodeToString(sum[:])
}

// quickSource derives the entry surface from authenticated role and the presence of a notification occurrence.
// The X-Persona-Client hint is deliberately not used: a device token can set that header, while the hub verified
// the answer role. Full devices use the ordinary shortcut surface unless they present an occurrence.
func quickSource(role string, occurrence bool) string {
	if occurrence {
		return wire.QuickSourceNotification
	}
	if role == roleAnswer {
		return wire.QuickSourceWatch
	}
	return wire.QuickSourceShortcut
}

func quickApproved(p *extension.Extension) bool {
	return p != nil && p.Full != nil && p.Record.GrantedDigest != "" &&
		p.Record.GrantedDigest == extension.Digest(p.Full)
}

// quickAllowed is the single discovery and direct-call policy: current approved declaration, role audience and
// enabled effective contribution. Source is checked separately because discovery has no occurrence/client surface.
func quickAllowed(p *extension.Extension, sc extension.ShortcutItem, role string) bool {
	if sc.Quick == nil || !quickApproved(p) {
		return false
	}
	if sc.Quick.Audience == wire.QuickAudienceFull && role != roleFull {
		return false
	}
	return sc.Quick.Audience == wire.QuickAudienceAnswer || sc.Quick.Audience == wire.QuickAudienceFull
}

func quickSourceAllowed(q *wire.QuickActionSpec, source string) bool {
	return slices.Contains(q.Sources, source)
}

// validateQuickInput enforces the declaration's single input shape and bounds. The returned value is the canonical
// input the Manager forwards to the plugin and binds into a ticket.
func validateQuickInput(q *wire.QuickActionSpec, in *wire.QuickInput) (*wire.QuickInput, error) {
	switch q.InputKind {
	case wire.QuickInputKindNone:
		if in != nil && (in.OptionID != "" || in.Integer != nil || in.Text != "") {
			return nil, errQuickRequest
		}
		return nil, nil
	case wire.QuickInputKindOption:
		if in == nil || in.Integer != nil || in.Text != "" || !quickOptionPattern.MatchString(in.OptionID) {
			return nil, errQuickRequest
		}
		return &wire.QuickInput{OptionID: in.OptionID}, nil
	case wire.QuickInputKindInteger:
		if in == nil || in.Integer == nil || in.OptionID != "" || in.Text != "" {
			return nil, errQuickRequest
		}
		v := *in.Integer
		lo, hi := int64(-quickIntegerAbsMost), int64(quickIntegerAbsMost)
		if q.Min != nil {
			lo = int64(*q.Min)
		}
		if q.Max != nil {
			hi = int64(*q.Max)
		}
		if v < lo || v > hi {
			return nil, errQuickRequest
		}
		return &wire.QuickInput{Integer: &v}, nil
	case wire.QuickInputKindText:
		if in == nil || in.Integer != nil || in.OptionID != "" || in.Text == "" || !utf8.ValidString(in.Text) {
			return nil, errQuickRequest
		}
		if len(in.Text) > q.MaxTextBytes || strings.ContainsRune(in.Text, 0) {
			return nil, errQuickRequest
		}
		return &wire.QuickInput{Text: in.Text}, nil
	default:
		return nil, errQuickRequest
	}
}

func quickInputFingerprint(in *wire.QuickInput) string {
	raw, _ := json.Marshal(in)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func validQuickOperation(id wire.QuickOperationID) bool {
	return quickOperationPattern.MatchString(string(id))
}

type quickTicket struct {
	extension    string
	shortcut     string
	fingerprint  string
	installation string
	device       string
	role         string
	source       string
	operation    wire.QuickOperationID
	input        *wire.QuickInput
	occurrence   string
	epoch        uint64
	expires      time.Time
}

type quickTicketVault struct {
	mu      sync.Mutex
	byToken map[string]quickTicket
}

func (v *quickTicketVault) issue(now time.Time, t quickTicket) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	t.expires = now.Add(quickTicketTTL)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.byToken == nil {
		v.byToken = map[string]quickTicket{}
	}
	for k, old := range v.byToken {
		if !now.Before(old.expires) {
			delete(v.byToken, k)
		}
	}
	if len(v.byToken) >= quickTicketMost {
		return "", time.Time{}, errQuickTicket
	}
	v.byToken[token] = t
	return token, t.expires, nil
}

func (v *quickTicketVault) take(token string) (quickTicket, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	t, ok := v.byToken[token]
	if !ok {
		return quickTicket{}, false
	}
	if !time.Now().Before(t.expires) {
		delete(v.byToken, token)
		return quickTicket{}, false
	}
	return t, true
}

func (h *Manager) quickCall(ctx context.Context, p *extension.Extension, hp *hubExtension, sc extension.ShortcutItem,
	in wire.ShortcutRequest, identity quickIdentity) (wire.ShortcutResult, error) {
	var out wire.ShortcutResult
	q := in.Quick
	if q == nil || len(in.Values) != 0 {
		return out, localizedKind(errQuickRequest, "hub-extension_system.quick_request", nil)
	}
	if !quickAllowed(p, sc, identity.role) {
		return out, localizedKind(errQuickDenied, "hub-extension_system.quick_denied", nil)
	}
	if !h.healthFormalCallAllowed(ctx, p, false) {
		return out, localizedKind(errQuickDenied, "hub-extension_system.quick_denied", nil)
	}
	identity.source = quickSource(identity.role, q.OccurrenceRef != "")
	if q.Mode != wire.QuickModeSnapshot && !validQuickOperation(q.OperationID) {
		return out, localizedKind(errQuickRequest, "hub-extension_system.quick_operation", nil)
	}
	if q.OccurrenceRef != "" && !quickOccurrencePattern.MatchString(q.OccurrenceRef) {
		return out, localizedKind(errQuickRequest, "hub-extension_system.quick_occurrence", nil)
	}
	if q.Ticket != "" && (len(q.Ticket) < 16 || len(q.Ticket) > 256) {
		return out, localizedKind(errQuickRequest, "hub-extension_system.quick_ticket", nil)
	}

	identity.installation = quickInstallation(p)
	paramsQuick := &wire.QuickRequest{Mode: q.Mode, OperationID: q.OperationID, OccurrenceRef: q.OccurrenceRef}
	now := time.Now()
	var epoch uint64

	switch q.Mode {
	case wire.QuickModeSnapshot:
		if q.OperationID != "" || q.Ticket != "" || q.OccurrenceRef != "" || q.Input != nil {
			return out, quickBadFields()
		}
	case wire.QuickModePrepare:
		if q.Ticket != "" {
			return out, quickBadFields()
		}
		if sc.Quick.RequiresOccurrence && q.OccurrenceRef == "" {
			return out, localizedKind(errQuickTicket, "hub-extension_system.quick_occurrence", nil)
		}
		input, err := validateQuickInput(sc.Quick, q.Input)
		if err != nil {
			return out, localizedKind(errQuickRequest, "hub-extension_system.quick_input", nil)
		}
		paramsQuick.Input = input
		_, epoch = h.extensions.reg.SnapshotExactWithSettingsEpoch(p.Record.ID)
	case wire.QuickModeExecute:
		var input *wire.QuickInput
		if q.Input != nil || q.Ticket == "" {
			var err error
			input, err = validateQuickInput(sc.Quick, q.Input)
			if err != nil {
				return out, localizedKind(errQuickRequest, "hub-extension_system.quick_input", nil)
			}
		}
		if q.Ticket != "" {
			t, ok := h.extensions.quickTickets.take(q.Ticket)
			if sc.Quick.RequiresOccurrence && t.occurrence == "" {
				ok = false
			}
			if !ok || t.extension != p.Record.ID || t.shortcut != sc.ID ||
				t.fingerprint != extension.QuickActionFingerprint(sc) || t.installation != identity.installation ||
				t.device != identity.device || t.role != identity.role ||
				(t.source != wire.QuickSourceNotification && t.source != identity.source) ||
				t.operation != q.OperationID || (q.OccurrenceRef != "" && t.occurrence != q.OccurrenceRef) ||
				h.extensions.reg.SettingsMoved(p.Record.ID, t.epoch) {
				return out, localizedKind(errQuickTicket, "hub-extension_system.quick_ticket", nil)
			}
			if input != nil && quickInputFingerprint(input) != quickInputFingerprint(t.input) {
				return out, localizedKind(errQuickConflict, "hub-extension_system.quick_conflict", nil)
			}
			paramsQuick.Input = cloneQuickInput(t.input)
			paramsQuick.OccurrenceRef = t.occurrence
			identity.source = t.source
		} else {
			if identity.source != wire.QuickSourceNotification || q.OccurrenceRef == "" {
				return out, localizedKind(errQuickTicket, "hub-extension_system.quick_ticket", nil)
			}
			paramsQuick.Input = input
		}
	case wire.QuickModeReceipt:
		if q.Ticket != "" || q.Input != nil {
			return out, quickBadFields()
		}
	default:
		return out, quickBadFields()
	}
	if !quickSourceAllowed(sc.Quick, identity.source) {
		return out, localizedKind(errQuickDenied, "hub-extension_system.quick_source", nil)
	}

	paramsQuick.Caller = &wire.QuickCaller{
		DeviceID:     identity.device,
		Role:         identity.role,
		Source:       identity.source,
		Installation: identity.installation,
		Owner:        quickOwner(identity.hub),
	}

	var uiReq uiRequest
	if in.Context != nil {
		c := in.Context
		uiReq.Context.TZ, uiReq.Context.Locale, uiReq.Context.Platform, uiReq.Context.UIVersion = c.TZ, c.Locale, c.Platform, c.UIVersion
	}
	slot, _ := extension.Slot("widget")
	ctxParams := h.uiParams(extension.UIItem{ID: sc.ID, Placement: "widget"}, slot, uiReq)
	params := wire.ShortcutRunParams{
		Contribution: sc.ID, Values: map[string]string{}, Quick: paramsQuick,
		UIVersion: ctxParams.UIVersion, TZ: ctxParams.TZ, Locale: ctxParams.Locale, Platform: ctxParams.Platform,
	}
	cctx, cancel := context.WithTimeout(ctx, uiTimeout)
	defer cancel()
	out, err := buswire.Call(cctx, hp.proc, extwire.ShortcutRunMethod, params)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			switch re.Code {
			case "permission_denied":
				return wire.ShortcutResult{}, localizedKind(errQuickDenied, "hub-extension_system.quick_denied", nil)
			case "invalid", "invalid_params":
				return wire.ShortcutResult{}, localizedKind(errQuickRequest, "hub-extension_system.quick_input", nil)
			case "conflict":
				return wire.ShortcutResult{}, localizedKind(errQuickConflict, "hub-extension_system.quick_conflict", nil)
			case "not_found":
				return wire.ShortcutResult{}, localizedKind(errQuickNotFound, "hub-extension_system.quick_not_found", nil)
			}
			return wire.ShortcutResult{}, errors.New(re.Message)
		}
		return wire.ShortcutResult{}, err
	}
	if out.Text != "" || out.View != nil {
		return wire.ShortcutResult{}, errQuickResult
	}
	result := out.Quick
	if result == nil {
		if q.Mode == wire.QuickModePrepare {
			result = &wire.QuickResult{}
		} else {
			return wire.ShortcutResult{}, errQuickResult
		}
	}
	switch q.Mode {
	case wire.QuickModeSnapshot:
		if result.Ticket != nil || result.Receipt != nil || result.Snapshot == nil {
			return wire.ShortcutResult{}, errQuickResult
		}
		capQuickSnapshot(result.Snapshot, time.Now())
	case wire.QuickModePrepare:
		if result.Snapshot != nil || result.Receipt != nil {
			return wire.ShortcutResult{}, errQuickResult
		}
		token, expires, err := h.extensions.quickTickets.issue(now, quickTicket{
			extension: p.Record.ID, shortcut: sc.ID, fingerprint: extension.QuickActionFingerprint(sc),
			installation: identity.installation, device: identity.device, role: identity.role, source: identity.source,
			operation: q.OperationID, input: cloneQuickInput(paramsQuick.Input),
			occurrence: q.OccurrenceRef, epoch: epoch,
		})
		if err != nil {
			return wire.ShortcutResult{}, err
		}
		result.Ticket = &wire.QuickTicket{Token: token, ExpiresAt: expires}
	case wire.QuickModeExecute, wire.QuickModeReceipt:
		if result.Snapshot != nil || result.Ticket != nil || result.Receipt == nil {
			return wire.ShortcutResult{}, errQuickResult
		}
		r := result.Receipt
		if r.OperationID != q.OperationID || r.ReceiptID == "" || len(r.ReceiptID) > 128 ||
			!slices.Contains(wire.QuickReceiptStatuses, r.Status) || r.ConfirmedAt.IsZero() {
			return wire.ShortcutResult{}, errQuickResult
		}
		if len(r.Message) > 200 {
			r.Message = r.Message[:200]
		}
	}
	out.Quick = result
	return out, nil
}

func quickBadFields() error {
	return localizedKind(errQuickRequest, "hub-extension_system.quick_fields", nil)
}

func cloneQuickInput(in *wire.QuickInput) *wire.QuickInput {
	if in == nil {
		return nil
	}
	out := *in
	if in.Integer != nil {
		v := *in.Integer
		out.Integer = &v
	}
	return &out
}

func capQuickSnapshot(s *wire.QuickSnapshot, now time.Time) {
	if s.ObservedAt.IsZero() {
		s.ObservedAt = now
	}
	maxUntil := now.Add(quickSnapshotTTL)
	if s.ValidUntil.IsZero() || s.ValidUntil.After(maxUntil) {
		s.ValidUntil = maxUntil
	}
	if !s.DayEnd.IsZero() && s.ValidUntil.After(s.DayEnd) {
		s.ValidUntil = s.DayEnd
	}
	if s.Metrics == nil {
		s.Metrics = []wire.QuickMetric{}
	}
	if s.Options == nil {
		s.Options = []wire.QuickOption{}
	}
	if len(s.Metrics) > 32 {
		s.Metrics = s.Metrics[:32]
	}
	if len(s.Options) > 16 {
		s.Options = s.Options[:16]
	}
	metrics := s.Metrics[:0]
	for _, m := range s.Metrics {
		if quickMetricIDPattern.MatchString(m.ID) && m.Unit != "" && len(m.Unit) <= 16 && m.Scale >= 0 && m.Scale <= 8 {
			metrics = append(metrics, m)
		}
	}
	s.Metrics = metrics
	options := s.Options[:0]
	for _, o := range s.Options {
		if quickOptionPattern.MatchString(o.ID) && o.Label != "" && utf8.RuneCountInString(o.Label) <= 40 {
			options = append(options, o)
		}
	}
	s.Options = options
}
