package assistantwire

import "encoding/json"

const (
	// TaskCardsQuery asks GET /api/v1/tasks for the cards beside the summaries (WaitingCard, #39368). A server that does
	// not know it leaves them out, and the reader then reads those tasks' details one by one, as before.
	TaskCardsQuery = "cards"
	// TaskCardsWaiting is its one value: the cards of the page's tasks that wait on the owner (TaskSummary.WaitsOnOwner).
	TaskCardsWaiting = "waiting"
)

// WaitingCardVersion changes whenever something of the task's detail (GET /api/v1/tasks/{id}, its `task`) does, what the
// card leaves out included. A reader that shows more than the card compares it, and reads the detail only then.
type WaitingCardVersion string

// WaitingCard is what the owner's "Needs you" and "To verify" cards show of one task beside its summary. Only the owner's
// own apps are given cards, never an extension's token.
type WaitingCard struct {
	ID      TaskID             `json:"id"`
	Manager TaskManagerID      `json:"manager"`
	Version WaitingCardVersion `json:"version"`
	// Task is the detail's `task` with the long parts cut as GET /api/v1/todos?fields=list cuts them.
	Task json.RawMessage `json:"task"`
}

// WaitingCardList is a page of the task list with its cards, when the reader asked for them.
type WaitingCardList struct {
	TaskList
	Cards []WaitingCard `json:"cards,omitempty"`
}

// WaitsOnOwner says whether the task is on one of the owner's cards: it needs them, waits for them to check its result,
// or has a question open.
func (t TaskSummary) WaitsOnOwner() bool {
	return t.Phase == CoreTaskPhaseNeedsYou || t.Phase == CoreTaskPhasePendingReview || t.AskPending
}

// CardsOf is those of cards whose task is one of tasks, in their order: a page carries no other task's card.
func CardsOf(tasks []TaskSummary, cards []WaitingCard) []WaitingCard {
	type key struct {
		manager TaskManagerID
		id      TaskID
	}
	byTask := make(map[key]WaitingCard, len(cards))
	for _, card := range cards {
		byTask[key{card.Manager, card.ID}] = card
	}
	var out []WaitingCard
	for _, task := range tasks {
		if card, ok := byTask[key{task.Manager, task.ID}]; ok {
			out = append(out, card)
		}
	}
	return out
}
