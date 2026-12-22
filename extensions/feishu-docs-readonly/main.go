// Command feishu-docs-readonly runs the read-only Feishu Wiki and cloud documents Persona extension over stdio RPC.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/nwverse/persona-extensions/extensions/feishu-docs-readonly/internal/docs"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

var about = func() (m struct{ ID, Version string }) {
	_ = json.Unmarshal(manifest, &m)
	return m
}()

const connectorID = "feishudocs"

// Tool describes one read-only connector tool returned by connector.tools.list.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

var readOnlyTools = []Tool{
	{
		Name:        "feishudocs_list",
		Description: "List Feishu Wiki nodes and standalone documents whitelisted for this group chat. Scope is determined strictly server-side.",
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"parent_node_token": map[string]any{
					"type":        "string",
					"description": "Optional wiki node token within the group's allowed scope to list direct children of.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     100,
					"description": "Maximum number of entries to return.",
				},
			},
		},
	},
	{
		Name:        "feishudocs_search",
		Description: "Search titles and cached text strictly within this group chat's whitelisted Feishu Wiki trees and standalone documents.",
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"minLength":   1,
					"description": "Search keywords.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     20,
					"description": "Maximum number of search hits to return (default 10).",
				},
			},
		},
	},
	{
		Name:        "feishudocs_read",
		Description: "Read one Feishu Wiki node or standalone cloud document (docx, sheet, bitable) that belongs to this group chat's whitelist. Output is truncated at 16,000 characters and wrapped in an untrusted-doc boundary.",
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"token"},
			"properties": map[string]any{
				"token": map[string]any{
					"type":        "string",
					"minLength":   1,
					"description": "Wiki node token, document token, or public Feishu document URL within this group's whitelist.",
				},
				"obj_type": map[string]any{
					"type":        "string",
					"enum":        []string{"wiki", "docx", "sheet", "bitable"},
					"description": "Optional document type hint.",
				},
			},
		},
	},
	{
		Name:        docs.ToolOwnerSpaces,
		Description: "Unlisted owner-only settings validation helper: list visible Feishu Wiki spaces.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false},
	},
	{
		Name:        docs.ToolOwnerCheck,
		Description: "Unlisted owner-only settings validation helper: check readability of a pasted Feishu document link.",
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"url":      map[string]any{"type": "string"},
				"token":    map[string]any{"type": "string"},
				"obj_type": map[string]any{"type": "string"},
			},
		},
	},
}

type app struct {
	svc *docs.Service
}

func newApp(svc *docs.Service) *app {
	if svc == nil {
		svc = docs.NewService(nil)
	}
	return &app{svc: svc}
}

func program(a *app) ext.Program {
	return ext.Program{
		ID:         about.ID,
		Version:    about.Version,
		Manifest:   manifest,
		Init:       a.init,
		Namespaces: map[string]ext.Handler{"connector": a.connector},
	}
}

func (a *app) init(_ context.Context, _ *ext.Init, _ *ext.Hub) (map[string]any, error) {
	return nil, nil
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (resp any, err error) {
	defer func() {
		if recover() != nil {
			resp, err = nil, &ext.Error{Code: "failed", Message: docs.ErrNotFound}
		}
	}()
	var p struct {
		Contribution      string          `json:"contribution"`
		Name              string          `json:"name"`
		Args              json.RawMessage `json:"args"`
		CallerScope       string          `json:"caller_scope"`
		CallerTurn        string          `json:"caller_turn"`
		CallerScopePolicy json.RawMessage `json:"caller_scope_policy"`
		CallerBearerToken string          `json:"caller_bearer_token"`
		CallerAPIBase     string          `json:"caller_api_base"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
	}
	if p.Contribution != "" && p.Contribution != connectorID {
		return nil, ext.NoContribution(p.Contribution)
	}
	switch method {
	case "status":
		return map[string]any{"state": "ok", "account": "owner-scoped-readonly"}, nil
	case "tools.list":
		return map[string]any{"tools": readOnlyTools}, nil
	case "tools.call":
		req := docs.CallRequest{
			Name:        p.Name,
			Args:        p.Args,
			CallerScope: p.CallerScope,
			CallerTurn:  p.CallerTurn,
			PolicyRaw:   p.CallerScopePolicy,
			BearerToken: p.CallerBearerToken,
			APIBase:     p.CallerAPIBase,
		}
		var text string
		var err error
		if p.Name == docs.ToolOwnerSpaces || p.Name == docs.ToolOwnerCheck {
			text, err = a.svc.CallOwnerValidation(ctx, req)
		} else {
			text, err = a.svc.Call(ctx, req)
		}
		if err != nil {
			return nil, &ext.Error{Code: "failed", Message: err.Error()}
		}
		return map[string]any{"text": text}, nil
	default:
		return nil, ext.UnknownMethod("connector." + method)
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] != "manifest" {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(about.Version)
			return
		default:
			fmt.Fprintln(os.Stderr, "usage: feishu-docs-readonly [version|manifest]: started by the Persona hub over stdin / stdout")
			os.Exit(2)
		}
	}
	log.SetFlags(0)
	ext.Main(program(newApp(nil)))
}
