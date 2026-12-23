package prompts

import (
	"encoding/json"
	"strings"
)

// Record is t as a handoff carries it: a JSON object on one line. A line break, a quote or a role name inside the text
// stays inside it, so nothing a tool printed can begin another record. The role is always the server's own word for
// where the text came from.
func (t HandoffTurn) Record() string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // code stays readable; the template's ctx keeps the text from closing the block
	if enc.Encode(t) != nil {
		return ""
	}
	return strings.TrimSpace(b.String())
}

// lineBreaks are the characters some readers end a line at.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

// QuotedSummary is a written summary with every line marked, so that none of them can read as a record.
func (h SegmentHandoff) QuotedSummary() string {
	return "> " + strings.ReplaceAll(lineBreaks.Replace(h.Summary), "\n", "\n> ")
}
