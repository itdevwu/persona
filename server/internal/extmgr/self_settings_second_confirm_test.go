package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

func ownerAllows() proto.Resolution   { return proto.Resolution{Allow: new(true)} }
func ownerDeclines() proto.Resolution { return proto.Resolution{Allow: new(false)} }

// twiceHub answers the cards in order; every card past the answers is a failure.
func twiceHub(t *testing.T, answers ...func(f *fakeEntrySettings) proto.Resolution) (*Manager, *fakeEntrySettings, *[]proto.Interaction) {
	t.Helper()
	h, f := entrySettingsHub(t)
	asked := &[]proto.Interaction{}
	h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		*asked = append(*asked, ix)
		if len(*asked) > len(answers) {
			t.Errorf("card %d was not expected: %s", len(*asked), ix.Summary)
			return ownerDeclines(), nil
		}
		return answers[len(*asked)-1](f), nil
	}
	return h, f, asked
}

func always(r proto.Resolution) func(*fakeEntrySettings) proto.Resolution {
	return func(*fakeEntrySettings) proto.Resolution { return r }
}

func setEntry(t *testing.T, h *Manager, key, value string) (string, error) {
	t.Helper()
	return h.toolPersonaSettings(t.Context(), "server", "s1", json.RawMessage(`{"action":"set","key":"extension.example-agents.a1`+key+`","value":`+value+`}`))
}

// Two allowed cards, both with the risk, save once; the extension is told which field was confirmed twice. A change
// of other fields in the same call is on both cards and is saved with it.
func TestSecondConfirmSavesAfterTwoCards(t *testing.T) {
	h, f, asked := twiceHub(t,
		func(f *fakeEntrySettings) proto.Resolution { return ownerAllows() },
		func(f *fakeEntrySettings) proto.Resolution {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.updates) != 0 || f.level != "off" {
				t.Errorf("saved after one card: %+v", f.updates)
			}
			return ownerAllows()
		})
	if _, err := setEntry(t, h, "", `{"assistant_control":"auto","inbox":true}`); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 2 || len(f.updates) != 1 || f.level != "auto" || !f.inbox || !slices.Equal(f.updates[0].SecondConfirmed, []string{"assistant_control"}) {
		t.Fatalf("cards %d updates %+v", len(*asked), f.updates)
	}
	for i, want := range []string{"第 1 次", "第 2 次"} {
		if c := (*asked)[i].Summary; !strings.Contains(c, want) || !strings.Contains(c, fakeRisk) || !strings.Contains(c, "关闭 → 直接放行") || !strings.Contains(c, "进收件箱") {
			t.Errorf("card %d says %q", i+1, c)
		}
	}
	if (*asked)[0].ID == (*asked)[1].ID {
		t.Error("both cards are one interaction")
	}
}

// Anything but two answers of the owner's own saves nothing, with other fields in the call or not.
func TestSecondConfirmSavesNothingOtherwise(t *testing.T) {
	expired := proto.Resolution{Allow: new(true), Late: true}
	autonomous := proto.Resolution{Allow: new(true), AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	remembered := proto.Resolution{Allow: new(true), Always: true, Remembered: true}
	allow := always(ownerAllows())
	for name, answers := range map[string][]func(*fakeEntrySettings) proto.Resolution{
		"first declined":    {always(ownerDeclines())},
		"first unanswered":  {always(proto.Resolution{})},
		"first late":        {always(expired)},
		"first autonomous":  {always(autonomous)},
		"first remembered":  {always(remembered)},
		"second declined":   {allow, always(ownerDeclines())},
		"second unanswered": {allow, always(proto.Resolution{})},
		"second late":       {allow, always(expired)},
		"second autonomous": {allow, always(autonomous)},
		"second remembered": {allow, always(remembered)},
		"changed on first": {func(f *fakeEntrySettings) proto.Resolution {
			f.mu.Lock()
			f.rev++
			f.inbox = true
			f.mu.Unlock()
			return ownerAllows()
		}},
		"changed on second": {allow, func(f *fakeEntrySettings) proto.Resolution {
			f.mu.Lock()
			f.rev++
			f.inbox = true
			f.mu.Unlock()
			return ownerAllows()
		}},
		"revision on second": {allow, func(f *fakeEntrySettings) proto.Resolution { f.mu.Lock(); f.rev++; f.mu.Unlock(); return ownerAllows() }},
	} {
		for _, call := range [][2]string{{".assistant_control", `"auto"`}, {"", `{"assistant_control":"auto","display_name":"新名字"}`}} {
			h, f, asked := twiceHub(t, answers...)
			_, _ = setEntry(t, h, call[0], call[1])
			if len(f.updates) != 0 || f.level != "off" || len(*asked) != len(answers) {
				t.Errorf("%s, set %s: cards %d updates %+v", name, call[1], len(*asked), f.updates)
			}
		}
	}
}

// A declined second card uses the first answer up: the next try shows both cards again.
func TestSecondConfirmStartsOver(t *testing.T) {
	allow := always(ownerAllows())
	h, f, asked := twiceHub(t, allow, always(ownerDeclines()), allow, always(ownerDeclines()))
	for range 2 {
		_, _ = setEntry(t, h, ".assistant_control", `"auto"`)
	}
	if len(*asked) != 4 || !strings.Contains((*asked)[2].Summary, "第 1 次") || len(f.updates) != 0 {
		t.Fatalf("cards %d updates %+v", len(*asked), f.updates)
	}
}

// Every other option, and a step down from the guarded one, keeps its one card.
func TestSecondConfirmOnlyForItsOption(t *testing.T) {
	for from, to := range map[string]string{"off": "confirm", "auto": "read"} {
		h, f, asked := twiceHub(t, always(ownerAllows()))
		f.level = from
		if _, err := setEntry(t, h, ".assistant_control", `"`+to+`"`); err != nil || f.level != to || len(*asked) != 1 ||
			len(f.updates) != 1 || len(f.updates[0].SecondConfirmed) != 0 || strings.Contains((*asked)[0].Summary, fakeRisk) {
			t.Errorf("%s to %s: %v, cards %d updates %+v", from, to, err, len(*asked), f.updates)
		}
	}
	// While the guarded option is on, another field still takes one card.
	h, f, asked := twiceHub(t, always(ownerAllows()))
	f.level = "auto"
	if _, err := setEntry(t, h, "", `{"assistant_control":"auto","inbox":true}`); err != nil || !f.inbox || len(*asked) != 1 {
		t.Errorf("other field: %v, cards %d", err, len(*asked))
	}
}

// A first card answered after its call returned saves nothing; the next call with the same change shows the second
// card, one with another change, from another conversation or too late starts over.
func TestSecondConfirmAfterADetachedFirstCard(t *testing.T) {
	for name, tc := range map[string]struct {
		session, value string
		age            time.Duration
		steps          string
	}{
		"same change":        {"s1", `"auto"`, 0, "第 2 次"},
		"other conversation": {"s2", `"auto"`, 0, "第 1 次"},
		"too late":           {"s1", `"auto"`, firstConfirmLife, "第 1 次"},
	} {
		h, f := entrySettingsHub(t)
		var cards []proto.Interaction
		var ops []approval.Operation
		h.opts.AskPrepared = func(_ context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
			cards, ops = append(cards, ix), append(ops, op)
			return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
		}
		call := func(session string) string {
			out, err := h.toolPersonaSettings(t.Context(), "server", session, json.RawMessage(`{"action":"set","key":"extension.example-agents.a1.assistant_control","value":`+tc.value+`}`))
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		if out := call("s1"); out != approval.WaitingText || len(cards) != 1 {
			t.Fatalf("%s: %q, cards %d", name, out, len(cards))
		}
		out, err := ops[0].Apply(t.Context(), ownerAllows())
		if err != nil || !strings.Contains(out, "Nothing is saved yet") || len(f.updates) != 0 {
			t.Fatalf("%s: first card: %q %v %+v", name, out, err, f.updates)
		}
		for c, at := range h.firstConfirms.at {
			h.firstConfirms.at[c] = at.Add(-tc.age)
		}
		call(tc.session)
		if len(cards) != 2 || !strings.Contains(cards[1].Summary, tc.steps) {
			t.Fatalf("%s: next card %q", name, cards[len(cards)-1].Summary)
		}
		for i, op := range ops {
			if !op.OwnerOnly || op.Durable != nil {
				t.Errorf("%s: card %d is not owner-only or outlives a restart", name, i+1)
			}
		}
	}
}

// No path but an allowed second card reaches the extension (a card kept from before a restart, for one).
func TestSecondConfirmApplyRefusesWithoutIt(t *testing.T) {
	h, f := entrySettingsHub(t)
	c, err := h.setEntrySettings(t.Context(), "example-agents", "accounts", "a1", "assistant_control", json.RawMessage(`"auto"`))
	if err != nil || c.secondConfirm != fakeRisk {
		t.Fatalf("change: %+v %v", c, err)
	}
	if _, err := c.apply(t.Context(), nil); !errors.Is(err, approval.ErrNotApplied) || len(f.updates) != 0 {
		t.Fatalf("applied: %v %+v", err, f.updates)
	}
}
