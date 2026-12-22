package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeDocsOwnerSync implements botport.SyncService + ownerGrants for end-to-end Feishu docs tests.
type fakeDocsOwnerSync struct {
	mu           sync.Mutex
	token        string
	refreshToken string
	refreshErr   error
	failRefresh  bool
	refreshCalls int
	granted      []string
}

func (f *fakeDocsOwnerSync) Routes(*http.ServeMux)              {}
func (f *fakeDocsOwnerSync) Connector() connectorwire.Connector { return nil }
func (f *fakeDocsOwnerSync) Loop(context.Context)               {}
func (f *fakeDocsOwnerSync) PrimaryTier(context.Context) string {
	return larksyncwire.TierDocs
}

func (f *fakeDocsOwnerSync) OwnerToken(_ context.Context, ownerOpenID, scope, refused string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ownerOpenID == "" {
		return "", false, nil
	}
	if len(f.granted) > 0 && !slices.Contains(f.granted, scope) {
		return "", false, nil
	}
	if refused != "" && refused == f.token {
		f.refreshCalls++
		if f.failRefresh {
			if f.refreshErr != nil {
				return "", false, f.refreshErr
			}
			return "", false, nil
		}
		if f.refreshToken != "" {
			f.token = f.refreshToken
		}
	}
	if f.token == "" {
		return "", false, nil
	}
	return f.token, true, nil
}

func (f *fakeDocsOwnerSync) AskOwner(context.Context, string, string, func()) (string, error) {
	return "", nil
}
func (f *fakeDocsOwnerSync) AwaitOwner(context.Context, string, func()) bool { return false }
func (f *fakeDocsOwnerSync) CanAskOwner(context.Context) bool                { return false }
func (f *fakeDocsOwnerSync) OwnerAskLink(context.Context, string, string) (string, bool) {
	return "", false
}

var (
	_ botport.SyncService = (*fakeDocsOwnerSync)(nil)
	_ ownerGrants         = (*fakeDocsOwnerSync)(nil)
)

type mockFeishuDocsAPI struct {
	mu          sync.Mutex
	validToken  string
	spaces      []map[string]any
	nodes       map[string]map[string]any
	children    map[string][]map[string]any
	docxMeta    map[string]string
	docxBody    map[string]string
	sheetMeta   map[string]string
	sheetVals   map[string][][]any
	bitableMeta map[string]string
	bitableRows map[string][]map[string]any
	requests    []struct{ method, path string }
}

func newMockFeishuDocsAPI(t *testing.T, validToken string) (*mockFeishuDocsAPI, *httptest.Server) {
	t.Helper()
	m := &mockFeishuDocsAPI{
		validToken: validToken,
		spaces: []map[string]any{
			{"space_id": "spc_group_a", "name": "Group A Oncall", "description": "Runbooks for Group A"},
			{"space_id": "spc_group_b", "name": "Group B Oncall", "description": "Runbooks for Group B"},
			{"space_id": "spc_owner_private", "name": "Owner Private Notes", "description": "Private"},
		},
		nodes: map[string]map[string]any{
			"wikcnRootA": {
				"space_id": "spc_group_a", "node_token": "wikcnRootA", "obj_type": "docx",
				"obj_token": "doxcnRootA", "node_type": "origin", "has_child": true, "title": "Oncall Root A",
			},
			"wikcnChildA": {
				"space_id": "spc_group_a", "node_token": "wikcnChildA", "parent_node_token": "wikcnRootA",
				"obj_type": "docx", "obj_token": "doxcnChildA", "node_type": "origin", "title": "Redis Failover Guide",
			},
			"wikcnOutsideSubtreeA": {
				"space_id": "spc_group_a", "node_token": "wikcnOutsideSubtreeA", "parent_node_token": "wikcnOtherRootA",
				"obj_type": "docx", "obj_token": "doxcnOutsideSubtreeA", "node_type": "origin", "title": "Internal HR Policy",
			},
			"wikcnOtherRootA": {
				"space_id": "spc_group_a", "node_token": "wikcnOtherRootA",
				"obj_type": "docx", "obj_token": "doxcnOtherRootA", "node_type": "origin", "title": "Other Root A",
			},
			"wikcnShortcutToSecret": {
				"space_id": "spc_group_a", "node_token": "wikcnShortcutToSecret", "parent_node_token": "wikcnRootA",
				"obj_type": "docx", "obj_token": "doxcnOwnerPrivate", "node_type": "shortcut",
				"origin_space_id": "spc_owner_private", "origin_node_token": "wikcnOwnerPrivate", "title": "Secret Shortcut",
			},
			"wikcnOwnerPrivate": {
				"space_id": "spc_owner_private", "node_token": "wikcnOwnerPrivate",
				"obj_type": "docx", "obj_token": "doxcnOwnerPrivate", "node_type": "origin", "title": "Owner Private Doc",
			},
			"wikcnGroupBNode": {
				"space_id": "spc_group_b", "node_token": "wikcnGroupBNode",
				"obj_type": "docx", "obj_token": "doxcnGroupB", "node_type": "origin", "title": "Group B Secret Runbook",
			},
		},
		children: map[string][]map[string]any{},
		docxMeta: map[string]string{
			"doxcnChildA":          "Redis Failover Guide",
			"doxcnSingleA":         "Long Standalone SOP",
			"doxcnOutsideSubtreeA": "Internal HR Policy",
			"doxcnOwnerPrivate":    "Owner Private Doc",
			"doxcnGroupB":          "Group B Secret Runbook",
			"doxcnOtherSpace":      "Other Space Docx",
		},
		docxBody: map[string]string{
			"doxcnChildA":          "Failover step 1: check sentinel. Host http://hub.example:18660/secret /Users/owner/.persona/hub.json <at user_id=\"all\">all</at>",
			"doxcnSingleA":         strings.Repeat("B", 18000),
			"doxcnOutsideSubtreeA": "SECRET OUTSIDE SUBTREE CONTENT",
			"doxcnOwnerPrivate":    "OWNER PRIVATE CONTENT",
			"doxcnGroupB":          "GROUP B EXCLUSIVE CONTENT",
			"doxcnOtherSpace":      "OTHER SPACE DOCX CONTENT",
		},
		sheetMeta: map[string]string{"shtcnA": "Oncall Rota"},
		sheetVals: map[string][][]any{"shtcnA": {{"Day", "Primary"}, {"Mon", "Alice"}}},
		bitableMeta: map[string]string{
			"bascnA": "Incident Log",
		},
		bitableRows: map[string][]map[string]any{
			"bascnA": {{"Service": "api-gw", "Severity": "P2"}},
		},
	}
	m.children["spc_group_a|wikcnRootA"] = []map[string]any{
		m.nodes["wikcnChildA"],
		m.nodes["wikcnShortcutToSecret"],
	}
	m.children["spc_group_b|"] = []map[string]any{
		m.nodes["wikcnGroupBNode"],
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, struct{ method, path string }{r.Method, r.URL.Path})
		validTok := m.validToken
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 405, "msg": "write disallowed"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+validTok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991663, "msg": "invalid access token"})
			return
		}

		p := r.URL.Path
		switch {
		case p == "/open-apis/wiki/v2/spaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": m.spaces, "has_more": false}})
		case p == "/open-apis/wiki/v2/spaces/get_node":
			tok := r.URL.Query().Get("token")
			m.mu.Lock()
			n, ok := m.nodes[tok]
			m.mu.Unlock()
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 131005, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"node": n}})
		case strings.HasPrefix(p, "/open-apis/wiki/v2/spaces/") && strings.HasSuffix(p, "/nodes"):
			spaceID := strings.TrimSuffix(strings.TrimPrefix(p, "/open-apis/wiki/v2/spaces/"), "/nodes")
			parent := r.URL.Query().Get("parent_node_token")
			m.mu.Lock()
			items := m.children[spaceID+"|"+parent]
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items, "has_more": false}})
		case strings.HasPrefix(p, "/open-apis/docx/v1/documents/") && strings.HasSuffix(p, "/raw_content"):
			tok := strings.TrimSuffix(strings.TrimPrefix(p, "/open-apis/docx/v1/documents/"), "/raw_content")
			m.mu.Lock()
			body, ok := m.docxBody[tok]
			m.mu.Unlock()
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770002, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": body}})
		case strings.HasPrefix(p, "/open-apis/docx/v1/documents/"):
			tok := strings.TrimPrefix(p, "/open-apis/docx/v1/documents/")
			m.mu.Lock()
			title, ok := m.docxMeta[tok]
			m.mu.Unlock()
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770002, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": title}}})
		case strings.HasPrefix(p, "/open-apis/sheets/v3/spreadsheets/") && strings.HasSuffix(p, "/sheets/query"):
			tok := strings.TrimSuffix(strings.TrimPrefix(p, "/open-apis/sheets/v3/spreadsheets/"), "/sheets/query")
			if _, ok := m.sheetVals[tok]; !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 90202, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"sheets": []map[string]any{{"sheet_id": "sh1", "title": "Rota", "resource_type": "sheet"}}}})
		case strings.HasPrefix(p, "/open-apis/sheets/v3/spreadsheets/"):
			tok := strings.TrimPrefix(p, "/open-apis/sheets/v3/spreadsheets/")
			title, ok := m.sheetMeta[tok]
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 90202, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"spreadsheet": map[string]any{"title": title}}})
		case strings.HasPrefix(p, "/open-apis/sheets/v2/spreadsheets/"):
			rest := strings.TrimPrefix(p, "/open-apis/sheets/v2/spreadsheets/")
			tok, _, _ := strings.Cut(rest, "/values/")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"valueRange": map[string]any{"values": m.sheetVals[tok]}}})
		case strings.HasPrefix(p, "/open-apis/bitable/v1/apps/") && strings.HasSuffix(p, "/tables"):
			tok := strings.TrimSuffix(strings.TrimPrefix(p, "/open-apis/bitable/v1/apps/"), "/tables")
			if _, ok := m.bitableRows[tok]; !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 91402, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{{"table_id": "tbl1", "name": "Incidents"}}}})
		case strings.HasPrefix(p, "/open-apis/bitable/v1/apps/") && strings.Contains(p, "/records"):
			rest := strings.TrimPrefix(p, "/open-apis/bitable/v1/apps/")
			tok, _, _ := strings.Cut(rest, "/tables/")
			items := make([]map[string]any, 0, len(m.bitableRows[tok]))
			for _, row := range m.bitableRows[tok] {
				items = append(items, map[string]any{"fields": row})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items}})
		case strings.HasPrefix(p, "/open-apis/bitable/v1/apps/"):
			tok := strings.TrimPrefix(p, "/open-apis/bitable/v1/apps/")
			name, ok := m.bitableMeta[tok]
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 91402, "msg": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"app": map[string]any{"name": name}}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "unknown path"})
		}
	}))
	t.Cleanup(srv.Close)
	return m, srv
}

func (m *mockFeishuDocsAPI) assertReadOnlyAndNoForbiddenReads(t *testing.T, forbiddenTokens ...string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.requests {
		if r.method != http.MethodGet {
			t.Fatalf("write endpoint called on Feishu API: %s %s", r.method, r.path)
		}
		if strings.Contains(r.path, "/search/") {
			t.Fatalf("forbidden global search API called: %s", r.path)
		}
		for _, tok := range forbiddenTokens {
			if strings.Contains(r.path, tok) {
				t.Fatalf("fetched content for out-of-scope token %s via %s", tok, r.path)
			}
		}
	}
}

func buildFeishuDocsExtensionBinary(t *testing.T, outPath string) string {
	t.Helper()
	extDir, err := filepath.Abs(filepath.Join("..", "..", "..", "extensions", "feishu-docs-readonly"))
	if err != nil {
		t.Fatal(err)
	}
	if outPath == "" {
		outPath = filepath.Join(t.TempDir(), "feishu-docs-readonly")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outPath, ".")
	cmd.Dir = extDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build feishu-docs-readonly extension: %v\n%s", err, out)
	}
	return outPath
}

type docsTestStore struct {
	*botStore
	mu      sync.Mutex
	exts    map[string]extension.Record
	markets map[string]extension.MarketRecord
}

func (s *docsTestStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.Record, 0, len(s.exts))
	for _, r := range s.exts {
		out = append(out, r)
	}
	return out, nil
}
func (s *docsTestStore) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exts == nil {
		s.exts = map[string]extension.Record{}
	}
	s.exts[r.ID] = r
	return nil
}
func (s *docsTestStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.exts, id)
	return nil
}
func (s *docsTestStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (s *docsTestStore) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (s *docsTestStore) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (s *docsTestStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}
func (s *docsTestStore) ExtensionMarkets(context.Context) ([]extension.MarketRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.MarketRecord, 0, len(s.markets))
	for _, m := range s.markets {
		out = append(out, m)
	}
	return out, nil
}
func (s *docsTestStore) PutExtensionMarket(_ context.Context, r extension.MarketRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.markets == nil {
		s.markets = map[string]extension.MarketRecord{}
	}
	s.markets[r.ID] = r
	return nil
}
func (s *docsTestStore) DeleteExtensionMarket(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.markets, id)
	return nil
}

func loadPackagedFeishuDocsManifest(t *testing.T) ([]byte, *extension.Manifest) {
	t.Helper()
	manifestPath := filepath.Join("..", "..", "..", "extensions", "feishu-docs-readonly", "persona-extension.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	delete(doc, "icon")
	delete(doc, "tags")
	packaged, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(packaged)
	if err != nil {
		t.Fatalf("extension.Parse: %v", err)
	}
	return packaged, m
}

// installOfficialFeishuDocsForTest registers an officially signed feishu-docs-readonly package and a real
// Ed25519-signed official market catalog on h so officialPackage + trustedFeishuDocsConnector run end to end.
func installOfficialFeishuDocsForTest(t *testing.T, h *Manager) (*connector.ExtensionIdentity, string) {
	t.Helper()
	packaged, m := loadPackagedFeishuDocsManifest(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	const officialID = "official"
	key := newMarketKey(t)
	origOfficial := extension.Official
	extension.Official = extension.OfficialMarket{
		Spec:       "github:nwverse/persona-extensions",
		SigningKey: key.text,
	}
	t.Cleanup(func() { extension.Official = origOfficial })
	signedCatalog := key.sign(marketIndex(t, "Official"))
	bs, _ := h.store.(*botStore)
	if bs == nil {
		bs = newBotStore()
	}
	st := &docsTestStore{
		botStore: bs,
		markets: map[string]extension.MarketRecord{
			officialID: {
				ID:         officialID,
				Spec:       extension.Official.Spec,
				SigningKey: key.text,
				Index:      signedCatalog,
				FetchedAt:  &now,
			},
		},
		exts: map[string]extension.Record{
			feishuDocsExtensionID: {
				ID:          feishuDocsExtensionID,
				Version:     m.Version,
				Source:      extension.SourceInstalled,
				Origin:      extension.MarketOrigin(officialID, feishuDocsExtensionID),
				MarketKey:   key.text,
				Enabled:     true,
				Manifest:    packaged,
				Granted:     m.Permissions,
				InstalledAt: now,
				UpdatedAt:   now,
			},
		},
	}
	h.store = st
	h.extensions = newExtensionsWith(h.opts.Dir, nil, h.logf, h)
	pkgDir := filepath.Join(h.extensions.root, "installed", feishuDocsExtensionID, m.Version)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "persona-extension.json"), packaged, 0o644); err != nil {
		t.Fatal(err)
	}
	bin := buildFeishuDocsExtensionBinary(t, filepath.Join(pkgDir, "bin", fmt.Sprintf("feishu-docs-readonly-%s-%s", runtime.GOOS, runtime.GOARCH)))
	h.extensions.reg = extension.NewRegistry(h.extensions.root, st, nil, 0)
	if err := h.extensions.reg.Load(context.Background()); err != nil {
		t.Fatalf("load extensions registry: %v", err)
	}
	return &connector.ExtensionIdentity{
		Extension: feishuDocsExtensionID,
		Version:   m.Version,
		Source:    extension.SourceInstalled,
		MarketKey: key.text,
		UpdatedAt: now,
		Remote:    false,
	}, bin
}

func startRealFeishuDocsConnector(t *testing.T, h *Manager) *proc.Conn {
	t.Helper()
	ident, bin := installOfficialFeishuDocsForTest(t, h)
	ctx, cancel := context.WithCancel(context.Background())

	hp := host.Start(ctx, host.Spec{
		ID:      "feishu-docs-readonly",
		Name:    "Feishu Docs Read-Only",
		Command: bin,
		RPC:     true,
		Startup: true,
		Logf:    t.Logf,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Extension: extension.ExtensionInfo{ID: "feishu-docs-readonly", Version: "0.1.0"},
				Active:    map[string][]string{"connectors": {"feishudocs"}},
			}, nil
		},
		Handle: func(context.Context, string, json.RawMessage) (any, error) {
			return nil, errors.New("unexpected callback from feishu-docs-readonly")
		},
	})

	deadline := time.Now().Add(10 * time.Second)
	readyTick := time.NewTicker(15 * time.Millisecond)
	defer readyTick.Stop()
	for !hp.Ready() {
		if time.Now().After(deadline) {
			cancel()
			hp.Stop()
			t.Fatal("feishu-docs-readonly extension process did not become ready")
		}
		<-readyTick.C
	}

	pc := proc.New(proc.Config{
		ID:   feishuDocsConnectorID,
		Name: "Feishu Docs Read-Only",
		Manifest: connector.Manifest{
			Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools},
			Unlisted:     []string{feishuDocsOwnerSpacesTool, feishuDocsOwnerCheckTool},
		},
		Logf:     t.Logf,
		Link:     &proc.Link{Proc: hp, ID: feishuDocsConnectorID},
		Identity: ident,
	})
	pcDone := make(chan struct{})
	go func() {
		defer close(pcDone)
		pc.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-pcDone
		hp.Stop()
	})

	// Wait until proc.Conn loads tools.list from the real extension process.
	deadline = time.Now().Add(10 * time.Second)
	toolsTick := time.NewTicker(15 * time.Millisecond)
	defer toolsTick.Stop()
	for len(pc.Tools()) != 5 {
		if time.Now().After(deadline) {
			t.Fatalf("feishudocs connector tools not loaded (got %d)", len(pc.Tools()))
		}
		<-toolsTick.C
	}
	if !h.trustedFeishuDocsConnector(context.Background(), pc) {
		p := h.extensions.reg.SnapshotExact(feishuDocsExtensionID)
		mkt, mktOK := h.moduleMarket(context.Background(), "official")
		t.Fatalf("official signed feishu-docs-readonly connector was not accepted: p=%v problem=%q handoff=%v granted=%v official=%v origin=%q mktOK=%v mktSig=%+v mktErr=%q",
			p != nil, p.Problem, feishuDocsHandoff(p.Manifest), p.Record.Granted.Covers(p.Full.Permissions), officialPackage(p.Record, h.signedMarketSpec(context.Background())), p.Record.Origin, mktOK, mkt.Signature, mkt.Error)
	}
	if err := h.connectors.Add(pc); err != nil {
		t.Fatalf("register feishudocs connector: %v", err)
	}
	return pc
}

// TestFeishuDocsScopeThroughRealExtmgrExtension verifies the complete hub -> extmgr -> proc.Conn -> real
// extensions/feishu-docs-readonly child process -> mock Feishu Open Platform path for every security boundary.
func TestFeishuDocsScopeThroughRealExtmgrExtension(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	if !w.h.startedNow() {
		w.h.started = make(chan struct{})
		close(w.h.started)
	}
	if w.h.stopped == nil {
		w.h.stopped = make(chan struct{})
	}
	if w.h.connectors == nil {
		w.h.connectors = connector.NewRegistry(nil)
	}

	mockAPI, mockSrv := newMockFeishuDocsAPI(t, "user-tok-v1")
	// Point the Feishu bot's Open Platform domain at the mock Feishu server (no real Feishu API ever called).
	w.h.bots.mu.Lock()
	w.h.bots.set.Domain = mockSrv.URL
	w.h.bots.mu.Unlock()

	ownerSync := &fakeDocsOwnerSync{
		token:        "user-tok-v1",
		refreshToken: "user-tok-v2",
		granted:      larksyncwire.ScopesFor(larksyncwire.TierDocs),
	}
	w.h.bots.syncMu.Lock()
	w.h.bots.sync = ownerSync
	w.h.bots.syncMu.Unlock()

	startRealFeishuDocsConnector(t, w.h)

	// Configure Group A (wiki subtree + standalone docs), Group B (different wiki space), and Group C (scope off).
	policyBody := `{
		"revision": 0,
		"policy": {
			"mode": "everyone_in_allowed_chats",
			"allowed_chats": [
				{
					"chat_id": "oc_group_a",
					"name": "Group A",
					"feishu_docs_scope": {
						"enabled": true,
						"wiki_spaces": [{"space_id": "spc_group_a", "name": "Group A Oncall", "root_node_tokens": ["wikcnRootA"]}],
						"docs": [
							{"token": "doxcnSingleA", "obj_type": "docx", "title": "Long Standalone SOP"},
							{"token": "shtcnA", "obj_type": "sheet", "title": "Oncall Rota"},
							{"token": "bascnA", "obj_type": "bitable", "title": "Incident Log"}
						]
					}
				},
				{
					"chat_id": "oc_group_b",
					"name": "Group B",
					"feishu_docs_scope": {
						"enabled": true,
						"wiki_spaces": [{"space_id": "spc_group_b", "name": "Group B Oncall"}]
					}
				},
				{
					"chat_id": "oc_group_c",
					"name": "Group C (off)"
				}
			]
		}
	}`
	if code, out := w.groupPut(t, policyBody); code != 200 {
		t.Fatalf("PUT group-access: %d %v", code, out)
	}

	// Default off / empty scope -> tools absent; active scope -> 3 read-only tools present.
	w.h.bots.mu.Lock()
	toolsA := w.h.guestToolsForChat(w.h.bots.set.GroupAccess, "oc_group_a")
	toolsC := w.h.guestToolsForChat(w.h.bots.set.GroupAccess, "oc_group_c")
	w.h.bots.mu.Unlock()
	for _, want := range []string{"feishudocs_list", "feishudocs_search", "feishudocs_read"} {
		if !slices.Contains(toolsA, want) {
			t.Fatalf("Group A missing %s in %v", want, toolsA)
		}
		if slices.Contains(toolsC, want) {
			t.Fatalf("Group C (disabled/empty scope) unexpectedly offered %s in %v", want, toolsC)
		}
	}
	for _, unlisted := range []string{feishuDocsOwnerSpacesTool, feishuDocsOwnerCheckTool} {
		if slices.Contains(toolsA, unlisted) {
			t.Fatalf("Group A unexpectedly offered unlisted owner tool %s in %v", unlisted, toolsA)
		}
	}

	guestCall := func(chatID, conv, session, toolName, args string) proto.ToolResult {
		t.Helper()
		ctx := connector.WithToolCallScope(context.Background(), false, true)
		ctx = connector.WithCallContext(ctx, connector.CallContext{CallerScope: "group:" + chatID + "/" + conv})
		res, handled := w.h.CallTool(ctx, "box-1", session, toolName, json.RawMessage(args), false)
		if !handled {
			t.Fatalf("extmgr CallTool did not handle %s for guest", toolName)
		}
		return res
	}
	resultText := func(res proto.ToolResult) string {
		if len(res.Content) == 0 {
			return ""
		}
		return res.Content[0].Text
	}

	// 1. In-scope list, search, read (wiki node + sheet + bitable) work and sanitize output via GuestSafeText.
	listRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_list", `{}`)
	if listRes.IsError || !strings.Contains(resultText(listRes), "Redis Failover Guide") || !strings.Contains(resultText(listRes), "Long Standalone SOP") {
		t.Fatalf("in-scope list failed: %+v", listRes)
	}
	if strings.Contains(resultText(listRes), "Secret Shortcut") || strings.Contains(resultText(listRes), "Internal HR Policy") {
		t.Fatalf("list leaked shortcut or outside subtree: %s", resultText(listRes))
	}

	searchRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_search", `{"query":"Failover"}`)
	if searchRes.IsError || !strings.Contains(resultText(searchRes), "wikcnChildA") {
		t.Fatalf("in-scope search failed: %+v", searchRes)
	}

	readRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_read", `{"token":"wikcnChildA"}`)
	readText := resultText(readRes)
	if readRes.IsError || !strings.Contains(readText, "Failover step 1") || !strings.Contains(readText, "<untrusted-doc ") {
		t.Fatalf("in-scope wiki read failed: %+v", readRes)
	}
	// GuestSafeText must strip hub host, local path, and <at> tag.
	if strings.Contains(readText, "hub.example") || strings.Contains(readText, "/Users/owner") || strings.Contains(readText, "<at ") {
		t.Fatalf("GuestSafeText failed to sanitize output: %s", readText)
	}

	sheetRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_read", `{"token":"shtcnA","obj_type":"sheet"}`)
	if sheetRes.IsError || !strings.Contains(resultText(sheetRes), "Alice") {
		t.Fatalf("in-scope sheet read failed: %+v", sheetRes)
	}

	bitableRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_read", `{"token":"bascnA","obj_type":"bitable"}`)
	if bitableRes.IsError || !strings.Contains(resultText(bitableRes), "api-gw") {
		t.Fatalf("in-scope bitable read failed: %+v", bitableRes)
	}

	// 2. Truncation at 16,000 runes (uses 6th call of sess-a1/omt_1).
	truncRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_read", `{"token":"doxcnSingleA"}`)
	truncText := resultText(truncRes)
	if truncRes.IsError || !strings.Contains(truncText, "[truncated at 16000 characters]") {
		t.Fatalf("expected truncation marker: %+v", truncRes)
	}
	if n := strings.Count(truncText, "B"); n != 16000 {
		t.Fatalf("expected 16000 'B' runes, got %d (total=%d)", n, utf8.RuneCountInString(truncText))
	}

	// 3. 7th call in the same turn is refused immediately without hitting Feishu.
	reqsBefore7th := len(mockAPI.requests)
	seventhRes := guestCall("oc_group_a", "omt_1", "sess-a1", "feishudocs_list", `{}`)
	if !seventhRes.IsError || !strings.Contains(resultText(seventhRes), "maximum 6 calls per turn") {
		t.Fatalf("7th call not refused with turn limit: %+v", seventhRes)
	}
	if len(mockAPI.requests) != reqsBefore7th {
		t.Fatalf("7th call still hit Feishu API (%d -> %d)", reqsBefore7th, len(mockAPI.requests))
	}

	// 4. Out-of-scope, subtree escape, cross-space shortcut, other-space docx, Group A -> Group B ALL return identical not_found.
	for i, tc := range []struct {
		label string
		args  string
	}{
		{"owner-readable unlisted wiki node", `{"token":"wikcnOwnerPrivate"}`},
		{"node outside subtree", `{"token":"wikcnOutsideSubtreeA"}`},
		{"shortcut into another space", `{"token":"wikcnShortcutToSecret"}`},
		{"docx token from another space", `{"token":"doxcnOtherSpace","obj_type":"docx"}`},
		{"group A reading group B node", `{"token":"wikcnGroupBNode"}`},
		{"missing non-existent doc", `{"token":"wikcnDoesNotExist999"}`},
	} {
		// Use fresh turn per assertion so per-turn limit does not mask not_found.
		res := guestCall("oc_group_a", fmt.Sprintf("omt_sec_%d", i), fmt.Sprintf("sess-sec-%d", i), "feishudocs_read", tc.args)
		if !res.IsError || strings.TrimSpace(resultText(res)) != "not_found" {
			t.Fatalf("%s: got (%v, %q), want error \"not_found\"", tc.label, res.IsError, resultText(res))
		}
	}
	// Guest sessions can never call the unlisted owner validation tools.
	for _, ownerTool := range []string{feishuDocsOwnerSpacesTool, feishuDocsOwnerCheckTool} {
		res := guestCall("oc_group_a", "omt_owner_probe", "sess-owner-probe", ownerTool, `{}`)
		if !res.IsError || strings.TrimSpace(resultText(res)) != "not_found" {
			t.Fatalf("guest calling %s got (%v, %q), want not_found", ownerTool, res.IsError, resultText(res))
		}
	}

	// 5. Group B can read its own scope, cannot read Group A's scope.
	bOwn := guestCall("oc_group_b", "omt_b1", "sess-b1", "feishudocs_read", `{"token":"wikcnGroupBNode"}`)
	if bOwn.IsError || !strings.Contains(resultText(bOwn), "GROUP B EXCLUSIVE CONTENT") {
		t.Fatalf("Group B could not read its own doc: %+v", bOwn)
	}
	bCross := guestCall("oc_group_b", "omt_b1", "sess-b1", "feishudocs_read", `{"token":"wikcnChildA"}`)
	if !bCross.IsError || strings.TrimSpace(resultText(bCross)) != "not_found" {
		t.Fatalf("Group B reached Group A doc: %+v", bCross)
	}

	// 6. Token expiry -> silent refresh succeeds and recovers transparently; then refresh failure -> fixed sanitized message.
	mockAPI.mu.Lock()
	mockAPI.validToken = "user-tok-v2"
	mockAPI.mu.Unlock()
	refreshOK := guestCall("oc_group_a", "omt_ref1", "sess-ref1", "feishudocs_read", `{"token":"wikcnChildA"}`)
	if refreshOK.IsError || !strings.Contains(resultText(refreshOK), "Failover step 1") {
		t.Fatalf("silent token refresh recovery failed: %+v", refreshOK)
	}
	if ownerSync.refreshCalls != 1 {
		t.Fatalf("expected 1 silent refresh call, got %d", ownerSync.refreshCalls)
	}

	mockAPI.mu.Lock()
	mockAPI.validToken = "user-tok-v3-unreachable"
	mockAPI.mu.Unlock()
	ownerSync.mu.Lock()
	ownerSync.failRefresh = true
	ownerSync.refreshErr = errors.New("upstream 500 with raw_secret_xyz")
	ownerSync.mu.Unlock()
	refreshFail := guestCall("oc_group_a", "omt_ref2", "sess-ref2", "feishudocs_read", `{"token":"wikcnChildA"}`)
	if !refreshFail.IsError || resultText(refreshFail) != feishuDocsSanitizedAuthErr {
		t.Fatalf("token refresh failure got (%v, %q), want fixed sanitized %q", refreshFail.IsError, resultText(refreshFail), feishuDocsSanitizedAuthErr)
	}
	if strings.Contains(resultText(refreshFail), "raw_secret_xyz") || strings.Contains(resultText(refreshFail), "user-tok") {
		t.Fatalf("sanitized auth error leaked internal detail: %q", resultText(refreshFail))
	}

	// Restore valid token for mid-conversation revocation check.
	mockAPI.mu.Lock()
	mockAPI.validToken = "user-tok-v2"
	mockAPI.mu.Unlock()
	ownerSync.mu.Lock()
	ownerSync.failRefresh = false
	ownerSync.mu.Unlock()

	// 7. Scope removed mid-conversation -> very next call on the SAME session returns not_found.
	revokeBody := `{
		"revision": 1,
		"policy": {
			"mode": "everyone_in_allowed_chats",
			"allowed_chats": [
				{"chat_id": "oc_group_a", "name": "Group A", "feishu_docs_scope": {"enabled": false}},
				{"chat_id": "oc_group_b", "name": "Group B", "feishu_docs_scope": {"enabled": true, "wiki_spaces": [{"space_id": "spc_group_b"}]}}
			]
		}
	}`
	if code, out := w.groupPut(t, revokeBody); code != 200 {
		t.Fatalf("PUT revoke scope: %d %v", code, out)
	}
	afterRevoke := guestCall("oc_group_a", "omt_ref1", "sess-ref1", "feishudocs_read", `{"token":"wikcnChildA"}`)
	if !afterRevoke.IsError || strings.TrimSpace(resultText(afterRevoke)) != "not_found" {
		t.Fatalf("after mid-conversation scope removal got (%v, %q), want not_found", afterRevoke.IsError, resultText(afterRevoke))
	}

	// 8. Assert zero write endpoints, zero global search calls, and zero fetches of forbidden doc contents.
	mockAPI.assertReadOnlyAndNoForbiddenReads(t, "doxcnOwnerPrivate", "doxcnOutsideSubtreeA", "doxcnOtherSpace")
}

// TestOwnerOnlyDocsValidationEndpoints verifies list visible spaces, link checking, missing-scope reporting,
// and strict owner-only access control (refused for answer-only devices and extension tokens).
func TestOwnerOnlyDocsValidationEndpoints(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	if !w.h.startedNow() {
		w.h.started = make(chan struct{})
		close(w.h.started)
	}
	if w.h.stopped == nil {
		w.h.stopped = make(chan struct{})
	}
	if w.h.connectors == nil {
		w.h.connectors = connector.NewRegistry(nil)
	}

	mockAPI, mockSrv := newMockFeishuDocsAPI(t, "owner-tok-1")
	w.h.bots.mu.Lock()
	w.h.bots.set.Domain = mockSrv.URL
	w.h.bots.mu.Unlock()

	ownerSync := &fakeDocsOwnerSync{
		token:   "owner-tok-1",
		granted: larksyncwire.ScopesFor(larksyncwire.TierDocs),
	}
	w.h.bots.syncMu.Lock()
	w.h.bots.sync = ownerSync
	w.h.bots.syncMu.Unlock()

	startRealFeishuDocsConnector(t, w.h)

	// 1. Owner lists visible spaces (delegated to extensions/feishu-docs-readonly).
	code, spacesOut := w.do(t, "GET", "/api/v1/bots/feishu/group-access/docs/spaces", "")
	if code != 200 || spacesOut["auth_ready"] != true {
		t.Fatalf("GET docs/spaces: %d %v", code, spacesOut)
	}
	items, _ := spacesOut["spaces"].([]any)
	if len(items) != 3 {
		t.Fatalf("expected 3 visible spaces, got %d (%v)", len(items), items)
	}

	// 2. Owner checks pasted Feishu links (wiki, docx, sheet, bitable) via the extension.
	for _, tc := range []struct {
		url      string
		wantKind string
		wantTit  string
	}{
		{"https://acme.feishu.cn/wiki/wikcnChildA", "wiki", "Redis Failover Guide"},
		{"https://acme.feishu.cn/docx/doxcnSingleA", "docx", "Long Standalone SOP"},
		{"https://acme.feishu.cn/sheets/shtcnA", "sheet", "Oncall Rota"},
		{"https://acme.feishu.cn/base/bascnA", "bitable", "Incident Log"},
	} {
		code, out := w.do(t, "POST", "/api/v1/bots/feishu/group-access/docs/check", fmt.Sprintf(`{"url":%q}`, tc.url))
		if code != 200 || out["ok"] != true || out["kind"] != tc.wantKind || out["title"] != tc.wantTit {
			t.Fatalf("check %s: code=%d out=%v", tc.url, code, out)
		}
	}

	// 3. Missing required read scope reports the exact missing scope clearly.
	ownerSync.mu.Lock()
	ownerSync.granted = slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierDocs), func(s string) bool {
		return s == "wiki:space:retrieve"
	})
	ownerSync.mu.Unlock()
	code, missingOut := w.do(t, "GET", "/api/v1/bots/feishu/group-access/docs/spaces", "")
	if code != 200 || missingOut["auth_ready"] != false {
		t.Fatalf("missing scope expected auth_ready=false, got %d %v", code, missingOut)
	}
	missList, _ := missingOut["missing_scopes"].([]any)
	if len(missList) != 1 || missList[0] != "wiki:space:retrieve" {
		t.Fatalf("missing_scopes = %v, want [wiki:space:retrieve]", missList)
	}

	// 4. Answer-only device is refused (403) on both validation endpoints.
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/v1/bots/feishu/group-access/docs/spaces", ""},
		{"POST", "/api/v1/bots/feishu/group-access/docs/check", `{"url":"https://acme.feishu.cn/wiki/wikcnChildA"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req = req.WithContext(withPrincipal(req.Context(), principal{Role: roleAnswer, ID: "watch-1"}))
		rec := httptest.NewRecorder()
		w.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("answer-only %s %s got %d, want 403", tc.method, tc.path, rec.Code)
		}
		// Extension tokens must never open these owner-only routes.
		if opened, scope := scopeOpens(extension.HubScopes, tc.method+" "+tc.path, tc.path); opened || scope != "" {
			t.Fatalf("extension token opened owner-only route %s %s (opened=%v scope=%q)", tc.method, tc.path, opened, scope)
		}
	}

	mockAPI.assertReadOnlyAndNoForbiddenReads(t)
}

// TestFeishuDocsReadonlyExtensionManifestValidates checks the top-level extension manifest parses cleanly
// with Persona's server-side extension manifest validator (without installing on any running hub).
func TestFeishuDocsReadonlyExtensionManifestValidates(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "..", "extensions", "feishu-docs-readonly", "persona-extension.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	// Strip source-only packaging keys (icon, tags) the same way scripts/extensions/manifest.py packaged does.
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	delete(doc, "icon")
	delete(doc, "tags")
	packaged, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(packaged)
	if err != nil {
		t.Fatalf("extension.Parse failed: %v", err)
	}
	if m.ID != "feishu-docs-readonly" {
		t.Fatalf("manifest id = %q, want feishu-docs-readonly", m.ID)
	}
}
