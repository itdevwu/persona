package agentdesc_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentdesc"
)

// tamperNested writes through every non-empty nested slice of d and appends to
// the optional ones. It models a caller that treats a returned descriptor as
// mutable.
func tamperNested(d *agentdesc.DriverDescriptor) {
	d.Presentation.Aliases[0] = "TAMPERED-ALIAS"
	d.Presentation.Aliases = append(d.Presentation.Aliases, "TAMPERED-ALIAS-APPEND")
	d.Presentation.SearchTerms = append(d.Presentation.SearchTerms, "TAMPERED-TERM")

	if len(d.Vocabulary.PermissionModes) > 0 {
		d.Vocabulary.PermissionModes[0] = agentdesc.PermissionModeBypass
	}
	d.Vocabulary.PermissionModes = append(d.Vocabulary.PermissionModes, agentdesc.PermissionModeAuto)
	if len(d.Vocabulary.ChatPermissionModes) > 0 {
		d.Vocabulary.ChatPermissionModes[0] = agentdesc.PermissionModeBypass
	}
	if len(d.Vocabulary.InboxPermissionModes) > 0 {
		d.Vocabulary.InboxPermissionModes[0] = agentdesc.PermissionModePlan
	}
	if len(d.Vocabulary.EffortLevels) > 0 {
		d.Vocabulary.EffortLevels[0] = agentdesc.EffortLevelUltra
	}

	if len(d.Runtime.WireProtocols) > 0 {
		d.Runtime.WireProtocols[0] = "tampered_protocol"
	}
	if len(d.Runtime.LiveSwitch) > 0 {
		d.Runtime.LiveSwitch[0] = "tampered-switch"
	}
	d.Runtime.LiveSwitch = append(d.Runtime.LiveSwitch, "tampered-switch-append")
	if len(d.Runtime.ModelFamilies) > 0 {
		d.Runtime.ModelFamilies[0] = "tampered-family"
	}
	if len(d.Behaviors.TranscriptKinds) > 0 {
		d.Behaviors.TranscriptKinds[0] = agentdesc.TranscriptNone
	}
}

// TestBuiltinDescriptorAccessorsAreTamperIsolated pins the deep-copy contract:
// mutating a descriptor returned by Descriptors or DescriptorForFamily must
// not change the package globals, lookup table or later reads.
func TestBuiltinDescriptorAccessorsAreTamperIsolated(t *testing.T) {
	pristine := agentdesc.Descriptors()
	if len(pristine) != 4 {
		t.Fatalf("Descriptors() length = %d, want 4", len(pristine))
	}

	fromDescriptors := agentdesc.Descriptors()
	for i := range fromDescriptors {
		tamperNested(&fromDescriptors[i])
	}

	for _, want := range pristine {
		got, ok := agentdesc.DescriptorForFamily(string(want.Identity.Family))
		if !ok {
			t.Fatalf("DescriptorForFamily(%s) missing", want.Identity.Family)
		}
		tamperNested(&got)
	}

	if again := agentdesc.Descriptors(); !reflect.DeepEqual(again, pristine) {
		t.Errorf("Descriptors() changed after caller tampering:\n got %+v\nwant %+v", again, pristine)
	}
	for _, want := range pristine {
		family, ok := agentdesc.DescriptorForFamily(string(want.Identity.Family))
		if !ok {
			t.Errorf("DescriptorForFamily(%s) missing after tampering", want.Identity.Family)
			continue
		}
		if !reflect.DeepEqual(family, want) {
			t.Errorf("DescriptorForFamily(%s) changed after caller tampering:\n got %+v\nwant %+v",
				want.Identity.Family, family, want)
		}
	}
}
