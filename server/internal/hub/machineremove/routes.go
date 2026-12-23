package machineremove

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Restart is the pending-restart summary answered after a removal. It is an alias to an unexported wire shape so
// this package introduces no exported-field record.
type Restart = restart

type restart struct {
	Required bool     `json:"required"`
	Reasons  []string `json:"reasons"`
}

// DeviceDeps binds the signed-in device routes to the hub's principal, removal and revocation adapters.
type DeviceDeps = deviceDeps

type deviceDeps struct {
	// Actor returns the request's audit actor when the principal may remove a computer.
	Actor func(*http.Request) (string, bool)
	// Remove runs the shared removal order for actor and via ("device" or "admin").
	Remove func(ctx context.Context, id, actor, via string) ([]string, error)
	// WriteRemoveError preserves the hub's machine-error code and localized extra fields.
	WriteRemoveError func(http.ResponseWriter, error)
	// PendingRestart summarizes the config entry that takes effect after a restart.
	PendingRestart func(*http.Request) Restart
	// Revoke serves POST /machines/{id}/revoke with the same revoke book and audit actor.
	Revoke func(w http.ResponseWriter, r *http.Request, actor string)
}

// RegisterRoutes mounts the signed-in full-device removal and revocation API.
func RegisterRoutes(api *http.ServeMux, deps DeviceDeps) {
	api.HandleFunc("DELETE /api/v1/machines/{id}", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := deps.Actor(r)
		if !ok {
			apierr.WriteCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_remove.forbidden"))
			return
		}
		ServeRemove(w, r, deps, actor, "device")
	})
	api.HandleFunc("POST /api/v1/machines/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := deps.Actor(r)
		if !ok {
			apierr.WriteCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_remove.forbidden"))
			return
		}
		deps.Revoke(w, r, actor)
	})
}

// ServeRemove removes the computer named by r's {id} for actor via and writes the same response as the admin and
// device entry points.
func ServeRemove(w http.ResponseWriter, r *http.Request, deps DeviceDeps, actor, via string) {
	members, err := deps.Remove(r.Context(), r.PathValue("id"), actor, via)
	if err != nil {
		deps.WriteRemoveError(w, err)
		return
	}
	response := struct {
		MemberRestart []string `json:"member_restart,omitempty"`
		OK            bool     `json:"ok"`
		Restart       Restart  `json:"restart"`
	}{MemberRestart: members, OK: true, Restart: deps.PendingRestart(r)}
	apierr.WriteJSON(w, response)
}
