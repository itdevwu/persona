package inboxview

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/telemetry"
)

// listingKey marks the context of a request that lists the Inbox (StartList).
type listingKey struct{}

// StartList starts the collect phase of listing the Inbox for r, a span in a traced request (telemetry.ListPhase), and
// gives the request to go on with; collected ends the phase with the rows it saw. Project for that request is then the
// list's project phase. Every way to list the Inbox starts here (the whole list, the changes since a cursor, the items
// of one source or scope, what the assistant may see), so all of them have the same phases. Reading one item or the
// done history projects items too and is no list: Project has no span of its own there.
func StartList(r *http.Request) (_ *http.Request, collected func(rows int)) {
	_, collected = telemetry.ListPhase(r.Context(), telemetry.ListInbox, telemetry.PhaseCollect)
	return r.WithContext(context.WithValue(r.Context(), listingKey{}, true)), collected
}

// projecting starts the project phase when ctx is of a request that lists the Inbox.
func projecting(ctx context.Context) (context.Context, func(rows int)) {
	if ctx.Value(listingKey{}) == nil {
		return ctx, func(int) {}
	}
	return telemetry.ListPhase(ctx, telemetry.ListInbox, telemetry.PhaseProject)
}
