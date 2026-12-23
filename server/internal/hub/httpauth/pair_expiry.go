package httpauth

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// PairGrace is how long a redeemed pair code can still finish the exchange after its first use.
const PairGrace = 2 * time.Minute

// PairExpires is the later of the code's own expiry and the end of its redemption grace, never beyond the original
// expiry: a redemption window cannot extend a code that had already expired.
func PairExpires(p *db.PairToken) time.Time {
	until := p.ExpiresAt
	if p.UsedAt != nil && p.UsedAt.Add(PairGrace).Before(until) {
		until = p.UsedAt.Add(PairGrace)
	}
	return until
}
