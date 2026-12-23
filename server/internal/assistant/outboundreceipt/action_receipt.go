package outboundreceipt

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	ActionIDPrefix          = "obe_"
	actionIDBytes           = 16
	DefaultLedgerCapacity   = 512
	DefaultBreakerThreshold = 5
	DefaultBreakerWindow    = 15 * time.Minute
	DefaultBreakerCooldown  = 10 * time.Minute
	DefaultBreakerProbeTTL  = 45 * time.Second
	maxReceiptWarnings      = 8
	maxReceiptWarningRunes  = 200
)

// NewActionID allocates an opaque pre-skip action_id ("obe_" + 32 lowercase hex chars).
func NewActionID() string {
	var buf [actionIDBytes]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return ""
	}
	return ActionIDPrefix + hex.EncodeToString(buf[:])
}

// HashPayload returns the canonical SHA-256 hex digest of LF-normalized text, or "" if empty.
func HashPayload(text string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if strings.TrimSpace(norm) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// --- Closed Enums (zero named primitives per domainrules) ---

const (
	audienceInvalid uint8 = iota
	audienceExternalHuman
	audienceSelf
	audienceBot
	audienceUnknown
)

type RecipientAudience struct{ value uint8 }

var (
	AudienceExternalHuman = RecipientAudience{value: audienceExternalHuman}
	AudienceSelf          = RecipientAudience{value: audienceSelf}
	AudienceBot           = RecipientAudience{value: audienceBot}
	AudienceUnknown       = RecipientAudience{value: audienceUnknown}
)

var recipientAudienceNames = [...]string{
	audienceExternalHuman: "external_human",
	audienceSelf:          "self",
	audienceBot:           "bot",
	audienceUnknown:       "unknown",
}

func (a RecipientAudience) Valid() bool {
	return a.value >= audienceExternalHuman && a.value <= audienceUnknown
}
func (a RecipientAudience) String() string {
	if !a.Valid() {
		return ""
	}
	return recipientAudienceNames[a.value]
}

const (
	eligInvalid uint8 = iota
	eligEligible
	eligSkippedModeOff
	eligSkippedSelfChat
	eligSkippedBotChat
	eligSkippedVerbatim
	eligSkippedBreakerOpen
	eligSkippedNoModel
	eligSkippedOther
)

type EligibilityOutcome struct{ value uint8 }

var (
	EligibilityEligible           = EligibilityOutcome{value: eligEligible}
	EligibilitySkippedModeOff     = EligibilityOutcome{value: eligSkippedModeOff}
	EligibilitySkippedSelfChat    = EligibilityOutcome{value: eligSkippedSelfChat}
	EligibilitySkippedBotChat     = EligibilityOutcome{value: eligSkippedBotChat}
	EligibilitySkippedVerbatim    = EligibilityOutcome{value: eligSkippedVerbatim}
	EligibilitySkippedBreakerOpen = EligibilityOutcome{value: eligSkippedBreakerOpen}
	EligibilitySkippedNoModel     = EligibilityOutcome{value: eligSkippedNoModel}
	EligibilitySkippedOther       = EligibilityOutcome{value: eligSkippedOther}
)

var eligibilityNames = [...]string{
	eligEligible:           "eligible",
	eligSkippedModeOff:     "skipped_mode_off",
	eligSkippedSelfChat:    "skipped_self_chat",
	eligSkippedBotChat:     "skipped_bot_chat",
	eligSkippedVerbatim:    "skipped_verbatim",
	eligSkippedBreakerOpen: "skipped_breaker_open",
	eligSkippedNoModel:     "skipped_no_model",
	eligSkippedOther:       "skipped_other",
}

func (e EligibilityOutcome) Valid() bool {
	return e.value >= eligEligible && e.value <= eligSkippedOther
}
func (e EligibilityOutcome) String() string {
	if !e.Valid() {
		return ""
	}
	return eligibilityNames[e.value]
}

const (
	callInvalid uint8 = iota
	callNone
	callOK
	callTimeout
	callError
	callTruncated
)

type CallOutcome struct{ value uint8 }

var (
	CallNone      = CallOutcome{value: callNone}
	CallOK        = CallOutcome{value: callOK}
	CallTimeout   = CallOutcome{value: callTimeout}
	CallError     = CallOutcome{value: callError}
	CallTruncated = CallOutcome{value: callTruncated}
)

var callOutcomeNames = [...]string{
	callNone:      "none",
	callOK:        "ok",
	callTimeout:   "timeout",
	callError:     "error",
	callTruncated: "truncated",
}

func (c CallOutcome) Valid() bool { return c.value >= callNone && c.value <= callTruncated }
func (c CallOutcome) String() string {
	if !c.Valid() {
		return ""
	}
	return callOutcomeNames[c.value]
}

const (
	airlockInvalid uint8 = iota
	airlockNone
	airlockPassed
	airlockRejectedFabricatedURL
	airlockRejectedMentionOrSlot
	airlockRejectedBudgetOrControl
	airlockDegradedPlain
)

type AirlockOutcome struct{ value uint8 }

var (
	AirlockNone                    = AirlockOutcome{value: airlockNone}
	AirlockPassed                  = AirlockOutcome{value: airlockPassed}
	AirlockRejectedFabricatedURL   = AirlockOutcome{value: airlockRejectedFabricatedURL}
	AirlockRejectedMentionOrSlot   = AirlockOutcome{value: airlockRejectedMentionOrSlot}
	AirlockRejectedBudgetOrControl = AirlockOutcome{value: airlockRejectedBudgetOrControl}
	AirlockDegradedPlain           = AirlockOutcome{value: airlockDegradedPlain}
)

var airlockOutcomeNames = [...]string{
	airlockNone:                    "none",
	airlockPassed:                  "passed",
	airlockRejectedFabricatedURL:   "rejected_fabricated_url",
	airlockRejectedMentionOrSlot:   "rejected_mention_or_slot",
	airlockRejectedBudgetOrControl: "rejected_budget_or_control",
	airlockDegradedPlain:           "degraded_plain",
}

func (a AirlockOutcome) Valid() bool {
	return a.value >= airlockNone && a.value <= airlockDegradedPlain
}
func (a AirlockOutcome) String() string {
	if !a.Valid() {
		return ""
	}
	return airlockOutcomeNames[a.value]
}

const (
	resInvalid uint8 = iota
	resPending
	resAllowedUnedited
	resAllowedEdited
	resAllowedIdentitySwitched
	resDeclined
	resWithdrawn
	resExpired
)

type UserResolution struct{ value uint8 }

var (
	ResolutionPending                 = UserResolution{value: resPending}
	ResolutionAllowedUnedited         = UserResolution{value: resAllowedUnedited}
	ResolutionAllowedEdited           = UserResolution{value: resAllowedEdited}
	ResolutionAllowedIdentitySwitched = UserResolution{value: resAllowedIdentitySwitched}
	ResolutionDeclined                = UserResolution{value: resDeclined}
	ResolutionWithdrawn               = UserResolution{value: resWithdrawn}
	ResolutionExpired                 = UserResolution{value: resExpired}
)

var userResolutionNames = [...]string{
	resPending:                 "pending",
	resAllowedUnedited:         "allowed_unedited",
	resAllowedEdited:           "allowed_edited",
	resAllowedIdentitySwitched: "allowed_identity_switched",
	resDeclined:                "declined",
	resWithdrawn:               "withdrawn",
	resExpired:                 "expired",
}

func (u UserResolution) Valid() bool { return u.value >= resPending && u.value <= resExpired }
func (u UserResolution) String() string {
	if !u.Valid() {
		return ""
	}
	return userResolutionNames[u.value]
}

const (
	platInvalid uint8 = iota
	platNone
	platSent
	platAlreadyDelivered
	platRefused
	platUnavailable
	platUnknown
	platUncoveredBypass
)

type PlatformOutcome struct{ value uint8 }

var (
	PlatformNone             = PlatformOutcome{value: platNone}
	PlatformSent             = PlatformOutcome{value: platSent}
	PlatformAlreadyDelivered = PlatformOutcome{value: platAlreadyDelivered}
	PlatformRefused          = PlatformOutcome{value: platRefused}
	PlatformUnavailable      = PlatformOutcome{value: platUnavailable}
	PlatformUnknown          = PlatformOutcome{value: platUnknown}
	PlatformUncoveredBypass  = PlatformOutcome{value: platUncoveredBypass}
)

var platformOutcomeNames = [...]string{
	platNone:             "none",
	platSent:             "sent",
	platAlreadyDelivered: "already_delivered",
	platRefused:          "refused",
	platUnavailable:      "unavailable",
	platUnknown:          "unknown",
	platUncoveredBypass:  "uncovered_bypass",
}

func (p PlatformOutcome) Valid() bool {
	return p.value >= platNone && p.value <= platUncoveredBypass
}
func (p PlatformOutcome) String() string {
	if !p.Valid() {
		return ""
	}
	return platformOutcomeNames[p.value]
}

const (
	breakerInvalid uint8 = iota
	breakerClosed
	breakerOpen
	breakerHalfOpen
)

type BreakerState struct{ value uint8 }

var (
	BreakerClosed   = BreakerState{value: breakerClosed}
	BreakerOpen     = BreakerState{value: breakerOpen}
	BreakerHalfOpen = BreakerState{value: breakerHalfOpen}
)

var breakerStateNames = [...]string{
	breakerClosed:   "closed",
	breakerOpen:     "open",
	breakerHalfOpen: "half_open",
}

func (b BreakerState) Valid() bool { return b.value >= breakerClosed && b.value <= breakerHalfOpen }
func (b BreakerState) String() string {
	if !b.Valid() {
		return ""
	}
	return breakerStateNames[b.value]
}

// --- Value Records ---

type ModelCallRecord struct {
	modelCalled     bool
	modelName       string
	inputTokens     int
	outputTokens    int
	latencyMS       int64
	callOutcome     CallOutcome
	candidateHash   string
	airlockOutcome  AirlockOutcome
	preSendWarnings []string
}

func NewModelCallRecord(
	modelCalled bool,
	modelName string,
	inputTokens, outputTokens int,
	latencyMS int64,
	callOutcome CallOutcome,
	candidateHash string,
	airlockOutcome AirlockOutcome,
	preSendWarnings ...string,
) ModelCallRecord {
	if !callOutcome.Valid() {
		callOutcome = CallNone
	}
	if !airlockOutcome.Valid() {
		airlockOutcome = AirlockNone
	}
	return ModelCallRecord{
		modelCalled:     modelCalled,
		modelName:       strings.TrimSpace(modelName),
		inputTokens:     max(0, inputTokens),
		outputTokens:    max(0, outputTokens),
		latencyMS:       max(int64(0), latencyMS),
		callOutcome:     callOutcome,
		candidateHash:   strings.TrimSpace(candidateHash),
		airlockOutcome:  airlockOutcome,
		preSendWarnings: boundReceiptWarnings(preSendWarnings),
	}
}

type ActionReceipt struct {
	actionToken         string
	channel             string
	origin              string
	audience            RecipientAudience
	coveredByPrimitive  bool
	eligibility         EligibilityOutcome
	modelCalled         bool
	modelName           string
	inputTokens         int
	outputTokens        int
	latencyMS           int64
	callOutcome         CallOutcome
	candidateHash       string
	airlockOutcome      AirlockOutcome
	preSendWarnings     []string
	renderedCardHash    string
	composedAdopted     bool
	userResolution      UserResolution
	approvedPayloadHash string
	sentPayloadHash     string
	platformOutcome     PlatformOutcome
	createdAt           time.Time
	updatedAt           time.Time
	breakerAccounted    bool
	cliObserveClaimed   bool
}

func (r ActionReceipt) ActionID() string                     { return r.actionToken }
func (r ActionReceipt) Channel() string                      { return r.channel }
func (r ActionReceipt) Origin() string                       { return r.origin }
func (r ActionReceipt) RecipientAudience() RecipientAudience { return r.audience }
func (r ActionReceipt) CoveredByPrimitive() bool             { return r.coveredByPrimitive }
func (r ActionReceipt) EligibilityOutcome() EligibilityOutcome {
	return r.eligibility
}
func (r ActionReceipt) ModelCalled() bool                { return r.modelCalled }
func (r ActionReceipt) ModelName() string                { return r.modelName }
func (r ActionReceipt) InputTokens() int                 { return r.inputTokens }
func (r ActionReceipt) OutputTokens() int                { return r.outputTokens }
func (r ActionReceipt) LatencyMS() int64                 { return r.latencyMS }
func (r ActionReceipt) CallOutcome() CallOutcome         { return r.callOutcome }
func (r ActionReceipt) CandidateHash() string            { return r.candidateHash }
func (r ActionReceipt) AirlockOutcome() AirlockOutcome   { return r.airlockOutcome }
func (r ActionReceipt) PreSendWarnings() []string        { return slices.Clone(r.preSendWarnings) }
func (r ActionReceipt) RenderedCardHash() string         { return r.renderedCardHash }
func (r ActionReceipt) ComposedAdopted() bool            { return r.composedAdopted }
func (r ActionReceipt) UserResolution() UserResolution   { return r.userResolution }
func (r ActionReceipt) ApprovedPayloadHash() string      { return r.approvedPayloadHash }
func (r ActionReceipt) SentPayloadHash() string          { return r.sentPayloadHash }
func (r ActionReceipt) PlatformOutcome() PlatformOutcome { return r.platformOutcome }
func (r ActionReceipt) CreatedAt() time.Time             { return r.createdAt }
func (r ActionReceipt) UpdatedAt() time.Time             { return r.updatedAt }
func (r ActionReceipt) BreakerAccounted() bool           { return r.breakerAccounted }

type actionReceiptSnapshot struct {
	Action              string   `json:"action_id"`
	Channel             string   `json:"channel,omitempty"`
	Origin              string   `json:"origin,omitempty"`
	Audience            string   `json:"recipient_audience,omitempty"`
	CoveredByPrimitive  bool     `json:"covered_by_primitive"`
	Eligibility         string   `json:"eligibility_outcome,omitempty"`
	ModelCalled         bool     `json:"model_called"`
	ModelName           string   `json:"model_name,omitempty"`
	InputTokens         int      `json:"input_tokens,omitempty"`
	OutputTokens        int      `json:"output_tokens,omitempty"`
	LatencyMS           int64    `json:"latency_ms,omitempty"`
	CallOutcome         string   `json:"call_outcome,omitempty"`
	CandidateHash       string   `json:"candidate_hash,omitempty"`
	Airlock             string   `json:"airlock_outcome,omitempty"`
	PreSendWarnings     []string `json:"pre_send_warnings,omitempty"`
	RenderedCardHash    string   `json:"rendered_card_hash,omitempty"`
	ComposedAdopted     bool     `json:"composed_adopted"`
	Resolution          string   `json:"user_resolution,omitempty"`
	ApprovedPayloadHash string   `json:"approved_payload_hash,omitempty"`
	SentPayloadHash     string   `json:"sent_payload_hash,omitempty"`
	Platform            string   `json:"platform_outcome,omitempty"`
	CreatedAt           string   `json:"created_at,omitempty"`
	UpdatedAt           string   `json:"updated_at,omitempty"`
}

// SnapshotJSON encodes a zero-PII diagnostic snapshot of r (hashes and closed enums only).
func (r ActionReceipt) SnapshotJSON() ([]byte, error) {
	snap := actionReceiptSnapshot{
		Action: r.actionToken, Channel: r.channel, Origin: r.origin,
		Audience: r.audience.String(), CoveredByPrimitive: r.coveredByPrimitive,
		Eligibility: r.eligibility.String(), ModelCalled: r.modelCalled,
		ModelName: r.modelName, InputTokens: r.inputTokens, OutputTokens: r.outputTokens,
		LatencyMS: r.latencyMS, CallOutcome: r.callOutcome.String(),
		CandidateHash: r.candidateHash, Airlock: r.airlockOutcome.String(),
		PreSendWarnings:  slices.Clone(r.preSendWarnings),
		RenderedCardHash: r.renderedCardHash, ComposedAdopted: r.composedAdopted,
		Resolution: r.userResolution.String(), ApprovedPayloadHash: r.approvedPayloadHash,
		SentPayloadHash: r.sentPayloadHash, Platform: r.platformOutcome.String(),
	}
	if !r.createdAt.IsZero() {
		snap.CreatedAt = r.createdAt.UTC().Format(time.RFC3339)
	}
	if !r.updatedAt.IsZero() {
		snap.UpdatedAt = r.updatedAt.UTC().Format(time.RFC3339)
	}
	return json.Marshal(snap)
}

type CoverageSnapshot struct {
	totalEligibleExternal int
	coveredCount          int
	uncoveredBypassCount  int
	paidModelCalls        int
	renderedComposedCount int
	paidZeroRenderCount   int
	breakerState          BreakerState
}

func (s CoverageSnapshot) TotalEligibleExternal() int { return s.totalEligibleExternal }
func (s CoverageSnapshot) CoveredCount() int          { return s.coveredCount }
func (s CoverageSnapshot) UncoveredBypassCount() int  { return s.uncoveredBypassCount }
func (s CoverageSnapshot) PaidModelCalls() int        { return s.paidModelCalls }
func (s CoverageSnapshot) RenderedComposedCount() int { return s.renderedComposedCount }
func (s CoverageSnapshot) PaidZeroRenderCount() int   { return s.paidZeroRenderCount }
func (s CoverageSnapshot) BreakerState() BreakerState { return s.breakerState }

// CoverageRatio returns CoveredCount / TotalEligibleExternal, or 0 when TotalEligibleExternal <= 0.
func (s CoverageSnapshot) CoverageRatio() float64 {
	if s.totalEligibleExternal <= 0 {
		return 0
	}
	return float64(s.coveredCount) / float64(s.totalEligibleExternal)
}

// --- Bounded Ring Ledger + Paid-Gen-Zero-Render Auto Circuit Breaker ---

type LedgerOption func(*ActionLedger)

func WithLedgerCapacity(n int) LedgerOption {
	return func(l *ActionLedger) {
		if n > 0 {
			l.capacity = n
		}
	}
}

func WithLedgerClock(now func() time.Time) LedgerOption {
	return func(l *ActionLedger) {
		if now != nil {
			l.now = now
		}
	}
}

func WithBreakerThreshold(n int) LedgerOption {
	return func(l *ActionLedger) {
		if n > 0 {
			l.threshold = n
		}
	}
}

func WithBreakerWindow(d time.Duration) LedgerOption {
	return func(l *ActionLedger) {
		if d > 0 {
			l.window = d
		}
	}
}

func WithBreakerCooldown(d time.Duration) LedgerOption {
	return func(l *ActionLedger) {
		if d > 0 {
			l.cooldown = d
		}
	}
}

func WithBreakerProbeTTL(d time.Duration) LedgerOption {
	return func(l *ActionLedger) {
		if d > 0 {
			l.probeTTL = d
		}
	}
}

func WithBreakerLogf(logf func(string, ...any)) LedgerOption {
	return func(l *ActionLedger) { l.logf = logf }
}

type ActionLedger struct {
	mu              sync.Mutex
	capacity        int
	slots           []ActionReceipt
	index           map[string]int
	head            int
	count           int
	now             func() time.Time
	threshold       int
	window          time.Duration
	cooldown        time.Duration
	probeTTL        time.Duration
	logf            func(string, ...any)
	breakerState    BreakerState
	openUntil       time.Time
	probeInFlight   bool
	probeAction     string
	probeDeadline   time.Time
	zeroRenderTimes []time.Time
}

func NewActionLedger(opts ...LedgerOption) *ActionLedger {
	l := &ActionLedger{
		capacity:     DefaultLedgerCapacity,
		now:          time.Now,
		threshold:    DefaultBreakerThreshold,
		window:       DefaultBreakerWindow,
		cooldown:     DefaultBreakerCooldown,
		probeTTL:     DefaultBreakerProbeTTL,
		breakerState: BreakerClosed,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}
	l.slots = make([]ActionReceipt, l.capacity)
	l.index = make(map[string]int, l.capacity)
	return l
}

func (l *ActionLedger) nowTime() time.Time {
	if l != nil && l.now != nil {
		return l.now().UTC()
	}
	return time.Now().UTC()
}

// BeginAction allocates or registers a pre-skip action_id BEFORE any eligibility/skip decision.
func (l *ActionLedger) BeginAction(
	actionID, channel, origin string,
	audience RecipientAudience,
	coveredByPrimitive bool,
	eligibility EligibilityOutcome,
) string {
	id := strings.TrimSpace(actionID)
	if id == "" {
		id = NewActionID()
	}
	if l == nil || id == "" {
		return id
	}
	if !audience.Valid() {
		audience = AudienceUnknown
	}
	if !eligibility.Valid() {
		eligibility = EligibilitySkippedOther
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	if idx, exists := l.index[id]; exists {
		rec := &l.slots[idx]
		if ch := strings.TrimSpace(channel); ch != "" {
			rec.channel = ch
		}
		if orig := strings.TrimSpace(origin); orig != "" {
			rec.origin = orig
		}
		rec.audience = audience
		rec.coveredByPrimitive = coveredByPrimitive
		rec.eligibility = eligibility
		rec.updatedAt = now
		return id
	}
	rec := ActionReceipt{
		actionToken:        id,
		channel:            strings.TrimSpace(channel),
		origin:             strings.TrimSpace(origin),
		audience:           audience,
		coveredByPrimitive: coveredByPrimitive,
		eligibility:        eligibility,
		callOutcome:        CallNone,
		airlockOutcome:     AirlockNone,
		userResolution:     ResolutionPending,
		platformOutcome:    PlatformNone,
		createdAt:          now,
		updatedAt:          now,
	}
	l.insertLocked(rec)
	return id
}

func (l *ActionLedger) insertLocked(rec ActionReceipt) int {
	var pos int
	if l.count < l.capacity {
		pos = (l.head + l.count) % l.capacity
		l.count++
	} else {
		pos = l.head
		if evicted := l.slots[pos].actionToken; evicted != "" {
			delete(l.index, evicted)
		}
		l.head = (l.head + 1) % l.capacity
	}
	l.slots[pos] = rec
	l.index[rec.actionToken] = pos
	return pos
}

func (l *ActionLedger) ensureLocked(actionID string, now time.Time) *ActionReceipt {
	id := strings.TrimSpace(actionID)
	if id == "" {
		return nil
	}
	if idx, ok := l.index[id]; ok {
		return &l.slots[idx]
	}
	pos := l.insertLocked(ActionReceipt{
		actionToken:     id,
		audience:        AudienceUnknown,
		eligibility:     EligibilitySkippedOther,
		callOutcome:     CallNone,
		airlockOutcome:  AirlockNone,
		userResolution:  ResolutionPending,
		platformOutcome: PlatformNone,
		createdAt:       now,
		updatedAt:       now,
	})
	return &l.slots[pos]
}

// UpdateEligibility refines audience, coverage, and eligibility once routing resolves.
func (l *ActionLedger) UpdateEligibility(
	actionID, channel, origin string,
	audience RecipientAudience,
	coveredByPrimitive bool,
	eligibility EligibilityOutcome,
) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := l.ensureLocked(actionID, now)
	if rec == nil {
		return
	}
	if ch := strings.TrimSpace(channel); ch != "" {
		rec.channel = ch
	}
	if orig := strings.TrimSpace(origin); orig != "" {
		rec.origin = orig
	}
	if audience.Valid() {
		rec.audience = audience
	}
	rec.coveredByPrimitive = coveredByPrimitive
	if eligibility.Valid() {
		rec.eligibility = eligibility
	}
	rec.updatedAt = now
}

// AllowPaidGeneration gates paid LLM calls through the paid-gen-zero-render auto circuit breaker,
// binding half-open probes to actionID with a bounded TTL so hung or panicked callers cannot wedge
// the process breaker permanently.
func (l *ActionLedger) AllowPaidGeneration(actionID string, now time.Time) bool {
	if l == nil {
		return true
	}
	if now.IsZero() {
		now = l.nowTime()
	}
	id := strings.TrimSpace(actionID)
	var logf func(string, ...any)
	var warnMsg string
	var warnArgs []any
	allowed := true

	l.mu.Lock()
	l.pruneZeroRenderLocked(now)
	switch l.breakerState {
	case BreakerClosed:
		allowed = true
	case BreakerOpen:
		if now.Before(l.openUntil) || !l.canAdmitHalfOpenProbeLocked(id) {
			allowed = false
		} else {
			l.breakerState = BreakerHalfOpen
			l.probeInFlight = true
			l.probeAction = id
			l.probeDeadline = now.Add(l.probeTTL)
			allowed = true
		}
	case BreakerHalfOpen:
		if l.probeInFlight && now.Before(l.probeDeadline) {
			allowed = false
		} else if l.probeInFlight {
			// Active probe exceeded probeTTL without settling: re-open breaker cleanly.
			l.breakerState = BreakerOpen
			l.openUntil = now.Add(l.cooldown)
			l.probeInFlight = false
			l.probeAction = ""
			l.probeDeadline = time.Time{}
			logf = l.logf
			warnMsg = "outboundreceipt: half-open probe timed out after %s; breaker re-opened for %s"
			warnArgs = []any{l.probeTTL, l.cooldown}
			allowed = false
		} else if !l.canAdmitHalfOpenProbeLocked(id) {
			allowed = false
		} else {
			l.probeInFlight = true
			l.probeAction = id
			l.probeDeadline = now.Add(l.probeTTL)
			allowed = true
		}
	default:
		allowed = true
	}
	l.mu.Unlock()

	if logf != nil && warnMsg != "" {
		logf(warnMsg, warnArgs...)
	}
	return allowed
}

// ReleaseProbe settles or releases a half-open probe bound to actionID (for example when a user
// withdraws a composing card or a caller panics before RecordModelCall). When countFailure is false,
// the half-open slot is freed without counting a paid-gen-zero-render failure; when countFailure is
// true, it is accounted as a failure even if actionID was evicted from the ring buffer.
func (l *ActionLedger) ReleaseProbe(actionID string, countFailure bool) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	id := strings.TrimSpace(actionID)
	now := l.nowTime()
	var logf func(string, ...any)
	var warnMsg string
	var warnArgs []any

	l.mu.Lock()
	if !countFailure {
		if l.breakerState == BreakerHalfOpen && l.probeInFlight && l.probeAction != "" && l.probeAction == id {
			l.probeInFlight = false
			l.probeAction = ""
			l.probeDeadline = time.Time{}
		}
		if idx, ok := l.index[id]; ok {
			l.slots[idx].breakerAccounted = true
			l.slots[idx].updatedAt = now
		}
	} else {
		needAccount := false
		if idx, ok := l.index[id]; ok {
			rec := &l.slots[idx]
			if !rec.breakerAccounted {
				rec.breakerAccounted = true
				rec.updatedAt = now
				needAccount = true
			}
		} else if l.breakerState == BreakerHalfOpen && l.probeInFlight && l.probeAction == id {
			needAccount = true
		}
		if needAccount {
			logf, warnMsg, warnArgs = l.accountBreakerLocked(id, false, now)
		}
	}
	l.mu.Unlock()

	if logf != nil && warnMsg != "" {
		logf(warnMsg, warnArgs...)
	}
}

// RecordModelCall stamps model call metrics, candidate hash, airlock outcome, and pre-send warnings.
func (l *ActionLedger) RecordModelCall(actionID string, call ModelCallRecord) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	id := strings.TrimSpace(actionID)
	now := l.nowTime()
	var logf func(string, ...any)
	var warnMsg string
	var warnArgs []any

	l.mu.Lock()
	rec := l.ensureLocked(id, now)
	if rec != nil {
		rec.modelCalled = call.modelCalled
		rec.modelName = call.modelName
		rec.inputTokens = call.inputTokens
		rec.outputTokens = call.outputTokens
		rec.latencyMS = call.latencyMS
		rec.callOutcome = call.callOutcome
		rec.candidateHash = call.candidateHash
		rec.airlockOutcome = call.airlockOutcome
		rec.preSendWarnings = slices.Clone(call.preSendWarnings)
		rec.updatedAt = now
		if rec.modelCalled && !rec.breakerAccounted && (rec.callOutcome != CallOK || rec.airlockOutcome != AirlockPassed) {
			logf, warnMsg, warnArgs = l.accountBreakerLocked(id, false, now)
			rec.breakerAccounted = true
		}
	}
	l.mu.Unlock()

	if logf != nil && warnMsg != "" {
		logf(warnMsg, warnArgs...)
	}
}

// RecordRenderedCard stamps the actual announced card hash ONLY from the card/suggestion publisher.
// ComposedAdopted becomes true strictly when RenderedCardHash == CandidateHash and airlock passed.
func (l *ActionLedger) RecordRenderedCard(actionID, renderedCardHash string) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	id := strings.TrimSpace(actionID)
	now := l.nowTime()
	var logf func(string, ...any)
	var warnMsg string
	var warnArgs []any

	l.mu.Lock()
	if idx, exists := l.index[id]; exists {
		rec := &l.slots[idx]
		rec.renderedCardHash = strings.TrimSpace(renderedCardHash)
		rec.composedAdopted = rec.renderedCardHash != "" &&
			rec.candidateHash != "" &&
			rec.renderedCardHash == rec.candidateHash &&
			rec.airlockOutcome == AirlockPassed
		rec.updatedAt = now
		if rec.modelCalled && !rec.breakerAccounted {
			logf, warnMsg, warnArgs = l.accountBreakerLocked(id, rec.composedAdopted, now)
			rec.breakerAccounted = true
		}
	} else {
		rec := l.ensureLocked(id, now)
		if rec != nil {
			rec.renderedCardHash = strings.TrimSpace(renderedCardHash)
			rec.updatedAt = now
		}
		// If an active half-open probe receipt was evicted from the ring before render,
		// settle the probe conservatively so the breaker cannot wedge.
		if l.breakerState == BreakerHalfOpen && l.probeInFlight && l.probeAction == id {
			logf, warnMsg, warnArgs = l.accountBreakerLocked(id, false, now)
		}
	}
	l.mu.Unlock()

	if logf != nil && warnMsg != "" {
		logf(warnMsg, warnArgs...)
	}
}

// RecordRenderAborted settles a paid model call whose card was cancelled/aborted before rendering.
func (l *ActionLedger) RecordRenderAborted(actionID string) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	id := strings.TrimSpace(actionID)
	now := l.nowTime()
	var logf func(string, ...any)
	var warnMsg string
	var warnArgs []any

	l.mu.Lock()
	if idx, exists := l.index[id]; exists {
		rec := &l.slots[idx]
		rec.updatedAt = now
		if rec.modelCalled && !rec.breakerAccounted {
			logf, warnMsg, warnArgs = l.accountBreakerLocked(id, false, now)
			rec.breakerAccounted = true
		}
	} else if l.breakerState == BreakerHalfOpen && l.probeInFlight && l.probeAction == id {
		logf, warnMsg, warnArgs = l.accountBreakerLocked(id, false, now)
	}
	l.mu.Unlock()

	if logf != nil && warnMsg != "" {
		logf(warnMsg, warnArgs...)
	}
}

func isAllowedResolution(r UserResolution) bool {
	return r == ResolutionAllowedUnedited || r == ResolutionAllowedEdited || r == ResolutionAllowedIdentitySwitched
}

func (l *ActionLedger) RecordUserResolution(actionID string, res UserResolution, approvedPayloadHash string) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := l.ensureLocked(actionID, now)
	if rec == nil {
		return
	}
	if res.Valid() {
		// Never downgrade a settled allowed_* resolution to withdrawn/declined/expired/pending,
		// and never overwrite any terminal resolution with pending.
		switch {
		case isAllowedResolution(rec.userResolution) && !isAllowedResolution(res):
		case rec.userResolution != ResolutionPending && res == ResolutionPending:
		default:
			rec.userResolution = res
		}
	}
	if h := strings.TrimSpace(approvedPayloadHash); h != "" {
		rec.approvedPayloadHash = h
	}
	rec.updatedAt = now
}

func (l *ActionLedger) RecordPlatformOutcome(actionID string, outcome PlatformOutcome, approvedPayloadHash, sentPayloadHash string) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := l.ensureLocked(actionID, now)
	if rec == nil {
		return
	}
	if outcome.Valid() {
		rec.platformOutcome = outcome
	}
	if h := strings.TrimSpace(approvedPayloadHash); h != "" {
		rec.approvedPayloadHash = h
	}
	if h := strings.TrimSpace(sentPayloadHash); h != "" {
		rec.sentPayloadHash = h
	}
	rec.updatedAt = now
}

// ClaimCLIObserve atomically verifies and claims a single-use CLI observe receipt for actionID.
// It returns true only when actionID exists, is covered by Core's primitive, has not already been
// claimed by an earlier CLI observe event, matches matchChannel, was not declined/withdrawn/expired,
// and has an eligible platform outcome (PlatformNone strictly when allowAlreadySent is false;
// PlatformNone or PlatformSent when allowAlreadySent is true). On success it marks the receipt
// claimed and transitions PlatformNone to PlatformSent under a single lock.
func (l *ActionLedger) ClaimCLIObserve(actionID string, allowAlreadySent bool, matchChannel func(string) bool) bool {
	if l == nil || matchChannel == nil {
		return false
	}
	id := strings.TrimSpace(actionID)
	if id == "" {
		return false
	}
	now := l.nowTime()
	l.mu.Lock()
	defer l.mu.Unlock()
	idx, ok := l.index[id]
	if !ok {
		return false
	}
	rec := &l.slots[idx]
	if !rec.coveredByPrimitive || rec.cliObserveClaimed || !matchChannel(rec.channel) {
		return false
	}
	switch rec.userResolution {
	case ResolutionDeclined, ResolutionWithdrawn, ResolutionExpired:
		return false
	}
	switch rec.platformOutcome {
	case PlatformNone:
		rec.platformOutcome = PlatformSent
	case PlatformSent:
		if !allowAlreadySent {
			return false
		}
	default:
		return false
	}
	rec.cliObserveClaimed = true
	rec.updatedAt = now
	return true
}

func (l *ActionLedger) canAdmitHalfOpenProbeLocked(id string) bool {
	if id == "" {
		return false
	}
	if idx, ok := l.index[id]; ok && l.slots[idx].breakerAccounted {
		return false
	}
	return true
}

func (l *ActionLedger) RecordUncoveredBypass(actionID, channel, origin string, audience RecipientAudience, approvedPayloadHash, sentPayloadHash string) string {
	id := l.BeginAction(actionID, channel, origin, audience, false, EligibilitySkippedOther)
	l.RecordPlatformOutcome(id, PlatformUncoveredBypass, approvedPayloadHash, sentPayloadHash)
	return id
}

func (l *ActionLedger) Get(actionID string) (ActionReceipt, bool) {
	if l == nil || strings.TrimSpace(actionID) == "" {
		return ActionReceipt{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	idx, ok := l.index[strings.TrimSpace(actionID)]
	if !ok {
		return ActionReceipt{}, false
	}
	cp := l.slots[idx]
	cp.preSendWarnings = slices.Clone(cp.preSendWarnings)
	return cp, true
}

func (l *ActionLedger) CoverageSnapshot() CoverageSnapshot {
	if l == nil {
		return CoverageSnapshot{breakerState: BreakerClosed}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	snap := CoverageSnapshot{breakerState: l.breakerState}
	for i := range l.count {
		rec := l.slots[(l.head+i)%l.capacity]
		if rec.audience == AudienceExternalHuman {
			snap.totalEligibleExternal++
			if rec.coveredByPrimitive {
				snap.coveredCount++
			} else if rec.platformOutcome == PlatformUncoveredBypass {
				snap.uncoveredBypassCount++
			}
		}
		if rec.modelCalled {
			snap.paidModelCalls++
			if rec.composedAdopted {
				snap.renderedComposedCount++
			} else if rec.breakerAccounted {
				snap.paidZeroRenderCount++
			}
		}
	}
	return snap
}

func (l *ActionLedger) pruneZeroRenderLocked(now time.Time) {
	if len(l.zeroRenderTimes) == 0 {
		return
	}
	cutoff := now.Add(-l.window)
	keep := l.zeroRenderTimes[:0]
	for _, ts := range l.zeroRenderTimes {
		if !ts.Before(cutoff) {
			keep = append(keep, ts)
		}
	}
	l.zeroRenderTimes = keep
}

func (l *ActionLedger) accountBreakerLocked(actionID string, adopted bool, now time.Time) (func(string, ...any), string, []any) {
	l.pruneZeroRenderLocked(now)
	switch l.breakerState {
	case BreakerOpen:
		// Ignore stale completions arriving after the breaker is already open.
		return nil, "", nil
	case BreakerHalfOpen:
		// Only the bound half-open probe may transition the breaker out of HalfOpen.
		// If no probe is currently bound (e.g., after ReleaseProbe(id, false) on owner
		// withdrawal), unrelated in-flight completions must not close or re-open it.
		if !l.probeInFlight || l.probeAction == "" || actionID != l.probeAction {
			return nil, "", nil
		}
		l.probeInFlight = false
		l.probeAction = ""
		l.probeDeadline = time.Time{}
		if adopted {
			l.breakerState = BreakerClosed
			l.zeroRenderTimes = nil
			l.openUntil = time.Time{}
			return nil, "", nil
		}
		l.breakerState = BreakerOpen
		l.openUntil = now.Add(l.cooldown)
		return l.logf, "outboundreceipt: half-open probe zero-rendered; breaker re-opened for %s", []any{l.cooldown}
	default:
		// Sliding-window accounting in BreakerClosed: a single success must NOT clear the window,
		// so sustained partial waste (e.g. 4-fail-1-win) still trips the breaker cleanly.
		if adopted {
			return nil, "", nil
		}
		l.zeroRenderTimes = append(l.zeroRenderTimes, now)
		if len(l.zeroRenderTimes) >= l.threshold {
			l.breakerState = BreakerOpen
			l.openUntil = now.Add(l.cooldown)
			l.zeroRenderTimes = nil
			return l.logf, "outboundreceipt: paid-gen-zero-render breaker OPEN for %s after %d failures", []any{l.cooldown, l.threshold}
		}
		return nil, "", nil
	}
}

func boundReceiptWarnings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(in), maxReceiptWarnings))
	for _, raw := range in {
		if len(out) >= maxReceiptWarnings {
			break
		}
		clean := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) {
				return -1
			}
			return r
		}, strings.TrimSpace(raw))), " ")
		if clean == "" {
			continue
		}
		if utf8.RuneCountInString(clean) > maxReceiptWarningRunes {
			clean = string([]rune(clean)[:maxReceiptWarningRunes-1]) + "…"
		}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
