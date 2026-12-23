package main

// Exchange-side USD-M STOP_MARKET / TAKE_PROFIT_MARKET protection orders.
// These live on the conditional/algo endpoint, not /fapi/v1/order. They are
// always closing orders: one-way mode uses reduceOnly, while hedge mode only
// supports closePosition because the exchange forbids reduceOnly there.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	placeProtectionUSDM  = "binance_usdm_protection_order"
	cancelProtectionUSDM = "binance_usdm_protection_cancel"
	listProtectionUSDM   = "binance_usdm_protection_orders"
)

type protectionArgs struct {
	Symbol        string          `json:"symbol"`
	PositionSide  string          `json:"position_side"`
	Type          string          `json:"type"`
	TriggerPrice  json.RawMessage `json:"trigger_price"`
	Quantity      json.RawMessage `json:"quantity,omitempty"`
	ClosePosition bool            `json:"close_position,omitempty"`
}

type protectionCancelArgs struct {
	Symbol   string `json:"symbol"`
	AlgoID   int64  `json:"algo_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
}

type protectionPlan struct {
	Args   protectionArgs
	Params url.Values
	Qty    dec
	Mark   float64
	Open   float64
}

type algoOrderStatus struct {
	AlgoID        int64  `json:"algoId"`
	ClientAlgoID  string `json:"clientAlgoId"`
	Code          string `json:"code"`
	Msg           string `json:"msg"`
	OrderType     string `json:"orderType"`
	Symbol        string `json:"symbol"`
	Side          string `json:"side"`
	PositionSide  string `json:"positionSide"`
	Quantity      string `json:"quantity"`
	AlgoStatus    string `json:"algoStatus"`
	TriggerPrice  string `json:"triggerPrice"`
	WorkingType   string `json:"workingType"`
	ClosePosition bool   `json:"closePosition"`
	ReduceOnly    bool   `json:"reduceOnly"`
	ActualOrderID string `json:"actualOrderId"`
	ActualQty     string `json:"actualQty"`
	CreateTime    int64  `json:"createTime"`
	TriggerTime   int64  `json:"triggerTime"`
}

func isProtectionAction(name string) bool {
	return name == placeProtectionUSDM || name == cancelProtectionUSDM
}

func protectionNotional(p *protectionPlan) float64 {
	qty := 0.0
	if p.Params.Get("closePosition") == "true" {
		qty = abs(p.Open)
	} else if p.Qty.ok() {
		qty = p.Qty.Float()
	}
	if qty <= 0 || p.Mark <= 0 {
		return 0
	}
	return qty * p.Mark
}

func canAutoProtection(env *guardEnv, p *protectionPlan) bool {
	if env == nil || env.cfg == nil || env.cfg.PaperTrading || !env.cfg.AllowProtectionOrders ||
		env.cfg.AutoConfirmMaxUSDT <= 0 || !env.cfg.allows(marketUSDM, p.Args.Symbol) {
		return false
	}
	n := protectionNotional(p)
	return n > 0 && n <= env.cfg.AutoConfirmMaxUSDT
}

func isProtectionType(typ string) bool {
	return typ == "STOP_MARKET" || typ == "TAKE_PROFIT_MARKET"
}

func isOpenAlgoStatus(status string) bool {
	switch status {
	case "", "NEW", "TRIGGERING":
		return true
	default:
		return false
	}
}

// verifyProtectionCancel reads the authoritative algo order before any DELETE.
// The symbol is deliberately not sent to Binance's query endpoint. It is an
// input-side guard that must be checked against the response instead.
func (a *app) verifyProtectionCancel(ctx context.Context, c protectionCancelArgs) (algoOrderStatus, error) {
	st, err := a.queryAlgoOrder(ctx, c.Symbol, c.AlgoID, c.ClientID)
	if err != nil {
		return algoOrderStatus{}, fmt.Errorf("无法核实保护单：%w", err)
	}
	if st.Symbol != c.Symbol || st.AlgoID <= 0 || !isProtectionType(st.OrderType) || !isOpenAlgoStatus(st.AlgoStatus) {
		return algoOrderStatus{}, errors.New("要撤销的单不是可撤销的 STOP_MARKET / TAKE_PROFIT_MARKET 保护单")
	}
	if c.AlgoID > 0 && st.AlgoID != c.AlgoID || c.ClientID != "" && st.ClientAlgoID != c.ClientID {
		return algoOrderStatus{}, errors.New("返回的保护单身份与请求不符")
	}
	return st, nil
}

// autoProtectionCancelEligible applies the amount and current-price checks to
// an already verified protection order. A close-all algo has no fixed
// quantity, so it remains eligible after its type and symbol are verified.
func (a *app) autoProtectionCancelEligible(ctx context.Context, env *guardEnv, c protectionCancelArgs, st algoOrderStatus, fresh bool) error {
	if env.cfg.PaperTrading || env.cfg.AutoConfirmMaxUSDT <= 0 || !env.cfg.allows(marketUSDM, c.Symbol) {
		return errors.New("当前保护单不允许免确认撤单")
	}
	if err := checkWritable(env, marketUSDM); err != nil {
		return err
	}
	quantityText := strings.TrimSpace(st.Quantity)
	if st.ClosePosition || quantityText == "" {
		return nil
	}
	if quantity := ratOf(quantityText); quantity != nil && quantity.Sign() == 0 {
		return nil
	}
	qty, err := decFromString(st.Quantity)
	if err != nil || qty.Float() <= 0 {
		return errors.New("无法核实保护单数量")
	}
	mark, ok := env.market.price(marketUSDM, c.Symbol, env.now)
	if fresh {
		mark, err = a.readOrderPrice(ctx, marketUSDM, c.Symbol)
		ok = err == nil
	}
	if !ok || mark <= 0 {
		return errors.New("缺少可核验的 U 本位标记价")
	}
	if qty.Float()*mark > env.cfg.AutoConfirmMaxUSDT {
		return errors.New("保护单名义金额超过免确认上限")
	}
	return nil
}

// canAutoProtectionCancel performs the whitelist and fresh revalidation for
// both the card and the execution. The query is also done by doProtectionAction
// for manual cards, before the DELETE can be sent.
func (a *app) canAutoProtectionCancel(ctx context.Context, c protectionCancelArgs, fresh bool) error {
	env := a.env()
	if env.cfg.PaperTrading || env.cfg.AutoConfirmMaxUSDT <= 0 || !env.cfg.allows(marketUSDM, c.Symbol) {
		return errors.New("当前保护单不允许免确认撤单")
	}
	st, err := a.verifyProtectionCancel(ctx, c)
	if err != nil {
		return err
	}
	return a.autoProtectionCancelEligible(ctx, env, c, st, fresh)
}

func (a *app) planProtection(ctx context.Context, env *guardEnv, raw []byte, fresh bool) (*protectionPlan, error) {
	var in protectionArgs
	if err := decodeStrict(raw, &in); err != nil {
		return nil, err
	}
	if err := checkWritable(env, marketUSDM); err != nil {
		return nil, err
	}
	if !env.cfg.AllowProtectionOrders {
		return nil, errors.New("保护单未开启：在 设置 › 扩展 › 币安 打开「允许 U 本位保护单」")
	}
	in.Symbol = strings.ToUpper(strings.TrimSpace(in.Symbol))
	in.PositionSide = strings.ToUpper(strings.TrimSpace(in.PositionSide))
	in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
	switch {
	case !symbolRE.MatchString(in.Symbol):
		return nil, errors.New("symbol 不是币安的交易对代码")
	case !env.cfg.allows(marketUSDM, in.Symbol):
		return nil, fmt.Errorf("%s 不在允许下单的币对里（设置 › 扩展 › 币安 › 允许下单的币对）", in.Symbol)
	case in.Type != "STOP_MARKET" && in.Type != "TAKE_PROFIT_MARKET":
		return nil, errors.New("type 只能是 STOP_MARKET 或 TAKE_PROFIT_MARKET")
	case !presentDecimal(in.TriggerPrice):
		return nil, errors.New("需要 trigger_price")
	}
	trigger, err := parseDec(in.TriggerPrice)
	if err != nil {
		return nil, fmt.Errorf("trigger_price: %v", err)
	}
	qty, err := optionalDec(in.Quantity, "quantity")
	if err != nil {
		return nil, err
	}
	if in.ClosePosition && qty.ok() {
		return nil, errors.New("close_position 和 quantity 只能给一个")
	}

	// A write always re-reads position mode, position size and mark price. The
	// describe card only uses caches and never reaches the network.
	dual, known := env.dual(marketUSDM)
	if fresh {
		if err := a.refreshDual(ctx, marketUSDM); err != nil {
			return nil, fmt.Errorf("无法读取持仓模式，没有下单：%w", err)
		}
		env = a.env()
		dual, known = env.dual(marketUSDM)
	}
	if !known {
		return nil, errors.New("还不知道 U 本位的持仓模式（单向 / 双向），稍后再试")
	}
	side := "BOTH"
	if dual {
		if in.PositionSide != "LONG" && in.PositionSide != "SHORT" {
			return nil, errors.New("双向持仓模式下需要 position_side：LONG 或 SHORT")
		}
		side = in.PositionSide
		if !in.ClosePosition || qty.ok() {
			return nil, errors.New("双向持仓模式只支持 close_position=true 的全仓保护单；交易所禁止 reduceOnly，普通数量单在仓位消失后可能反向开仓")
		}
	} else {
		if in.PositionSide != "" && in.PositionSide != "BOTH" {
			return nil, errors.New("单向持仓模式不能带 position_side LONG / SHORT")
		}
		if in.ClosePosition {
			return nil, errors.New("单向持仓模式请给 quantity；本实现不用 closePosition，以便交易所强制执行 reduceOnly")
		}
		if !qty.ok() {
			return nil, errors.New("需要 quantity（不支持 close_position）")
		}
	}

	open, ok := env.position(marketUSDM, in.Symbol, side)
	if fresh {
		positions, err := a.readPositions(ctx, marketUSDM)
		if err != nil {
			return nil, fmt.Errorf("无法读取当前持仓，没有下单：%w", err)
		}
		a.watchPositions(marketUSDM, positions, env.now)
		env = a.env()
		open, ok = env.position(marketUSDM, in.Symbol, side)
	}
	if !ok {
		return nil, errors.New("还没有读到当前持仓，稍后再试")
	}
	wantSide := "SELL"
	if (side == "BOTH" && open < 0) || (side == "SHORT" && open < 0) {
		wantSide = "BUY"
	}
	if open == 0 || (side != "BOTH" && ((side == "LONG" && open <= 0) || (side == "SHORT" && open >= 0))) {
		return nil, errors.New("这个方向没有对应持仓，拒绝挂保护单")
	}
	if side == "BOTH" && ((wantSide == "SELL" && open <= 0) || (wantSide == "BUY" && open >= 0)) {
		return nil, errors.New("只减仓方向和当前持仓不符")
	}
	if qty.ok() && qty.Float() > abs(open)+1e-12 {
		return nil, fmt.Errorf("保护单数量 %s 超过当前持仓 %s", qty, fmtNum(abs(open)))
	}

	rules := env.market.rule(marketUSDM, in.Symbol)
	if rules == nil || env.market.rulesAge(marketUSDM, env.now) > 3*time.Hour {
		return nil, errors.New("还没有这个币对的交易规则（或已过期），稍后再试")
	}
	if rules.Status != "TRADING" {
		return nil, fmt.Errorf("%s 现在不能交易（%s）", in.Symbol, rules.Status)
	}
	if len(rules.OrderTypes) > 0 && !rules.OrderTypes[in.Type] {
		return nil, fmt.Errorf("%s 不支持 %s 条件单", in.Symbol, in.Type)
	}
	mark, freshMark := env.market.price(marketUSDM, in.Symbol, env.now)
	if fresh {
		mark, err = a.readOrderPrice(ctx, marketUSDM, in.Symbol)
		if err != nil {
			return nil, fmt.Errorf("下单前取不到标记价，没有下单：%w", err)
		}
		freshMark = true
	}
	if !freshMark || mark <= 0 {
		return nil, errors.New("标记价数据过期，稍后再试")
	}
	if !trigger.multipleOf(rules.TickSize) {
		return nil, fmt.Errorf("trigger_price %s 不是最小价格单位 %s 的整数倍", trigger, ratText(rules.TickSize))
	}
	if rules.MinPrice != nil && trigger.r.Cmp(rules.MinPrice) < 0 || rules.MaxPrice != nil && trigger.r.Cmp(rules.MaxPrice) > 0 {
		return nil, errors.New("trigger_price 超出这个币对允许的价格范围")
	}
	// SELL closes a long: STOP below mark, TAKE_PROFIT above. BUY closes a
	// short: STOP above mark, TAKE_PROFIT below. Equality would immediately trigger.
	wrongSide := false
	switch in.Type {
	case "STOP_MARKET":
		wrongSide = wantSide == "SELL" && trigger.Float() >= mark || wantSide == "BUY" && trigger.Float() <= mark
	case "TAKE_PROFIT_MARKET":
		wrongSide = wantSide == "SELL" && trigger.Float() <= mark || wantSide == "BUY" && trigger.Float() >= mark
	}
	if wrongSide {
		want := "低于"
		if (in.Type == "STOP_MARKET" && wantSide == "BUY") || (in.Type == "TAKE_PROFIT_MARKET" && wantSide == "SELL") {
			want = "高于"
		}
		return nil, fmt.Errorf("%s 的 trigger_price 必须%s当前标记价 %s（立即触发的一侧会被拒绝）", in.Type, want, fmtNum(mark))
	}
	if qty.ok() {
		if !qty.multipleOf(rules.StepSize) {
			return nil, fmt.Errorf("quantity %s 不是最小数量单位 %s 的整数倍", qty, ratText(rules.StepSize))
		}
		if rules.MinQty != nil && qty.r.Cmp(rules.MinQty) < 0 {
			return nil, fmt.Errorf("quantity %s 小于最小数量 %s", qty, ratText(rules.MinQty))
		}
		if rules.MaxQty != nil && qty.r.Cmp(rules.MaxQty) > 0 {
			return nil, fmt.Errorf("quantity %s 大于最大数量 %s", qty, ratText(rules.MaxQty))
		}
	}

	p := &protectionPlan{Args: in, Mark: mark, Open: open, Qty: qty, Params: url.Values{}}
	q := p.Params
	q.Set("algoType", "CONDITIONAL")
	q.Set("symbol", in.Symbol)
	q.Set("side", wantSide)
	q.Set("type", in.Type)
	q.Set("triggerPrice", trigger.String())
	q.Set("workingType", "MARK_PRICE")
	// Binance's priceProtect gate compares mark and contract price against
	// triggerProtect. Leaving it out keeps an emergency close from being
	// suppressed during a fast mark/contract divergence.
	if side != "BOTH" {
		q.Set("positionSide", side)
	}
	if in.ClosePosition {
		q.Set("closePosition", "true")
	} else {
		q.Set("quantity", qty.String())
		q.Set("reduceOnly", "true")
	}
	return p, nil
}

func presentDecimal(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""`
}

func protectionSummary(p *protectionPlan) string {
	a := p.Args
	side := p.Params.Get("side")
	amount := "整个持仓（closePosition）"
	if q := p.Params.Get("quantity"); q != "" {
		amount = q
	}
	return fmt.Sprintf("币安 · U 本位合约 · 保护单\n币对　%s\n类型　%s\n方向　%s\n持仓方向　%s\n数量　%s\n触发价　%s（标记价 %s）\n触发价格类型　MARK_PRICE\n只减仓　是\n说明　保护单不计入每日开仓额度和笔数；仍需白名单、交易开关与确认",
		a.Symbol, a.Type, side, firstOf(a.PositionSide, "BOTH"), amount, p.Params.Get("triggerPrice"), fmtNum(p.Mark))
}

func (a *app) parseProtectionCancel(env *guardEnv, raw []byte) (protectionCancelArgs, error) {
	var c protectionCancelArgs
	if err := decodeStrict(raw, &c); err != nil {
		return c, err
	}
	c.Symbol = strings.ToUpper(strings.TrimSpace(c.Symbol))
	c.ClientID = strings.TrimSpace(c.ClientID)
	switch {
	case !env.cfg.AllowProtectionOrders:
		return c, errors.New("保护单未开启：在 设置 › 扩展 › 币安 打开「允许 U 本位保护单」")
	case !symbolRE.MatchString(c.Symbol):
		return c, errors.New("symbol 不是币安的交易对代码")
	case !env.cfg.allows(marketUSDM, c.Symbol):
		return c, fmt.Errorf("%s 不在允许操作的币对白名单里", c.Symbol)
	case (c.AlgoID > 0) == (c.ClientID != ""):
		return c, errors.New("撤保护单需要 algo_id 或 client_id 之一")
	case c.AlgoID < 0, len(c.ClientID) > 36:
		return c, errors.New("算法单 ID 不对")
	}
	if err := checkWritable(env, marketUSDM); err != nil {
		return c, err
	}
	return c, nil
}

func (a *app) protectionCancelSummary(c protectionCancelArgs) string {
	ref := fmt.Sprintf("#%d", c.AlgoID)
	if c.ClientID != "" {
		ref = "client id " + c.ClientID
	}
	return fmt.Sprintf("币安 · U 本位合约 · 撤销保护单\n币对　%s\n算法单　%s\n即使当前没有持仓也可以撤销残留保护单", c.Symbol, ref)
}

func (a *app) doProtectionAction(ctx context.Context, requestID, reqKey, name string, raw []byte, auto bool) (map[string]any, error) {
	env := a.env()
	if env.cfg.PaperTrading {
		return nil, errors.New("纸面模拟模式不提供交易所保护单")
	}
	if name == cancelProtectionUSDM {
		c, err := a.parseProtectionCancel(env, raw)
		if err != nil {
			return nil, err
		}
		st, err := a.verifyProtectionCancel(ctx, c)
		if err != nil {
			return nil, fmt.Errorf("撤销保护单前核验失败：%w", err)
		}
		if auto {
			if err := a.autoProtectionCancelEligible(ctx, a.env(), c, st, true); err != nil {
				return nil, fmt.Errorf("当前免确认保护单撤单复核失败：%w", err)
			}
		}
		q := url.Values{}
		if c.AlgoID > 0 {
			q.Set("algoId", strconv.FormatInt(c.AlgoID, 10))
		} else {
			q.Set("clientAlgoId", c.ClientID)
		}
		var cancelled algoOrderStatus
		if err := a.client().signed(ctx, hostUSDM, "DELETE", usdmAlgoPath, q, &cancelled); err != nil {
			return nil, fmt.Errorf("撤销保护单失败：%v", err)
		}
		status := "CANCELED"
		id := cancelled.AlgoID
		if id == 0 {
			id = st.AlgoID
		}
		clientID := firstOf(cancelled.ClientAlgoID, firstOf(st.ClientAlgoID, c.ClientID))
		r := writeResult{Text: fmt.Sprintf("已撤销 %s 保护单 #%d（状态 %s，client id %s）", c.Symbol, id, status, clientID),
			MessageRef: strconv.FormatInt(id, 10), ArgsKey: reqKey, At: a.now()}
		_ = a.ledger.update(func(s *ledgerState) error {
			s.Results[requestID] = r
			for i := range s.Placed {
				p := &s.Placed[i]
				if p.Algo && p.Symbol == c.Symbol && ((c.AlgoID > 0 && p.AlgoID == c.AlgoID) || (c.ClientID != "" && p.ClientID == c.ClientID)) {
					p.Status = status
				}
			}
			return nil
		})
		return answer(r), nil
	}

	p, err := a.planProtection(ctx, env, raw, true)
	if err != nil {
		return nil, fmt.Errorf("没有挂保护单：%v", err)
	}
	if auto && !canAutoProtection(a.env(), p) {
		return nil, errors.New("当前保护单不符合免确认条件")
	}
	cid := clientOrderID(requestID)
	now := a.now()
	order := placedOrder{Market: marketUSDM, Symbol: p.Args.Symbol, Algo: true, ClientID: cid, Side: p.Params.Get("side"),
		Type: p.Args.Type, Quantity: p.Params.Get("quantity"), Price: p.Params.Get("triggerPrice"), Reducing: true,
		Status: "PENDING_SUBMIT", At: now, RequestID: requestID, ArgsKey: reqKey}
	if err := a.ledger.update(func(s *ledgerState) error {
		a.ledger.roll(env.cfg.dayKey(now))
		savePlacedOrder(s, order)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("没有挂保护单：无法写入本地台账：%w", err)
	}
	q := url.Values{}
	for k, v := range p.Params {
		q[k] = v
	}
	q.Set("clientAlgoId", cid)
	var st algoOrderStatus
	err = a.client().signed(ctx, hostUSDM, "POST", usdmAlgoPath, q, &st)
	if err != nil && orderOutcomeUnknown(err) {
		found, verdict := a.resolveUnknownAlgo(ctx, p.Args.Symbol, cid)
		switch verdict {
		case verdictFound:
			st, err = found, nil
		case verdictAbsent:
			_ = a.ledger.update(func(s *ledgerState) error {
				for i := range s.Placed {
					if s.Placed[i].RequestID == requestID && s.Placed[i].Status == "PENDING_SUBMIT" {
						s.Placed[i].Status = "NOT_FOUND"
					}
				}
				return nil
			})
			errMsg := fmt.Sprintf("没挂成：币安确认没有这笔保护单（%v）；不会自动重发", err)
			r := writeResult{Text: errMsg, ArgsKey: reqKey, Error: errMsg, At: a.now()}
			_ = a.ledger.update(func(s *ledgerState) error { s.Results[requestID] = r; return nil })
			return nil, errors.New(errMsg)
		default:
			msg := fmt.Sprintf("保护单结果不明（%v），扩展没有重发。请按 client id %s 在币安核对；确认前不要对同一仓位重复挂单", err, cid)
			a.rememberAlgoOutcome(requestID, reqKey, order, msg)
			a.raise(event{Thread: "order:unknown:" + cid, Kind: "order_rejected", Tier: "action", Push: "time-sensitive", At: a.now(),
				Title: fmt.Sprintf("币安 %s 保护单结果不明", p.Args.Symbol), Body: msg})
			return answer(writeResult{Text: msg}), nil
		}
	}
	if err != nil {
		_ = a.ledger.update(func(s *ledgerState) error { removePlacedOrder(s, requestID); return nil })
		return nil, fmt.Errorf("币安拒绝了这笔保护单：%v", err)
	}
	if st.AlgoID <= 0 {
		msg := fmt.Sprintf("币安已接受请求但响应缺少 algoId，扩展不会重发；请按 client id %s 查询", cid)
		a.rememberAlgoOutcome(requestID, reqKey, order, msg)
		return answer(writeResult{Text: msg}), nil
	}
	r := writeResult{Text: fmt.Sprintf("已挂保护单 %s %s #%d，状态 %s，触发价 %s（MARK_PRICE，client id %s）", p.Args.Symbol,
		p.Args.Type, st.AlgoID, st.AlgoStatus, st.TriggerPrice, cid), MessageRef: strconv.FormatInt(st.AlgoID, 10), ArgsKey: reqKey, At: a.now()}
	_ = a.ledger.update(func(s *ledgerState) error {
		s.Results[requestID] = r
		order.AlgoID, order.Status, order.At = st.AlgoID, st.AlgoStatus, r.At
		savePlacedOrder(s, order)
		return nil
	})
	return answer(r), nil
}

func (a *app) rememberAlgoOutcome(requestID, reqKey string, order placedOrder, msg string) {
	now := a.now()
	_ = a.ledger.update(func(s *ledgerState) error {
		s.Results[requestID] = writeResult{Text: msg, ArgsKey: reqKey, At: now}
		order.Status, order.At = "UNKNOWN", now
		savePlacedOrder(s, order)
		return nil
	})
}

func (a *app) recoverInFlightAlgo(ctx context.Context, requestID, reqKey string, prev placedOrder) (map[string]any, error) {
	if prev.Status != "PENDING_SUBMIT" {
		return nil, fmt.Errorf("该保护单已记录在台账中（状态 %s，client id %s），不会重发；可用保护单查询核对", statusName(prev.Status), prev.ClientID)
	}
	found, verdict := a.resolveUnknownAlgo(ctx, prev.Symbol, prev.ClientID)
	switch verdict {
	case verdictFound:
		r := writeResult{Text: fmt.Sprintf("已挂保护单 %s %s #%d，状态 %s（client id %s）", prev.Symbol, prev.Type, found.AlgoID,
			found.AlgoStatus, prev.ClientID), MessageRef: strconv.FormatInt(found.AlgoID, 10), ArgsKey: reqKey, At: a.now()}
		_ = a.ledger.update(func(s *ledgerState) error {
			s.Results[requestID] = r
			prev.AlgoID, prev.Status, prev.At = found.AlgoID, found.AlgoStatus, r.At
			savePlacedOrder(s, prev)
			return nil
		})
		return answer(r), nil
	case verdictAbsent:
		msg := fmt.Sprintf("没挂成：币安确认没有这笔保护单（client id %s）；不会自动重发", prev.ClientID)
		r := writeResult{Text: msg, ArgsKey: reqKey, Error: msg, At: a.now()}
		_ = a.ledger.update(func(s *ledgerState) error {
			s.Results[requestID] = r
			prev.Status, prev.At = "NOT_FOUND", r.At
			savePlacedOrder(s, prev)
			return nil
		})
		return nil, errors.New(msg)
	default:
		return nil, fmt.Errorf("保护单结果仍不明确，不会重发；请按 client id %s 查询", prev.ClientID)
	}
}

func (a *app) toolProtectionOrders(ctx context.Context, raw []byte) (string, error) {
	var in protectionCancelArgs
	if err := decodeStrict(raw, &in); err != nil {
		return "", err
	}
	in.Symbol = strings.ToUpper(strings.TrimSpace(in.Symbol))
	in.ClientID = strings.TrimSpace(in.ClientID)
	if !symbolRE.MatchString(in.Symbol) || in.AlgoID < 0 || len(in.ClientID) > 36 {
		return "", errors.New("symbol is required and must be valid")
	}
	if (in.AlgoID > 0 || in.ClientID != "") && (in.AlgoID > 0) == (in.ClientID != "") {
		return "", errors.New("give algo_id or client_id, not both")
	}
	if in.AlgoID > 0 || in.ClientID != "" {
		st, err := a.queryAlgoOrder(ctx, in.Symbol, in.AlgoID, in.ClientID)
		if err != nil {
			return "", err
		}
		if st.Symbol != in.Symbol {
			return "", fmt.Errorf("algo order response symbol %q does not match requested symbol %q", st.Symbol, in.Symbol)
		}
		if !isProtectionType(st.OrderType) {
			return "(no open USD-M algo protection orders)", nil
		}
		return formatAlgoOrder(st), nil
	}
	q := url.Values{"symbol": {in.Symbol}, "algoType": {"CONDITIONAL"}}
	var rows []algoOrderStatus
	if err := a.client().signed(ctx, hostUSDM, "GET", usdmAlgoOpenPath, q, &rows); err != nil {
		return "", err
	}
	filtered := rows[:0]
	for _, st := range rows {
		if isProtectionType(st.OrderType) {
			filtered = append(filtered, st)
		}
	}
	if len(filtered) == 0 {
		return "(no open USD-M algo protection orders)", nil
	}
	var b strings.Builder
	b.WriteString("symbol | algo id | client id | side | position side | type | trigger | qty | close all | reduce only | status\n")
	for _, st := range filtered {
		fmt.Fprintf(&b, "%s | %d | %s | %s | %s | %s | %s | %s | %v | %v | %s\n", st.Symbol, st.AlgoID, st.ClientAlgoID,
			st.Side, st.PositionSide, st.OrderType, st.TriggerPrice, firstOf(st.Quantity, "-"), st.ClosePosition, st.ReduceOnly, st.AlgoStatus)
	}
	return b.String(), nil
}

func formatAlgoOrder(st algoOrderStatus) string {
	return fmt.Sprintf("%s algo %d (client %s): %s %s %s, trigger %s %s, qty %s, closePosition %v, reduceOnly %v, status %s, actualOrderId %s, actualQty %s",
		st.Symbol, st.AlgoID, st.ClientAlgoID, st.Side, st.PositionSide, st.OrderType, st.TriggerPrice,
		firstOf(st.WorkingType, "-"),
		firstOf(st.Quantity, "-"), st.ClosePosition, st.ReduceOnly, st.AlgoStatus, firstOf(st.ActualOrderID, "-"), firstOf(st.ActualQty, "-"))
}

func (a *app) queryAlgoOrder(ctx context.Context, symbol string, id int64, cid string) (algoOrderStatus, error) {
	q := url.Values{}
	if id > 0 {
		q.Set("algoId", strconv.FormatInt(id, 10))
	} else {
		q.Set("clientAlgoId", cid)
	}
	var st algoOrderStatus
	err := a.client().signed(ctx, hostUSDM, "GET", usdmAlgoPath, q, &st)
	return st, err
}

func (a *app) resolveUnknownAlgo(ctx context.Context, symbol, cid string) (algoOrderStatus, verdict) {
	absent := 0
	for i := 0; i < resolveTries; i++ {
		if ctx.Err() != nil {
			return algoOrderStatus{}, verdictUnknown
		}
		if i > 0 {
			timer := time.NewTimer(resolveGap)
			select {
			case <-ctx.Done():
				timer.Stop()
				return algoOrderStatus{}, verdictUnknown
			case <-timer.C:
			}
		}
		qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		st, err := a.queryAlgoOrder(qctx, symbol, 0, cid)
		cancel()
		var ae *apiError
		switch {
		case err == nil && st.AlgoID > 0:
			if st.Symbol != symbol {
				return algoOrderStatus{}, verdictUnknown
			}
			return st, verdictFound
		case errors.As(err, &ae) && ae.Code == -2013:
			absent++
			if absent >= 2 {
				return algoOrderStatus{}, verdictAbsent
			}
		default:
			absent = 0
		}
	}
	return algoOrderStatus{}, verdictUnknown
}
