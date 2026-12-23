package outboundcompose

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	coreDefaultMaxTokens   = 600
	coreDocMaxTokens       = 1400
	coreDefaultTemperature = 0.2
	coreMaxPreSendWarnings = 8
	coreMaxWarningRunes    = 200
)

const coreComposeSystemPrompt = `You compose clear, natural human communication grounded strictly in the provided structured JSON intent (disclosable_facts, requested_action, refs, decision_evidence, and any same-thread snippets).

Rules:
1. Language & grounding: Write in the same language as the provided facts and ask. Ground every claim strictly in the provided input. Never invent URLs, metrics, dates, names, or unverified claims.
2. References & empty fields: Only note a missing link in text when a ref explicitly has an empty url and a missing_url_reason—refer only to its id/title and state no link is available. When refs or decision_evidence is omitted or empty, say nothing about missing links or missing evidence.
3. Opaque terms & uncertainty: Never silently drop part of an undefined compound term or substitute a guessed synonym to sound simpler. If an opaque abbreviation, internal jargon, or missing detail has no verified plain equivalent in the provided facts or snippets, preserve its literal term boundary without inventing an explanation and add a brief sender-only note in pre_send_warnings.
4. Natural prose & anti-structural-echo: Merge and deduplicate across disclosable_facts, decision_evidence, and refs so each metric, entity, or point appears once—never echo JSON keys or meta-labels (such as "requested action:" or "known facts:") and never mirror input field sections. Treat recipient role/relationship descriptors strictly as tone calibration; never copy them or internal reference titles verbatim into external text. Keep tone natural and colloquial rather than stiff or bureaucratic, and never invent formal document titles when unconfirmed.
5. Format & microstructure: For im_dm/im_group, open with the recipient name if given in tone_cue, keep 2-3 sentence chats as one paragraph, and use compact bullets for >2 distinct points or >150-char updates (never a dangling colon). For doc, use concise Markdown headings/bullets (never IM-style closings and never use "~" for numeric ranges).
6. Protected tokens: Preserve every required placeholder token (⟦rN⟧) intact. Never add unapproved URLs, raw <at> tags, or unapproved @mentions.
7. Output format: Respond with a single JSON object {"text":"<recipient message>","pre_send_warnings":["<optional concise sender-only note>"]}. Keep pre_send_warnings empty ([]) when there are no sender caveats, never place sender-only warnings or meta-commentary inside text, and move sender-perspective record-freshness caveats (e.g. "based only on local records") out of text into pre_send_warnings.`

// RecipientProfile describes target audience shape and tone calibration.
type RecipientProfile struct {
	audience         AudienceKind
	externalHuman    bool
	registerExplicit bool
	recipientCount   int
	register         visiblewrite.AudienceRegister
	privacy          visiblewrite.PrivacyScope
	cue              string
}

func NewRecipientProfile(audience AudienceKind, externalHuman bool, recipientCount int, register visiblewrite.AudienceRegister, privacy visiblewrite.PrivacyScope, cue string) RecipientProfile {
	explicitReg := register.Valid()
	if !audience.Valid() {
		audience = AudienceIMDM
	}
	if !explicitReg {
		register = visiblewrite.RegisterEngineer
	}
	if !privacy.Valid() {
		privacy = visiblewrite.PrivacyExternalShared
	}
	return RecipientProfile{audience, externalHuman, explicitReg, max(0, recipientCount), register, privacy, strings.TrimSpace(cue)}
}
func (p RecipientProfile) Audience() AudienceKind                  { return p.audience }
func (p RecipientProfile) ExternalHuman() bool                     { return p.externalHuman }
func (p RecipientProfile) RecipientCount() int                     { return p.recipientCount }
func (p RecipientProfile) Register() visiblewrite.AudienceRegister { return p.register }
func (p RecipientProfile) RegisterExplicit() bool                  { return p.registerExplicit }
func (p RecipientProfile) Privacy() visiblewrite.PrivacyScope      { return p.privacy }
func (p RecipientProfile) Cue() string                             { return p.cue }

// DisclosableFact is one self-contained verified fact safe to share with the recipient.
type DisclosableFact struct {
	text, provenance string
	epistemic        visiblewrite.EpistemicStatus
}

func NewDisclosableFact(text string, epistemic visiblewrite.EpistemicStatus, provenance string) DisclosableFact {
	if !epistemic.Valid() {
		epistemic = visiblewrite.EpistemicReported
	}
	return DisclosableFact{strings.TrimSpace(normalizeLF(text)), strings.TrimSpace(provenance), epistemic}
}
func (f DisclosableFact) Text() string                            { return f.text }
func (f DisclosableFact) Epistemic() visiblewrite.EpistemicStatus { return f.epistemic }
func (f DisclosableFact) Provenance() string                      { return f.provenance }
func (f DisclosableFact) Valid() bool                             { return f.text != "" }

// IntentRef carries a grounded reference and preserves missing_url_reason whenever url is empty.
type IntentRef struct{ ref, title, href, missingURLReason string }

func NewIntentRef(id, title, rawURL, missingURLReason string) IntentRef {
	return IntentRef{strings.TrimSpace(id), strings.TrimSpace(title), strings.TrimSpace(rawURL), strings.TrimSpace(missingURLReason)}
}
func (r IntentRef) ID() string               { return r.ref }
func (r IntentRef) Title() string            { return r.title }
func (r IntentRef) URL() string              { return r.href }
func (r IntentRef) MissingURLReason() string { return r.missingURLReason }
func (r IntentRef) Valid() bool              { return r.ref != "" || r.title != "" || r.href != "" }

// OutboundIntent is the sole content input to CoreCompose (never raw work-turn monologue).
type OutboundIntent struct {
	recipient                                        RecipientProfile
	purpose                                          visiblewrite.IntentPurpose
	topic, whyNow, requestedAction, decisionEvidence string
	facts                                            []DisclosableFact
	refs                                             []IntentRef
	explicitFacts, synthesizedFromDraft              bool
}
type OutboundIntentOption func(*OutboundIntent)

func WithIntentContext(topic, whyNow string) OutboundIntentOption {
	return func(i *OutboundIntent) {
		i.topic, i.whyNow = strings.TrimSpace(normalizeLF(topic)), strings.TrimSpace(normalizeLF(whyNow))
	}
}
func WithRequestedAction(v string) OutboundIntentOption {
	return func(i *OutboundIntent) { i.requestedAction = strings.TrimSpace(normalizeLF(v)) }
}
func WithDecisionEvidence(v string) OutboundIntentOption {
	return func(i *OutboundIntent) { i.decisionEvidence = strings.TrimSpace(normalizeLF(v)) }
}
func WithDisclosableFacts(facts []DisclosableFact) OutboundIntentOption {
	return func(i *OutboundIntent) {
		i.facts = append(i.facts, slices.DeleteFunc(slices.Clone(facts), func(f DisclosableFact) bool { return !f.Valid() })...)
		i.explicitFacts = len(i.facts) > 0
		if i.explicitFacts {
			i.synthesizedFromDraft = false
		}
	}
}
func WithSynthesizedFact(text string) OutboundIntentOption {
	return func(i *OutboundIntent) {
		if f := NewDisclosableFact(text, visiblewrite.EpistemicReported, "draft"); f.Valid() && len(i.facts) == 0 {
			i.facts, i.synthesizedFromDraft = []DisclosableFact{f}, true
		}
	}
}
func WithIntentRefs(refs []IntentRef) OutboundIntentOption {
	return func(i *OutboundIntent) {
		i.refs = append(i.refs, slices.DeleteFunc(slices.Clone(refs), func(r IntentRef) bool { return !r.Valid() })...)
	}
}

func NewOutboundIntent(recipient RecipientProfile, purpose visiblewrite.IntentPurpose, opts ...OutboundIntentOption) OutboundIntent {
	if !purpose.Valid() {
		purpose = visiblewrite.PurposeInform
	}
	intent := OutboundIntent{recipient: recipient, purpose: purpose}
	for _, opt := range opts {
		if opt != nil {
			opt(&intent)
		}
	}
	return intent
}
func (i OutboundIntent) Recipient() RecipientProfile         { return i.recipient }
func (i OutboundIntent) Purpose() visiblewrite.IntentPurpose { return i.purpose }
func (i OutboundIntent) Topic() string                       { return i.topic }
func (i OutboundIntent) WhyNow() string                      { return i.whyNow }
func (i OutboundIntent) RequestedAction() string             { return i.requestedAction }
func (i OutboundIntent) DisclosableFacts() []DisclosableFact { return slices.Clone(i.facts) }
func (i OutboundIntent) Refs() []IntentRef                   { return slices.Clone(i.refs) }
func (i OutboundIntent) DecisionEvidence() string            { return i.decisionEvidence }
func (i OutboundIntent) HasExplicitFacts() bool              { return i.explicitFacts }
func (i OutboundIntent) UsesExplicitIntent() bool            { return i.HasContent() && !i.synthesizedFromDraft }
func (i OutboundIntent) HasContent() bool {
	return len(i.facts) > 0 || i.requestedAction != "" || len(i.refs) > 0
}

// CompletionRequest, CompletionResponse, and Completer define the single-clock tool-less LLM port.
type CompletionRequest struct {
	systemPrompt, userPrompt string
	maxTokens                int
	temperature              float64
}

func (r CompletionRequest) SystemPrompt() string { return r.systemPrompt }
func (r CompletionRequest) UserPrompt() string   { return r.userPrompt }
func (r CompletionRequest) MaxTokens() int       { return r.maxTokens }
func (r CompletionRequest) Temperature() float64 { return r.temperature }

type CompletionResponse struct {
	text, modelName           string
	truncated                 bool
	inputTokens, outputTokens int
}

func NewCompletionResponse(text string, truncated bool, modelName string, inTok, outTok int) CompletionResponse {
	return CompletionResponse{text, strings.TrimSpace(modelName), truncated, max(0, inTok), max(0, outTok)}
}
func (r CompletionResponse) Text() string      { return r.text }
func (r CompletionResponse) Truncated() bool   { return r.truncated }
func (r CompletionResponse) ModelName() string { return r.modelName }
func (r CompletionResponse) InputTokens() int  { return r.inputTokens }
func (r CompletionResponse) OutputTokens() int { return r.outputTokens }

type Completer interface {
	Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

type CoreComposeResult struct {
	text, candidateText, rejectCode, modelName string
	preSendWarnings, guardCodes                []string
	adopted, degraded, safetyRejected          bool
	modelCalled, truncated                     bool
	outcome                                    OutcomeKind
	fallback                                   FallbackReason
	inputTokens, outputTokens                  int
	latencyMS                                  int64
}

func (r CoreComposeResult) Text() string              { return r.text }
func (r CoreComposeResult) CandidateText() string     { return r.candidateText }
func (r CoreComposeResult) PreSendWarnings() []string { return slices.Clone(r.preSendWarnings) }
func (r CoreComposeResult) Adopted() bool             { return r.adopted }
func (r CoreComposeResult) Degraded() bool            { return r.degraded }
func (r CoreComposeResult) SafetyRejected() bool      { return r.safetyRejected }
func (r CoreComposeResult) Outcome() OutcomeKind      { return r.outcome }
func (r CoreComposeResult) Fallback() FallbackReason  { return r.fallback }
func (r CoreComposeResult) RejectCode() string        { return r.rejectCode }
func (r CoreComposeResult) GuardCodes() []string      { return slices.Clone(r.guardCodes) }
func (r CoreComposeResult) ModelCalled() bool         { return r.modelCalled }
func (r CoreComposeResult) ModelName() string         { return r.modelName }
func (r CoreComposeResult) InputTokens() int          { return r.inputTokens }
func (r CoreComposeResult) OutputTokens() int         { return r.outputTokens }
func (r CoreComposeResult) Truncated() bool           { return r.truncated }
func (r CoreComposeResult) LatencyMS() int64          { return r.latencyMS }

// CoreCompose runs the single-clock, tool-less domain-neutral communication primitive strictly from
// OutboundIntent + bounded ContextPack snippets, screens every candidate through deterministic
// airlock & ungrounded-URL checks, and degrades safely to plain disclosable_facts on any fault.
func CoreCompose(ctx context.Context, completer Completer, intent OutboundIntent, env visiblewrite.Envelope, pack ContextPack, budget time.Duration, nowFn func() time.Time) CoreComposeResult {
	if nowFn == nil {
		nowFn = time.Now
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())
	screenEnv, prep, degradedText := prepareIntentEnvelope(env, intent)
	if completer == nil {
		return CoreComposeResult{text: degradedText, degraded: true, outcome: OutcomeSkippedUnconfigured, fallback: FallbackModelUnconfigured}
	}
	if !intent.HasContent() {
		return CoreComposeResult{text: degradedText, degraded: true, outcome: OutcomeSkippedIneligible, fallback: FallbackEmptyOutput}
	}
	isDoc := intent.Recipient().Audience() == AudienceDoc || env.Channel() == visiblewrite.ChannelDoc
	maxTokens, effBudget := coreDefaultMaxTokens, DefaultIMDeadline
	if isDoc {
		maxTokens = coreDocMaxTokens
	}
	if isDoc || env.Origin() == visiblewrite.OriginInboxAgent || env.Channel() == visiblewrite.ChannelEmail {
		effBudget = DefaultDocDeadline
		if budget > 0 {
			effBudget = min(budget, DefaultDocDeadline)
		}
	} else if budget > 0 {
		effBudget = min(budget, MaxIMDeadline)
	}
	runCtx, cancel := context.WithTimeout(ctx, effBudget)
	defer cancel()

	start := nowFn()
	resp, err := completer.Complete(runCtx, CompletionRequest{coreComposeSystemPrompt, buildCoreUserPrompt(intent, prep.SlotTable(), pack), maxTokens, coreDefaultTemperature})
	base := CoreComposeResult{
		text: degradedText, degraded: true, modelCalled: true, modelName: resp.ModelName(),
		inputTokens: resp.InputTokens(), outputTokens: resp.OutputTokens(), truncated: resp.Truncated(),
		latencyMS: max(int64(0), nowFn().Sub(start).Milliseconds()),
	}
	if err != nil {
		base.outcome, base.fallback = OutcomeFallbackError, FallbackProviderError
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			base.outcome, base.fallback = OutcomeFallbackTimeout, FallbackTimeout
		}
		return base
	}
	if resp.Truncated() {
		base.rejectCode, base.outcome, base.fallback = "truncated_output", OutcomeFallbackError, FallbackEmptyOutput
		return base
	}
	candText, warnings := parseCoreModelOutput(resp.Text())
	base.preSendWarnings = warnings
	if strings.TrimSpace(candText) == "" {
		base.outcome, base.fallback = OutcomeFallbackError, FallbackEmptyOutput
		return base
	}
	base.candidateText = candText
	return screenCoreCandidate(base, screenEnv, prep, intent, pack, candText, degradedText)
}

func buildCoreUserPrompt(intent OutboundIntent, table visiblewrite.SlotTable, pack ContextPack) string {
	type factWire struct {
		Text       string `json:"text"`
		Epistemic  string `json:"epistemic,omitempty"`
		Provenance string `json:"provenance,omitempty"`
	}
	type refWire struct {
		Ref              string `json:"id,omitempty"`
		Title            string `json:"title,omitempty"`
		Href             string `json:"url"`
		MissingURLReason string `json:"missing_url_reason,omitempty"`
	}
	type slotWire struct {
		Token     string `json:"placeholder"`
		SlotClass string `json:"kind"`
		Label     string `json:"label,omitempty"`
	}
	rec := intent.Recipient()
	p := struct {
		Recipient struct {
			Surface        string `json:"audience"`
			ExternalHuman  bool   `json:"external_human"`
			RecipientCount int    `json:"recipient_count,omitempty"`
			Register       string `json:"register,omitempty"`
			Privacy        string `json:"privacy_scope,omitempty"`
			ToneCue        string `json:"tone_cue,omitempty"`
		} `json:"recipient"`
		Purpose          string     `json:"purpose"`
		Topic            string     `json:"topic,omitempty"`
		WhyNow           string     `json:"why_now,omitempty"`
		RequestedAction  string     `json:"requested_action,omitempty"`
		DisclosableFacts []factWire `json:"disclosable_facts,omitempty"`
		Refs             []refWire  `json:"refs,omitempty"`
		DecisionEvidence string     `json:"decision_evidence,omitempty"`
		ThreadSnippets   []string   `json:"thread_snippets,omitempty"`
		RequiredSlots    []slotWire `json:"required_slots,omitempty"`
	}{
		Purpose: intent.Purpose().String(), Topic: intent.Topic(), WhyNow: intent.WhyNow(),
		RequestedAction: intent.RequestedAction(), DecisionEvidence: intent.DecisionEvidence(), ThreadSnippets: pack.AllowedSnippetTexts(),
	}
	p.Recipient.Surface, p.Recipient.ExternalHuman, p.Recipient.RecipientCount = rec.Audience().String(), rec.ExternalHuman(), rec.RecipientCount()
	p.Recipient.Register, p.Recipient.Privacy, p.Recipient.ToneCue = rec.Register().String(), rec.Privacy().String(), rec.Cue()
	for _, f := range intent.DisclosableFacts() {
		p.DisclosableFacts = append(p.DisclosableFacts, factWire{f.Text(), f.Epistemic().String(), f.Provenance()})
	}
	for _, r := range intent.Refs() {
		href, reason := "", r.MissingURLReason()
		if visiblewrite.IsSafeHTTPURL(r.URL()) {
			href = r.URL()
		} else {
			reason = cmp.Or(reason, "no link available")
		}
		p.Refs = append(p.Refs, refWire{r.ID(), r.Title(), href, reason})
	}
	for _, slot := range table.Slots() {
		if slot.Authorized() {
			p.RequiredSlots = append(p.RequiredSlots, slotWire{visiblewrite.FormatSlotPlaceholder(slot.ID()), slot.Kind().String(), safeSlotLabel(slot)})
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(p)
	return strings.TrimSpace(buf.String())
}

func parseCoreModelOutput(raw string) (string, []string) {
	trimmed := strings.TrimSpace(normalizeLF(raw))
	if trimmed == "" {
		return "", nil
	}
	body, fenced := trimmed, false
	if strings.HasPrefix(body, "```") {
		fenced = true
		_, rest, ok := strings.Cut(body, "\n")
		end := strings.LastIndex(rest, "```")
		if !ok || end < 0 || strings.TrimSpace(rest[end+3:]) != "" {
			return "", nil
		}
		body = strings.TrimSpace(rest[:end])
	}
	if fenced || strings.HasPrefix(body, "{") {
		var out struct {
			Text            string   `json:"text"`
			PreSendWarnings []string `json:"pre_send_warnings,omitempty"`
		}
		dec := json.NewDecoder(strings.NewReader(body))
		var trailing any
		if dec.Decode(&out) != nil || dec.Decode(&trailing) != io.EOF {
			return "", nil
		}
		return strings.TrimSpace(normalizeLF(out.Text)), sanitizeCoreWarnings(out.PreSendWarnings, coreMaxPreSendWarnings, coreMaxWarningRunes)
	}
	if strings.Contains(body, `"pre_send_warnings"`) || (strings.Contains(body, "{") && (strings.Contains(body, `"text":`) || strings.Contains(body, `"text" :`))) {
		return "", nil
	}
	return trimmed, nil
}

func collectIntentURLs(intent OutboundIntent) []string {
	var out []string
	for _, r := range intent.Refs() {
		if visiblewrite.IsSafeHTTPURL(r.URL()) {
			out = append(out, r.URL())
		}
	}
	for _, f := range intent.DisclosableFacts() {
		out = append(out, visiblewrite.ExtractHTTPURLs(f.Text())...)
	}
	return append(out, visiblewrite.ExtractHTTPURLs(intent.DecisionEvidence())...)
}

func prepareIntentEnvelope(env visiblewrite.Envelope, intent OutboundIntent) (visiblewrite.Envelope, visiblewrite.PreparedWrite, string) {
	links := collectIntentURLs(intent)
	if !intent.UsesExplicitIntent() {
		if len(links) == 0 {
			prep := visiblewrite.PrepareEnvelope(env)
			return env, prep, prep.BaselineBody()
		}
		updated := cloneIntentEnvelope(env, env.Draft(), env.Ask(), append(env.Links(), links...))
		prep := visiblewrite.PrepareEnvelope(updated)
		return updated, prep, prep.BaselineBody()
	}
	var parts []string
	for _, f := range intent.DisclosableFacts() {
		parts = append(parts, f.Text())
	}
	joined := strings.Join(parts, "\n")
	for _, r := range intent.Refs() {
		label := cmp.Or(r.Title(), r.ID())
		if r.Title() != "" && r.ID() != "" && !strings.Contains(r.Title(), r.ID()) {
			label = r.Title() + " (" + r.ID() + ")"
		}
		if visiblewrite.IsSafeHTTPURL(r.URL()) {
			if !strings.Contains(joined, r.URL()) {
				entry := r.URL()
				if label != "" {
					entry = label + ": " + r.URL()
				}
				parts = append(parts, entry)
			}
		} else if label != "" && ((r.ID() == "" || !strings.Contains(joined, r.ID())) || (r.MissingURLReason() != "" && !strings.Contains(joined, r.MissingURLReason()))) {
			parts = append(parts, label+" ("+cmp.Or(r.MissingURLReason(), "no link available")+")")
		}
	}
	if ask := intent.RequestedAction(); ask != "" && !strings.Contains(joined, ask) {
		parts = append(parts, ask)
	}
	degraded := prependMissingMentions(strings.TrimSpace(strings.Join(parts, "\n")), env.Mentions(), env.Policy().Format())
	updated := cloneIntentEnvelope(env, degraded, cmp.Or(intent.RequestedAction(), env.Ask()), links)
	prep := visiblewrite.PrepareEnvelope(updated)
	return updated, prep, prep.BaselineBody()
}

func screenCoreCandidate(res CoreComposeResult, env visiblewrite.Envelope, prep visiblewrite.PreparedWrite, intent OutboundIntent, pack ContextPack, candidateText, degradedText string) CoreComposeResult {
	if hasUngroundedHTTPURL(candidateText, prep, intent) {
		res.safetyRejected, res.rejectCode, res.guardCodes = true, "fabricated_url", []string{visiblewrite.DiagUnauthorizedFreeTextURL.String()}
		res.outcome, res.fallback = OutcomeFallbackGuard, FallbackGuard
		return res
	}
	sourceText := prep.NormalizedDraft()
	snippets := []string{intent.Topic(), intent.WhyNow(), intent.RequestedAction(), intent.DecisionEvidence()}
	var factLines []string
	for _, f := range intent.DisclosableFacts() {
		factLines, snippets = append(factLines, f.Text()), append(snippets, f.Text())
	}
	for _, r := range intent.Refs() {
		snippets = append(snippets, r.ID(), r.Title(), r.MissingURLReason())
	}
	if intent.UsesExplicitIntent() {
		sourceText = strings.Join(append(factLines, intent.RequestedAction()), "\n")
	}
	register := effectiveAudienceRegister(env, pack)
	if intent.Recipient().Register() == visiblewrite.RegisterExecutive {
		register = visiblewrite.RegisterExecutive
	} else if register != visiblewrite.RegisterExecutive && intent.Recipient().RegisterExplicit() {
		register = intent.Recipient().Register()
	}
	screen := screenCandidate(env, prep, pack, sourceText, degradedText, snippets, register, pack.ColdStart() || GroupReviewRequired(env, pack) || intent.UsesExplicitIntent(), candidateText)
	if !screen.Adopted() {
		res.rejectCode, res.guardCodes, res.outcome, res.fallback = screen.RejectCode(), screen.GuardCodes(), OutcomeFallbackGuard, FallbackGuard
		if screen.RejectCode() == "length_budget_exceeded" {
			res.outcome, res.fallback = OutcomeFallbackLengthBudget, FallbackLengthBudget
		} else {
			res.safetyRejected = true
		}
		return res
	}
	res.text, res.candidateText, res.adopted, res.degraded, res.outcome, res.fallback = screen.Text(), screen.Text(), true, false, OutcomeComposed, FallbackNone
	return res
}

func hasUngroundedHTTPURL(candidate string, prep visiblewrite.PreparedWrite, intent OutboundIntent) bool {
	sources := append(prep.SlotTable().AuthorizedURLs(), collectIntentURLs(intent)...)
	if !intent.UsesExplicitIntent() {
		sources = append(sources, visiblewrite.ExtractHTTPURLs(prep.NormalizedDraft())...)
	}
	allowed := make(map[string]struct{}, len(sources))
	for _, raw := range sources {
		if k := visiblewrite.NormalizeURLKey(raw); k != "" {
			allowed[k] = struct{}{}
		}
	}
	return slices.ContainsFunc(visiblewrite.ExtractHTTPURLs(candidate), func(raw string) bool {
		k := visiblewrite.NormalizeURLKey(raw)
		_, ok := allowed[k]
		return k == "" || !ok
	})
}
