package hub

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/webpush"
)

// This file is the root's narrow adapter between the direct-mounted hub/push Web Push routes and the subscription
// store, VAPID key and delivery queue that stay with the hub's pusher. Registration and wire validation live there.

// webPushListed is one browser in GET /api/v1/devices/push, decoded by `hub doctor`.
type webPushListed = push.Listed

// webPushStatusOf is device's subscription now.
func (h *Hub) webPushStatusOf(device string) push.Status {
	w := h.push.webPusher()
	s, ok := w.get(device)
	if !ok {
		return push.Status{}
	}
	host := ""
	if u, err := url.Parse(s.Endpoint); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	created, updated := s.CreatedAt, s.UpdatedAt
	return push.Status{Subscribed: true, Service: webpush.Service(host), Host: host, Browser: s.Browser,
		Current: s.Key != "" && s.Key == w.currentKey(), Endpoint: s.Endpoint, CreatedAt: &created, UpdatedAt: &updated,
		Delivery: w.delivery(device)}
}

// webPushList is every subscribed browser, renewed last first.
func (h *Hub) webPushList() []push.Listed {
	out := []push.Listed{}
	w := h.push.webPusher()
	for _, s := range w.list() {
		st := h.webPushStatusOf(s.Device)
		out = append(out, push.Listed{Device: s.Device, Browser: s.Browser, Service: st.Service, Current: st.Current, UpdatedAt: s.UpdatedAt, Delivery: st.Delivery})
	}
	slices.SortFunc(out, func(a, b push.Listed) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

// webPushCredential is the credential a request subscribes as: its device token, none for the hub's own token or a
// pairing token about to be traded for one.
func webPushCredential(r *http.Request) string {
	id := principalOf(r.Context()).ID
	if strings.HasPrefix(id, "pair_") {
		return ""
	}
	return id
}

func (h *Hub) webPushDeps() push.WebDeps {
	return push.WebDeps{
		Logf:       h.logf,
		Available:  func() bool { return h.push.webPusher() != nil },
		Credential: webPushCredential,
		UserLang:   h.userLang,
		Status:     h.webPushStatusOf,
		Get: func(device string) (push.Subscription, bool) {
			return h.push.webPusher().get(device)
		},
		Key: func(ctx context.Context) (string, error) {
			key, err := h.push.webPusher().key(ctx)
			return key.Public, err
		},
		CheckEndpoint: func(endpoint string) (string, error) {
			return h.push.webPusher().check(endpoint)
		},
		Subscribe: func(s push.Subscription) error {
			return h.push.webPusher().subscribe(s)
		},
		Unsubscribe: func(device, credential, endpoint string) (bool, error) {
			return h.push.webPusher().unsubscribe(device, credential, endpoint)
		},
		Push: func(ctx context.Context, s push.Subscription, plaintext []byte, m webpush.Message) (int, error) {
			return h.push.webPusher().push(ctx, s, plaintext, m)
		},
		TestTimeout: func() time.Duration {
			w := h.push.webPusher()
			return webPushTimeout*time.Duration(len(w.retryWaits)+1) + 5*time.Second
		},
		IsCredentialRevoked: func(err error) bool { return errors.Is(err, errCredentialRevoked) },
		IsOwned:             func(err error) bool { return errors.Is(err, errWebPushOwned) },
	}
}
