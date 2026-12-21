package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/documents"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Navigation carries only identifiers and approval metadata. The preview page
// replaces them with a one-use reference before enabling the start action.
type navigation struct {
	Entry    string              `json:"entry,omitempty"`
	Document string              `json:"document,omitempty"`
	Cursor   string              `json:"cursor,omitempty"`
	Revision *documents.Approval `json:"revision,omitempty"`
	Preview  string              `json:"preview,omitempty"`
}

func page(title string, n navigation, sections ...wire.Section) *wire.View {
	return &wire.View{Title: title, NoCache: true, State: ext.EncodeState(n), Sections: sections}
}

func notice(t labels, message string) *wire.View {
	return page(t.title, navigation{}, wire.Section{Items: []wire.Component{
		{Type: wire.ComponentText, Text: message},
		{Type: wire.ComponentButton, Title: t.projects, Action: &wire.Action{ID: "home"}},
	}})
}

func problem(t labels, err error) string {
	switch {
	case errors.Is(err, documents.ErrUnauthorized), errors.Is(err, documents.ErrForbidden):
		return t.denied
	case errors.Is(err, documents.ErrNotFound):
		return t.missing
	case errors.Is(err, documents.ErrReceipt):
		return t.invalid
	default:
		return t.unavailable
	}
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	t := a.labels(r.Locale)
	var n navigation
	if r.DecodeState(&n) != nil {
		return notice(t, t.expired), nil
	}
	if n.Preview != "" {
		return a.openPreview(ctx, r, n.Preview, t), nil
	}
	if n.Entry == "" {
		return a.home(t), nil
	}
	p := a.project(n.Entry)
	if p == nil {
		return notice(t, t.setup), nil
	}
	if n.Revision != nil {
		if n.Revision.Project != p.Name || n.Revision.Document != n.Document {
			return notice(t, t.invalid), nil
		}
		return a.openPreview(ctx, r, a.offer(p.ID, *n.Revision, r.ViewerDeviceID), t), nil
	}
	return a.list(ctx, p, n, t), nil
}

func (a *app) home(t labels) *wire.View {
	s := wire.Section{Title: t.projects}
	for i, p := range a.projects {
		row := wire.Component{Type: wire.ComponentRow, Title: p.Name, Subtitle: p.host()}
		if p.client == nil {
			row.Title, row.Subtitle = t.notReady, t.setup
		} else {
			row.Action = ext.Open(fmt.Sprintf("project-%d", i), "", navigation{Entry: p.ID}, p.Name)
		}
		s.Items = append(s.Items, row)
	}
	if len(s.Items) == 0 {
		s.Items = []wire.Component{{Type: wire.ComponentText, Text: t.setup}}
	}
	return page(t.title, navigation{}, s)
}

func (a *app) list(ctx context.Context, p *project, n navigation, t labels) *wire.View {
	var result documents.Page
	var err error
	title := p.Name
	s := wire.Section{Title: t.title}
	if n.Document == "" {
		result, err = p.client.Catalog(ctx, p.Name, n.Cursor)
	} else {
		title += " / " + n.Document
		s.Title = t.history
		result, err = p.client.History(ctx, p.Name, n.Document, n.Cursor)
	}
	if err != nil {
		if n.Document != "" || !errors.Is(err, documents.ErrNotFound) {
			return notice(t, problem(t, err))
		}
		// Older project services expose /approved without a catalog.
		s.Items = []wire.Component{{Type: wire.ComponentText, Text: t.noCatalog}}
	} else if len(result.Items) == 0 {
		s.Items = []wire.Component{{Type: wire.ComponentText, Text: t.empty}}
	}
	for i, item := range result.Items {
		to := navigation{Entry: p.ID, Document: item.Document}
		label := item.Document
		approval := fmt.Sprintf(t.approval, item.ApprovedBy, item.ApprovedAt.UTC().Format(time.RFC3339))
		if n.Document == "" {
			approval = fmt.Sprintf("r%d · %s", item.Number, approval)
		} else {
			to.Revision = &item
			label = fmt.Sprintf("r%d", item.Number)
		}
		s.Items = append(s.Items, wire.Component{Type: wire.ComponentRow, Title: label, Subtitle: approval,
			Action: ext.Open(fmt.Sprintf("open-%d", i), "", to, label)})
	}
	if result.Next != "" {
		to := n
		to.Cursor = result.Next
		s.Items = append(s.Items, wire.Component{Type: wire.ComponentButton, Title: t.more, Action: ext.Open("more", "", to, title)})
	}
	v := page(title, n, s)
	if n.Document == "" {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{
			{Type: wire.ComponentField, Name: "document", Kind: "text", Label: t.document},
			{Type: wire.ComponentButton, Title: t.latest, Action: &wire.Action{ID: "latest", Submit: true}},
		}})
	}
	return v
}

func (a *app) openPreview(ctx context.Context, r *ext.UIRequest, id string, t labels) *wire.View {
	sel, ok := a.selection(id, r.ViewerDeviceID, false)
	p := a.project(sel.entry)
	if !ok || p == nil {
		return notice(t, t.expired)
	}
	rev, err := p.client.Pinned(ctx, sel.pin)
	if err != nil {
		a.selection(id, r.ViewerDeviceID, true)
		return notice(t, problem(t, err))
	}
	return a.preview(id, rev, t)
}

func (a *app) preview(id string, rev documents.Revision, t labels) *wire.View {
	name := fmt.Sprintf("%s / %s r%d", rev.Project, rev.Document, rev.Number)
	info := wire.Section{Title: name, Items: []wire.Component{
		{Type: wire.ComponentText, Text: fmt.Sprintf(t.approval, rev.ApprovedBy, rev.ApprovedAt.UTC().Format(time.RFC3339))},
		{Type: wire.ComponentText, Text: fmt.Sprintf(t.source, rev.Author, rev.SHA256), Style: "caption"},
	}}
	// Plain text, never Markdown or a link. Even an all-ASCII maximum revision
	// fits in 132 blocks, below the 300-item limit, with no truncated tail.
	body := wire.Section{Title: t.content}
	text := []rune(rev.Content)
	for len(text) > 0 {
		n := min(len(text), wire.StringMost)
		body.Items = append(body.Items, wire.Component{Type: wire.ComponentText, Style: "code", Text: string(text[:n])})
		text = text[n:]
	}
	start := wire.Section{Items: []wire.Component{{Type: wire.ComponentText, Text: t.targetSetup}}}
	if a.canStart() {
		dest := fmt.Sprintf("%s · %s · %s", a.target.Machine, a.target.Cwd, a.target.Agent)
		if a.target.Launcher != a.target.Agent {
			dest += " · " + a.target.Launcher
		}
		start = wire.Section{Title: t.destination, Items: []wire.Component{
			{Type: wire.ComponentText, Text: dest},
			{Type: wire.ComponentField, Kind: "multiline", Name: "instruction", Label: t.instruction},
			{Type: wire.ComponentButton, Title: t.start, Action: &wire.Action{ID: "start", Submit: true, Confirm: fmt.Sprintf(t.confirm, name, dest)}},
		}}
	}
	start.Items = append(start.Items, wire.Component{Type: wire.ComponentButton, Title: t.cancel, Action: &wire.Action{ID: "home"}})
	return page(t.preview, navigation{Preview: id}, info, body, start)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*ext.ActionResult, error) {
	t := a.labels(r.Locale)
	var n navigation
	if r.DecodeState(&n) != nil {
		return &ext.ActionResult{View: notice(t, t.expired)}, nil
	}
	switch r.Action {
	case "home":
		a.selection(n.Preview, r.ViewerDeviceID, true)
		return &ext.ActionResult{View: a.home(t)}, nil
	case "latest":
		p := a.project(n.Entry)
		doc := strings.TrimSpace(r.Values["document"])
		if p == nil || n.Document != "" || !documents.ValidID(doc) {
			return &ext.ActionResult{Toast: t.checkID}, nil
		}
		rev, err := p.client.Latest(ctx, p.Name, doc)
		if err != nil {
			return &ext.ActionResult{View: notice(t, problem(t, err))}, nil
		}
		id := a.offer(p.ID, rev.Approval(), r.ViewerDeviceID)
		return &ext.ActionResult{View: a.preview(id, rev, t)}, nil
	case "start":
		instruction := strings.TrimSpace(r.Values["instruction"])
		if len(instruction) > 8192 || !utf8.ValidString(instruction) || needsEncoding(instruction) {
			return &ext.ActionResult{Toast: t.checkMessage}, nil
		}
		sel, ok := a.selection(n.Preview, r.ViewerDeviceID, true)
		p := a.project(sel.entry)
		if !ok || p == nil || !a.canStart() {
			return &ext.ActionResult{View: notice(t, t.expired)}, nil
		}
		// Only the exact approved revision can cross the service boundary.
		rev, err := p.client.Pinned(ctx, sel.pin)
		if err != nil {
			return &ext.ActionResult{View: notice(t, problem(t, err))}, nil
		}
		return &ext.ActionResult{View: notice(t, a.start(ctx, n.Preview, instruction, rev, t))}, nil
	default:
		return &ext.ActionResult{View: notice(t, t.expired)}, nil
	}
}
