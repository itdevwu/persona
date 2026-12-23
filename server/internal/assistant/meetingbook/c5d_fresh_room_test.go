package meetingbook

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/recordinghost"
)

type freshRoomFake struct {
	*c5c2ReviewFake
	origins   map[string]recordinghost.Origin
	originsOK bool
}

func (f *freshRoomFake) ConversationOrigins() (map[string]recordinghost.Origin, bool) {
	return f.origins, f.originsOK
}

func (f *freshRoomFake) LastSeq(context.Context, string, string) int { return 0 }

func TestRecordingC5dFreshRoom(t *testing.T) {
	base := &c5c2ReviewFake{machine: "m1"}
	f := &freshRoomFake{c5c2ReviewFake: base, origins: map[string]recordinghost.Origin{}, originsOK: true}
	ensured := []string{}
	backend := &c5c2Backend{ports: (&Ports{}).WithC5c2Assistant(NewC5c2Assistant(f, C5c2Deps{
		JustMeMarkE: func(string, string) (func(), error) { return func() {}, nil },
		EnsureRoom: func(_ context.Context, recording string) (SessionRef, error) {
			ensured = append(ensured, recording)
			return SessionRef{MachineID: "m1", SessionID: "room-1"}, nil
		},
	}))}
	req := StartBoundRequest{
		DomainRef: DomainRef{RecordingID: "rec-fresh"}, Mode: BoundModeRoom,
		Text: "question", ClientMessageID: "msg-room-1",
	}
	got, err := backend.StartBound(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "room-1" || len(ensured) != 1 || ensured[0] != "rec-fresh" {
		t.Fatalf("target=%+v ensured=%v", got, ensured)
	}
	if len(base.sentParams) != 1 {
		t.Fatalf("room message sends=%d, want 1", len(base.sentParams))
	}

	// Once the origin binding exists, a retry must reuse it and never create a second room.
	f.origins["room-1"] = recordinghost.Origin{Machine: "m1", Origin: c5c2OriginMeeting, Ref: "rec-fresh"}
	retry := req
	retry.ClientMessageID = "msg-room-2"
	if _, err := backend.StartBound(context.Background(), retry); err != nil {
		t.Fatal(err)
	}
	if len(ensured) != 1 || len(base.sentParams) != 2 {
		t.Fatalf("existing room retry: ensured=%v sends=%d", ensured, len(base.sentParams))
	}

	// An unreadable origin book is unknown, not confirmation that no room exists.
	f.originsOK = false
	if _, err := backend.StartBound(context.Background(), req); !errors.Is(err, ErrHostPortUnavailable) || len(ensured) != 1 {
		t.Fatalf("unreadable origins: err=%v ensured=%v", err, ensured)
	}
}
