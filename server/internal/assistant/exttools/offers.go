package exttools

import (
	"slices"
	"sync"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Offer is what one resolution of the manager's offers says about one extension tool. The zero Offer is an ordinary
// write tool that no isolated space admits.
type Offer struct {
	readOnly   bool
	spaceBound bool
	admits     func(SpaceBinding) bool
}

// NewOffer describes an offered tool. access is its manifest's (wire.MCPToolAccessRead reads, any other value may
// write). spaceBound says its extension contributes a space kind: such a tool is a space
// product, never offered in main or to coding Agents. admits decides whether the exact installation behind this offer
// is the live one a binding names, with its space grant and kind still active; nil admits no space.
func NewOffer(access string, spaceBound bool, admits func(SpaceBinding) bool) Offer {
	return Offer{readOnly: access == wire.MCPToolAccessRead, spaceBound: spaceBound, admits: admits}
}

// allowed is the space decision for an offered tool (SpaceCallAllowed has the rules).
func (o Offer) allowed(assistant bool, space string, known bool, binding SpaceBinding) bool {
	if !assistant {
		return !o.spaceBound // coding Agents never receive a space product's tools
	}
	if !known {
		return false
	}
	if space == "" {
		return !o.spaceBound
	}
	if binding.Space() != "" && binding.Space() != space {
		return false
	}
	return binding.Valid() && o.admits != nil && o.admits(binding)
}

// Offers is one resolution of the extension tools the manager offers assistant conversations, by tool name.
type Offers map[string]Offer

// Access classifies name as ToolAccess does; known is false for a name that is not offered.
func (o Offers) Access(name string) (known, readOnly bool) {
	offer, known := o[name]
	return known, offer.readOnly
}

// OfferSource is the manager's view for a caller that asks about a whole tool list (internal/extmgr.Manager). A
// resolution walks the registry and rebuilds the assistant's own tool list, which reads settings from the database,
// so such a caller takes one snapshot and never asks the manager again for each tool.
type OfferSource interface {
	// ToolOffers resolves every offered tool once.
	ToolOffers() Offers
	// ToolAccessIn is ToolAccess with the offers taken from offers, which it calls only for a name no connector has.
	ToolAccessIn(offers func() Offers, name string) (known, readOnly bool)
}

// offerLookup takes one snapshot of owner's offers and answers names from it. An owner without snapshots (a partial
// fake) is asked by name and admits its tools to no isolated space; a nil or unrelated owner offers nothing.
func offerLookup(owner any) func(name string) (Offer, bool) {
	if source, ok := owner.(OfferSource); ok {
		offers := source.ToolOffers()
		return func(name string) (Offer, bool) {
			offer, ok := offers[name]
			return offer, ok
		}
	}
	offered := ownerOffered(owner)
	return func(name string) (Offer, bool) {
		return Offer{}, offered != nil && offered.ExtensionAssistantTool(name)
	}
}

// SpaceCallAllowed applies the same binding decision to discovery and direct invocation. Non-extension tools are not
// this boundary's concern. Ordinary extension tools keep their existing main-space behavior; a tool belonging to a
// space-kind extension is allowed only in the matching verified space and only to an assistant conversation. An
// unknown space fails closed for every assistant extension tool.
func SpaceCallAllowed(owner any, assistant bool, name, space string, known bool, binding SpaceBinding) bool {
	_, _, refuse := BeforeSpaceCall(owner, assistant, name, space, known, binding)
	return !refuse
}

// FilterSpaceTools removes extension tools the caller's space does not authorize. It is the discovery half of
// SpaceCallAllowed; direct calls run the same decision and the manager rechecks it atomically against the live offer.
// The whole list is decided on one snapshot of the offers.
func FilterSpaceTools(tools []proto.Tool, owner any, assistant bool, space string, known bool, binding SpaceBinding) []proto.Tool {
	if owner == nil || len(tools) == 0 {
		return tools
	}
	lookup := offerLookup(owner)
	return slices.DeleteFunc(tools, func(t proto.Tool) bool {
		offer, offered := lookup(t.Name)
		return offered && !offer.allowed(assistant, space, known, binding)
	})
}

// BeforeSpaceCall is BeforeCall with verified space binding and unknown-space handling. extTool is true for every
// offered mcp_tools name so the root attaches connector context; refuse carries the model-facing denial.
func BeforeSpaceCall(owner any, assistant bool, name, space string, known bool, binding SpaceBinding) (extTool bool, result proto.ToolResult, refuse bool) {
	offer, extTool := offerLookup(owner)(name)
	if extTool && !offer.allowed(assistant, space, known, binding) {
		return true, NotOfferedResult(name), true
	}
	return extTool, proto.ToolResult{}, false
}

// listAccess is p for classifying a whole tool list: the offers are resolved at most once, when first needed.
func listAccess(p accessRegistry) accessRegistry {
	source, ok := p.(OfferSource)
	if !ok {
		return p
	}
	return snapshotAccess{source: source, offers: sync.OnceValue(source.ToolOffers)}
}

type snapshotAccess struct {
	source OfferSource
	offers func() Offers
}

func (a snapshotAccess) ToolAccess(name string) (known, readOnly bool) {
	return a.source.ToolAccessIn(a.offers, name)
}
