package meetingbook

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// MeetingRoomHost is the narrow root capability set needed for a restricted fresh room. The candidate cannot supply
// any of these values: machine, identity, profile, purpose, tools and title all come from the Manager.
type MeetingRoomHost interface {
	C5c2Base
	MeetingStore(ctx context.Context) (recordingwire.MeetingStore, error)
	GuestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error
	OriginSet(ctx context.Context, machine, id, origin, ref, ext string)
	OriginDrop(ctx context.Context, id string)
	TitleFixed(machine, id string, started time.Time, kind, topic string)
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
}

type roomCreateHost = MeetingRoomHost

func ensureMeetingRoom(ctx context.Context, h roomCreateHost, rawID string) (SessionRef, error) {
	id, ok := kb.RecordingID(rawID)
	if !ok {
		return SessionRef{}, ErrBoundTargetForbidden
	}
	machine, _ := h.MainSession(ctx)
	if machine == "" {
		return SessionRef{}, ErrBoundTargetForbidden
	}
	ours, online := h.AttendeeMachine(ctx, machine)
	if !ours || !online {
		return SessionRef{}, ErrBoundTargetForbidden
	}
	store, err := h.MeetingStore(ctx)
	if err != nil {
		return SessionRef{}, ErrHostPortUnavailable
	}
	rec, found := store.RecordingCore().Recording(recordingwire.ID(id))
	if !found || rec == nil || rec.Complete || rec.EndedAt != nil {
		return SessionRef{}, ErrBoundTargetForbidden
	}
	sid := c5c2MeetingSessionID(string(id), "room")
	tools := MeetingRoomToolNames()
	if err := h.GuestSetRoom(ctx, machine, sid, string(id), tools...); err != nil {
		return SessionRef{}, err
	}
	h.OriginSet(ctx, machine, sid, c5c2OriginMeeting, string(id), "")
	loc := h.Location(ctx)
	name := strings.TrimSpace(rec.Name)
	if name == "" && rec.Calendar != nil {
		name = strings.TrimSpace(rec.Calendar.Title)
	}
	if name == "" {
		name = rec.StartLabel(loc)
	}
	calendar := (*prompts.MeetingCalendar)(nil)
	if rec.Calendar != nil {
		calendar = &prompts.MeetingCalendar{Title: rec.Calendar.Title, Location: rec.Calendar.Location, Attendees: rec.Calendar.Attendees}
	}
	header := prompts.RenderMeetingRoomHeader(prompts.MeetingRoomHeader{
		Title: name, Started: rec.StartedAt.In(loc).Format("2006-01-02 15:04 MST"),
		Language: string(h.Lang(ctx)), Role: rec.AttendanceRole(), Calendar: calendar,
	})
	startRoom := h.Start
	sess, err := startRoom(ctx, startRoomParams(machine, sid, string(id), header, tools))
	if err != nil {
		return SessionRef{}, err
	}
	actual := sid
	if sess.SessionID != "" {
		actual = sess.SessionID
	}
	if actual != sid {
		h.OriginDrop(ctx, sid)
		h.OriginSet(ctx, machine, actual, c5c2OriginMeeting, string(id), "")
	}
	if err := h.GuestSetRoom(ctx, machine, actual, string(id), tools...); err != nil {
		return SessionRef{}, err
	}
	h.TitleFixed(machine, actual, rec.StartedAt, "会议", name) // i18n-ignore: stored title kind, matching the legacy room
	return SessionRef{MachineID: machine, SessionID: actual}, nil
}

func startRoomParams(machine, sid, recording, header string, tools []string) assistantwire.StartParams {
	return assistantwire.StartParams{
		MachineID: machine, NewSessionID: sid, Text: header, ClientMsgID: "meeting-" + recording,
		ConfigDir: "legacy", Purpose: recordingwire.PurposeMeetingRoom, GuestTools: tools,
		Origin: c5c2OriginMeeting, OriginRef: recording,
	}
}
