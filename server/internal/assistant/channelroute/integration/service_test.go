//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func newChannelService(t *testing.T, hub *channelHub) *assistant.Service {
	t.Helper()
	return newChannelServiceWithStore(t, hub, &platformtest.MemStore{})
}

func newChannelServiceWithStore(t *testing.T, hub *channelHub, store *platformtest.MemStore) *assistant.Service {
	t.Helper()
	hub.mu.Lock()
	hub.store = store
	hub.mu.Unlock()
	service := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
	})
	t.Cleanup(service.Close)
	return service
}

func channelRequest(t *testing.T, service *assistant.Service, method, path, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if role != "" {
		req.Header.Set(assistant.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	service.ServeHTTP(rec, req)
	return rec
}
