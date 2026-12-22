package assistant

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Group guests (docs/extensions/bots.md "Group access for teammates"). The run itself is the lark module's
// (modules/lark/guest.go): this file is only what that module asks of the core. A guest never enters the owner's
// conversations, so it never reaches handToAssistant, StartRun, feishuMessage or openFromElsewhere.

// StartGroupGuest starts the guest that answers turn's chat and thread, registered before the node starts it. The tools
// are the reply tool plus the owner-listed connector tools that still pass the guest check; one that fails is dropped
// and logged, so the guest starts with fewer tools, never more. Without the lark module no guest starts. A launcher or
// model that is not available fails the start: nothing the owner did not configure runs instead.
func (s *Service) StartGroupGuest(ctx context.Context, group, text string, turn assistantwire.FeishuGuestTurn) (string, string, error) {
	names := make([]string, 0, 1+len(turn.Tools))
	for _, tool := range s.larkModule().HandoffTools() {
		if tool.Name != "" {
			names = append(names, tool.Name)
		}
	}
	if len(names) == 0 {
		return "", "", larkhost.ErrNoChannel
	}
	for _, name := range turn.Tools {
		if err := s.checkGuest(ctx, &GuestSpec{Tools: []string{name}}); err != nil {
			s.logf("assistant: group guest drops %s: %v", name, err)
			continue
		}
		names = append(names, name)
	}
	pick, _, err := s.models().GroupGuestModel(ctx, turn)
	if err != nil {
		return "", "", err
	}
	s.models().NoteLegacyGroupGuest(turn, pick)
	id := newGuestSessionID()
	machine := s.settings(ctx).MachineID
	if err := s.guestSetGroup(ctx, machine, id, group, names); err != nil {
		return "", "", err
	}
	sess, err := s.Start(ctx, StartParams{Text: text, Purpose: models.PurposeGroupGuest, Launcher: pick.Launcher, Model: pick.Model, Effort: pick.Effort,
		GuestTools: names, GuestGroup: group, NewSessionID: id, Origin: OriginChannel, OriginRef: channel.Feishu})
	if err != nil {
		_ = s.guestDrop(context.WithoutCancel(ctx), id) // a start that never ran leaves no guest behind
		return "", "", err
	}
	return sess.MachineID, sess.SessionID, nil
}

// openGroupGuest is larkxdm's OpenGuest for p's start on launcher used, nil when it is no group visitor's or is isolated.
func (s *Service) openGroupGuest(ctx context.Context, machine, used string, p StartParams, params map[string]any) (func(string) error, error) {
	if p.GuestGroup == "" || s.models().GuestIsolated(ctx, machine, used) {
		return nil, nil
	}
	nodes, tells := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	runtime, announced := cmp.Or(s.models().LauncherAgent(ctx, machine, used), used), tells && nodes.NodeAnnounced(machine, nodeproto.GuestToolSession)
	return larkxComponent(s).OpenGuest(ctx, machine, p.NewSessionID, runtime, params, announced, func() (func(string) (bool, error), error) { return s.knownBefore(ctx, machine) },
		func() (string, error) { return s.prepareSpace(ctx, machine, "") }, func(session string) error { return s.guestAdoptRuntime(ctx, machine, p.NewSessionID, session) })
}

// SendGroupGuest sends turn's question into the conversation that answers its chat and thread. One that is gone, or whose
// model has run out of quota, is larkhost.ErrGuestGone: a fresh one runs on a configured backup or is refused.
func (s *Service) SendGroupGuest(ctx context.Context, machine, session, turn, text string) error {
	if c, ok := s.session(ctx, machine, session); ok && s.models().SessionQuotaSpent(ctx, machine, c) {
		return larkhost.ErrGuestGone
	}
	err := s.sendOnce(ctx, machine, map[string]any{"session_id": session, "text": text, "client_msg_id": "bg:" + turn})
	if err != nil && sessionNotFound(err) {
		return larkhost.ErrGuestGone
	}
	return err
}
