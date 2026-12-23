package testkit

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// EffortPicker connects scripted Claude screens to the host's actual terminal
// handlers. The caller supplies the runtime's errors and localized notices.
type EffortPicker struct {
	SessionID        string
	Handle           func(string, func(map[string]any) any)
	SetScreen        func(string, string)
	TUISetEffort     func(context.Context, string, string) error
	SetModes         func(context.Context, string, string, string) error
	Request          func(*testing.T, string, map[string]any) (map[string]any, error)
	Refusal          func(*testing.T, error) (string, map[string]any)
	ListBlockedAgent func()
	DialogText       func() string
	DismissNotice    func() string
	Slider           func(string) string
	PickerKeys       func(string) []string
	NotOpen          error
	DialogOpen       string
	Blocked          any
}

const hcEmptyBox = "────\n❯ \n────\n  ? for shortcuts\n"

func effortPickerFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Only a picker at the bottom of the screen is one: a footer in the scrollback, with the input box under it, is not.
func CheckEffortPickerShown(t *testing.T, effortSlider330 func(string) string, shown func(string) bool) {
	picker325 := effortPickerFixture(t, "claude-2.1.325-effort-picker-120.txt")
	narrow := effortPickerFixture(t, "claude-2.1.206-effort-slider-46.txt")
	for name, c := range map[string]struct {
		screen string
		want   bool
	}{
		"2.1.325 picker":                  {picker325, true},
		"narrow pane, wrapped footer":     {narrow, true},
		"2.1.330 slider":                  {effortSlider330("  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel"), true},
		"closed, picker in scrollback":    {picker325 + "\n❯ /effort\n  ⎿  Cancelled\n────\n❯ \n────\n", false},
		"set, confirmation in scrollback": {"❯ /effort\n  ⎿  Set effort level to high (this session only)\n────\n❯ \n────\n", false},
		"input box":                       {hcEmptyBox, false},
		"another picker":                  {strings.Replace(picker325, "Effort", "Volume", 1), false},
	} {
		if got := shown(c.screen); got != c.want {
			t.Errorf("%s: effortPickerShown = %v, want %v", name, got, c.want)
		}
	}
}

// scriptedEffortPane drives herdr-core terminal t1 like Claude Code's /effort: the command opens the picker after
// lateReads more reads (0: at once), Esc closes it, the arrows leave it open and the confirm key sets the level.
type scriptedEffortPane struct {
	mu        sync.Mutex
	picker    string
	open      bool
	opening   int // reads left before an opened picker shows, -1 none pending
	lateReads int
	keys      [][]string
	sends     []string
	text      string
}

func (p *scriptedEffortPane) install(hc EffortPicker) {
	hc.Handle("terminal.read", func(map[string]any) any {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.opening == 0 {
			p.open, p.opening = true, -1
		} else if p.opening > 0 {
			p.opening--
		}
		text := p.text
		if p.open {
			text = p.picker
		}
		return map[string]any{"text": text, "complete": true, "how": "screen"}
	})
	hc.Handle("terminal.send", func(prm map[string]any) any {
		p.mu.Lock()
		defer p.mu.Unlock()
		text, _ := prm["text"].(string)
		p.sends = append(p.sends, text)
		if text == "/effort" {
			p.opening = p.lateReads
		}
		return map[string]any{}
	})
	hc.Handle("terminal.keys", func(prm map[string]any) any {
		p.mu.Lock()
		defer p.mu.Unlock()
		var keys []string
		for _, k := range prm["keys"].([]any) {
			keys = append(keys, k.(string))
		}
		p.keys = append(p.keys, keys)
		switch keys[len(keys)-1] {
		case "esc":
			if p.open {
				p.open, p.text = false, "❯ /effort\n  ⎿  Cancelled\n"+hcEmptyBox
			}
		case "s":
			if p.open {
				p.open, p.text = false, "❯ /effort\n  ⎿  Set effort level to medium (this session only)\n"+hcEmptyBox
			}
		}
		return map[string]any{}
	})
}

func (p *scriptedEffortPane) state() (open bool, keys [][]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.open, slices.Clone(p.keys)
}

// A picker drawn only after tuiSetEffort gave up on it (a loaded computer) is closed once it shows: it used to stay
// open, holding the terminal, with every send refused for its dialog (#34199).
func CheckTuiSetEffortClosesAPickerThatComesUpLate(t *testing.T, hc EffortPicker) {
	p := &scriptedEffortPane{picker: effortPickerFixture(t, "claude-2.1.325-effort-picker-120.txt"), text: hcEmptyBox, opening: -1, lateReads: 16}
	p.install(hc)
	err := hc.TUISetEffort(context.Background(), "herdr-core:t1", "medium")
	if !errors.Is(err, hc.NotOpen) {
		t.Fatalf("tuiSetEffort = %v, want the picker not seen", err)
	}
	open, keys := p.state()
	if open {
		t.Fatal("the late picker was left open")
	}
	// Only a visible picker, never an unseen dialog, receives Esc.
	if !slices.EqualFunc(keys, [][]string{{"esc"}}, slices.Equal[[]string]) {
		t.Fatalf("keys %v, want one Esc once the picker showed", keys)
	}
}

// A picker left open from before is closed, and the change then goes in as usual.
func CheckTuiSetEffortClosesAPickerLeftOpen(t *testing.T, hc EffortPicker) {
	p := &scriptedEffortPane{picker: effortPickerFixture(t, "claude-2.1.325-effort-picker-120.txt"), text: hcEmptyBox, open: true, opening: -1}
	p.install(hc)
	if err := hc.TUISetEffort(context.Background(), "herdr-core:t1", "medium"); err != nil {
		t.Fatal(err)
	}
	open, keys := p.state()
	if open || len(keys) != 3 || !slices.Equal(keys[0], []string{"esc"}) || !slices.Equal(keys[1], hc.PickerKeys("medium")) ||
		!slices.Equal(keys[2], []string{"s"}) {
		t.Fatalf("open %v keys %v, want Esc, the level, then s", open, keys)
	}
}

// A failure after the picker opened (here its confirm key cannot be found) closes it instead of leaving it.
func CheckTuiSetEffortClosesThePickerWhenItFails(t *testing.T, hc EffortPicker) {
	// The slider's footer names a session-only key only on some levels (2.1.330): once moved, it has none.
	withKey := hc.Slider("  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel")
	p := &scriptedEffortPane{picker: withKey, text: hcEmptyBox, opening: -1}
	p.install(hc)
	hc.Handle("terminal.keys", func(prm map[string]any) any {
		p.mu.Lock()
		defer p.mu.Unlock()
		var keys []string
		for _, k := range prm["keys"].([]any) {
			keys = append(keys, k.(string))
		}
		p.keys = append(p.keys, keys)
		if keys[len(keys)-1] == "esc" {
			p.open, p.text = false, "❯ /effort\n  ⎿  Cancelled\n"+hcEmptyBox
		} else {
			p.picker = hc.Slider("  ←/→ to adjust · Esc to cancel")
		}
		return map[string]any{}
	})
	if err := hc.TUISetEffort(context.Background(), "herdr-core:t1", "high"); !errors.Is(err, hc.NotOpen) {
		t.Fatalf("tuiSetEffort = %v", err)
	}
	if open, keys := p.state(); open || !slices.Equal(keys[len(keys)-1], []string{"esc"}) {
		t.Fatalf("open %v keys %v, want the picker closed with Esc", open, keys)
	}
}

// An agent blocked by a dialog is not working: an effort change says it is the dialog (as a send to it is refused),
// and a picker left open is closed and the change made.
func CheckEffortChangeOnABlockedAgent(t *testing.T, hc EffortPicker, workingText string) {
	hc.ListBlockedAgent()

	t.Run("a permission dialog", func(t *testing.T) {
		hc.Handle("terminal.read", func(map[string]any) any {
			return map[string]any{"text": hc.DialogText(), "complete": true, "how": "screen"}
		})
		err := hc.SetModes(context.Background(), hc.SessionID, "", "high")
		code, data := hc.Refusal(t, err)
		if code != hc.DialogOpen || data["dialog"] == nil {
			t.Fatalf("setModes = %v (%v), want dialog_open naming the dialog, not the agent working", err, data)
		}
		if strings.Contains(err.Error(), workingText) {
			t.Fatalf("a blocked agent was called working: %v", err)
		}
	})

	t.Run("a picker left open", func(t *testing.T) {
		p := &scriptedEffortPane{picker: effortPickerFixture(t, "claude-2.1.325-effort-picker-120.txt"), text: hcEmptyBox, open: true, opening: -1}
		p.install(hc)
		if err := hc.SetModes(context.Background(), hc.SessionID, "", "medium"); err != nil {
			t.Fatal(err)
		}
		if open, keys := p.state(); open || len(keys) != 3 || !slices.Equal(keys[0], []string{"esc"}) {
			t.Fatalf("open %v keys %v, want the picker closed and the level set", open, keys)
		}
	})
}

// A send the host refuses as blocked while the screen shows no dialog (an Esc just closed it) goes in once the host
// catches up: an interrupt's next instruction was refused for a dialog already gone (#34199).
func CheckSendGoesInOnceTheHostStopsCallingItBlocked(t *testing.T, hc EffortPicker) {
	hc.SetScreen("t1", hcEmptyBox)
	var mu sync.Mutex
	var sends int
	hc.Handle("terminal.send", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		if sends++; sends <= 2 {
			return hc.Blocked
		}
		return map[string]any{}
	})
	if _, err := hc.Request(t, "session.send", map[string]any{"session_id": hc.SessionID, "text": "go on"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sends != 3 {
		t.Fatalf("terminal.send %d times, want the two blocked refusals and then the send", sends)
	}
}

// A dialog that shows up while the host calls the agent blocked refuses the send as that dialog, nothing typed again.
func CheckSendRefusedAsTheDialogTheHostIsBlockedOn(t *testing.T, hc EffortPicker) {
	var mu sync.Mutex
	var sends int
	hc.SetScreen("t1", hcEmptyBox)
	hc.Handle("terminal.send", func(map[string]any) any {
		mu.Lock()
		sends++
		mu.Unlock()
		hc.SetScreen("t1", hc.DialogText()) // drawn just after the screen was checked
		return hc.Blocked
	})
	_, err := hc.Request(t, "session.send", map[string]any{"session_id": hc.SessionID, "text": "go on"})
	code, data := hc.Refusal(t, err)
	if code != hc.DialogOpen || data["dialog"] == nil {
		t.Fatalf("send = %v (%v), want dialog_open naming the dialog", err, data)
	}
	mu.Lock()
	defer mu.Unlock()
	if sends != 1 {
		t.Fatalf("terminal.send %d times, want no retry into a dialog", sends)
	}
}

// A send that asks to close notices (dismiss_notice) closes a /effort picker first; without it the refusal says Esc
// closes the picker with nothing changed.
func CheckSendClosesAnEffortPickerWithDismissNotice(t *testing.T, hc EffortPicker) {
	p := &scriptedEffortPane{picker: effortPickerFixture(t, "claude-2.1.325-effort-picker-120.txt"), text: hcEmptyBox, open: true, opening: -1}
	p.install(hc)

	_, err := hc.Request(t, "session.send", map[string]any{"session_id": hc.SessionID, "text": "go on"})
	code, data := hc.Refusal(t, err)
	words := hc.DismissNotice()
	if code != hc.DialogOpen || data["notice"] != true || data["picker"] != "effort" || !strings.Contains(err.Error(), words) {
		t.Fatalf("send = %v (%v), want dialog_open saying the picker closes with Esc", err, data)
	}
	if open, keys := p.state(); !open || len(keys) != 0 {
		t.Fatalf("open %v keys %v: a send without dismiss_notice pressed something", open, keys)
	}

	if _, err := hc.Request(t, "session.send", map[string]any{"session_id": hc.SessionID, "text": "go on", "dismiss_notice": true}); err != nil {
		t.Fatal(err)
	}
	open, keys := p.state()
	p.mu.Lock()
	sends := slices.Clone(p.sends)
	p.mu.Unlock()
	if open || !slices.EqualFunc(keys, [][]string{{"esc"}}, slices.Equal[[]string]) || !slices.Equal(sends, []string{"go on"}) {
		t.Fatalf("open %v keys %v sends %q, want Esc then the message", open, keys, sends)
	}
}
