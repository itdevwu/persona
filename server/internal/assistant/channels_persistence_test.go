//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestChannelNewSaveFailurePreservesThread(t *testing.T) {
	s, _, sent := threadsChannelService(t, true)
	const thread = "oc_group:omt_topic"
	s.seedThreadBinding("examplechat", thread, "server", "existing")
	s.store().(*memStore).FailPuts(errors.New("synthetic thread reset write failure"))

	ctx := context.Background()
	message := channel.Message{ID: "reset", Thread: thread}
	if handled, rest := s.channelCommand(ctx, "examplechat", message, "/new next message"); !handled || rest != "" {
		t.Fatalf("failed reset forwarded follow-up text: handled=%t rest=%q", handled, rest)
	}
	if got := boundThread(s, thread); got != "existing" {
		t.Fatalf("failed reset changed thread binding to %q", got)
	}
	if want := i18n.T(s.botLang(ctx), "http-status.unavailable"); len(*sent) != 1 || (*sent)[0]["text"] != want {
		t.Fatalf("replies = %+v, want one reply %q", *sent, want)
	}
}
