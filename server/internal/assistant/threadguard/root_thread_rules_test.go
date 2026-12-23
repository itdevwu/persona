package threadguard_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/threadguard"
	"github.com/nwverse/persona/server/internal/db"
)

// An agent with no name is "an agent", not two spaces: a bare directory mark is no name (the line's wording is the lark
// module's, TestThreadPostTextWithoutAnAgentName there).
func TestThreadNameOfAnAgentWithoutOne(t *testing.T) {
	for _, name := range []string{"", ".", "/", "  "} {
		if got := threadguard.AgentName(name); got != "" {
			t.Fatalf("AgentName(%q) = %q", name, got)
		}
	}
}

// What was said in a topic is already there: a decision from it is not posted back (the post step asks Postable).
func TestThreadDecisionsAreNotPostable(t *testing.T) {
	for source, want := range map[string]bool{
		db.DecisionManual: true, db.DecisionCard: true, db.DecisionOutcome: true, db.DecisionAgent: true, db.DecisionThread: false,
	} {
		if got := threadguard.Postable(db.TodoDecisionRow{Source: source}); got != want {
			t.Errorf("Postable(%s) = %v, want %v", source, got, want)
		}
	}
}
