package recordingext

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

const (
	guardEveryDefault = 5 * time.Second
)

// roomStateTerminal reports room states that can no longer accept photos:
// retries would only re-read forever without any chance of delivery.
func roomStateTerminal(state string) bool {
	return state == "ended" || state == "deleted"
}

// maintenanceLoop runs the periodic production work that has no HTTP caller:
// the per-recording meeting guard (quiet/long reminders and unanswered
// auto-end) and retries of queued room photo forwarding. It pauses for drain,
// waits for an in-flight round, and resumes with a rescan on the same instance.
type maintenanceLoop struct {
	app   *runtimeApp
	wake  chan struct{}
	ticks <-chan time.Time

	mu     sync.Mutex
	paused bool
	active int
	idle   chan struct{}
}

func newMaintenanceLoop(app *runtimeApp, ticks <-chan time.Time) *maintenanceLoop {
	return &maintenanceLoop{
		app: app, wake: make(chan struct{}, 1), ticks: ticks,
		idle: closedIdle(),
	}
}

func (l *maintenanceLoop) kick() {
	if l == nil {
		return
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *maintenanceLoop) start(ctx context.Context) {
	if l == nil {
		return
	}
	if l.app != nil {
		l.app.markPhotoRescan()
	}
	l.kick()
	go l.loop(ctx)
}

func (l *maintenanceLoop) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
			l.run(ctx)
		case <-l.ticks:
			l.run(ctx)
		}
	}
}

func (l *maintenanceLoop) run(ctx context.Context) {
	l.mu.Lock()
	if l.paused || ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	l.active++
	if l.active == 1 {
		l.idle = make(chan struct{})
	}
	l.mu.Unlock()
	defer l.finish()

	if l.app == nil {
		return
	}
	l.app.runGuardChecks(ctx)
	l.app.retryPendingPhotos(ctx)
}

func (l *maintenanceLoop) finish() {
	l.mu.Lock()
	l.active--
	if l.active == 0 && l.idle != nil {
		close(l.idle)
		l.idle = nil
	}
	l.mu.Unlock()
}

func (l *maintenanceLoop) drain(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.paused = true
	if l.active == 0 {
		l.mu.Unlock()
		return nil
	}
	idle := l.idle
	l.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *maintenanceLoop) resume() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.paused = false
	l.mu.Unlock()
	l.kick()
}

func (l *maintenanceLoop) status() (paused bool, active int) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.paused, l.active
}

func (a *runtimeApp) guardEveryOr() time.Duration {
	if a != nil && a.guardEvery > 0 {
		return a.guardEvery
	}
	return guardEveryDefault
}

// listRecordingIDs pages through every recording domain id in the KB store.
func (a *runtimeApp) listRecordingIDs(ctx context.Context) ([]string, error) {
	if a == nil || a.store == nil {
		return nil, nil
	}
	var out []string
	cursor := ""
	for {
		page, err := a.store.List(ctx, kbdoc.ListQuery{Cursor: cursor, Limit: kbdoc.MaxListLimit})
		if err != nil {
			return nil, err
		}
		for _, snap := range page.Items {
			if snap.DomainID != "" {
				out = append(out, string(snap.DomainID))
			}
		}
		if !page.More || page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

func (a *runtimeApp) guardPolicySnapshot(ctx context.Context) meetingroom.GuardPolicy {
	read := a.policySnapshot
	if read == nil && a.sessions != nil {
		read = a.sessions.PolicySnapshot
	}
	if read == nil {
		return meetingroom.GuardPolicy{}
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	snap, err := read(pctx, "")
	if err != nil {
		return meetingroom.GuardPolicy{}
	}
	return meetingroom.GuardPolicy{
		Quiet:       time.Duration(snap.Guard.QuietSeconds) * time.Second,
		Limit:       time.Duration(snap.Guard.LimitSeconds) * time.Second,
		AutoEnd:     snap.Guard.AutoEnd,
		Keep:        a.guardKeepOr(),
		AutoEndWait: a.guardAutoEndOr(),
	}
}

// guardInput projects the live state the guard rules read: the current audio
// edge, the latest speech position/sequence, and the wall-clock anchors.
func (a *runtimeApp) guardInput(ctx context.Context, id string, state *docwriter.RecordingState) meetingroom.GuardInput {
	var in meetingroom.GuardInput
	if state == nil || state.Meta == nil {
		return in
	}
	in.CreatedAt = state.Meta.StartedAt
	in.SpeechAt = state.Meta.Updated
	in.Bot = state.Meta.Device == "lark"
	if live, err := a.readLiveDoc(ctx, id); err == nil {
		in.SpeechSeq = int64(len(live.Segments))
		for _, sg := range live.Segments {
			if sg.Text != "" && sg.End > in.SpeechTo {
				in.SpeechTo = sg.End
			}
		}
	}
	edge := in.SpeechTo
	if a.audio != nil {
		if st, err := a.audio.State(ctx, id); err == nil {
			for _, sp := range st.Spans() {
				if sec := float64(sp[1]) / float64(audioRate); sec > edge {
					edge = sec
				}
			}
			if sec := sampleToSeconds(st.ConfirmedTo()); sec > edge {
				edge = sec
			}
		}
	}
	in.EdgeSeconds = edge
	if in.SpeechAt.IsZero() || (!in.CreatedAt.IsZero() && in.SpeechAt.Before(in.CreatedAt)) {
		in.SpeechAt = in.CreatedAt
	}
	return in
}

// runGuardChecks evaluates every active hub-transcribed meeting's guard once.
func (a *runtimeApp) runGuardChecks(ctx context.Context) {
	if a == nil || a.rooms == nil || a.store == nil {
		return
	}
	policy := a.guardPolicySnapshot(ctx)
	if policy.Quiet <= 0 && policy.Limit <= 0 {
		return
	}
	ids, err := a.listRecordingIDs(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		state, err := a.recordingState(ctx, id)
		if err != nil || state == nil || state.Meta == nil || state.Transcription == nil {
			continue
		}
		meta := state.Meta
		t := state.Transcription
		if !state.HubTranscribed || t.Mode != "hub" || t.State == "final" || t.State == "failed" ||
			meta.Complete || !meta.EndedAt.IsZero() || meta.Stopped() || meta.Trimmed() {
			continue
		}
		in := a.guardInput(ctx, id, state)
		res := a.rooms.GuardCheck(id, in, policy, now)
		for _, r := range res.Due {
			a.deliverGuardReminder(ctx, id, r.Reason, r.Minutes, now)
		}
		if res.AutoEnd {
			at := now.UTC()
			if _, err := a.rooms.EndMeeting(ctx, id, meetingroom.StopOptions{At: &at}); err == nil {
				a.stopPhoneAudio(id, "recording_stopped")
				a.afterMeetingEnded(id)
			}
		}
	}
}

func (a *runtimeApp) deliverGuardReminder(ctx context.Context, id, reason string, minutes int, now time.Time) {
	a.phoneMu.Lock()
	sock := a.phones[id]
	a.phoneMu.Unlock()
	if sock != nil {
		_ = sock.writeJSON(map[string]any{"type": "reminder", "reason": reason, "minutes": minutes})
	}
	body := "Your meeting has been quiet."
	if reason == meetingroom.ReminderLong {
		body = "Your meeting has reached its recording limit."
	}
	occurrence := meetingroom.ReminderKey(id, reason) + ":" + strconv.FormatInt(now.Unix(), 10)
	_, _ = a.deliver(ctx, sessionport.DeliverRequest{
		Kind:          sessionport.DeliverGuard,
		OccurrenceKey: occurrence,
		Destinations:  []string{sessionport.DestinationPhone},
		DomainRef:     sessionport.DomainRef{RecordingID: id},
		RecordingID:   id,
		Link:          "/meetings",
		Title:         "Meeting reminder",
		Body:          body,
	})
}
