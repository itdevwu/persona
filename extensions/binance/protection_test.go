package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func protectionEnv(t *testing.T, dual bool, position func(side string) float64) *guardEnv {
	t.Helper()
	env := testEnv(t, `{"allow_protection_orders":true}`)
	env.dual = func(string) (bool, bool) { return dual, true }
	env.position = func(mkt, symbol, side string) (float64, bool) {
		if mkt != marketUSDM || symbol != "BTCUSDT" {
			return 0, true
		}
		return position(side), true
	}
	r := env.market.rules[marketUSDM]["BTCUSDT"]
	r.OrderTypes["STOP_MARKET"], r.OrderTypes["TAKE_PROFIT_MARKET"] = true, true
	return env
}

func protectionPlanFor(t *testing.T, env *guardEnv, raw string) (*protectionPlan, error) {
	t.Helper()
	return (&app{}).planProtection(context.Background(), env, []byte(raw), false)
}

func TestProtectionToolNameIsConsistent(t *testing.T) {
	var readName string
	for _, item := range readTools {
		if strings.Contains(item.Description, "STOP_MARKET") {
			readName = item.Name
		}
	}
	if readName != listProtectionUSDM {
		t.Fatalf("read tool name = %q, want %q", readName, listProtectionUSDM)
	}
	var m struct {
		Contributes struct {
			Connectors []struct {
				AgentTools []string `json:"agent_tools"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, name := range m.Contributes.Connectors[0].AgentTools {
		if name == listProtectionUSDM {
			found = true
		}
	}
	if !found {
		t.Fatalf("manifest agent_tools does not contain %q", listProtectionUSDM)
	}
	f := newFakeBinance(t)
	f.on("GET fapi.binance.com /fapi/v1/openAlgoOrders", fixed([]algoOrderStatus{{
		AlgoID: 7, ClientAlgoID: "cid", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", WorkingType: "MARK_PRICE", AlgoStatus: "NEW",
	}}))
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"]}`, t.TempDir())
	if _, err := a.callTool(context.Background(), listProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT"}`)); err != nil {
		t.Fatalf("callTool does not dispatch %q: %v", listProtectionUSDM, err)
	}
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		if q.Has("symbol") {
			t.Errorf("query algo order sent unsupported symbol parameter: %v", q)
		}
		return 200, algoOrderStatus{AlgoID: 7, ClientAlgoID: "cid", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW", WorkingType: "MARK_PRICE"}
	})
	if _, err := a.callTool(context.Background(), listProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT","algo_id":7}`)); err != nil {
		t.Fatalf("algo query failed: %v", err)
	}
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", fixed(algoOrderStatus{AlgoID: 7, ClientAlgoID: "cid", Symbol: "ETHUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW"}))
	if _, err := a.callTool(context.Background(), listProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT","algo_id":7}`)); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched algo response symbol was accepted: %v", err)
	}
}

func TestProtectionGuardsRejectUnsafeRequests(t *testing.T) {
	tests := []struct {
		name, raw, want string
	}{
		{"no position", `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.1"}`, "持仓"},
		{"hedge direction has no matching position", `{"symbol":"BTCUSDT","position_side":"SHORT","type":"STOP_MARKET","trigger_price":"110","close_position":true}`, "持仓"},
		{"quantity over position", `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.6"}`, "超过当前持仓"},
		{"stop on immediate side", `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"100","quantity":"0.1"}`, "立即触发"},
		{"take profit on immediate side", `{"symbol":"BTCUSDT","type":"TAKE_PROFIT_MARKET","trigger_price":"99","quantity":"0.1"}`, "立即触发"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var env *guardEnv
			switch tc.name {
			case "no position":
				env = protectionEnv(t, false, func(string) float64 { return 0 })
			case "hedge direction has no matching position":
				env = protectionEnv(t, true, func(side string) float64 {
					if side == "LONG" {
						return 0.5
					}
					return 0
				})
			default:
				env = protectionEnv(t, false, func(string) float64 { return 0.5 })
			}
			_, err := protectionPlanFor(t, env, tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestProtectionHedgeModeRequiresClosePositionAndClosesAll(t *testing.T) {
	env := protectionEnv(t, true, func(side string) float64 {
		if side == "LONG" {
			return 0.5
		}
		return 0
	})
	if _, err := protectionPlanFor(t, env, `{"symbol":"BTCUSDT","position_side":"LONG","type":"STOP_MARKET","trigger_price":"90","quantity":"0.1"}`); err == nil || !strings.Contains(err.Error(), "close_position") {
		t.Fatalf("quantity in hedge mode got %v", err)
	}
	p, err := protectionPlanFor(t, env, `{"symbol":"BTCUSDT","position_side":"LONG","type":"TAKE_PROFIT_MARKET","trigger_price":"110","close_position":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.Params.Get("side") != "SELL" || p.Params.Get("positionSide") != "LONG" || p.Params.Get("closePosition") != "true" || p.Params.Get("reduceOnly") != "" || p.Params.Get("quantity") != "" {
		t.Fatalf("hedge params = %v", p.Params)
	}
	env.cfg.AutoConfirmMaxUSDT = 60
	if !canAutoProtection(env, p) {
		t.Fatal("closePosition protection with a 50 USDT position should be auto-confirm eligible")
	}
}

func TestProtectionPlanUsesMarkPriceAndDisablesPriceProtect(t *testing.T) {
	env := protectionEnv(t, false, func(string) float64 { return 0.5 })
	p, err := protectionPlanFor(t, env, `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.Params.Get("workingType") != "MARK_PRICE" || p.Params.Get("priceProtect") != "" || p.Params.Get("reduceOnly") != "true" {
		t.Fatalf("protection params = %v", p.Params)
	}
}

func TestProtectionAutoConfirmRechecksAndDoesNotCount(t *testing.T) {
	f := newFakeBinance(t)
	f.on("POST fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		if q.Get("priceProtect") != "" || q.Get("workingType") != "MARK_PRICE" || q.Get("reduceOnly") != "true" {
			t.Errorf("unsafe algo params: %v", q)
		}
		return 200, algoOrderStatus{AlgoID: 9001, ClientAlgoID: q.Get("clientAlgoId"), Symbol: "BTCUSDT", OrderType: q.Get("type"), AlgoStatus: "NEW", TriggerPrice: q.Get("triggerPrice"), WorkingType: q.Get("workingType")}
	})
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true,"auto_confirm_max_usdt":60}`, t.TempDir())
	args := `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.5"}`
	token, err := describeAuto(a, placeProtectionUSDM, args)
	if err != nil || token == "" {
		t.Fatalf("eligible protection did not receive a grant: %v", err)
	}
	out, err := executeAuto(a, placeProtectionUSDM, args, "protection-auto", token)
	if err != nil || !strings.Contains(out["text"].(string), "已挂保护单") {
		t.Fatalf("auto protection placement: %v %v", out, err)
	}
	if got := f.seen("POST fapi.binance.com /fapi/v1/algoOrder"); got != 1 {
		t.Fatalf("algo order writes = %d, want 1", got)
	}
	if used, orders := a.ledger.usage(a.cfg.dayKey(time.Now())); used != 0 || orders != 0 {
		t.Fatalf("protection order counted toward allowance: used=%v orders=%d", used, orders)
	}
	token, err = describeAuto(a, placeProtectionUSDM, args)
	if err != nil || token == "" {
		t.Fatalf("drift test did not receive a grant: %v", err)
	}
	f.on("GET fapi.binance.com /fapi/v1/premiumIndex", fixed(map[string]string{"symbol": "BTCUSDT", "markPrice": "200"}))
	if _, err := executeAuto(a, placeProtectionUSDM, args, "protection-drift", token); err == nil || !strings.Contains(err.Error(), "免确认") {
		t.Fatalf("execution did not recheck fresh protection notional: %v", err)
	}
	if got := f.seen("POST fapi.binance.com /fapi/v1/algoOrder"); got != 1 {
		t.Fatalf("drifted protection reached Binance: %d writes", got)
	}
	a.cfg.AutoConfirmMaxUSDT = 40
	if token, err := describeAuto(a, placeProtectionUSDM, args); err != nil || token != "" {
		t.Fatalf("over-cap protection should fall back to phone confirmation: token=%q err=%v", token, err)
	}
}

func TestProtectionPlaceListCancelStopAndTakeProfit(t *testing.T) {
	f := newFakeBinance(t)
	var nextID int64 = 100
	f.on("POST fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		nextID++
		return 200, algoOrderStatus{AlgoID: nextID, ClientAlgoID: q.Get("clientAlgoId"), Symbol: q.Get("symbol"), OrderType: q.Get("type"), AlgoStatus: "NEW", TriggerPrice: q.Get("triggerPrice"), WorkingType: q.Get("workingType")}
	})
	f.on("GET fapi.binance.com /fapi/v1/openAlgoOrders", fixed([]algoOrderStatus{
		{AlgoID: 101, ClientAlgoID: "stop", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW", TriggerPrice: "90", WorkingType: "MARK_PRICE"},
		{AlgoID: 102, ClientAlgoID: "take", Symbol: "BTCUSDT", OrderType: "TAKE_PROFIT_MARKET", AlgoStatus: "NEW", TriggerPrice: "110", WorkingType: "MARK_PRICE"},
	}))
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", fixed(algoOrderStatus{
		AlgoID: 101, ClientAlgoID: "stop", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW", TriggerPrice: "90", WorkingType: "MARK_PRICE",
	}))
	f.on("DELETE fapi.binance.com /fapi/v1/algoOrder", fixed(map[string]any{"algoId": 101, "clientAlgoId": "stop", "code": "200", "msg": "success"}))
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	for _, tc := range []struct {
		id, typ, price string
	}{
		{"protection-stop", "STOP_MARKET", "90"},
		{"protection-take", "TAKE_PROFIT_MARKET", "110"},
	} {
		args := json.RawMessage(`{"symbol":"BTCUSDT","type":"` + tc.typ + `","trigger_price":"` + tc.price + `","quantity":"0.1"}`)
		if _, err := a.do(context.Background(), tc.id, placeProtectionUSDM, args); err != nil {
			t.Fatalf("place %s: %v", tc.typ, err)
		}
	}
	list, err := a.callTool(context.Background(), listProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT"}`))
	if err != nil || !strings.Contains(list, "STOP_MARKET") || !strings.Contains(list, "TAKE_PROFIT_MARKET") {
		t.Fatalf("list protections: %v %s", err, list)
	}
	out, err := a.do(context.Background(), "protection-cancel", cancelProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT","algo_id":101}`))
	if err != nil || !strings.Contains(out["text"].(string), "状态 CANCELED") {
		t.Fatalf("cancel protection: %v", err)
	}
	for _, order := range a.ledger.snapshot().Placed {
		if order.Algo && order.AlgoID == 101 && order.Status != "CANCELED" {
			t.Fatalf("successful cancel left ledger status %q", order.Status)
		}
	}
	a.followOrders(context.Background(), time.Now())
	if things := a.inbox.collect(""); len(things) != 0 {
		t.Fatalf("user-initiated cancel produced an unnecessary notification: %+v", things)
	}
	if f.seen("POST fapi.binance.com /fapi/v1/algoOrder") != 2 || f.seen("DELETE fapi.binance.com /fapi/v1/algoOrder") != 1 {
		t.Fatalf("protection writes = post %d delete %d", f.seen("POST fapi.binance.com /fapi/v1/algoOrder"), f.seen("DELETE fapi.binance.com /fapi/v1/algoOrder"))
	}
}

func TestProtectionManualCancelVerifiesSymbolAndTypeBeforeDelete(t *testing.T) {
	tests := []struct {
		name string
		st   algoOrderStatus
	}{
		{
			name: "symbol mismatch",
			st:   algoOrderStatus{AlgoID: 77, ClientAlgoID: "cid-77", Symbol: "ETHUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW"},
		},
		{
			name: "type mismatch",
			st:   algoOrderStatus{AlgoID: 77, ClientAlgoID: "cid-77", Symbol: "BTCUSDT", OrderType: "LIMIT", AlgoStatus: "NEW"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeBinance(t)
			f.on("GET fapi.binance.com /fapi/v1/algoOrder", fixed(tc.st))
			f.on("DELETE fapi.binance.com /fapi/v1/algoOrder", fixed(map[string]any{"algoId": 77, "clientAlgoId": "cid-77", "code": "200", "msg": "success"}))
			a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
			if _, err := a.do(context.Background(), "manual-cancel-"+tc.name, cancelProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT","algo_id":77}`)); err == nil {
				t.Fatal("manual cancel accepted an unverified algo order")
			}
			if got := f.seen("DELETE fapi.binance.com /fapi/v1/algoOrder"); got != 0 {
				t.Fatalf("manual cancel sent DELETE after failed verification: %d", got)
			}
		})
	}
}

func TestProtectionManualCancelRefusesUnqueryableOrderBeforeDelete(t *testing.T) {
	f := newFakeBinance(t)
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(url.Values) (int, any) {
		return 400, map[string]any{"code": -2013, "msg": "Order does not exist."}
	})
	f.on("DELETE fapi.binance.com /fapi/v1/algoOrder", fixed(map[string]any{"algoId": 78, "clientAlgoId": "cid-78", "code": "200", "msg": "success"}))
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	if _, err := a.do(context.Background(), "manual-cancel-not-found", cancelProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT","algo_id":78}`)); err == nil {
		t.Fatal("manual cancel accepted an algo order that could not be queried")
	}
	if got := f.seen("DELETE fapi.binance.com /fapi/v1/algoOrder"); got != 0 {
		t.Fatalf("manual cancel sent DELETE after query failure: %d", got)
	}
}

func TestProtectionAutoCancelVerifiesAlgoType(t *testing.T) {
	f := newFakeBinance(t)
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", fixed(algoOrderStatus{AlgoID: 77, ClientAlgoID: "algo-cid", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", Quantity: "0.5", AlgoStatus: "NEW", WorkingType: "MARK_PRICE"}))
	f.on("DELETE fapi.binance.com /fapi/v1/algoOrder", fixed(map[string]any{"algoId": 77, "clientAlgoId": "algo-cid", "code": "200", "msg": "success"}))
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true,"auto_confirm_max_usdt":60}`, t.TempDir())
	args := `{"symbol":"BTCUSDT","algo_id":77}`
	token, err := describeAuto(a, cancelProtectionUSDM, args)
	if err != nil || token == "" {
		t.Fatalf("verified protection cancel did not receive a grant: %v", err)
	}
	out, err := executeAuto(a, cancelProtectionUSDM, args, "protection-cancel", token)
	if err != nil || !strings.Contains(out["text"].(string), "状态 CANCELED") {
		t.Fatalf("%v %v", out, err)
	}
	if f.seen("DELETE fapi.binance.com /fapi/v1/algoOrder") != 1 || f.seen("GET fapi.binance.com /fapi/v1/order") != 0 {
		t.Fatalf("cancel used wrong endpoints: requests=%v", f.requests)
	}
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", fixed(algoOrderStatus{AlgoID: 78, Symbol: "BTCUSDT", OrderType: "LIMIT", Quantity: "0.1", AlgoStatus: "NEW"}))
	if token, err := describeAuto(a, cancelProtectionUSDM, `{"symbol":"BTCUSDT","algo_id":78}`); err != nil || token != "" {
		t.Fatalf("non-protection algo received auto-confirm: token=%q err=%v", token, err)
	}
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", fixed(algoOrderStatus{AlgoID: 79, ClientAlgoID: "close-all", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", Quantity: "0.000", ClosePosition: true, AlgoStatus: "NEW", WorkingType: "MARK_PRICE"}))
	if token, err := describeAuto(a, cancelProtectionUSDM, `{"symbol":"BTCUSDT","algo_id":79}`); err != nil || token == "" {
		t.Fatalf("close-all protection with zero-formatted quantity did not receive a grant: token=%q err=%v", token, err)
	}
}

func TestProtectionUnknownOutcomeNeverResubmitsAndOnlyExactNotFoundIsAbsent(t *testing.T) {
	oldGap := resolveGap
	resolveGap = time.Millisecond
	t.Cleanup(func() { resolveGap = oldGap })
	f := newFakeBinance(t)
	f.on("POST fapi.binance.com /fapi/v1/algoOrder", func(url.Values) (int, any) { return 502, map[string]any{"msg": "gateway"} })
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(url.Values) (int, any) { return 500, map[string]any{"code": -1007, "msg": "timeout"} })
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	args := json.RawMessage(`{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.5"}`)
	r, err := a.do(context.Background(), "protection-unknown", placeProtectionUSDM, args)
	if err != nil || !strings.Contains(r["text"].(string), "结果不明") {
		t.Fatalf("unknown protection outcome: %v %v", r, err)
	}
	if _, _ = a.do(context.Background(), "protection-unknown", placeProtectionUSDM, args); f.seen("POST fapi.binance.com /fapi/v1/algoOrder") != 1 {
		t.Fatal("unknown protection request was submitted again")
	}
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(url.Values) (int, any) { return 400, map[string]any{"code": -1003, "msg": "different error"} })
	if _, verdict := a.resolveUnknownAlgo(context.Background(), "BTCUSDT", "cid"); verdict != verdictUnknown {
		t.Fatalf("non--2013 query was treated as absent: %v", verdict)
	}
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(url.Values) (int, any) { return 400, map[string]any{"code": -2013, "msg": "Order does not exist."} })
	if _, verdict := a.resolveUnknownAlgo(context.Background(), "BTCUSDT", "cid"); verdict != verdictAbsent {
		t.Fatalf("exact -2013 query was not treated as absent after two checks: %v", verdict)
	}
}

func TestFollowOrdersUsesAlgoEndpointAndUpdatesTerminalStates(t *testing.T) {
	f := newFakeBinance(t)
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		status := map[string]string{"11": "TRIGGERED", "12": "EXPIRED", "13": "CANCELED"}[q.Get("algoId")]
		return 200, algoOrderStatus{AlgoID: int64(floatOf(q.Get("algoId"))), Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: status, TriggerPrice: "90", WorkingType: "MARK_PRICE"}
	})
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	now := time.Now()
	_ = a.ledger.update(func(s *ledgerState) error {
		for _, id := range []int64{11, 12, 13} {
			savePlacedOrder(s, placedOrder{Market: marketUSDM, Symbol: "BTCUSDT", Algo: true, AlgoID: id, ClientID: fmt.Sprintf("algo-%d", id), Type: "STOP_MARKET", Status: "NEW", At: now, RequestID: fmt.Sprintf("request-%d", id)})
		}
		return nil
	})
	a.followOrders(context.Background(), now.Add(time.Minute))
	s := a.ledger.snapshot()
	got := map[int64]string{}
	for _, o := range s.Placed {
		got[o.AlgoID] = o.Status
	}
	if got[11] != "TRIGGERED" || got[12] != "EXPIRED" || got[13] != "CANCELED" {
		t.Fatalf("algo ledger statuses = %v", got)
	}
	if f.seen("GET fapi.binance.com /fapi/v1/order") != 0 {
		t.Fatal("algo ledger entry was sent to ordinary order endpoint")
	}
}

func TestFollowAlgoOrderDeduplicatesTriggeredAndFollowsFinished(t *testing.T) {
	f := newFakeBinance(t)
	var calls int
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		calls++
		if q.Has("symbol") {
			t.Errorf("algo polling sent unsupported symbol parameter: %v", q)
		}
		status := "TRIGGERED"
		if calls >= 3 {
			status = "FINISHED"
		}
		return 200, algoOrderStatus{AlgoID: 21, Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: status, TriggerPrice: "90", TriggerTime: 123, WorkingType: "MARK_PRICE"}
	})
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	now := time.Now()
	_ = a.ledger.update(func(s *ledgerState) error {
		savePlacedOrder(s, placedOrder{Market: marketUSDM, Symbol: "BTCUSDT", Algo: true, AlgoID: 21, ClientID: "algo-21", Type: "STOP_MARKET", Status: "NEW", At: now.Add(-time.Minute), RequestID: "request-21"})
		return nil
	})
	a.followOrders(context.Background(), now)
	first := a.inbox.collect("")
	if len(first) != 1 || !strings.Contains(first[0].Title, "TRIGGERED") {
		t.Fatalf("first trigger notification = %+v", first)
	}
	a.followOrders(context.Background(), now.Add(30*time.Second))
	second := a.inbox.collect("")
	if len(second) != 1 || second[0].Last != first[0].Last {
		t.Fatalf("repeated TRIGGERED status emitted another notification: first=%+v second=%+v", first, second)
	}
	a.followOrders(context.Background(), now.Add(time.Minute))
	third := a.inbox.collect("")
	if len(third) != 1 || !strings.Contains(third[0].Title, "FINISHED") || third[0].Last == second[0].Last {
		t.Fatalf("FINISHED transition was not followed once: %+v", third)
	}
	if got := a.ledger.snapshot().Placed[0].Status; got != "FINISHED" {
		t.Fatalf("ledger status = %q, want FINISHED", got)
	}
}

func TestFollowAlgoOrderAppliesPendingAndUnknownGuards(t *testing.T) {
	f := newFakeBinance(t)
	var queries int
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		queries++
		return 400, map[string]any{"code": -2013, "msg": "Order does not exist."}
	})
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	now := time.Now()
	_ = a.ledger.update(func(s *ledgerState) error {
		savePlacedOrder(s, placedOrder{Market: marketUSDM, Symbol: "BTCUSDT", Algo: true, ClientID: "pending", Type: "STOP_MARKET", Status: "PENDING_SUBMIT", At: now.Add(-30 * time.Second), RequestID: "pending-request"})
		savePlacedOrder(s, placedOrder{Market: marketUSDM, Symbol: "BTCUSDT", Algo: true, ClientID: "unknown", Type: "STOP_MARKET", Status: "UNKNOWN", At: now.Add(-3 * time.Minute), RequestID: "unknown-request"})
		return nil
	})
	a.followOrders(context.Background(), now)
	if queries != 1 {
		t.Fatalf("pending protection was not skipped, query count = %d", queries)
	}
	s := a.ledger.snapshot()
	statuses := map[string]string{}
	for _, o := range s.Placed {
		statuses[o.ClientID] = o.Status
	}
	if statuses["pending"] != "PENDING_SUBMIT" || statuses["unknown"] != "NOT_FOUND" {
		t.Fatalf("algo guard statuses = %v", statuses)
	}
	things := a.inbox.collect("")
	if len(things) != 1 || !strings.Contains(things[0].Title, "确认没挂成") {
		t.Fatalf("missing not-found reminder: %+v", things)
	}
}

func TestFollowAlgoOrderRecoversLateNotFoundOnceWithinObservation(t *testing.T) {
	f := newFakeBinance(t)
	var queries int
	f.on("GET fapi.binance.com /fapi/v1/algoOrder", func(q url.Values) (int, any) {
		queries++
		return 200, algoOrderStatus{AlgoID: 31, ClientAlgoID: "late-cid", Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW", TriggerPrice: "90", WorkingType: "MARK_PRICE"}
	})
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	created := time.Now()
	_ = a.ledger.update(func(s *ledgerState) error {
		savePlacedOrder(s, placedOrder{Market: marketUSDM, Symbol: "BTCUSDT", Algo: true, ClientID: "late-cid", Type: "STOP_MARKET", Status: "NOT_FOUND", At: created, RequestID: "late-request"})
		return nil
	})
	firstOrder := a.ledger.snapshot().Placed[0]
	a.followAlgoOrder(context.Background(), firstOrder, created.Add(5*time.Minute))
	first := a.inbox.collect("")
	if queries != 1 || len(first) != 1 || !strings.Contains(first[0].Title, "已找到") {
		t.Fatalf("late protection order was not recovered and announced once: queries=%d inbox=%+v", queries, first)
	}
	recovered := a.ledger.snapshot().Placed[0]
	if recovered.Status != "NEW" || recovered.AlgoID != 31 {
		t.Fatalf("late protection ledger = %+v", recovered)
	}
	a.followAlgoOrder(context.Background(), recovered, created.Add(6*time.Minute))
	second := a.inbox.collect("")
	if queries != 2 || len(second) != 1 || second[0].Last != first[0].Last {
		t.Fatalf("late protection order was announced more than once: first=%+v second=%+v queries=%d", first, second, queries)
	}
	old := recovered
	old.Status, old.AlgoID, old.At = "NOT_FOUND", 0, created.Add(-11*time.Minute)
	before := queries
	a.followAlgoOrder(context.Background(), old, created)
	if queries != before {
		t.Fatalf("protection order outside the observation window was queried: %d -> %d", before, queries)
	}
}

func TestProtectionOrdersFilterNonProtectionTypes(t *testing.T) {
	f := newFakeBinance(t)
	f.on("GET fapi.binance.com /fapi/v1/openAlgoOrders", fixed([]algoOrderStatus{
		{AlgoID: 1, Symbol: "BTCUSDT", OrderType: "LIMIT", AlgoStatus: "NEW"},
		{AlgoID: 2, Symbol: "BTCUSDT", OrderType: "STOP_MARKET", AlgoStatus: "NEW", TriggerPrice: "90"},
		{AlgoID: 3, Symbol: "BTCUSDT", OrderType: "TAKE_PROFIT_MARKET", AlgoStatus: "NEW", TriggerPrice: "110"},
	}))
	a := testApp(t, f, `{"trading_enabled":true,"markets":["usdm"],"symbol_whitelist":["BTCUSDT"],"allow_protection_orders":true}`, t.TempDir())
	out, err := a.callTool(context.Background(), listProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT"}`))
	if err != nil || strings.Contains(out, "LIMIT") || !strings.Contains(out, "STOP_MARKET") || !strings.Contains(out, "TAKE_PROFIT_MARKET") {
		t.Fatalf("protection list did not filter order types: err=%v output=%s", err, out)
	}
	f.on("GET fapi.binance.com /fapi/v1/openAlgoOrders", fixed([]algoOrderStatus{{AlgoID: 4, Symbol: "BTCUSDT", OrderType: "LIMIT", AlgoStatus: "NEW"}}))
	out, err = a.callTool(context.Background(), listProtectionUSDM, json.RawMessage(`{"symbol":"BTCUSDT"}`))
	if err != nil || out != "(no open USD-M algo protection orders)" {
		t.Fatalf("empty filtered protection list = %q, err=%v", out, err)
	}
}

func TestProtectionLedgerDoesNotCarryAllowanceAndFormatUsesWorkingType(t *testing.T) {
	l, _ := openLedger("")
	_ = l.update(func(s *ledgerState) error {
		l.roll("2026-01-01")
		s.Placed = append(s.Placed, placedOrder{Algo: true, Counts: true, Notional: 100, Status: "NEW"}, placedOrder{Counts: true, Notional: 25, Status: "NEW"})
		return nil
	})
	if used, _ := l.usage("2026-01-02"); used != 25 {
		t.Fatalf("algo protection carried allowance: %v", used)
	}
	out := formatAlgoOrder(algoOrderStatus{Symbol: "BTCUSDT", AlgoID: 1, OrderType: "STOP_MARKET", TriggerPrice: "90", WorkingType: "CONTRACT_PRICE"})
	if !strings.Contains(out, "trigger 90 CONTRACT_PRICE") || strings.Contains(out, "trigger 90 MARK_PRICE") {
		t.Fatalf("formatAlgoOrder ignored workingType: %s", out)
	}
}
