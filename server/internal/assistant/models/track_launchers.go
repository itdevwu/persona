package models

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// BuildTrackLaunchers builds the GET /api/v1/assistant/tracks/launchers payload for machine d: healthy pickable
// launchers in Launchers (preserving N/N-1 safety for older extensions) and explicitly unavailable launchers (such as
// signed-out native launchers with auth_status: "not_logged_in") in Unavailable.
func (c *Component) BuildTrackLaunchers(
	ctx context.Context,
	d assistantwire.Device,
	list []assistantwire.ConfiguredLauncher,
	defLauncher, defModel, defEffort string,
	lang i18n.Lang,
	allowExternal bool,
) assistantwire.TrackLaunchers {
	out := assistantwire.TrackLaunchers{
		Default: assistantwire.TrackLauncherDefault{
			Launcher: strings.TrimSpace(defLauncher),
			Model:    strings.TrimSpace(defModel),
			Effort:   strings.TrimSpace(defEffort),
		},
		Launchers: []assistantwire.TrackLauncher{},
	}
	shown, left := c.WithHealthForPurpose(ctx, d, "assistant", list, out.Default.Launcher, false)
	stored := c.StoredLaunchers(ctx)
	displayOf := func(l assistantwire.ConfiguredLauncher) string {
		if j := slices.IndexFunc(stored, func(m StoredLauncher) bool { return m.Name == l.Name }); j >= 0 && proto.CanonicalLauncherSource(l.Source) == "persona" && stored[j].DisplayName != "" {
			return stored[j].DisplayName
		}
		return l.DisplayName
	}
	for _, l := range shown {
		isExt := proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource
		if isExt && !allowExternal {
			continue
		}
		var modelIDs []string
		model := strings.TrimSpace(l.Model)
		if isExt && l.External != nil {
			for _, m := range l.External.Models {
				if proto.ValidModelID(m.ID) {
					modelIDs = append(modelIDs, m.ID)
					if m.Default && model == "" {
						model = m.ID
					}
				}
			}
		} else if model != "" {
			modelIDs = append(modelIDs, model)
		}
		out.Launchers = append(out.Launchers, assistantwire.TrackLauncher{
			Name:         l.Name,
			DisplayName:  displayOf(l.ConfiguredLauncher),
			Agent:        l.AgentType,
			DefaultModel: model,
			Models:       modelIDs,
		})
	}
	if len(left) > 0 {
		where := textfmt.FirstNonEmpty(d.Name, d.ID)
		for i := range left {
			left[i].DisplayName = displayOf(left[i].ConfiguredLauncher)
		}
		for _, u := range UnhealthyUnavailable(lang, where, left) {
			isExt := proto.IsExternalLauncher(u.Name)
			if isExt && !allowExternal {
				continue
			}
			out.Unavailable = append(out.Unavailable, assistantwire.TrackUnavailableLauncher{
				Name:        u.Name,
				DisplayName: u.DisplayName,
				Agent:       u.Agent,
				AuthStatus:  u.AuthStatus,
				Reason:      u.Reason,
			})
		}
	}
	// When the configured global default launcher is signed out on this machine, point the reported default to a
	// signed-in fallback of the same agent kind when available (without mutating user settings).
	if out.Default.Launcher != "" && slices.ContainsFunc(left, func(l UnhealthyLauncher) bool {
		return l.Name == out.Default.Launcher && (l.Record.State == HealthNotLoggedIn || l.Record.Kind == ErrKindNotLoggedIn)
	}) {
		here := make([]proto.Launcher, 0, len(shown))
		for _, l := range shown {
			p := l.Launcher
			p.Agent = cmp.Or(l.AgentType, l.Agent)
			here = append(here, p)
		}
		standIn := c.SignedInStandIn(ctx, d.ID, out.Default.Launcher, here)
		if standIn == "" && !proto.IsAgyAccountLauncher(out.Default.Launcher) {
			kind := ReplacementAgentKind(out.Default.Launcher, c.launcherKindOn(ctx, d.ID, out.Default.Launcher))
			for _, l := range here {
				if l.Name == out.Default.Launcher || strings.HasPrefix(l.Name, "agy@") || !StartableLauncher(l) || l.RemoteAgent || ReplacementAgentKind(l.Name, cmp.Or(l.Agent, "claude")) != kind {
					continue
				}
				standIn = l.Name
				break
			}
		}
		if standIn != "" {
			out.Default.Launcher = standIn
			out.Default.Model = ""
			out.Default.Effort = ""
		}
	}
	return out
}
