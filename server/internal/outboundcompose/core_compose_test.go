package outboundcompose

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type stubCompleter struct {
	fn    func(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
	calls int
	last  CompletionRequest
}

func (s *stubCompleter) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	s.calls++
	s.last = req
	return s.fn(ctx, req)
}

func newTestIMEnvelope(actionID, draft string, mentions ...visiblewrite.MentionRef) visiblewrite.Envelope {
	policy, _ := visiblewrite.LookupBuiltin("message_send")
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelIM, "oc_peer_1")),
	}
	if len(mentions) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentions))
	}
	return visiblewrite.NewEnvelope(policy, draft, opts...)
}

func TestCoreComposeJSONStructuredWarningsPlainFallbackAndEmptyRefsPrompt(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	// 1. Structured JSON output separates recipient Text from sender PreSendWarnings cleanly,
	//    strips fenced JSON wrappers, and omits empty refs from the prompt payload.
	comp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(
			"```json\n{\"text\":\"The nightly sync finished at 02:15 with 0 errors. Please confirm if we can unlock the rollout.\",\"pre_send_warnings\":[\"Unverified internal term kept verbatim: X9-gate\",\"  Unverified internal term kept verbatim: X9-gate  \"]}\n```",
			false, "test-model-1", 120, 48,
		), nil
	}}
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "engineering peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("The nightly sync finished at 02:15 with 0 errors.", visiblewrite.EpistemicObserved, "job_log"),
		}),
		WithRequestedAction("Please confirm if we can unlock the rollout."),
	)
	// Raw env.Draft contains an internal note that MUST NOT leak into the prompt or output.
	env := newTestIMEnvelope("act-json-1", "INTERNAL MONOLOGUE https://secret.internal/private-note")
	res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultIMDeadline, clock)

	if !res.Adopted() || res.Degraded() || res.SafetyRejected() {
		t.Fatalf("expected adopted result, got adopted=%v degraded=%v safety=%v reject=%q guards=%v",
			res.Adopted(), res.Degraded(), res.SafetyRejected(), res.RejectCode(), res.GuardCodes())
	}
	if strings.Contains(res.Text(), "X9-gate") || strings.Contains(res.Text(), "pre_send_warnings") {
		t.Fatalf("sender pre_send_warnings leaked into recipient text: %q", res.Text())
	}
	if warnings := res.PreSendWarnings(); len(warnings) != 1 || warnings[0] != "Unverified internal term kept verbatim: X9-gate" {
		t.Fatalf("PreSendWarnings = %#v, want 1 deduplicated warning", warnings)
	}
	if res.ModelName() != "test-model-1" || res.InputTokens() != 120 || res.OutputTokens() != 48 {
		t.Fatalf("usage metadata mismatch: model=%q in=%d out=%d", res.ModelName(), res.InputTokens(), res.OutputTokens())
	}
	// Verify prompt JSON omits empty "refs" and excludes raw env.Draft internal monologue.
	if strings.Contains(comp.last.UserPrompt(), "INTERNAL MONOLOGUE") || strings.Contains(comp.last.UserPrompt(), "secret.internal") {
		t.Fatalf("raw env.Draft leaked into CoreCompose user prompt: %s", comp.last.UserPrompt())
	}
	var promptObj map[string]any
	if err := json.Unmarshal([]byte(comp.last.UserPrompt()), &promptObj); err != nil {
		t.Fatalf("prompt is not valid JSON: %v", err)
	}
	if _, hasRefs := promptObj["refs"]; hasRefs {
		t.Fatalf("empty refs must be omitted from prompt JSON so model does not mention missing links: %s", comp.last.UserPrompt())
	}
	if _, hasEv := promptObj["decision_evidence"]; hasEv {
		t.Fatalf("empty decision_evidence must be omitted from prompt JSON: %s", comp.last.UserPrompt())
	}

	// 2. Graceful plain-text fallback when model returns bare prose instead of JSON.
	plainComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("The nightly sync finished at 02:15 with 0 errors. Can we unlock the rollout?", false, "test-model-2", 90, 22), nil
	}}
	resPlain := CoreCompose(context.Background(), plainComp, intent, env, ContextPack{}, DefaultIMDeadline, clock)
	if !resPlain.Adopted() || resPlain.Degraded() || len(resPlain.PreSendWarnings()) != 0 {
		t.Fatalf("plain-text fallback failed: adopted=%v degraded=%v warnings=%v", resPlain.Adopted(), resPlain.Degraded(), resPlain.PreSendWarnings())
	}
	if resPlain.Text() != "The nightly sync finished at 02:15 with 0 errors. Can we unlock the rollout?" {
		t.Fatalf("unexpected plain text: %q", resPlain.Text())
	}
}

func TestCoreComposeBareIDMissingURLAndFabricatedURLFailClosed(t *testing.T) {
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "cross-team stakeholder")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Daily sync job 305108658 failed during the morning run.", visiblewrite.EpistemicObserved, "monitor"),
		}),
		WithRequestedAction("Could you check whether we should rerun it?"),
		WithIntentRefs([]IntentRef{
			NewIntentRef("305108658", "Daily sync job", "", "no console URL available"),
		}),
	)
	env := newTestIMEnvelope("act-bare-id", "INTERNAL WORK NOTE https://internal.example/leak/305108658")

	// Honest writer preserving bare ID and missing-link reason passes cleanly.
	honest := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
		if !strings.Contains(req.UserPrompt(), `"missing_url_reason":"no console URL available"`) {
			t.Errorf("prompt missing explicit missing_url_reason: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"Daily sync job 305108658 failed during the morning run (no console link available). Could you check whether we should rerun it?","pre_send_warnings":["No console URL available for 305108658"]}`, false, "honest-m", 80, 30), nil
	}}
	okRes := CoreCompose(context.Background(), honest, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if !okRes.Adopted() || okRes.SafetyRejected() {
		t.Fatalf("honest bare-ID writer should pass: reject=%q guards=%v", okRes.RejectCode(), okRes.GuardCodes())
	}
	if !strings.Contains(okRes.Text(), "305108658") || strings.Contains(okRes.Text(), "http://") || strings.Contains(okRes.Text(), "https://") {
		t.Fatalf("unexpected honest output: %q", okRes.Text())
	}

	// Adversarial writer fabricating a console URL MUST fail closed and degrade to plain facts without any URL.
	fabricator := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"Daily sync job 305108658 failed: https://console.example.com/jobs/305108658. Could you check?"}`, false, "bad-m", 80, 30), nil
	}}
	rejRes := CoreCompose(context.Background(), fabricator, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if rejRes.Adopted() || !rejRes.SafetyRejected() || rejRes.RejectCode() != "fabricated_url" {
		t.Fatalf("expected fail-closed fabricated_url rejection, got adopted=%v safety=%v reject=%q", rejRes.Adopted(), rejRes.SafetyRejected(), rejRes.RejectCode())
	}
	if strings.Contains(rejRes.Text(), "console.example.com") || strings.Contains(rejRes.Text(), "internal.example") {
		t.Fatalf("degraded output leaked fabricated or raw-draft URL: %q", rejRes.Text())
	}
	if !strings.Contains(rejRes.Text(), "305108658") || !strings.Contains(rejRes.Text(), "no console URL available") {
		t.Fatalf("degraded output missing plain disclosable facts/ref reason: %q", rejRes.Text())
	}
}

func TestCoreComposeSingleClockTimeoutCancelsContextAndDegradesSafely(t *testing.T) {
	ctxCanceled := make(chan error, 1)
	slow := &stubCompleter{fn: func(ctx context.Context, _ CompletionRequest) (CompletionResponse, error) {
		<-ctx.Done()
		ctxCanceled <- ctx.Err()
		return CompletionResponse{}, ctx.Err()
	}}
	rec := NewRecipientProfile(AudienceIMGroup, true, 4, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "group channel")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Release v2.4 passed smoke checks.", visiblewrite.EpistemicObserved, "ci"),
		}),
		WithRequestedAction("Let us know if anyone needs a hold."),
	)
	env := newTestIMEnvelope("act-timeout", "RAW INTERNAL SCRATCHPAD DO NOT SEND")

	res := CoreCompose(context.Background(), slow, intent, env, ContextPack{}, 25*time.Millisecond, nil)
	if res.Adopted() || !res.Degraded() || res.Outcome() != OutcomeFallbackTimeout || res.Fallback() != FallbackTimeout {
		t.Fatalf("expected timeout degradation, got adopted=%v degraded=%v outcome=%s fallback=%s",
			res.Adopted(), res.Degraded(), res.Outcome(), res.Fallback())
	}
	select {
	case err := <-ctxCanceled:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded cancellation on upstream Completer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("upstream Completer context was not canceled on single-clock timeout")
	}
	if strings.Contains(res.Text(), "RAW INTERNAL SCRATCHPAD") {
		t.Fatalf("degraded fallback leaked raw env.Draft monologue: %q", res.Text())
	}
	if !strings.Contains(res.Text(), "Release v2.4 passed smoke checks.") || !strings.Contains(res.Text(), "Let us know if anyone needs a hold.") {
		t.Fatalf("degraded fallback did not assemble plain disclosable facts + ask: %q", res.Text())
	}
}

func TestCoreComposeExplicitIntentMentionsPreservedAndDropRejected(t *testing.T) {
	mention := visiblewrite.NewMentionRef("ou_alice", "Alice", "")
	rec := NewRecipientProfile(AudienceIMGroup, true, 3, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "group channel")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeAsk,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Staging canary passed with 0 errors.", visiblewrite.EpistemicObserved, "ci"),
		}),
		WithRequestedAction("Please confirm if we can promote to prod."),
	)
	env := newTestIMEnvelope("act-mention-1", "RAW INTERNAL MONOLOGUE @Alice do not send", mention)

	// (a) Composed output keeping @Alice passes Airlock cleanly without leaking raw draft.
	keepComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"@Alice Staging canary passed with 0 errors—can we promote to prod?"}`, false, "m1", 50, 20), nil
	}}
	okRes := CoreCompose(context.Background(), keepComp, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if !okRes.Adopted() || okRes.Degraded() || !strings.Contains(okRes.Text(), "@Alice") || strings.Contains(okRes.Text(), "INTERNAL MONOLOGUE") {
		t.Fatalf("expected adopted mention-preserving output, got adopted=%v degraded=%v text=%q", okRes.Adopted(), okRes.Degraded(), okRes.Text())
	}

	// (b) Model dropping @Alice MUST fail Airlock and degrade cleanly WITH @Alice and WITHOUT raw draft!
	dropComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(`{"text":"Staging canary passed with 0 errors—can we promote to prod?"}`, false, "m1", 50, 20), nil
	}}
	dropRes := CoreCompose(context.Background(), dropComp, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if dropRes.Adopted() || !dropRes.Degraded() {
		t.Fatalf("mention-dropping candidate must fail closed: adopted=%v degraded=%v guards=%v", dropRes.Adopted(), dropRes.Degraded(), dropRes.GuardCodes())
	}
	if !strings.Contains(dropRes.Text(), "@Alice") || !strings.Contains(dropRes.Text(), "Staging canary passed") || strings.Contains(dropRes.Text(), "INTERNAL MONOLOGUE") {
		t.Fatalf("degraded output must preserve @Alice + disclosable facts without leaking raw draft: %q", dropRes.Text())
	}
}

func TestCoreComposeStrictJSONParsingAndTruncationFailClosed(t *testing.T) {
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Canary deploy completed cleanly.", visiblewrite.EpistemicObserved, "ci"),
		}),
	)
	env := newTestIMEnvelope("act-parse-1", "RAW DRAFT")

	failCases := []struct {
		name      string
		raw       string
		truncated bool
		wantWarn  string
	}{
		{name: "empty_text_json", raw: `{"text":"","pre_send_warnings":["check\nline\u200bbreak"]}`, wantWarn: "check linebreak"},
		{name: "multi_json_objects", raw: "{\"text\":\"Hi\"}\n{\"text\":\"Bye\"}"},
		{name: "truncated_valid_json", raw: `{"text":"Canary deploy completed cleanly."}`, truncated: true},
		{name: "preamble_plus_json", raw: "Sure, here is the message:\n{\n  \"text\": \"Canary deploy completed cleanly.\"\n}"},
		{name: "unclosed_fence", raw: "```json\n{\"text\":\"Canary deploy completed cleanly.\"}"},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.raw, tc.truncated, "m1", 40, 20), nil
			}}
			res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultIMDeadline, nil)
			if res.Adopted() || !res.Degraded() {
				t.Fatalf("%s must fail closed and degrade, got adopted=%v text=%q", tc.name, res.Adopted(), res.Text())
			}
			if strings.Contains(res.Text(), `"text"`) || strings.Contains(res.Text(), "```") || strings.Contains(res.Text(), "RAW DRAFT") {
				t.Fatalf("%s leaked raw JSON/fence/draft into degraded text: %q", tc.name, res.Text())
			}
			if tc.wantWarn != "" && (len(res.PreSendWarnings()) != 1 || res.PreSendWarnings()[0] != tc.wantWarn) {
				t.Fatalf("PreSendWarnings = %#v, want [%q]", res.PreSendWarnings(), tc.wantWarn)
			}
		})
	}

	// Genuine non-envelope plain prose containing {env} keeps plain-text compatibility.
	proseComp := &stubCompleter{fn: func(_ context.Context, _ CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("Canary deploy completed cleanly; please verify {env} health.", false, "m1", 40, 20), nil
	}}
	proseRes := CoreCompose(context.Background(), proseComp, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if !proseRes.Adopted() || proseRes.Text() != "Canary deploy completed cleanly; please verify {env} health." {
		t.Fatalf("plain prose with {env} should be accepted: adopted=%v text=%q", proseRes.Adopted(), proseRes.Text())
	}
}

func TestCoreComposeURLParityBalancedParensCommasTrailingSlashAndUnsafeSchemes(t *testing.T) {
	rec := NewRecipientProfile(AudienceIMDM, true, 1, visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared, "peer")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeInform,
		WithDisclosableFacts([]DisclosableFact{
			NewDisclosableFact("Logs and docs are ready for review.", visiblewrite.EpistemicObserved, "ops"),
		}),
		WithIntentRefs([]IntentRef{
			NewIntentRef("logs", "Logs", "https://logs.example.com/q?env=prod,staging", ""),
			NewIntentRef("wiki", "Go docs", "https://en.wikipedia.org/wiki/Go_(programming_language)", ""),
			NewIntentRef("", "", "https://docs.example.com/", ""),
			NewIntentRef("bad1", "Bad JS", "javascript:alert(1)", "unsafe"),
			NewIntentRef("bad2", "Bad UserInfo", "https://user:pass@evil.example.com/x", "unsafe"),
		}),
	)
	env := newTestIMEnvelope("act-urls-1", "raw")

	// Model emits balanced-paren Wikipedia URL, comma query URL, and trailing-slash-normalized URL.
	comp := &stubCompleter{fn: func(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
		if strings.Contains(req.UserPrompt(), "javascript:") || strings.Contains(req.UserPrompt(), "user:pass@") {
			t.Errorf("unsafe URL scheme or userinfo leaked into prompt: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"Logs: https://logs.example.com/q?env=prod,staging\nRef: https://en.wikipedia.org/wiki/Go_(programming_language)\nDocs: https://docs.example.com"}`, false, "m1", 60, 40), nil
	}}
	res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if !res.Adopted() || res.SafetyRejected() {
		t.Fatalf("expected valid balanced-paren/comma/trailing-slash URLs to pass Airlock, got reject=%q guards=%v", res.RejectCode(), res.GuardCodes())
	}

	// Degraded output with empty ref label must not prefix ": " and must not leak unsafe URLs.
	deg := CoreCompose(context.Background(), nil, intent, env, ContextPack{}, DefaultIMDeadline, nil)
	if strings.Contains(deg.Text(), "\n: https://docs.example.com/") || strings.Contains(deg.Text(), "javascript:") || strings.Contains(deg.Text(), "user:pass@") {
		t.Fatalf("unexpected degraded URL formatting or unsafe leak: %q", deg.Text())
	}
	if !strings.Contains(deg.Text(), "https://docs.example.com/") {
		t.Fatalf("expected empty-label safe URL in degraded output: %q", deg.Text())
	}
}

func TestCoreComposeActionRefsOnlyExplicitIntentAndNegativeDocBudget(t *testing.T) {
	// Explicit intent with only requested_action + refs (no facts) uses explicit intent path,
	// preserves RegisterExecutive from env when intent omits explicit register, and rejects negative doc budget.
	rec := NewRecipientProfile(AudienceDoc, true, 2, visiblewrite.AudienceRegister{}, visiblewrite.PrivacyExternalShared, "exec")
	intent := NewOutboundIntent(
		rec, visiblewrite.PurposeReview,
		WithRequestedAction("Please sign off on Q4 launch scope."),
		WithIntentRefs([]IntentRef{NewIntentRef("DOC-42", "Q4 Launch Plan", "", "no link yet")}),
	)
	if !intent.UsesExplicitIntent() {
		t.Fatal("explicit intent with requested_action+refs must set UsesExplicitIntent()=true")
	}
	policy, _ := visiblewrite.LookupBuiltin("feishu_doc")
	env := visiblewrite.NewEnvelope(
		policy, "SECRET RAW WORK NOTES",
		visiblewrite.WithActionID("act-doc-1"),
		visiblewrite.WithChannel(visiblewrite.ChannelDoc),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithAudienceRegister(visiblewrite.RegisterExecutive),
	)
	comp := &stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		if ctx.Err() != nil {
			t.Errorf("negative budget unexpectedly expired context: %v", ctx.Err())
		}
		if strings.Contains(req.UserPrompt(), "SECRET RAW WORK NOTES") {
			t.Errorf("raw draft leaked into explicit action+refs intent prompt: %s", req.UserPrompt())
		}
		return NewCompletionResponse(`{"text":"## Q4 Launch Plan\n\nPlease sign off on Q4 launch scope (DOC-42, no link yet)."}`, false, "m1", 50, 25), nil
	}}
	res := CoreCompose(context.Background(), comp, intent, env, ContextPack{}, -5*time.Second, nil)
	if !res.Adopted() || res.Degraded() {
		t.Fatalf("expected doc explicit-intent composition with negative budget guard to succeed, got adopted=%v reject=%q guards=%v", res.Adopted(), res.RejectCode(), res.GuardCodes())
	}
}
