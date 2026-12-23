package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type funcCompleter struct {
	fn    func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error)
	calls atomic.Int32
}

func (f *funcCompleter) Complete(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
	f.calls.Add(1)
	return f.fn(ctx, req)
}

func fi1BotDMAndOwnerDMOptions() ([]proto.SenderOption, []assistantwire.InboxOutboundOption) {
	prep := []assistantwire.InboxOutboundOption{
		{
			Key:            "larkcli:bot",
			OptionKey:      "larkcli:bot",
			Connector:      "larkcli",
			Identity:       connectorwire.OutboundIdentityBot,
			ChatScope:      connectorwire.OutboundChatScopeBotDM,
			DispatchTarget: "ou_peer_human",
			ResolvedTarget: "ou_peer_human",
			ResolvedName:   "Peer Human",
			Label:          "Bot",
		},
		{
			Key:            "lark:user",
			OptionKey:      "lark:user",
			Connector:      "lark",
			Identity:       connectorwire.OutboundIdentityUser,
			ChatScope:      connectorwire.OutboundChatScopeOwnerDM,
			DispatchTarget: "ou_peer_human",
			ResolvedTarget: "ou_peer_human",
			ResolvedName:   "Peer Human",
			Label:          "Me (Owner)",
		},
	}
	return outboundvoice.ToProtoSenderOptions(prep, outboundtext.SanitizeDisplay), prep
}

// FI-1: External-human 1:1 DM with default=bot + [botOpt(BotDM), userOpt(OwnerDM)] enters the Core
// communication primitive, renders composed first-draft on the approval card, records a verified
// ActionReceipt, still excludes self-chat and pure bot chats, and makes 0 calls in ModeOff.
func TestFI1DefaultBotExternalHumanDMComposesAndModeOffZeroCalls(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// Seed a pure bot chat in KB to verify pure bot targets are still excluded.
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutChat(&kb.Chat{ID: kb.ChatID("larkcli", "oc_pure_bot"), Source: "larkcli", SourceID: "oc_pure_bot", Kind: "bot", Name: "Alert Bot", Created: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	host.kbEng = &kb.Engine{Store: st}

	shadowProv := &hookShadowProvider{id: "shadow-probe", prepareRes: outboundhookwire.PrepareResult{Text: "unused"}}
	shadowSrc := &hookShadowSource{}
	shadowSrc.set(shadowProv)

	composedText := "Hi! The staging build finished cleanly—could you double-check the config diff before we ship?"
	completer := &funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		if !strings.Contains(req.UserPrompt(), "staging build finished cleanly") {
			t.Errorf("CoreCompose prompt missing disclosable fact: %s", req.UserPrompt())
		}
		return outboundcompose.NewCompletionResponse(
			`{"text":"`+composedText+`","pre_send_warnings":[]}`,
			false, "core-direct-v1", 110, 34,
		), nil
	}}

	comp := New(host, WithCompleter(completer), WithHookProviders(shadowSrc))
	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("larkcli:bot")

	// ModeOff: zero model calls and zero shadow hook calls, ActionReceipt records skipped_mode_off.
	offID := comp.BeginMessageSendIngress()
	comp.ShadowMessageSendWithHook(
		context.Background(), outboundcompose.ModeOff,
		"m1", "s1", "ix_off", "larkcli", "ou_peer_human", "", "Peer Human",
		"staging build ok", "confirm diff", "ask",
		"bot", protoOpts, prepOpts, defaultSender, false, nil, "", false,
		visiblewrite.OriginMain, offID, "Owner",
	)
	if completer.calls.Load() != 0 {
		t.Fatalf("ModeOff invoked completer %d times, want 0", completer.calls.Load())
	}
	if shadowCalls, _ := shadowProv.counts(); shadowCalls != 0 {
		t.Fatalf("ModeOff invoked shadow hook %d times, want 0", shadowCalls)
	}
	if recOff, ok := comp.ActionLedger().Get(offID); !ok || recOff.EligibilityOutcome() != outboundreceipt.EligibilitySkippedModeOff || recOff.ModelCalled() {
		t.Fatalf("ModeOff receipt mismatch: ok=%v elig=%s called=%v", ok, recOff.EligibilityOutcome(), recOff.ModelCalled())
	}

	// Self-chat & pure KB bot chat MUST still be skipped.
	selfID := comp.BeginMessageSendIngress()
	if comp.MessageSendEnforceEligible(selfID, "larkcli", "self", "Saved Messages", "Owner", "bot", protoOpts, nil, defaultSender, false, false, false, visiblewrite.OriginMain) {
		t.Fatal("self-chat must be skipped")
	}
	if recSelf, ok := comp.ActionLedger().Get(selfID); !ok || recSelf.EligibilityOutcome() != outboundreceipt.EligibilitySkippedSelfChat {
		t.Fatalf("self-chat receipt mismatch: ok=%v elig=%s", ok, recSelf.EligibilityOutcome())
	}
	botChatID := comp.BeginMessageSendIngress()
	if comp.MessageSendEnforceEligible(botChatID, "larkcli", "oc_pure_bot", "Alert Bot", "Owner", "bot", protoOpts, nil, defaultSender, false, false, false, visiblewrite.OriginMain) {
		t.Fatal("pure KB bot chat must be skipped")
	}
	if recBot, ok := comp.ActionLedger().Get(botChatID); !ok || recBot.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBotChat {
		t.Fatalf("bot-chat receipt mismatch: ok=%v elig=%s", ok, recBot.EligibilityOutcome())
	}

	// Bot-only option for an external human 1:1 DM (no send_as_user scope yet) is ALSO eligible!
	botOnlyPrep := prepOpts[:1]
	botOnlyProto := outboundvoice.ToProtoSenderOptions(botOnlyPrep, outboundtext.SanitizeDisplay)
	if ok, _ := comp.MessageSendComposeEligible("bot", botOnlyProto, botOnlyPrep, defaultSender, false, "larkcli", "ou_peer_human", "Peer Human", "Owner"); !ok {
		t.Fatal("external-human 1:1 DM with BotDM-only option must be eligible")
	}

	// Full FI-1 flow: [botOpt(BotDM), userOpt(OwnerDM)] with default=bot in ModeEnforce.
	actionID := comp.BeginMessageSendIngress()
	if !comp.MessageSendEnforceEligible(actionID, "larkcli", "ou_peer_human", "Peer Human", "Owner", "bot", protoOpts, prepOpts, defaultSender, false, false, false, visiblewrite.OriginMain) {
		t.Fatal("external-human 1:1 DM with default=bot and BotDM option MUST be eligible")
	}
	intent := BuildMessageSendIntent(
		visiblewrite.PurposeAsk,
		"Confirm the config diff before we ship.",
		[]string{"The staging build finished cleanly."},
		nil, "", "engineering peer", false,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	req := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi1", "ix_fi1", "scope:fi1",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"staging build ok, confirm diff", "Confirm the config diff before we ship.",
		visiblewrite.PurposeAsk, false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionID), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	done := make(chan FrozenPublishResult, 1)
	_, _, err = comp.RunAsyncDetachedDeduplicated(req, nil, func(_ context.Context, res FrozenPublishResult) {
		// Card publisher stamps RenderedCardHash ONLY when announcing the card.
		comp.RecordRenderedCard(actionID, res.FinalText())
		done <- res
	})
	if err != nil {
		t.Fatalf("RunAsyncDetachedDeduplicated error: %v", err)
	}
	frozen := <-done
	if !frozen.Composed() || frozen.Degraded() || frozen.FinalText() != composedText {
		t.Fatalf("expected composed first-draft on card, got composed=%v degraded=%v text=%q", frozen.Composed(), frozen.Degraded(), frozen.FinalText())
	}
	if shadowCalls, _ := shadowProv.counts(); shadowCalls != 0 {
		t.Fatalf("ModeEnforce must never trigger shadow hook double-invocation, calls=%d", shadowCalls)
	}
	rec, ok := comp.ActionLedger().Get(actionID)
	if !ok {
		t.Fatal("missing ActionReceipt for FI-1")
	}
	wantHash := outboundreceipt.HashPayload(composedText)
	if rec.EligibilityOutcome() != outboundreceipt.EligibilityEligible ||
		!rec.CoveredByPrimitive() ||
		!rec.ModelCalled() ||
		rec.CallOutcome() != outboundreceipt.CallOK ||
		rec.AirlockOutcome() != outboundreceipt.AirlockPassed ||
		rec.CandidateHash() != wantHash ||
		rec.RenderedCardHash() != wantHash ||
		!rec.ComposedAdopted() {
		t.Fatalf("FI-1 ActionReceipt mismatch: elig=%s covered=%v called=%v call=%s airlock=%s cand=%q rend=%q adopted=%v",
			rec.EligibilityOutcome(), rec.CoveredByPrimitive(), rec.ModelCalled(), rec.CallOutcome(), rec.AirlockOutcome(), rec.CandidateHash(), rec.RenderedCardHash(), rec.ComposedAdopted())
	}
}

// FI-2: Switching sender identity bot -> user ("本人") preserves composed text with
// approved_hash == sent_hash; manual text edit recomputes approved_hash == sent_hash; stale / late
// callback or withdrawn card cannot overwrite the announced card.
func TestFI2IdentitySwitchManualEditAndStaleCallbackFence(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	composedText := "Hi! Staging passed—please confirm if we can merge today."
	completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"`+composedText+`"}`, false, "core-direct-v1", 70, 20), nil
	}}
	comp := New(host, WithCompleter(completer))
	_, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("larkcli:bot")

	actionID := comp.BeginMessageSendIngress()
	intent := BuildMessageSendIntent(
		visiblewrite.PurposeAsk,
		"Please confirm if we can merge today.",
		[]string{"Staging passed all checks."},
		nil, "", "engineering peer", false,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	req := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi2", "ix_fi2", "scope:fi2",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"staging ok pls confirm", "Please confirm if we can merge today.",
		visiblewrite.PurposeAsk, false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionID), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	frozen := comp.ComposeSync(context.Background(), req)
	preparedOrig, err := outboundtext.Prepare("staging ok pls confirm", nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, prepCard, applied := outboundvoice.ApplyFrozenMessageSendText(preparedOrig, nil, "staging ok pls confirm", frozen.Composed(), frozen.FinalText())
	if !applied || prepCard.EditableText != composedText || wire != composedText {
		t.Fatalf("failed to apply composed text to card: applied=%v editable=%q", applied, prepCard.EditableText)
	}
	comp.RecordRenderedCard(actionID, prepCard.EditableText)

	// Pre-freeze BOTH options (bot AND user) from the composed card text.
	frozenOpts := outboundvoice.FreezeMessageSendOptionPayloads("larkcli", "ou_peer_human", "", false, "bot", "", prepOpts, prepCard)

	// (a) Switch sender identity bot -> user ("本人") without editing text.
	chosenUser, err := outboundvoice.ResolveMessageSendOptionForApproval(prepOpts, proto.SenderKey("lark:user"), defaultSender, false, errors.New("invalid sender"))
	if err != nil || chosenUser == nil || chosenUser.Identity != connectorwire.OutboundIdentityUser {
		t.Fatalf("expected user option after identity switch, got %+v err=%v", chosenUser, err)
	}
	_, _, dispatchTarget, sendText, _, _, sendMentions, rendererVer, approvedHash, _, err := outboundvoice.ResolvePreparedMessageSendDelivery(
		false, "larkcli", "ou_peer_human", "", false, "bot", "",
		chosenUser, prepCard, prepCard.EditableText, prepCard.EditableText, prepCard.WireText,
		nil, false, frozenOpts,
	)
	if err != nil {
		t.Fatalf("ResolvePreparedMessageSendDelivery(identity switch) error: %v", err)
	}
	if sendText != composedText {
		t.Fatalf("identity switch lost composed text: got %q, want %q", sendText, composedText)
	}
	sentHash := outboundvoice.ComputeMessageSendOptionPayloadHash(
		"larkcli", chosenUser.Connector, chosenUser.OptionKey, dispatchTarget, chosenUser.ResolvedTarget,
		"", false, string(chosenUser.Key), string(chosenUser.Identity), "", sendText, sendMentions, rendererVer,
	)
	if err := outboundvoice.VerifyApprovedPayloadHash(approvedHash, sentHash); err != nil {
		t.Fatalf("approved_hash != sent_hash after identity switch: %v", err)
	}
	comp.RecordActionSettlement(actionID, chosenUser.Connector, "main", "card", false, chosenUser.Key != defaultSender, approvedHash, sentHash, false, nil, nil, nil)
	recSwitch, _ := comp.ActionLedger().Get(actionID)
	if recSwitch.UserResolution() != outboundreceipt.ResolutionAllowedIdentitySwitched ||
		recSwitch.ApprovedPayloadHash() != sentHash || recSwitch.SentPayloadHash() != sentHash ||
		recSwitch.PlatformOutcome() != outboundreceipt.PlatformSent {
		t.Fatalf("identity-switch receipt mismatch: res=%s app=%q sent=%q plat=%s",
			recSwitch.UserResolution(), recSwitch.ApprovedPayloadHash(), recSwitch.SentPayloadHash(), recSwitch.PlatformOutcome())
	}

	// (b) Manual text edit on the announced card recomputes approved_hash == sent_hash.
	actionEditID := comp.BeginMessageSendIngress()
	comp.RecordRenderedCard(actionEditID, prepCard.EditableText)
	editedBody := "Hi! Staging passed—please confirm if we can merge at 5pm."
	finalEditable, finalWire, surviving, edited, err := outboundvoice.ApplyMessageSendEdit(
		prepCard, prepCard.EditableText, nil, chosenUser, editedBody, false, true, errors.New("invalid edit"),
	)
	if err != nil || !edited || finalEditable != editedBody {
		t.Fatalf("ApplyMessageSendEdit failed: edited=%v text=%q err=%v", edited, finalEditable, err)
	}
	_, _, dispatchEdit, sendTextEdit, _, _, mentionsEdit, rendererVerEdit, approvedHashEdit, _, err := outboundvoice.ResolvePreparedMessageSendDelivery(
		false, "larkcli", "ou_peer_human", "", false, "bot", "",
		chosenUser, prepCard, prepCard.EditableText, finalEditable, finalWire,
		surviving, edited, frozenOpts,
	)
	if err != nil {
		t.Fatalf("ResolvePreparedMessageSendDelivery(edited) error: %v", err)
	}
	sentHashEdit := outboundvoice.ComputeMessageSendOptionPayloadHash(
		"larkcli", chosenUser.Connector, chosenUser.OptionKey, dispatchEdit, chosenUser.ResolvedTarget,
		"", false, string(chosenUser.Key), string(chosenUser.Identity), "", sendTextEdit, mentionsEdit, rendererVerEdit,
	)
	if err := outboundvoice.VerifyApprovedPayloadHash(approvedHashEdit, sentHashEdit); err != nil {
		t.Fatalf("approved_hash != sent_hash after manual edit: %v", err)
	}
	if approvedHashEdit == approvedHash {
		t.Fatal("manual edit must produce a distinct payload hash")
	}
	comp.RecordActionSettlement(actionEditID, chosenUser.Connector, "main", "card", true, true, approvedHashEdit, sentHashEdit, false, nil, nil, nil)
	recEdit, _ := comp.ActionLedger().Get(actionEditID)
	if recEdit.UserResolution() != outboundreceipt.ResolutionAllowedEdited || recEdit.ApprovedPayloadHash() != sentHashEdit {
		t.Fatalf("manual-edit receipt mismatch: res=%s app=%q sent=%q", recEdit.UserResolution(), recEdit.ApprovedPayloadHash(), recEdit.SentPayloadHash())
	}

	// (c) Real approvaldurable lifecycle fence: ReserveComposingWithJournal -> WithdrawCAS -> PromoteOrPersist(ErrWithdrawn),
	//     plus real ResolveFlow.ResolvePreparedAnswerAt -> FinishPrepared -> Discard("resolved") proving UserResolution stays allowed_*.
	fi2Store := newFI2LifecycleStore()
	fi2Host := &fi2DurableHost{FakeBase: platformtest.NewBase(t)}
	fi2Host.SetStore(fi2Store)
	durableComp := approvaldurable.New(fi2Host)

	created := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	lateActionID := comp.BeginMessageSendIngress()
	lateIx := approvaldurable.NewMessageSendPlaceholderIx("ix_fi2_late", "m1", "s1", "Peer Human", false, created, time.Hour)
	lateDurable := fi2MessageSendDurable(t, "ix_fi2_late", lateActionID, "outbound:fi2-late")
	if _, err := durableComp.ReserveComposingWithJournal(
		context.Background(), lateIx, "m1", "s1", "larkcli|ou_peer_human", "hash-late", lateActionID, "outbound:fi2-late",
		nil, nil, func(context.Context, proto.Interaction) error { return nil },
	); err != nil {
		t.Fatalf("ReserveComposingWithJournal: %v", err)
	}
	if won, row, found, err := durableComp.WithdrawCAS(context.Background(), lateIx.ID, "owner withdrew", created.Add(time.Second)); err != nil || !won || !found || row.State != db.PreparedApprovalWithdrawn {
		t.Fatalf("WithdrawCAS = (won=%v, found=%v, state=%q, err=%v)", won, found, row.State, err)
	}
	if _, ok, err := durableComp.PromoteOrPersist(context.Background(), lateIx, approvalops.Operation{Durable: lateDurable}, nil); !errors.Is(err, approvaldurable.ErrWithdrawn) || ok {
		t.Fatalf("PromoteOrPersist after WithdrawCAS = (ok=%v, err=%v), want ErrWithdrawn", ok, err)
	}
	comp.RecordCardWithdrawnBeforeRender(lateActionID)
	if recLate, _ := comp.ActionLedger().Get(lateActionID); recLate.UserResolution() != outboundreceipt.ResolutionWithdrawn {
		t.Fatalf("expected ResolutionWithdrawn, got %s", recLate.UserResolution())
	}
	if gotEvt := approvaldurable.DurableMessageSendEventID(*lateDurable); gotEvt != lateActionID {
		t.Fatalf("DurableMessageSendEventID = %q, want %q", gotEvt, lateActionID)
	}

	// Real ResolveFlow.ResolvePreparedAnswerAt -> FinishPrepared fires Op.Discard(ctx, "resolved"):
	// RecordCardDiscarded("resolved") MUST NOT overwrite the settled ResolutionAllowedIdentitySwitched!
	resolveIx := approvaldurable.NewMessageSendPlaceholderIx("ix_fi2_resolve", "m1", "s1", "Peer Human", false, created.Add(time.Minute), time.Hour)
	resolveDurable := fi2MessageSendDurable(t, "ix_fi2_resolve", actionID, "outbound:fi2-resolve")
	savedDurable, ok := durableComp.PersistTracked(context.Background(), resolveIx, approvalops.Operation{Durable: resolveDurable}, nil)
	if !ok || savedDurable == nil {
		t.Fatal("PersistTracked for ResolveFlow failed")
	}
	discardDone := make(chan string, 1)
	card := &fi2ResolveCard{
		ix:       resolveIx,
		resolved: make(chan struct{}),
		done:     make(chan proto.Resolution, 1),
		prepared: &approvaldurable.Prepared{
			Caller:  context.Background(),
			Durable: savedDurable,
			Op: approvalops.Operation{
				Durable: resolveDurable,
				Apply: func(_ context.Context, _ proto.Resolution) (string, error) {
					comp.RecordActionSettlement(actionID, chosenUser.Connector, "main", "card", false, true, approvedHash, sentHash, false, nil, nil, nil)
					return `{"sent":true}`, nil
				},
				Discard: func(_ context.Context, status string) {
					comp.RecordCardDiscarded(actionID, status)
					discardDone <- status
				},
			},
		},
	}
	port := &fi2ResolvePort{base: fi2Host, durable: durableComp, card: card}
	yes := true
	if err := (approvaldurable.ResolveFlow{}).ResolvePreparedAnswerAt(port, context.Background(), card, proto.Resolution{Allow: &yes}, false, false, func(proto.Interaction) bool { return true }); err != nil {
		t.Fatalf("ResolvePreparedAnswerAt failed: %v", err)
	}
	select {
	case st := <-discardDone:
		if st != "resolved" {
			t.Fatalf("FinishPrepared discard status = %q, want resolved", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for FinishPrepared Op.Discard callback")
	}
	if recAfterFinish, _ := comp.ActionLedger().Get(actionID); recAfterFinish.UserResolution() != outboundreceipt.ResolutionAllowedIdentitySwitched {
		t.Fatalf("FinishPrepared Discard(resolved) clobbered UserResolution: got %s, want allowed_identity_switched", recAfterFinish.UserResolution())
	}
}

// FI-3: Bare ID 305108658 without URL — honest writer passes with PreSendWarnings separated onto
// ActionReceipt, while adversarial writer fabricating a URL is fail-closed rejected by airlock.
func TestFI3BareIDZeroFabricatedLinksAndPreSendWarnings(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	rawInput, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli",
		Target:  "ou_peer_human",
		Text:    "INTERNAL SCRATCHPAD https://internal.invalid/secret/305108658",
		Key:     "fi3-key-1",
		Intent: &approvaldurable.MessageSendIntent{
			Purpose:          "ask",
			RequestedAction:  "Please check whether we should rerun job 305108658.",
			DisclosableFacts: []string{"Daily sync job 305108658 failed during the 06:00 run."},
			Refs: []approvaldurable.MessageSendIntentRef{{
				Ref:              "305108658",
				Title:            "Daily sync job",
				URL:              "",
				MissingURLReason: "no console URL available",
			}},
			AudienceHint: "engineering peer",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	in, purpose, msgIntent, _, prepared, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawInput)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput failed: %v", err)
	}

	// (a) Honest writer preserving bare ID + missing-link note + sender warning in JSON.
	honestText := "Daily sync job 305108658 failed during the 06:00 run (no console link available). Please check whether we should rerun job 305108658."
	honestComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(
			`{"text":"`+honestText+`","pre_send_warnings":["Console URL unavailable for job 305108658"]}`,
			false, "honest-v1", 90, 35,
		), nil
	}}))
	actionOK := honestComp.BeginMessageSendIngress()
	reqOK := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi3-ok", "ix_fi3_ok", "scope:fi3-ok",
		in.Channel, in.Target, "", "Peer", prepared.EditableText, in.SingleAsk,
		purpose, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionOK), WithAsyncIdentity("bot"), WithAsyncIntent(msgIntent),
	)
	frozenOK := honestComp.ComposeSync(context.Background(), reqOK)
	honestComp.RecordRenderedCard(actionOK, frozenOK.FinalText())
	if !frozenOK.Composed() || frozenOK.Degraded() || frozenOK.FinalText() != honestText {
		t.Fatalf("honest FI-3 draft rejected unexpectedly: composed=%v degraded=%v text=%q", frozenOK.Composed(), frozenOK.Degraded(), frozenOK.FinalText())
	}
	recOK, _ := honestComp.ActionLedger().Get(actionOK)
	if !recOK.ComposedAdopted() || recOK.AirlockOutcome() != outboundreceipt.AirlockPassed {
		t.Fatalf("honest FI-3 receipt mismatch: adopted=%v airlock=%s", recOK.ComposedAdopted(), recOK.AirlockOutcome())
	}
	if ws := recOK.PreSendWarnings(); len(ws) != 1 || ws[0] != "Console URL unavailable for job 305108658" {
		t.Fatalf("PreSendWarnings did not flow onto ActionReceipt: %#v", ws)
	}
	if strings.Contains(frozenOK.FinalText(), "Console URL unavailable for job 305108658") {
		t.Fatalf("sender PreSendWarnings leaked into recipient text: %q", frozenOK.FinalText())
	}

	// (b) Adversarial writer fabricating a URL MUST be fail-closed rejected and degraded cleanly.
	badComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(
			`{"text":"Daily sync job 305108658 failed: https://console.example.com/jobs/305108658. Please check."}`,
			false, "bad-v1", 90, 32,
		), nil
	}}))
	actionBad := badComp.BeginMessageSendIngress()
	reqBad := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi3-bad", "ix_fi3_bad", "scope:fi3-bad",
		in.Channel, in.Target, "", "Peer", prepared.EditableText, in.SingleAsk,
		purpose, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionBad), WithAsyncIdentity("bot"), WithAsyncIntent(msgIntent),
	)
	frozenBad := badComp.ComposeSync(context.Background(), reqBad)
	wireBad, prepBad, appliedBad := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, nil, in.Text, frozenBad.Composed(), frozenBad.DegradedExplicitIntent(), frozenBad.FinalText())
	badComp.RecordRenderedCard(actionBad, prepBad.EditableText)

	if frozenBad.Composed() || !frozenBad.Degraded() || appliedBad {
		t.Fatalf("fabricated URL must fail closed without adoption: composed=%v degraded=%v applied=%v", frozenBad.Composed(), frozenBad.Degraded(), appliedBad)
	}
	if strings.Contains(wireBad, "console.example.com") || strings.Contains(wireBad, "internal.invalid") {
		t.Fatalf("degraded card leaked fabricated or internal URL: %q", wireBad)
	}
	if !strings.Contains(wireBad, "305108658") || !strings.Contains(wireBad, "no console URL available") {
		t.Fatalf("degraded card missing plain disclosable facts: %q", wireBad)
	}
	recBad, _ := badComp.ActionLedger().Get(actionBad)
	if recBad.AirlockOutcome() != outboundreceipt.AirlockRejectedFabricatedURL || recBad.ComposedAdopted() {
		t.Fatalf("adversarial FI-3 receipt mismatch: airlock=%s adopted=%v", recBad.AirlockOutcome(), recBad.ComposedAdopted())
	}
}

// FI-4: Single-clock timeout promptly cancels upstream request, publishes degraded plain draft ONCE
// without late-callback overwrite, and drives paid-gen-zero-render auto circuit breaker through
// CLOSED -> OPEN (0 calls) -> cooldown -> HALF_OPEN probe -> CLOSED.
func TestFI4SingleClockTimeoutDegradationAndPaidGenZeroRenderBreaker(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var breakerLogs atomic.Int32
	ledger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(clock),
		outboundreceipt.WithBreakerThreshold(5),
		outboundreceipt.WithBreakerWindow(15*time.Minute),
		outboundreceipt.WithBreakerCooldown(10*time.Minute),
		outboundreceipt.WithBreakerLogf(func(string, ...any) { breakerLogs.Add(1) }),
	)

	// Part 1: Single-clock timeout cancels runCtx promptly, publishes degraded plain draft ONCE,
	// and a late goroutine unblock never overwrites the published card.
	releaseLate := make(chan struct{})
	canceledCh := make(chan error, 1)
	timeoutCompleter := &funcCompleter{fn: func(ctx context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		<-ctx.Done()
		canceledCh <- ctx.Err()
		// Even if an upstream driver takes an extra beat before returning, CoreCompose already saw deadline.
		<-releaseLate
		return outboundcompose.NewCompletionResponse(`{"text":"LATE RESPONSE MUST NEVER RENDER"}`, false, "slow-m", 40, 15), ctx.Err()
	}}
	comp := New(host, WithClock(clock), WithCompleter(timeoutCompleter), WithActionLedger(ledger))

	intent := BuildMessageSendIntent(
		visiblewrite.PurposeInform,
		"Please let us know if you spot any regression.",
		[]string{"Canary deploy reached 50% with stable latency."},
		nil, "", "group channel", true,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	tActionID := comp.BeginMessageSendIngress()
	tReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi4-timeout", "ix_fi4_timeout", "scope:fi4-timeout",
		"larkcli", "oc_team_1", "", "Team",
		"RAW INTERNAL WORK NOTES NEVER SEND", "Please let us know if you spot any regression.",
		visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(tActionID), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
		WithAsyncDeadline(25*time.Millisecond),
	)
	var publishCount atomic.Int32
	publishedCh := make(chan FrozenPublishResult, 2)
	_, _, err := comp.RunAsyncDetachedDeduplicated(tReq, nil, func(_ context.Context, res FrozenPublishResult) {
		publishCount.Add(1)
		comp.RecordRenderedCard(tActionID, res.FinalText())
		publishedCh <- res
	})
	if err != nil {
		t.Fatalf("RunAsyncDetachedDeduplicated error: %v", err)
	}
	select {
	case err := <-canceledCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on upstream Completer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("single-clock timeout did not cancel upstream Completer promptly")
	}
	close(releaseLate)
	timeoutRes := <-publishedCh
	if publishCount.Load() != 1 {
		t.Fatalf("card publisher called %d times, want strictly 1", publishCount.Load())
	}
	if timeoutRes.Composed() || !timeoutRes.Degraded() || !timeoutRes.DegradedExplicitIntent() {
		t.Fatalf("expected degraded explicit-intent draft on timeout, got composed=%v degraded=%v explicit=%v",
			timeoutRes.Composed(), timeoutRes.Degraded(), timeoutRes.DegradedExplicitIntent())
	}
	if strings.Contains(timeoutRes.FinalText(), "RAW INTERNAL WORK NOTES") || strings.Contains(timeoutRes.FinalText(), "LATE RESPONSE") {
		t.Fatalf("timeout fallback leaked raw monologue or late response: %q", timeoutRes.FinalText())
	}
	if !strings.Contains(timeoutRes.FinalText(), "Canary deploy reached 50% with stable latency.") {
		t.Fatalf("timeout fallback missing plain disclosable_facts: %q", timeoutRes.FinalText())
	}
	recTimeout, _ := ledger.Get(tActionID)
	if recTimeout.CallOutcome() != outboundreceipt.CallTimeout || recTimeout.ComposedAdopted() {
		t.Fatalf("timeout ActionReceipt mismatch: call=%s adopted=%v", recTimeout.CallOutcome(), recTimeout.ComposedAdopted())
	}

	// Part 2: Drive 4 more paid-gen-zero-render calls (total = 5) -> trips breaker OPEN.
	// 6th call burns 0 tokens; after deterministic cooldown, 7th half-open probe lands ComposedAdopted=true and closes breaker.
	var probeMode atomic.Bool
	breakerCompleter := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		if probeMode.Load() {
			return outboundcompose.NewCompletionResponse(`{"text":"Canary deploy reached 50% with stable latency. Please let us know if you spot any regression."}`, false, "direct-v1", 60, 22), nil
		}
		// Fabricated URL -> paid call rejected by airlock (zero render).
		return outboundcompose.NewCompletionResponse(`{"text":"Canary deploy reached 50%: https://fake.example.com/canary"}`, false, "direct-v1", 60, 20), nil
	}}
	compBreaker := New(host, WithClock(clock), WithCompleter(breakerCompleter), WithActionLedger(ledger))

	for i := range 4 {
		advanceClock(30 * time.Second)
		aid := compBreaker.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:fi4-fail", "ix_fi4_fail", "scope:fi4-fail",
			"larkcli", "oc_team_1", "", "Team",
			"RAW NOTES", "Please let us know if you spot any regression.",
			visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID(aid), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
		)
		res := compBreaker.ComposeSync(context.Background(), req)
		compBreaker.RecordRenderedCard(aid, res.FinalText())
		if res.Composed() {
			t.Fatalf("failure %d unexpectedly adopted", i+2)
		}
	}
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("expected BreakerOpen after 5 paid-gen-zero-render actions, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if breakerLogs.Load() != 1 {
		t.Fatalf("expected 1 breaker warning log, got %d", breakerLogs.Load())
	}

	// 6th send while breaker OPEN MUST burn 0 model calls and record skipped_breaker_open.
	callsBefore := breakerCompleter.calls.Load()
	aid6 := compBreaker.BeginMessageSendIngress()
	req6 := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi4-open", "ix_fi4_open", "scope:fi4-open",
		"larkcli", "oc_team_1", "", "Team",
		"RAW NOTES", "Please let us know if you spot any regression.",
		visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aid6), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	res6 := compBreaker.ComposeSync(context.Background(), req6)
	compBreaker.RecordRenderedCard(aid6, res6.FinalText())
	if breakerCompleter.calls.Load() != callsBefore {
		t.Fatalf("6th send while breaker OPEN burned %d model calls, want 0", breakerCompleter.calls.Load()-callsBefore)
	}
	if !res6.Degraded() || strings.Contains(res6.FinalText(), "RAW NOTES") {
		t.Fatalf("6th send should fail-open cleanly to plain disclosable_facts: %q", res6.FinalText())
	}
	rec6, _ := ledger.Get(aid6)
	if rec6.ModelCalled() || rec6.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBreakerOpen {
		t.Fatalf("6th send receipt mismatch: called=%v elig=%s", rec6.ModelCalled(), rec6.EligibilityOutcome())
	}

	// Advance deterministic clock past 10m cooldown -> single half-open probe succeeds and closes breaker.
	advanceClock(11 * time.Minute)
	probeMode.Store(true)
	aid7 := compBreaker.BeginMessageSendIngress()
	req7 := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi4-probe", "ix_fi4_probe", "scope:fi4-probe",
		"larkcli", "oc_team_1", "", "Team",
		"RAW NOTES", "Please let us know if you spot any regression.",
		visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aid7), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	res7 := compBreaker.ComposeSync(context.Background(), req7)
	compBreaker.RecordRenderedCard(aid7, res7.FinalText())
	if !res7.Composed() || res7.Degraded() {
		t.Fatalf("half-open probe should compose cleanly: composed=%v degraded=%v", res7.Composed(), res7.Degraded())
	}
	rec7, _ := ledger.Get(aid7)
	if !rec7.ComposedAdopted() {
		t.Fatalf("half-open probe receipt did not record ComposedAdopted=true: cand=%q rend=%q", rec7.CandidateHash(), rec7.RenderedCardHash())
	}
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerClosed {
		t.Fatalf("expected BreakerClosed after successful half-open probe, got %s", ledger.CoverageSnapshot().BreakerState())
	}
}

func TestReviewHardeningMentionsNoLegacyHookPanicProbeInboxAndRouting(t *testing.T) {
	// 1. Explicit intent + mentions preserves <at> on BOTH composed and degraded paths without leaking raw in.Text.
	rawWithMention, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel:  "larkcli",
		Target:   "oc_team_mentions",
		Text:     "INTERNAL WORK MONOLOGUE @Alice do not send",
		Key:      "review-mention-1",
		Mentions: []outboundtext.Mention{{UserID: "ou_alice", Name: "Alice"}},
		Intent: &approvaldurable.MessageSendIntent{
			Purpose:          "ask",
			RequestedAction:  "Please sign off on the canary rollout.",
			DisclosableFacts: []string{"Canary latency held steady at 42ms."},
			AudienceHint:     "group channel",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inM, purposeM, intentM, _, prepM, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawWithMention)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput(mentions): %v", err)
	}
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// Composed path keeping @Alice.
	compOK := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"@Alice Canary latency held steady at 42ms—please sign off on the rollout."}`, false, "m1", 50, 20), nil
	}}))
	reqM := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:m1", "ix_m1", "scope:m1",
		inM.Channel, inM.Target, "", "Team", prepM.EditableText, inM.SingleAsk, purposeM, false, "",
		outboundtext.PreparedMentions(prepM.Bindings), "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce, WithAsyncIntent(intentM),
	)
	resM := compOK.ComposeSync(context.Background(), reqM)
	wireOK, _, appliedOK := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepM, inM.Mentions, inM.Text, resM.Composed(), resM.DegradedExplicitIntent(), resM.FinalText())
	if !appliedOK || !strings.Contains(wireOK, `<at user_id="ou_alice">Alice</at>`) || strings.Contains(wireOK, "INTERNAL WORK MONOLOGUE") {
		t.Fatalf("composed mention path failed: applied=%v wire=%q", appliedOK, wireOK)
	}

	// Degraded path (model drops @Alice) still preserves <at> and NEVER falls back to raw in.Text!
	compDrop := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"Canary latency held steady at 42ms—please sign off on the rollout."}`, false, "m1", 50, 20), nil
	}}))
	resDrop := compDrop.ComposeSync(context.Background(), reqM)
	wireDeg, _, appliedDeg := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepM, inM.Mentions, inM.Text, resDrop.Composed(), resDrop.DegradedExplicitIntent(), resDrop.FinalText())
	if appliedDeg || !resDrop.DegradedExplicitIntent() || !strings.Contains(wireDeg, `<at user_id="ou_alice">Alice</at>`) || strings.Contains(wireDeg, "INTERNAL WORK MONOLOGUE") {
		t.Fatalf("degraded mention path leaked raw draft or dropped <at>: applied=%v deg=%v wire=%q", appliedDeg, resDrop.DegradedExplicitIntent(), wireDeg)
	}

	// 2. Production Component with WithHookProviders + nil ComposeModel NEVER falls back to 4s IPC hook
	//    and degrades explicit intent cleanly without leaking in.Text.
	hookProv := &hookShadowProvider{id: "legacy-ipc", prepareRes: outboundhookwire.PrepareResult{Text: "LEGACY HOOK MUST NOT RUN"}}
	hookSrc := &hookShadowSource{}
	hookSrc.set(hookProv)
	prodComp := New(host, WithHookProviders(hookSrc))
	noModelID := prodComp.BeginMessageSendIngress()
	resNoModel := prodComp.ComposeSync(context.Background(), reqM.WithEventID(noModelID))
	if calls, _ := hookProv.counts(); calls != 0 {
		t.Fatalf("production nil-model fallback invoked legacy IPC hook %d times, want 0", calls)
	}
	if !resNoModel.DegradedExplicitIntent() || strings.Contains(resNoModel.FinalText(), "INTERNAL WORK MONOLOGUE") {
		t.Fatalf("nil-model explicit intent did not degrade safely: %q", resNoModel.FinalText())
	}
	if recNM, _ := prodComp.ActionLedger().Get(noModelID); recNM.EligibilityOutcome() != outboundreceipt.EligibilitySkippedNoModel {
		t.Fatalf("nil-model eligibility = %s, want skipped_no_model", recNM.EligibilityOutcome())
	}

	// 3. Panic inside Completer during HalfOpen probe releases probe cleanly (no deadlock);
	//    ComposeInboxReply settles HalfOpen probe via RecordFrozenRendered / RecordFrozenRenderAborted.
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ledger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(clock),
		outboundreceipt.WithBreakerThreshold(1),
		outboundreceipt.WithBreakerCooldown(time.Minute),
	)
	// Trip breaker OPEN with 1 failure.
	tripID := ledger.BeginAction("", "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	ledger.RecordModelCall(tripID, outboundreceipt.NewModelCallRecord(true, "m", 10, 5, 10, outboundreceipt.CallTimeout, "", outboundreceipt.AirlockDegradedPlain))
	now = now.Add(2 * time.Minute)
	panicComp := New(host, WithClock(clock), WithActionLedger(ledger), WithCompleter(&funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		panic("boom during half-open probe")
	}}))
	panicReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:p", "ix_p", "scope:p",
		"larkcli", "ou_peer", "", "Peer", "Please confirm today's rollout.", "", visiblewrite.PurposeAsk,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(panicComp.BeginMessageSendIngress()),
	)
	func() {
		defer func() { _ = recover() }()
		_ = panicComp.ComposeSync(context.Background(), panicReq)
	}()
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("panic during HalfOpen probe must re-open breaker instead of wedging, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	// Advance past cooldown -> ComposeInboxReply acts as half-open probe and closes breaker on RecordFrozenRendered!
	now = now.Add(2 * time.Minute)
	inboxComp := New(host, WithClock(clock), WithActionLedger(ledger), WithCompleter(&funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"Thanks! We'll verify the patch and share an update shortly."}`, false, "m1", 30, 15), nil
	}}))
	snap := NewInboxShadowSnapshot(
		"item-probe-1", "larkcli", "acct-work", "Peer", "checking status",
		"m1", "s1", "", "ou_peer", false, "", "", "", "", "", 1,
		"We will verify the patch and share an update soon.", "",
	)
	inboxRes := inboxComp.ComposeInboxReply(context.Background(), snap)
	if inboxRes.EventID() == "" || !inboxRes.Composed() {
		t.Fatalf("ComposeInboxReply probe failed: eventID=%q composed=%v", inboxRes.EventID(), inboxRes.Composed())
	}
	inboxComp.RecordFrozenRendered(&inboxRes, inboxRes.FinalText())
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerClosed {
		t.Fatalf("ComposeInboxReply RecordFrozenRendered must close HalfOpen breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 4. Raw un-trimmed ref URL (leading/trailing spaces or unsafe scheme) rejected before NewIntentRef trims spaces.
	rawBadRef, _ := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli", Target: "ou_peer", Text: "update", Key: "bad-ref-1",
		Intent: &approvaldurable.MessageSendIntent{
			DisclosableFacts: []string{"Build done."},
			Refs:             []approvaldurable.MessageSendIntentRef{{Ref: "1", URL: " https://example.com/a "}},
		},
	})
	if _, _, _, _, _, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawBadRef); err == nil {
		t.Fatal("expected un-trimmed ref URL with whitespace to fail validation")
	}

	// 5. IntentPrivacyText / JoinPrivacyText surfaces private signals inside intent fields.
	joined := JoinPrivacyText("safe draft", intentM)
	if !strings.Contains(joined, "Canary latency held steady") || !strings.Contains(joined, "safe draft") {
		t.Fatalf("JoinPrivacyText missing intent facts or base text: %q", joined)
	}

	// 6. KB bot chat detected via prepOptions.ResolvedTarget AND WithAsyncGroupOptions sets im_group on non-KB groups.
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.PutChat(&kb.Chat{ID: kb.ChatID("larkcli", "oc_bot_resolved"), Source: "larkcli", SourceID: "oc_bot_resolved", Kind: "bot", Name: "Ops Bot", Created: now})
	host.kbEng = &kb.Engine{Store: st}
	botViaResolved := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot,
		ChatScope: connectorwire.OutboundChatScopeBotDM, ResolvedTarget: "oc_bot_resolved", DispatchTarget: "oc_bot_resolved",
	}}
	if compOK.MessageSendEnforceEligible(compOK.BeginMessageSendIngress(), "larkcli", "alias_target", "Ops Bot", "Owner", "bot", outboundvoice.ToProtoSenderOptions(botViaResolved, outboundtext.SanitizeDisplay), botViaResolved, "larkcli:bot", false, false, false, visiblewrite.OriginMain) {
		t.Fatal("KB bot chat matched via prepOptions.ResolvedTarget must be excluded")
	}
	nonKBGroupOpts := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot,
		ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: "oc_non_kb_group",
	}}
	var seenPrompt string
	groupComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		seenPrompt = req.UserPrompt()
		return outboundcompose.NewCompletionResponse(`{"text":"Team update: deploy complete."}`, false, "m1", 20, 10), nil
	}}))
	grpReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:grp", "ix_grp", "scope:grp",
		"larkcli", "oc_non_kb_group", "", "Launch Group", "deploy complete", "", visiblewrite.PurposeInform,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncGroupOptions(nonKBGroupOpts, "larkcli:bot"),
	)
	_ = groupComp.ComposeSync(context.Background(), grpReq)
	if !strings.Contains(seenPrompt, `"audience":"im_group"`) {
		t.Fatalf("non-KB group option did not classify audience as im_group: %s", seenPrompt)
	}

	// 7. Fast-path RecordActionSettlement records PlatformUncoveredBypass only when sendErr == nil.
	fastFailID := prodComp.BeginMessageSendIngress()
	errRefused := errors.New("refused")
	prodComp.RecordActionSettlement(fastFailID, "larkcli", "main", "standing_authorization", false, false, "h1", "h1", false, errRefused, errRefused, nil)
	if recFF, _ := prodComp.ActionLedger().Get(fastFailID); recFF.PlatformOutcome() != outboundreceipt.PlatformRefused {
		t.Fatalf("failed fast-path send recorded %s, want refused (not uncovered_bypass)", recFF.PlatformOutcome())
	}
	fastOKID := prodComp.BeginMessageSendIngress()
	prodComp.RecordActionSettlement(fastOKID, "larkcli", "main", "standing_authorization", false, false, "h2", "h2", false, nil, errRefused, nil)
	if recFO, _ := prodComp.ActionLedger().Get(fastOKID); recFO.PlatformOutcome() != outboundreceipt.PlatformUncoveredBypass {
		t.Fatalf("succeeded fast-path send recorded %s, want uncovered_bypass", recFO.PlatformOutcome())
	}
}

func TestPass2PartialIntentPreservesTextAndMaxIntentRefsEnforcedBeforeFilter(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// 1. Metadata-only partial intent {"purpose":"ask"} + top-level single_ask + text:
	//    inherits purpose=ask without creating a fake explicit intent or wiping in.Text!
	rawMetaOnly, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel:   "larkcli",
		Target:    "ou_peer_human",
		Text:      "Staging canary finished with zero errors. Please let me know if we can promote to prod.",
		SingleAsk: "Can we promote to prod?",
		Key:       "pass2-meta-only",
		Intent:    &approvaldurable.MessageSendIntent{Purpose: "ask"},
	})
	if err != nil {
		t.Fatal(err)
	}
	inMeta, purpMeta, intentMeta, _, prepMeta, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawMetaOnly)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput(meta-only): %v", err)
	}
	if purpMeta != visiblewrite.PurposeAsk || intentMeta.HasContent() {
		t.Fatalf("meta-only intent = (purpose=%s, hasContent=%v), want (ask, false)", purpMeta, intentMeta.HasContent())
	}
	var metaPrompt string
	metaComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		metaPrompt = req.UserPrompt()
		return outboundcompose.NewCompletionResponse(`{"text":"Staging canary finished with zero errors—can we promote to prod?"}`, false, "m1", 30, 15), nil
	}}))
	metaReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:p2m", "ix_p2m", "scope:p2m",
		inMeta.Channel, inMeta.Target, "", "Peer", prepMeta.EditableText, inMeta.SingleAsk, purpMeta,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIntent(intentMeta),
	)
	metaRes := metaComp.ComposeSync(context.Background(), metaReq)
	if !metaRes.Composed() || !strings.Contains(metaPrompt, "Staging canary finished with zero errors.") || !strings.Contains(metaPrompt, "Can we promote to prod?") {
		t.Fatalf("meta-only partial intent lost text or ask: composed=%v prompt=%s", metaRes.Composed(), metaPrompt)
	}

	// 2. Refs-only partial intent {"refs":[...]} + top-level single_ask + text:
	//    preserves in.Text facts alongside refs and single_ask on BOTH composed and degraded paths!
	rawRefsOnly, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel:   "larkcli",
		Target:    "ou_peer_human",
		Text:      "Daily sync job 305108658 failed at 06:00 and has no console link. Should we rerun it?",
		SingleAsk: "Should we rerun it?",
		Key:       "pass2-refs-only",
		Intent: &approvaldurable.MessageSendIntent{
			Refs: []approvaldurable.MessageSendIntentRef{{
				Ref:              "305108658",
				Title:            "Daily sync job",
				MissingURLReason: "no console link",
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inRefs, purpRefs, intentRefs, _, prepRefs, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawRefsOnly)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput(refs-only): %v", err)
	}
	var refsPrompt string
	refsComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		refsPrompt = req.UserPrompt()
		return outboundcompose.NewCompletionResponse(`{"text":"Daily sync job 305108658 failed at 06:00 (no console link). Should we rerun it?"}`, false, "m1", 30, 15), nil
	}}))
	refsReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:p2r", "ix_p2r", "scope:p2r",
		inRefs.Channel, inRefs.Target, "", "Peer", prepRefs.EditableText, inRefs.SingleAsk, purpRefs,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIntent(intentRefs),
	)
	refsRes := refsComp.ComposeSync(context.Background(), refsReq)
	if !refsRes.Composed() || !strings.Contains(refsPrompt, "Daily sync job 305108658 failed at 06:00") || !strings.Contains(refsPrompt, "no console link") || !strings.Contains(refsPrompt, "Should we rerun it?") {
		t.Fatalf("refs-only partial intent dropped text, ref, or ask: composed=%v prompt=%s", refsRes.Composed(), refsPrompt)
	}
	// Degraded refs-only partial intent (nil model) must also preserve in.Text cleanly.
	refsNoModel := New(host).ComposeSync(context.Background(), refsReq)
	if !strings.Contains(refsNoModel.FinalText(), "Daily sync job 305108658 failed at 06:00") {
		t.Fatalf("degraded refs-only partial intent wiped in.Text: %q", refsNoModel.FinalText())
	}

	// 3. intent.refs with MaxIntentRefs+1 empty {} objects is rejected BEFORE empty-ref filtering.
	tooManyEmpty := make([]approvaldurable.MessageSendIntentRef, outboundvoice.MaxIntentRefs+1)
	rawTooMany, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli",
		Target:  "ou_peer_human",
		Text:    "Update ready.",
		Key:     "pass2-max-refs",
		Intent:  &approvaldurable.MessageSendIntent{Refs: tooManyEmpty},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawTooMany); err == nil {
		t.Fatalf("expected %d empty intent.refs objects to be rejected before filtering", len(tooManyEmpty))
	}
}

type fi2LifecycleStore struct {
	*platformtest.MemStore
	mu   sync.Mutex
	rows map[string]db.PreparedApprovalLifecycle
}

func newFI2LifecycleStore() *fi2LifecycleStore {
	return &fi2LifecycleStore{MemStore: &platformtest.MemStore{}, rows: map[string]db.PreparedApprovalLifecycle{}}
}

func (s *fi2LifecycleStore) SavePreparedApproval(_ context.Context, id string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, token string, envelope []byte) error {
	return s.SavePreparedApprovalTracked(context.Background(), db.PreparedApprovalLifecycle{
		InteractionID: id, CreatedAt: createdAt, ExpiresAt: expiresAt, Family: family, ToolName: toolName,
		MachineID: machineID, SessionID: sessionID, IdempotencyToken: token, Envelope: envelope,
	})
}

func (s *fi2LifecycleStore) SavePreparedApprovalTracked(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.State = db.PreparedApprovalPending
	rec.Envelope = slices.Clone(rec.Envelope)
	s.rows[rec.InteractionID] = rec
	return nil
}

func (s *fi2LifecycleStore) UpdatePreparedApprovalExpiry(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	r.ExpiresAt, r.Envelope = expiresAt, slices.Clone(envelope)
	s.rows[id] = r
	return nil
}

func (s *fi2LifecycleStore) GetPreparedApproval(_ context.Context, id string) (string, time.Time, time.Time, []byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	return r.State, r.CreatedAt, r.ExpiresAt, slices.Clone(r.Envelope), ok, nil
}

func (s *fi2LifecycleStore) ClaimPreparedApprovalExecution(_ context.Context, id string, _, _ time.Time) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.State != db.PreparedApprovalPending {
		return false, r.State, nil
	}
	r.State = db.PreparedApprovalExecuting
	s.rows[id] = r
	return true, r.State, nil
}

func (s *fi2LifecycleStore) FinishPreparedApproval(_ context.Context, id string, _ time.Time, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rows[id]; ok {
		r.State = state
		s.rows[id] = r
	}
	return nil
}

func (s *fi2LifecycleStore) ScanPreparedApprovalsByState(_ context.Context, _ string, _ func(string, time.Time, time.Time, []byte) error) error {
	return nil
}

func (s *fi2LifecycleStore) ReservePreparedApprovalComposing(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.State = db.PreparedApprovalComposing
	s.rows[rec.InteractionID] = rec
	return nil
}

func (s *fi2LifecycleStore) CancelComposingPreparedApproval(_ context.Context, id string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rows[id]; ok && r.State == db.PreparedApprovalComposing {
		r.State = db.PreparedApprovalCancelled
		s.rows[id] = r
		return true, nil
	}
	return false, nil
}

func (s *fi2LifecycleStore) PromotePreparedApprovalFromComposing(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return false, "", nil
	}
	if r.State != db.PreparedApprovalComposing {
		return false, r.State, nil
	}
	r.State, r.ExpiresAt, r.Envelope = db.PreparedApprovalPending, expiresAt, slices.Clone(envelope)
	s.rows[id] = r
	return true, r.State, nil
}

func (s *fi2LifecycleStore) WithdrawPreparedApproval(_ context.Context, id, reason string, _ time.Time) (bool, db.PreparedApprovalLifecycle, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return false, db.PreparedApprovalLifecycle{}, false, nil
	}
	if r.State != db.PreparedApprovalComposing && r.State != db.PreparedApprovalPending {
		return false, r, true, nil
	}
	r.State, r.WithdrawReason = db.PreparedApprovalWithdrawn, reason
	s.rows[id] = r
	return true, r, true, nil
}

func (s *fi2LifecycleStore) GetPreparedApprovalLifecycle(_ context.Context, id string) (db.PreparedApprovalLifecycle, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	return r, ok, nil
}

func (s *fi2LifecycleStore) FindActiveMessageSendByOrigin(_ context.Context, _ []string, _, _, _, _ string, _ time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, error) {
	return nil, nil, nil
}

func (s *fi2LifecycleStore) ListActiveMessageSendApprovalsForOrigin(_ context.Context, _ []string, _ string, _ time.Time, _ int) ([]db.PreparedApprovalLifecycle, error) {
	return nil, nil
}

type fi2DurableHost struct {
	*platformtest.FakeBase
}

func (h *fi2DurableHost) ApplyHubSetting(context.Context, string, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ApplyOwnSetting(context.Context, assistantwire.ToolCall, string, string, json.RawMessage, string, string, string) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ApprovalWaitingWindow() time.Duration { return time.Hour }
func (h *fi2DurableHost) BatchSettingsHooks(assistantwire.ToolCall) settings.BatchHooks {
	return settings.BatchHooks{}
}
func (h *fi2DurableHost) DiscardHubSetting(context.Context, string, string)               {}
func (h *fi2DurableHost) DiscardMessageSend(context.Context, approvalops.Durable, string) {}
func (h *fi2DurableHost) ExecuteExternalSources(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ExecuteMessageSend(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ExecuteRepositoryAdd(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) FinishJournal(context.Context, proto.Interaction, string, string, bool) {}
func (h *fi2DurableHost) HasApprovalJournal(context.Context, proto.Interaction) (bool, error) {
	return false, nil
}
func (h *fi2DurableHost) HistoryTimeout() time.Duration                                { return 5 * time.Second }
func (h *fi2DurableHost) HubKeepsSettings() bool                                       { return false }
func (h *fi2DurableHost) LivePreparedCreatedAt(string) (time.Time, bool)               { return time.Time{}, false }
func (h *fi2DurableHost) RecordEnd(proto.Interaction, string, *proto.Resolution) error { return nil }
func (h *fi2DurableHost) RecordEndBy(proto.Interaction, string, string, *proto.Resolution) error {
	return nil
}
func (h *fi2DurableHost) RestoresItself(proto.Interaction) bool    { return false }
func (h *fi2DurableHost) TellResolved(assistantwire.FleetResolved) {}

type fi2ResolveCard struct {
	ix         proto.Interaction
	prepared   *approvaldurable.Prepared
	claimed    bool
	resolution *proto.Resolution
	endedBy    string
	resolved   chan struct{}
	done       chan proto.Resolution
	expired    bool
}

func (c *fi2ResolveCard) IxPtr() *proto.Interaction           { return &c.ix }
func (c *fi2ResolveCard) Prepared() *approvaldurable.Prepared { return c.prepared }
func (c *fi2ResolveCard) Claimed() bool                       { return c.claimed }
func (c *fi2ResolveCard) SetClaimed(v bool)                   { c.claimed = v }
func (c *fi2ResolveCard) Orphaned() bool                      { return false }
func (c *fi2ResolveCard) HandedToOwner() bool                 { return false }
func (c *fi2ResolveCard) Resolution() *proto.Resolution       { return c.resolution }
func (c *fi2ResolveCard) SetResolution(r *proto.Resolution)   { c.resolution = r }
func (c *fi2ResolveCard) Resolved() chan struct{}             { return c.resolved }
func (c *fi2ResolveCard) SetResolved(ch chan struct{})        { c.resolved = ch }
func (c *fi2ResolveCard) Done() chan proto.Resolution         { return c.done }
func (c *fi2ResolveCard) EndedBy() string                     { return c.endedBy }
func (c *fi2ResolveCard) SetEndedBy(by string)                { c.endedBy = by }
func (c *fi2ResolveCard) Expired() bool                       { return c.expired }
func (c *fi2ResolveCard) SetExpired(v bool)                   { c.expired = v }
func (c *fi2ResolveCard) SetAnswered(_, _ string)             {}

type fi2ResolvePort struct {
	approvaldurable.ClarifyPort
	base    platform.Base
	mu      sync.Mutex
	durable *approvaldurable.Component
	card    *fi2ResolveCard
}

func (p *fi2ResolvePort) Hello(ctx context.Context) assistantwire.Hello { return p.base.Hello(ctx) }
func (p *fi2ResolvePort) FleetLock()                                    { p.mu.Lock() }
func (p *fi2ResolvePort) FleetUnlock()                                  { p.mu.Unlock() }
func (p *fi2ResolvePort) CardCurrent(card approvaldurable.ClarifyCard) bool {
	c, ok := card.(*fi2ResolveCard)
	return ok && c == p.card
}
func (p *fi2ResolvePort) PersistentOwnerProposal(proto.Interaction) bool        { return false }
func (p *fi2ResolvePort) ClearCardNotice(string, time.Time)                     {}
func (p *fi2ResolvePort) RecordEndBy(string, string, string, *proto.Resolution) {}
func (p *fi2ResolvePort) RecordEndOccurrenceStrictBy(proto.Interaction, string, string, *proto.Resolution) error {
	return nil
}
func (p *fi2ResolvePort) ChannelsEnded(proto.Interaction, *proto.Resolution) {}
func (p *fi2ResolvePort) CardBurstResolved(context.Context, proto.Interaction, proto.Resolution, string) {
}
func (p *fi2ResolvePort) InteractionResolvedSoon(context.Context, proto.Interaction, proto.Resolution, string) {
}
func (p *fi2ResolvePort) FinishPending(approvaldurable.ClarifyCard) {}
func (p *fi2ResolvePort) Durable() *approvaldurable.Component       { return p.durable }
func (p *fi2ResolvePort) AlreadyAnswered(id, status string, _ proto.Resolution) error {
	return errors.New("already answered " + id + ":" + status)
}
func (p *fi2ResolvePort) TerminalError(n approvaldurable.TerminalNotice) error { return n.Msg }
func (p *fi2ResolvePort) JournalApplying(context.Context, proto.Interaction) error {
	return nil
}
func (p *fi2ResolvePort) KeepAlways(proto.Interaction, proto.Resolution)                           {}
func (p *fi2ResolvePort) JournalFinished(context.Context, proto.Interaction, string, string, bool) {}
func (p *fi2ResolvePort) JournalAborted(context.Context, proto.Interaction)                        {}
func (p *fi2ResolvePort) EndPreparedIf(card approvaldurable.ClarifyCard, status, reason, text string, guard func(*approvaldurable.Prepared) bool) bool {
	return (approvaldurable.ResolveFlow{}).EndPreparedIfBy(p, card, status, reason, text, guard, "")
}
func (p *fi2ResolvePort) DispatchConversationScheduled(context.Context, string, string) bool {
	return false
}

func fi2MessageSendDurable(t *testing.T, id, eventID, sendID string) *approvalops.Durable {
	t.Helper()
	rawArgs, err := json.Marshal(map[string]any{
		"channel": "larkcli", "target": "ou_peer_human", "text": "hello", "idempotency_key": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(map[string]any{"send_id": sendID, "outbound_event_id": eventID})
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithOrigin("m1", "s1").WithIdempotencyToken(sendID + ":" + id)
	return &d
}
