package larkxdm

import (
	"cmp"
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
// knownBefore tells the sessions the hub knows there before the start is sent (as KeepStart's), and prepare readies the
// assistant's directory and says where it is. own takes the session the start answered with: it logs that it runs
// without isolation, or refuses one the hub knew before.
func OpenGuest(params map[string]any, id, runtime string, announced bool, knownBefore func() (func(id string) (bool, error), error),
	prepare func() (string, error), logf func(format string, args ...any)) (own func(session string) error, err error) {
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
		if before, err := known(session); err != nil || before {
			return fmt.Errorf("the start answered with session %q, which is not known to be the visitor's own: %w", session, cmp.Or(err, errors.New("the hub knew it before")))
		}
		logf("visitor session runs without isolation: runtime %s has none (session %s)", runtime, session)
		return nil
	}, nil
}
