// Package personas lists and serves the persona packages built into the hub and installed beside it. The package
// owns the app-facing list/file HTTP API and its wire shape; the hub root keeps package validation, tier selection,
// extension looks and the look-swap lock behind Deps.
//
// The built-in packages live beside this file under personas/nwverse. The hub root embeds those package directories
// for discovery; this Go file and its README sit directly under personas/ and are not package ids.
//
//persona:layer library
package personas

import (
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
)

// Info is one entry of GET /api/v1/personas: the manifest as written, and a rev that changes with any byte of what
// the phone downloads. It is an alias to an unexported wire shape so this package adds no exported-field record.
type Info = info

type info struct {
	ID       string          `json:"id"`
	Rev      string          `json:"rev"`
	Bytes    int64           `json:"bytes"`
	Manifest json.RawMessage `json:"manifest"`
}

// Deps binds the routes to the root's package discovery and locked package lookup.
type Deps = deps

type deps struct {
	// List returns every package that checks out, each as a phone sees it.
	List func() []Info
	// Open opens file inside the package id and returns its validated plain name. When rev is non-empty and current,
	// immutable is true. The returned file is closed by the handler. A package-id failure carries the same "no
	// persona" error the root answered before.
	Open func(id, file, rev string) (f fs.File, name string, immutable bool, err error)
}

// RegisterRoutes mounts the persona package list and file API.
func RegisterRoutes(api *http.ServeMux, deps Deps) {
	api.HandleFunc("GET /api/v1/personas", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, struct {
			Personas []Info `json:"personas"`
		}{Personas: deps.List()})
	})
	// A file of a package that checks out (any of its files: a manifest's, or a preview next to them).
	api.HandleFunc("GET /api/v1/personas/{id}/{file...}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		f, name, immutable, err := deps.Open(id, r.PathValue("file"), r.URL.Query().Get("rev"))
		if err != nil {
			apierr.Write(w, http.StatusNotFound, err)
			return
		}
		defer f.Close()
		ct := mime.TypeByExtension(path.Ext(name))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		FileHeaders(w, name, immutable)
		_, _ = io.Copy(w, f)
	})
}

// FileHeaders are what a package's file is served with: an SVG may not run anything even opened by itself, and a
// file asked for at the package's current rev never changes.
func FileHeaders(w http.ResponseWriter, name string, immutable bool) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.HasSuffix(name, ".svg") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	if immutable {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	}
}
