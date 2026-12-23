package artifactrules_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/hub/artifactrules"
)

// Moved from hub/sharing_test.go (TestShareSourceKeyGroupsIPv6Prefix) in F-6p (#34788). The root forwarder calls
// artifactrules.SourceKey for sharing, review and artifact admission.
func TestShareSourceKeyGroupsIPv6Prefix(t *testing.T) {
	a := artifactrules.SourceKey("[2001:db8:1:2:aaaa::1]:443")
	b := artifactrules.SourceKey("[2001:db8:1:2:bbbb::9]:443")
	c := artifactrules.SourceKey("[2001:db8:1:3::1]:443")
	if a != b || a == c {
		t.Fatalf("IPv6 /64 grouping wrong: %q %q %q", a, b, c)
	}
	if artifactrules.SourceKey("192.0.2.4:1234") != "192.0.2.4" || artifactrules.SourceKey("[::ffff:192.0.2.4]:1") != "192.0.2.4" {
		t.Fatal("IPv4 source key changed")
	}
}
