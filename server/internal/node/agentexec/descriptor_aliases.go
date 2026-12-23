package agentexec

import (
	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/proto"
)

// The descriptor contract has one shared definition in agentdesc. These
// aliases keep device-plane call sites source-compatible without duplicating
// the types or adding conversion overhead.
type (
	Family                = agentdesc.Family
	Protocol              = agentdesc.Protocol
	AdapterKey            = agentdesc.AdapterKey
	DriverDescriptor      = agentdesc.DriverDescriptor
	Identity              = agentdesc.Identity
	ExtensionID           = agentdesc.ExtensionID
	RuntimeID             = agentdesc.RuntimeID
	IconKind              = agentdesc.IconKind
	IconRef               = agentdesc.IconRef
	Brand                 = agentdesc.Brand
	Presentation          = agentdesc.Presentation
	PermissionMode        = agentdesc.PermissionMode
	EffortLevel           = agentdesc.EffortLevel
	Vocabulary            = agentdesc.Vocabulary
	ModeMapping           = agentdesc.ModeMapping
	Uses                  = agentdesc.Uses
	DispatchCapabilities  = agentdesc.DispatchCapabilities
	RuntimeProfile        = agentdesc.RuntimeProfile
	TranscriptKind        = agentdesc.TranscriptKind
	SessionBehaviors      = agentdesc.SessionBehaviors
	TakeoverKind          = agentdesc.TakeoverKind
	TakeoverCapability    = agentdesc.TakeoverCapability
	OriginAttestationKind = agentdesc.OriginAttestationKind
	OriginPolicy          = agentdesc.OriginPolicy
	PackageKind           = agentdesc.PackageKind
	PackageRef            = agentdesc.PackageRef
)

const (
	DescriptorVersion = agentdesc.DescriptorVersion

	FamilyClaude = agentdesc.FamilyClaude
	FamilyCodex  = agentdesc.FamilyCodex
	FamilyAgy    = agentdesc.FamilyAgy
	FamilyAGY    = agentdesc.FamilyAGY
	FamilyCursor = agentdesc.FamilyCursor
	FamilyTraex  = agentdesc.FamilyTraex
	FamilyPi     = agentdesc.FamilyPi
	FamilyOmp    = agentdesc.FamilyOmp

	ProtocolCLI         = agentdesc.ProtocolCLI
	ProtocolHeadlessCLI = agentdesc.ProtocolHeadlessCLI
	ProtocolAppServer   = agentdesc.ProtocolAppServer
	ProtocolACP         = agentdesc.ProtocolACP

	IconKindBuiltin   = agentdesc.IconKindBuiltin
	IconKindExtension = agentdesc.IconKindExtension
	IconKindURL       = agentdesc.IconKindURL

	PermissionModeUnknown = agentdesc.PermissionModeUnknown
	PermissionModeDefault = agentdesc.PermissionModeDefault
	PermissionModeAccept  = agentdesc.PermissionModeAccept
	PermissionModePlan    = agentdesc.PermissionModePlan
	PermissionModeAuto    = agentdesc.PermissionModeAuto
	PermissionModeBypass  = agentdesc.PermissionModeBypass

	EffortLevelUnknown = agentdesc.EffortLevelUnknown
	EffortLevelMinimal = agentdesc.EffortLevelMinimal
	EffortLevelLow     = agentdesc.EffortLevelLow
	EffortLevelMedium  = agentdesc.EffortLevelMedium
	EffortLevelHigh    = agentdesc.EffortLevelHigh
	EffortLevelXHigh   = agentdesc.EffortLevelXHigh
	EffortLevelMax     = agentdesc.EffortLevelMax
	EffortLevelUltra   = agentdesc.EffortLevelUltra

	TranscriptClaudeJSONL  = agentdesc.TranscriptClaudeJSONL
	TranscriptCodexRollout = agentdesc.TranscriptCodexRollout
	TranscriptCodexSQLite  = agentdesc.TranscriptCodexSQLite
	TranscriptAgyJSON      = agentdesc.TranscriptAgyJSON
	TranscriptRuntimeItems = agentdesc.TranscriptRuntimeItems
	TranscriptNone         = agentdesc.TranscriptNone

	TakeoverClaude = agentdesc.TakeoverClaude
	TakeoverCodex  = agentdesc.TakeoverCodex
	TakeoverDriver = agentdesc.TakeoverDriver

	AttestationNone              = agentdesc.AttestationNone
	AttestationPIDLineage        = agentdesc.AttestationPIDLineage
	AttestationVerifiedCompanion = agentdesc.AttestationVerifiedCompanion
	AttestationSandboxRelay      = agentdesc.AttestationSandboxRelay

	PackageBuiltin   = agentdesc.PackageBuiltin
	PackageExtension = agentdesc.PackageExtension
)

// ParsePermissionMode maps id onto the closed permission vocabulary.
func ParsePermissionMode(id string) PermissionMode { return agentdesc.ParsePermissionMode(id) }

// ParseEffortLevel maps id onto the closed effort vocabulary.
func ParseEffortLevel(id string) EffortLevel { return agentdesc.ParseEffortLevel(id) }

// EffortLevelFromWire maps a proto effort enum onto the contract vocabulary.
func EffortLevelFromWire(e proto.DriverEffortLevel) EffortLevel {
	return agentdesc.EffortLevelFromWire(e)
}

// DriverDescriptorFromWire projects a runtime hello descriptor onto the typed
// shared contract.
func DriverDescriptorFromWire(w *proto.DriverDescriptorWire) DriverDescriptor {
	return agentdesc.DriverDescriptorFromWire(w)
}
