package agentdesc_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentdesc"
)

func TestDescriptorVersionIsOne(t *testing.T) {
	if agentdesc.DescriptorVersion != 1 {
		t.Fatalf("DescriptorVersion = %d, want 1", agentdesc.DescriptorVersion)
	}
}
