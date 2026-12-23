package fleetinventory

import (
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TodoReportBuilder puts together what the hub shows of the to-dos on sessions (assistantwire.TodoReport): the open to-do a
// session works for, and for one that works for none, the to-do it was on that was closed last. The zero value is empty.
type TodoReportBuilder struct {
	report    assistantwire.TodoReport
	completed map[[2]string]closedLink
}

type closedLink struct {
	link assistantwire.TodoLink
	at   time.Time
}

// Open adds the open to-do its session works for.
func (b *TodoReportBuilder) Open(link assistantwire.TodoLink) {
	b.report.Links = append(b.report.Links, link)
}

// Closed adds a to-do closed at at that its session was on.
func (b *TodoReportBuilder) Closed(link assistantwire.TodoLink, at time.Time) {
	key := [2]string{link.MachineID, link.SessionID}
	if old, ok := b.completed[key]; ok && !at.After(old.at) && (!at.Equal(old.at) || link.TodoID <= old.link.TodoID) {
		return
	}
	if b.completed == nil {
		b.completed = map[[2]string]closedLink{}
	}
	b.completed[key] = closedLink{link: link, at: at}
}

// Report is the report, in the order of the sessions, with the work of the conversations the to-dos came from and the sessions
// that are quiet.
func (b *TodoReportBuilder) Report(origins map[string]proto.WorkState, quiet map[[2]string]bool) *assistantwire.TodoReport {
	r := b.report
	if r.Origins = origins; r.Links == nil {
		r.Links = []assistantwire.TodoLink{}
	}
	for _, c := range b.completed {
		r.Completed = append(r.Completed, c.link)
	}
	for key := range quiet {
		r.Quiet = append(r.Quiet, assistantwire.SessionRef{MachineID: key[0], SessionID: key[1]})
	}
	link := func(x, y assistantwire.TodoLink) int {
		return strings.Compare(x.MachineID+"/"+x.SessionID, y.MachineID+"/"+y.SessionID)
	}
	slices.SortFunc(r.Links, link)
	slices.SortFunc(r.Completed, link)
	slices.SortFunc(r.Quiet, func(x, y assistantwire.SessionRef) int {
		return strings.Compare(x.MachineID+"/"+x.SessionID, y.MachineID+"/"+y.SessionID)
	})
	return &r
}

// LinkedAt is when a session was put on a to-do last, of the times at it was, and when the to-do was made for none.
func LinkedAt(at iter.Seq[time.Time], made time.Time) time.Time {
	var latest time.Time
	for t := range at {
		if t = t.UTC().Round(0); t.After(latest) {
			latest = t
		}
	}
	if latest.IsZero() && !made.IsZero() {
		latest = made.UTC().Round(0)
	}
	return latest
}

// BySession are sessions by computer and id, nil for none.
func BySession(sessions []proto.Session) map[[2]string]proto.Session {
	if len(sessions) == 0 {
		return nil
	}
	out := make(map[[2]string]proto.Session, len(sessions))
	for _, c := range sessions {
		out[[2]string{c.MachineID, c.SessionID}] = c
	}
	return out
}
