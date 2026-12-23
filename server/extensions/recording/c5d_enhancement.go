package recordingext

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// serveC5dEnhancement is the authenticated private Manager-to-candidate enhancement transport. It is not part of the
// public manifest and never receives caller-supplied paths or storage coordinates.
func (a *runtimeApp) serveC5dEnhancement(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	release, err := a.gate.admit()
	if err != nil {
		writeGatewayError(w, http.StatusServiceUnavailable, "recording_draining", "recording extension is draining")
		return
	}
	defer release()
	id := r.URL.Query().Get("id")
	if id == "" || len(id) > 128 {
		writeGatewayError(w, http.StatusBadRequest, "invalid_request", "a bounded recording id is required")
		return
	}
	switch r.URL.Query().Get("op") {
	case "speakers":
		var req docwriter.SpeakerTurnsImportRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request", "invalid speaker import")
			return
		}
		writer, ok := a.docs.(interface {
			ImportSpeakerTurns(context.Context, string, docwriter.SpeakerTurnsImportRequest) (bool, error)
		})
		if !ok {
			writeGatewayError(w, http.StatusServiceUnavailable, "recording_unavailable", "speaker import is unavailable")
			return
		}
		changed, err := writer.ImportSpeakerTurns(r.Context(), id, req)
		if err != nil {
			writeGatewayError(w, http.StatusUnprocessableEntity, "recording_enhancement_failed", "speaker import failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"changed": changed})
	case "regenerate":
		var req struct {
			Silent bool `json:"silent"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request", "invalid regeneration request")
			return
		}
		if err := a.summaries.ArmRegeneration(r.Context(), id, req.Silent); err != nil {
			writeGatewayError(w, http.StatusUnprocessableEntity, "recording_enhancement_failed", "regeneration could not be armed")
			return
		}
		a.background.wakeUp()
		writeJSON(w, http.StatusOK, map[string]any{"armed": true})
	default:
		writeGatewayError(w, http.StatusNotFound, "unknown_method", "unknown enhancement operation")
	}
}
