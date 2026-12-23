package exttools_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/exttools/exttoolstest"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeManager offers plain_NN (an ordinary extension's reads) and space_NN (writes of an extension that contributes a
// space kind). Like the manager, each resolution lists the assistant's own tools, whose names win.
type fakeManager struct {
	assistantTools func() []proto.Tool
	mu             sync.Mutex
	installation   string
}

func (m *fakeManager) live() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installation
}

func (m *fakeManager) reinstall(installation string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.installation = installation
}

func (m *fakeManager) ToolOffers() exttools.Offers {
	taken := map[string]bool{}
	for _, tool := range m.assistantTools() {
		taken[tool.Name] = true
	}
	installation := m.live()
	out := exttools.Offers{}
	for i := range 20 {
		if name := fmt.Sprintf("plain_%02d", i); !taken[name] {
			out[name] = exttools.NewOffer(wire.MCPToolAccessRead, false, func(exttools.SpaceBinding) bool { return false })
		}
		out[fmt.Sprintf("space_%02d", i)] = exttools.NewOffer(wire.MCPToolAccessWrite, true, func(b exttools.SpaceBinding) bool {
			return b.Extension() == "samplex" && b.Kind() == "sample" && b.Installation() == installation
		})
	}
	return out
}

func (m *fakeManager) ToolAccess(name string) (known, readOnly bool) {
	return m.ToolAccessIn(m.ToolOffers, name)
}

func (m *fakeManager) ToolAccessIn(offers func() exttools.Offers, name string) (known, readOnly bool) {
	if strings.HasPrefix(name, "connector_") {
		return true, true
	}
	return offers().Access(name)
}

func newFakeManager() (*fakeManager, *exttoolstest.Listing) {
	m := &fakeManager{installation: "samplex@1"}
	return m, exttoolstest.Count(&m.assistantTools, proto.Tool{Name: "plain_00"})
}

func binding(space, extension, installation string) exttools.SpaceBinding {
	return exttools.NewSpaceBinding(space, "sample", extension, installation)
}

func TestWholeListResolvesOffersOnce(t *testing.T) {
	m, listing := newFakeManager()
	listing.RequireOneResolution(t, m,
		binding("qa-space", "samplex", "samplex@1"),
		binding("qa-space", "samplex", "samplex@0"),
		binding("qa-space", "lookalike", "samplex@1"))
}

// listed says which kinds of tool a filtered list still holds.
func listed(tools []proto.Tool) string {
	var out []string
	for _, prefix := range []string{"builtin_", "connector_", "plain_", "space_"} {
		if slices.ContainsFunc(tools, func(tool proto.Tool) bool { return strings.HasPrefix(tool.Name, prefix) }) {
			out = append(out, strings.TrimSuffix(prefix, "_"))
		}
	}
	return strings.Join(out, " ")
}

func mixedTools() []proto.Tool {
	var tools []proto.Tool
	for i := range 160 {
		tools = append(tools, proto.Tool{Name: fmt.Sprintf("builtin_%03d", i)})
	}
	for i := range 20 {
		tools = append(tools, proto.Tool{Name: fmt.Sprintf("plain_%02d", i)}, proto.Tool{Name: fmt.Sprintf("space_%02d", i)},
			proto.Tool{Name: fmt.Sprintf("connector_%02d", i)})
	}
	// plain_00 is the assistant's own here, so no extension offers it and no space hides it.
	return slices.DeleteFunc(tools, func(tool proto.Tool) bool { return tool.Name == "plain_00" })
}

func TestFilterSpaceToolsBoundary(t *testing.T) {
	m, _ := newFakeManager()
	bound := binding("qa-space", "samplex", "samplex@1")
	for _, tc := range []struct {
		name      string
		owner     any
		assistant bool
		space     string
		known     bool
		binding   exttools.SpaceBinding
		want      string
	}{
		{"main keeps ordinary extensions only", m, true, "", true, exttools.SpaceBinding{}, "builtin connector plain"},
		{"the bound space gets its extension only", m, true, "qa-space", true, bound, "builtin connector space"},
		{"an unbound space gets no extension", m, true, "qa-space", true, exttools.SpaceBinding{}, "builtin connector"},
		{"a binding does not carry over to another space", m, true, "qa-other", true, bound, "builtin connector"},
		{"an old installation is refused", m, true, "qa-space", true, binding("qa-space", "samplex", "samplex@0"), "builtin connector"},
		{"another extension's binding is refused", m, true, "qa-space", true, binding("qa-space", "lookalike", "samplex@1"), "builtin connector"},
		{"an unknown space gets no extension", m, true, "", false, exttools.SpaceBinding{}, "builtin connector"},
		{"an unknown space ignores a binding", m, true, "qa-space", false, bound, "builtin connector"},
		{"a coding Agent gets no space product", m, false, "", true, exttools.SpaceBinding{}, "builtin connector plain"},
		{"a coding Agent in the space gets none either", m, false, "qa-space", true, bound, "builtin connector plain"},
		{"no extension owner", nil, true, "qa-space", true, exttools.SpaceBinding{}, "builtin connector plain space"},
		{"an owner that offers nothing", struct{}{}, true, "qa-space", true, exttools.SpaceBinding{}, "builtin connector plain space"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := exttools.FilterSpaceTools(mixedTools(), tc.owner, tc.assistant, tc.space, tc.known, tc.binding)
			if listed(got) != tc.want {
				t.Fatalf("listed %q, want %q", listed(got), tc.want)
			}
		})
	}
}

// A list is decided on one installation generation even while the extension is reinstalled under it.
func TestFilterSpaceToolsConcurrentReinstall(t *testing.T) {
	m, _ := newFakeManager()
	bound := binding("qa-space", "samplex", "samplex@1")
	stop := make(chan struct{})
	var churn, readers sync.WaitGroup
	churn.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				m.reinstall("samplex@1")
				return
			default:
				m.reinstall(fmt.Sprintf("samplex@%d", 1+i%2))
			}
		}
	})
	for range 8 {
		readers.Go(func() {
			for range 50 {
				got := exttools.FilterSpaceTools(mixedTools(), m, true, "qa-space", true, bound)
				n := len(slices.DeleteFunc(got, func(tool proto.Tool) bool { return !strings.HasPrefix(tool.Name, "space_") }))
				if n != 0 && n != 20 {
					t.Errorf("a list mixed two installations: %d of 20 space tools", n)
				}
				exttools.ProjectTools(mixedTools(), m)
			}
		})
	}
	readers.Wait()
	close(stop)
	churn.Wait()
	if got := exttools.FilterSpaceTools(mixedTools(), m, true, "qa-space", true, bound); listed(got) != "builtin connector space" {
		t.Fatalf("after the churn: %q", listed(got))
	}
}
