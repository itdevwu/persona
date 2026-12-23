package hub

import (
	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The manager's deployment reports (and saved errors) are canonical, not tied to the language at job start, and so
// are the notes nodes write on their engines (i18n.EngineText). Translate copies at the last boundary, including an
// old event replayed to a connection in a different language. The rules live with the machine-card projection.
func localizedMachines(l i18n.Lang, machines []proto.Machine) []proto.Machine {
	return machinecards.LocalizedMachines(l, machines)
}

func localizedMachineEvent(l i18n.Lang, raw []byte) []byte {
	return machinecards.LocalizedMachineEvent(l, raw)
}

func localizedDeploymentError(l i18n.Lang, raw []byte) []byte {
	return machinecards.LocalizedDeploymentError(l, raw)
}
