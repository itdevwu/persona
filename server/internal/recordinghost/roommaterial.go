package recordinghost

import (
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// RoomMaterialReader is the narrow read-only recording data the candidate room tools need while the legacy Layer is
// not the writer. Implementations must not create, update or delete recording state. *writers.Writers satisfies it;
// the composition root supplies a factory without letting the Assistant core import the recording module.
type RoomMaterialReader interface {
	EarlierMaterial(rawID, query string) ([]recordingwire.EarlierMeeting, error)
	Artifacts(rawID string) ([]recordingwire.Artifact, int64, error)
	MeetingRead(rawID string) (recordingwire.Meeting, recordingwire.Recording, error)
}
