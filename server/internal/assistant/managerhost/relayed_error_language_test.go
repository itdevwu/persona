package managerhost_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// An app's request relayed to the assistant gets an i18n error in its Accept-Language, else the user's; with
// neither, Chinese.
func TestRelayedErrorLanguage(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-schedule.gone"))
	})
	errorOf := func(header map[string][]string, fallback func(context.Context) i18n.Lang) string {
		res, err := managerhost.ServeRelayedHTTP(context.Background(), h, assistantwire.HTTPRequest{Method: "GET", Path: "/x", Header: header},
			func(r *http.Request) *http.Request { return r }, fallback)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(res.Body, &body)
		return body.Error
	}
	ja := func(context.Context) i18n.Lang { return i18n.Ja }
	if got := errorOf(map[string][]string{"Accept-Language": {"en"}}, ja); got != "This scheduled task no longer exists" {
		t.Fatalf("en = %q", got)
	}
	if got := errorOf(nil, ja); got != "この定期タスクはもうありません" {
		t.Fatalf("user's ja = %q", got)
	}
	if got := errorOf(nil, nil); got != "这个定时任务已经不在了" {
		t.Fatalf("default = %q", got)
	}
}
