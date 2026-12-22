package nodekit

import "context"

// What an assistant.send's context carries of the conversation it starts for someone else: a guest's tools and kind
// (node/assistant_guest.go), the id it starts under, and whether Persona's tools are a registered guest's.

type guestKey struct{}

type guestStart struct {
	tools   []string
	kind    string
	webRead *bool
}

// WithGuest marks ctx's assistant.send as starting a guest conversation of kind with tools; webRead is its optional
// web_read setting (honored for a meeting's room only).
func WithGuest(ctx context.Context, tools []string, kind string, webRead *bool) context.Context {
	var wr *bool
	if webRead != nil {
		v := *webRead
		wr = &v
	}
	return context.WithValue(ctx, guestKey{}, guestStart{tools: tools, kind: kind, webRead: wr})
}

// GuestFrom is the tools of the guest ctx starts, nil for none.
func GuestFrom(ctx context.Context) []string {
	g, _ := ctx.Value(guestKey{}).(guestStart)
	return g.tools
}

// GuestKindFrom is that guest's kind.
func GuestKindFrom(ctx context.Context) string {
	g, _ := ctx.Value(guestKey{}).(guestStart)
	return g.kind
}

// GuestWebReadFrom is its web_read setting, nil when the hub gave none.
func GuestWebReadFrom(ctx context.Context) *bool {
	g, _ := ctx.Value(guestKey{}).(guestStart)
	return g.webRead
}

type newIDKey struct{}

// WithNewID asks ctx's assistant.send for a new conversation to start it under id (new_session_id).
func WithNewID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, newIDKey{}, id)
}

// NewIDFrom is the id WithNewID asked for, "" for none.
func NewIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(newIDKey{}).(string)
	return id
}

type guestToolSessionKey struct{}

// WithGuestToolSession marks ctx's assistant.send as starting a group visitor's conversation on a runtime without guest
// isolation (nodeproto.GuestToolSession): an ordinary conversation, but Persona's tools are those of the guest the hub
// registered under its new_session_id.
func WithGuestToolSession(ctx context.Context) context.Context {
	return context.WithValue(ctx, guestToolSessionKey{}, true)
}

// GuestToolSessionFrom is that registered id, "" for any other start (a nil ctx is one).
func GuestToolSessionFrom(ctx context.Context) string {
	if ctx == nil || ctx.Value(guestToolSessionKey{}) == nil {
		return ""
	}
	return NewIDFrom(ctx)
}
