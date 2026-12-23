package outboundcomposeadapt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type deadlineCaptureProvider struct {
	id         string
	mu         sync.Mutex
	lastReq    outboundhookwire.PrepareRequest
	lastRemain time.Duration
	res        outboundhookwire.PrepareResult
}

func (p *deadlineCaptureProvider) ID() string { return p.id }

func (p *deadlineCaptureProvider) Prepare(ctx context.Context, req outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
	var rem time.Duration
	if dl, ok := ctx.Deadline(); ok {
		rem = time.Until(dl)
	}
	p.mu.Lock()
	p.lastReq = req
	p.lastRemain = rem
	res := p.res
	p.mu.Unlock()
	return res, nil
}

func (p *deadlineCaptureProvider) Observe(context.Context, outboundhookwire.ObserveEvent) error {
	return nil
}

type docBriefCaptureHost struct {
	*docBriefStubHost
	mu    sync.Mutex
	lines []string
}

func (h *docBriefCaptureHost) Logf(format string, args ...any) {
	h.mu.Lock()
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}

func TestRecordNodeDocWriteDocRefAndCommentSeparation(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	now := t0
	sh := newStubHost(t)
	sh.telemetryDir = t.TempDir()
	host := &docBriefCaptureHost{docBriefStubHost: &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}}
	comp := New(host, WithClock(func() time.Time { return now }))

	// 1. POST /open-apis/docx/v1/documents with DocRef records newly created doc.
	createParams := json.RawMessage(`{"command":"ex","method":"POST","path":"/open-apis/docx/v1/documents","doc_ref":"doxcnCreated101"}`)
	if !comp.RecordNodeDocWrite(createParams) {
		t.Fatal("expected POST /open-apis/docx/v1/documents with doc_ref to be recorded")
	}
	rec, ok := comp.DocWriteLedger().Lookup("https://team.feishu.cn/docx/doxcnCreated101", "", visiblewrite.PrivacyExternalShared)
	if !ok || !rec.LastWrittenAt().Equal(t0) {
		t.Fatalf("created doc lookup = (%v, %+v), want t0", ok, rec)
	}

	// 2. POST /documents/edit/table with URL DocRef records body write.
	t1 := t0.Add(2 * time.Hour)
	now = t1
	editParams := json.RawMessage(`{"command":"ex","method":"POST","path":"/documents/edit/table","doc_ref":"https://team.feishu.cn/docx/doxcnEdited102"}`)
	if !comp.RecordNodeDocWrite(editParams) {
		t.Fatal("expected POST /documents/edit/table with doc_ref to be recorded")
	}
	if _, ok := comp.DocWriteLedger().Lookup("feishu:docx/doxcnEdited102", "", visiblewrite.PrivacyExternalShared); !ok {
		t.Fatal("edited table doc not found in DocWriteLedger")
	}

	// 3. POST /docs/+create from observe-only lark-cli records with DocRef URL or token.
	cliParams := json.RawMessage(`{"command":"lark-cli","method":"POST","path":"/docs/+create","doc_ref":"https://team.feishu.cn/docx/doxcnCli103"}`)
	if !comp.RecordNodeDocWrite(cliParams) {
		t.Fatal("expected POST /docs/+create with doc_ref to be recorded")
	}
	if _, ok := comp.DocWriteLedger().Lookup("feishu:docx/doxcnCli103", "", visiblewrite.PrivacyExternalShared); !ok {
		t.Fatal("cli created doc not found in DocWriteLedger")
	}

	// 4. Comments MUST NOT update DocWriteLedger last_written_at (prevents resetting 7-day staleness).
	now = t0.Add(10 * 24 * time.Hour)
	for _, raw := range []string{
		`{"command":"ex","method":"POST","path":"/documents/comments","doc_ref":"https://team.feishu.cn/docx/doxcnCreated101"}`,
		`{"command":"ex","method":"POST","path":"/documents/comments/123/replies","doc_ref":"doxcnCreated101"}`,
		`{"command":"ex","method":"POST","path":"/open-apis/docx/v1/documents/doxcnCreated101/comments"}`,
	} {
		if comp.RecordNodeDocWrite(json.RawMessage(raw)) {
			t.Fatalf("comment route must NOT record into DocWriteLedger: %s", raw)
		}
	}
	recAfter, ok := comp.DocWriteLedger().Lookup("https://team.feishu.cn/docx/doxcnCreated101", "", visiblewrite.PrivacyExternalShared)
	if !ok || !recAfter.LastWrittenAt().Equal(t0) {
		t.Fatalf("comment falsely updated last_written_at: got %v, want %v", recAfter.LastWrittenAt(), t0)
	}
	host.mu.Lock()
	joined := strings.Join(host.lines, "\n")
	host.mu.Unlock()
	if !strings.Contains(joined, "doc_comment_observed") {
		t.Fatalf("expected anonymous doc_comment_observed log, got %q", joined)
	}
	if strings.Contains(joined, "doxcnCreated101") || strings.Contains(joined, "comments/123") {
		t.Fatalf("comment log leaked raw reference: %q", joined)
	}

	// 5. Canonical feishu:wiki/ and feishu:docs/ refs from file_token preserve their kind and match URLs.
	for _, tc := range []struct {
		ref string
		url string
	}{
		{"feishu:wiki/wikcnFile08", "https://team.feishu.cn/wiki/wikcnFile08"},
		{"feishu:docs/doccnFile08", "https://team.feishu.cn/docs/doccnFile08"},
	} {
		raw := json.RawMessage(`{"command":"ex","method":"POST","path":"/documents/edit","doc_ref":"` + tc.ref + `"}`)
		if !comp.RecordNodeDocWrite(raw) {
			t.Fatalf("expected %s to be recorded", tc.ref)
		}
		if _, ok := comp.DocWriteLedger().Lookup(tc.url, "", visiblewrite.PrivacyExternalShared); !ok {
			t.Fatalf("expected lookup %s to match %s", tc.url, tc.ref)
		}
	}

	// 6. Traversal, fragment, double-slash, control chars, C1 control in DocRef, and reserved endpoints are rejected.
	for _, raw := range []string{
		`{"command":"lark-cli","method":"POST","path":"/docs/../conversations/c1/messages","doc_ref":"doxcn1"}`,
		`{"command":"lark-cli","method":"POST","path":"/documents/edit/../../im","doc_ref":"doxcn1"}`,
		`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/doxcn1/../../im"}`,
		`{"command":"lark-cli","method":"POST","path":"/docs/%2e%2e/im","doc_ref":"doxcn1"}`,
		`{"command":"lark-cli","method":"POST","path":"/docs/%2e%2e%2fim","doc_ref":"doxcn1"}`,
		`{"command":"lark-cli","method":"POST","path":"/docs/doxcn1#frag"}`,
		`{"command":"lark-cli","method":"POST","path":"/docs//doxcn1"}`,
		`{"command":"lark-cli","method":"POST","path":"/docs/doxcn1\n"}`,
		`{"command":"lark-cli","method":"POST","path":"/open-apis/doc/v1/share","doc_ref":"doccnShare"}`,
		`{"command":"lark-cli","method":"POST","path":"/open-apis/doc/v1/search","doc_ref":"doccnSearch"}`,
		`{"command":"lark-cli","method":"POST","path":"/open-apis/doc/v1/convert","doc_ref":"doccnConv"}`,
		`{"command":"ex","method":"POST","path":"/documents/export","doc_ref":"doxcnExp"}`,
		`{"command":"ex","method":"POST","path":"/documents/permissions","doc_ref":"doxcnPerm"}`,
		`{"command":"ex","method":"POST","path":"/documents/download","doc_ref":"doxcnDl"}`,
		`{"command":"ex","method":"POST","path":"/documents/edit","doc_ref":"doxcn\u0085c1"}`,
	} {
		if comp.RecordNodeDocWrite(json.RawMessage(raw)) {
			t.Fatalf("payload must be rejected: %s", raw)
		}
	}
	// Pattern 2 /open-apis/doc/v1/create with DocRef and /open-apis/doc/v1 with DocRef still record.
	for _, p := range []string{"/open-apis/doc/v1/create", "/open-apis/doc/v1", "/open-apis/doc/v1/documents"} {
		if !comp.RecordNodeDocWrite(json.RawMessage(`{"command":"lark-cli","method":"POST","path":"` + p + `","doc_ref":"doccnCreateOk"}`)) {
			t.Fatalf("expected %s with doc_ref to record", p)
		}
	}
}

func TestDocBriefAudienceRegisterAndTimeout(t *testing.T) {
	// Default register is RegisterExecutive.
	defReq := NewDocBriefRequest("m", "s", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody)
	if defReq.AudienceRegister() != visiblewrite.RegisterExecutive {
		t.Fatalf("default register = %s, want executive", defReq.AudienceRegister())
	}
	var zeroReq DocBriefRequest
	if zeroReq.AudienceRegister() != visiblewrite.RegisterExecutive {
		t.Fatalf("zero-value register = %s, want executive", zeroReq.AudienceRegister())
	}

	// Hook route forwards AudienceRegister via hookEnforceAudience, keeps validator on RegisterExecutive
	// (accepting a brief omitting source ASCII symbols like SyncWorker_v2), and passes 30s timeout (not 4s).
	bodyWithSymbols := adaptProposalBody + "\r\n## Internal Notes\r\nRefer to `SyncWorker_v2` and `ReconcileShardLoop` in details.\r\n"
	prov := &deadlineCaptureProvider{
		id:  "proposal-brief",
		res: hookTextResult(outboundcompose.DocBriefMarker + "\n" + adaptValidBrief + "\n\n---\n\n" + bodyWithSymbols),
	}
	src := &hookShadowSource{}
	src.set(prov)
	sh := newStubHost(t)
	host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}
	comp := New(host, WithHookProviders(src), WithLegacyHookFallbackForTest())

	engReq := NewDocBriefRequest(
		"m", "s", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, bodyWithSymbols,
		WithDocBriefAudienceRegister(visiblewrite.RegisterEngineer),
		WithDocBriefAsk("确认灰度方案"),
	)
	res := comp.RunProposalDecisionBrief(context.Background(), engReq)
	if !res.Inserted() {
		t.Fatalf("engineer-register brief omitting source ASCII symbols should still pass executive validator: kind=%s codes=%v",
			res.Outcome().Kind(), res.Outcome().GuardCodes())
	}
	prov.mu.Lock()
	gotAud := prov.lastReq.Audience
	gotRemain := prov.lastRemain
	prov.mu.Unlock()
	if gotAud != outboundhookwire.AudienceEngineer {
		t.Fatalf("wire audience = %q, want engineer", gotAud)
	}
	if gotRemain < 20*time.Second || gotRemain > 31*time.Second {
		t.Fatalf("doc enforce timeout remaining = %s, want ~30s (not clamped to 4s)", gotRemain)
	}

	// IM EnforcePrepare remains clamped to 4s.
	_ = comp.hook.EnforcePrepare(context.Background(), outboundhookwire.PrepareRequest{
		Surface: outboundhookwire.SurfaceMessage,
		Text:    "hello",
	})
	prov.mu.Lock()
	imRemain := prov.lastRemain
	prov.mu.Unlock()
	if imRemain <= 0 || imRemain > 5*time.Second {
		t.Fatalf("IM enforce timeout remaining = %s, want <= 5s", imRemain)
	}
}

func TestHandleDocBriefPrepareHTTPContract(t *testing.T) {
	kbDir := t.TempDir()
	sh := newStubHost(t)
	sh.telemetryDir = kbDir
	host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeOff}

	var calls atomic.Int32
	var lastAud outboundhookwire.Audience
	var mu sync.Mutex
	prov := &deadlineCaptureProvider{
		id:  "proposal-brief",
		res: hookTextResult(adaptValidBrief),
	}
	src := &hookShadowSource{}
	src.set(&hookFuncProvider{
		id: "proposal-brief",
		fn: func(ctx context.Context, req outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
			calls.Add(1)
			mu.Lock()
			lastAud = req.Audience
			mu.Unlock()
			return prov.Prepare(ctx, req)
		},
	})
	comp := New(host, WithHookProviders(src), WithLegacyHookFallbackForTest())

	var registeredPattern string
	var handler http.HandlerFunc
	RegisterDocBriefRoute(func(pattern string, fn http.HandlerFunc) {
		registeredPattern = pattern
		handler = fn
	}, func() *Component { return comp })
	if registeredPattern != assistantwire.RouteOutboundDocBrief {
		t.Fatalf("registered pattern = %q, want %q", registeredPattern, assistantwire.RouteOutboundDocBrief)
	}

	rawBody := adaptProposalBody
	sumBytes := sha256.Sum256([]byte(rawBody))
	wantRawSHA := hex.EncodeToString(sumBytes[:])

	doPost := func(payload string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", strings.NewReader(payload))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	bodyJSON, _ := json.Marshal(map[string]any{
		"title":             "Settlement Plan",
		"raw_body":          rawBody,
		"purpose":           "proposal_review",
		"operation":         "new",
		"audience_register": "executive",
		"doc_key":           "https://team.feishu.cn/docx/doxcnHttp01",
		"chat_title":        "Arch",
		"ask":               "确认七天双写灰度方案",
	})

	// 1. mode=off: byte-identical raw_body, same sha256, applied=false, 0 LLM calls, 0 disk writes.
	recOff := doPost(string(bodyJSON), nil)
	if recOff.Code != http.StatusOK {
		t.Fatalf("mode=off status=%d body=%s", recOff.Code, recOff.Body.String())
	}
	var respOff assistantwire.OutboundDocBriefResponse
	if err := json.Unmarshal(recOff.Body.Bytes(), &respOff); err != nil {
		t.Fatal(err)
	}
	if respOff.Applied || respOff.Mode != "off" || respOff.FinalDoc != rawBody ||
		respOff.RawBodySHA256 != wantRawSHA || respOff.FinalDocSHA256 != wantRawSHA ||
		respOff.AudienceRegister != "executive" || calls.Load() != 0 {
		t.Fatalf("mode=off mismatch: %+v calls=%d", respOff, calls.Load())
	}
	if entries, err := os.ReadDir(kbDir); err != nil || len(entries) != 0 {
		t.Fatalf("mode=off must perform zero disk writes, got entries=%v err=%v", entries, err)
	}

	// 2. mode=shadow: runs provider, returns raw_body byte-identical, applied=false, mode=shadow.
	host.docBriefMode = outboundcompose.ModeShadow
	recShadow := doPost(string(bodyJSON), nil)
	if recShadow.Code != http.StatusOK {
		t.Fatalf("mode=shadow status=%d body=%s", recShadow.Code, recShadow.Body.String())
	}
	var respShadow assistantwire.OutboundDocBriefResponse
	if err := json.Unmarshal(recShadow.Body.Bytes(), &respShadow); err != nil {
		t.Fatal(err)
	}
	if respShadow.Applied || respShadow.Mode != "shadow" || respShadow.FinalDoc != rawBody ||
		respShadow.RawBodySHA256 != wantRawSHA || respShadow.FinalDocSHA256 != wantRawSHA || calls.Load() != 1 {
		t.Fatalf("mode=shadow mismatch: %+v calls=%d", respShadow, calls.Load())
	}

	// 3. mode=enforce with audience_register=engineer: prepends brief above byte-identical raw_body suffix.
	host.docBriefMode = outboundcompose.ModeEnforce
	engPayload := strings.Replace(string(bodyJSON), `"executive"`, `"engineer"`, 1)
	recEnf := doPost(engPayload, nil)
	if recEnf.Code != http.StatusOK {
		t.Fatalf("mode=enforce status=%d body=%s", recEnf.Code, recEnf.Body.String())
	}
	var respEnf assistantwire.OutboundDocBriefResponse
	if err := json.Unmarshal(recEnf.Body.Bytes(), &respEnf); err != nil {
		t.Fatal(err)
	}
	if !respEnf.Applied || respEnf.Mode != "enforce" || respEnf.AudienceRegister != "engineer" ||
		respEnf.RawBodySHA256 != wantRawSHA || respEnf.FinalDocSHA256 == wantRawSHA ||
		!strings.HasPrefix(respEnf.FinalDoc, outboundcompose.DocBriefMarker+"\n") ||
		!strings.HasSuffix(respEnf.FinalDoc, "\n\n---\n\n"+rawBody) {
		t.Fatalf("mode=enforce mismatch: %+v", respEnf)
	}
	mu.Lock()
	gotAud := lastAud
	mu.Unlock()
	if gotAud != outboundhookwire.AudienceEngineer {
		t.Fatalf("forwarded audience = %q, want engineer", gotAud)
	}
	// Read-only prepare contract: even in enforce mode, DocWriteLedger is NOT updated and no ledger file is created.
	if _, ok := comp.DocWriteLedger().Lookup("https://team.feishu.cn/docx/doxcnHttp01", "", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("HandleDocBriefPrepare must not record into DocWriteLedger in enforce mode")
	}
	if _, err := os.Stat(filepath.Join(kbDir, docLedgerFileName)); !os.IsNotExist(err) {
		t.Fatalf("HandleDocBriefPrepare must not create %s on disk, stat err=%v", docLedgerFileName, err)
	}

	// 4. Oversized (> 1 MiB) returns 413.
	big := append([]byte(`{"raw_body":"`), bytes.Repeat([]byte("a"), (1<<20)+16)...)
	big = append(big, []byte(`"}`)...)
	reqBig := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(big))
	recBig := httptest.NewRecorder()
	handler(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", recBig.Code)
	}

	// 5. Invalid inputs (including removed linked_doc_keys, control chars, and per-field caps) return 400 without echoing input.
	for _, bad := range []string{
		`{bad`,
		`{}`,
		`{"raw_body":"   "}`,
		`{"raw_body":"ok","unknown":1}`,
		`{"raw_body":"ok","linked_doc_keys":["https://team.feishu.cn/docx/doxcnRef01"]}`,
		`{"raw_body":"ok"}{"extra":true}`,
		`{"raw_body":"ok","purpose":"bogus"}`,
		`{"raw_body":"ok","operation":"bogus"}`,
		`{"raw_body":"ok","audience_register":"bogus"}`,
		`{"raw_body":"ok","doc_key":"bad\nkey"}`,
		`{"raw_body":"ok\u0000nul","ask":"SENTINEL_DO_NOT_ECHO"}`,
		`{"raw_body":"ok\u001besc"}`,
		`{"raw_body":"ok\u0085c1"}`,
		`{"raw_body":"ok","ask":"bad\u0000ask"}`,
		`{"raw_body":"ok","title":"line1\nline2"}`,
		`{"raw_body":"ok","title":"line1\rline2"}`,
		`{"raw_body":"ok","chat_title":"chat\nname"}`,
		`{"raw_body":"` + strings.Repeat("a", docBriefHTTPMaxBodyRunes+1) + `"}`,
		`{"raw_body":"ok","ask":"` + strings.Repeat("a", docBriefHTTPMaxAskRunes+1) + `"}`,
		`{"raw_body":"ok","title":"` + strings.Repeat("t", docBriefHTTPMaxHeaderRunes+1) + `"}`,
		`{"raw_body":"ok","chat_title":"` + strings.Repeat("c", docBriefHTTPMaxHeaderRunes+1) + `"}`,
		`{"raw_body":"ok","doc_key":"` + strings.Repeat("k", docBriefHTTPMaxDocKeyBytes+1) + `"}`,
	} {
		rec := doPost(bad, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad input (len=%d): status=%d, want 400", len(bad), rec.Code)
		}
		if strings.Contains(rec.Body.String(), "SENTINEL_DO_NOT_ECHO") {
			t.Fatalf("400 response echoed raw input: %s", rec.Body.String())
		}
	}

	// Whitespace (\n, \r\n, \t), CJK, emoji, and punctuation remain allowed and byte-identical.
	host.docBriefMode = outboundcompose.ModeOff
	richBody := "# 标题\r\n\t- 列表项一，含标点！\n- Item 2 🚀\r\n"
	richPayload, _ := json.Marshal(map[string]any{"raw_body": richBody, "ask": "请看\t这里\n"})
	recRich := doPost(string(richPayload), map[string]string{
		assistantwire.RoleHeader:     "full",
		assistantwire.DeviceIDHeader: "dev_paired_1",
	})
	if recRich.Code != http.StatusOK {
		t.Fatalf("rich valid input status=%d body=%s", recRich.Code, recRich.Body.String())
	}
	var respRich assistantwire.OutboundDocBriefResponse
	if err := json.Unmarshal(recRich.Body.Bytes(), &respRich); err != nil || respRich.FinalDoc != richBody {
		t.Fatalf("rich body altered or decode err=%v got=%q", err, respRich.FinalDoc)
	}

	// 6. Wrong method returns 405; non-paired / non-full / extension callers return 403.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/outbound/doc-brief", nil)
	recGet := httptest.NewRecorder()
	handler(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", recGet.Code)
	}
	for _, hdrs := range []map[string]string{
		{assistantwire.RoleHeader: "full"},                                      // missing device ID (jp_ pairing / master style)
		{assistantwire.RoleHeader: "full", assistantwire.DeviceIDHeader: "   "}, // blank device ID
		{assistantwire.RoleHeader: "full", assistantwire.DeviceIDHeader: "dev_1", assistantwire.ExtensionHeader: "ext-1"},
		{assistantwire.ExtensionHeader: "ext-1"},
		{assistantwire.RoleHeader: "answer", assistantwire.DeviceIDHeader: "dev_watch"},
		{assistantwire.RoleHeader: "scoped", assistantwire.DeviceIDHeader: "dev_scoped"},
		{assistantwire.RoleHeader: "read_only", assistantwire.DeviceIDHeader: "dev_ro"},
		{assistantwire.RoleHeader: "readonly", assistantwire.DeviceIDHeader: "dev_ro"},
		{assistantwire.RoleHeader: "peer", assistantwire.DeviceIDHeader: "dev_peer"},
		{assistantwire.RoleHeader: "link", assistantwire.DeviceIDHeader: "dev_link"},
	} {
		if rec := doPost(string(bodyJSON), hdrs); rec.Code != http.StatusForbidden {
			t.Fatalf("headers %v status = %d, want 403", hdrs, rec.Code)
		}
	}
}

type hookFuncProvider struct {
	id string
	fn func(context.Context, outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error)
}

func (p *hookFuncProvider) ID() string { return p.id }
func (p *hookFuncProvider) Prepare(ctx context.Context, req outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
	return p.fn(ctx, req)
}
func (p *hookFuncProvider) Observe(context.Context, outboundhookwire.ObserveEvent) error { return nil }

func TestHandleDocBriefPrepareControlledDocIntentConflictAndReadbackHTTP(t *testing.T) {
	sh := newStubHost(t)
	host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}

	var calls atomic.Int32
	completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		calls.Add(1)
		return outboundcompose.NewCompletionResponse(
			`{"text":"## Rollout Plan\n\nLatency stays within 10~20ms across canary shards. See https://docs.example.com/plan.","pre_send_warnings":["Verify owner sign-off before 100%."]}`,
			false, "doc-core-v1", 80, 32,
		), nil
	}}
	comp := New(host, WithCompleter(completer))

	var handler http.HandlerFunc
	RegisterDocBriefRoute(func(_ string, fn http.HandlerFunc) { handler = fn }, func() *Component { return comp })

	doPost := func(payload []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	// 1. Explicit intent with empty raw_body succeeds, applies PrepareMarkdown (~ -> –), returns action_id & warnings.
	reqBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
		Title:        "Canary Rollout",
		DocKey:       "https://team.feishu.cn/docx/doxcnCtrl1",
		BaseRevision: "rev-1",
		Intent: &assistantwire.OutboundDocIntent{
			Purpose:          assistantwire.OutboundDocIntentPurposeReview,
			RequestedAction:  "Confirm rollout window.",
			DisclosableFacts: []string{"Latency stays within 10~20ms across canary shards."},
			Refs:             []assistantwire.OutboundDocIntentRef{{ID: "DOC-1", Title: "Plan", URL: "https://docs.example.com/plan"}},
		},
	})
	rec1 := doPost(reqBody)
	if rec1.Code != http.StatusOK {
		t.Fatalf("explicit intent status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var resp1 assistantwire.OutboundDocBriefResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Applied || !resp1.ActionID.Valid() || !strings.Contains(resp1.FinalDoc, "10–20ms") ||
		strings.Contains(resp1.FinalDoc, "10~20ms") || len(resp1.PreSendWarnings) != 1 || calls.Load() != 1 {
		t.Fatalf("unexpected phase-1 response: %+v calls=%d", resp1, calls.Load())
	}

	// 2. Phase-2 readback reusing action_id makes 0 extra LLM calls and returns ReadbackVerdict.
	rbBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
		Title:          "Canary Rollout",
		RawBody:        resp1.FinalDoc,
		ActionID:       resp1.ActionID,
		WrittenContent: "<doc><h2>Rollout Plan</h2><p>Latency stays within 10–20ms across canary shards. See https://docs.example.com/plan.</p></doc>",
		ReadbackFormat: assistantwire.DocReadbackFormatXML,
	})
	rec2 := doPost(rbBody)
	if rec2.Code != http.StatusOK {
		t.Fatalf("phase-2 readback status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var resp2 assistantwire.OutboundDocBriefResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || resp2.ReadbackVerdict == nil || resp2.ReadbackVerdict.Status != assistantwire.DocReadbackStatusPassed || !resp2.ReadbackVerdict.OK {
		t.Fatalf("phase-2 readback mismatch: calls=%d verdict=%+v", calls.Load(), resp2.ReadbackVerdict)
	}

	// 3. Revision conflicts return 409 doc_brief_revision_conflict with 0 LLM calls and no echo.
	for _, conflictReq := range []assistantwire.OutboundDocBriefRequest{
		{RawBody: "body", BaseRevision: "rev-1", CurrentRevision: "rev-2", Ask: "SENTINEL_CONFLICT_ECHO"},
		{RawBody: "body", Operation: "partial_edit", CurrentRevision: "rev-2"},
	} {
		rawC, _ := json.Marshal(conflictReq)
		recC := doPost(rawC)
		if recC.Code != http.StatusConflict {
			t.Fatalf("conflict status=%d, want 409 body=%s", recC.Code, recC.Body.String())
		}
		if !strings.Contains(recC.Body.String(), assistantwire.CodeDocBriefRevisionConflict) {
			t.Fatalf("missing conflict code in body: %s", recC.Body.String())
		}
		if strings.Contains(recC.Body.String(), "SENTINEL_CONFLICT_ECHO") {
			t.Fatalf("409 response echoed raw input: %s", recC.Body.String())
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("revision conflicts must burn 0 LLM calls, got calls=%d", calls.Load())
	}

	// 4. Invalid new fields return 400 without echoing input.
	tooManyEmptyRefs := make([]assistantwire.OutboundDocIntentRef, outboundvoice.MaxIntentRefs+1)
	badReqs := []assistantwire.OutboundDocBriefRequest{
		{RawBody: "ok", ReadbackFormat: "html"},
		{RawBody: "ok", ActionID: connectorwire.OutboundEventID("forged_id")},
		{RawBody: "ok", ActionID: connectorwire.OutboundEventID(" " + string(resp1.ActionID))},
		{RawBody: "ok", BaseRevision: strings.Repeat("r", docBriefHTTPMaxRevisionBytes+1)},
		{RawBody: "ok", BaseRevision: "rev\n1"},
		{RawBody: "ok", BaseRevision: " rev-1"},
		{RawBody: "ok", BaseRevision: "rev 1"},
		{RawBody: "ok", CurrentRevision: "rev/1"},
		{RawBody: "ok", WrittenContent: "bad\x00content"},
		{RawBody: "ok", WrittenContent: "   \n\t  "},
		{Intent: &assistantwire.OutboundDocIntent{Purpose: "bogus", DisclosableFacts: []string{"fact"}}},
		{Intent: &assistantwire.OutboundDocIntent{Purpose: assistantwire.OutboundDocIntentPurposeInform, DisclosableFacts: []string{"fact"}, Refs: tooManyEmptyRefs}},
		{Intent: &assistantwire.OutboundDocIntent{Purpose: assistantwire.OutboundDocIntentPurposeInform, DisclosableFacts: []string{"fact"}, Refs: []assistantwire.OutboundDocIntentRef{{URL: " https://docs.example.com/a"}}}},
		{Intent: &assistantwire.OutboundDocIntent{Purpose: assistantwire.OutboundDocIntentPurposeInform, DisclosableFacts: []string{"fact"}, Refs: []assistantwire.OutboundDocIntentRef{{URL: "javascript:alert(1)"}}}},
		{Intent: &assistantwire.OutboundDocIntent{Purpose: assistantwire.OutboundDocIntentPurposeInform}}, // empty raw_body and no facts/requested_action
	}
	for i, bad := range badReqs {
		rawB, _ := json.Marshal(bad)
		recB := doPost(rawB)
		if recB.Code != http.StatusBadRequest {
			t.Fatalf("bad case %d status=%d, want 400 body=%s", i, recB.Code, recB.Body.String())
		}
	}
}

func TestDocBriefPass1ReviewHardeningHTTPAndLedger(t *testing.T) {
	sh := newStubHost(t)
	host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}

	var calls atomic.Int32
	var lastPrompt string
	var mu sync.Mutex
	completer := &funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		calls.Add(1)
		mu.Lock()
		lastPrompt = req.UserPrompt()
		mu.Unlock()
		return outboundcompose.NewCompletionResponse(
			`{"text":"## Review Summary\n\nFull draft body with key metrics 10~20ms and ref https://docs.example.com/spec."}`,
			false, "doc-v1", 80, 30,
		), nil
	}}
	comp := New(host, WithCompleter(completer))

	var handler http.HandlerFunc
	RegisterDocBriefRoute(func(_ string, fn http.HandlerFunc) { handler = fn }, func() *Component { return comp })
	doPost := func(reqBody assistantwire.OutboundDocBriefRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(reqBody)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	// 1. Foreign-channel IM uncovered_bypass action_id MUST be rejected (400) on compose, conflict,
	//    and readback, leaving the IM ActionReceipt completely untouched!
	imBypassID := comp.ActionLedger().RecordUncoveredBypass("", "im", "bash_cli", outboundreceipt.AudienceExternalHuman, "", "")
	for _, tc := range []assistantwire.OutboundDocBriefRequest{
		{RawBody: "body", ActionID: connectorwire.OutboundEventID(imBypassID)},
		{RawBody: "body", ActionID: connectorwire.OutboundEventID(imBypassID), BaseRevision: "r1", CurrentRevision: "r2"},
		{RawBody: "body", ActionID: connectorwire.OutboundEventID(imBypassID), WrittenContent: "body"},
	} {
		rec := doPost(tc)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("foreign IM action_id must return 400, got %d body=%s", rec.Code, rec.Body.String())
		}
		if rIM, ok := comp.ActionLedger().Get(imBypassID); !ok || rIM.PlatformOutcome() != outboundreceipt.PlatformUncoveredBypass || rIM.Channel() != "im" {
			t.Fatalf("foreign IM receipt was corrupted: ok=%v plat=%s ch=%q", ok, rIM.PlatformOutcome(), rIM.Channel())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("foreign-channel rejections must burn 0 LLM calls, got %d", calls.Load())
	}

	// 2. Reusing an already-accounted doc action_id for fresh compose on HTTP MUST return 400 with 0 LLM calls.
	recFirst := doPost(assistantwire.OutboundDocBriefRequest{
		RawBody: "seed",
		Intent: &assistantwire.OutboundDocIntent{
			Purpose:          assistantwire.OutboundDocIntentPurposeReview,
			DisclosableFacts: []string{"Full draft body with key metrics 10~20ms."},
			Refs:             []assistantwire.OutboundDocIntentRef{{ID: "SPEC-1", Title: "Spec", URL: "https://docs.example.com/spec"}},
		},
	})
	if recFirst.Code != http.StatusOK {
		t.Fatalf("seed compose status=%d body=%s", recFirst.Code, recFirst.Body.String())
	}
	var respFirst assistantwire.OutboundDocBriefResponse
	_ = json.Unmarshal(recFirst.Body.Bytes(), &respFirst)
	callsAfterSeed := calls.Load()

	recReuse := doPost(assistantwire.OutboundDocBriefRequest{
		ActionID: respFirst.ActionID,
		Intent: &assistantwire.OutboundDocIntent{
			Purpose:          assistantwire.OutboundDocIntentPurposeReview,
			DisclosableFacts: []string{"Second compose attempt."},
		},
	})
	if recReuse.Code != http.StatusBadRequest || calls.Load() != callsAfterSeed {
		t.Fatalf("reusing doc action_id for fresh compose: status=%d callsDelta=%d, want 400 and 0", recReuse.Code, calls.Load()-callsAfterSeed)
	}

	// 3. Unknown / evicted action_id on Phase-2 pure readback runs deterministic VerifyReadback with
	//    0 LLM calls and 0 new ActionLedger insertions.
	evictedID := connectorwire.OutboundEventID("obe_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee")
	recEvicted := doPost(assistantwire.OutboundDocBriefRequest{
		RawBody:        "## Section\nBody text https://docs.example.com/spec",
		ActionID:       evictedID,
		WrittenContent: "## Section\nBody text https://docs.example.com/spec",
		ReadbackFormat: assistantwire.DocReadbackFormatMarkdown,
	})
	if recEvicted.Code != http.StatusOK || calls.Load() != callsAfterSeed {
		t.Fatalf("evicted Phase-2 readback: status=%d callsDelta=%d body=%s", recEvicted.Code, calls.Load()-callsAfterSeed, recEvicted.Body.String())
	}
	var respEvicted assistantwire.OutboundDocBriefResponse
	_ = json.Unmarshal(recEvicted.Body.Bytes(), &respEvicted)
	if respEvicted.ReadbackVerdict == nil || !respEvicted.ReadbackVerdict.OK {
		t.Fatalf("evicted Phase-2 readback verdict = %+v, want OK", respEvicted.ReadbackVerdict)
	}
	if _, inserted := comp.ActionLedger().Get(string(evictedID)); inserted {
		t.Fatal("evicted Phase-2 readback must NOT insert a fake entry into ActionLedger")
	}

	// 4. Refs-only partial intent + top-level ask + raw_body preserves raw_body on BOTH composed
	//    and degraded paths, and metadata-only intent applies intent.purpose cleanly.
	rawDraft := adaptProposalBody + "\nUnique marker: FULL_RAW_BODY_PRESERVED.\n"
	recPartial := doPost(assistantwire.OutboundDocBriefRequest{
		Title:   "Migration Proposal",
		RawBody: rawDraft,
		Ask:     "Please approve rollout by Friday.",
		Intent: &assistantwire.OutboundDocIntent{
			Refs: []assistantwire.OutboundDocIntentRef{{ID: "SPEC-1", Title: "Spec", URL: "https://docs.example.com/spec"}},
		},
	})
	if recPartial.Code != http.StatusOK {
		t.Fatalf("refs-only partial intent status=%d body=%s", recPartial.Code, recPartial.Body.String())
	}
	mu.Lock()
	gotPrompt := lastPrompt
	mu.Unlock()
	if !strings.Contains(gotPrompt, "FULL_RAW_BODY_PRESERVED") {
		t.Fatalf("refs-only partial intent wiped raw_body from CoreCompose prompt: %s", gotPrompt)
	}
	// Verify degraded path (nil completer) also preserves raw_body.
	compDegrade := New(host)
	var degradeHandler http.HandlerFunc
	RegisterDocBriefRoute(func(_ string, fn http.HandlerFunc) { degradeHandler = fn }, func() *Component { return compDegrade })
	rawPartialJSON, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
		Title:   "Migration Proposal",
		RawBody: rawDraft,
		Ask:     "Please approve rollout by Friday.",
		Intent: &assistantwire.OutboundDocIntent{
			Refs: []assistantwire.OutboundDocIntentRef{{ID: "SPEC-1", Title: "Spec", URL: "https://docs.example.com/spec"}},
		},
	})
	recDeg := httptest.NewRecorder()
	degradeHandler(recDeg, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(rawPartialJSON)))
	var respDeg assistantwire.OutboundDocBriefResponse
	_ = json.Unmarshal(recDeg.Body.Bytes(), &respDeg)
	if !strings.Contains(respDeg.FinalDoc, "FULL_RAW_BODY_PRESERVED") {
		t.Fatalf("refs-only partial intent degraded path wiped raw_body: %q", respDeg.FinalDoc)
	}

	// Metadata-only intent {"purpose":"review"} applies review purpose when top-level purpose omitted.
	metaReq, ok := buildDocBriefRequestFromHTTP(assistantwire.OutboundDocBriefRequest{
		RawBody: "Some body text",
		Intent:  &assistantwire.OutboundDocIntent{Purpose: assistantwire.OutboundDocIntentPurposeReview},
	})
	if !ok || metaReq.Purpose() != visiblewrite.PurposeReview {
		t.Fatalf("metadata-only intent purpose = (%v, %s), want (true, review)", ok, metaReq.Purpose())
	}

	// 5. 36-byte UUID and colon revisions ("v1:42") round-trip through DocWriteLedger without false 409.
	for _, rev := range []string{"550e8400-e29b-41d4-a716-446655440000", "v1:42"} {
		docKey := "https://team.feishu.cn/docx/doxcnRev_" + strings.ReplaceAll(rev, ":", "_")
		comp.DocWriteLedger().Record(docKey, time.Now(), rev, visiblewrite.ProvenanceAgent, "doc_brief", "", visiblewrite.PrivacyExternalShared)
		lRec, found := comp.DocWriteLedger().Lookup(docKey, "", visiblewrite.PrivacyExternalShared)
		if !found || lRec.Revision() != rev {
			t.Fatalf("DocWriteLedger truncated/mangled revision %q -> %q", rev, lRec.Revision())
		}
		recOK := doPost(assistantwire.OutboundDocBriefRequest{
			RawBody:      "ok body",
			DocKey:       docKey,
			BaseRevision: rev,
		})
		if recOK.Code == http.StatusConflict {
			t.Fatalf("matching revision %q falsely triggered 409 Conflict", rev)
		}
	}

	// 6. Readback status=error (e.g. unsupported format on direct Go call) MUST skip RecordPlatformOutcome.
	errRes := comp.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "local doc",
		WithDocBriefActionID(string(respFirst.ActionID)),
		WithDocBriefWrittenContent("remote doc", "html"),
	))
	if errRes.ReadbackVerdict() == nil || errRes.ReadbackVerdict().Status != assistantwire.DocReadbackStatusError {
		t.Fatalf("expected DocReadbackStatusError, got %+v", errRes.ReadbackVerdict())
	}
	if rFirst, _ := comp.ActionLedger().Get(string(respFirst.ActionID)); rFirst.PlatformOutcome() != outboundreceipt.PlatformNone {
		t.Fatalf("readback error must not stamp PlatformSent, got %s", rFirst.PlatformOutcome())
	}

	// 7. Sanitized doc API paths with placeholder "_" fall back to DocRef in DocWriteLedger,
	//    while "_" itself in DocRef is rejected.
	for _, tc := range []struct {
		raw     string
		lookup  string
		wantRec bool
	}{
		{`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/_/blocks/_/children","doc_ref":"doxcnSan1"}`, "feishu:docx/doxcnSan1", true},
		{`{"command":"lark-cli","method":"PATCH","path":"/open-apis/doc/v2/_/batch_update","doc_ref":"doccnSan2"}`, "feishu:docs/doccnSan2", true},
		{`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/_/blocks/_/children","doc_ref":"_"}`, "", false},
	} {
		got := comp.RecordNodeDocWrite(json.RawMessage(tc.raw))
		if got != tc.wantRec {
			t.Fatalf("RecordNodeDocWrite(%s) = %v, want %v", tc.raw, got, tc.wantRec)
		}
		if tc.wantRec {
			if _, ok := comp.DocWriteLedger().Lookup(tc.lookup, "", visiblewrite.PrivacyExternalShared); !ok {
				t.Fatalf("expected %s in DocWriteLedger after sanitized path record", tc.lookup)
			}
		}
	}
}
