package recordingext

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

// goPhotoForward forwards queued room photos and pending withdrawals in a
// background task admitted through the extension's drain boundary. When the
// room is not ready or a send fails transiently the recording stays pending so
// the maintenance loop (or a kb.changed/startup rescan) retries it.
func (a *runtimeApp) goPhotoForward(id string) {
	if a == nil || a.docs == nil {
		return
	}
	// Count the continuation before the caller releases its request admission.
	release := a.gate.admitFollowUp()
	go func() {
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if a.forwardRoomPhotos(ctx, id) {
			a.clearPhotoPending(id)
		} else {
			a.queuePhotoForward(id)
		}
	}()
}

// queuePhotoForward marks recording id as having photo work to retry and wakes
// the maintenance loop.
func (a *runtimeApp) queuePhotoForward(id string) {
	if a == nil || id == "" {
		return
	}
	a.photoMu.Lock()
	if a.photoPending == nil {
		a.photoPending = map[string]struct{}{}
	}
	a.photoPending[id] = struct{}{}
	a.photoMu.Unlock()
	if a.maintenance != nil {
		a.maintenance.kick()
	}
}

func (a *runtimeApp) clearPhotoPending(id string) {
	if a == nil {
		return
	}
	a.photoMu.Lock()
	delete(a.photoPending, id)
	a.photoMu.Unlock()
}

func (a *runtimeApp) pendingPhotoIDs() []string {
	a.photoMu.Lock()
	defer a.photoMu.Unlock()
	out := make([]string, 0, len(a.photoPending))
	for id := range a.photoPending {
		out = append(out, id)
	}
	return out
}

func (a *runtimeApp) markPhotoRescan() {
	if a == nil {
		return
	}
	a.photoMu.Lock()
	a.photoRescan = true
	a.photoMu.Unlock()
}

// retryPendingPhotos runs one maintenance pass: it queues room recordings on
// startup recovery and retries every pending forward.
func (a *runtimeApp) retryPendingPhotos(ctx context.Context) {
	if a == nil || a.docs == nil {
		return
	}
	a.photoMu.Lock()
	rescan := a.photoRescan
	a.photoMu.Unlock()
	if rescan {
		if ids, err := a.listRecordingIDs(ctx); err == nil {
			for _, id := range ids {
				if ctx.Err() != nil {
					break
				}
				state, err := a.recordingState(ctx, id)
				if err != nil || state == nil || state.Room == nil || roomStateTerminal(state.Room.State) {
					continue
				}
				a.queuePhotoForward(id)
			}
			// Clear the startup rescan flag only after listing succeeds; a
			// transient KB read failure retries on the next maintenance round.
			a.photoMu.Lock()
			a.photoRescan = false
			a.photoMu.Unlock()
		}
	}
	for _, id := range a.pendingPhotoIDs() {
		if ctx.Err() != nil {
			return
		}
		state, err := a.recordingState(ctx, id)
		if err != nil {
			if errors.Is(err, docwriter.ErrNotFound) || docwriter.IsRecordingDeleted(err) {
				a.clearPhotoPending(id)
			}
			// A transient KB read failure keeps the pending id for retry.
			continue
		}
		if state == nil || state.Room == nil || roomStateTerminal(state.Room.State) {
			a.clearPhotoPending(id)
			continue
		}
		if a.forwardRoomPhotos(ctx, id) {
			a.clearPhotoPending(id)
		}
	}
}

// forwardRoomPhotos sends the recording's queued photos and pending
// withdrawals to its ready room conversation, advancing the photo book only
// after the host confirms the send. It reports whether no photo work remains.
func (a *runtimeApp) forwardRoomPhotos(ctx context.Context, id string) bool {
	if a == nil || a.sessions == nil || a.docs == nil {
		return false
	}
	state, err := a.recordingState(ctx, id)
	if err != nil || state == nil || state.Room == nil {
		return false
	}
	if roomStateTerminal(state.Room.State) {
		return true // terminal room: stop retrying and drop the pending marker
	}
	if state.Room.State != "ready" || state.Room.SessionID == "" || state.Room.MachineID == "" {
		return false
	}
	queued, withdraw, err := a.photosForRoom(ctx, id)
	if err != nil {
		return false
	}
	if len(queued) == 0 && len(withdraw) == 0 {
		return true
	}
	target := sessionport.SessionRef{MachineID: state.Room.MachineID, SessionID: state.Room.SessionID}
	retry := false
	for _, w := range withdraw {
		msgID := fmt.Sprintf("photo-withdrawn-%s", w.ID)
		res, err := a.sessions.SendBound(ctx, sessionport.SendBoundRequest{
			DomainRef:       sessionport.DomainRef{RecordingID: id},
			Target:          target,
			Mode:            sessionport.BoundModeRoom,
			ClientMessageID: msgID,
			Text:            fmt.Sprintf("Photo %d was withdrawn.", w.N),
		})
		if err != nil || res.State != sessionport.BoundDeliverySent {
			retry = true
			continue
		}
		if err := a.photoWithdrawn(ctx, id, w.N); err != nil {
			retry = true
		}
	}
	for _, p := range queued {
		if err := a.photoSending(ctx, id, p.N); err != nil {
			// Transient book CAS failure: keep queued and retry later.
			retry = true
			continue
		}
		mime, data, err := a.photoImage(ctx, id, p.N)
		if err != nil {
			if errors.Is(err, docwriter.ErrPhotoNotFound) {
				// The photo was deleted since the queue snapshot; clear it.
				_ = a.photoForwarded(ctx, id, p.N)
				continue
			}
			retry = true
			continue
		}
		msgID := fmt.Sprintf("photo-%s", p.ID)
		text := fmt.Sprintf("Photo %d at %s: caption %q, text %q. Call meeting_photo_note to store a note on it.",
			p.N, livealgo.MeetingClock(p.At), p.Caption, p.Text)
		res, err := a.sessions.SendBound(ctx, sessionport.SendBoundRequest{
			DomainRef:       sessionport.DomainRef{RecordingID: id},
			Target:          target,
			Mode:            sessionport.BoundModeRoom,
			ClientMessageID: msgID,
			Text:            text,
			Images:          []sessionport.Image{{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)}},
		})
		if err != nil || res.State != sessionport.BoundDeliverySent {
			retry = true
			continue
		}
		if err := a.photoForwarded(ctx, id, p.N); err != nil {
			retry = true
		}
	}
	latestQueued, latestWithdraw, err := a.photosForRoom(ctx, id)
	if err != nil {
		return false
	}
	return !retry && len(latestQueued) == 0 && len(latestWithdraw) == 0
}
