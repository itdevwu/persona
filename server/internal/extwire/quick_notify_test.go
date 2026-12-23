package extwire

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func quickNotifyRequest() NotifyRequest {
	return NotifyRequest{
		Title: "Water reminder", OccurrenceKey: "notify-occurrence-1",
		Actions: []wire.NotifyAction{{
			ID: "drink", Title: "Drink",
			Quick: &wire.NotifyQuickAction{Shortcut: "reminder_drink", OccurrenceRef: "occurrence-ref-0001"},
		}},
	}
}

func TestNotifyQuickActionValidation(t *testing.T) {
	valid := quickNotifyRequest()
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid quick notification: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*NotifyRequest)
	}{
		{"legacy text prompt", func(r *NotifyRequest) { r.Actions[0].Input = &wire.NotifyActionInput{} }},
		{"traditional action mixed in", func(r *NotifyRequest) {
			r.Actions = append(r.Actions, wire.NotifyAction{ID: "later", Title: "Later"})
		}},
		{"legacy page", func(r *NotifyRequest) { r.UI = "home" }},
		{"legacy action state", func(r *NotifyRequest) { r.State = "action=drink" }},
		{"destination", func(r *NotifyRequest) { r.Destination = &wire.NotifyDestination{Review: "2026-W52"} }},
		{"missing occurrence key", func(r *NotifyRequest) { r.OccurrenceKey = "" }},
		{"bad shortcut id", func(r *NotifyRequest) { r.Actions[0].Quick.Shortcut = "Not An ID" }},
		{"bad occurrence", func(r *NotifyRequest) { r.Actions[0].Quick.OccurrenceRef = "x" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := quickNotifyRequest()
			tc.mutate(&r)
			if err := r.Validate(); err == nil {
				t.Fatal("invalid quick notification accepted")
			}
		})
	}
}

func TestTraditionalNotificationWithoutQuickActionsIsUnchanged(t *testing.T) {
	r := NotifyRequest{Title: "Review", UI: "home", State: "x=1",
		Actions: []wire.NotifyAction{{ID: "open", Title: "Open"}}}
	if err := r.Validate(); err != nil {
		t.Fatalf("traditional notification rejected: %v", err)
	}
}
