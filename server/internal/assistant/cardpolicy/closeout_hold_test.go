package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCloseoutOwnerCardSuppressed(t *testing.T) {
	userCloseout := &proto.Closeout{Status: proto.CloseoutNotDone, Unblock: "user", Waiting: "wait for the owner"}
	authCloseout := &proto.Closeout{Status: proto.CloseoutNotDone, Unblock: "user", Waiting: "sign in"}
	link := &proto.WorkLink{URL: "https://example.com/auth"}
	cases := []struct {
		name         string
		co           *proto.Closeout
		link         *proto.WorkLink
		supervised   bool
		background   bool
		wantSuppress bool
	}{
		{name: "supervised open task", co: userCloseout, supervised: true, wantSuppress: true},
		{name: "running background task", co: userCloseout, background: true, wantSuppress: true},
		{name: "supervised and background", co: userCloseout, supervised: true, background: true, wantSuppress: true},
		{name: "bare terminal session cards", co: userCloseout, wantSuppress: false},
		{name: "authorization link keeps its card", co: authCloseout, link: link, supervised: true, background: true, wantSuppress: false},
		{name: "link on bare session keeps its card", co: authCloseout, link: link, wantSuppress: false},
		{name: "non-user closeout", co: &proto.Closeout{Unblock: "agent"}, supervised: true, background: true, wantSuppress: false},
		{name: "no closeout", co: nil, supervised: true, background: true, wantSuppress: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CloseoutOwnerCardSuppressed(tc.co, tc.link, tc.supervised, tc.background); got != tc.wantSuppress {
				t.Fatalf("CloseoutOwnerCardSuppressed = %v, want %v", got, tc.wantSuppress)
			}
		})
	}
}
