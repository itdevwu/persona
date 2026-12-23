package codex

import "github.com/nwverse/persona/server/internal/proto"

// PolicySpec binds a launch sandbox to the corresponding turn and CLI policies.
type PolicySpec struct {
	approval      string
	threadSandbox string
	turnType      string
	networkAccess bool
	writableRoots bool
}

var capabilityTable = map[Capability]PolicySpec{
	CapabilityReadOnly: {
		approval:      "never",
		threadSandbox: "read-only",
		turnType:      "readOnly",
		networkAccess: true,
	},
	CapabilityWorkspace: {
		approval:      "on-request",
		threadSandbox: "workspace-write",
		turnType:      "workspaceWrite",
		networkAccess: false,
		writableRoots: true,
	},
	CapabilityFull: {
		approval:      "never",
		threadSandbox: "danger-full-access",
		turnType:      "dangerFullAccess",
	},
}

// legacyWorkspaceSpec preserves the existing untrusted/network-open
// workspace-write semantics for legacy "default" and "acceptEdits" modes while
// unified capability levels route through capabilityTable.
var legacyWorkspaceSpec = PolicySpec{
	approval:      "untrusted",
	threadSandbox: "workspace-write",
	turnType:      "workspaceWrite",
	networkAccess: true,
	writableRoots: true,
}

// SpecFor defaults an unknown capability to read-only.
func SpecFor(level Capability) PolicySpec {
	if spec, ok := capabilityTable[level]; ok {
		return spec
	}
	return capabilityTable[CapabilityReadOnly]
}

// PolicyFor resolves a unified capability level or legacy permission mode
// to its Codex thread/turn sandbox and approval specification.
func PolicyFor(mode string) PolicySpec {
	switch mode {
	case CapabilityReadOnly.Name(), "read-only", proto.ModePlan:
		return SpecFor(CapabilityReadOnly)
	case CapabilityWorkspace.Name(), "auto":
		return SpecFor(CapabilityWorkspace)
	case CapabilityFull.Name(), proto.ModeBypass:
		return SpecFor(CapabilityFull)
	default:
		return legacyWorkspaceSpec
	}
}

// sandboxPolicy keeps false, omitted, and an explicit empty list distinct.
// A full-access sandbox has only a type; read-only never has writable roots.
type sandboxPolicy struct {
	ExcludeSlashTmp     *bool     `json:"excludeSlashTmp,omitempty"`
	ExcludeTmpdirEnvVar *bool     `json:"excludeTmpdirEnvVar,omitempty"`
	NetworkAccess       *bool     `json:"networkAccess,omitempty"`
	Type                string    `json:"type"`
	WritableRoots       *[]string `json:"writableRoots,omitempty"`
}

func (s PolicySpec) sandbox(memDir string) sandboxPolicy {
	policy := sandboxPolicy{Type: s.turnType}
	if s.turnType != "dangerFullAccess" {
		policy.NetworkAccess = &s.networkAccess
	}
	if s.writableRoots {
		roots := []string{}
		if memDir != "" {
			roots = append(roots, memDir)
		}
		policy.WritableRoots = &roots
		policy.ExcludeSlashTmp = new(bool)
		policy.ExcludeTmpdirEnvVar = new(bool)
	}
	return policy
}

// CLIReadOnlyArgs returns the Codex CLI flags enforcing the mapped sandbox and
// approval policy on terminal launches. For networked read-only turns, passing
// `-c sandbox_mode="read-only"` with the `:read-only` permissions profile and
// `network.enabled=true` (instead of `--sandbox read-only`, which overrides
// `default_permissions` and disables network access) enforces kernel-denied
// disk writes with loopback reporting and HTTPS reads from turn 1.
func (s PolicySpec) CLIReadOnlyArgs() []string {
	if s.turnType == "readOnly" && s.networkAccess {
		return []string{
			"-c", ReadOnlySandboxConfig,
			"-c", ReadOnlyDefaultPermCfg,
			"-c", ReadOnlyExtendsCfg,
			"-c", ReadOnlyNetworkCfg,
			"--ask-for-approval", s.approval,
		}
	}
	return []string{"--sandbox", s.threadSandbox, "--ask-for-approval", s.approval}
}

// StartHasReadOnlyNetworkConfig checks the two native config selectors.
func StartHasReadOnlyNetworkConfig(mode, profile string) bool {
	return mode == "read-only" && profile == ReadOnlyNetworkProfile
}

// ThreadPolicy maps an explicit choice to the native thread/start pair.
func ThreadPolicy(mode string) (approval, sandbox string) {
	spec := PolicyFor(mode)
	return spec.approval, spec.threadSandbox
}

// TurnPolicy is the pair the app-server must attest for this mode.
func TurnPolicy(mode string) (approval, kind string) {
	spec := PolicyFor(mode)
	return spec.approval, spec.turnType
}

// Turn binds approval and sandbox together so a turn never overrides just one.
func (s PolicySpec) Turn(memDir string) Turn {
	return Turn{approval: s.approval, sandbox: s.sandbox(memDir)}
}
