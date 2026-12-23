//go:build !assistant_shard || assistant_inbox

package cardpolicy_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Literal source identities from the root's card-source declaration block keep this matrix independent of the
// category table used by the adapter under test.
const (
	f6lcardAgentCardsToOwner        = "agent_cards_to_owner"
	f6lcardAgentDone                = "agent_done"
	f6lcardAgentSecretForm          = "agent_secret_form"
	f6lcardAskEscalated             = "ask_escalated"
	f6lcardAskEscalatedDirection    = "ask_escalated_direction"
	f6lcardAskEscalatedIrreversible = "ask_escalated_irreversible"
	f6lcardAskEscalatedOutward      = "ask_escalated_outward"
	f6lcardAskEscalatedOwnerKnows   = "ask_escalated_owner_knows"
	f6lcardAskUser                  = "ask_user"
	f6lcardBriefFallback            = "brief_fallback"
	f6lcardCaptureSorted            = "capture_sorted"
	f6lcardDayRecap                 = "day_recap"
	f6lcardDecision                 = "decision"
	f6lcardDecisionDirection        = "decision_direction"
	f6lcardDecisionIrreversible     = "decision_irreversible"
	f6lcardDecisionOutward          = "decision_outward"
	f6lcardDecisionOwnerKnows       = "decision_owner_knows"
	f6lcardExternalReceipt          = "external_receipt"
	f6lcardHealthTellFailed         = "health_tell_failed"
	f6lcardHealthWater              = "health_water"
	f6lcardKBHistory                = "kb_history"
	f6lcardKBOutage                 = "kb_outage"
	f6lcardLarkUndelivered          = "lark_undelivered"
	f6lcardLeaderNeedsUser          = "leader_needs_user"
	f6lcardMemoryMerge              = "memory_merge"
	f6lcardMinutesReady             = "minutes_ready"
	f6lcardNotifyOwnerAsked         = "notify_owner_asked"
	f6lcardNotifyScheduled          = "notify_scheduled"
	f6lcardNotifyUser               = "notify_user"
	f6lcardOutboundWrite            = "outbound_write"
	f6lcardOwnerDirection           = "owner_direction"
	f6lcardOwnerInPerson            = "owner_in_person"
	f6lcardOwnerIrreversible        = "owner_irreversible"
	f6lcardOwnerKnows               = "owner_knows"
	f6lcardOwnerMoney               = "owner_money"
	f6lcardOwnerTurnQuestion        = "owner_turn_question"
	f6lcardPageAlert                = "page_alert"
	f6lcardPlanIrreversible         = "plan_irreversible"
	f6lcardPlanMoney                = "plan_money"
	f6lcardPlanOutward              = "plan_outward"
	f6lcardRelayRefusal             = "relay_refusal"
	f6lcardScheduleFailed           = "schedule_failed"
	f6lcardScheduleLimitRetry       = "schedule_limit_retry"
	f6lcardScheduleSkipped          = "schedule_skipped"
	f6lcardScheduleStreak           = "schedule_streak"
	f6lcardSecretForm               = "secret_form"
	f6lcardSettingsDirection        = "settings_direction"
	f6lcardSettingsInPerson         = "settings_in_person"
	f6lcardSettingsIrreversible     = "settings_irreversible"
	f6lcardSettingsMoney            = "settings_money"
	f6lcardSettingsOutward          = "settings_outward"
	f6lcardSettingsOwnerKnows       = "settings_owner_knows"
	f6lcardTaskFailed               = "task_failed"
	f6lcardTodoRemind               = "todo_remind"
	f6lcardUntagged                 = "untagged"
	f6lcardWeeklyReview             = "weekly_review"
)

func TestCardGateClassCoversAllCategories(t *testing.T) {
	cardGateClass := func(source, level string) assistantwire.PushGateClass {
		return cardpolicy.GateClass(source, cardpolicy.CategoryOf(source), "", false, assistantwire.NotifyPush, level, "")
	}
	for _, src := range []string{
		f6lcardSecretForm, f6lcardAgentSecretForm, f6lcardOutboundWrite, f6lcardLeaderNeedsUser,
		f6lcardDecision, f6lcardDecisionDirection, f6lcardDecisionOwnerKnows, f6lcardDecisionOutward, f6lcardDecisionIrreversible,
		f6lcardAskEscalated, f6lcardAskEscalatedDirection, f6lcardAskEscalatedOwnerKnows, f6lcardAskEscalatedOutward, f6lcardAskEscalatedIrreversible,
		f6lcardPlanMoney, f6lcardPlanOutward, f6lcardPlanIrreversible,
		f6lcardHealthTellFailed, f6lcardSettingsDirection, f6lcardSettingsOwnerKnows, f6lcardSettingsOutward,
		f6lcardSettingsMoney, f6lcardSettingsIrreversible, f6lcardSettingsInPerson,
		f6lcardOwnerDirection, f6lcardOwnerKnows, f6lcardOwnerMoney, f6lcardOwnerIrreversible, f6lcardOwnerInPerson, f6lcardOwnerTurnQuestion,
		f6lcardAskUser,
	} {
		if got := cardGateClass(src, ""); got != assistantwire.PushGateDecision {
			t.Errorf("cardGateClass(%q) = %q, want %q", src, got, assistantwire.PushGateDecision)
		}
	}
	for _, src := range []string{
		f6lcardTodoRemind, f6lcardHealthWater, f6lcardPageAlert, f6lcardMinutesReady, f6lcardWeeklyReview,
		f6lcardDayRecap, f6lcardBriefFallback, f6lcardAgentDone, f6lcardAgentCardsToOwner,
		f6lcardNotifyScheduled, f6lcardNotifyOwnerAsked, f6lcardExternalReceipt, f6lcardKBOutage, f6lcardLarkUndelivered,
	} {
		if got := cardGateClass(src, ""); got != assistantwire.PushGateSubscribed {
			t.Errorf("cardGateClass(%q) = %q, want %q", src, got, assistantwire.PushGateSubscribed)
		}
	}
	if got := cardGateClass(f6lcardNotifyUser, assistantwire.LevelP0); got != assistantwire.PushGateUrgent {
		t.Errorf("cardGateClass(notify_user, P0) = %q, want %q", got, assistantwire.PushGateUrgent)
	}
	for _, src := range []string{
		f6lcardNotifyUser, f6lcardMemoryMerge, f6lcardCaptureSorted, f6lcardKBHistory,
		f6lcardTaskFailed, f6lcardRelayRefusal, f6lcardScheduleFailed, f6lcardScheduleSkipped,
		f6lcardScheduleStreak, f6lcardScheduleLimitRetry, f6lcardUntagged,
	} {
		if got := cardGateClass(src, assistantwire.LevelP1); got != assistantwire.PushGateSilent {
			t.Errorf("cardGateClass(%q, P1) = %q, want %q", src, got, assistantwire.PushGateSilent)
		}
	}
}
