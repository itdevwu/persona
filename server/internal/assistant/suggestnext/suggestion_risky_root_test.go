//go:build !assistant_shard || assistant_conversation

package suggestnext_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/suggestnext"
	"github.com/nwverse/persona/server/internal/proto"
)

func risky(texts ...string) bool { return cardpolicy.Risky(texts...) }

// The session lists mark a risky suggestion with the work agents' risky words (agents_work_turns.go) too.
func TestSuggestionRisky(t *testing.T) {
	for _, c := range []struct {
		text  string
		risky bool
	}{
		{"Fix both", false},
		{"Do 1 and 3", false},
		{"继续", false},
		{"Yes, go ahead", false},
		{"Make it shorter", false},
		{"Delete the old branch", true},
		{"push it", true},
		{"Deploy to staging", true},
		{"发布吧", true},
		{"Send the reply", true},
		{"run `make test`", true},
		{"git reset --hard", true},
		{"rm -rf build", true},
		{"Docker compose up", true},
		{"运行npm test", true},
		{"Open ~/Downloads/report.pdf", true},
		{"Look at src/app/main.go", true},
		{"Check /etc/hosts/", true},
		{"See https://example.com/x", true},
		{"Try example.com", true},
		{"Use sk-abcdef123456789", true},
		{"The token is a8f3k29dk3l2m4n5b6v7c8x9z0q1", true},
	} {
		sess := proto.Session{Suggestion: c.text}
		suggestnext.Decorate(&sess, nil, func(t string) bool { return risky(t) })
		if sess.SuggestionRisky != c.risky {
			t.Errorf("%q: risky=%v, want %v", c.text, sess.SuggestionRisky, c.risky)
		}
	}
}
