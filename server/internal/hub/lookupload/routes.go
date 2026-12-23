package lookupload

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// MaxBody is the JSON request limit: 24 MB of images in base64 (32 MB) plus JSON overhead.
const MaxBody = 34 << 20

// Crop is the JSON crop rectangle on POST and PATCH /api/v1/looks/uploads. It is an alias to an unexported wire
// shape so the library introduces no exported-field record.
type Crop = crop

type crop struct {
	X    int `json:"x"`
	Y    int `json:"y"`
	Side int `json:"side"`
}

// StateInputDTO is one state entry in a POST or PATCH body.
type StateInputDTO = stateInputDTO

type stateInputDTO struct {
	Image *string `json:"image,omitempty"`
	Crop  *Crop   `json:"crop,omitempty"`
	Mark  *bool   `json:"mark,omitempty"`
	Auto  *bool   `json:"auto,omitempty"`
}

// UploadRequest is POST /api/v1/looks/uploads's body.
type UploadRequest = uploadRequest

type uploadRequest struct {
	Name     string                   `json:"name"`
	Subtitle string                   `json:"subtitle"`
	Image    string                   `json:"image"`
	Crop     *Crop                    `json:"crop,omitempty"`
	States   map[string]StateInputDTO `json:"states,omitempty"`
	Color    string                   `json:"color,omitempty"`
	Choose   bool                     `json:"choose"`
}

// PatchRequest is PATCH /api/v1/looks/uploads/{id}'s body.
type PatchRequest = patchRequest

type patchRequest struct {
	Name     *string                  `json:"name,omitempty"`
	Subtitle *string                  `json:"subtitle,omitempty"`
	Image    *string                  `json:"image,omitempty"`
	Crop     *Crop                    `json:"crop,omitempty"`
	States   map[string]StateInputDTO `json:"states,omitempty"`
	Color    *string                  `json:"color,omitempty"`
}

// Deps binds the routes to the root's package storage and look list. Look and current values stay opaque here: the
// root boxes its lookView/lookCurrent so their existing MarshalJSON methods apply the legacy look-id mapping.
type Deps = deps

type deps struct {
	Upload func(ctx context.Context, body UploadRequest) (look any, current any, chose bool, err error)
	Patch  func(ctx context.Context, id string, body PatchRequest) (look any, err error)
	Delete func(ctx context.Context, id string) (current any, err error)
}

// lookResponse is POST and PATCH's body. Current is present only when POST chose the new look; field order matches
// the former map encoder ("current" before "look").
type lookResponse struct {
	Current any `json:"current,omitempty"`
	Look    any `json:"look"`
}

// RegisterRoutes mounts the uploaded-look API on the app API mux.
func RegisterRoutes(api *http.ServeMux, deps Deps) {
	api.HandleFunc("POST /api/v1/looks/uploads", func(w http.ResponseWriter, r *http.Request) {
		var body UploadRequest
		if !decodeBody(w, r, &body) {
			return
		}
		view, cur, chose, err := deps.Upload(r.Context(), body)
		if err != nil {
			WriteError(w, err)
			return
		}
		if !chose {
			cur = nil
		}
		apierr.WriteJSON(w, lookResponse{Look: view, Current: cur})
	})
	api.HandleFunc("PATCH /api/v1/looks/uploads/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body PatchRequest
		if !decodeBody(w, r, &body) {
			return
		}
		view, err := deps.Patch(r.Context(), r.PathValue("id"), body)
		if err != nil {
			WriteError(w, err)
			return
		}
		apierr.WriteJSON(w, lookResponse{Look: view})
	})
	api.HandleFunc("DELETE /api/v1/looks/uploads/{id}", func(w http.ResponseWriter, r *http.Request) {
		cur, err := deps.Delete(r.Context(), r.PathValue("id"))
		if err != nil {
			WriteError(w, err)
			return
		}
		apierr.WriteJSON(w, struct {
			Current any `json:"current"`
		}{Current: cur})
	})
}

func decodeBody(w http.ResponseWriter, r *http.Request, body any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody)).Decode(body)
	if err == nil {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		WriteError(w, NewRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": MaxTotalImageMB}))
		return false
	}
	apierr.Write(w, http.StatusBadRequest, err)
	return false
}

// WriteError maps a lookupload refusal to its status and stable code; anything else is a 500.
func WriteError(w http.ResponseWriter, err error) {
	if refusal := AsRefusal(err); refusal != nil {
		apierr.WriteCode(w, refusal.Status(), refusal.Code(), refusal.Err())
		return
	}
	apierr.Write(w, http.StatusInternalServerError, err)
}
