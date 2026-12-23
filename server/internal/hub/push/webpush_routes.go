package push

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/webpush"
)

const (
	// webPushDeviceMax bounds a browser's device id (web lib/notify.ts deviceId: "web-" and a UUID).
	webPushDeviceMax = 128
	// testTTL: a test push that cannot be delivered within this long is no test any more.
	testTTL = 5 * time.Minute
	// browserMax bounds the browser's name a page gives ("Chrome on macOS").
	browserMax = 64
	// webPushErrorMax bounds what a push service's answer is kept as.
	webPushErrorMax = 200
	// urgentCallRingFeature is what a browser declares when it rings for urgent calls.
	urgentCallRingFeature = "urgent_call_ring"
)

// Subscription is one browser's subscription, as persisted and answered by the hub. It is an alias to an unexported
// wire shape so this package adds no exported-field record.
type Subscription = subscription

type subscription struct {
	Device     string    `json:"device"`
	Credential string    `json:"credential,omitempty"`
	Endpoint   string    `json:"endpoint"`
	P256DH     string    `json:"p256dh"`
	Auth       string    `json:"auth"`
	Key        string    `json:"key"`
	Locale     string    `json:"locale,omitempty"`
	Features   []string  `json:"features,omitempty"`
	Browser    string    `json:"browser,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Delivery is how the last push to a browser went; in memory, as a phone's push failure is.
type Delivery = delivery

type delivery struct {
	OKAt     *time.Time `json:"last_ok_at,omitempty"`
	FailedAt *time.Time `json:"failed_at,omitempty"`
	Status   int        `json:"status,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// Status is a browser's subscription as GET / PUT /api/v1/push/web/{device} answer it.
type Status = status

type status struct {
	Subscribed bool `json:"subscribed"`
	// Service is the push service it goes through ("FCM", "Mozilla", "Apple", "Windows"); Host its host.
	Service string `json:"service,omitempty"`
	Host    string `json:"host,omitempty"`
	Browser string `json:"browser,omitempty"`
	// Current: made with the hub's key now; false, the page subscribes again.
	Current   bool       `json:"current,omitempty"`
	Endpoint  string     `json:"endpoint,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	Delivery
}

// Listed is one browser in GET /api/v1/devices/push (`hub doctor`).
type Listed = listed

type listed struct {
	Device    string    `json:"device_id"`
	Browser   string    `json:"browser,omitempty"`
	Service   string    `json:"service,omitempty"`
	Current   bool      `json:"current"`
	UpdatedAt time.Time `json:"updated_at"`
	Delivery
}

// WebDeps binds the browser routes to the root's Web Push store, VAPID key and delivery queue.
type WebDeps = webDeps

type webDeps struct {
	Logf func(format string, args ...any)
	// Available reports whether the hub has a Web Push subsystem.
	Available func() bool
	// Credential is the credential a request subscribes as ("" for the hub's own or a pairing token).
	Credential func(*http.Request) string
	// UserLang is the language of the signed-in user, used when the subscription has no valid locale.
	UserLang func() i18n.Lang
	// Status is the current subscription view for one device.
	Status func(device string) Status
	// Get finds one subscription.
	Get func(device string) (Subscription, bool)
	// Key returns the VAPID public key, making the key pair on first use.
	Key func(ctx context.Context) (string, error)
	// CheckEndpoint vets a push-service endpoint and returns its service host.
	CheckEndpoint func(endpoint string) (string, error)
	// Subscribe stores a subscription, enforcing ownership and the browser cap.
	Subscribe func(s Subscription) error
	// Unsubscribe drops one subscription for the credential or endpoint that proves ownership.
	Unsubscribe func(device, credential, endpoint string) (bool, error)
	// Push posts a test message through the browser's delivery queue semantics.
	Push func(ctx context.Context, s Subscription, plaintext []byte, m webpush.Message) (int, error)
	// TestTimeout bounds one test push, including the queue's retries.
	TestTimeout func() time.Duration
	// IsCredentialRevoked recognizes the root's revoked-credential refusal.
	IsCredentialRevoked func(error) bool
	// IsOwned recognizes the root's "another credential owns this subscription" refusal.
	IsOwned func(error) bool
}

// RegisterWebPushRoutes mounts a browser's Web Push API (#7459, docs/protocol/protocol.md "Web Push").
func RegisterWebPushRoutes(api *http.ServeMux, deps WebDeps) {
	// The VAPID public key a page subscribes with (PushManager.subscribe's applicationServerKey); made the first time.
	api.HandleFunc("GET /api/v1/push/web", func(w http.ResponseWriter, r *http.Request) {
		key, err := deps.Key(r.Context())
		if err != nil {
			deps.Logf("web push: key: %v", err)
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, struct {
			Key string `json:"key"`
		}{Key: key})
	})
	api.HandleFunc("GET /api/v1/push/web/{device}", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, deps.Status(r.PathValue("device")))
	})
	api.HandleFunc("PUT /api/v1/push/web/{device}", func(w http.ResponseWriter, r *http.Request) {
		device := r.PathValue("device")
		if !validDevice(device) {
			writeErrCode(w, http.StatusBadRequest, "bad_device", i18n.Err("hub-webpush.err_device"))
			return
		}
		var body webPushBody
		if err := decodeJSONBody(w, r, &body, 8<<10); err != nil {
			writeBodyErr(w, err)
			return
		}
		if !deps.Available() {
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		s := Subscription{Device: device, Credential: deps.Credential(r), Endpoint: strings.TrimSpace(body.Endpoint),
			P256DH: body.Keys.P256DH, Auth: body.Keys.Auth, Key: body.Key, Locale: string(i18n.Resolve(body.Locale)),
			Features: features(body.Features), Browser: textfmt.Clip(strings.Join(strings.Fields(body.Browser), " "), browserMax)}
		if host, err := deps.CheckEndpoint(s.Endpoint); err != nil {
			if errors.Is(err, webpush.ErrUnknownService) {
				writeErrCode(w, http.StatusBadRequest, "unknown_push_service", i18n.Err("hub-webpush.err_service", i18n.Args{"host": hostOf(s.Endpoint, host)}))
				return
			}
			writeErrCode(w, http.StatusBadRequest, "bad_endpoint", i18n.Err("hub-webpush.err_endpoint"))
			return
		}
		if err := (webpush.Subscription{Endpoint: s.Endpoint, P256DH: s.P256DH, Auth: s.Auth}).CheckKeys(); err != nil {
			writeErrCode(w, http.StatusBadRequest, "bad_keys", i18n.Err("hub-webpush.err_keys"))
			return
		}
		key, err := deps.Key(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if s.Key != key {
			// made with a key the hub no longer has (or never had): the page subscribes again with this one
			writeErrorBody(w, http.StatusConflict, mergeBody(localizedErrorBody(w, http.StatusConflict, "key_changed", i18n.Err("hub-webpush.err_key_changed")), map[string]any{"key": key}))
			return
		}
		switch err := deps.Subscribe(s); {
		case deps.IsCredentialRevoked(err):
			writeErr(w, http.StatusUnauthorized, err)
			return
		case deps.IsOwned(err):
			writeErrCode(w, http.StatusForbidden, "owned", i18n.Err("hub-webpush.err_owned"))
			return
		case err != nil:
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, deps.Status(device))
	})
	api.HandleFunc("DELETE /api/v1/push/web/{device}", func(w http.ResponseWriter, r *http.Request) {
		if !deps.Available() {
			apierr.WriteJSON(w, struct {
				OK      bool `json:"ok"`
				Removed bool `json:"removed"`
			}{OK: true, Removed: false})
			return
		}
		// the endpoint, when the page has it, proves the subscription is this browser's (signed in again since)
		ok, err := deps.Unsubscribe(r.PathValue("device"), deps.Credential(r), r.URL.Query().Get("endpoint"))
		switch {
		case deps.IsOwned(err):
			writeErrCode(w, http.StatusForbidden, "owned", i18n.Err("hub-webpush.err_owned"))
		case err != nil:
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		default:
			apierr.WriteJSON(w, struct {
				OK      bool `json:"ok"`
				Removed bool `json:"removed"`
			}{OK: true, Removed: ok})
		}
	})
	// A test push now, whether a page is open or not: what the push service answered is what the page shows.
	api.HandleFunc("POST /api/v1/push/web/{device}/test", func(w http.ResponseWriter, r *http.Request) {
		s, ok := deps.Get(r.PathValue("device"))
		if !ok {
			writeErrCode(w, http.StatusNotFound, "not_subscribed", i18n.Err("hub-webpush.err_none"))
			return
		}
		if s.Credential != "" && s.Credential != deps.Credential(r) {
			writeErrCode(w, http.StatusForbidden, "owned", i18n.Err("hub-webpush.err_owned"))
			return
		}
		l := lang(s, deps.UserLang)
		plain, _ := pushburst.FitWebMessage(map[string]any{"v": 1, "kind": "test", "title": i18n.T(l, "hub-webpush.test_title"), "body": i18n.T(l, "hub-webpush.test_body")})
		ctx, cancel := context.WithTimeout(r.Context(), deps.TestTimeout())
		defer cancel()
		status, err := deps.Push(ctx, s, plain, webpush.Message{TTL: testTTL, Urgency: webpush.UrgencyHigh, Topic: webpush.TopicFor("webpush-test")})
		if err != nil {
			body := localizedErrorBody(w, http.StatusBadGateway, "push_failed", i18n.Err("hub-webpush.err_push", i18n.Args{"error": clipError(err.Error())}))
			writeErrorBody(w, http.StatusBadGateway, mergeBody(body, map[string]any{"push_status": status, "gone": webpush.Gone(status)}))
			return
		}
		apierr.WriteJSON(w, struct {
			OK         bool `json:"ok"`
			PushStatus int  `json:"push_status"`
		}{OK: true, PushStatus: status})
	})
}

// webPushBody is what a page PUTs: its PushSubscription.toJSON(), the VAPID key it subscribed with, and what its
// pushes are written in and may carry.
type webPushBody struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Key      string   `json:"key"`
	Locale   string   `json:"locale"`
	Features []string `json:"features"`
	Browser  string   `json:"browser"`
}

// validDevice: a device id a page makes, printable and bounded.
func validDevice(id string) bool {
	if id == "" || len(id) > webPushDeviceMax {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) })
}

// features keeps the capabilities a push may require from what a page says.
func features(in []string) []string {
	var out []string
	for _, f := range in {
		if (f == "elicitation" || f == urgentCallRingFeature) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// lang is the language s's pushes are written in: the one it subscribed in, else the user's.
func lang(s Subscription, user func() i18n.Lang) i18n.Lang {
	if l := i18n.Lang(s.Locale); i18n.Valid(l) {
		return l
	}
	return user()
}

// hostOf is an endpoint's host for a message ("" stays the checked one).
func hostOf(endpoint, checked string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return cmp.Or(checked, endpoint)
}

// clipError keeps a push service's answer to one line of webPushErrorMax bytes.
func clipError(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= webPushErrorMax {
		return s
	}
	cut := webPushErrorMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func writeErr(w http.ResponseWriter, status int, err error) { apierr.Write(w, status, err) }

func writeErrCode(w http.ResponseWriter, status int, code string, err error) {
	apierr.WriteCode(w, status, code, err)
}

func writeErrorBody(w http.ResponseWriter, status int, body map[string]any) {
	apierr.WriteBody(w, status, body)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

// writeBodyErr mirrors the hub root: an over-limit body gets the TooLarge code; any other decode error is a plain
// 400 carrying the decode error.
func writeBodyErr(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeErrCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	writeErr(w, http.StatusBadRequest, err)
}

// localizedErrorBody is an error body in the request's language (apierr.WriteCode's), for one that carries more fields.
func localizedErrorBody(w http.ResponseWriter, status int, code string, err error) map[string]any {
	return apierr.LocalizedBody(status, code, err, i18n.OfWriter(w))
}

// mergeBody adds extra's fields to an error body.
func mergeBody(body, extra map[string]any) map[string]any {
	for k, v := range extra {
		body[k] = v
	}
	return body
}
