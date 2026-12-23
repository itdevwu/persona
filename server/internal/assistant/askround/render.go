package askround

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// AnsweredText is what a waiting ask_user returns for r, the answers to ix's questions, and who gave them.
func AnsweredText(ix proto.Interaction, r proto.Resolution) string {
	var b strings.Builder
	if r.AnsweredBy == proto.AnsweredByAssistant {
		b.WriteString("The designated supervisor answered as the assistant:\n")
	} else {
		b.WriteString("The user answered:\n")
	}
	for _, q := range ix.Questions {
		if ans, ok := r.Answers[q.Question]; ok {
			fmt.Fprintf(&b, "- %s → %s\n", q.Question, ans)
		}
	}
	return b.String()
}

// RenderAnswer renders a question's owner choices with every free-text part sanitized for its transcript.
func RenderAnswer(m prompts.AskTodoAnswer, questions []string, choices []prompts.AskTodoChoice, contextText func(string) string) string {
	for _, q := range questions {
		m.Questions = append(m.Questions, contextText(q))
	}
	for _, c := range choices {
		m.Choices = append(m.Choices, prompts.AskTodoChoice{
			Question: contextText(c.Question), Choice: contextText(c.Choice), Reason: contextText(c.Reason),
		})
	}
	return prompts.RenderAskTodoAnswer(m)
}
