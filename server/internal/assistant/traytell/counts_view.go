package traytell

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type countsPart struct {
	Counts assistantwire.CountsViewCounts  `json:"counts"`
	Totals *assistantwire.CountsViewTotals `json:"totals,omitempty"`
}

// CountsViewTeller keeps the live loop's counts view between rounds: this run's epoch, the rev of the
// last view made, its counts and totals as JSON (to tell a new view from a repeat) and the encoded view
// ready to send. A view advances its rev only when its counts or totals change.
type CountsViewTeller struct {
	mu    sync.Mutex
	told  bool
	epoch assistantwire.CountsEpoch
	rev   int
	last  []byte
	next  bytes.Buffer
	enc   *json.Encoder
	part  countsPart
	view  []byte
}

// ForgetTold marks the current view as unsent so the next round re-sends it after a reconnect.
func (t *CountsViewTeller) ForgetTold() {
	t.mu.Lock()
	t.told = false
	t.mu.Unlock()
}

// MarkTold records that the hub accepted the latest encoded counts view.
func (t *CountsViewTeller) MarkTold() {
	t.mu.Lock()
	t.told = true
	t.mu.Unlock()
}

// Prepare encodes v when its counts or totals changed and returns the wire payload along with
// whether the hub still needs to be told this view.
func (t *CountsViewTeller) Prepare(v assistantwire.CountsView, build string) ([]byte, bool, error) {
	if t.enc == nil {
		t.epoch, t.enc = assistantwire.CountsEpoch(rand.Text()), json.NewEncoder(&t.next)
	}
	t.next.Reset()
	t.part = countsPart{Counts: v.Counts, Totals: v.Totals}
	err := t.enc.Encode(&t.part)
	t.part = countsPart{}
	if err != nil {
		return nil, false, err
	}
	changed := t.view == nil || !bytes.Equal(t.next.Bytes(), t.last)
	if changed {
		t.rev++
		v.Epoch, v.Rev, v.AsOf, v.Build = t.epoch, t.rev, time.Now().UnixMilli(), build
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false, err
		}
		t.view, t.last = b, append(t.last[:0], t.next.Bytes()...)
	}
	t.mu.Lock()
	if changed {
		t.told = false
	}
	needTell := !t.told
	t.mu.Unlock()
	return t.view, needTell, nil
}
