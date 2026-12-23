package clientop

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrSendTarget = errors.New("client_msg_id already belongs to another target")
var ErrAnnotationReplay = errors.New("annotation requires its own operation receipt")

type SendReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type SendClaimer interface {
	ClaimSend(context.Context, string, string, string) (string, error)
}

// SendReceipt returns the previous outcome for this target. An empty result
// permits preparation on a read and dispatch only after a successful claim.
func SendReceipt(ctx context.Context, store SendClaimer, id, machine, session string, claim bool) (string, error) {
	reader, hasReader := store.(SendReader)
	if !claim {
		if !hasReader {
			return "", nil
		}
		var mid, sid, state string
		err := reader.QueryRow(ctx,
			`SELECT machine_id, session_id, state FROM sent_messages WHERE client_msg_id = $1`, id).Scan(&mid, &sid, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if machine != mid || session != sid {
			return "", ErrSendTarget
		}
		return state, nil
	}
	state, err := store.ClaimSend(ctx, id, machine, session)
	if err != nil || state == "" {
		return "", err
	}
	if !hasReader {
		// In-memory / claim-only stores (e.g. meshStore) do not expose SQL QueryRow.
		if state == "new" {
			return "", nil
		}
		return state, nil
	}
	// Read identity and state in one snapshot, including after a lost claim.
	var mid, sid, readState string
	err = reader.QueryRow(ctx,
		`SELECT machine_id, session_id, state FROM sent_messages WHERE client_msg_id = $1`, id).Scan(&mid, &sid, &readState)
	if err != nil {
		return "", err
	}
	if machine != mid || session != sid {
		return "", ErrSendTarget
	}
	return readState, nil
}

type SendLog struct {
	mu      sync.Mutex
	flights map[string]*SendFlight
}

// SendFlight is one client_msg_id's send: retries arriving while it runs wait for it and get the same answer.
type SendFlight struct {
	machine, session string
	annotation       bool
	done             chan struct{}
	status           int
	body             []byte
	at               time.Time
}

// Join returns the flight for id and whether this request is the one to send it.
func (l *SendLog) Join(id, machine, session string, annotation bool) (*SendFlight, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.flights == nil {
		l.flights = map[string]*SendFlight{}
	}
	for k, f := range l.flights {
		if time.Since(f.at) > 10*time.Minute {
			select {
			case <-f.done:
				delete(l.flights, k)
			default: // never evict an active preparation
			}
		}
	}
	if f := l.flights[id]; f != nil {
		return f, false
	}
	f := &SendFlight{machine: machine, session: session, annotation: annotation, done: make(chan struct{}), at: time.Now()}
	l.flights[id] = f
	return f, true
}

// Wait replays a completed send only to its original target.
func (f *SendFlight) Wait(ctx context.Context, machine, session string, annotation bool) (int, []byte, error) {
	if f.machine != machine || f.session != session {
		return 0, nil, ErrSendTarget
	}
	if annotation || f.annotation {
		return 0, nil, ErrAnnotationReplay
	}
	select {
	case <-f.done:
		return f.status, f.body, nil
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

// Finish publishes the result to all waiters and releases safe retries.
func (l *SendLog) Finish(id string, f *SendFlight, status int, body []byte, forget bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f.status, f.body = status, body
	if forget && l.flights[id] == f {
		delete(l.flights, id)
	}
	close(f.done)
}
