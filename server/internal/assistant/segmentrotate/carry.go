package segmentrotate

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// summaryInputMaxBytes bounds the turns a new summary is written from.
	summaryInputMaxBytes = 120000
	// carryWindowShare is the part of the target model's context window a carried transcript may take, one in this many:
	// the rest is for the engine's own instructions and tools, the owner's message and the answer.
	carryWindowShare = 4
	// maskHeadBytes is how much of a tool's output is masked before it is clipped, so that a credential cut at the clip
	// is still seen whole. Masking takes about 0.6 ms a KiB.
	maskHeadBytes = 4 << 10
	// maskInputBytes is the same for the strings of a tool's input, of which less is kept.
	maskInputBytes = 2 << 10
)

// History is what a switch knows of its source conversation.
type History struct {
	items    []proto.Item
	whole    bool // the items go back to the conversation's start
	skipped  bool // some items were left out
	previous string
}

// NewHistory is the items of a handoff page (logicalhistory.HandoffPage), whole when they go back to the conversation's
// start and skipped when the page left some out, after the earlier summary previous ("": none).
func NewHistory(items []proto.Item, whole, skipped bool, previous string) History {
	return History{items: items, whole: whole, skipped: skipped, previous: previous}
}

// TrailingTools is TrailingCompletedToolTurns of the history; partial also when some of the history was left out.
func (s History) TrailingTools() ([]prompts.HandoffTurn, bool) {
	tail, partial := TrailingCompletedToolTurns(s.items)
	return tail, partial || s.skipped
}

const credentialMark = "[REDACTED" // transcript's marks: a value's, and a private key's

// escape is a character written as an escape, in JSON or a shell string; escapedColor a terminal color written so.
var (
	escape       = lazyre.New(`\\(?:[nrt]|u[0-9a-fA-F]{4})`)
	escapedColor = lazyre.New(`\\(?:u001[bB]|x1[bB]|033|e)\[[0-9;?]*[ -/]*[@-~]`)
)

// maskText is s with what looks like a credential masked. An escape hides the start of what follows it, so s is also
// read with a space after each and without escaped colors; that reading is used only when it finds more.
func maskText(s string) string {
	masked := transcript.MaskSecrets(s)
	plain := escape.ReplaceAllString(escapedColor.ReplaceAllString(s, ""), "$0 ")
	if plain == s {
		return masked
	}
	spaced := transcript.MaskSecrets(plain)
	if strings.Count(spaced, credentialMark) > strings.Count(masked, credentialMark) {
		return spaced
	}
	return masked
}

// maskHead is s without terminal colors, or of a long s its first limit bytes. It ends where no credential can be under
// way, so that one the cut would split is left out whole.
func maskHead(s string, limit int) (head string, cut bool) {
	if len(s) > 4*limit { // no more than this much can matter, colors included
		s, cut = s[:4*limit], true
	}
	s = transcript.StripANSI(s)
	if len(s) <= limit && !cut {
		return s, false
	}
	s = s[:min(len(s), limit)]
	end := strings.LastIndexFunc(s, func(r rune) bool {
		return r <= ' ' || r > '~' || strings.ContainsRune("\"'`,;(){}[]<>|", r)
	})
	return s[:max(0, end)], true
}

// maskedClip is s clipped to keep bytes, what looks like a credential masked first.
func maskedClip(s string, keep int) string {
	head, cut := maskHead(s, maskHeadBytes)
	head = maskText(head)
	if cut {
		head += "…"
	}
	return ClipUTF8Bytes(head, keep)
}

// maskedInput is the start of a tool's JSON input with what looks like a credential masked in its decoded strings, its
// fields in their own order: the ones that say where come first. Input that is not JSON is left out.
func maskedInput(raw json.RawMessage) string {
	const left = "…"
	room := maskInputBytes // for the strings of all fields together
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		var v any
		if dec.Decode(&v) != nil {
			return left
		}
		return maskedJSON(v, &room, left)
	}
	if _, err := dec.Token(); err != nil {
		return left
	}
	var fields []string
	for dec.More() {
		if room <= 0 {
			return "{" + strings.Join(append(fields, left), ",") + "}"
		}
		key, err := dec.Token()
		name, ok := key.(string)
		var v any
		if err != nil || !ok || dec.Decode(&v) != nil {
			return left
		}
		field := maskedJSON(map[string]any{name: v}, &room, "{"+left+"}")
		fields = append(fields, field[1:len(field)-1])
	}
	return "{" + strings.Join(fields, ",") + "}"
}

// maskedJSON is v as JSON with its strings and its fields named like a credential masked, left when it can't be checked.
func maskedJSON(v any, room *int, left string) string {
	short, err := json.Marshal(maskedStrings(v, room))
	if err != nil {
		return left
	}
	clean, err := transcript.SanitizeShareArguments(short)
	if err != nil {
		return left
	}
	return clean
}

// maskedStrings is a decoded JSON value with its strings masked. They share room bytes: the last to fit is cut, and
// what comes after it is left out.
func maskedStrings(v any, room *int) any {
	if *room <= 0 {
		return "…"
	}
	switch t := v.(type) {
	case string:
		head, cut := maskHead(t, *room)
		*room -= len(t)
		head = maskText(head)
		if cut {
			head += "…"
		}
		return head
	case []any:
		for i := range t {
			if *room <= 0 {
				return append(t[:i], "…")
			}
			t[i] = maskedStrings(t[i], room)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			t[k] = maskedStrings(t[k], room)
		}
	}
	return v
}

// masked reports whether something in a handoff was masked.
func masked(summary string, recent []prompts.HandoffTurn) bool {
	return strings.Contains(summary, credentialMark) ||
		slices.ContainsFunc(recent, func(t prompts.HandoffTurn) bool { return strings.Contains(t.Text, credentialMark) })
}

// Carry fills h's summary for a switch whose source engine left none of its own. A short conversation goes as it is
// (HandoffSummaryTranscript) and no model is asked. That takes all of it: a history that does not reach its start, or
// that follows an earlier summary, does not qualify. A longer one, or one too big for the target model's window
// (tokens, 0 unknown), gets a new summary from run, whose input is JSON. Both read the same turns, so neither passes
// on what the other leaves out.
func (s History) Carry(ctx context.Context, h *prompts.SegmentHandoff, window int, timeout time.Duration,
	run func(ctx context.Context, input string) (assistantwire.ModelCompleteResult, error)) (proto.HandoffSummarySource, string, error) {
	turns, partial := SummaryTurns(s.items, summaryInputMaxBytes)
	h.Partial = h.Partial || partial || s.skipped || !s.whole
	if len(turns) == 0 { // nothing new to summarize
		h.Summary = s.previous
		if s.previous == "" {
			return proto.HandoffSummaryNone, "", nil
		}
		return proto.HandoffSummaryPrevious, "", nil
	}
	if text, ok := carriedTranscript(turns, window); ok && s.whole && s.previous == "" {
		h.Summary, h.Transcript, h.Recent = text, true, nil // the transcript ends with the recent turns
		h.Partial = h.Partial || slices.ContainsFunc(s.items, func(it proto.Item) bool { return it.Kind == proto.KindImage })
		return proto.HandoffSummaryTranscript, "", nil
	}
	payload := map[string]any{"previous_summary": s.previous, "history": turns}
	if h.FromLauncher != "" || h.FromModel != "" {
		payload["previous_execution"] = map[string]string{"launcher": h.FromLauncher, "model": h.FromModel}
	}
	input, err := json.Marshal(payload)
	if err != nil {
		return proto.HandoffSummaryNone, "", err
	}
	return Summarize(ctx, h, timeout, s.previous, func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
		return run(ctx, string(input))
	})
}

// carriedTranscript is turns as the handoff carries them, one record a line. It is false when they do not fit
// the summary's place whole, or take too much of the target's window: a token is at least one byte, so the bytes bound
// the tokens. It is also false when the handoff's sanitizing would change the text: a cut there would drop words.
func carriedTranscript(turns []prompts.HandoffTurn, window int) (string, bool) {
	records := make([]string, 0, len(turns))
	for _, t := range turns {
		records = append(records, t.Record())
	}
	text := strings.Join(records, "\n")
	size := len(prompts.ContextBody(text))
	fits := size <= SummaryMaxBytes && (window <= 0 || size <= window/carryWindowShare)
	return text, text != "" && fits && SanitizeText(text) == text
}

// WrittenSummary is summary when a model or an engine wrote it, "" when it is the transcript itself: a check of what a
// summary claims has nothing to read there.
func WrittenSummary(source proto.HandoffSummarySource, summary string) string {
	if source == proto.HandoffSummaryTranscript {
		return ""
	}
	return summary
}
