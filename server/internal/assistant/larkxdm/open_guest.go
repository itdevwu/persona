package larkxdm

import (
	"context"
	"errors"
	"fmt"
)

// OpenGuest turns params, a group visitor's start on a runtime with no guest isolation, into what a private-chat
// visitor's full session is: an ordinary conversation in the assistant's directory, with the tools the runtime has. What
// the hub decides stays as for any guest: it lists and runs only the guest's Persona tools, which the conversation asks
// for under id, the one its guest is registered with, since such a runtime picks its own; and the owner's live snapshot
// is not sent.
//
// announced says the computer's node keeps Persona's tools to a registered guest's (nodeproto.GuestToolSession),
// knownBefore tells the sessions the hub knows there before the start is sent, prepare readies the assistant's directory
// and says where it is, and adopt keeps a session as the registered guest's. own takes the session the start answered
// with, as KeepAnswer does: one the hub knew before is refused and left alone, one that cannot be told of or kept is
// stopped, since it would go on with the visitor's words and the runtime's own tools; and one that is kept is logged as
// running without isolation.
func (s *Service) OpenGuest(ctx context.Context, machine, id, runtime string, params map[string]any, announced bool,
	knownBefore func() (func(id string) (bool, error), error), prepare func() (string, error), adopt func(session string) error) (own func(session string) error, err error) {
	if !announced {
		return nil, errors.New("this computer's Persona is too old to run a group visitor without isolation: it would list the owner's tools")
	}
	known, err := knownBefore()
	if err != nil {
		return nil, err
	}
	cwd, err := prepare()
	if err != nil {
		return nil, err
	}
	delete(params, "guest")
	params["cwd"], params["public"], params["guest_tool_session"] = cwd, true, id
	return func(session string) error {
		before, err := known(session)
		kept, unread := s.VisitorKept(ctx, session)
		if before || kept != "" {
			return fmt.Errorf("the start answered with session %q, which the hub knew before: it is not the visitor's", session)
		}
		if err = errors.Join(err, unread); err == nil {
			err = adopt(session)
		}
		if err != nil {
			s.starts.wasStopped(s.host, session)
			if wh, ok := s.host.(WorkspaceHost); !ok || !wh.StopGuestSession(ctx, machine, session) {
				s.host.Logf("group guest: session %s on %s could not be kept as a visitor's, nor stopped", session, machine)
			}
			return fmt.Errorf("the start answered with session %q, which could not be told of or kept as the visitor's and was asked to stop: %w", session, err)
		}
		s.host.Logf("visitor session runs without isolation: runtime %s has none (session %s)", runtime, session)
		return nil
	}, nil
}
