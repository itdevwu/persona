package models

import (
	"cmp"
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// InboxPermissionMode reads only the AI twin's own record. Plan, unknown values and modes the resolved launcher cannot
// run return to default: Plan rejects the Persona MCP calls that investigation and inbox_suggest require before their
// allowlist runs, and an unknown value must be normalized before the node's generic mode validation.
func (c *Component) InboxPermissionMode(ctx context.Context, machine, used string) (string, error) {
	record, err := c.ModelRecord(ctx, PurposeAgent)
	if err != nil {
		return "", i18n.Err("assistant-models.err_read_config", i18n.Args{"error": err.Error()})
	}
	mode := cmp.Or(record.Binding.PermissionMode, proto.ModeDefault)
	if mode == proto.ModePlan || !slices.Contains(proto.PermissionModes, mode) ||
		!c.StartPermissionModeSupported(ctx, machine, used, PurposeAgent, mode) {
		mode = proto.ModeDefault
	}
	return mode, nil
}

// StartPermissionModeSupported checks an inherited or saved mode of purpose against the launcher the start finally runs
// on. Unknown launchers keep the existing behavior: the node validates the start rather than the manager guessing a type.
func (c *Component) StartPermissionModeSupported(ctx context.Context, machine, used, purpose, mode string) bool {
	if used == "" || used == "claude" {
		return true
	}
	if l, ok := c.TargetMachineLauncher(ctx, machine, used); ok {
		return PermissionModeSupportedForPurpose(purpose, cmp.Or(l.AgentType, l.Agent), l.PermissionModes, mode)
	}
	if agent := c.LauncherAgent(WithUnhidden(ctx, used), machine, used); agent != "" {
		return PermissionModeSupportedForPurpose(purpose, agent, 0, mode)
	}
	return true
}
