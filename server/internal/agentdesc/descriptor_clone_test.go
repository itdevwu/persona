package agentdesc_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/proto"
)

// richDescriptor builds a descriptor with every mutable reference field
// populated so the clone/boundary tests exercise slices, maps and the Package
// pointer, not only the fields the four built-ins currently set.
func richDescriptor() agentdesc.DriverDescriptor {
	return agentdesc.DriverDescriptor{
		Version: agentdesc.DescriptorVersion,
		Identity: agentdesc.Identity{
			Family:   agentdesc.Family("rich"),
			Protocol: agentdesc.ProtocolCLI,
		},
		Presentation: agentdesc.Presentation{
			DisplayName: "Rich",
			Aliases:     []string{"rich-alias"},
			SearchTerms: []string{"rich-term"},
			Icon:        agentdesc.IconRef{Kind: agentdesc.IconKindBuiltin, Key: "rich"},
		},
		Vocabulary: agentdesc.Vocabulary{
			PermissionModes:      []agentdesc.PermissionMode{agentdesc.PermissionModeDefault},
			ChatPermissionModes:  []agentdesc.PermissionMode{agentdesc.PermissionModePlan},
			InboxPermissionModes: []agentdesc.PermissionMode{agentdesc.PermissionModeBypass},
			EffortLevels:         []agentdesc.EffortLevel{agentdesc.EffortLevelLow},
			DefaultEffort:        agentdesc.EffortLevelLow,
			ModeMapping: agentdesc.ModeMapping{
				Permission: map[agentdesc.PermissionMode]string{agentdesc.PermissionModePlan: "read-only"},
				Effort:     map[agentdesc.EffortLevel]string{agentdesc.EffortLevelHigh: "high"},
			},
		},
		Runtime: agentdesc.RuntimeProfile{
			WireProtocols: []proto.WireProtocol{proto.ProtocolAnthropicMessages},
			LiveSwitch:    []string{"model"},
			ModelFamilies: []string{"rich-family"},
		},
		Behaviors: agentdesc.SessionBehaviors{
			TranscriptKinds: []agentdesc.TranscriptKind{agentdesc.TranscriptClaudeJSONL},
		},
		Package: &agentdesc.PackageRef{Kind: agentdesc.PackageBuiltin, Name: "rich-pkg", Version: "1.0"},
	}
}

// mutateAllNested writes through every reference field of d. If Clone did not
// deep-copy a field, the source descriptor's backing storage changes too.
func mutateAllNested(d *agentdesc.DriverDescriptor) {
	d.Presentation.Aliases[0] = "MUTATED-ALIAS"
	d.Presentation.Aliases = append(d.Presentation.Aliases, "MUTATED-ALIAS-APPEND")
	d.Presentation.SearchTerms[0] = "MUTATED-TERM"
	d.Presentation.SearchTerms = append(d.Presentation.SearchTerms, "MUTATED-TERM-APPEND")

	d.Vocabulary.PermissionModes[0] = agentdesc.PermissionModeBypass
	d.Vocabulary.ChatPermissionModes[0] = agentdesc.PermissionModeBypass
	d.Vocabulary.InboxPermissionModes[0] = agentdesc.PermissionModePlan
	d.Vocabulary.EffortLevels[0] = agentdesc.EffortLevelUltra
	d.Vocabulary.ModeMapping.Permission[agentdesc.PermissionModePlan] = "MUTATED"
	d.Vocabulary.ModeMapping.Permission[agentdesc.PermissionModeAuto] = "MUTATED-NEW"
	d.Vocabulary.ModeMapping.Effort[agentdesc.EffortLevelHigh] = "MUTATED"
	d.Vocabulary.ModeMapping.Effort[agentdesc.EffortLevelUltra] = "MUTATED-NEW"

	d.Runtime.WireProtocols[0] = proto.ProtocolACPNative
	d.Runtime.LiveSwitch[0] = "MUTATED-SWITCH"
	d.Runtime.ModelFamilies[0] = "MUTATED-FAMILY"
	d.Behaviors.TranscriptKinds[0] = agentdesc.TranscriptNone

	d.Package.Name = "MUTATED-PKG"
	d.Package.Version = "9.9"
}

func TestDriverDescriptorCloneDeepCopiesAllNestedFields(t *testing.T) {
	original := richDescriptor()
	baseline := original.Clone()

	cloned := original.Clone()
	mutateAllNested(&cloned)

	// The source must be byte-for-byte unchanged after mutating the clone.
	if !reflect.DeepEqual(original, baseline) {
		t.Fatalf("Clone shared nested storage with the source:\noriginal=%+v\nbaseline=%+v", original, baseline)
	}
	// The clone itself did take the mutations (sanity check the test writes).
	if cloned.Presentation.Aliases[0] != "MUTATED-ALIAS" {
		t.Fatal("mutation did not reach the clone")
	}
}
