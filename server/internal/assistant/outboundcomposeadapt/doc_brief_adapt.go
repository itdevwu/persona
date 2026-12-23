package outboundcomposeadapt

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
	"github.com/nwverse/persona/server/internal/voicelint"
)

const (
	docStaleLocalThreshold = 7 * 24 * time.Hour
	docMaxPreSendWarnings  = 8
)

// docBriefModeHost is an optional narrow capability satisfied by assistant's outboundComposeHost
// without expanding outboundcomposeadapt.Host's locked 4-method surface.
type docBriefModeHost interface {
	DocBriefMode(ctx context.Context) outboundcompose.Mode
}

// DocBriefRequest is an immutable input for Component.PrepareControlledDoc / RunProposalDecisionBrief
// with zero exported struct fields.
type DocBriefRequest struct {
	machine          string
	session          string
	todoID           string
	actionID         string
	revision         uint64
	channel          string
	target           string
	docKey           string
	docTitle         string
	accountScope     string
	chatTitle        string
	ask              string
	incomingContext  string
	rawBody          string
	purpose          visiblewrite.IntentPurpose
	operation        outboundcompose.DocOperation
	audienceRegister visiblewrite.AudienceRegister
	privacyScope     visiblewrite.PrivacyScope
	origin           visiblewrite.Origin
	verbatim         bool
	userEdited       bool
	skipLedgerRecord bool
	intent           *outboundcompose.OutboundIntent
	baseRevision     string
	currentRevision  string
	writtenContent   string
	readbackFormat   string
	deadline         time.Duration
	strictActionID   bool
}

// DocBriefRequestOption configures optional fields on DocBriefRequest.
type DocBriefRequestOption func(*DocBriefRequest)

func WithDocBriefActionID(id string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.actionID = strings.TrimSpace(id) }
}

func WithDocBriefRevision(rev uint64) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if rev > 0 {
			r.revision = rev
		}
	}
}

func WithDocBriefTodoID(id string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.todoID = strings.TrimSpace(id) }
}

func WithDocBriefAccountScope(scope string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.accountScope = strings.TrimSpace(scope) }
}

func WithDocBriefChatTarget(channel, target, chatTitle string) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		r.channel = strings.TrimSpace(channel)
		r.target = strings.TrimSpace(target)
		r.chatTitle = strings.TrimSpace(chatTitle)
	}
}

func WithDocBriefAsk(ask string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.ask = strings.TrimSpace(ask) }
}

func WithDocBriefDocTitle(title string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.docTitle = strings.TrimSpace(title) }
}

func WithDocBriefDocKey(key string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.docKey = strings.TrimSpace(key) }
}

func WithDocBriefPrivacyScope(scope visiblewrite.PrivacyScope) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if scope.Valid() {
			r.privacyScope = scope
		}
	}
}

func WithDocBriefOrigin(origin visiblewrite.Origin) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if origin.Valid() {
			r.origin = origin
		}
	}
}

func WithDocBriefIncomingContext(ctx string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.incomingContext = strings.TrimSpace(ctx) }
}

func WithDocBriefVerbatim(v bool) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.verbatim = v }
}

func WithDocBriefUserEdited(v bool) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.userEdited = v }
}

func WithDocBriefAudienceRegister(reg visiblewrite.AudienceRegister) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if reg.Valid() {
			r.audienceRegister = reg
		}
	}
}

func WithDocBriefSkipLedgerRecord(skip bool) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.skipLedgerRecord = skip }
}

// WithDocBriefIntent attaches a first-class OutboundIntent for controlled document composition.
func WithDocBriefIntent(intent outboundcompose.OutboundIntent) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if intent.HasContent() {
			cp := intent
			r.intent = &cp
		}
	}
}

// WithDocBriefBaseRevision sets the caller's expected document revision for optimistic-lock checking.
func WithDocBriefBaseRevision(rev string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.baseRevision = strings.TrimSpace(rev) }
}

// WithDocBriefCurrentRevision sets the latest known remote document revision for conflict checking.
func WithDocBriefCurrentRevision(rev string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.currentRevision = strings.TrimSpace(rev) }
}

// WithDocBriefWrittenContent supplies remote read-back content (markdown or xml) for block-level verification.
func WithDocBriefWrittenContent(content, format string) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		r.writtenContent = content
		r.readbackFormat = strings.ToLower(strings.TrimSpace(format))
	}
}

// WithDocBriefDeadline overrides the single-clock CoreCompose deadline (clamped to <= DefaultDocDeadline).
func WithDocBriefDeadline(d time.Duration) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if d > 0 {
			r.deadline = d
		}
	}
}

func withDocBriefStrictActionID(strict bool) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		r.strictActionID = strict
	}
}

// NewDocBriefRequest constructs an immutable DocBriefRequest. PrivacyScope defaults fail-closed to
// visiblewrite.PrivacyExternalShared for external documents.
func NewDocBriefRequest(
	machine, session string,
	purpose visiblewrite.IntentPurpose,
	op outboundcompose.DocOperation,
	rawBody string,
	opts ...DocBriefRequestOption,
) DocBriefRequest {
	req := DocBriefRequest{
		machine:      strings.TrimSpace(machine),
		session:      strings.TrimSpace(session),
		revision:     1,
		purpose:      purpose,
		operation:    op,
		rawBody:      rawBody,
		privacyScope: visiblewrite.PrivacyExternalShared,
		origin:       visiblewrite.OriginMain,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r DocBriefRequest) Machine() string                         { return r.machine }
func (r DocBriefRequest) Session() string                         { return r.session }
func (r DocBriefRequest) ActionID() string                        { return r.actionID }
func (r DocBriefRequest) Revision() uint64                        { return r.revision }
func (r DocBriefRequest) DocKey() string                          { return r.docKey }
func (r DocBriefRequest) DocTitle() string                        { return r.docTitle }
func (r DocBriefRequest) AccountScope() string                    { return r.accountScope }
func (r DocBriefRequest) PrivacyScope() visiblewrite.PrivacyScope { return r.privacyScope }
func (r DocBriefRequest) Purpose() visiblewrite.IntentPurpose     { return r.purpose }
func (r DocBriefRequest) Operation() outboundcompose.DocOperation { return r.operation }
func (r DocBriefRequest) RawBody() string                         { return r.rawBody }
func (r DocBriefRequest) SkipLedgerRecord() bool                  { return r.skipLedgerRecord }
func (r DocBriefRequest) BaseRevision() string                    { return r.baseRevision }
func (r DocBriefRequest) CurrentRevision() string                 { return r.currentRevision }
func (r DocBriefRequest) WrittenContent() string                  { return r.writtenContent }
func (r DocBriefRequest) ReadbackFormat() string                  { return r.readbackFormat }
func (r DocBriefRequest) Deadline() time.Duration                 { return r.deadline }
func (r DocBriefRequest) Intent() (outboundcompose.OutboundIntent, bool) {
	if r.intent == nil {
		return outboundcompose.OutboundIntent{}, false
	}
	return *r.intent, true
}
func (r DocBriefRequest) AudienceRegister() visiblewrite.AudienceRegister {
	if r.audienceRegister.Valid() {
		return r.audienceRegister
	}
	return visiblewrite.RegisterExecutive
}

// ControlledDocResult is the immutable output of Component.PrepareControlledDoc with zero exported
// struct fields (getters only).
type ControlledDocResult struct {
	briefResult      outboundcompose.DocBriefResult
	actionToken      string
	composed         bool
	degraded         bool
	revisionConflict bool
	invalidActionID  bool
	preSendWarnings  []string
	readbackVerdict  *assistantwire.DocReadbackVerdict
}

func (r ControlledDocResult) DocBriefResult() outboundcompose.DocBriefResult { return r.briefResult }
func (r ControlledDocResult) FinalDoc() string                               { return r.briefResult.FinalDoc() }
func (r ControlledDocResult) Applied() bool                                  { return r.briefResult.Inserted() || r.composed }
func (r ControlledDocResult) Composed() bool                                 { return r.composed }
func (r ControlledDocResult) Degraded() bool                                 { return r.degraded }
func (r ControlledDocResult) RevisionConflict() bool                         { return r.revisionConflict }
func (r ControlledDocResult) InvalidActionID() bool                          { return r.invalidActionID }
func (r ControlledDocResult) ActionID() string                               { return r.actionToken }
func (r ControlledDocResult) Outcome() outboundcompose.DocBriefOutcome {
	return r.briefResult.Outcome()
}
func (r ControlledDocResult) HookCodes() []string       { return r.briefResult.HookCodes() }
func (r ControlledDocResult) PreSendWarnings() []string { return slices.Clone(r.preSendWarnings) }
func (r ControlledDocResult) ReadbackVerdict() *assistantwire.DocReadbackVerdict {
	if r.readbackVerdict == nil {
		return nil
	}
	cp := *r.readbackVerdict
	cp.Warnings = slices.Clone(r.readbackVerdict.Warnings)
	return &cp
}

// DocWriteLedger returns the component's local zero-migration document write ledger.
func (c *Component) DocWriteLedger() *DocWriteLedger {
	if c == nil {
		return nil
	}
	return c.docLedger
}

func (c *Component) docBriefMode(ctx context.Context) outboundcompose.Mode {
	if c == nil || c.host == nil {
		return outboundcompose.ModeOff
	}
	if h, ok := c.host.(docBriefModeHost); ok {
		return outboundcompose.NormalizeMode(h.DocBriefMode(ctx))
	}
	return outboundcompose.ModeOff
}

// RecordNodeDocWrite extracts `/open-apis/docx/...` and `/open-apis/doc/...` write operations from
// MethodLarkSent params and records an anonymous `origin=agent` entry into the local DocWriteLedger
// (fail-open, zero network RPCs).
func (c *Component) RecordNodeDocWrite(rawParams json.RawMessage) bool {
	if c == nil || c.docLedger == nil {
		return false
	}
	docKey, tool, acctScope, isComment, ok := extractNodeLarkDocEvent(rawParams)
	if isComment {
		if c.host != nil {
			c.host.Logf("outboundcompose: event=doc_comment_observed")
		}
		return false
	}
	if !ok {
		return false
	}
	return c.docLedger.Record(
		docKey,
		c.now(),
		"",
		visiblewrite.ProvenanceAgent,
		tool,
		acctScope,
		visiblewrite.PrivacyExternalShared,
	)
}

// RunProposalDecisionBrief delegates to PrepareControlledDoc and returns its DocBriefResult view
// for full compatibility with existing callers.
func (c *Component) RunProposalDecisionBrief(ctx context.Context, req DocBriefRequest) outboundcompose.DocBriefResult {
	return c.PrepareControlledDoc(ctx, req).DocBriefResult()
}

// PrepareControlledDoc executes the controlled document write seam reusing Core's single-clock
// CoreCompose primitive, optimistic-lock base_revision guard, context-aware Markdown tilde
// preparation, optional block-level readback verification, and ActionReceipt / circuit-breaker
// accounting.
func (c *Component) PrepareControlledDoc(ctx context.Context, req DocBriefRequest) ControlledDocResult {
	if c == nil {
		return ControlledDocResult{
			briefResult: outboundcompose.SkipDocBrief(
				nil, visiblewrite.Envelope{}, req.operation, req.rawBody,
				outboundcompose.ModeOff, outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone,
			),
		}
	}
	mode := c.docBriefMode(ctx)
	pol := visiblewrite.NewToolPolicy("doc_write", visiblewrite.AudienceHumanExternal, visiblewrite.WithFormat(visiblewrite.FormatMarkdown))
	scope := req.privacyScope
	if !scope.Valid() {
		scope = visiblewrite.PrivacyExternalShared
	}
	effOrigin := req.origin
	if !effOrigin.Valid() {
		effOrigin = visiblewrite.OriginMain
	}
	hasExplicitIntent := docReqHasExplicitIntent(req)
	effPurpose := req.purpose
	if !effPurpose.Valid() && req.intent != nil && req.intent.Purpose().Valid() {
		effPurpose = req.intent.Purpose()
	}
	effAsk := req.ask
	if effAsk == "" && req.intent != nil {
		effAsk = req.intent.RequestedAction()
	}

	// 1. Classify caller-supplied action_id WITHOUT prematurely inserting or mutating any receipt.
	normCallerID, actionKind, existingRec := c.classifyDocActionID(req.actionID)
	isPhase2Readback := req.writtenContent != "" && req.intent == nil && normCallerID != "" && actionKind != docActionUnclaimedIngress

	// Reject foreign-channel or already-used doc action_ids on strict HTTP calls immediately so
	// unrelated IM receipts or already-accounted doc receipts are never mutated or wedged.
	if req.strictActionID {
		if actionKind == docActionForeignChannel || (!isPhase2Readback && actionKind == docActionExistingDoc) {
			envEmpty := visiblewrite.NewEnvelope(pol, req.rawBody, visiblewrite.WithChannel(visiblewrite.ChannelDoc), visiblewrite.WithOrigin(effOrigin), visiblewrite.WithPrivacyScope(scope))
			return ControlledDocResult{
				briefResult:     outboundcompose.SkipDocBrief(c.now, envEmpty, req.operation, req.rawBody, mode, outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
				invalidActionID: true,
			}
		}
	}

	var actionID string
	var existingAction bool
	switch {
	case isPhase2Readback:
		// Phase-2 pure readback NEVER allocates or inserts a new ActionLedger entry and NEVER
		// mutates foreign-channel receipts.
		if actionKind == docActionExistingDoc {
			actionID = normCallerID
			existingAction = true
		} else if actionKind == docActionUnknownCaller {
			actionID = normCallerID
		}
	case actionKind == docActionUnclaimedIngress:
		actionID = normCallerID
	case actionKind == docActionUnknownCaller:
		actionID = normCallerID
		if c.actionLedger != nil {
			c.actionLedger.BeginAction(normCallerID, "doc", effOrigin.String(), outboundreceipt.AudienceUnknown, false, outboundreceipt.EligibilitySkippedOther)
		}
	default:
		// Fresh request, or direct Go caller supplying a foreign-channel / existing-doc ID for a
		// non-readback compose: allocate a brand-new doc action_id so prior receipts stay intact.
		actionID = c.BeginMessageSendIngress()
	}

	targetDest := req.docKey
	if targetDest == "" {
		targetDest = req.target
	}
	envOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(cmp.Or(actionID, normCallerID)),
		visiblewrite.WithRevision(req.revision),
		visiblewrite.WithChannel(visiblewrite.ChannelDoc),
		visiblewrite.WithOrigin(effOrigin),
		visiblewrite.WithPrivacyScope(scope),
		visiblewrite.WithAudienceRegister(req.AudienceRegister()),
		visiblewrite.WithAsk(effAsk),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelDoc, targetDest, visiblewrite.WithTargetAccountScope(req.accountScope))),
	}
	if effPurpose.Valid() {
		envOpts = append(envOpts, visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(effPurpose)))
	}
	env := visiblewrite.NewEnvelope(pol, req.rawBody, envOpts...)

	skip := func(kind outboundcompose.OutcomeKind, reason outboundcompose.FallbackReason) outboundcompose.DocBriefResult {
		return outboundcompose.SkipDocBrief(c.now, env, req.operation, req.rawBody, mode, kind, reason)
	}
	attachReadback := func(res ControlledDocResult) ControlledDocResult {
		if req.writtenContent == "" {
			return res
		}
		finalDoc := res.FinalDoc()
		res.readbackVerdict = verifyDocReadback(finalDoc, req.writtenContent, req.readbackFormat, req.docTitle)
		if res.readbackVerdict == nil || res.readbackVerdict.Status == assistantwire.DocReadbackStatusError {
			return res
		}
		if c.actionLedger != nil && actionID != "" {
			if rec, ok := c.actionLedger.Get(actionID); ok &&
				actionReceiptChannelMatches(rec.Channel(), "doc") &&
				rec.EligibilityOutcome() != outboundreceipt.EligibilitySkippedModeOff &&
				(rec.PlatformOutcome() == outboundreceipt.PlatformNone || rec.PlatformOutcome() == outboundreceipt.PlatformSent) {
				c.actionLedger.RecordPlatformOutcome(
					actionID,
					outboundreceipt.PlatformSent,
					outboundreceipt.HashPayload(finalDoc),
					outboundreceipt.HashPayload(req.writtenContent),
				)
			}
		}
		return res
	}

	// 2. Fail-closed optimistic-lock base_revision check BEFORE any model call or ledger write.
	if c.hasDocRevisionConflict(req, scope) {
		if c.actionLedger != nil && actionID != "" {
			switch {
			case !isPhase2Readback:
				c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), docReceiptAudience(scope), false, outboundreceipt.EligibilitySkippedOther)
				c.actionLedger.RecordPlatformOutcome(actionID, outboundreceipt.PlatformRefused, "", "")
			case existingAction && existingRec.PlatformOutcome() == outboundreceipt.PlatformNone:
				c.actionLedger.RecordPlatformOutcome(actionID, outboundreceipt.PlatformRefused, "", "")
			}
		}
		return ControlledDocResult{
			briefResult:      skip(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
			actionToken:      actionID,
			revisionConflict: true,
		}
	}

	// 3. Phase-2 pure readback mode: caller-supplied action_id + writtenContent + no new intent
	//    ALWAYS runs deterministic VerifyReadback with 0 LLM calls and 0 new ActionLedger inserts.
	if isPhase2Readback {
		return attachReadback(ControlledDocResult{
			briefResult: skip(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
			actionToken: actionID,
		})
	}

	// 4. Mode, privacy, verbatim/user-edited, and eligibility gates.
	if mode == outboundcompose.ModeOff {
		if c.actionLedger != nil && actionID != "" && !existingAction {
			c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), docReceiptAudience(scope), false, outboundreceipt.EligibilitySkippedModeOff)
		}
		return attachReadback(ControlledDocResult{
			briefResult: skip(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
			actionToken: actionID,
		})
	}
	if scope == visiblewrite.PrivacyOwnerPrivate {
		if c.actionLedger != nil && actionID != "" && !existingAction {
			c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), outboundreceipt.AudienceSelf, false, outboundreceipt.EligibilitySkippedOther)
		}
		return attachReadback(ControlledDocResult{
			briefResult: skip(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
			actionToken: actionID,
		})
	}
	if req.verbatim || req.userEdited {
		if c.actionLedger != nil && actionID != "" && !existingAction {
			elig := outboundreceipt.EligibilitySkippedOther
			if req.verbatim {
				elig = outboundreceipt.EligibilitySkippedVerbatim
			}
			c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), outboundreceipt.AudienceExternalHuman, false, elig)
		}
		return attachReadback(ControlledDocResult{
			briefResult: skip(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
			actionToken: actionID,
		})
	}
	if !hasExplicitIntent {
		if eligible, reason := outboundcompose.CheckDocBriefEligibility(env, req.operation, req.rawBody, req.verbatim, req.userEdited); !eligible {
			if c.actionLedger != nil && actionID != "" && !existingAction {
				elig := outboundreceipt.EligibilitySkippedOther
				if reason == "verbatim_requested" {
					elig = outboundreceipt.EligibilitySkippedVerbatim
				}
				c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), outboundreceipt.AudienceExternalHuman, false, elig)
			}
			return attachReadback(ControlledDocResult{
				briefResult: skip(outboundcompose.OutcomeSkippedIneligible, outboundcompose.FallbackNone),
				actionToken: actionID,
			})
		}
	}

	ctxReq := NewContextRequest(
		req.machine, req.session, req.channel, req.target, scope, req.rawBody,
		WithTodoID(req.todoID),
		WithAccountScope(req.accountScope),
		WithChatTitle(req.chatTitle),
		WithAskText(effAsk),
		WithIncomingContext(req.incomingContext),
	)
	pack := c.AssembleContextPack(ctx, ctxReq)

	// 5. Execution dispatch: ModeEnforce uses Core's single-clock CoreCompose primitive (zero
	//    production IPC hook fallback); test-only legacyHookFallback preserves legacy hook tests.
	completer := c.resolveCoreCompleter(ctx)
	var out ControlledDocResult
	switch {
	case mode == outboundcompose.ModeEnforce && completer != nil:
		out = c.composeDocCore(ctx, actionID, mode, env, req, pack, completer, effOrigin.String())
	case mode == outboundcompose.ModeEnforce && hasExplicitIntent:
		if c.actionLedger != nil && actionID != "" {
			c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedNoModel)
		}
		intent := buildDocCoreIntent(req, env, pack)
		degraded := outboundcompose.CoreCompose(ctx, nil, intent, env, pack, docCoreDeadline(req.deadline), c.now)
		prepMD := voicelint.PrepareMarkdown(degraded.Text())
		finalDoc := prepMD.Text()
		out = ControlledDocResult{
			briefResult:     outboundcompose.NewCoreDocBriefResult(c.now, env, req.operation, req.rawBody, finalDoc, mode, degraded, false),
			actionToken:     actionID,
			degraded:        true,
			preSendWarnings: mergeDocPreSendWarnings(degraded.PreSendWarnings(), prepMD.WarningCodes()),
		}
	case completer == nil && c.legacyHookFallback && c.hook != nil:
		hookRes := c.composeDocBriefViaHook(ctx, mode, env, req, pack)
		out = ControlledDocResult{
			briefResult: hookRes,
			actionToken: actionID,
			composed:    hookRes.Inserted(),
		}
	case mode == outboundcompose.ModeShadow:
		if c.actionLedger != nil && actionID != "" && !existingAction {
			c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), outboundreceipt.AudienceExternalHuman, false, outboundreceipt.EligibilityEligible)
		}
		out = ControlledDocResult{
			briefResult: skip(outboundcompose.OutcomeSkippedUnconfigured, outboundcompose.FallbackModelUnconfigured),
			actionToken: actionID,
		}
	default:
		if c.actionLedger != nil && actionID != "" {
			c.actionLedger.UpdateEligibility(actionID, "doc", effOrigin.String(), outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedNoModel)
		}
		out = ControlledDocResult{
			briefResult: skip(outboundcompose.OutcomeSkippedUnconfigured, outboundcompose.FallbackModelUnconfigured),
			actionToken: actionID,
		}
	}

	// 6. Optional read-back integrity verification & local DocWriteLedger update.
	out = attachReadback(out)
	if !req.skipLedgerRecord && !out.revisionConflict && mode == outboundcompose.ModeEnforce && out.Applied() && req.docKey != "" && c.docLedger != nil {
		c.docLedger.Record(req.docKey, c.now(), cmp.Or(req.currentRevision, req.baseRevision), visiblewrite.ProvenanceAgent, "doc_brief", req.accountScope, scope)
	}
	return out
}

func (c *Component) composeDocCore(
	ctx context.Context,
	actionID string,
	mode outboundcompose.Mode,
	env visiblewrite.Envelope,
	req DocBriefRequest,
	pack outboundcompose.ContextPack,
	completer outboundcompose.Completer,
	origin string,
) ControlledDocResult {
	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	intent := buildDocCoreIntent(req, env, pack)
	budget := docCoreDeadline(req.deadline)

	// Paid-gen-zero-render auto circuit breaker: skip paid LLM call when OPEN or probe slot busy.
	if c.actionLedger != nil && !c.actionLedger.AllowPaidGeneration(actionID, nowFn()) {
		c.actionLedger.UpdateEligibility(actionID, "doc", origin, outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilitySkippedBreakerOpen)
		degraded := outboundcompose.CoreCompose(ctx, nil, intent, env, pack, budget, nowFn)
		prepMD := voicelint.PrepareMarkdown(degraded.Text())
		finalDoc := prepMD.Text()
		return ControlledDocResult{
			briefResult:     outboundcompose.NewDocBriefOutcomeResult(nowFn, env, req.operation, req.rawBody, finalDoc, mode, outboundcompose.OutcomeFallbackCircuitOpen, outboundcompose.FallbackCircuitOpen),
			actionToken:     actionID,
			degraded:        true,
			preSendWarnings: mergeDocPreSendWarnings(degraded.PreSendWarnings(), prepMD.WarningCodes()),
		}
	}

	probeSettled := false
	panicked := true
	defer func() {
		if !probeSettled && c.actionLedger != nil && actionID != "" {
			c.actionLedger.ReleaseProbe(actionID, panicked)
		}
	}()

	if c.actionLedger != nil && actionID != "" {
		c.actionLedger.UpdateEligibility(actionID, "doc", origin, outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	}
	coreRes := outboundcompose.CoreCompose(ctx, completer, intent, env, pack, budget, nowFn)
	panicked = false

	rawOut := coreRes.Text()
	if strings.TrimSpace(rawOut) == "" {
		rawOut = req.rawBody
	}
	prepMD := voicelint.PrepareMarkdown(rawOut)
	finalDoc := prepMD.Text()
	warnings := mergeDocPreSendWarnings(coreRes.PreSendWarnings(), prepMD.WarningCodes())

	if c.actionLedger != nil && actionID != "" {
		finalHash := outboundreceipt.HashPayload(finalDoc)
		candHash := outboundreceipt.HashPayload(coreRes.CandidateText())
		if coreRes.Adopted() {
			// Record post-PrepareMarkdown hash as BOTH candidateHash and renderedCardHash so
			// context-aware tilde normalization never triggers a false hash-mismatch breaker trip.
			candHash = finalHash
		}
		callRec := outboundreceipt.NewModelCallRecord(
			coreRes.ModelCalled(),
			coreRes.ModelName(),
			coreRes.InputTokens(),
			coreRes.OutputTokens(),
			coreRes.LatencyMS(),
			mapCoreCallOutcome(coreRes),
			candHash,
			mapCoreAirlockOutcome(coreRes),
			warnings...,
		)
		c.actionLedger.RecordModelCall(actionID, callRec)
		if coreRes.ModelCalled() {
			probeSettled = true
		}
		c.actionLedger.RecordRenderedCard(actionID, finalHash)
	}

	applied := coreRes.Adopted()
	return ControlledDocResult{
		briefResult:     outboundcompose.NewCoreDocBriefResult(nowFn, env, req.operation, req.rawBody, finalDoc, mode, coreRes, applied),
		actionToken:     actionID,
		composed:        applied,
		degraded:        coreRes.Degraded() || !applied,
		preSendWarnings: warnings,
	}
}

const (
	docActionFresh uint8 = iota
	docActionUnclaimedIngress
	docActionExistingDoc
	docActionForeignChannel
	docActionUnknownCaller
)

func (c *Component) classifyDocActionID(rawActionID string) (string, uint8, outboundreceipt.ActionReceipt) {
	norm := outboundvoice.NormalizeOutboundEventID(rawActionID)
	if norm == "" {
		return "", docActionFresh, outboundreceipt.ActionReceipt{}
	}
	if c.actionLedger == nil {
		return norm, docActionUnknownCaller, outboundreceipt.ActionReceipt{}
	}
	rec, ok := c.actionLedger.Get(norm)
	if !ok {
		return norm, docActionUnknownCaller, outboundreceipt.ActionReceipt{}
	}
	if rec.Channel() == "" && !rec.ModelCalled() && !rec.BreakerAccounted() && rec.PlatformOutcome() == outboundreceipt.PlatformNone {
		return norm, docActionUnclaimedIngress, rec
	}
	if actionReceiptChannelMatches(rec.Channel(), "doc") {
		return norm, docActionExistingDoc, rec
	}
	return norm, docActionForeignChannel, rec
}

func (c *Component) hasDocRevisionConflict(req DocBriefRequest, scope visiblewrite.PrivacyScope) bool {
	baseRev := strings.TrimSpace(req.baseRevision)
	currRev := strings.TrimSpace(req.currentRevision)
	if baseRev != "" && currRev != "" && baseRev != currRev {
		return true
	}
	if baseRev == "" && currRev != "" && req.operation != outboundcompose.DocOpNew {
		return true
	}
	if baseRev != "" && currRev == "" && req.docKey != "" && c.docLedger != nil {
		if rec, ok := c.docLedger.Lookup(req.docKey, req.accountScope, scope); ok {
			if storedRev := strings.TrimSpace(rec.Revision()); storedRev != "" && storedRev != baseRev {
				return true
			}
		}
	}
	return false
}

func docReqHasExplicitIntent(req DocBriefRequest) bool {
	return req.intent != nil && req.intent.UsesExplicitIntent() && (req.intent.HasExplicitFacts() || req.intent.RequestedAction() != "")
}

func docReceiptAudience(scope visiblewrite.PrivacyScope) outboundreceipt.RecipientAudience {
	if scope == visiblewrite.PrivacyOwnerPrivate {
		return outboundreceipt.AudienceSelf
	}
	return outboundreceipt.AudienceExternalHuman
}

func docCoreDeadline(d time.Duration) time.Duration {
	if d > 0 && d < outboundcompose.DefaultDocDeadline {
		return d
	}
	return outboundcompose.DefaultDocDeadline
}

func buildDocCoreIntent(req DocBriefRequest, env visiblewrite.Envelope, pack outboundcompose.ContextPack) outboundcompose.OutboundIntent {
	if req.intent != nil && req.intent.HasContent() {
		in := *req.intent
		rec := in.Recipient()
		reg := req.AudienceRegister()
		if rec.Register() == visiblewrite.RegisterExecutive || env.AudienceRegister() == visiblewrite.RegisterExecutive {
			reg = visiblewrite.RegisterExecutive
		} else if rec.RegisterExplicit() {
			reg = rec.Register()
		}
		enriched := outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, max(rec.RecipientCount(), pack.RecipientCount()), reg, env.Scope(), rec.Cue())
		purpose := in.Purpose()
		if !purpose.Valid() {
			purpose = outboundcompose.ResolveEffectivePurpose(env)
		}
		opts := []outboundcompose.OutboundIntentOption{
			outboundcompose.WithIntentContext(cmp.Or(in.Topic(), req.docTitle), in.WhyNow()),
			outboundcompose.WithRequestedAction(cmp.Or(in.RequestedAction(), env.Ask())),
			outboundcompose.WithDecisionEvidence(in.DecisionEvidence()),
			outboundcompose.WithIntentRefs(in.Refs()),
		}
		if in.HasExplicitFacts() {
			opts = append(opts, outboundcompose.WithDisclosableFacts(in.DisclosableFacts()))
		} else if !in.UsesExplicitIntent() || in.RequestedAction() == "" {
			prep := visiblewrite.PrepareEnvelope(env)
			opts = append(opts, outboundcompose.WithSynthesizedFact(prep.NormalizedDraft()))
		}
		return outboundcompose.NewOutboundIntent(enriched, purpose, opts...)
	}

	prep := visiblewrite.PrepareEnvelope(env)
	rec := outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, pack.RecipientCount(), req.AudienceRegister(), env.Scope(), "")
	purpose := req.purpose
	if !purpose.Valid() {
		purpose = outboundcompose.ResolveEffectivePurpose(env)
	}
	var refs []outboundcompose.IntentRef
	for _, u := range env.Links() {
		if strings.TrimSpace(u) != "" {
			refs = append(refs, outboundcompose.NewIntentRef("", "", u, ""))
		}
	}
	return outboundcompose.NewOutboundIntent(
		rec, purpose,
		outboundcompose.WithIntentContext(req.docTitle, ""),
		outboundcompose.WithRequestedAction(env.Ask()),
		outboundcompose.WithSynthesizedFact(prep.NormalizedDraft()),
		outboundcompose.WithIntentRefs(refs),
	)
}

func mergeDocPreSendWarnings(existing, extra []string) []string {
	if len(existing) == 0 && len(extra) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(existing)+len(extra), docMaxPreSendWarnings))
	appendClean := func(list []string) {
		for _, w := range list {
			if len(out) >= docMaxPreSendWarnings {
				return
			}
			clean := strings.TrimSpace(w)
			if clean == "" || slices.Contains(out, clean) {
				continue
			}
			out = append(out, clean)
		}
	}
	appendClean(existing)
	appendClean(extra)
	if len(out) == 0 {
		return nil
	}
	return out
}

func verifyDocReadback(localMD, remoteContent, rawFormat, docTitle string) *assistantwire.DocReadbackVerdict {
	format := strings.ToLower(strings.TrimSpace(rawFormat))
	if format == "" {
		format = voicelint.ReadbackFormatMarkdown
	}
	var opts []voicelint.ReadbackOption
	if strings.TrimSpace(docTitle) != "" {
		opts = append(opts, voicelint.WithReadbackTitle(docTitle))
	}
	res, err := voicelint.VerifyReadback(localMD, remoteContent, format, opts...)
	if err != nil {
		return &assistantwire.DocReadbackVerdict{
			Status: assistantwire.DocReadbackStatusError,
			OK:     false,
		}
	}
	if res.OK() {
		return &assistantwire.DocReadbackVerdict{
			Status: assistantwire.DocReadbackStatusPassed,
			OK:     true,
		}
	}
	rawWarnings := res.Warnings()
	warnings := make([]assistantwire.DocReadbackWarning, 0, len(rawWarnings))
	for _, w := range rawWarnings {
		code := assistantwire.DocReadbackWarningCode(w.Code())
		if !code.Valid() {
			continue
		}
		cnt := w.Missing()
		if cnt == 0 && w.RemoteCount() > w.LocalCount() {
			cnt = w.RemoteCount() - w.LocalCount()
		}
		warnings = append(warnings, assistantwire.DocReadbackWarning{
			Code:   code,
			Count:  cnt,
			Detail: fmt.Sprintf("local=%d remote=%d missing=%d", w.LocalCount(), w.RemoteCount(), w.Missing()),
		})
	}
	return &assistantwire.DocReadbackVerdict{
		Status:   assistantwire.DocReadbackStatusWarned,
		OK:       false,
		Warnings: warnings,
	}
}

// CheckLocalDocLinks performs a strictly zero-RPC local lookup across document URLs referenced in
// text against the local DocWriteLedger, enforcing accountScope & PrivacyScope isolation (I6):
//   - ModeOff: returns (0, "") with zero disk/ledger access.
//   - ModeShadow: records anonymous telemetry when stale (>7d) agent-authored docs are referenced,
//     and returns (staleCount, "") with zero card changes.
//   - ModeEnforce: returns (staleCount, localized doc_stale_local_hint) when staleCount > 0.
//
// privacyBlocked marks a draft the outbound privacy screen held for owner review. Such a draft is
// never fanned out to document-link hook providers (in either mode), because the hook annotation
// cannot change the blocked card and sending the body would leak private text. The same fail-closed
// rule applies to an explicit owner_private scope. The local ledger count is zero-RPC and remains
// authoritative regardless of the gate.
func (c *Component) CheckLocalDocLinks(
	ctx context.Context,
	mode outboundcompose.Mode,
	text string,
	accountScope string,
	scope visiblewrite.PrivacyScope,
	lang i18n.Lang,
	privacyBlocked bool,
) (staleCount int, hint string) {
	if c == nil || c.docLedger == nil {
		return 0, ""
	}
	if !mode.Valid() {
		mode = c.docBriefMode(ctx)
	}
	if mode == outboundcompose.ModeOff || !scope.Valid() {
		return 0, ""
	}
	keys := ExtractDocRefKeys(text)
	if len(keys) == 0 {
		return 0, ""
	}
	now := c.now()
	for _, key := range keys {
		rec, ok := c.docLedger.Lookup(key, accountScope, scope)
		if !ok {
			continue
		}
		if rec.Origin() == visiblewrite.ProvenanceAgent && now.Sub(rec.LastWrittenAt()) > docStaleLocalThreshold {
			staleCount++
		}
	}

	// The document provider maintains its own anonymous reference ledger and
	// can emit its stale-reference annotation. Core's account+scope ledger
	// remains the authoritative count (I6); the provider signal only
	// additionally qualifies the generic localized hint and never carries
	// document identity into the response. Privacy-blocked / owner-private
	// drafts never leave the machine.
	hookStale := false
	if !privacyBlocked && scope != visiblewrite.PrivacyOwnerPrivate {
		hookStale = hookReferencesStaleDoc(c.prepareDocStaleAnnotations(ctx, text, scope))
	}

	if staleCount == 0 && !hookStale {
		return 0, ""
	}
	if c.sink != nil && staleCount > 0 {
		c.sink.RecordDocLinkStaleCheck(
			mode,
			hashNormalizedAccountScope(accountScope),
			outboundcompose.HashAnonymous16(scope.String()),
			len(keys),
			staleCount,
			now,
		)
	}
	if mode == outboundcompose.ModeShadow {
		return staleCount, ""
	}
	return staleCount, i18n.T(lang, "assistant-outbound.doc_stale_local_hint")
}
