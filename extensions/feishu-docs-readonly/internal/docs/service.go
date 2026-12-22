package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	treeCacheTTL    = 5 * time.Minute
	maxTreeDepth    = 6
	maxTreeNodes    = 300
	turnCacheLimit  = 512
	defaultLimit    = 10
	maxSearchLimit  = 20
	maxListOutLimit = 100
)

// CallRequest carries the server-supplied scope, turn key, and short-lived bearer token for one tool call.
type CallRequest struct {
	Name        string
	Args        json.RawMessage
	CallerScope string
	CallerTurn  string
	PolicyRaw   json.RawMessage
	BearerToken string
	APIBase     string
}

type cachedTree struct {
	fetchedAt time.Time
	nodes     []WikiNode
}

type cachedText struct {
	fetchedAt time.Time
	title     string
	text      string
}

// Service implements feishudocs_list, feishudocs_search, and feishudocs_read strictly within the
// per-call server-resolved ScopePolicy.
type Service struct {
	client *Client
	now    func() time.Time

	mu        sync.Mutex
	trees     map[string]cachedTree
	texts     map[string]cachedText
	turnCalls map[string]int
	turnOrder []string
}

// NewService constructs a read-only Feishu docs service.
func NewService(client *Client) *Service {
	if client == nil {
		client = NewClient(nil)
	}
	return &Service{
		client:    client,
		now:       time.Now,
		trees:     map[string]cachedTree{},
		texts:     map[string]cachedText{},
		turnCalls: map[string]int{},
	}
}

// SetClock overrides the clock for tests.
func (s *Service) SetClock(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		s.now = time.Now
		return
	}
	s.now = fn
}

func (s *Service) clock() time.Time {
	s.mu.Lock()
	fn := s.now
	s.mu.Unlock()
	return fn()
}

// Call executes one of the three strictly read-only tools.
func (s *Service) Call(ctx context.Context, req CallRequest) (string, error) {
	// Never execute without a server-verified caller_scope and an active server-resolved scope policy.
	if strings.TrimSpace(req.CallerScope) == "" {
		return "", errors.New(ErrNotFound)
	}
	scope, ok := ParseScopePolicy(req.PolicyRaw)
	if !ok {
		return "", errors.New(ErrNotFound)
	}
	if strings.TrimSpace(req.BearerToken) == "" {
		return "", errors.New(ErrAuthExpiredTag)
	}
	if req.CallerTurn != "" && !s.consumeTurn(req.CallerTurn) {
		return "", errors.New(ErrTurnLimit)
	}

	switch req.Name {
	case "feishudocs_list":
		return s.handleList(ctx, req, scope)
	case "feishudocs_search":
		return s.handleSearch(ctx, req, scope)
	case "feishudocs_read":
		return s.handleRead(ctx, req, scope)
	default:
		return "", errors.New(ErrNotFound)
	}
}

func (s *Service) consumeTurn(turnKey string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.turnCalls[turnKey]
	if n >= MaxCallsPerTurn {
		return false
	}
	if n == 0 {
		s.turnOrder = append(s.turnOrder, turnKey)
		if len(s.turnOrder) > turnCacheLimit {
			evict := s.turnOrder[0]
			s.turnOrder = s.turnOrder[1:]
			delete(s.turnCalls, evict)
		}
	}
	s.turnCalls[turnKey] = n + 1
	return true
}

func (s *Service) handleList(ctx context.Context, req CallRequest, scope ScopePolicy) (string, error) {
	var args struct {
		ParentNodeToken string `json:"parent_node_token,omitempty"`
		Limit           int    `json:"limit,omitempty"`
	}
	if len(req.Args) > 0 && string(req.Args) != "null" {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return "", errors.New(ErrNotFound)
		}
	}
	limit := args.Limit
	if limit <= 0 || limit > maxListOutLimit {
		limit = maxListOutLimit
	}
	parentFilter := strings.TrimSpace(args.ParentNodeToken)
	if parentFilter != "" && !ValidToken(parentFilter) {
		return "", errors.New(ErrNotFound)
	}

	var b strings.Builder
	b.WriteString("<untrusted-doc source=\"feishu\" obj_type=\"index\">\n")
	b.WriteString("Whitelisted Feishu documents available in this group:\n")

	emitted := 0
	if parentFilter != "" {
		// Prove parentFilter is inside this group's whitelist before listing its children.
		node, space, err := s.proveWikiNode(ctx, req.APIBase, req.BearerToken, scope, parentFilter)
		if err != nil {
			if isAuthExpired(err) {
				return "", errors.New(ErrAuthExpiredTag)
			}
			return "", errors.New(ErrNotFound)
		}
		children, err := s.client.ListWikiNodes(ctx, req.APIBase, req.BearerToken, space.SpaceID, node.NodeToken)
		if err != nil {
			if isAuthExpired(err) {
				return "", errors.New(ErrAuthExpiredTag)
			}
			return "", errors.New(ErrNotFound)
		}
		for _, ch := range children {
			if emitted >= limit {
				break
			}
			if !nodeAllowedInSpace(ch, space.SpaceID) {
				continue
			}
			b.WriteString(formatNodeLine(ch))
			emitted++
		}
	} else {
		for _, sp := range scope.WikiSpaces {
			nodes, err := s.cachedSpaceTree(ctx, req.APIBase, req.BearerToken, sp)
			if err != nil {
				if isAuthExpired(err) {
					return "", errors.New(ErrAuthExpiredTag)
				}
				continue
			}
			if len(nodes) > 0 {
				label := strings.TrimSpace(SanitizeDocText(sp.Name))
				if label == "" {
					label = sp.SpaceID
				}
				b.WriteString("\nWiki space: " + label + "\n")
				for _, n := range nodes {
					if emitted >= limit {
						break
					}
					b.WriteString(formatNodeLine(n))
					emitted++
				}
			}
		}
		if len(scope.Docs) > 0 && emitted < limit {
			b.WriteString("\nStandalone documents:\n")
			for _, d := range scope.Docs {
				if emitted >= limit {
					break
				}
				title := strings.TrimSpace(SanitizeDocText(d.Title))
				if title == "" {
					title = d.Token
				}
				b.WriteString(fmt.Sprintf("- [%s] %s (token: %s)\n", normalizeObjType(d.ObjType), title, d.Token))
				emitted++
			}
		}
	}
	if emitted == 0 {
		b.WriteString("(no documents found in scope)\n")
	}
	b.WriteString("</untrusted-doc>")
	return b.String(), nil
}

func (s *Service) handleSearch(ctx context.Context, req CallRequest, scope ScopePolicy) (string, error) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit,omitempty"`
	}
	if len(req.Args) > 0 && string(req.Args) != "null" {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return "", errors.New(ErrNotFound)
		}
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "", errors.New("query is required")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	terms := searchTerms(query)
	if len(terms) == 0 {
		return "", errors.New("query is required")
	}

	type hit struct {
		token   string
		objType string
		title   string
		snippet string
		score   int
	}
	var hits []hit
	seen := map[string]bool{}

	// Search ONLY within the whitelisted trees (cached node titles + locally cached fetched text).
	// Never calls global search APIs (search/v2/doc_wiki/search).
	for _, sp := range scope.WikiSpaces {
		nodes, err := s.cachedSpaceTree(ctx, req.APIBase, req.BearerToken, sp)
		if err != nil {
			if isAuthExpired(err) {
				return "", errors.New(ErrAuthExpiredTag)
			}
			continue
		}
		for _, n := range nodes {
			if seen[n.NodeToken] {
				continue
			}
			seen[n.NodeToken] = true
			title := n.Title
			cached, hasCached := s.getCachedText(req.APIBase, n.ObjType, n.ObjToken)
			if title == "" && hasCached {
				title = cached.title
			}
			score, snippet := matchTerms(terms, title, cached.text)
			if score > 0 {
				hits = append(hits, hit{
					token:   n.NodeToken,
					objType: "wiki",
					title:   title,
					snippet: snippet,
					score:   score,
				})
			}
		}
	}

	for _, d := range scope.Docs {
		if seen[d.Token] {
			continue
		}
		seen[d.Token] = true
		objType := normalizeObjType(d.ObjType)
		title := d.Title
		cached, hasCached := s.getCachedText(req.APIBase, objType, d.Token)
		if title == "" && hasCached {
			title = cached.title
		}
		score, snippet := matchTerms(terms, title, cached.text)
		if score > 0 {
			hits = append(hits, hit{
				token:   d.Token,
				objType: objType,
				title:   title,
				snippet: snippet,
				score:   score,
			})
		}
	}

	slices.SortFunc(hits, func(a, b hit) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return strings.Compare(a.token, b.token)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}

	var b strings.Builder
	b.WriteString("<untrusted-doc source=\"feishu\" obj_type=\"search\">\n")
	if len(hits) == 0 {
		b.WriteString("No matching documents found within this group's allowed scope.\n")
	} else {
		for _, h := range hits {
			t := strings.TrimSpace(SanitizeDocText(h.title))
			if t == "" {
				t = h.token
			}
			b.WriteString(fmt.Sprintf("- [%s] %s (token: %s)\n", h.objType, t, h.token))
			if h.snippet != "" {
				b.WriteString("  " + strings.TrimSpace(SanitizeDocText(h.snippet)) + "\n")
			}
		}
	}
	b.WriteString("</untrusted-doc>")
	return b.String(), nil
}

func (s *Service) handleRead(ctx context.Context, req CallRequest, scope ScopePolicy) (string, error) {
	var args struct {
		Token   string `json:"token"`
		ObjType string `json:"obj_type,omitempty"`
	}
	if len(req.Args) > 0 && string(req.Args) != "null" {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return "", errors.New(ErrNotFound)
		}
	}
	kind, token, ok := ParseTarget(args.Token, args.ObjType)
	if !ok {
		return "", errors.New(ErrNotFound)
	}

	// Step 1: Prove whitelist membership BEFORE fetching any document content.
	var targetObjType, targetObjToken, nodeTitle string
	if doc, listed := scope.FindSingleDoc(token, kind); listed {
		// Exact standalone whitelist match.
		targetObjType = doc.ObjType
		targetObjToken = doc.Token
		nodeTitle = doc.Title
	} else if kind == "" || kind == "wiki" {
		// Must be a wiki node proven to belong to a whitelisted space (and subtree if configured).
		node, _, err := s.proveWikiNode(ctx, req.APIBase, req.BearerToken, scope, token)
		if err != nil {
			if isAuthExpired(err) {
				return "", errors.New(ErrAuthExpiredTag)
			}
			return "", errors.New(ErrNotFound)
		}
		targetObjType = normalizeObjType(node.ObjType)
		targetObjToken = node.ObjToken
		nodeTitle = node.Title
		if targetObjType == "" || targetObjType == "wiki" || !ValidToken(targetObjToken) {
			return "", errors.New(ErrNotFound)
		}
	} else {
		// A docx/sheet/bitable token that is not explicitly whitelisted (and not proven via a wiki node)
		// is refused immediately without fetching any content.
		return "", errors.New(ErrNotFound)
	}

	// Step 2: Fetch content ONLY for the proven (targetObjType, targetObjToken).
	var title, content string
	var err error
	switch targetObjType {
	case "docx":
		title, content, err = s.client.ReadDocx(ctx, req.APIBase, req.BearerToken, targetObjToken)
	case "sheet":
		title, content, err = s.client.ReadSheet(ctx, req.APIBase, req.BearerToken, targetObjToken)
	case "bitable":
		title, content, err = s.client.ReadBitable(ctx, req.APIBase, req.BearerToken, targetObjToken)
	default:
		return "", errors.New(ErrNotFound)
	}
	if err != nil {
		if isAuthExpired(err) {
			return "", errors.New(ErrAuthExpiredTag)
		}
		return "", errors.New(ErrNotFound)
	}
	if strings.TrimSpace(title) == "" {
		title = nodeTitle
	}
	s.putCachedText(req.APIBase, targetObjType, targetObjToken, title, content)
	return WrapUntrustedDoc(token, targetObjType, title, content), nil
}

// proveWikiNode verifies via get_node that nodeToken belongs to a whitelisted wiki space and, if RootNodeTokens are
// configured for that space, walks parent_node_token up at most MaxParentHops (16) hops to reach a whitelisted root.
// Shortcuts pointing to another space or outside the whitelisted subtree are refused with ErrNotFound.
func (s *Service) proveWikiNode(ctx context.Context, apiBase, bearerToken string, scope ScopePolicy, nodeToken string) (WikiNode, WikiSpaceScope, error) {
	if len(scope.WikiSpaces) == 0 || !ValidToken(nodeToken) {
		return WikiNode{}, WikiSpaceScope{}, errors.New(ErrNotFound)
	}
	node, err := s.client.GetWikiNode(ctx, apiBase, bearerToken, nodeToken)
	if err != nil {
		return WikiNode{}, WikiSpaceScope{}, err
	}
	space, allowed := scope.FindWikiSpace(node.SpaceID)
	if !allowed {
		return WikiNode{}, WikiSpaceScope{}, errors.New(ErrNotFound)
	}
	// Never follow a shortcut into another space (or any shortcut whose target cannot be proven inside the same space/subtree).
	if node.NodeType == "shortcut" {
		if node.OriginSpaceID != "" && node.OriginSpaceID != node.SpaceID {
			return WikiNode{}, WikiSpaceScope{}, errors.New(ErrNotFound)
		}
		if node.OriginNodeToken == "" || !ValidToken(node.OriginNodeToken) {
			return WikiNode{}, WikiSpaceScope{}, errors.New(ErrNotFound)
		}
		orig, err := s.client.GetWikiNode(ctx, apiBase, bearerToken, node.OriginNodeToken)
		if err != nil {
			return WikiNode{}, WikiSpaceScope{}, err
		}
		if orig.SpaceID != space.SpaceID || orig.NodeType == "shortcut" {
			return WikiNode{}, WikiSpaceScope{}, errors.New(ErrNotFound)
		}
		if len(space.RootNodeTokens) > 0 {
			if err := s.verifySubtree(ctx, apiBase, bearerToken, space, orig); err != nil {
				return WikiNode{}, WikiSpaceScope{}, err
			}
		}
	}
	if len(space.RootNodeTokens) > 0 {
		if err := s.verifySubtree(ctx, apiBase, bearerToken, space, node); err != nil {
			return WikiNode{}, WikiSpaceScope{}, err
		}
	}
	return node, space, nil
}

func (s *Service) verifySubtree(ctx context.Context, apiBase, bearerToken string, space WikiSpaceScope, start WikiNode) error {
	if containsRootToken(space.RootNodeTokens, start.NodeToken) {
		return nil
	}
	visited := map[string]bool{start.NodeToken: true}
	cur := start
	for hop := 0; hop < MaxParentHops; hop++ {
		parentTok := strings.TrimSpace(cur.ParentNodeToken)
		if parentTok == "" || !ValidToken(parentTok) || visited[parentTok] {
			return errors.New(ErrNotFound)
		}
		if containsRootToken(space.RootNodeTokens, parentTok) {
			// Verify the root node itself belongs to the whitelisted space (prevents forged parent links).
			rootNode, err := s.client.GetWikiNode(ctx, apiBase, bearerToken, parentTok)
			if err != nil {
				return err
			}
			if rootNode.SpaceID != space.SpaceID || rootNode.NodeType == "shortcut" {
				return errors.New(ErrNotFound)
			}
			return nil
		}
		visited[parentTok] = true
		parentNode, err := s.client.GetWikiNode(ctx, apiBase, bearerToken, parentTok)
		if err != nil {
			return err
		}
		if parentNode.SpaceID != space.SpaceID || parentNode.NodeType == "shortcut" {
			return errors.New(ErrNotFound)
		}
		cur = parentNode
	}
	return errors.New(ErrNotFound)
}

func nodeAllowedInSpace(n WikiNode, spaceID string) bool {
	if n.NodeToken == "" || n.SpaceID != spaceID {
		return false
	}
	if n.NodeType == "shortcut" && n.OriginSpaceID != "" && n.OriginSpaceID != spaceID {
		return false
	}
	return true
}

func treeCacheKey(apiBase string, sp WikiSpaceScope) string {
	roots := slices.Clone(sp.RootNodeTokens)
	slices.Sort(roots)
	return strings.TrimRight(apiBase, "/") + "|" + sp.SpaceID + "|" + strings.Join(roots, ",")
}

func (s *Service) cachedSpaceTree(ctx context.Context, apiBase, bearerToken string, sp WikiSpaceScope) ([]WikiNode, error) {
	key := treeCacheKey(apiBase, sp)
	now := s.clock()
	s.mu.Lock()
	if entry, ok := s.trees[key]; ok && now.Sub(entry.fetchedAt) < treeCacheTTL {
		nodes := slices.Clone(entry.nodes)
		s.mu.Unlock()
		return nodes, nil
	}
	s.mu.Unlock()

	nodes, err := s.walkSpaceTree(ctx, apiBase, bearerToken, sp)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.trees[key] = cachedTree{fetchedAt: now, nodes: slices.Clone(nodes)}
	s.mu.Unlock()
	return nodes, nil
}

func (s *Service) walkSpaceTree(ctx context.Context, apiBase, bearerToken string, sp WikiSpaceScope) ([]WikiNode, error) {
	type queueItem struct {
		parent string
		depth  int
	}
	var out []WikiNode
	seen := map[string]bool{}
	var queue []queueItem

	if len(sp.RootNodeTokens) == 0 {
		queue = append(queue, queueItem{parent: "", depth: 0})
	} else {
		for _, rootTok := range sp.RootNodeTokens {
			node, err := s.client.GetWikiNode(ctx, apiBase, bearerToken, rootTok)
			if err != nil {
				if isAuthExpired(err) {
					return nil, err
				}
				continue
			}
			if !nodeAllowedInSpace(node, sp.SpaceID) || node.NodeType == "shortcut" {
				continue
			}
			if !seen[node.NodeToken] {
				seen[node.NodeToken] = true
				out = append(out, node)
				queue = append(queue, queueItem{parent: node.NodeToken, depth: 1})
			}
		}
	}

	for len(queue) > 0 && len(out) < maxTreeNodes {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth > maxTreeDepth {
			continue
		}
		children, err := s.client.ListWikiNodes(ctx, apiBase, bearerToken, sp.SpaceID, cur.parent)
		if err != nil {
			if isAuthExpired(err) {
				return nil, err
			}
			continue
		}
		for _, ch := range children {
			if !nodeAllowedInSpace(ch, sp.SpaceID) || ch.NodeType == "shortcut" {
				continue
			}
			if seen[ch.NodeToken] {
				continue
			}
			seen[ch.NodeToken] = true
			out = append(out, ch)
			if len(out) >= maxTreeNodes {
				break
			}
			if ch.HasChild && cur.depth < maxTreeDepth {
				queue = append(queue, queueItem{parent: ch.NodeToken, depth: cur.depth + 1})
			}
		}
	}
	return out, nil
}

func textCacheKey(apiBase, objType, objToken string) string {
	return strings.TrimRight(apiBase, "/") + "|" + objType + "|" + objToken
}

func (s *Service) getCachedText(apiBase, objType, objToken string) (cachedText, bool) {
	if objToken == "" {
		return cachedText{}, false
	}
	key := textCacheKey(apiBase, objType, objToken)
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.texts[key]
	if !ok || now.Sub(entry.fetchedAt) >= treeCacheTTL {
		return cachedText{}, false
	}
	return entry, true
}

func (s *Service) putCachedText(apiBase, objType, objToken, title, text string) {
	if objToken == "" {
		return
	}
	clipped, _ := TruncateRunes(text, MaxDocRunes)
	key := textCacheKey(apiBase, objType, objToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.texts[key] = cachedText{fetchedAt: s.now(), title: title, text: clipped}
}

func formatNodeLine(n WikiNode) string {
	title := strings.TrimSpace(SanitizeDocText(n.Title))
	if title == "" {
		title = n.NodeToken
	}
	objType := n.ObjType
	if objType == "" {
		objType = "wiki"
	}
	return fmt.Sprintf("- [wiki/%s] %s (token: %s)\n", objType, title, n.NodeToken)
}

func searchTerms(query string) []string {
	fields := strings.Fields(strings.ToLower(query))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

func matchTerms(terms []string, title, text string) (int, string) {
	lowerTitle := strings.ToLower(title)
	lowerText := strings.ToLower(text)
	score := 0
	for _, term := range terms {
		inTitle := strings.Contains(lowerTitle, term)
		inText := lowerText != "" && strings.Contains(lowerText, term)
		if !inTitle && !inText {
			return 0, ""
		}
		if inTitle {
			score += 3
		}
		if inText {
			score += 1
		}
	}
	snippet := ""
	if lowerText != "" {
		if idx := strings.Index(lowerText, terms[0]); idx >= 0 {
			start := max(0, idx-60)
			end := min(len(text), idx+140)
			// Align to UTF-8 rune boundaries.
			for start > 0 && !utf8Start(text[start]) {
				start--
			}
			for end < len(text) && !utf8Start(text[end]) {
				end++
			}
			snippet = strings.ReplaceAll(strings.TrimSpace(text[start:end]), "\n", " ")
		}
	}
	return score, snippet
}

func utf8Start(b byte) bool {
	return (b & 0xc0) != 0x80
}
