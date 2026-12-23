// Package push serves the hub's push-state and browser Web Push HTTP API. The root keeps the APNs/relay routing
// computation, subscription store and delivery queues behind the narrow function fields in Deps and WebDeps; this
// package owns registration, request validation, wire shapes and error mapping.
//
//persona:layer library
package push

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
)

// Route is one device's push way, as the devices API, Settings › Devices and `hub doctor` show it. It is an alias to
// an unexported wire shape so this package adds no exported-field record.
type Route = route

type route struct {
	Route    string     `json:"route"`
	Reason   string     `json:"reason,omitempty"`
	Detail   string     `json:"detail,omitempty"`
	FailedAt *time.Time `json:"failed_at,omitempty"`
}

// Device is one device in GET /api/v1/devices/push.
type Device = device

type device struct {
	DeviceID  string    `json:"device_id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	UpdatedAt time.Time `json:"updated_at"`
	Push      Route     `json:"push"`
}

// DeviceDeps binds the device push listing to the root's Pusher.
type DeviceDeps = deviceDeps

type deviceDeps struct {
	// Direct reports whether the hub has its own APNs key.
	Direct func() bool
	// Devices lists every registered device that may be shown, newest first.
	Devices func() []Device
	// Web lists every subscribed browser, renewed last first.
	Web func() []Listed
}

type devicesResponse struct {
	// Field order matches the former map body's JSON key order: devices, direct, web.
	Devices []Device `json:"devices"`
	Direct  bool     `json:"direct"`
	Web     []Listed `json:"web"`
}

// RegisterRoutes mounts GET /api/v1/devices/push.
func RegisterRoutes(api *http.ServeMux, deps DeviceDeps) {
	api.HandleFunc("GET /api/v1/devices/push", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, devicesResponse{Direct: deps.Direct(), Devices: deps.Devices(), Web: deps.Web()})
	})
}
