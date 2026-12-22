package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	clientTimeout     = 15 * time.Second
	maxResponseBytes  = 4 << 20
	maxListPages      = 8
	maxListNodesTotal = 400
	maxSheetsPerDoc   = 8
	maxSheetRange     = "A1:Z200"
	maxBitableTables  = 8
	maxBitableRows    = 100
)

// APIError is an error returned by the public Feishu Open Platform API.
type APIError struct {
	HTTPStatus int
	Code       int
	Msg        string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("feishu api error (http=%d code=%d)", e.HTTPStatus, e.Code)
}

// IsAuthExpired reports whether the API rejected the user_access_token as missing, invalid, or expired.
func (e *APIError) IsAuthExpired() bool {
	if e == nil {
		return false
	}
	if e.HTTPStatus == http.StatusUnauthorized {
		return true
	}
	switch e.Code {
	case 99991661, 99991663, 99991664, 99991668, 99991677:
		return true
	}
	return false
}

// WikiNode is one node returned by Feishu Open Platform wiki/v2 APIs.
type WikiNode struct {
	SpaceID         string `json:"space_id"`
	NodeToken       string `json:"node_token"`
	ObjToken        string `json:"obj_token"`
	ObjType         string `json:"obj_type"`
	ParentNodeToken string `json:"parent_node_token"`
	NodeType        string `json:"node_type"` // "origin" | "shortcut"
	OriginNodeToken string `json:"origin_node_token"`
	OriginSpaceID   string `json:"origin_space_id"`
	HasChild        bool   `json:"has_child"`
	Title           string `json:"title"`
}

// Client is a strictly read-only HTTP GET client for the public Feishu Open Platform API.
// It never constructs POST, PUT, PATCH, or DELETE requests, never calls global search APIs,
// and never follows redirects.
type Client struct {
	http *http.Client
}

// NewClient constructs a strictly read-only Open Platform client.
func NewClient(hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{
			Timeout: clientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Client{http: hc}
}

// getJSON performs a strictly read-only HTTP GET against apiBase+path using bearerToken.
func (c *Client) getJSON(ctx context.Context, apiBase, bearerToken, path string, out any) error {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://open.feishu.cn"
	}
	if strings.TrimSpace(bearerToken) == "" {
		return &APIError{HTTPStatus: http.StatusUnauthorized, Code: 99991661, Msg: "missing token"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		if resp.StatusCode >= 400 {
			return &APIError{HTTPStatus: resp.StatusCode, Msg: http.StatusText(resp.StatusCode)}
		}
		return err
	}
	if resp.StatusCode >= 400 || env.Code != 0 {
		return &APIError{HTTPStatus: resp.StatusCode, Code: env.Code, Msg: strings.TrimSpace(env.Msg)}
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return err
		}
	}
	return nil
}

// GetWikiNode calls GET /open-apis/wiki/v2/spaces/get_node?token=<nodeToken>.
func (c *Client) GetWikiNode(ctx context.Context, apiBase, token, nodeToken string) (WikiNode, error) {
	var data struct {
		Node WikiNode `json:"node"`
	}
	if err := c.getJSON(ctx, apiBase, token, "/open-apis/wiki/v2/spaces/get_node?token="+url.QueryEscape(nodeToken), &data); err != nil {
		return WikiNode{}, err
	}
	data.Node.SpaceID = strings.TrimSpace(data.Node.SpaceID)
	data.Node.NodeToken = strings.TrimSpace(data.Node.NodeToken)
	data.Node.ObjToken = strings.TrimSpace(data.Node.ObjToken)
	data.Node.ObjType = strings.ToLower(strings.TrimSpace(data.Node.ObjType))
	data.Node.ParentNodeToken = strings.TrimSpace(data.Node.ParentNodeToken)
	data.Node.NodeType = strings.ToLower(strings.TrimSpace(data.Node.NodeType))
	data.Node.OriginNodeToken = strings.TrimSpace(data.Node.OriginNodeToken)
	data.Node.OriginSpaceID = strings.TrimSpace(data.Node.OriginSpaceID)
	data.Node.Title = strings.TrimSpace(data.Node.Title)
	return data.Node, nil
}

// ListWikiNodes calls GET /open-apis/wiki/v2/spaces/<spaceID>/nodes (with optional parent_node_token).
func (c *Client) ListWikiNodes(ctx context.Context, apiBase, token, spaceID, parentNodeToken string) ([]WikiNode, error) {
	var all []WikiNode
	pageToken := ""
	for page := 0; page < maxListPages && len(all) < maxListNodesTotal; page++ {
		q := url.Values{}
		q.Set("page_size", "50")
		if parentNodeToken != "" {
			q.Set("parent_node_token", parentNodeToken)
		}
		if pageToken != "" {
			q.Set("page_token", pageToken)
		}
		path := "/open-apis/wiki/v2/spaces/" + url.PathEscape(spaceID) + "/nodes?" + q.Encode()
		var data struct {
			Items     []WikiNode `json:"items"`
			HasMore   bool       `json:"has_more"`
			PageToken string     `json:"page_token"`
		}
		if err := c.getJSON(ctx, apiBase, token, path, &data); err != nil {
			return nil, err
		}
		for _, n := range data.Items {
			n.SpaceID = strings.TrimSpace(n.SpaceID)
			if n.SpaceID == "" {
				n.SpaceID = spaceID
			}
			n.NodeToken = strings.TrimSpace(n.NodeToken)
			n.ObjToken = strings.TrimSpace(n.ObjToken)
			n.ObjType = strings.ToLower(strings.TrimSpace(n.ObjType))
			n.ParentNodeToken = strings.TrimSpace(n.ParentNodeToken)
			n.NodeType = strings.ToLower(strings.TrimSpace(n.NodeType))
			n.OriginNodeToken = strings.TrimSpace(n.OriginNodeToken)
			n.OriginSpaceID = strings.TrimSpace(n.OriginSpaceID)
			n.Title = strings.TrimSpace(n.Title)
			all = append(all, n)
			if len(all) >= maxListNodesTotal {
				break
			}
		}
		if !data.HasMore || strings.TrimSpace(data.PageToken) == "" {
			break
		}
		pageToken = strings.TrimSpace(data.PageToken)
	}
	return all, nil
}

// ReadDocx reads title + raw text of a docx document without following embedded links or external references.
func (c *Client) ReadDocx(ctx context.Context, apiBase, token, docToken string) (title, content string, err error) {
	var meta struct {
		Document struct {
			Title string `json:"title"`
		} `json:"document"`
	}
	metaErr := c.getJSON(ctx, apiBase, token, "/open-apis/docx/v1/documents/"+url.PathEscape(docToken), &meta)
	if isAuthExpired(metaErr) {
		return "", "", metaErr
	}
	title = strings.TrimSpace(meta.Document.Title)

	var raw struct {
		Content string `json:"content"`
	}
	if err := c.getJSON(ctx, apiBase, token, "/open-apis/docx/v1/documents/"+url.PathEscape(docToken)+"/raw_content", &raw); err != nil {
		return title, "", err
	}
	return title, raw.Content, nil
}

// ReadSheet reads title + bounded cell values of a Feishu spreadsheet (GET only).
func (c *Client) ReadSheet(ctx context.Context, apiBase, token, sheetToken string) (title, content string, err error) {
	var meta struct {
		Spreadsheet struct {
			Title string `json:"title"`
		} `json:"spreadsheet"`
	}
	metaErr := c.getJSON(ctx, apiBase, token, "/open-apis/sheets/v3/spreadsheets/"+url.PathEscape(sheetToken), &meta)
	if isAuthExpired(metaErr) {
		return "", "", metaErr
	}
	title = strings.TrimSpace(meta.Spreadsheet.Title)

	var list struct {
		Sheets []struct {
			SheetID      string `json:"sheet_id"`
			Title        string `json:"title"`
			ResourceType string `json:"resource_type"`
		} `json:"sheets"`
	}
	if err := c.getJSON(ctx, apiBase, token, "/open-apis/sheets/v3/spreadsheets/"+url.PathEscape(sheetToken)+"/sheets/query", &list); err != nil {
		return title, "", err
	}
	var b strings.Builder
	count := 0
	for _, sh := range list.Sheets {
		if sh.ResourceType != "" && sh.ResourceType != "sheet" {
			continue
		}
		if count >= maxSheetsPerDoc {
			break
		}
		count++
		var vals struct {
			ValueRange struct {
				Values [][]any `json:"values"`
			} `json:"valueRange"`
		}
		path := "/open-apis/sheets/v2/spreadsheets/" + url.PathEscape(sheetToken) + "/values/" + url.PathEscape(sh.SheetID) + "!" + maxSheetRange + "?valueRenderOption=ToString"
		if err := c.getJSON(ctx, apiBase, token, path, &vals); err != nil {
			return title, "", err
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		heading := strings.TrimSpace(sh.Title)
		if heading == "" {
			heading = sh.SheetID
		}
		b.WriteString("## " + heading + "\n")
		for _, row := range vals.ValueRange.Values {
			cells := make([]string, 0, len(row))
			nonEmpty := false
			for _, cell := range row {
				s := strings.TrimSpace(formatCell(cell))
				if s != "" {
					nonEmpty = true
				}
				cells = append(cells, s)
			}
			if nonEmpty {
				b.WriteString(strings.Join(cells, " | ") + "\n")
			}
		}
		if b.Len() > MaxDocRunes*4 {
			break
		}
	}
	return title, b.String(), nil
}

// ReadBitable reads app title + bounded tables/records of a Feishu Bitable using strictly HTTP GET endpoints.
func (c *Client) ReadBitable(ctx context.Context, apiBase, token, appToken string) (title, content string, err error) {
	var meta struct {
		App struct {
			Name string `json:"name"`
		} `json:"app"`
	}
	metaErr := c.getJSON(ctx, apiBase, token, "/open-apis/bitable/v1/apps/"+url.PathEscape(appToken), &meta)
	if isAuthExpired(metaErr) {
		return "", "", metaErr
	}
	title = strings.TrimSpace(meta.App.Name)

	var tables struct {
		Items []struct {
			TableID string `json:"table_id"`
			Name    string `json:"name"`
		} `json:"items"`
	}
	base := "/open-apis/bitable/v1/apps/" + url.PathEscape(appToken) + "/tables"
	if err := c.getJSON(ctx, apiBase, token, base+"?page_size=20", &tables); err != nil {
		return title, "", err
	}
	var b strings.Builder
	for i, tbl := range tables.Items {
		if i >= maxBitableTables {
			break
		}
		var recs struct {
			Items []struct {
				Fields map[string]json.RawMessage `json:"fields"`
			} `json:"items"`
		}
		path := fmt.Sprintf("%s/%s/records?page_size=%d", base, url.PathEscape(tbl.TableID), maxBitableRows)
		if err := c.getJSON(ctx, apiBase, token, path, &recs); err != nil {
			return title, "", err
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		heading := strings.TrimSpace(tbl.Name)
		if heading == "" {
			heading = tbl.TableID
		}
		b.WriteString("## " + heading + "\n")
		for _, rec := range recs.Items {
			keys := make([]string, 0, len(rec.Fields))
			for k := range rec.Fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				var v any
				if json.Unmarshal(rec.Fields[k], &v) == nil {
					if s := strings.TrimSpace(formatCell(v)); s != "" {
						parts = append(parts, k+": "+s)
					}
				}
			}
			if len(parts) > 0 {
				b.WriteString("- " + strings.Join(parts, "; ") + "\n")
			}
		}
		if b.Len() > MaxDocRunes*4 {
			break
		}
	}
	return title, b.String(), nil
}

func isAuthExpired(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.IsAuthExpired()
}

func formatCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(formatCell(item)); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		if t, ok := x["text"].(string); ok {
			return t
		}
		if n, ok := x["name"].(string); ok {
			return n
		}
		raw, _ := json.Marshal(x)
		return string(raw)
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}
