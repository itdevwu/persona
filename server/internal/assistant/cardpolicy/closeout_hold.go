package cardpolicy

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// CloseoutOwnerCardSuppressed reports whether a closeout-derived owner wait that carries no authorization link must
// not open the generic "do it / skip" card straight to the owner. A closeout-only Unblock: user on a task a
// supervisor owns is handed to that supervisor through the delivery_hold pipeline instead (#13191), and a session
// that still has running background work is waiting on its own jobs rather than on a fresh owner decision (#35740).
// A bare terminal session with neither is still carded, and any authorization link keeps its own card path.
func CloseoutOwnerCardSuppressed(co *proto.Closeout, link *proto.WorkLink, supervised, background bool) bool {
	return co != nil && co.Unblock == "user" && link == nil && (supervised || background)
}
