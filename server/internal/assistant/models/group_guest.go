package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The model a group visitor's guest runs on (group.guest, docs/extensions/bots.md "Group access for teammates"): the
// group's own launcher, model and effort, over Group-chat visitors in Model configuration, over the launcher proxy
// replies had, over the conversation defaults. The main chat's own model (assistant.main) is never read.

// GroupGuestModel is what turn's guest picks over group.guest, and the binding that comes to.
func (c *Component) GroupGuestModel(ctx context.Context, turn assistantwire.FeishuGuestTurn) (assistantwire.FeishuModelOverride, assistantwire.ModelBinding, error) {
	pick := turn.FeishuModelOverride
	rec, err := c.ModelRecord(ctx, PurposeGroupGuest)
	if err != nil {
		return pick, assistantwire.ModelBinding{}, err
	}
	set := rec.Binding
	if pick == (assistantwire.FeishuModelOverride{}) && set.Provider == "" && set.Model == "" && set.Effort == "" && set.Orchestrator.Empty() {
		pick.Launcher = turn.LegacyLauncher
	}
	base, err := c.ResolveModel(ctx, PurposeGroupGuest)
	return pick, pickedBinding(base, pick), err
}

// NoteLegacyGroupGuest says in the log that turn's guest runs on the proxy replies' launcher, when pick is that.
func (c *Component) NoteLegacyGroupGuest(turn assistantwire.FeishuGuestTurn, pick assistantwire.FeishuModelOverride) {
	if pick != turn.FeishuModelOverride {
		c.host.Logf("assistant: group guest runs on %s, the proxy replies' launcher; set it under %s in Model configuration instead", pick.Launcher, ModelKey(PurposeGroupGuest))
	}
}

// GroupGuestConfig is a digest of what turn's guest would start with: its tools, launcher, model and effort, and the
// version of what else it may read. A conversation started with another one is retired.
func (c *Component) GroupGuestConfig(ctx context.Context, turn assistantwire.FeishuGuestTurn) (string, error) {
	_, run, err := c.GroupGuestModel(ctx, turn)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal([]any{slices.Sorted(slices.Values(turn.Tools)), run.Provider, run.Model, run.Effort, run.Orchestrator, turn.ScopeVersion})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12]), err
}

// pickedBinding is base with pick over it, as applyBinding runs them: another launcher starts from nothing, and another
// model does not keep base's effort.
func pickedBinding(base assistantwire.ModelBinding, pick assistantwire.FeishuModelOverride) assistantwire.ModelBinding {
	if pick.Launcher != "" && LauncherProvider(pick.Launcher) != base.Provider {
		base = assistantwire.ModelBinding{Provider: LauncherProvider(pick.Launcher)}
	}
	if pick.Model != "" && !strings.EqualFold(pick.Model, strings.TrimSpace(base.Model)) {
		base.Effort = ""
	}
	if pick.Model != "" && !proto.IsOrchestratorModelID(pick.Model) {
		base.Orchestrator = proto.OrchestratorConfig{}
	}
	base.Model, base.Effort = cmp.Or(pick.Model, base.Model), cmp.Or(pick.Effort, base.Effort)
	return base
}

// AskedStartModel is the model a start of purpose is held to: the one picked for it, and for a group visitor's guest the
// configured one too, which is refused as a picked one is, since nothing the owner did not configure may run instead.
func AskedStartModel(purpose, picked string, params map[string]any) string {
	if purpose == PurposeGroupGuest {
		picked, _ = params["model"].(string)
	}
	return picked
}

// SessionQuotaSpent: the model sess runs on has run out of quota.
func (c *Component) SessionQuotaSpent(ctx context.Context, machine string, sess proto.Session) bool {
	model := sess.Model
	if sess.RequestedModel != nil {
		model = cmp.Or(*sess.RequestedModel, model)
	}
	_, spent := c.ModelQuotaUnavailableNow(ctx, machine, sess.Launcher, model)
	return spent
}
