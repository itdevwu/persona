package assistant

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// trackLaunchers answers GET /api/v1/assistant/tracks/launchers: a narrow, read-only list of healthy launchers
// available on the assistant's machine for starting a space conversation, plus the global default and unavailable entries.
// Granted to extensions with the spaces scope so space-conversations can offer launcher/model selection before start.
func (s *Service) trackLaunchers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out := assistantwire.TrackLaunchers{Launchers: []assistantwire.TrackLauncher{}}
	mid := s.settings(ctx).MachineID
	d, ok := s.device(ctx, mid)
	if !ok {
		apierr.WriteJSON(w, out)
		return
	}
	if !d.ExternalInventory {
		ctx = context.WithValue(ctx, models.PickerDiscoveryDeadline{}, time.Now().Add(models.LauncherSyncTimeout+models.PickerSlack()))
	}
	lang := s.requestLang(r)
	all, list, _, err := s.models().AssistantPickerLaunchers(ctx, d, false, lang)
	if err != nil {
		apierr.WriteJSON(w, out)
		return
	}
	def := s.models().PickerDefault(ctx, r, all)
	defLauncher, _ := def["provider"].(string)
	defModel, _ := def["model"].(string)
	defEffort, _ := def["effort"].(string)
	space := strings.TrimSpace(r.URL.Query().Get("space"))
	allowExternal := space == "" || s.externalSpaceAllowed(ctx, space)
	out = s.models().BuildTrackLaunchers(ctx, d, list, defLauncher, defModel, defEffort, lang, allowExternal)
	apierr.WriteJSON(w, out)
}
