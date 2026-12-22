package docs

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

const (
	// OwnerScopeSettings is the hub-verified caller_scope value used exclusively by owner-only settings routes.
	OwnerScopeSettings = "owner:settings"
	// ToolOwnerSpaces is the unlisted connector tool for listing visible Wiki spaces in owner settings.
	ToolOwnerSpaces = "feishudocs_owner_spaces"
	// ToolOwnerCheck is the unlisted connector tool for validating a pasted Feishu document link in owner settings.
	ToolOwnerCheck = "feishudocs_owner_check"

	maxOwnerSpacesPages = 5
)

// OwnerSpaceItem is one Wiki space returned by ToolOwnerSpaces.
type OwnerSpaceItem struct {
	SpaceID     string `json:"space_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// OwnerSpacesResult is the JSON payload returned by ToolOwnerSpaces.
type OwnerSpacesResult struct {
	Spaces        []OwnerSpaceItem `json:"spaces"`
	MissingScopes []string         `json:"missing_scopes,omitempty"`
	AuthReady     bool             `json:"auth_ready"`
	Reason        string           `json:"reason,omitempty"`
}

// OwnerCheckRequest is the args payload accepted by ToolOwnerCheck.
type OwnerCheckRequest struct {
	URL     string `json:"url,omitempty"`
	Token   string `json:"token,omitempty"`
	ObjType string `json:"obj_type,omitempty"`
}

// OwnerCheckResult is the JSON payload returned by ToolOwnerCheck.
type OwnerCheckResult struct {
	OK            bool     `json:"ok"`
	Kind          string   `json:"kind,omitempty"`
	Token         string   `json:"token,omitempty"`
	ObjType       string   `json:"obj_type,omitempty"`
	ObjToken      string   `json:"obj_token,omitempty"`
	SpaceID       string   `json:"space_id,omitempty"`
	Title         string   `json:"title,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	MissingScopes []string `json:"missing_scopes,omitempty"`
}

func isScopeAPIError(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Code == 99991672 || apiErr.Code == 99991679)
}

func requiredScopesForTargetKind(kind string) []string {
	switch kind {
	case "wiki":
		return []string{"wiki:node:read"}
	case "docx":
		return []string{"docx:document:readonly"}
	case "sheet":
		return []string{"sheets:spreadsheet:read"}
	case "bitable":
		return []string{"base:table:read", "base:record:retrieve"}
	default:
		return []string{"wiki:node:read"}
	}
}

// CallOwnerValidation handles the two unlisted owner-only settings validation tools.
// Any call whose hub-verified CallerScope is not OwnerScopeSettings is refused with ErrNotFound.
func (s *Service) CallOwnerValidation(ctx context.Context, req CallRequest) (out string, err error) {
	defer func() {
		if recover() != nil {
			out, err = "", errors.New(ErrNotFound)
		}
	}()
	if req.CallerScope != OwnerScopeSettings {
		return "", errors.New(ErrNotFound)
	}
	if strings.TrimSpace(req.BearerToken) == "" {
		return "", errors.New(ErrAuthExpiredTag)
	}
	switch req.Name {
	case ToolOwnerSpaces:
		res, err := s.ownerListSpaces(ctx, req.APIBase, req.BearerToken)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(res)
		return string(b), err
	case ToolOwnerCheck:
		var in OwnerCheckRequest
		if len(req.Args) > 0 && string(req.Args) != "null" {
			if err := json.Unmarshal(req.Args, &in); err != nil {
				return "", errors.New("invalid request")
			}
		}
		res, err := s.ownerCheckLink(ctx, req.APIBase, req.BearerToken, in)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(res)
		return string(b), err
	default:
		return "", errors.New(ErrNotFound)
	}
}

func (s *Service) ownerListSpaces(ctx context.Context, apiBase, token string) (OwnerSpacesResult, error) {
	spaces := []OwnerSpaceItem{}
	pageToken := ""
	for page := 0; page < maxOwnerSpacesPages; page++ {
		path := "/open-apis/wiki/v2/spaces?page_size=50"
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}
		var data struct {
			Items []struct {
				SpaceID     string `json:"space_id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"items"`
			HasMore   bool   `json:"has_more"`
			PageToken string `json:"page_token"`
		}
		if err := s.client.getJSON(ctx, apiBase, token, path, &data); err != nil {
			if isAuthExpired(err) {
				return OwnerSpacesResult{}, errors.New(ErrAuthExpiredTag)
			}
			if isScopeAPIError(err) {
				return OwnerSpacesResult{
					Spaces:        []OwnerSpaceItem{},
					MissingScopes: []string{"wiki:space:retrieve"},
					AuthReady:     false,
					Reason:        "missing required Feishu read scope: wiki:space:retrieve",
				}, nil
			}
			return OwnerSpacesResult{}, errors.New("could not list Feishu Wiki spaces")
		}
		for _, it := range data.Items {
			id := strings.TrimSpace(it.SpaceID)
			if id == "" {
				continue
			}
			spaces = append(spaces, OwnerSpaceItem{
				SpaceID:     id,
				Name:        strings.TrimSpace(it.Name),
				Description: strings.TrimSpace(it.Description),
			})
		}
		if !data.HasMore || strings.TrimSpace(data.PageToken) == "" {
			break
		}
		pageToken = strings.TrimSpace(data.PageToken)
	}
	return OwnerSpacesResult{Spaces: spaces, AuthReady: true}, nil
}

func (s *Service) ownerCheckLink(ctx context.Context, apiBase, token string, in OwnerCheckRequest) (OwnerCheckResult, error) {
	rawTarget := strings.TrimSpace(in.URL)
	hint := in.ObjType
	if rawTarget == "" {
		rawTarget = strings.TrimSpace(in.Token)
	}
	kind, tok, ok := ParseTarget(rawTarget, hint)
	if !ok || kind == "" {
		return OwnerCheckResult{
			OK:     false,
			Reason: "unsupported or invalid Feishu document link or token",
		}, nil
	}

	out := OwnerCheckResult{Kind: kind, Token: tok}
	var err error
	switch kind {
	case "wiki":
		var node WikiNode
		node, err = s.client.GetWikiNode(ctx, apiBase, token, tok)
		if err == nil {
			out.SpaceID = node.SpaceID
			out.ObjType = node.ObjType
			out.ObjToken = node.ObjToken
			out.Title = node.Title
		}
	case "docx":
		var meta struct {
			Document struct {
				Title string `json:"title"`
			} `json:"document"`
		}
		err = s.client.getJSON(ctx, apiBase, token, "/open-apis/docx/v1/documents/"+url.PathEscape(tok), &meta)
		out.ObjType = "docx"
		out.ObjToken = tok
		out.Title = strings.TrimSpace(meta.Document.Title)
	case "sheet":
		var meta struct {
			Spreadsheet struct {
				Title string `json:"title"`
			} `json:"spreadsheet"`
		}
		err = s.client.getJSON(ctx, apiBase, token, "/open-apis/sheets/v3/spreadsheets/"+url.PathEscape(tok), &meta)
		out.ObjType = "sheet"
		out.ObjToken = tok
		out.Title = strings.TrimSpace(meta.Spreadsheet.Title)
	case "bitable":
		var meta struct {
			App struct {
				Name string `json:"name"`
			} `json:"app"`
		}
		err = s.client.getJSON(ctx, apiBase, token, "/open-apis/bitable/v1/apps/"+url.PathEscape(tok), &meta)
		out.ObjType = "bitable"
		out.ObjToken = tok
		out.Title = strings.TrimSpace(meta.App.Name)
	default:
		return OwnerCheckResult{OK: false, Reason: "unsupported document type"}, nil
	}
	if err != nil {
		if isAuthExpired(err) {
			return OwnerCheckResult{}, errors.New(ErrAuthExpiredTag)
		}
		out.OK = false
		if isScopeAPIError(err) {
			req := requiredScopesForTargetKind(kind)
			out.MissingScopes = req
			out.Reason = "missing required Feishu read scope: " + strings.Join(req, ", ")
		} else {
			out.Reason = "document is not readable with the owner's Feishu authorization"
		}
		return out, nil
	}
	out.OK = true
	return out, nil
}
