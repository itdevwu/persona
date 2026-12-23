package pushburst_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

func TestNotifyPayloadCarriesRestrictedQuickActionReference(t *testing.T) {
	payload := pushburst.NotifyPayload(extwire.NotifyRequest{
		Title: "Water",
		Actions: []wire.NotifyAction{{
			ID: "drink", Title: "Drink",
			Quick: &wire.NotifyQuickAction{Shortcut: "reminder_drink", OccurrenceRef: "occurrence-ref-0001"},
		}},
	}, "", "health")
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		ExtensionNotification wire.ExtensionNotification `json:"extension_notification"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	actions := decoded.ExtensionNotification.Actions
	if len(actions) != 1 || actions[0].Quick == nil || actions[0].Quick.Shortcut != "reminder_drink" ||
		actions[0].Quick.OccurrenceRef != "occurrence-ref-0001" {
		t.Fatalf("quick action lost from push payload: %+v", actions)
	}
	if decoded.ExtensionNotification.UI != "" || decoded.ExtensionNotification.State != "" {
		t.Fatalf("quick payload must not name a legacy ui.action target: %+v", decoded.ExtensionNotification)
	}
}
