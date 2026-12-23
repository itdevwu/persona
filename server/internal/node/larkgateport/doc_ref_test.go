package larkgateport

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestExtractGateMessageRef(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"data snake", `{"data":{"message_id":"om_1","messageId":"om_2"},"message_id":"om_3"}`, "om_1"},
		{"data camel", `{"data":{"messageId":"om_2"}}`, "om_2"},
		{"top snake", `{"message_id":"om_3"}`, "om_3"},
		{"top camel", `{"messageId":"om_4"}`, "om_4"},
		{"non-string ignored", `{"data":{"message_id":123},"message_id":"om_5"}`, "om_5"},
		{"data wrong type", `{"data":[],"message_id":"om_6"}`, "om_6"},
		{"invalid json", `{"message_id":"om_7"`, ""},
		{"empty", ``, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractGateMessageRef([]byte(tc.body)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtractGateDocRef(t *testing.T) {
	overlongURL := "https://docs.example.com/docx/" + strings.Repeat("a", 520)
	overlongToken := strings.Repeat("x", 140)
	cases := []struct {
		name  string
		route string
		req   string
		resp  string
		want  string
	}{
		{
			name:  "resp data.document.document_id",
			route: "/open-apis/docx/v1/documents",
			resp:  `{"code":0,"data":{"document":{"document_id":"doxcnCreated01"}}}`,
			want:  "doxcnCreated01",
		},
		{
			name:  "resp data.doc_token",
			route: "/open-apis/docx/v1/documents",
			resp:  `{"data":{"doc_token":"doxcnTok02"}}`,
			want:  "doxcnTok02",
		},
		{
			name:  "resp url strips query fragment and userinfo",
			route: "/documents/edit/table",
			resp:  `{"url":"https://user:secret@team.example.com/docx/doxcnUrl03?token=abc&x=1#sec"}`,
			want:  "https://team.example.com/docx/doxcnUrl03",
		},
		{
			name:  "resp data.url wins over req",
			route: "/documents/edit",
			req:   `{"url":"https://team.example.com/docx/doxcnReq"}`,
			resp:  `{"data":{"url":"https://team.example.com/docx/doxcnResp?sig=1"}}`,
			want:  "https://team.example.com/docx/doxcnResp",
		},
		{
			name:  "resp priority document_id over url",
			route: "/open-apis/docx/v1/documents",
			resp:  `{"document_id":"doxcnTop04","url":"https://team.example.com/docx/doxcnOther"}`,
			want:  "doxcnTop04",
		},
		{
			name:  "req url fallback strips query",
			route: "/documents/edit/table",
			req:   `{"url":"https://team.feishu.cn/docx/doxcnEdit05?from=copy#top"}`,
			resp:  `{"ok":true}`,
			want:  "https://team.feishu.cn/docx/doxcnEdit05",
		},
		{
			name:  "req doc_token fallback",
			route: "/documents/edit",
			req:   `{"doc_token":"doxcnReqTok06"}`,
			want:  "doxcnReqTok06",
		},
		{
			name:  "req doc_url fallback",
			route: "/documents/edit",
			req:   `{"doc_url":"https://docs.example.com/d/doc07?k=v"}`,
			want:  "https://docs.example.com/d/doc07",
		},
		{
			name:  "req file_token with wiki file_type preserves canonical prefix",
			route: "/documents/edit",
			req:   `{"file_token":"wikcnFile08","file_type":"wiki"}`,
			want:  "feishu:wiki/wikcnFile08",
		},
		{
			name:  "req file_token with doc file_type uses feishu:docs/",
			route: "/documents/edit",
			req:   `{"file_token":"doccnFile08","file_type":"doc"}`,
			want:  "feishu:docs/doccnFile08",
		},
		{
			name:  "req file_token with docx file_type uses feishu:docx/",
			route: "/documents/edit",
			req:   `{"file_token":"doxcnFile08","file_type":"docx"}`,
			want:  "feishu:docx/doxcnFile08",
		},
		{
			name:  "req file_token already prefixed or URL preserved",
			route: "/documents/edit",
			req:   `{"file_token":"feishu:wiki/wikcnPref08","file_type":"doc"}`,
			want:  "feishu:wiki/wikcnPref08",
		},
		{
			name:  "req file_token with wiki/ prefix normalized",
			route: "/documents/edit",
			req:   `{"file_token":"wiki/wikcnSlash08","file_type":"doc"}`,
			want:  "feishu:wiki/wikcnSlash08",
		},
		{
			name:  "req file_token as URL strips query",
			route: "/documents/edit",
			req:   `{"file_token":"https://team.feishu.cn/wiki/wikcnUrl08?a=1","file_type":"wiki"}`,
			want:  "https://team.feishu.cn/wiki/wikcnUrl08",
		},
		{
			name:  "req file_token ignored for non-doc file_type",
			route: "/documents/edit",
			req:   `{"file_token":"imgFile09","file_type":"image"}`,
			want:  "",
		},
		{
			name:  "route path fallback open-apis docx",
			route: "/open-apis/docx/v1/documents/doxcnPath10/blocks/blk_1/children?document_revision_id=-1",
			want:  "doxcnPath10",
		},
		{
			name:  "route path fallback open-apis doc v2",
			route: "/open-apis/doc/v2/doccnPath11/batch_update",
			want:  "doccnPath11",
		},
		{
			name:  "route path fallback short docs",
			route: "/docs/doccnShort12",
			want:  "doccnShort12",
		},
		{
			name:  "route path reserved edit rejected without body ref",
			route: "/documents/edit/table",
			want:  "",
		},
		{
			name:  "route path reserved comments rejected without body ref",
			route: "/documents/comments/123/replies",
			want:  "",
		},
		{
			name:  "blocks convert utility route ignored",
			route: "/open-apis/docx/v1/documents/blocks/convert",
			req:   `{"document_id":"doxcnShouldIgnore"}`,
			want:  "",
		},
		{
			name:  "open-apis doc convert utility route ignored",
			route: "/open-apis/doc/v1/convert",
			req:   `{"document_id":"doxcnShouldIgnore"}`,
			want:  "",
		},
		{
			name:  "path traversal literal dotdot rejected",
			route: "/docs/../conversations/c1/messages",
			resp:  `{"document_id":"doxcnTrav1"}`,
			want:  "",
		},
		{
			name:  "path traversal encoded dotdot rejected",
			route: "/documents/edit/%2e%2e/%2e%2e/im",
			resp:  `{"document_id":"doxcnTrav2"}`,
			want:  "",
		},
		{
			name:  "path traversal encoded slash rejected",
			route: "/docs/%2e%2e%2fconversations/c1",
			resp:  `{"document_id":"doxcnTrav3"}`,
			want:  "",
		},
		{
			name:  "path fragment rejected before query strip",
			route: "/docs/doxcn1#frag?x=1",
			want:  "",
		},
		{
			name:  "path empty intermediate segment rejected",
			route: "/docs//doxcn1",
			want:  "",
		},
		{
			name:  "path backslash rejected",
			route: `/docs\doxcn1`,
			resp:  `{"document_id":"doxcnBack"}`,
			want:  "",
		},
		{
			name:  "path control char rejected",
			route: "/docs/doxcn1\n",
			resp:  `{"document_id":"doxcnCtrl"}`,
			want:  "",
		},
		{
			name:  "reserved export segment rejected",
			route: "/documents/export",
			want:  "",
		},
		{
			name:  "resp business error code does not fall back to req or path",
			route: "/open-apis/docx/v1/documents/doxcnPathFail",
			req:   `{"document_id":"doxcnReqFail"}`,
			resp:  `{"code":999,"data":{"document_id":"doxcnRespFail"}}`,
			want:  "",
		},
		{
			name:  "resp ok false does not fall back",
			route: "/documents/edit",
			req:   `{"doc_token":"doxcnReqFail"}`,
			resp:  `{"ok":false}`,
			want:  "",
		},
		{
			name:  "resp object error does not fall back",
			route: "/documents/edit",
			req:   `{"doc_token":"doxcnReqFail"}`,
			resp:  `{"error":{"code":403,"message":"denied"}}`,
			want:  "",
		},
		{
			name:  "IM route ignored even with doc url",
			route: "/open-apis/im/v1/messages",
			req:   `{"url":"https://team.feishu.cn/docx/doxcnIM"}`,
			resp:  `{"data":{"document_id":"doxcnIM"}}`,
			want:  "",
		},
		{
			name:  "conversations route ignored",
			route: "/conversations/c1/messages",
			resp:  `{"data":{"doc_token":"doxcnConv"}}`,
			want:  "",
		},
		{
			name:  "control char and newline rejected",
			route: "/documents/edit",
			resp:  `{"doc_token":"doxcnBad\ninject"}`,
			want:  "",
		},
		{
			name:  "raw body prose rejected in url and doc_token",
			route: "/documents/edit",
			req:   `{"url":"not a url just raw document prose","doc_token":"hello world body text"}`,
			want:  "",
		},
		{
			name:  "overlong url rejected",
			route: "/documents/edit",
			resp:  `{"url":"` + overlongURL + `"}`,
			want:  "",
		},
		{
			name:  "overlong token rejected",
			route: "/documents/edit",
			resp:  `{"doc_token":"` + overlongToken + `"}`,
			want:  "",
		},
		{
			name:  "non-http url scheme rejected",
			route: "/documents/edit",
			req:   `{"url":"file:///etc/passwd"}`,
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractGateDocRef(tc.route, []byte(tc.req), []byte(tc.resp))
			if got != tc.want {
				t.Fatalf("ExtractGateDocRef(%q) = %q, want %q", tc.route, got, tc.want)
			}
			if len(got) > maxGateDocRefBytes {
				t.Fatalf("len(got) = %d exceeds cap %d", len(got), maxGateDocRefBytes)
			}
		})
	}
}

func TestObservePostToolDocWrite(t *testing.T) {
	t.Run("create extracts url from stdout JSON and strips query", func(t *testing.T) {
		in := `{"command":"lark-cli docs +create --title 'Quarterly Plan' --content @/definitely/does/not/exist/file.md"}`
		resp := `{"exit_code":0,"stdout":"{\"code\":0,\"data\":{\"url\":\"https://team.feishu.cn/docx/doxcnCli01?from=cli#h1\"}}"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(resp))
		if !ok {
			t.Fatal("expected observation")
		}
		if obs.Command() != "lark-cli" || obs.Method() != http.MethodPost || obs.Path() != "/docs/+create" ||
			obs.DocRef() != "https://team.feishu.cn/docx/doxcnCli01" {
			t.Fatalf("unexpected obs: cmd=%q method=%q path=%q ref=%q", obs.Command(), obs.Method(), obs.Path(), obs.DocRef())
		}
	})

	t.Run("update uses --doc flag with quotes and never reads @file", func(t *testing.T) {
		in := `{"command":"lark-cli docs +update --doc \"doxcnUpd02\" --content @/nonexistent/secret-plan.md"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(`{"stdout":"updated"}`))
		if !ok || obs.Path() != "/docs/+update" || obs.DocRef() != "doxcnUpd02" {
			t.Fatalf("got ok=%v path=%q ref=%q", ok, obs.Path(), obs.DocRef())
		}
	})

	t.Run("update uses --doc=url and strips query", func(t *testing.T) {
		in := `{"command":"/usr/local/bin/lark-cli --profile work docs +update --doc=https://team.larkoffice.com/wiki/wikcnCli03?tab=2"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), nil)
		if !ok || obs.DocRef() != "https://team.larkoffice.com/wiki/wikcnCli03" {
			t.Fatalf("got ok=%v ref=%q", ok, obs.DocRef())
		}
	})

	t.Run("create extracts document_id from nested stdout JSON", func(t *testing.T) {
		in := `{"command":"cd /tmp && lark-cli docs +create --title 'Spec'"}`
		resp := `{"stdout":"info: ok\n{\"code\":0,\"data\":{\"document_id\":\"doxcnCli04\"}}"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(resp))
		if !ok || obs.DocRef() != "doxcnCli04" {
			t.Fatalf("got ok=%v ref=%q", ok, obs.DocRef())
		}
	})

	t.Run("create extracts plain relative docx path", func(t *testing.T) {
		in := `{"command":"lark-cli docs +create --title 'Spec'"}`
		resp := `{"stdout":"Created /docx/doxcnRel05 successfully"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(resp))
		if !ok || obs.DocRef() != "feishu:docx/doxcnRel05" {
			t.Fatalf("got ok=%v ref=%q", ok, obs.DocRef())
		}
	})

	t.Run("PostToolDocWriteEvent emits observe-only LarkSent or flags missingRef", func(t *testing.T) {
		in := `{"command":"lark-cli docs +create --title 'Spec'"}`
		sent, ok, noRef := PostToolDocWriteEvent("Bash", []byte(in), []byte(`{"stdout":"{\"document_id\":\"doxcnEvt06\"}"}`), "sess-1")
		if !ok || noRef || sent.LetThrough.Kind != proto.LarkThroughObserve || sent.DocRef != "doxcnEvt06" || sent.SessionID != "sess-1" || sent.Text != "" {
			t.Fatalf("unexpected event: ok=%v noRef=%v sent=%+v", ok, noRef, sent)
		}
		_, ok, noRef = PostToolDocWriteEvent("Bash", []byte(in), []byte(`{"stdout":"done"}`), "sess-1")
		if ok || !noRef {
			t.Fatalf("expected missingRef=true when no doc ref, got ok=%v noRef=%v", ok, noRef)
		}
		// Local filesystem path must not be mistaken for a /docs/<token> ref.
		_, ok, noRef = PostToolDocWriteEvent("Bash", []byte(in), []byte(`{"stdout":"read /tmp/docs/localfile done"}`), "sess-1")
		if ok || !noRef {
			t.Fatalf("local path falsely treated as doc ref: ok=%v noRef=%v", ok, noRef)
		}
	})

	t.Run("failures, dry-run, non-bash, and unrelated commands ignored", func(t *testing.T) {
		cases := []struct {
			name string
			tool string
			in   string
			resp string
		}{
			{"non-bash", "Read", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{}`},
			{"echo string", "Bash", `{"command":"echo 'lark-cli docs +create --doc doxcn1'"}`, `{}`},
			{"im message mentioning docs", "Bash", `{"command":"lark-cli im +messages-send --text 'docs +create'"}`, `{"stdout":"https://team.feishu.cn/docx/doxcn1"}`},
			{"docs fetch read", "Bash", `{"command":"lark-cli docs +fetch --doc doxcn1"}`, `{}`},
			{"dry run", "Bash", `{"command":"lark-cli docs +update --dry-run --doc doxcn1"}`, `{}`},
			{"nonzero exit_code", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"exit_code":1}`},
			{"is_error true", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"is_error":true}`},
			{"interrupted", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"interrupted":true}`},
			{"nested api error code", "Bash", `{"command":"lark-cli docs +create"}`, `{"stdout":"{\"code\":999,\"data\":{\"document_id\":\"doxcnBad\"}}"}`},
			{"error text prefix", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `"Error: permission denied"`},
			{"exit status text", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"stdout":"Exit code 2"}`},
			{"doc flag is @file", "Bash", `{"command":"lark-cli docs +update --doc @/nonexistent/id"}`, `{}`},
			{"missing ref", "Bash", `{"command":"lark-cli docs +create"}`, `{"stdout":"ok"}`},
			{"error object in response", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"error":{"code":403,"message":"denied"}}`},
			{"error bool true in response", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"error":true}`},
			{"error numeric nonzero", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"error":403}`},
			{"error array nonempty", "Bash", `{"command":"lark-cli docs +update --doc doxcn1"}`, `{"error":["boom"]}`},
			{"ndjson info then error", "Bash", `{"command":"lark-cli docs +create"}`, `{"stdout":"{\"level\":\"info\",\"data\":{\"document_id\":\"doxcnBad\"}}\n{\"code\":999,\"ok\":false}"}`},
			{"ndjson success then error object", "Bash", `{"command":"lark-cli docs +create"}`, `{"stdout":"{\"code\":0,\"data\":{\"document_id\":\"doxcnBad\"}}\n{\"error\":{\"code\":500}}"}`},
			{"create ignores --url alias", "Bash", `{"command":"lark-cli docs +create --url https://team.feishu.cn/docx/doxcnTpl"}`, `{"stdout":"ok"}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if obs, ok := ObservePostToolDocWrite(tc.tool, []byte(tc.in), []byte(tc.resp)); ok {
					t.Fatalf("expected ignored, got %+v", obs)
				}
			})
		}
	})

	t.Run("falsy error fields are not treated as failure", func(t *testing.T) {
		in := `{"command":"lark-cli docs +update --doc doxcnOk"}`
		for _, resp := range []string{
			`{"error":null}`, `{"error":false}`, `{"error":""}`, `{"error":"   "}`, `{"error":0}`, `{"error":{}}`, `{"error":[]}`,
		} {
			if obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(resp)); !ok || obs.DocRef() != "doxcnOk" {
				t.Fatalf("resp %s falsely failed: ok=%v obs=%+v", resp, ok, obs)
			}
		}
	})

	t.Run("ndjson info then success extracts ref", func(t *testing.T) {
		in := `{"command":"lark-cli docs +create --title 'Spec'"}`
		resp := `{"stdout":"{\"level\":\"info\",\"msg\":\"starting\"}\n{not json}\n{\"code\":0,\"data\":{\"document_id\":\"doxcnNdjson1\"}}"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(resp))
		if !ok || obs.DocRef() != "doxcnNdjson1" {
			t.Fatalf("got ok=%v ref=%q", ok, obs.DocRef())
		}
	})

	t.Run("url scan stops at CJK punctuation", func(t *testing.T) {
		in := `{"command":"lark-cli docs +create --title 'Spec'"}`
		resp := `{"stdout":"已创建文档：https://team.feishu.cn/docx/doxcnCjk01?from=cli，请查看。"}`
		obs, ok := ObservePostToolDocWrite("Bash", []byte(in), []byte(resp))
		if !ok || obs.DocRef() != "https://team.feishu.cn/docx/doxcnCjk01" {
			t.Fatalf("got ok=%v ref=%q", ok, obs.DocRef())
		}
	})

	t.Run("cli flag aliases space and equals separated", func(t *testing.T) {
		for _, cmd := range []string{
			"lark-cli docs +update --doc-id doxcnAlias1",
			"lark-cli docs +update --doc-id=doxcnAlias1",
			"lark-cli docs +update --doc-token doxcnAlias1",
			"lark-cli docs +update --doc-token=doxcnAlias1",
			"lark-cli docs +update --document doxcnAlias1",
			"lark-cli docs +update --document=doxcnAlias1",
			"lark-cli docs +update --doc-url https://team.feishu.cn/docx/doxcnAlias1?x=1",
			"lark-cli docs +update --doc-url=https://team.feishu.cn/docx/doxcnAlias1",
			"lark-cli docs +update --url https://team.feishu.cn/docx/doxcnAlias1",
			"lark-cli docs +update --url=https://team.feishu.cn/docx/doxcnAlias1",
		} {
			obs, ok := ObservePostToolDocWrite("Bash", []byte(`{"command":"`+cmd+`"}`), nil)
			if !ok || !strings.Contains(obs.DocRef(), "doxcnAlias1") {
				t.Fatalf("cmd %q failed: ok=%v ref=%q", cmd, ok, obs.DocRef())
			}
		}
	})

	t.Run("multi-command emits deduped events and avoids ambiguous response borrowing", func(t *testing.T) {
		in := `{"command":"lark-cli docs +update --doc doxcnA && lark-cli docs +update --doc doxcnB && lark-cli docs +update --doc doxcnA"}`
		events, noRef := PostToolDocWriteEvents("Bash", []byte(in), []byte(`{"stdout":"ok"}`), "sess-m")
		if noRef || len(events) != 2 || events[0].DocRef != "doxcnA" || events[1].DocRef != "doxcnB" {
			t.Fatalf("got events=%+v noRef=%v", events, noRef)
		}

		// When one of two commands lacks a flag, do not borrow the single response ref into it.
		inMixed := `{"command":"lark-cli docs +create --title 'A' && lark-cli docs +update --doc doxcnB"}`
		events, noRef = PostToolDocWriteEvents("Bash", []byte(inMixed), []byte(`{"stdout":"{\"document_id\":\"doxcnAmbig\"}"}`), "sess-m")
		if !noRef || len(events) != 1 || events[0].DocRef != "doxcnB" {
			t.Fatalf("ambiguous multi-cmd got events=%+v noRef=%v", events, noRef)
		}
	})
}

func TestPostToolLarkWriteEventsAllBypassClassesPrivacyAndActionID(t *testing.T) {
	t.Run("all_bypass_classes_and_missing_doc_ref_emission", func(t *testing.T) {
		cases := []struct {
			name         string
			cmd          string
			resp         string
			wantMethod   string
			wantPath     string
			wantDocRef   string
			wantNoRef    bool
			wantAction   proto.OutboundActionID
			forbidSubstr []string
		}{
			{
				name:       "docs_create_with_ref",
				cmd:        `lark-cli docs +create --title 'Design Spec' --content @/nonexistent/secret.md`,
				resp:       `{"exit_code":0,"stdout":"{\"code\":0,\"data\":{\"url\":\"https://team.feishu.cn/docx/doxcnBypass1?from=cli\"}}"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/docs/+create",
				wantDocRef: "https://team.feishu.cn/docx/doxcnBypass1",
			},
			{
				name:       "docs_create_without_ref_still_emits_anonymous_event",
				cmd:        `lark-cli docs +create --title 'No Ref Spec'`,
				resp:       `{"exit_code":0,"stdout":"created ok"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/docs/+create",
				wantDocRef: "",
				wantNoRef:  true,
			},
			{
				name:       "docs_update_with_ref",
				cmd:        `lark-cli docs +update --doc doxcnUpdBypass2 --markdown 'body text'`,
				resp:       `{"exit_code":0,"stdout":"ok"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/docs/+update",
				wantDocRef: "doxcnUpdBypass2",
			},
			{
				name:       "docs_block_replace",
				cmd:        `lark-cli docs +block-replace --doc doxcnBlkBypass3 --block-id blk_1 --markdown 'replaced'`,
				resp:       `{"exit_code":0,"stdout":"ok"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/docs/+block-replace",
				wantDocRef: "doxcnBlkBypass3",
			},
			{
				name:       "docs_block_replace_underscore_alias",
				cmd:        `lark-cli docs +block_replace --doc doxcnBlkBypass3b --block blk_1`,
				resp:       `{"exit_code":0,"stdout":"ok"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/docs/+block-replace",
				wantDocRef: "doxcnBlkBypass3b",
			},
			{
				name:         "im_messages_send_zero_pii",
				cmd:          `lark-cli im +messages-send --receive-id oc_secretchat1 --receive-id-type chat_id --msg-type text --text 'SECRET_IM_BODY_123'`,
				resp:         `{"exit_code":0,"stdout":"{\"code\":0,\"data\":{\"message_id\":\"om_secretmsg1\"}}"}`,
				wantMethod:   http.MethodPost,
				wantPath:     "/im/+messages-send",
				forbidSubstr: []string{"SECRET_IM_BODY_123", "oc_secretchat1", "om_secretmsg1"},
			},
			{
				name:         "im_messages_reply_zero_pii",
				cmd:          `lark-cli im +messages-reply --message-id om_secretmsg2 --text 'SECRET_REPLY_456' --uuid req_1`,
				resp:         `{"exit_code":0,"stdout":"{\"code\":0,\"data\":{\"message_id\":\"om_secretreply2\"}}"}`,
				wantMethod:   http.MethodPost,
				wantPath:     "/im/+messages-reply",
				forbidSubstr: []string{"SECRET_REPLY_456", "om_secretmsg2", "om_secretreply2"},
			},
			{
				name:         "api_post_docx_blocks",
				cmd:          `lark-cli api POST "/open-apis/docx/v1/documents/doxcnApi4/blocks/blk_9/children?document_revision_id=5" --body '{"children":[]}'`,
				resp:         `{"exit_code":0,"stdout":"{\"code\":0}"}`,
				wantMethod:   http.MethodPost,
				wantPath:     "/open-apis/docx/v1/documents/_/blocks/_/children",
				wantDocRef:   "doxcnApi4",
				forbidSubstr: []string{"blk_9", "document_revision_id"},
			},
			{
				name:       "api_patch_doc_with_X_flag",
				cmd:        `lark-cli api -X PATCH /open-apis/doc/v2/doccnApi5/batch_update -d '{"requests":[]}'`,
				resp:       `{"exit_code":0,"stdout":"{\"code\":0}"}`,
				wantMethod: http.MethodPatch,
				wantPath:   "/open-apis/doc/v2/_/batch_update",
				wantDocRef: "doccnApi5",
			},
			{
				name:         "api_put_im_message_edit_5seg",
				cmd:          `lark-cli api PUT /open-apis/im/v1/messages/om_edit123 -d '{"content":"SECRET"}'`,
				resp:         `{"exit_code":0}`,
				wantMethod:   http.MethodPut,
				wantPath:     "/open-apis/im/v1/messages/_",
				forbidSubstr: []string{"om_edit123", "SECRET"},
			},
			{
				name:         "api_patch_im_message_edit_5seg",
				cmd:          `lark-cli api PATCH /open-apis/im/v1/messages/om_patch123 --data-raw '{"content":"SECRET"}'`,
				resp:         `{"exit_code":0}`,
				wantMethod:   http.MethodPatch,
				wantPath:     "/open-apis/im/v1/messages/_",
				forbidSubstr: []string{"om_patch123", "SECRET"},
			},
			{
				name:         "im_messages_edit_and_native_subcommands",
				cmd:          `lark-cli im +messages-edit --message-id om_e1 --text 'SECRET_EDIT'`,
				resp:         `{"exit_code":0}`,
				wantMethod:   http.MethodPatch,
				wantPath:     "/im/+messages-edit",
				forbidSubstr: []string{"om_e1", "SECRET_EDIT"},
			},
			{
				name:       "im_messages_native_create",
				cmd:        `lark-cli im messages create --receive-id oc_1 --data-binary '{"content":"hi"}'`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/messages/create",
			},
			{
				name:       "im_messages_native_patch",
				cmd:        `lark-cli im messages patch --message-id om_1 --body-file /tmp/body.json`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPatch,
				wantPath:   "/im/messages/patch",
			},
			{
				name:       "im_messages_native_forward",
				cmd:        `lark-cli im messages forward --message-id om_1 --receive-id oc_2`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/messages/forward",
			},
			{
				name:       "subshell_sh_c_and_bash_lc",
				cmd:        `bash -lc 'lark-cli im +messages-send --chat-id oc_1 --text hi'`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
			},
			{
				name:       "subshell_nested_depth2_with_dynamic_msg_id",
				cmd:        `/bin/sh -c "bash -c 'lark-cli api POST /open-apis/im/v1/messages/\$MSG_ID/reply?receive_id_type=\$TYPE -d\"{}\"' "`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/open-apis/im/v1/messages/_/reply",
			},
			{
				name:         "dynamic_doc_id_never_leaks_dollar_or_underscore_into_doc_ref",
				cmd:          `lark-cli api POST "/open-apis/docx/v1/documents/$DOC_ID/blocks/$BLK_ID/children?document_revision_id=$REV" -d'{"children":[]}'`,
				resp:         `{"exit_code":0}`,
				wantMethod:   http.MethodPost,
				wantPath:     "/open-apis/docx/v1/documents/_/blocks/_/children",
				wantDocRef:   "",
				wantNoRef:    true,
				forbidSubstr: []string{"$", "DOC_ID", "BLK_ID"},
			},
			{
				name:       "wrappers_env_dynamic_unset_timeout_sudo_nice_exec_compact_d",
				cmd:        `sudo -u bot nice -n 5 timeout -s TERM 15s env -u UNRELATED FOO="$BAR" -- exec /usr/local/bin/lark-cli --query a=b -q c=d --timeout 5s api -d'{"content":"x"}' -- /open-apis/im/v1/messages`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/open-apis/im/v1/messages",
			},
			{
				name:       "double_dash_before_subcommand_positionals",
				cmd:        `lark-cli -- im +messages-send`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
			},
			{
				name:       "env_ignore_clears_inherited_action_id",
				cmd:        `PERSONA_OUTBOUND_ACTION_ID=obe_0123456789abcdef0123456789abcdef env -i lark-cli im +messages-send --chat-id oc_1 --text hi`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
				wantAction: "",
			},
			{
				name:       "env_unset_action_id_clears_inherited_action_id",
				cmd:        `PERSONA_OUTBOUND_ACTION_ID=obe_0123456789abcdef0123456789abcdef env -u PERSONA_OUTBOUND_ACTION_ID lark-cli im +messages-send --chat-id oc_1 --text hi`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
				wantAction: "",
			},
			{
				name:       "help_as_flag_value_still_detected",
				cmd:        `lark-cli im +messages-send --chat-id oc_1 --text --help`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
			},
			{
				name:       "opaque_om_segment_in_docx_path_rejected_from_doc_ref",
				cmd:        `lark-cli api POST /open-apis/docx/v1/documents/om_opaque99/blocks/blk_1/children -d '{}'`,
				resp:       `{"exit_code":0}`,
				wantMethod: http.MethodPost,
				wantPath:   "/open-apis/docx/v1/documents/_/blocks/_/children",
				wantDocRef: "",
				wantNoRef:  true,
			},
			{
				name:         "api_post_im_messages_strips_query",
				cmd:          `lark-cli api POST "/open-apis/im/v1/messages?receive_id_type=open_id&uuid=u1" -H "Content-Type: application/json" -d '{"receive_id":"ou_secretuser","content":"SECRET_API_BODY"}'`,
				resp:         `{"exit_code":0,"stdout":"{\"code\":0,\"data\":{\"message_id\":\"om_secretapi1\"}}"}`,
				wantMethod:   http.MethodPost,
				wantPath:     "/open-apis/im/v1/messages",
				forbidSubstr: []string{"ou_secretuser", "SECRET_API_BODY", "om_secretapi1", "receive_id_type"},
			},
			{
				name:         "api_post_im_reply_scrubs_om_id",
				cmd:          `lark-cli api --method POST /open-apis/im/v1/messages/om_secret999/reply --data '{"content":"SECRET_REPLY"}'`,
				resp:         `{"exit_code":0,"stdout":"{\"code\":0}"}`,
				wantMethod:   http.MethodPost,
				wantPath:     "/open-apis/im/v1/messages/_/reply",
				forbidSubstr: []string{"om_secret999", "SECRET_REPLY"},
			},
			{
				name:       "action_id_from_call_assigns",
				cmd:        `PERSONA_OUTBOUND_ACTION_ID=obe_0123456789abcdef0123456789abcdef lark-cli docs +create --title 'Covered'`,
				resp:       `{"exit_code":0,"stdout":"{\"document_id\":\"doxcnCov1\"}"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/docs/+create",
				wantDocRef: "doxcnCov1",
				wantAction: "obe_0123456789abcdef0123456789abcdef",
			},
			{
				name:       "action_id_from_env_wrapper_normalized_lower",
				cmd:        `env PERSONA_OUTBOUND_ACTION_ID=obe_0123456789ABCDEF0123456789ABCDEF lark-cli im +messages-send --chat-id oc_1 --text hi`,
				resp:       `{"exit_code":0,"stdout":"{\"code\":0}"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
				wantAction: "obe_0123456789abcdef0123456789abcdef",
			},
			{
				name:       "uppercase_prefix_action_id_rejected",
				cmd:        `env PERSONA_OUTBOUND_ACTION_ID=OBE_0123456789ABCDEF0123456789ABCDEF lark-cli im +messages-send --chat-id oc_1 --text hi`,
				resp:       `{"exit_code":0,"stdout":"{\"code\":0}"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
				wantAction: "",
			},
			{
				name:       "invalid_forged_action_id_dropped",
				cmd:        `PERSONA_OUTBOUND_ACTION_ID=forged_token_123 lark-cli im +messages-send --chat-id oc_1 --text hi`,
				resp:       `{"exit_code":0,"stdout":"{\"code\":0}"}`,
				wantMethod: http.MethodPost,
				wantPath:   "/im/+messages-send",
				wantAction: "",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				inJSON, _ := json.Marshal(map[string]string{"command": tc.cmd})
				events, noRef := PostToolLarkWriteEvents("Bash", inJSON, []byte(tc.resp), "sess-fi6")
				if len(events) != 1 || noRef != tc.wantNoRef {
					t.Fatalf("got len(events)=%d noRef=%v (want 1, %v): %+v", len(events), noRef, tc.wantNoRef, events)
				}
				ev := events[0]
				if ev.Command != "lark-cli" || ev.Method != tc.wantMethod || ev.Path != tc.wantPath ||
					ev.DocRef != tc.wantDocRef || ev.OutboundActionID != tc.wantAction ||
					ev.LetThrough.Kind != proto.LarkThroughObserve || ev.Text != "" || ev.MessageRef != "" {
					t.Fatalf("event mismatch: %+v", ev)
				}
				rawEv, _ := json.Marshal(ev)
				for _, f := range tc.forbidSubstr {
					if strings.Contains(string(rawEv), f) {
						t.Fatalf("event leaked forbidden secret/ID %q: %s", f, string(rawEv))
					}
				}
			})
		}
	})

	t.Run("distinct_anonymous_im_sends_not_collapsed", func(t *testing.T) {
		inJSON, _ := json.Marshal(map[string]string{
			"command": `lark-cli im +messages-send --chat-id oc_1 --text a && lark-cli im +messages-send --chat-id oc_2 --text b`,
		})
		events, noRef := PostToolLarkWriteEvents("Bash", inJSON, []byte(`{"exit_code":0}`), "sess-multi")
		if noRef || len(events) != 2 {
			t.Fatalf("expected 2 distinct IM bypass events, got len=%d noRef=%v", len(events), noRef)
		}
	})

	t.Run("zero_false_positives_on_reads_dry_run_errors_convert_reactions", func(t *testing.T) {
		ignored := []struct {
			name string
			tool string
			cmd  string
			resp string
		}{
			{"non_bash_tool", "Read", `lark-cli im +messages-send --text hi`, `{}`},
			{"dry_run_im", "Bash", `lark-cli im +messages-send --dry-run --chat-id oc_1 --text hi`, `{}`},
			{"dry_run_block_replace", "Bash", `lark-cli docs +block-replace --dry-run --doc doxcn1`, `{}`},
			{"nonzero_exit", "Bash", `lark-cli im +messages-send --chat-id oc_1 --text hi`, `{"exit_code":1}`},
			{"api_error_json", "Bash", `lark-cli im +messages-send --chat-id oc_1 --text hi`, `{"stdout":"{\"code\":99991663}"}`},
			{"docs_fetch_read", "Bash", `lark-cli docs +fetch --doc doxcn1`, `{}`},
			{"im_messages_list_read", "Bash", `lark-cli im +messages-list --chat-id oc_1`, `{}`},
			{"api_get_im", "Bash", `lark-cli api GET /open-apis/im/v1/messages`, `{}`},
			{"api_head_docx", "Bash", `lark-cli api HEAD /open-apis/docx/v1/documents/doxcn1`, `{}`},
			{"api_delete_im", "Bash", `lark-cli api DELETE /open-apis/im/v1/messages/om_1`, `{}`},
			{"api_default_get_no_body", "Bash", `lark-cli api /open-apis/im/v1/messages`, `{}`},
			{"api_blocks_convert", "Bash", `lark-cli api POST /open-apis/docx/v1/documents/blocks/convert -d '{}'`, `{}`},
			{"api_im_reactions", "Bash", `lark-cli api POST /open-apis/im/v1/messages/om_1/reactions -d '{}'`, `{}`},
			{"api_im_read_users", "Bash", `lark-cli api POST /open-apis/im/v1/messages/om_1/read_users -d '{}'`, `{}`},
			{"api_doc_comments", "Bash", `lark-cli api POST /open-apis/docx/v1/documents/doxcn1/comments -d '{}'`, `{}`},
			{"help_im_send_long", "Bash", `lark-cli im +messages-send --help`, `{}`},
			{"help_im_send_short", "Bash", `lark-cli im +messages-send -h`, `{}`},
			{"help_docs_create", "Bash", `lark-cli docs +create --help`, `{}`},
			{"help_api_post", "Bash", `lark-cli api POST /open-apis/im/v1/messages -h`, `{}`},
			{"api_invalid_docx_version", "Bash", `lark-cli api POST /open-apis/docx/vBad/documents/doxcn1 -d '{}'`, `{}`},
			{"api_post_5seg_im_not_put_or_patch", "Bash", `lark-cli api POST /open-apis/im/v1/messages/om_1 -d '{}'`, `{}`},
			{"subshell_depth3_bounded", "Bash", `sh -c "sh -c 'sh -c \"lark-cli im +messages-send --chat-id oc_1\"'"`, `{}`},
		}
		for _, tc := range ignored {
			t.Run(tc.name, func(t *testing.T) {
				inJSON, _ := json.Marshal(map[string]string{"command": tc.cmd})
				events, noRef := PostToolLarkWriteEvents(tc.tool, inJSON, []byte(tc.resp), "sess-ign")
				if len(events) != 0 || noRef {
					t.Fatalf("expected 0 events and noRef=false, got len=%d noRef=%v events=%+v", len(events), noRef, events)
				}
			})
		}
	})
}
