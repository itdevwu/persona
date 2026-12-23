package proto_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Moved from hub/start_instead_test.go (TestStartEngineIsTheNodesDefaultHost) in F-6p (#34788).
func TestStartEngineIsTheNodesDefaultHost(t *testing.T) {
	for _, c := range []struct {
		info proto.NodeInfo
		want string
	}{
		{proto.NodeInfo{Engine: proto.EngineHerdr, EngineHosts: &proto.EngineChoice{Hosts: []string{proto.EngineHerdr, proto.EnginePaseo}, Default: proto.EnginePaseo}}, proto.EnginePaseo},
		{proto.NodeInfo{Engine: proto.EngineOrca}, proto.EngineOrca},
		{proto.NodeInfo{}, ""},
	} {
		if got := c.info.EngineDefault(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.info, got, c.want)
		}
	}
}
