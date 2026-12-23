package outboundcompose

import (
	"strings"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// HookScreen is the authoritative, Composer-free verdict for one candidate
// returned by a domain-neutral outboundhook provider. It runs only the
// deterministic visiblewrite airlock guard sequence (fence/invisible rejection,
// slot/URL/mention integrity, single-pass slot rendering, retention and the
// post-expansion length budget). It never invokes a model, breaker, dialect
// detector or Group Review: those product signals are owned by the
// outbound-style extension and arrive back as classified hook annotations.
//
// A failed screen is fail-open: BaselineText is exactly the prepared original
// draft and Adopted is false with a closed, anonymous RejectCode.
type HookScreen struct {
	adopted      bool
	rejectCode   string
	text         string
	baselineText string
	guardCodes   []string
}

// Adopted reports whether the candidate passed every airlock stage.
func (s HookScreen) Adopted() bool { return s.adopted }

// RejectCode returns a closed, anonymous classification safe for logs when the
// candidate was rejected. It is empty when adopted.
func (s HookScreen) RejectCode() string { return s.rejectCode }

// Text returns the rendered, accepted candidate text when adopted; otherwise the
// deterministic baseline text.
func (s HookScreen) Text() string { return s.text }

// BaselineText returns the prepared original draft, always.
func (s HookScreen) BaselineText() string { return s.baselineText }

// GuardCodes returns the closed airlock diagnostic codes (defensive copy).
func (s HookScreen) GuardCodes() []string {
	return append([]string(nil), s.guardCodes...)
}

// ScreenHookCandidate runs the authoritative post-generation guard sequence over
// a provider candidate without invoking the model, breaker, dedup, dialect or
// Group Review. The caller fails open to s.BaselineText() on any rejection.
func ScreenHookCandidate(env visiblewrite.Envelope, pack ContextPack, candidate HookCandidate) HookScreen {
	prep := visiblewrite.PrepareEnvelope(env)
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())
	return screenCandidate(
		env, prep, pack,
		prep.NormalizedDraft(), prep.BaselineBody(),
		nil, effectiveAudienceRegister(env, pack),
		pack.ColdStart() || GroupReviewRequired(env, pack),
		candidate.text,
	)
}

func screenCandidate(
	env visiblewrite.Envelope,
	prep visiblewrite.PreparedWrite,
	pack ContextPack,
	sourceText, lengthAnchor string,
	extraSnippets []string,
	register visiblewrite.AudienceRegister,
	coldStart bool,
	rawCandidate string,
) HookScreen {
	baseline := prep.BaselineBody()
	baselineScreen := func(code string, diags []visiblewrite.Diagnostic) HookScreen {
		return HookScreen{
			adopted:      false,
			rejectCode:   code,
			text:         baseline,
			baselineText: baseline,
			guardCodes:   closedGuardCodes(diags),
		}
	}

	candidateText := strings.TrimSpace(normalizeLF(rawCandidate))
	if candidateText == "" {
		return baselineScreen("empty_candidate", nil)
	}
	if !containsFencedCodeBlock(sourceText) && containsFencedCodeBlock(candidateText) {
		diags := []visiblewrite.Diagnostic{visiblewrite.NewDiagnostic(visiblewrite.DiagRawNativeTag, "fence", "unexpected fenced code block in composed output")}
		return baselineScreen(firstRejectCode(diags, "unexpected_code_fence"), diags)
	}
	if hasDisallowedInvisibleOrControl(sourceText, candidateText) {
		diags := []visiblewrite.Diagnostic{visiblewrite.NewDiagnostic(visiblewrite.DiagInvisibleControlChars, "output", "disallowed invisible or control rune in composed output")}
		return baselineScreen(firstRejectCode(diags, "invisible_control_chars"), diags)
	}
	snippets := pack.AllowedSnippetTexts()
	if len(extraSnippets) > 0 {
		snippets = append(snippets, extraSnippets...)
	}
	val := visiblewrite.ValidateComposedOutput(
		prep.SlotTable(),
		sourceText,
		candidateText,
		register,
		snippets,
		env.Policy().Format(),
	)
	if !val.Valid() {
		diags := val.Diagnostics()
		return baselineScreen(firstRejectCode(diags, "visiblewrite_guard_failed"), diags)
	}
	rendered, renderVal := visiblewrite.RenderSlots(prep.SlotTable(), env.Policy().Format(), candidateText)
	if !renderVal.Valid() {
		diags := renderVal.Diagnostics()
		return baselineScreen(firstRejectCode(diags, "slot_render_failed"), diags)
	}
	if retentionDiags := validateSlotAndLinkRetention(prep, env.Policy().Format(), candidateText, rendered); len(retentionDiags) > 0 {
		return baselineScreen(firstRejectCode(retentionDiags, "slot_retention_failed"), retentionDiags)
	}
	if visiblewrite.ExceedsLengthBudget(lengthAnchor, rendered, coldStart) {
		return baselineScreen("length_budget_exceeded", nil)
	}
	return HookScreen{adopted: true, text: rendered, baselineText: baseline}
}
