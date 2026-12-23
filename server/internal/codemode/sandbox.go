package codemode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/dop251/goja"
)

// Hard guardrails enforced by Executor.
const (
	DefaultTimeout             = 25 * time.Second
	MinTimeout                 = 100 * time.Millisecond
	MaxTimeout                 = 60 * time.Second
	DefaultMaxCalls            = 32
	MaxCallsCap                = 32
	MaxBatchTasks              = 32
	MaxConcurrency             = 6
	MaxWritesCap               = 8
	DefaultMaxInputResultBytes = 256 * 1024
	MinInputResultBytes        = 1024
	MaxInputResultBytesCap     = 256 * 1024
	DefaultMaxOutputBytes      = 8192
	MinOutputBytes             = 512
	MaxOutputBytesCap          = 8192
	MaxCodeBytes               = 64 * 1024
	MaxArgsBytes               = 64 * 1024
	MaxCallStackSize           = 256

	// Bounded JS-to-Go export limits to prevent sparse-array allocation or
	// unbounded object traversal inside the in-process VM.
	MaxExportDepth       = 16
	MaxExportElements    = 2000
	MaxExportTotalNodes  = 10000
	MaxExportStringBytes = 256 * 1024
	MaxExportTotalBytes  = 1024 * 1024
)

var (
	errExecTimeout = errors.New("execution timed out or cancelled")
	byteSliceType  = reflect.TypeOf([]byte(nil))
	timeType       = reflect.TypeOf(time.Time{})

	reservedToolsProps = map[string]struct{}{
		"call":         {},
		"list":         {},
		"batch":        {},
		"parallel":     {},
		"requestWrite": {},
		"__proto__":    {},
		"constructor":  {},
		"prototype":    {},
		"toString":     {},
		"valueOf":      {},
	}
)

// Executor runs bounded JavaScript scripts against a fixed session tool catalog.
// An Executor is safe for concurrent use by multiple goroutines; each Execute
// call creates a fresh goja VM and isolated call budget.
type Executor struct {
	caller          Caller
	catalog         map[string]ToolSpec
	readTools       []ToolSpec
	blocked         map[string]struct{}
	writeHook       WriteHook
	maxWrites       int
	maxInputBytes   int
	defaultMaxCalls int
}

// NewExecutor builds an Executor for one session's tool catalog.
func NewExecutor(caller Caller, catalog []ToolSpec, opts ...Option) *Executor {
	cfg := config{
		maxInputBytes:   DefaultMaxInputResultBytes,
		defaultMaxCalls: DefaultMaxCalls,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	blocked := make(map[string]struct{}, len(builtinMetaTools)+len(cfg.extraBlocked))
	for k := range builtinMetaTools {
		blocked[k] = struct{}{}
	}
	for k := range cfg.extraBlocked {
		blocked[k] = struct{}{}
	}

	byName := make(map[string]ToolSpec, len(catalog))
	readList := make([]ToolSpec, 0, len(catalog))
	for _, spec := range catalog {
		if spec.name == "" {
			continue
		}
		byName[spec.name] = spec
	}
	for _, spec := range byName {
		if _, isBlocked := blocked[normalizeToolName(spec.name)]; isBlocked {
			continue
		}
		if spec.IsReadOnly() {
			readList = append(readList, spec)
		}
	}
	sort.Slice(readList, func(i, j int) bool {
		return readList[i].name < readList[j].name
	})

	maxWrites := 0
	if cfg.writeHook != nil {
		maxWrites = cfg.maxWrites
	}

	return &Executor{
		caller:          caller,
		catalog:         byName,
		readTools:       readList,
		blocked:         blocked,
		writeHook:       cfg.writeHook,
		maxWrites:       maxWrites,
		maxInputBytes:   cfg.maxInputBytes,
		defaultMaxCalls: cfg.defaultMaxCalls,
	}
}

// ReadTools returns a sorted copy of the read-only tools exposed inside the sandbox.
func (e *Executor) ReadTools() []ToolSpec {
	out := make([]ToolSpec, len(e.readTools))
	copy(out, e.readTools)
	return out
}

func (e *Executor) isBlocked(name string) bool {
	_, ok := e.blocked[normalizeToolName(name)]
	return ok
}

type batchTask struct {
	Tool   string         `json:"tool,omitempty"`
	Name   string         `json:"name,omitempty"`
	API    string         `json:"api,omitempty"`
	Params map[string]any `json:"params,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
}

func (t batchTask) targetName() string {
	for _, s := range []string{t.Tool, t.Name, t.API} {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (t batchTask) targetParams() map[string]any {
	if t.Params != nil {
		return t.Params
	}
	return t.Args
}

type batchItemResult struct {
	OK    bool   `json:"ok"`
	Tool  string `json:"tool"`
	Data  any    `json:"data,omitempty"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

type sandboxRun struct {
	ctx           context.Context
	exec          *Executor
	maxCalls      int
	maxWrites     int
	maxInputBytes int

	callsUsed   atomic.Int64
	failedCalls atomic.Int64
	writesUsed  atomic.Int64

	errMu  sync.Mutex
	errors []callError
}

func (r *sandboxRun) recordError(tool, code, msg string) {
	if msg == "" {
		return
	}
	r.failedCalls.Add(1)
	r.errMu.Lock()
	defer r.errMu.Unlock()
	if len(r.errors) < 64 {
		r.errors = append(r.errors, callError{Tool: tool, Code: code, Error: msg})
	}
}

func (r *sandboxRun) acquireCallSlot() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	for {
		cur := r.callsUsed.Load()
		if int(cur) >= r.maxCalls {
			return NewCodedError("budget_exceeded", fmt.Sprintf("tool call budget exceeded (limit: %d)", r.maxCalls))
		}
		if r.callsUsed.CompareAndSwap(cur, cur+1) {
			return nil
		}
	}
}

func (r *sandboxRun) acquireWriteSlot() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	for {
		cur := r.writesUsed.Load()
		if int(cur) >= r.maxWrites {
			return NewCodedError("write_limit_exceeded", fmt.Sprintf("write request limit exceeded (limit: %d)", r.maxWrites))
		}
		if r.writesUsed.CompareAndSwap(cur, cur+1) {
			return nil
		}
	}
}

func sanitizePublicText(s, fallback string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "://") || strings.Contains(s, "\n") || strings.Contains(s, "\r") {
		return fallback
	}
	return truncateUTF8(s, maxRunes)
}

// sanitizeError maps caller/transport errors to controlled codes and messages.
// Unknown Go/network/URL errors never leak raw err.Error() strings.
func sanitizeError(err error) (code, msg string) {
	if err == nil {
		return "", ""
	}
	var ce CodedError
	if errors.As(err, &ce) {
		c := sanitizePublicText(ce.Code(), "tool_error", 64)
		m := sanitizePublicText(ce.Error(), c, 200)
		return c, m
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", "request timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled", "request cancelled"
	}
	return "tool_call_error", "tool call failed"
}

func newJSError(vm *goja.Runtime, code, msg string) *goja.Object {
	if ctor, ok := goja.AssertConstructor(vm.Get("Error")); ok {
		if obj, err := ctor(nil, vm.ToValue(msg)); err == nil && obj != nil {
			_ = obj.Set("code", code)
			return obj
		}
	}
	obj := vm.NewObject()
	_ = obj.Set("name", "Error")
	_ = obj.Set("message", msg)
	_ = obj.Set("code", code)
	return obj
}

func (r *sandboxRun) decodeToolPayload(tool string, raw json.RawMessage) (any, string, string) {
	if len(raw) > r.maxInputBytes {
		code := "result_too_large"
		msg := fmt.Sprintf("tool %q result (%d bytes) exceeds per-call input budget (%d bytes); add filters or pagination", tool, len(raw), r.maxInputBytes)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, "", ""
	}
	var out any
	if err := json.Unmarshal(trimmed, &out); err != nil {
		// Non-JSON plain text payload (already bounded to maxInputBytes).
		return string(trimmed), "", ""
	}
	return out, "", ""
}

func (r *sandboxRun) invokeRead(name string, params map[string]any) (any, string, string) {
	tool := strings.TrimSpace(name)
	if tool == "" {
		code, msg := "invalid_params", "tool name is required"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.isBlocked(tool) {
		code, msg := "recursion_blocked", fmt.Sprintf("tool %q cannot be invoked from inside code execution", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	spec, ok := r.exec.catalog[tool]
	if !ok {
		code, msg := "unknown_tool", fmt.Sprintf("tool %q is not in this session's catalog", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if !spec.IsReadOnly() {
		code, msg := "write_not_allowed", fmt.Sprintf("tool %q is not read-only (access=%q)", tool, spec.access)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if err := r.acquireCallSlot(); err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.caller == nil {
		code, msg := "unavailable", "tool caller is unavailable"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	argsJSON, err := marshalArgsObject(params)
	if err != nil {
		code, msg := "invalid_params", "failed to encode tool arguments"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	raw, err := r.exec.caller.Call(r.ctx, tool, argsJSON)
	if err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	return r.decodeToolPayload(tool, raw)
}

func (r *sandboxRun) invokeWrite(name string, params map[string]any, reason string) (map[string]any, string, string) {
	tool := strings.TrimSpace(name)
	if tool == "" {
		code, msg := "invalid_params", "tool name is required"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.isBlocked(tool) {
		code, msg := "recursion_blocked", fmt.Sprintf("tool %q cannot be invoked from inside code execution", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	spec, ok := r.exec.catalog[tool]
	if !ok {
		code, msg := "unknown_tool", fmt.Sprintf("tool %q is not in this session's catalog", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if spec.IsReadOnly() {
		code, msg := "invalid_write_target", fmt.Sprintf("tool %q is read-only; call it directly instead of requestWrite", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.writeHook == nil || r.maxWrites <= 0 {
		code, msg := "write_not_allowed", fmt.Sprintf("write requests are not enabled for tool %q", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if err := r.acquireWriteSlot(); err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if err := r.acquireCallSlot(); err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	argsJSON, err := marshalArgsObject(params)
	if err != nil {
		code, msg := "invalid_params", "failed to encode write arguments"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	wreq := WriteRequest{
		tool:   tool,
		args:   argsJSON,
		reason: truncateUTF8(strings.TrimSpace(reason), 240),
		access: spec.access,
	}
	wres, err := r.exec.writeHook.HandleWrite(r.ctx, wreq)
	if err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	switch wres.kind {
	case writeKindExecuted:
		data, code, msg := r.decodeToolPayload(tool, wres.payload)
		if msg != "" {
			return nil, code, msg
		}
		return map[string]any{
			"ok":      true,
			"pending": false,
			"tool":    tool,
			"data":    data,
		}, "", ""

	case writeKindPending:
		out := map[string]any{
			"ok":      false,
			"pending": true,
			"tool":    tool,
			"status":  sanitizePublicText(wres.status, "waiting_approval", 64),
			"message": sanitizePublicText(wres.message, "write request is awaiting approval", 200),
		}
		if len(bytes.TrimSpace(wres.payload)) > 0 {
			data, code, msg := r.decodeToolPayload(tool, wres.payload)
			if msg != "" {
				return nil, code, msg
			}
			out["data"] = data
		}
		return out, "", ""

	default:
		code := sanitizePublicText(wres.code, "write_denied", 64)
		msg := sanitizePublicText(wres.message, "write request denied", 200)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
}

func marshalArgsObject(params map[string]any) (json.RawMessage, error) {
	if len(params) == 0 {
		return json.RawMessage("{}"), nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// runBatch executes up to MaxBatchTasks read-only calls using a fixed worker
// pool of at most MaxConcurrency goroutines. Workers stop pulling new tasks
// as soon as ctx is cancelled or the call budget is exhausted.
func (r *sandboxRun) runBatch(tasks []batchTask) []batchItemResult {
	n := len(tasks)
	results := make([]batchItemResult, n)
	if n == 0 {
		return results
	}

	var next atomic.Int64
	workers := min(n, MaxConcurrency)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if err := r.ctx.Err(); err != nil {
					return
				}
				if int(r.callsUsed.Load()) >= r.maxCalls {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= n {
					return
				}
				t := tasks[idx]
				tool := t.targetName()
				data, code, errMsg := r.invokeRead(tool, t.targetParams())
				if errMsg != "" {
					results[idx] = batchItemResult{OK: false, Tool: tool, Code: code, Error: errMsg}
				} else {
					results[idx] = batchItemResult{OK: true, Tool: tool, Data: data}
				}
			}
		}()
	}
	wg.Wait()

	for i := range results {
		if results[i].Tool != "" || results[i].OK || results[i].Error != "" {
			continue
		}
		tool := tasks[i].targetName()
		if err := r.ctx.Err(); err != nil {
			code, msg := sanitizeError(err)
			r.recordError(tool, code, msg)
			results[i] = batchItemResult{OK: false, Tool: tool, Code: code, Error: msg}
			continue
		}
		code := "budget_exceeded"
		msg := fmt.Sprintf("tool call budget exceeded (limit: %d)", r.maxCalls)
		r.recordError(tool, code, msg)
		results[i] = batchItemResult{OK: false, Tool: tool, Code: code, Error: msg}
	}
	return results
}

type pristineBuiltins struct {
	jsonParse     goja.Callable
	setProto      *goja.Object
	setSizeGetter goja.Callable
	setForEach    goja.Callable
	mapProto      *goja.Object
	mapSizeGetter goja.Callable
	mapForEach    goja.Callable
	byteLenGetter goja.Callable
}

func capturePristineBuiltins(vm *goja.Runtime) *pristineBuiltins {
	b := &pristineBuiltins{}
	if vm == nil {
		return b
	}
	if jsonObj := vm.Get("JSON"); jsonObj != nil && !goja.IsUndefined(jsonObj) && !goja.IsNull(jsonObj) {
		b.jsonParse, _ = goja.AssertFunction(jsonObj.ToObject(vm).Get("parse"))
	}
	getProto := func(name string) *goja.Object {
		ctor := vm.Get(name)
		if ctor == nil || goja.IsUndefined(ctor) || goja.IsNull(ctor) {
			return nil
		}
		p := ctor.ToObject(vm).Get("prototype")
		if p == nil || goja.IsUndefined(p) || goja.IsNull(p) {
			return nil
		}
		obj, _ := p.(*goja.Object)
		return obj
	}
	getPropGetter := func(proto *goja.Object, prop string) goja.Callable {
		if proto == nil {
			return nil
		}
		objCtor := vm.Get("Object")
		if objCtor == nil || goja.IsUndefined(objCtor) {
			return nil
		}
		getOwnDesc, ok := goja.AssertFunction(objCtor.ToObject(vm).Get("getOwnPropertyDescriptor"))
		if !ok {
			return nil
		}
		desc, err := getOwnDesc(goja.Undefined(), proto, vm.ToValue(prop))
		if err != nil || desc == nil || goja.IsUndefined(desc) || goja.IsNull(desc) {
			return nil
		}
		fn, _ := goja.AssertFunction(desc.ToObject(vm).Get("get"))
		return fn
	}

	b.setProto = getProto("Set")
	if b.setProto != nil {
		b.setSizeGetter = getPropGetter(b.setProto, "size")
		b.setForEach, _ = goja.AssertFunction(b.setProto.Get("forEach"))
	}
	b.mapProto = getProto("Map")
	if b.mapProto != nil {
		b.mapSizeGetter = getPropGetter(b.mapProto, "size")
		b.mapForEach, _ = goja.AssertFunction(b.mapProto.Get("forEach"))
	}
	if u8Proto := getProto("Uint8Array"); u8Proto != nil {
		if typedArrayProto := u8Proto.Prototype(); typedArrayProto != nil {
			b.byteLenGetter = getPropGetter(typedArrayProto, "byteLength")
		}
	}
	return b
}

func (b *pristineBuiltins) parseJSON(vm *goja.Runtime, v any) (goja.Value, error) {
	if v == nil {
		return goja.Null(), nil
	}
	raw, err := marshalJSONCompact(v)
	if err != nil {
		return nil, err
	}
	if b != nil && b.jsonParse != nil {
		return b.jsonParse(goja.Undefined(), vm.ToValue(string(raw)))
	}
	return vm.ToValue(v), nil
}

func hasPrototype(obj, target *goja.Object) bool {
	if obj == nil || target == nil {
		return false
	}
	for p, depth := obj.Prototype(), 0; p != nil && depth < MaxExportDepth; p, depth = p.Prototype(), depth+1 {
		if p == target {
			return true
		}
	}
	return false
}

type exportBudget struct {
	ctx        context.Context
	nodes      int
	totalBytes int
	visited    map[*goja.Object]bool
	builtins   *pristineBuiltins
}

func newExportBudget(ctx context.Context, builtins *pristineBuiltins) *exportBudget {
	return &exportBudget{
		ctx:      ctx,
		visited:  map[*goja.Object]bool{},
		builtins: builtins,
	}
}

// exportBounded converts a goja.Value into plain JSON-safe Go values under
// strict depth, container-length, node-count, and byte-size limits without
// calling goja's unbounded Object.Export on arbitrary objects or arrays.
func exportBounded(vm *goja.Runtime, v goja.Value, depth int, b *exportBudget) (any, error) {
	if b.ctx != nil {
		if err := b.ctx.Err(); err != nil {
			return nil, err
		}
	}
	if depth > MaxExportDepth {
		return nil, fmt.Errorf("result nesting exceeds maximum depth (%d)", MaxExportDepth)
	}
	b.nodes++
	if b.nodes > MaxExportTotalNodes {
		return nil, fmt.Errorf("result exceeds maximum node count (%d)", MaxExportTotalNodes)
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}

	switch x := v.(type) {
	case *goja.Object:
		if b.visited[x] {
			return nil, errors.New("result contains a circular reference")
		}
		b.visited[x] = true
		defer delete(b.visited, x)

		switch {
		case x.ClassName() == "Array":
			lenVal := x.Get("length")
			if lenVal == nil || goja.IsUndefined(lenVal) {
				return []any{}, nil
			}
			n := lenVal.ToInteger()
			if n < 0 || n > MaxExportElements {
				return nil, fmt.Errorf("array length %d exceeds maximum (%d)", n, MaxExportElements)
			}
			out := make([]any, n)
			for i := int64(0); i < n; i++ {
				if b.ctx != nil {
					if err := b.ctx.Err(); err != nil {
						return nil, err
					}
				}
				elem, err := exportBounded(vm, x.Get(strconv.FormatInt(i, 10)), depth+1, b)
				if err != nil {
					return nil, err
				}
				out[i] = elem
			}
			return out, nil

		case x.ExportType() == timeType:
			if t, ok := x.Export().(time.Time); ok {
				if t.IsZero() {
					return nil, nil
				}
				s := t.Format(time.RFC3339Nano)
				b.totalBytes += len(s)
				if b.totalBytes > MaxExportTotalBytes {
					return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
				}
				return s, nil
			}
			return nil, errors.New("invalid Date value in result")

		case b.builtins != nil && hasPrototype(x, b.builtins.setProto) && b.builtins.setSizeGetter != nil && b.builtins.setForEach != nil:
			sizeVal, err := b.builtins.setSizeGetter(x)
			if err == nil && sizeVal != nil && !goja.IsUndefined(sizeVal) {
				size := sizeVal.ToInteger()
				if size < 0 || size > MaxExportElements {
					return nil, fmt.Errorf("Set size %d exceeds maximum (%d)", size, MaxExportElements)
				}
				out := make([]any, 0, size)
				var iterErr error
				cb := vm.ToValue(func(call goja.FunctionCall) goja.Value {
					if iterErr != nil {
						return goja.Undefined()
					}
					if len(out) >= MaxExportElements {
						iterErr = fmt.Errorf("Set size exceeds maximum (%d)", MaxExportElements)
						return goja.Undefined()
					}
					var elemVal goja.Value
					if len(call.Arguments) > 0 {
						elemVal = call.Arguments[0]
					}
					elem, err := exportBounded(vm, elemVal, depth+1, b)
					if err != nil {
						iterErr = err
						return goja.Undefined()
					}
					out = append(out, elem)
					return goja.Undefined()
				})
				if _, err := b.builtins.setForEach(x, cb); err != nil {
					return nil, err
				}
				if iterErr != nil {
					return nil, iterErr
				}
				return out, nil
			}

		case b.builtins != nil && hasPrototype(x, b.builtins.mapProto) && b.builtins.mapSizeGetter != nil && b.builtins.mapForEach != nil:
			sizeVal, err := b.builtins.mapSizeGetter(x)
			if err == nil && sizeVal != nil && !goja.IsUndefined(sizeVal) {
				size := sizeVal.ToInteger()
				if size < 0 || size > MaxExportElements {
					return nil, fmt.Errorf("Map size %d exceeds maximum (%d)", size, MaxExportElements)
				}
				out := make([]any, 0, size)
				var iterErr error
				cb := vm.ToValue(func(call goja.FunctionCall) goja.Value {
					if iterErr != nil {
						return goja.Undefined()
					}
					if len(out) >= MaxExportElements {
						iterErr = fmt.Errorf("Map size exceeds maximum (%d)", MaxExportElements)
						return goja.Undefined()
					}
					var valArg, keyArg goja.Value
					if len(call.Arguments) > 0 {
						valArg = call.Arguments[0]
					}
					if len(call.Arguments) > 1 {
						keyArg = call.Arguments[1]
					}
					ek, err := exportBounded(vm, keyArg, depth+1, b)
					if err != nil {
						iterErr = err
						return goja.Undefined()
					}
					ev, err := exportBounded(vm, valArg, depth+1, b)
					if err != nil {
						iterErr = err
						return goja.Undefined()
					}
					out = append(out, []any{ek, ev})
					return goja.Undefined()
				})
				if _, err := b.builtins.mapForEach(x, cb); err != nil {
					return nil, err
				}
				if iterErr != nil {
					return nil, iterErr
				}
				return out, nil
			}

		case x.ExportType() == byteSliceType:
			return exportUint8Array(x, b)
		}

		keys := x.Keys()
		if len(keys) > MaxExportElements {
			return nil, fmt.Errorf("object key count %d exceeds maximum (%d)", len(keys), MaxExportElements)
		}
		out := make(map[string]any, len(keys))
		for _, k := range keys {
			if b.ctx != nil {
				if err := b.ctx.Err(); err != nil {
					return nil, err
				}
			}
			b.totalBytes += len(k)
			if b.totalBytes > MaxExportTotalBytes {
				return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
			}
			val, err := exportBounded(vm, x.Get(k), depth+1, b)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil

	default:
		exp := v.Export()
		switch prim := exp.(type) {
		case nil, bool:
			return prim, nil
		case int64:
			return prim, nil
		case float64:
			if math.IsNaN(prim) || math.IsInf(prim, 0) {
				return nil, errors.New("result contains non-finite number (NaN/Infinity)")
			}
			return prim, nil
		case string:
			if len(prim) > MaxExportStringBytes {
				return nil, fmt.Errorf("string length %d exceeds maximum (%d bytes)", len(prim), MaxExportStringBytes)
			}
			b.totalBytes += len(prim)
			if b.totalBytes > MaxExportTotalBytes {
				return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
			}
			return prim, nil
		default:
			return nil, fmt.Errorf("unsupported value type %T in result", exp)
		}
	}
}

func exportUint8Array(x *goja.Object, b *exportBudget) (any, error) {
	if b.builtins == nil || b.builtins.byteLenGetter == nil {
		return nil, errors.New("Uint8Array byteLength getter unavailable")
	}
	lenVal, err := b.builtins.byteLenGetter(x)
	if err != nil || lenVal == nil || goja.IsUndefined(lenVal) {
		return nil, errors.New("invalid Uint8Array in result")
	}
	byteLen := lenVal.ToInteger()
	if byteLen < 0 || byteLen > MaxExportStringBytes || base64.StdEncoding.EncodedLen(int(byteLen)) > MaxExportStringBytes {
		return nil, fmt.Errorf("Uint8Array base64 length exceeds maximum (%d bytes)", MaxExportStringBytes)
	}
	raw, ok := x.Export().([]byte)
	if !ok {
		return nil, errors.New("invalid Uint8Array backing buffer")
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	b.totalBytes += len(encoded)
	if b.totalBytes > MaxExportTotalBytes {
		return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
	}
	return encoded, nil
}

// safeRejectionMessage returns a bounded rejection message using an explicit
// primitive whitelist without ever calling String() on Symbol, BigInt, or JS objects.
func safeRejectionMessage(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return "unknown error"
	}
	if _, isObj := v.(*goja.Object); isObj {
		return "promise rejected"
	}
	if _, isSym := v.(*goja.Symbol); isSym {
		return "promise rejected (symbol)"
	}
	if goja.IsBigInt(v) {
		return "promise rejected (bigint)"
	}
	if s, ok := v.(interface{ Length() int }); ok {
		if s.Length() > 512 {
			return "promise rejected (string exceeds 512 chars)"
		}
		return truncateUTF8(v.String(), 240)
	}
	switch exp := v.Export().(type) {
	case bool, int64, float64:
		return fmt.Sprintf("%v", exp)
	}
	return "promise rejected"
}

// Execute runs req inside a fresh in-process goja runtime and returns an Outcome
// whose JSON() is guaranteed to be valid UTF-8 JSON within the configured output budget.
func (e *Executor) Execute(ctx context.Context, req Request) (Outcome, error) {
	start := time.Now()
	maxCalls := normalizeInt(req.maxCalls, e.defaultMaxCalls, 1, MaxCallsCap)
	maxOut := normalizeInt(req.maxOutputBytes, DefaultMaxOutputBytes, MinOutputBytes, MaxOutputBytesCap)
	timeout := normalizeTimeout(req.timeoutMS)

	failFast := func(msg string) (Outcome, error) {
		resp := execResponse{
			OK:    false,
			Error: msg,
			Stats: execStats{
				MaxCalls:       maxCalls,
				MaxOutputBytes: maxOut,
				DurationMS:     time.Since(start).Milliseconds(),
			},
		}
		return finalizeOutcome(resp, maxOut)
	}

	if strings.TrimSpace(req.code) == "" {
		return failFast("code is required")
	}
	if len(req.code) > MaxCodeBytes {
		return failFast(fmt.Sprintf("code exceeds maximum size of %d bytes", MaxCodeBytes))
	}

	argsJSON := "{}"
	switch {
	case req.hasArgsRaw:
		trimmed := bytes.TrimSpace(req.argsRaw)
		if len(trimmed) > MaxArgsBytes {
			return failFast(fmt.Sprintf("args exceed maximum size of %d bytes", MaxArgsBytes))
		}
		if len(trimmed) > 0 {
			var probe map[string]any
			if err := json.Unmarshal(trimmed, &probe); err != nil {
				return failFast("args must be a valid JSON object")
			}
			argsJSON = string(trimmed)
		}
	case req.args != nil:
		rawArgs, err := json.Marshal(req.args)
		if err != nil {
			return failFast("args must be valid JSON")
		}
		if len(rawArgs) > MaxArgsBytes {
			return failFast(fmt.Sprintf("args exceed maximum size of %d bytes", MaxArgsBytes))
		}
		argsJSON = string(rawArgs)
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	run := &sandboxRun{
		ctx:           execCtx,
		exec:          e,
		maxCalls:      maxCalls,
		maxWrites:     e.maxWrites,
		maxInputBytes: e.maxInputBytes,
	}

	resultVal, execErr := runInVM(execCtx, run, argsJSON, req.code)

	resp := execResponse{
		OK: execErr == nil,
		Stats: execStats{
			Calls:          int(run.callsUsed.Load()),
			FailedCalls:    int(run.failedCalls.Load()),
			WriteCalls:     int(run.writesUsed.Load()),
			DurationMS:     time.Since(start).Milliseconds(),
			MaxCalls:       maxCalls,
			MaxOutputBytes: maxOut,
		},
	}

	run.errMu.Lock()
	if len(run.errors) > 0 {
		resp.Errors = append([]callError(nil), run.errors...)
	}
	run.errMu.Unlock()

	if execErr != nil {
		resp.Error = execErr.Error()
		return finalizeOutcome(resp, maxOut)
	}
	resp.Result = resultVal
	return finalizeOutcome(resp, maxOut)
}

func finalizeOutcome(resp execResponse, maxOut int) (Outcome, error) {
	raw, truncated, err := marshalBounded(resp, maxOut)
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{
		raw:         raw,
		ok:          resp.OK,
		errMsg:      resp.Error,
		calls:       resp.Stats.Calls,
		failedCalls: resp.Stats.FailedCalls,
		writeCalls:  resp.Stats.WriteCalls,
		durationMS:  resp.Stats.DurationMS,
		outputBytes: len(raw),
		truncated:   truncated,
	}, nil
}

// runInVM creates a fresh goja VM, keeps the cooperative timeout watchdog and
// panic recovery active across script execution, Promise resolution, error
// extraction, and bounded result export, and stops the watchdog only after the
// last VM touch completes. The recover() path never invokes any user JS code.
func runInVM(execCtx context.Context, run *sandboxRun, argsJSON string, code string) (result any, retErr error) {
	vm := goja.New()
	vm.SetMaxCallStackSize(MaxCallStackSize)

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-execCtx.Done():
			vm.Interrupt(errExecTimeout)
		case <-done:
		}
	}()

	// Never invoke any JS accessor, Error(), String(), or Export() on recovered
	// values: classify strictly by Go context/type and return a fixed Go message.
	defer func() {
		if r := recover(); r != nil {
			if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
				retErr = errors.New("execution timed out")
				return
			}
			if errors.Is(execCtx.Err(), context.Canceled) {
				retErr = errors.New("execution cancelled")
				return
			}
			if _, ok := r.(*goja.InterruptedError); ok {
				retErr = errors.New("execution interrupted")
				return
			}
			if _, ok := r.(*goja.Exception); ok {
				retErr = errors.New("script threw an exception")
				return
			}
			retErr = errors.New("script execution panic recovered")
		}
	}()

	builtins := capturePristineBuiltins(vm)
	if builtins.jsonParse == nil {
		return nil, errors.New("JSON.parse unavailable in VM")
	}

	argsJS, err := builtins.jsonParse(goja.Undefined(), vm.ToValue(argsJSON))
	if err != nil {
		return nil, errors.New(formatRunError(err, execCtx))
	}
	_ = vm.GlobalObject().DefineDataProperty("args", argsJS, goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE)
	if _, err := vm.RunString(`(function deepFreeze(o) {
		if (o && typeof o === "object" && !Object.isFrozen(o)) {
			Object.freeze(o);
			for (const k of Object.keys(o)) { deepFreeze(o[k]); }
		}
	})(args);`); err != nil {
		return nil, errors.New(formatRunError(err, execCtx))
	}

	toJSValue := func(v any) goja.Value {
		jsVal, err := builtins.parseJSON(vm, v)
		if err != nil {
			panic(newJSError(vm, "encode_error", "failed to materialize tool result"))
		}
		return jsVal
	}

	invokeDirect := func(toolName string, argVals []goja.Value) goja.Value {
		params, err := extractObjectParams(execCtx, vm, builtins, toolName, argVals)
		if err != nil {
			code, msg := sanitizeError(err)
			run.recordError(toolName, code, msg)
			panic(newJSError(vm, code, msg))
		}
		res, errCode, errMsg := run.invokeRead(toolName, params)
		if errMsg != "" {
			panic(newJSError(vm, errCode, errMsg))
		}
		return toJSValue(res)
	}

	callFn := func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(newJSError(vm, "invalid_params", "call requires a tool name"))
		}
		nameVal, err := exportBounded(vm, call.Arguments[0], 0, newExportBudget(execCtx, builtins))
		if err != nil {
			code, msg := sanitizeError(NewCodedError("invalid_params", err.Error()))
			panic(newJSError(vm, code, msg))
		}
		toolName, ok := nameVal.(string)
		if !ok || strings.TrimSpace(toolName) == "" {
			panic(newJSError(vm, "invalid_params", "call requires a non-empty string tool name"))
		}
		var rest []goja.Value
		if len(call.Arguments) > 1 {
			rest = call.Arguments[1:]
		}
		return invokeDirect(toolName, rest)
	}

	listFn := func(goja.FunctionCall) goja.Value {
		items := make([]map[string]any, 0, len(run.exec.readTools))
		for _, spec := range run.exec.readTools {
			entry := map[string]any{
				"name":        spec.name,
				"description": spec.description,
			}
			if spec.group != "" {
				entry["group"] = spec.group
			}
			items = append(items, entry)
		}
		return toJSValue(items)
	}

	requestWriteFn := func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(newJSError(vm, "invalid_params", "requestWrite requires a tool name"))
		}
		nameVal, err := exportBounded(vm, call.Arguments[0], 0, newExportBudget(execCtx, builtins))
		if err != nil {
			code, msg := sanitizeError(NewCodedError("invalid_params", err.Error()))
			panic(newJSError(vm, code, msg))
		}
		toolName, ok := nameVal.(string)
		if !ok || strings.TrimSpace(toolName) == "" {
			panic(newJSError(vm, "invalid_params", "requestWrite requires a non-empty string tool name"))
		}
		var paramArgs []goja.Value
		if len(call.Arguments) > 1 {
			paramArgs = call.Arguments[1:2]
		}
		params, err := extractObjectParams(execCtx, vm, builtins, toolName, paramArgs)
		if err != nil {
			code, msg := sanitizeError(err)
			run.recordError(toolName, code, msg)
			panic(newJSError(vm, code, msg))
		}
		var reason string
		if len(call.Arguments) > 2 && !goja.IsUndefined(call.Arguments[2]) && !goja.IsNull(call.Arguments[2]) {
			rv, err := exportBounded(vm, call.Arguments[2], 0, newExportBudget(execCtx, builtins))
			if err != nil {
				code, msg := sanitizeError(NewCodedError("invalid_params", err.Error()))
				panic(newJSError(vm, code, msg))
			}
			if rs, ok := rv.(string); ok {
				reason = rs
			}
		}
		res, errCode, errMsg := run.invokeWrite(toolName, params, reason)
		if errMsg != "" {
			panic(newJSError(vm, errCode, errMsg))
		}
		return toJSValue(res)
	}

	batchFn := func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 || goja.IsUndefined(call.Arguments[0]) || goja.IsNull(call.Arguments[0]) {
			return toJSValue([]any{})
		}
		tasks, err := decodeBatchTasks(execCtx, vm, builtins, call.Arguments[0])
		if err != nil {
			code, msg := sanitizeError(err)
			panic(newJSError(vm, code, msg))
		}
		res := run.runBatch(tasks)
		return toJSValue(res)
	}

	toolsObj := vm.NewObject()
	_ = toolsObj.Set("call", callFn)
	_ = toolsObj.Set("list", listFn)
	_ = toolsObj.Set("requestWrite", requestWriteFn)
	_ = toolsObj.Set("batch", batchFn)
	_ = toolsObj.Set("parallel", batchFn)

	for _, spec := range run.exec.readTools {
		if !isSafeJSIdentifier(spec.name) {
			continue
		}
		if _, reserved := reservedToolsProps[spec.name]; reserved {
			continue
		}
		toolName := spec.name
		_ = toolsObj.Set(toolName, func(call goja.FunctionCall) goja.Value {
			return invokeDirect(toolName, call.Arguments)
		})
	}

	_ = vm.GlobalObject().DefineDataProperty("tools", toolsObj, goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE)
	_ = vm.Set("call", callFn)
	_ = vm.Set("batch", batchFn)
	_ = vm.Set("parallel", batchFn)
	_ = vm.Set("requestWrite", requestWriteFn)
	if _, err := vm.RunString(`Object.freeze(tools);`); err != nil {
		return nil, errors.New(formatRunError(err, execCtx))
	}

	wrapped := "(async function() {\n\"use strict\";\n" + code + "\n})()"
	val, runErr := vm.RunString(wrapped)
	if runErr != nil {
		return nil, errors.New(formatRunError(runErr, execCtx))
	}

	targetVal := val
	if val != nil && !goja.IsUndefined(val) && !goja.IsNull(val) {
		if p, ok := val.Export().(*goja.Promise); ok {
			switch p.State() {
			case goja.PromiseStateFulfilled:
				targetVal = p.Result()
			case goja.PromiseStateRejected:
				return nil, fmt.Errorf("script rejected: %s", safeRejectionMessage(p.Result()))
			default:
				return nil, errors.New("script returned an unsettled promise")
			}
		}
	}

	budget := newExportBudget(execCtx, builtins)
	exported, err := exportBounded(vm, targetVal, 0, budget)
	if err != nil {
		return nil, errors.New(formatRunError(err, execCtx))
	}
	return exported, nil
}

func isSafeJSIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(unicode.IsLetter(r) || r == '_' || r == '$') {
				return false
			}
			continue
		}
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$') {
			return false
		}
	}
	return true
}

func formatRunError(err error, execCtx context.Context) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		return "execution timed out"
	}
	if errors.Is(err, context.Canceled) || errors.Is(execCtx.Err(), context.Canceled) {
		return "execution cancelled"
	}
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		return "execution interrupted"
	}
	var jsEx *goja.Exception
	if errors.As(err, &jsEx) {
		return safeRejectionMessage(jsEx.Value())
	}
	return truncateUTF8(err.Error(), 240)
}

func extractObjectParams(ctx context.Context, vm *goja.Runtime, builtins *pristineBuiltins, tool string, args []goja.Value) (map[string]any, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return map[string]any{}, nil
	}
	exp, err := exportBounded(vm, args[0], 0, newExportBudget(ctx, builtins))
	if err != nil {
		return nil, NewCodedError("invalid_params", err.Error())
	}
	m, ok := exp.(map[string]any)
	if !ok {
		return nil, NewCodedError("invalid_params", fmt.Sprintf("%s expects an object parameter", tool))
	}
	return m, nil
}

func decodeBatchTasks(ctx context.Context, vm *goja.Runtime, builtins *pristineBuiltins, v goja.Value) ([]batchTask, error) {
	obj, ok := v.(*goja.Object)
	if !ok || obj.ClassName() != "Array" {
		return nil, NewCodedError("invalid_params", "batch tasks must be an array of {tool, params}")
	}
	lenVal := obj.Get("length")
	if lenVal == nil || goja.IsUndefined(lenVal) {
		return []batchTask{}, nil
	}
	n := lenVal.ToInteger()
	if n < 0 || n > MaxBatchTasks {
		return nil, NewCodedError("batch_limit_exceeded", fmt.Sprintf("batch length %d exceeds maximum (%d)", n, MaxBatchTasks))
	}
	exp, err := exportBounded(vm, v, 0, newExportBudget(ctx, builtins))
	if err != nil {
		return nil, NewCodedError("invalid_params", err.Error())
	}
	raw, err := json.Marshal(exp)
	if err != nil {
		return nil, NewCodedError("invalid_params", "batch tasks must be an array of {tool, params}")
	}
	var tasks []batchTask
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return nil, NewCodedError("invalid_params", "batch tasks must be an array of {tool, params}")
	}
	return tasks, nil
}

func normalizeInt(val, def, minVal, maxVal int) int {
	if val <= 0 {
		return def
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func normalizeTimeout(ms int) time.Duration {
	if ms <= 0 {
		return DefaultTimeout
	}
	d := time.Duration(ms) * time.Millisecond
	if d < MinTimeout {
		return MinTimeout
	}
	if d > MaxTimeout {
		return MaxTimeout
	}
	return d
}
