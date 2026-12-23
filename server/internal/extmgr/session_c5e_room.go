package extmgr

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
)

// Wave C5e read-only room data. These routes are not Hub API routes: the recording extension reaches them over its
// per-run session UDS. In addition to the recording-only grant, they require the grant's process generation to equal
// the Manager's current candidate generation, so a late request from an exited process cannot read as the new run.

const c5eRoomArgsMost = 64 << 10

const (
	c5eRoomEarlierPath   = "/session/recording/room/earlier"
	c5eRoomArtifactsPath = "/session/recording/room/artifacts"
	c5eRoomReadDocPath   = "/session/recording/room/read-doc"
)

type c5eRoomToolBackend interface {
	EarlierRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error)
	ArtifactsRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error)
	ReadDocRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error)
}

func (b *sessionBridge) registerC5eRoomRoutes(mux *http.ServeMux) {
	for path, op := range map[string]string{
		c5eRoomEarlierPath:   "earlier",
		c5eRoomArtifactsPath: "artifacts",
		c5eRoomReadDocPath:   "read_doc",
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { b.handleC5eRoomTool(w, r, op) })
	}
}

func (b *sessionBridge) authorizeC5eRoom(w http.ResponseWriter, r *http.Request) (*bridgeGrant, bool) {
	g, ok := b.authorizeC5c2(w, r)
	if !ok {
		return nil, false
	}
	b.c5c2Mu.RLock()
	current := b.c5c2ProcessGeneration
	b.c5c2Mu.RUnlock()
	if current == nil || g.runGeneration == 0 {
		writeDomainBridgeError(w, http.StatusForbidden, "generation_unavailable", "the recording run generation is not bound")
		return nil, false
	}
	generation := current()
	if generation == 0 || generation != g.runGeneration {
		writeDomainBridgeError(w, http.StatusForbidden, "generation_mismatch", "the recording run generation is not current")
		return nil, false
	}
	return g, true
}

func (b *sessionBridge) handleC5eRoomTool(w http.ResponseWriter, r *http.Request, op string) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorizeC5eRoom(w, r); !ok {
		return
	}
	var req meetingbook.RoomToolDataRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	if !validC5c2Domain(meetingbook.DomainRef{RecordingID: req.RecordingID}) || len(req.Args) > c5eRoomArgsMost {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "recording_id is required and bounded; args are too large")
		return
	}
	backend, ok := b.c5c2Backend().(c5eRoomToolBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	var (
		out meetingbook.RoomToolDataResult
		err error
	)
	switch op {
	case "earlier":
		out, err = backend.EarlierRoomTool(r.Context(), req)
	case "artifacts":
		out, err = backend.ArtifactsRoomTool(r.Context(), req)
	case "read_doc":
		out, err = backend.ReadDocRoomTool(r.Context(), req)
	default:
		writeDomainBridgeError(w, http.StatusNotFound, "unknown_method", "unknown room read")
		return
	}
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}
