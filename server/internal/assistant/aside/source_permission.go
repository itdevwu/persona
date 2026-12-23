package aside

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// BindSourcePermission preserves the exact live permission proof when a side chat calls on its source's authority.
// A proof bound to the side and call is rebound to the source conversation; every other proof loses its session.
func BindSourcePermission(ctx context.Context, side, parent, name string, args json.RawMessage) context.Context {
	proof := devicewire.SourcePermissionFrom(ctx)
	if proof.Matches(side, name, args) {
		proof.Session = parent
	} else {
		proof.Session = ""
	}
	return devicewire.WithSourcePermission(ctx, proof)
}
