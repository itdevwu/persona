package sessionexec

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DesktopCreatedError is err, a desktop app's start's, once the app has made session s.
// Once native creation has happened, a failed import or send must never make a caller retry session.start.
// Include the session in the error because the RPC transport discards a result returned alongside an error.
func DesktopCreatedError(s *proto.Session, err error, firstMessageAttempted bool) error {
	delivery := DeliveredNone
	if firstMessageAttempted {
		delivery = DeliveredUnknown
	}
	data := struct {
		Delivered string         `json:"delivered"`
		Created   bool           `json:"created"`
		SessionID string         `json:"session_id"`
		Session   *proto.Session `json:"session"`
		First     string         `json:"first_message_delivered"`
		CauseCode *string        `json:"cause_code,omitempty"`
	}{DeliveredUnknown, true, s.SessionID, s, delivery, nil}
	var cause *rpc.Error
	if errors.As(err, &cause) {
		data.CauseCode = &cause.Code
		if delivery := DeliveredOf(cause); firstMessageAttempted && delivery != "" {
			data.First = delivery
		}
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: "desktop_start_incomplete", Message: "The desktop session was created, but setup or the first message did not complete. Continue in the existing session: " + err.Error(), Data: b}
}
