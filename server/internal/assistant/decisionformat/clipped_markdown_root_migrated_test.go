//go:build !assistant_shard || assistant_channels_ext

package decisionformat_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
)

// A trailing <text_tag> or markdown link clipped by the byte budget must not leave broken markup on the card.
func TestLarkBatchDecisionSanitizesClippedMarkdown(t *testing.T) {
	sanitized := decisionformat.SanitizeTruncatedMarkdown("**Important** context <text_tag color='red'>Irrevers")
	if strings.Count(sanitized, "<text_tag") != strings.Count(sanitized, "</text_tag>") {
		t.Fatalf("unbalanced text_tag after sanitize: %q", sanitized)
	}
	if strings.Count(sanitized, "**")%2 != 0 {
		t.Fatalf("unbalanced bold markers after sanitize: %q", sanitized)
	}
	sanitizedLink := decisionformat.SanitizeTruncatedMarkdown("**Note** details [Open](https://example.com/very/long")
	if strings.Contains(sanitizedLink, "[Open](") {
		t.Fatalf("broken markdown link survived sanitize: %q", sanitizedLink)
	}
}
