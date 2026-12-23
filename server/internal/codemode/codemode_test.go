package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func testCatalog() []ToolSpec {
	return []ToolSpec{
		NewToolSpec("kb_search", AccessRead, "Search knowledge base").WithGroup("knowledge"),
		NewToolSpec("todo_list", AccessRead, "List todos").WithGroup("todo"),
		NewToolSpec("lark_messages_list", AccessRead, "List Lark messages").WithGroup("lark"),
		NewToolSpec("plain_text_read", AccessRead, "Returns plain text"),
		NewToolSpec("todo_create", AccessWrite, "Create a todo").WithGroup("todo"),
		NewToolSpec("unclassified_tool", "", "Missing access tag"),
		// Meta/recursive tools intentionally placed in catalog to verify they are still stripped and blocked.
		NewToolSpec("code_exec", AccessRead, "Recursive self"),
		NewToolSpec("persona_tool_call", AccessRead, "Folded dispatch"),
		NewToolSpec("persona_tools_search", AccessRead, "Folded search"),
	}
}

func TestReadOnlyExecutionAndCatalog(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	caller := CallerFunc(func(_ context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
		mu.Lock()
		seen = append(seen, name+":"+string(args))
		mu.Unlock()
		switch name {
		case "kb_search":
			return json.RawMessage(`{"hits":[{"path":"a.md","line":"hello"},{"path":"b.md","line":"world"}]}`), nil
		case "plain_text_read":
			return json.RawMessage(`plain non-json text output`), nil
		default:
			return json.RawMessage(`{"ok":true}`), nil
		}
	})

	exec := NewExecutor(caller, testCatalog())

	// Meta tools and non-read tools must be excluded from ReadTools().
	readTools := exec.ReadTools()
	for _, rt := range readTools {
		if !rt.IsReadOnly() || IsMetaTool(rt.Name()) {
			t.Fatalf("unexpected tool in ReadTools: %q (access=%q)", rt.Name(), rt.Access())
		}
	}
	if len(readTools) != 4 {
		t.Fatalf("expected 4 read-only non-meta tools, got %d", len(readTools))
	}

	rawReq := json.RawMessage(`{
		"code": "const list = tools.list().map(t => t.name); const r1 = tools.kb_search({query: args.q}); const r2 = call('plain_text_read'); return { count: r1.hits.length, text: r2, tools: list };",
		"args": {"q": "release"}
	}`)
	req, err := ParseRequest(rawReq)
	if err != nil {
		t.Fatalf("ParseRequest failed: %v", err)
	}
	out, err := exec.Execute(context.Background(), req)
	if err != nil {
		t.Fatalf("Execute returned internal error: %v", err)
	}
	if !out.OK() {
		t.Fatalf("expected OK, got error: %s (json=%s)", out.Error(), string(out.JSON()))
	}
	if out.Calls() != 2 || out.FailedCalls() != 0 || out.WriteCalls() != 0 || out.Truncated() {
		t.Fatalf("unexpected stats: calls=%d failed=%d writes=%d truncated=%v", out.Calls(), out.FailedCalls(), out.WriteCalls(), out.Truncated())
	}

	var env struct {
		OK     bool `json:"ok"`
		Result struct {
			Count int      `json:"count"`
			Text  string   `json:"text"`
			Tools []string `json:"tools"`
		} `json:"result"`
		Stats struct {
			OutputBytes int `json:"output_bytes"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(out.JSON(), &env); err != nil {
		t.Fatalf("invalid output JSON: %v", err)
	}
	if env.Result.Count != 2 || env.Result.Text != "plain non-json text output" {
		t.Fatalf("unexpected result: %+v", env.Result)
	}
	if len(env.Result.Tools) != 4 {
		t.Fatalf("expected 4 tools in tools.list(), got %v", env.Result.Tools)
	}
	if env.Stats.OutputBytes != len(out.JSON()) || out.OutputBytes() != len(out.JSON()) {
		t.Fatalf("output_bytes mismatch: stats=%d method=%d actual=%d", env.Stats.OutputBytes, out.OutputBytes(), len(out.JSON()))
	}
}

func TestWriteInterceptionAndUnknownTools(t *testing.T) {
	var called atomic.Int64
	caller := CallerFunc(func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		called.Add(1)
		return json.RawMessage(`{}`), nil
	})
	exec := NewExecutor(caller, testCatalog())

	cases := []struct {
		name     string
		code     string
		wantCode string
	}{
		{
			name:     "write_tool_via_call",
			code:     `try { tools.call("todo_create", {title:"x"}); return {err: ""}; } catch (e) { return {code: e.code}; }`,
			wantCode: "write_not_allowed",
		},
		{
			name:     "unclassified_tool_fail_closed",
			code:     `try { tools.call("unclassified_tool", {}); return {err: ""}; } catch (e) { return {code: e.code}; }`,
			wantCode: "write_not_allowed",
		},
		{
			name:     "unknown_tool",
			code:     `try { tools.call("not_in_catalog", {}); return {err: ""}; } catch (e) { return {code: e.code}; }`,
			wantCode: "unknown_tool",
		},
		{
			name:     "requestWrite_disabled_by_default",
			code:     `try { requestWrite("todo_create", {title:"x"}, "test"); return {err: ""}; } catch (e) { return {code: e.code}; }`,
			wantCode: "write_not_allowed",
		},
		{
			name:     "write_tool_in_batch",
			code:     `const r = batch([{tool: "todo_create", params: {title:"x"}}]); return {code: r[0].code, ok: r[0].ok};`,
			wantCode: "write_not_allowed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Execute(context.Background(), NewRequest(tc.code))
			if err != nil {
				t.Fatalf("Execute error: %v", err)
			}
			if !out.OK() {
				t.Fatalf("script failed: %s", out.Error())
			}
			var env struct {
				Result struct {
					Code string `json:"code"`
				} `json:"result"`
			}
			if err := json.Unmarshal(out.JSON(), &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if env.Result.Code != tc.wantCode {
				t.Fatalf("got code %q, want %q (json=%s)", env.Result.Code, tc.wantCode, string(out.JSON()))
			}
		})
	}
	if called.Load() != 0 {
		t.Fatalf("Caller.Call must not be invoked for blocked/write/unknown tools; got %d calls", called.Load())
	}
}

func TestMetaToolAndRecursionGuard(t *testing.T) {
	var called atomic.Int64
	caller := CallerFunc(func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		called.Add(1)
		return json.RawMessage(`{}`), nil
	})
	hook := WriteHookFunc(func(_ context.Context, _ WriteRequest) (WriteResult, error) {
		called.Add(1)
		return WriteExecuted(json.RawMessage(`{}`)), nil
	})

	catalog := append(testCatalog(), NewToolSpec("custom_blocked", AccessRead, "Extra blocked"))
	exec := NewExecutor(caller, catalog, WithWriteHook(hook), WithBlockedTools("custom_blocked"))

	metaNames := []string{
		"code_exec",
		"code_search",
		"codemode_exec",
		"codemode_search",
		"persona_tool_call",
		"persona_tools_search",
		"persona_call",
		"persona_work_search",
		"custom_blocked",
		"CODE_EXEC",
	}

	for _, name := range metaNames {
		code := fmt.Sprintf(`
			let c1 = "", c2 = "", c3 = "";
			try { tools.call(%q, {}); } catch (e) { c1 = e.code; }
			const b = batch([{tool: %q, params: {}}]);
			c2 = b[0].code;
			try { requestWrite(%q, {}, "nope"); } catch (e) { c3 = e.code; }
			return { c1, c2, c3, directMissing: typeof tools[%q] === "undefined" };
		`, name, name, name, name)

		out, err := exec.Execute(context.Background(), NewRequest(code))
		if err != nil || !out.OK() {
			t.Fatalf("name=%q: Execute failed: err=%v out=%s", name, err, string(out.JSON()))
		}
		var env struct {
			Result struct {
				C1            string `json:"c1"`
				C2            string `json:"c2"`
				C3            string `json:"c3"`
				DirectMissing bool   `json:"directMissing"`
			} `json:"result"`
		}
		if err := json.Unmarshal(out.JSON(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Result.C1 != "recursion_blocked" || env.Result.C2 != "recursion_blocked" || env.Result.C3 != "recursion_blocked" || !env.Result.DirectMissing {
			t.Fatalf("name=%q: expected all recursion_blocked and directMissing=true, got %+v", name, env.Result)
		}
	}
	if called.Load() != 0 {
		t.Fatalf("blocked tools must never reach Caller or WriteHook; got %d calls", called.Load())
	}
}

func TestSingleWriteHookLifecycleAndCap(t *testing.T) {
	caller := CallerFunc(func(_ context.Context, name string, _ json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"tool":"` + name + `"}`), nil
	})

	t.Run("executed_and_single_write_cap", func(t *testing.T) {
		var hookCalls atomic.Int64
		var gotReq WriteRequest
		hook := WriteHookFunc(func(_ context.Context, req WriteRequest) (WriteResult, error) {
			hookCalls.Add(1)
			gotReq = req
			return WriteExecuted(json.RawMessage(`{"id":"todo_42"}`)), nil
		})
		exec := NewExecutor(caller, testCatalog(), WithWriteHook(hook))

		code := `
			const r1 = tools.requestWrite("todo_create", {title: "Ship P1"}, "create follow-up");
			let secondCode = "";
			try {
				requestWrite("todo_create", {title: "Second"}, "should fail");
			} catch (e) {
				secondCode = e.code;
			}
			let readTargetCode = "";
			try {
				requestWrite("kb_search", {query: "x"});
			} catch (e) {
				readTargetCode = e.code;
			}
			return { r1, secondCode, readTargetCode };
		`
		out, err := exec.Execute(context.Background(), NewRequest(code))
		if err != nil || !out.OK() {
			t.Fatalf("Execute failed: err=%v out=%s", err, string(out.JSON()))
		}
		if hookCalls.Load() != 1 {
			t.Fatalf("expected hook called once, got %d", hookCalls.Load())
		}
		if gotReq.Tool() != "todo_create" || gotReq.Reason() != "create follow-up" || gotReq.Access() != AccessWrite {
			t.Fatalf("unexpected WriteRequest: tool=%q reason=%q access=%q", gotReq.Tool(), gotReq.Reason(), gotReq.Access())
		}
		if out.WriteCalls() != 1 || out.Calls() != 1 {
			t.Fatalf("expected WriteCalls=1 Calls=1, got %d/%d", out.WriteCalls(), out.Calls())
		}

		var env struct {
			Result struct {
				R1 struct {
					OK      bool           `json:"ok"`
					Pending bool           `json:"pending"`
					Data    map[string]any `json:"data"`
				} `json:"r1"`
				SecondCode     string `json:"secondCode"`
				ReadTargetCode string `json:"readTargetCode"`
			} `json:"result"`
		}
		if err := json.Unmarshal(out.JSON(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !env.Result.R1.OK || env.Result.R1.Pending || env.Result.R1.Data["id"] != "todo_42" {
			t.Fatalf("unexpected write result: %+v", env.Result.R1)
		}
		if env.Result.SecondCode != "write_limit_exceeded" {
			t.Fatalf("expected write_limit_exceeded, got %q", env.Result.SecondCode)
		}
		if env.Result.ReadTargetCode != "invalid_write_target" {
			t.Fatalf("expected invalid_write_target, got %q", env.Result.ReadTargetCode)
		}
	})

	t.Run("pending_approval", func(t *testing.T) {
		hook := WriteHookFunc(func(_ context.Context, _ WriteRequest) (WriteResult, error) {
			return WritePending("waiting_approval", "approval card sent", json.RawMessage(`{"card_id":"ix_1"}`)), nil
		})
		exec := NewExecutor(caller, testCatalog(), WithWriteHook(hook))
		out, err := exec.Execute(context.Background(), NewRequest(`return requestWrite("todo_create", {title:"x"});`))
		if err != nil || !out.OK() {
			t.Fatalf("Execute failed: err=%v out=%s", err, string(out.JSON()))
		}
		var env struct {
			Result struct {
				OK      bool           `json:"ok"`
				Pending bool           `json:"pending"`
				Status  string         `json:"status"`
				Message string         `json:"message"`
				Data    map[string]any `json:"data"`
			} `json:"result"`
		}
		if err := json.Unmarshal(out.JSON(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Result.OK || !env.Result.Pending || env.Result.Status != "waiting_approval" || env.Result.Data["card_id"] != "ix_1" {
			t.Fatalf("unexpected pending result: %+v", env.Result)
		}
	})

	t.Run("denied_write", func(t *testing.T) {
		hook := WriteHookFunc(func(_ context.Context, _ WriteRequest) (WriteResult, error) {
			return WriteDenied("declined", "user declined the action"), nil
		})
		exec := NewExecutor(caller, testCatalog(), WithWriteHook(hook))
		out, err := exec.Execute(context.Background(), NewRequest(`try { requestWrite("todo_create", {}); return {}; } catch (e) { return {code: e.code, msg: e.message}; }`))
		if err != nil || !out.OK() {
			t.Fatalf("Execute failed: err=%v out=%s", err, string(out.JSON()))
		}
		var env struct {
			Result struct {
				Code string `json:"code"`
				Msg  string `json:"msg"`
			} `json:"result"`
		}
		if err := json.Unmarshal(out.JSON(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Result.Code != "declined" || env.Result.Msg != "user declined the action" {
			t.Fatalf("unexpected denied result: %+v", env.Result)
		}
	})
}

func TestPerResultInputBudget(t *testing.T) {
	exactPayload := `"` + strings.Repeat("a", DefaultMaxInputResultBytes-2) + `"`
	if len(exactPayload) != DefaultMaxInputResultBytes {
		t.Fatalf("setup mismatch: %d != %d", len(exactPayload), DefaultMaxInputResultBytes)
	}
	overPayload := `"` + strings.Repeat("a", DefaultMaxInputResultBytes-1) + `"`

	caller := CallerFunc(func(_ context.Context, _ string, args json.RawMessage) (json.RawMessage, error) {
		var p struct {
			Mode string `json:"mode"`
		}
		_ = json.Unmarshal(args, &p)
		if p.Mode == "exact" {
			return json.RawMessage(exactPayload), nil
		}
		return json.RawMessage(overPayload), nil
	})
	exec := NewExecutor(caller, testCatalog())

	code := `
		const okStr = tools.kb_search({mode: "exact"});
		let errCode = "";
		try {
			tools.kb_search({mode: "over"});
		} catch (e) {
			errCode = e.code;
		}
		return { okLen: okStr.length, errCode };
	`
	out, err := exec.Execute(context.Background(), NewRequest(code))
	if err != nil || !out.OK() {
		t.Fatalf("Execute failed: err=%v out=%s", err, string(out.JSON()))
	}
	var env struct {
		Result struct {
			OKLen   int    `json:"okLen"`
			ErrCode string `json:"errCode"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.JSON(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Result.OKLen != DefaultMaxInputResultBytes-2 || env.Result.ErrCode != "result_too_large" {
		t.Fatalf("unexpected input budget behavior: %+v", env.Result)
	}
}

func TestBatchConcurrencyBudgetAndRace(t *testing.T) {
	var inFlight atomic.Int64
	var maxInFlight atomic.Int64
	var gateMu sync.Mutex
	gate := make(chan struct{})
	gateClosed := false
	releaseGate := func() {
		gateMu.Lock()
		if !gateClosed {
			gateClosed = true
			close(gate)
		}
		gateMu.Unlock()
	}
	resetGate := func() {
		gateMu.Lock()
		gate = make(chan struct{})
		gateClosed = false
		gateMu.Unlock()
	}
	currentGate := func() <-chan struct{} {
		gateMu.Lock()
		g := gate
		gateMu.Unlock()
		return g
	}

	caller := CallerFunc(func(callCtx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= 2 {
			releaseGate()
		}
		select {
		case <-currentGate():
		case <-callCtx.Done():
			inFlight.Add(-1)
			return nil, callCtx.Err()
		}
		inFlight.Add(-1)
		return json.RawMessage(`{"tool":"` + name + `","args":` + string(args) + `}`), nil
	})
	exec := NewExecutor(caller, testCatalog())

	// Run 18 batch items concurrently across 2 parallel Execute calls to exercise -race.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code := `
				const tasks = [];
				for (let i = 0; i < 12; i++) {
					tasks.push({ tool: "kb_search", params: { i } });
				}
				const res = parallel(tasks);
				return { count: res.length, allOK: res.every(r => r.ok) };
			`
			out, err := exec.Execute(context.Background(), NewRequest(code))
			if err != nil || !out.OK() {
				t.Errorf("concurrent Execute failed: err=%v out=%s", err, string(out.JSON()))
				return
			}
			if out.Calls() != 12 {
				t.Errorf("expected 12 calls, got %d", out.Calls())
			}
		}()
	}
	wg.Wait()

	// Single execution cap test: 18 tasks, max concurrency must stay <= 6.
	maxInFlight.Store(0)
	resetGate()
	code := `
		const tasks = [];
		for (let i = 0; i < 18; i++) {
			tasks.push({ name: "todo_list", args: { page: i } });
		}
		const res = batch(tasks);
		return { n: res.length, okCount: res.filter(r => r.ok).length };
	`
	out, err := exec.Execute(context.Background(), NewRequest(code))
	if err != nil || !out.OK() {
		t.Fatalf("batch Execute failed: err=%v out=%s", err, string(out.JSON()))
	}
	if peak := maxInFlight.Load(); peak > MaxConcurrency {
		t.Fatalf("in-flight concurrency %d exceeded MaxConcurrency %d", peak, MaxConcurrency)
	}
	if peak := maxInFlight.Load(); peak < 2 {
		t.Fatalf("expected concurrent execution (peak >= 2), got %d", peak)
	}

	// Call budget exhaustion inside batch.
	outBudget, err := exec.Execute(context.Background(), NewRequest(`
		const tasks = [];
		for (let i = 0; i < 10; i++) tasks.push({ tool: "kb_search", params: { i } });
		const res = batch(tasks);
		return { ok: res.filter(r => r.ok).length, exceeded: res.filter(r => r.code === "budget_exceeded").length };
	`).WithMaxCalls(4))
	if err != nil || !outBudget.OK() {
		t.Fatalf("budget Execute failed: err=%v out=%s", err, string(outBudget.JSON()))
	}
	var env struct {
		Result struct {
			OK       int `json:"ok"`
			Exceeded int `json:"exceeded"`
		} `json:"result"`
	}
	if err := json.Unmarshal(outBudget.JSON(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Result.OK != 4 || env.Result.Exceeded != 6 {
		t.Fatalf("expected 4 ok / 6 budget_exceeded, got %+v", env.Result)
	}

	// Batch length > MaxBatchTasks rejected.
	outOver, err := exec.Execute(context.Background(), NewRequest(`
		const tasks = [];
		for (let i = 0; i < 33; i++) tasks.push({ tool: "kb_search" });
		try { batch(tasks); return {code:""}; } catch (e) { return {code: e.code}; }
	`))
	if err != nil || !outOver.OK() {
		t.Fatalf("batch cap Execute failed: err=%v out=%s", err, string(outOver.JSON()))
	}
	if !strings.Contains(string(outOver.JSON()), `"batch_limit_exceeded"`) {
		t.Fatalf("expected batch_limit_exceeded, got %s", string(outOver.JSON()))
	}
}

func TestOutputStructuralTruncation(t *testing.T) {
	exec := NewExecutor(nil, testCatalog())

	cases := []struct {
		name   string
		code   string
		maxOut int
	}{
		{
			name:   "large_object_with_arrays",
			code:   `const items = []; for (let i = 0; i < 400; i++) items.push({id: i, text: "payload-".repeat(20)}); return { items, summary: "x".repeat(4000) };`,
			maxOut: 2048,
		},
		{
			name:   "large_array",
			code:   `const arr = []; for (let i = 0; i < 500; i++) arr.push("item-" + i + "-" + "z".repeat(40)); return arr;`,
			maxOut: 1024,
		},
		{
			name:   "large_string_utf8",
			code:   `return "中文测试输出裁剪".repeat(1200);`,
			maxOut: 1024,
		},
		{
			name:   "default_8kib_cap",
			code:   `const obj = {}; for (let i = 0; i < 300; i++) obj["k" + i] = "v".repeat(100); return obj;`,
			maxOut: DefaultMaxOutputBytes,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Execute(context.Background(), NewRequest(tc.code).WithMaxOutputBytes(tc.maxOut))
			if err != nil {
				t.Fatalf("Execute error: %v", err)
			}
			raw := out.JSON()
			if len(raw) > tc.maxOut {
				t.Fatalf("output %d bytes exceeds budget %d", len(raw), tc.maxOut)
			}
			if !out.Truncated() {
				t.Fatalf("expected Truncated() == true")
			}
			var parsed map[string]any
			if err := json.Unmarshal(raw, &parsed); err != nil {
				t.Fatalf("truncated output is not valid JSON: %v (raw=%s)", err, string(raw))
			}
			stats, _ := parsed["stats"].(map[string]any)
			if stats["truncated"] != true {
				t.Fatalf("expected stats.truncated == true, got %v", stats["truncated"])
			}
			if int(stats["output_bytes"].(float64)) != len(raw) {
				t.Fatalf("stats.output_bytes=%v != actual %d", stats["output_bytes"], len(raw))
			}
		})
	}
}

func TestTimeoutAndCancellation(t *testing.T) {
	exec := NewExecutor(nil, testCatalog())

	// Tight infinite loop interrupted by timeout watchdog.
	out, err := exec.Execute(context.Background(), NewRequest(`while (true) {}`).WithTimeoutMS(150))
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if out.OK() || out.Error() != "execution timed out" {
		t.Fatalf("expected execution timed out, got ok=%v err=%q", out.OK(), out.Error())
	}

	// External context cancellation synchronized via a deterministic channel barrier.
	started := make(chan struct{})
	var startOnce sync.Once
	cancelCaller := CallerFunc(func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		startOnce.Do(func() { close(started) })
		return json.RawMessage(`{"ok":true}`), nil
	})
	cancelExec := NewExecutor(cancelCaller, testCatalog())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	outCancel, err := cancelExec.Execute(ctx, NewRequest(`tools.kb_search({}); while (true) {}`).WithTimeoutMS(5000))
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if outCancel.OK() || outCancel.Error() != "execution cancelled" {
		t.Fatalf("expected execution cancelled, got ok=%v err=%q", outCancel.OK(), outCancel.Error())
	}
}

func TestMaliciousScriptsAndSanitization(t *testing.T) {
	caller := CallerFunc(func(_ context.Context, name string, _ json.RawMessage) (json.RawMessage, error) {
		if name == "kb_search" {
			return nil, errors.New("dial tcp 10.0.0.5:8080: http://internal.corp/secret failed")
		}
		return nil, NewCodedError("rate_limited", "slow down")
	})
	exec := NewExecutor(caller, testCatalog())

	t.Run("error_sanitization", func(t *testing.T) {
		code := `
			let e1 = {}, e2 = {};
			try { tools.kb_search({}); } catch (e) { e1 = {code: e.code, msg: e.message}; }
			try { tools.todo_list({}); } catch (e) { e2 = {code: e.code, msg: e.message}; }
			return { e1, e2 };
		`
		out, err := exec.Execute(context.Background(), NewRequest(code))
		if err != nil || !out.OK() {
			t.Fatalf("Execute failed: err=%v out=%s", err, string(out.JSON()))
		}
		if strings.Contains(string(out.JSON()), "10.0.0.5") || strings.Contains(string(out.JSON()), "internal.corp") {
			t.Fatalf("raw internal error leaked: %s", string(out.JSON()))
		}
		var env struct {
			Result struct {
				E1 struct{ Code, Msg string } `json:"e1"`
				E2 struct{ Code, Msg string } `json:"e2"`
			} `json:"result"`
		}
		_ = json.Unmarshal(out.JSON(), &env)
		if env.Result.E1.Code != "tool_call_error" || env.Result.E2.Code != "rate_limited" {
			t.Fatalf("unexpected error mapping: %+v", env.Result)
		}
	})

	malicious := []struct {
		name string
		code string
	}{
		{"no_require_or_process", `if (typeof require !== "undefined" || typeof process !== "undefined" || typeof fetch !== "undefined") { return {leaked: true}; } throw "clean";`},
		{"frozen_args", `args.x = 2; return args;`},
		{"frozen_tools", `tools.kb_search = () => 1; return 1;`},
		{"stack_overflow", `function f() { return f(); } return f();`},
		{"circular_ref", `const a = {}; a.self = a; return a;`},
		{"deep_nesting", `let o = {}; let cur = o; for (let i = 0; i < 25; i++) { cur.n = {}; cur = cur.n; } return o;`},
		{"sparse_array", `const a = []; a[10000000] = 1; return a;`},
		{"nan_number", `return { x: NaN };`},
		{"infinity_number", `return { x: Infinity };`},
		{"throw_symbol", `throw Symbol("secret");`},
		{"throw_bigint", `throw 12345678901234567890n;`},
		{"hostile_toString_throw", `throw { toString() { while (true) {} } };`},
		{"huge_string", `return "a".repeat(300000);`},
		{"uint8array_overflow", `return new Uint8Array(260000);`},
		{"poisoned_json_parse", `JSON.parse = () => { while (true) {} }; return tools.todo_list({});`},
	}

	for _, tc := range malicious {
		t.Run(tc.name, func(t *testing.T) {
			req := NewRequest(tc.code).WithArgs(map[string]any{"x": 1}).WithTimeoutMS(300)
			out, err := exec.Execute(context.Background(), req)
			if err != nil {
				t.Fatalf("Execute returned internal error: %v", err)
			}
			if out.OK() {
				t.Fatalf("malicious script %q unexpectedly succeeded: %s", tc.name, string(out.JSON()))
			}
			if !json.Valid(out.JSON()) {
				t.Fatalf("malicious script %q returned invalid JSON: %s", tc.name, string(out.JSON()))
			}
		})
	}
}
