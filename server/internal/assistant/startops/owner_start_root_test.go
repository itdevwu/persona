//go:build !assistant_shard || assistant_models

package startops_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	OriginUser      = conversationhistory.OriginUser
	OriginLarkAgent = conversationhistory.OriginLarkAgent
	OriginTask      = conversationhistory.OriginTask
	OriginSpawned   = conversationhistory.OriginSpawned
	OriginInbox     = conversationhistory.OriginInbox
	OriginExtension = proto.OriginExtension
)

type StartParams struct {
	Origin     string
	GuestTools []string
}

type appConversationStart struct {
	Start StartParams
	Guest bool
}

func (app appConversationStart) ownerStart() bool {
	return startops.OwnerStart(app.Start.Origin, app.Guest, app.Start.GuestTools)
}

func TestOwnerStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  appConversationStart
		want bool
	}{
		{"app", appConversationStart{Start: StartParams{Origin: OriginUser}}, true},
		{"no origin", appConversationStart{}, true},
		{"Lark /agent or a mention", appConversationStart{Start: StartParams{Origin: OriginLarkAgent}}, true},
		{"guest", appConversationStart{Start: StartParams{Origin: OriginLarkAgent}, Guest: true}, false},
		{"guest tools", appConversationStart{Start: StartParams{Origin: OriginUser, GuestTools: []string{}}}, false},
		{"another extension", appConversationStart{Start: StartParams{Origin: OriginExtension}}, false},
		{"scheduled task", appConversationStart{Start: StartParams{Origin: OriginTask}}, false},
		{"relay from a conversation", appConversationStart{Start: StartParams{Origin: OriginSpawned}}, false},
		{"inbox", appConversationStart{Start: StartParams{Origin: OriginInbox}}, false},
	} {
		if got := tc.app.ownerStart(); got != tc.want {
			t.Errorf("%s: ownerStart = %v, want %v", tc.name, got, tc.want)
		}
	}
}
