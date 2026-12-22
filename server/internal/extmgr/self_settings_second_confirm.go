package extmgr

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A setting the owner has to confirm twice (selfChange.secondConfirm; an extension's entry_settings declare such
// options, entry_settings.schema.json second_confirmations). Two cards follow one another, both with the risk. The
// first saves nothing: it only notes, in memory, that the owner allowed exactly this change in this conversation. The
// second uses that note up and, once allowed, saves. The note comes from the owner's answer alone; no argument of the
// tool makes one. Declining, not answering, a restart or a change of the setting in between saves nothing, and the
// next try starts at the first card.

// cardStep is a change's card: the nth of so many.
type cardStep struct{ nth, of int }

var onlyCard, firstCard, secondCard = cardStep{1, 1}, cardStep{1, 2}, cardStep{2, 2}

// firstConfirmLife is how long an allowed first card waits for its second.
const firstConfirmLife = 10 * time.Minute

type firstConfirm struct{ machine, session, key, digest string }

// firstConfirms are the allowed first cards whose second has not been shown. The zero value is ready.
type firstConfirms struct {
	mu sync.Mutex
	at map[firstConfirm]time.Time
}

func (f *firstConfirms) note(c firstConfirm, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at == nil {
		f.at = map[firstConfirm]time.Time{}
	}
	for old, at := range f.at {
		if now.Sub(at) >= firstConfirmLife {
			delete(f.at, old)
		}
	}
	f.at[c] = now
}

// take uses c up, and says whether it was noted and is still in time.
func (f *firstConfirms) take(c firstConfirm, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.at[c]
	delete(f.at, c)
	return ok && now.Sub(at) < firstConfirmLife
}

// ownerAnswered: the owner allowed this very card, not a remembered answer or the assistant.
func ownerAnswered(r proto.Resolution) bool { return r.UserAllowed() && !r.Remembered }

func (h *Manager) noteFirstConfirm(machine, session, key, digest string, r proto.Resolution) (string, error) {
	if !ownerAnswered(r) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	h.firstConfirms.note(firstConfirm{machine, session, key, digest}, time.Now())
	return "The owner gave the first of two confirmations. Nothing is saved yet: call persona_settings again now with the same key and value to show the second card.", nil
}

// askSettingTwice shows the first card and, once it is allowed, the second. A first card answered after its call
// returned leaves its note for the next call with the same change, which then shows the second card.
func (h *Manager) askSettingTwice(ctx context.Context, machine, session string, a settingArgs, s *selfSetting, change *selfChange) (string, error) {
	c := firstConfirm{machine, session, s.key, change.effectiveDigest(s.key, a.Action, change.summary)}
	if !h.firstConfirms.take(c, time.Now()) {
		out, err := h.askSetting(ctx, machine, session, a, s, change, firstCard)
		if err != nil || out.Clarifying || !h.firstConfirms.take(c, time.Now()) {
			return out.Text, err
		}
	}
	out, err := h.askSetting(ctx, machine, session, a, s, change, secondCard)
	return out.Text, err
}

func secondConfirmSummary(l i18n.Lang, change *selfChange, step cardStep) string {
	name := "second_confirm_first"
	if step == secondCard {
		name = "second_confirm_second"
	}
	return i18n.T(l, "hub-self_settings_extensions."+name) + "\n" + change.summary + "\n" + change.secondConfirm
}

type secondConfirmedKey struct{}

// withSecondConfirmed marks the apply of an allowed second card; an apply that needs it refuses without.
func withSecondConfirmed(ctx context.Context) context.Context {
	return context.WithValue(ctx, secondConfirmedKey{}, true)
}

func secondConfirmed(ctx context.Context) bool {
	ok, _ := ctx.Value(secondConfirmedKey{}).(bool)
	return ok
}
