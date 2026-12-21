// Team Documents is an opt-in page. It never runs the operator service or
// registers an Agent tool, a navigation item or a background job.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/documents"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

func main() {
	log.SetFlags(0)
	a := &app{}
	var info struct{ ID, Version string }
	if err := json.Unmarshal(manifest, &info); err != nil {
		log.Fatal(err)
	}
	ext.Main(ext.Program{
		ID: info.ID, Version: info.Version, Manifest: manifest, Init: a.init,
		UI: map[string]ext.Page{"documents": {Render: a.render, Action: a.action}},
	})
}

type project struct {
	ID      string `json:"_id"`
	Name    string `json:"name"`
	Address string `json:"address"`
	client  *documents.Client
}

type target struct {
	Machine  string `json:"machine"`
	Cwd      string `json:"cwd"`
	Launcher string `json:"launcher"`
	Agent    string `json:"agent_type"`
}

type app struct {
	projects []project
	target   target
	hub      wire.HubInfo
	mu       sync.Mutex
	previews map[string]preview
}

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	var cfg struct {
		Projects []project `json:"projects"`
		target
	}
	if in.Config(&cfg) != nil {
		return nil, errors.New("invalid team document settings")
	}
	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		if !strings.HasPrefix(p.ID, "entry_") || !documents.ValidID(p.Name) {
			continue
		}
		// The host seals a different token under each stable entry ID. A
		// partially configured project must not borrow another's credential.
		p.client, _ = documents.NewClient(p.Address, in.Secrets[p.ID])
	}
	a.projects, a.target, a.hub = cfg.Projects, cfg.target, in.Hub
	a.previews = make(map[string]preview)
	return nil, nil
}

func (a *app) project(id string) *project {
	for i := range a.projects {
		if p := &a.projects[i]; id != "" && p.ID == id && p.client != nil {
			return p
		}
	}
	return nil
}

func (p project) host() string {
	u, err := url.Parse(p.Address)
	if err != nil || p.client == nil {
		return ""
	}
	return u.Host
}

func (a *app) canStart() bool {
	t := a.target
	return a.hub.URL != "" && a.hub.Token != "" && slices.Contains(a.hub.Scopes, "agents.control") &&
		(t.Agent == "claude" || t.Agent == "codex") && t.Machine != "" && t.Launcher != "" && strings.HasPrefix(t.Cwd, "/") &&
		len(t.Machine) <= 128 && len(t.Launcher) <= 128 && len(t.Cwd) <= 512 && !hasControl(t.Machine+t.Launcher+t.Cwd)
}

// A short-lived preview is not a session receipt. Keep only the selection the
// viewer saw, never text or credentials. A restart/settings change invalidates
// old confirmations. The Hub owns the durable operation ID once submitted.
type preview struct {
	entry   string
	pin     documents.Approval
	viewer  wire.ViewerDeviceID
	expires time.Time
}

func (a *app) offer(entry string, pin documents.Approval, viewer wire.ViewerDeviceID) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	var oldest string
	for id, p := range a.previews {
		if !p.expires.After(now) {
			delete(a.previews, id)
		} else if oldest == "" || p.expires.Before(a.previews[oldest].expires) {
			oldest = id
		}
	}
	if len(a.previews) >= 128 {
		delete(a.previews, oldest)
	}
	id := uuid.NewString()
	a.previews[id] = preview{entry, pin, viewer, now.Add(15 * time.Minute)}
	return id
}

func (a *app) selection(id string, viewer wire.ViewerDeviceID, consume bool) (preview, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.previews[id]
	if !ok || p.viewer != viewer || !p.expires.After(time.Now()) {
		return preview{}, false
	}
	if consume {
		delete(a.previews, id)
	}
	return p, true
}
