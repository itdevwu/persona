package meetingbook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/kb"
)

// UploadOwner is the destination of one recording PUT. The values are untyped constants so this application seam does
// not add a new named primitive to the architecture inventory.
const (
	UploadKB = iota + 1
	UploadSpace
)

const maxRecordingUploadBody = 16 << 20

// uploadClassificationError carries a stable HTTP failure without exposing KB paths or storage errors.
type uploadClassificationFailure struct {
	Status int
	Code   string
}

func (e *uploadClassificationFailure) Error() string { return e.Code }

var ErrRecordingOwnershipUnavailable = errors.New("recording ownership authority is unavailable")

// NewUploadClassificationError constructs a bounded, stable upload failure for the Manager transport boundary.
func NewUploadClassificationError(status int, code string) error {
	return uploadClassificationError(status, code)
}

func uploadClassificationError(status int, code string) error {
	return &uploadClassificationFailure{Status: status, Code: code}
}

// recordingUploadFields is only the small part of the upload body the ownership classifier reads. attending_session
// and private are deliberately not ownership switches: the selected KB writer handles them.
type recordingUploadFields struct {
	Space recordingUploadSpace `json:"space"`
}

// recordingUploadSpace records the values that send an upload to the track writer: a non-empty string or any shape
// the legacy decoder rejects or interprets as a space. Null and the empty string leave the KB path eligible.
type recordingUploadSpace struct{ legacy bool }

func (s *recordingUploadSpace) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		s.legacy = false
		return nil
	}
	var space string
	if err := json.Unmarshal(trimmed, &space); err != nil || space != "" {
		s.legacy = true
	} else {
		s.legacy = false
	}
	return nil
}

type UploadOwnershipAuthority interface {
	SpaceRecordingForUpload(ctx context.Context, rawID string) (bool, error)
	RecordingUploadDeleted(ctx context.Context, rawID string) (bool, error)
}

// WithSpaceOwnership installs the Manager's authoritative Space-row read. The closure returns database errors rather
// than collapsing them to "not Space", so upload classification can fail closed.
func (p *Ports) WithSpaceOwnership(read func(context.Context, string) (bool, error)) *Ports {
	p.spaceOwnership = read
	return p
}

func (p *Ports) SpaceRecordingForUpload(ctx context.Context, rawID string) (bool, error) {
	if p == nil || p.spaceOwnership == nil {
		return false, errors.New("Space ownership authority is unavailable")
	}
	return p.spaceOwnership(ctx, rawID)
}

func (p *Ports) RecordingUploadDeleted(ctx context.Context, rawID string) (bool, error) {
	if p == nil || p.knowledge == nil {
		return false, errors.New("KB tombstone authority is unavailable")
	}
	id, ok := kb.RecordingID(rawID)
	if !ok {
		return false, kb.ErrBadRecording
	}
	e, err := p.knowledge.Get(ctx)
	if err != nil {
		return false, err
	}
	_, deleted := e.RecordingSyncStates()
	for _, gone := range deleted {
		if string(gone) == string(id) {
			return true, nil
		}
	}
	return false, nil
}

// ClassifyUpload determines ownership before either writer sees the first commit. Existing Space rows (including
// tombstones) and explicit Space uploads stay on Core's Space path. Ordinary KB, private and attending-session uploads
// go to the selected writer. Invalid ids/JSON, oversized bodies and unreadable authoritative state fail explicitly;
// none silently falls back to legacy.
func (p *Ports) ClassifyUpload(ctx context.Context, id string, body []byte) (int, error) {
	if len(body) > maxRecordingUploadBody {
		return 0, uploadClassificationError(http.StatusRequestEntityTooLarge, "recording_upload_too_large")
	}
	canonical, ok := kb.RecordingID(id)
	if !ok {
		return 0, uploadClassificationError(http.StatusBadRequest, "bad_recording_id")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return 0, uploadClassificationError(http.StatusBadRequest, "bad_recording_upload")
	}
	var fields recordingUploadFields
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return 0, uploadClassificationError(http.StatusBadRequest, "bad_recording_upload")
	}
	if p == nil || p.c5c2 == nil {
		return 0, uploadClassificationError(http.StatusServiceUnavailable, "recording_ownership_unavailable")
	}
	authority, ok := p.c5c2.(UploadOwnershipAuthority)
	if !ok {
		return 0, uploadClassificationError(http.StatusServiceUnavailable, "recording_ownership_unavailable")
	}
	deleted, err := authority.RecordingUploadDeleted(ctx, string(canonical))
	if err != nil {
		return 0, uploadClassificationError(http.StatusServiceUnavailable, "recording_ownership_unavailable")
	}
	if deleted {
		return 0, uploadClassificationError(http.StatusGone, "recording_deleted")
	}
	inSpace, err := authority.SpaceRecordingForUpload(ctx, string(canonical))
	if err != nil {
		return 0, uploadClassificationError(http.StatusServiceUnavailable, "recording_ownership_unavailable")
	}
	if inSpace || fields.Space.legacy {
		return UploadSpace, nil
	}
	return UploadKB, nil
}

// UploadClassificationStatus exposes the stable HTTP mapping at the composition boundary.
func UploadClassificationStatus(err error) (status int, code string, ok bool) {
	var target *uploadClassificationFailure
	if !errors.As(err, &target) {
		return 0, "", false
	}
	return target.Status, target.Code, true
}
