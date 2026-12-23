// Package exttoolstest checks that a pass over a whole tool list resolves the extension offers once, against a fake
// owner or the extension manager itself.
//
//persona:layer testkit
package exttoolstest

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/proto"
)

// builtinTools is how many tools of the assistant's own the checked list holds besides the owner's offers.
const builtinTools = 160

// Owner is the extension owner under check: internal/extmgr.Manager or a fake.
type Owner interface {
	exttools.OfferSource
	ToolAccess(name string) (known, readOnly bool)
}

// Listing counts how often an owner rebuilds the assistant's own tool list, which each resolution of its offers does.
type Listing struct{ rebuilds atomic.Int32 }

// Count makes *list answer own and counts its calls.
func Count(list *func() []proto.Tool, own ...proto.Tool) *Listing {
	l := &Listing{}
	*list = func() []proto.Tool {
		l.rebuilds.Add(1)
		return slices.Clone(own)
	}
	return l
}

// RequireOneResolution runs every whole-list pass over the owner's offers mixed into a long list of built-in tools.
// Each pass must resolve the offers exactly once and decide each tool as a lookup of that tool alone does. The owner
// must offer at least one tool.
func (l *Listing) RequireOneResolution(t testing.TB, owner Owner, bindings ...exttools.SpaceBinding) {
	t.Helper()
	tools := mixed(owner)
	once := func(pass string, run func()) {
		t.Helper()
		before := l.rebuilds.Load()
		run()
		if n := l.rebuilds.Load() - before; n != 1 {
			t.Fatalf("%s over %d tools resolved the offers %d times, want 1", pass, len(tools), n)
		}
	}
	type scene struct {
		assistant bool
		space     string
		known     bool
		binding   exttools.SpaceBinding
	}
	scenes := []scene{
		{assistant: true, known: true},
		{assistant: true},
		{assistant: true, space: "unbound", known: true},
		{known: true},
	}
	for _, b := range bindings {
		scenes = append(scenes, scene{true, b.Space(), true, b}, scene{true, "another", true, b}, scene{true, b.Space(), false, b}, scene{false, b.Space(), true, b})
	}
	for _, s := range scenes {
		var got []proto.Tool
		once(fmt.Sprintf("FilterSpaceTools %+v", s), func() {
			got = exttools.FilterSpaceTools(slices.Clone(tools), owner, s.assistant, s.space, s.known, s.binding)
		})
		want := slices.DeleteFunc(names(tools), func(name string) bool {
			return !exttools.SpaceCallAllowed(owner, s.assistant, name, s.space, s.known, s.binding)
		})
		if !slices.Equal(names(got), want) {
			t.Fatalf("FilterSpaceTools %+v = %v, want what direct calls allow: %v", s, names(got), want)
		}
	}
	once("FilterMainSpace", func() { exttools.FilterMainSpace(slices.Clone(tools), owner, "unbound") })
	var projected []proto.Tool
	once("ProjectTools", func() { projected = exttools.ProjectTools(tools, owner) })
	for _, tool := range projected {
		if want := exttools.AccessFor(tool.Name, owner); tool.Access != want {
			t.Fatalf("ProjectTools gave %s access %s, want %s", tool.Name, tool.Access, want)
		}
	}
}

// mixed is the built-in tools with the owner's offers spread among them.
func mixed(owner Owner) []proto.Tool {
	var tools []proto.Tool
	for i := range builtinTools {
		tools = append(tools, proto.Tool{Name: fmt.Sprintf("builtin_%03d", i)})
	}
	var offered []string
	for name := range owner.ToolOffers() {
		offered = append(offered, name)
	}
	slices.Sort(offered)
	for i, name := range offered {
		tools = slices.Insert(tools, min(3*i, len(tools)), proto.Tool{Name: name})
	}
	return tools
}

func names(tools []proto.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}
