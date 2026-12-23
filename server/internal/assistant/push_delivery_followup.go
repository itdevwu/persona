package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/notifygate"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// pushDeliveryFailedTool marks the manager's follow-up note sent to wake a conversation after a notify_user
	// push finishes with zero accepted devices. Refused in turn, it leaves delivery without emitting another push.
	pushDeliveryFailedTool = "push_delivery_failed"
	// maxFeishuFallbackBodyRunes bounds the body summary included in a P0 Feishu bot fallback DM.
	maxFeishuFallbackBodyRunes = 400
	// maxFollowupBodyExcerptRunes bounds the notification excerpt included in a conversation follow-up note.
	maxFollowupBodyExcerptRunes = 160
)

func (s *Service) deliveryFollowupTurnSent(session string) func() {
	return s.notifs.followups.MarkTurnSent(session, time.Now().UTC())
}
func (s *Service) deliveryFollowupTurnStarted(session string, newTurn bool) {
	s.notifs.followups.TurnStarted(session, newTurn)
}
func (s *Service) clearDeliveryFollowupTurn(session string) { s.notifs.followups.ClearTurn(session) }
func (s *Service) inDeliveryFollowupTurn(session string) bool {
	return s.notifs.followups.InTurn(session, time.Now().UTC())
}
func (s *Service) markNotificationFeishuCopied(notifID string) {
	s.notifs.followups.MarkFeishuCopied(notifID, time.Now().UTC())
}
func (s *Service) notificationFeishuCopied(notifID string) bool {
	return s.notifs.followups.FeishuCopied(notifID, time.Now().UTC())
}

func (s *Service) pushDeliveryFailedAsync(ctx context.Context, ev PushDeliveryFailed) {
	s.notifs.deliveryWG.Add(1)
	go func() {
		defer s.notifs.deliveryWG.Done()
		s.notifyLog().PushDeliveryFailed(ctx, ev)
	}()
}

func (s *Service) dispatchDeliveryFailureFollowupAsync(ctx context.Context, id assistantwire.NotificationID) {
	if id == "" {
		return
	}
	s.notifs.deliveryWG.Add(1)
	go func() {
		defer s.notifs.deliveryWG.Done()
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		s.processNotificationDeliveryFailure(wctx, id)
	}()
}

// waitPushDeliveryFailed waits for any in-flight asynchronous push.delivery_failed handlers (tests).
func (s *Service) waitPushDeliveryFailed() {
	s.notifs.deliveryWG.Wait()
}

// processNotificationDeliveryFailure executes the owner-decided post-failure actions for notification id:
//  1. For P0 pushes, attempt one Feishu bot private DM via the already-configured Feishu bot (no duplicate sends)
//     and record the fallback result on the durable notification record.
//  2. For notify_user notifications originating in a conversation, unless P0 Feishu fallback already reached the owner
//     or this notification was sent in a follow-up-woken turn, post a localized follow-up note and wake the
//     conversation at most once.
func (s *Service) processNotificationDeliveryFailure(ctx context.Context, id assistantwire.NotificationID) {
	if id == "" {
		return
	}
	now := time.Now().UTC()

	// Step 1: P0 Feishu bot DM fallback (at most once per notification).
	var (
		doFallback bool
		fbRec      assistantwire.NotificationRecord
		fbKey      string
	)
	s.notifs.mu.Lock()
	if err := s.notifyLog().LoadLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		s.logf("assistant: load notifications for delivery follow-up: %v", err)
		return
	}
	idx := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id })
	if idx < 0 {
		s.notifs.mu.Unlock()
		return
	}
	rec := s.notifs.items[idx]
	if rec.DeliveryFailed && rec.PushLevel == assistantwire.LevelP0 && rec.FallbackStatus == "" {
		key := notifylog.P0FallbackKey(rec.ID, rec.PushID)
		if s.notifs.followups.ClaimP0Fallback(key, now) {
			doFallback = true
			fbRec = rec
			fbKey = key
		}
	}
	s.notifs.mu.Unlock()

	if doFallback {
		status, fbReason := s.runP0FeishuFallback(ctx, fbRec, fbKey)
		s.notifs.mu.Lock()
		if err := s.notifyLog().LoadLocked(ctx); err == nil {
			if i := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id }); i >= 0 {
				s.notifs.items[i].FallbackChannel = channel.Feishu
				s.notifs.items[i].FallbackStatus = status
				s.notifs.items[i].FallbackReason = fbReason
				if err := s.notifyLog().SaveLocked(ctx, time.Now().UTC()); err != nil {
					s.logf("assistant: save notifications after P0 Feishu fallback: %v", err)
				}
			}
		}
		s.notifs.mu.Unlock()
		s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	}

	// Step 2: Originating conversation follow-up note & wake once (with loop prevention).
	var (
		doFollowup bool
		wakeRec    assistantwire.NotificationRecord
	)
	s.notifs.mu.Lock()
	if err := s.notifyLog().LoadLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		return
	}
	idx = slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id })
	if idx >= 0 {
		r := &s.notifs.items[idx]
		eligible := r.DeliveryFailed &&
			r.Kind == assistantwire.NotificationKindNotifyUser &&
			r.SessionID != "" &&
			!r.DeliveryFollowupSent &&
			!r.DeliverySuppressWake &&
			r.FallbackStatus != assistantwire.PushFallbackSent
		if eligible {
			r.DeliveryFollowupSent = true
			wakeRec = *r
			doFollowup = true
			if err := s.notifyLog().SaveLocked(ctx, time.Now().UTC()); err != nil {
				s.logf("assistant: save notifications before delivery follow-up: %v", err)
			}
		}
	}
	s.notifs.mu.Unlock()

	if !doFollowup {
		return
	}
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})

	text := prompts.RenderPushDeliveryFailed(prompts.PushDeliveryFailed{
		Language:       answerLanguage(s.hello(ctx).Locale),
		NotificationID: string(wakeRec.ID),
		Title:          strings.TrimSpace(wakeRec.Title),
		BodyExcerpt:    clip(oneLine(wakeRec.Body), maxFollowupBodyExcerptRunes),
		Outcome:        string(wakeRec.DeliveryOutcome),
		Reason:         strings.TrimSpace(wakeRec.DeliveryReason),
		FallbackFailed: wakeRec.FallbackStatus == assistantwire.PushFallbackFailed,
		FallbackReason: strings.TrimSpace(wakeRec.FallbackReason),
	})
	s.relayOrQueueOn(ctx, string(wakeRec.MachineID), string(wakeRec.SessionID), relayMsg{
		From:      string(wakeRec.ID),
		FromTitle: "Persona",
		Tool:      pushDeliveryFailedTool,
		Text:      text,
		OnceID:    "pushfail:" + string(wakeRec.ID),
		At:        time.Now().UTC(),
	})
}

func (s *Service) runP0FeishuFallback(ctx context.Context, rec assistantwire.NotificationRecord, key string) (assistantwire.PushFallbackStatus, string) {
	if s.notificationFeishuCopied(string(rec.ID)) {
		s.logf("assistant: P0 Feishu fallback skipped duplicate send for %s (already copied to Feishu)", rec.ID)
		return assistantwire.PushFallbackSent, ""
	}
	if s.larkAbsent() {
		return assistantwire.PushFallbackNotConfigured, ""
	}
	st, err := s.chat().Status(ctx)
	if err != nil {
		if errors.Is(err, larkhost.ErrNoChannel) || answered(err) {
			return assistantwire.PushFallbackNotConfigured, ""
		}
		reason := clip(oneLine(err.Error()), notifylog.MaxBodyRunes)
		s.logf("assistant: P0 Feishu fallback status failed (%s): %v", rec.ID, err)
		return assistantwire.PushFallbackFailed, reason
	}
	if !st.Ready || strings.TrimSpace(st.Owner) == "" {
		return assistantwire.PushFallbackNotConfigured, ""
	}
	card, fallback := s.p0FeishuFallbackCard(ctx, rec)
	postCtx := feishuSendAs(ctx, "push_fallback", string(rec.MachineID), string(rec.SessionID))
	if _, err := s.chat().Post(postCtx, larkhost.Target{}, "", card, fallback, key); err != nil {
		reason := clip(oneLine(err.Error()), notifylog.MaxBodyRunes)
		s.logf("assistant: P0 Feishu fallback post failed (%s): %v", rec.ID, err)
		return assistantwire.PushFallbackFailed, reason
	}
	return assistantwire.PushFallbackSent, ""
}

func (s *Service) p0FeishuFallbackCard(ctx context.Context, rec assistantwire.NotificationRecord) (*botcard.Card, string) {
	l := s.botLang(ctx)
	title := clip(strings.TrimSpace(rec.Title), notifylog.MaxTitleRunes)
	if title == "" {
		title = i18n.T(l, "assistant-notify.feishu_fallback_tag")
	}
	bodySummary := clip(strings.TrimSpace(rec.Body), maxFeishuFallbackBodyRunes)
	note := i18n.T(l, "assistant-notify.feishu_fallback_note")
	if reason := strings.TrimSpace(rec.DeliveryReason); reason != "" {
		note = i18n.T(l, "assistant-notify.feishu_fallback_note_reason", i18n.Args{"reason": reason})
	}
	card := botcard.NewCard(title, botcard.Red, title).
		Tag(i18n.T(l, "assistant-notify.feishu_fallback_tag"), botcard.Red)
	if bodySummary != "" {
		card.Markdown(botcard.CardMarkdown(bodySummary))
	}
	card.Meta(botcard.EscapeMarkdown(note))
	if rec.SessionID != "" {
		if btn := s.openButton(ctx, string(rec.MachineID), string(rec.SessionID)); btn != nil {
			card.Buttons(btn)
		}
	}
	parts := []string{title}
	if bodySummary != "" {
		parts = append(parts, bodySummary)
	}
	parts = append(parts, note)
	return card, strings.Join(parts, "\n\n")
}

// notificationBook is the Service's notifications book (Service.notifs). The log's lock and records are here, not in
// the component, which New is handed them: the root's follow-ups, quotes and snapshot read take the same lock, the
// follow-ups mark records in place, and stale_todo_sweep_test.go (#19908's lane) reads the records.
type notificationBook struct {
	mu         sync.Mutex
	items      []assistantwire.NotificationRecord
	log        atomic.Pointer[notifylog.Component] // the log, made on first use (notifyLog)
	quotes     notifygate.Quotes
	followups  notifylog.FollowupBook
	deliveryWG sync.WaitGroup
	warmMu     sync.Mutex
	warmCh     chan struct{} // closed when the read that fills the log's view is over; nil when none is under way
}

// notifyLog is the Service's notifications log (internal/assistant/notifylog). A Service gets it at its first use, a
// Service a test builds as a literal too, on the book's lock and records.
func (s *Service) notifyLog() *notifylog.Component {
	if c := s.notifs.log.Load(); c != nil {
		return c
	}
	c := assembly.NewNotifyLog(s, s, assembly.NotifyLogPorts{
		NotificationsChanged: func(ctx context.Context) {
			s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
		},
		DeliveryFollowUp:     s.processNotificationDeliveryFailure,
		DeliveryFollowUpSoon: s.dispatchDeliveryFailureFollowupAsync,
		SessionTodo: func(ctx context.Context, machine, session string) (string, bool) {
			t, ok := s.todoOfSession(ctx, machine, session)
			return t.ID, ok
		},
		MainConversation: func(ctx context.Context) string { return s.settings(ctx).Main },
		LockedSchedule: func(ctx context.Context) (*schedule.Schedule, error) {
			return s.schedule().LockedSchedule(ctx)
		},
	}, &s.notifs.mu, &s.notifs.items)
	s.notifs.log.CompareAndSwap(nil, c)
	return s.notifs.log.Load()
}

// notificationEntry is a notification as the root's writers know it; recordNotification writes it to the log.
type notificationEntry struct {
	id                   string
	pushID               assistantwire.PushID
	pushLevel            string
	kind                 assistantwire.NotificationKind
	source               string
	title                string
	body                 string
	at                   time.Time
	machineID            string
	sessionID            string
	conversationTitle    string
	todoID               string
	taskID               string
	taskTitle            string
	runID                string
	runStatus            assistantwire.NotificationRunStatus
	space                string
	spaceKnown           bool // space was told, not guessed: "" is then the main space (notified_snapshot.go)
	held                 bool
	heldReason           string
	deliverySuppressWake bool
	// deliveryFailed: the hub's push request itself failed, so nobody was told (deliveryReason says why).
	deliveryFailed bool
	deliveryReason string
	// needsOwner: a scheduled task's turn that asks the owner something, was cut off or is blocked; it starts unhandled
	// like a failed run (notifylog's startingAck).
	needsOwner bool
}

// recordNotification appends a notify_user or scheduled-task push record to the durable log and broadcasts an update.
func (s *Service) recordNotification(ctx context.Context, in notificationEntry) {
	s.notifyLog().Record(ctx, assistantwire.NotificationRecord{
		ID: assistantwire.NotificationID(in.id), Kind: in.kind, Source: in.source, Title: in.title, Body: in.body, At: in.at,
		MachineID: wireids.MachineID(in.machineID), SessionID: wireids.SessionID(in.sessionID),
		ConversationTitle: in.conversationTitle, TodoID: wireids.TodoID(in.todoID),
		TaskID: assistantwire.ScheduledTaskID(in.taskID), TaskTitle: in.taskTitle,
		RunID: assistantwire.ScheduleRunID(in.runID), RunStatus: in.runStatus, Space: in.space, SpaceKnown: in.spaceKnown,
		Held: in.held, HeldReason: in.heldReason, PushID: in.pushID, PushLevel: in.pushLevel,
		DeliverySuppressWake: in.deliverySuppressWake, DeliveryFailed: in.deliveryFailed, DeliveryReason: in.deliveryReason,
	}, in.needsOwner)
}

func (s *Service) maybeExternalReceipt(ctx context.Context, machine, session string, turnStart time.Time, running, attentionSuppressed bool) {
	if running {
		return
	}
	st, ok := s.store().(outboundreceipt.Store)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	records, err := st.Interactions(ctx, machine, session, 100)
	if err != nil {
		return
	}
	ids := outboundreceipt.InteractionIDs(records)
	sends, err := st.SentAsUsersForInteractions(ctx, ids, time.Now().Add(-outboundreceipt.ReceiptLookback))
	if err != nil {
		return
	}
	var continued map[string]bool
	if outboundreceipt.HasBefore(records, s.born) {
		var page struct {
			Items []proto.Item `json:"items"`
		}
		if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 4}, &page); err == nil {
			continued = outboundreceipt.ContinuationIDs(page.Items, turnStart)
		}
	}
	receipts := outboundreceipt.SelectAll(records, sends, s.born, turnStart, continued, func(id string) bool {
		return s.notifyLog().ClaimOnce(ctx, id)
	})
	if len(receipts) == 0 {
		return
	}
	space, spaceKnown := s.selfSpace(ctx, session)
	for _, receipt := range receipts {
		s.sendExternalReceipt(ctx, machine, session, space, spaceKnown, attentionSuppressed, receipt)
	}
}

func (s *Service) sendExternalReceipt(ctx context.Context, machine, session, space string, spaceKnown, attentionSuppressed bool, receipt outboundreceipt.Receipt) {
	title, body := outboundreceipt.Text(s.botLang(ctx), receipt.Code, receipt.Title, receipt.Body)
	level, id := outboundreceipt.Level(receipt.Code, attentionSuppressed), string(receipt.ID)
	res, err := s.pushResult(withCard(ctx, cardExternalReceipt), Notification{ID: id, Subtitle: "Persona", DeviceID: machine,
		SessionID: session, Title: title, Body: body, Level: level, RelatedKey: id, Track: space,
		GateClass: assistantwire.PushGateSubscribed})
	entry := notificationEntry{id: id, kind: assistantwire.NotificationKindNotifyUser, source: cardExternalReceipt,
		title: title, body: body, pushLevel: level, machineID: machine, sessionID: session, space: space, spaceKnown: spaceKnown,
		deliverySuppressWake: true}
	if err != nil {
		entry.deliveryFailed, entry.deliveryReason = true, err.Error()
		s.recordNotification(ctx, entry)
		s.logf("assistant: external receipt push failed: %v", err)
		if level == assistantwire.LevelP0 {
			s.dispatchDeliveryFailureFollowupAsync(ctx, receipt.ID)
		} else if !attentionSuppressed {
			_ = s.channelsCopiedFor(id, machine, session, title, body)
		}
		return
	}
	if !pushgrade.SuppressesCopies(res) {
		if err := s.promoteSupervision(session); err != nil {
			s.logf("assistant: external receipt promote: %v", err)
		}
		s.channelsCopiedFor(id, machine, session, title, body)
	}
	entry.held, entry.heldReason = res.Held, res.Reason
	s.recordNotification(ctx, entry)
}
