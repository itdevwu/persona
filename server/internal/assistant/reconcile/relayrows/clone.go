package relayrows

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reconcile"
)

type fieldLayout struct {
	index     int
	jsonName  string
	omitEmpty bool
	fieldType reflect.Type
}

type typeLayout struct {
	convFields       []fieldLayout
	headFields       []fieldLayout
	allFields        []fieldLayout
	allConvOmitEmpty bool
}

type cloneMeta struct {
	hasRef       bool
	jsonFallback bool
}

var (
	layoutCache    sync.Map // reflect.Type -> *typeLayout
	cloneMetaCache sync.Map // reflect.Type -> cloneMeta
	timeType       = reflect.TypeFor[time.Time]()
)

func layoutOf(t reflect.Type) *typeLayout {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if cached, ok := layoutCache.Load(t); ok {
		return cached.(*typeLayout)
	}
	l := &typeLayout{allConvOmitEmpty: true}
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = sf.Name
		}
		omitEmpty := strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")
		fl := fieldLayout{
			index:     i,
			jsonName:  name,
			omitEmpty: omitEmpty,
			fieldType: sf.Type,
		}
		l.allFields = append(l.allFields, fl)
		if slices.Contains(conversationFields, name) && sf.Type.Kind() == reflect.Map {
			l.convFields = append(l.convFields, fl)
			if !omitEmpty {
				l.allConvOmitEmpty = false
			}
		} else {
			l.headFields = append(l.headFields, fl)
		}
	}
	actual, _ := layoutCache.LoadOrStore(t, l)
	return actual.(*typeLayout)
}

func cloneMetaOf(t reflect.Type) cloneMeta {
	if cached, ok := cloneMetaCache.Load(t); ok {
		return cached.(cloneMeta)
	}
	seen := map[reflect.Type]bool{}
	m := computeCloneMeta(t, seen)
	actual, _ := cloneMetaCache.LoadOrStore(t, m)
	return actual.(cloneMeta)
}

func computeCloneMeta(t reflect.Type, seen map[reflect.Type]bool) cloneMeta {
	if t == timeType {
		return cloneMeta{}
	}
	if seen[t] {
		return cloneMeta{hasRef: true}
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
		return cloneMeta{}
	case reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface:
		return cloneMeta{hasRef: true}
	case reflect.Array:
		return computeCloneMeta(t.Elem(), seen)
	case reflect.Struct:
		seen[t] = true
		defer delete(seen, t)
		var out cloneMeta
		for i := range t.NumField() {
			sf := t.Field(i)
			fm := computeCloneMeta(sf.Type, seen)
			if !sf.IsExported() {
				if fm.hasRef || fm.jsonFallback {
					return cloneMeta{hasRef: true, jsonFallback: true}
				}
				continue
			}
			if fm.hasRef {
				out.hasRef = true
			}
			if fm.jsonFallback {
				out.jsonFallback = true
			}
		}
		return out
	default:
		return cloneMeta{hasRef: true, jsonFallback: true}
	}
}

func deepCloneValue(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	t := v.Type()
	meta := cloneMetaOf(t)
	if !meta.hasRef {
		return v
	}
	if meta.jsonFallback {
		return cloneValueViaJSON(v)
	}
	switch t.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		cp := reflect.New(t.Elem())
		cp.Elem().Set(deepCloneValue(v.Elem()))
		return cp
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		n := v.Len()
		cp := reflect.MakeSlice(t, n, n)
		if !cloneMetaOf(t.Elem()).hasRef {
			reflect.Copy(cp, v)
			return cp
		}
		for i := range n {
			cp.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return cp
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		cp := reflect.MakeMapWithSize(t, v.Len())
		elemHasRef := cloneMetaOf(t.Elem()).hasRef
		iter := v.MapRange()
		for iter.Next() {
			val := iter.Value()
			if elemHasRef {
				val = deepCloneValue(val)
			}
			cp.SetMapIndex(iter.Key(), val)
		}
		return cp
	case reflect.Array:
		cp := reflect.New(t).Elem()
		for i := range v.Len() {
			cp.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return cp
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		return deepCloneValue(v.Elem())
	case reflect.Struct:
		cp := reflect.New(t).Elem()
		cp.Set(v)
		for i := range t.NumField() {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			if cloneMetaOf(sf.Type).hasRef {
				cp.Field(i).Set(deepCloneValue(v.Field(i)))
			}
		}
		return cp
	default:
		return cloneValueViaJSON(v)
	}
}

func cloneValueViaJSON(v reflect.Value) reflect.Value {
	raw, err := json.Marshal(v.Interface())
	if err != nil {
		return v
	}
	cp := reflect.New(v.Type())
	if err := json.Unmarshal(raw, cp.Interface()); err != nil {
		return v
	}
	return cp.Elem()
}

// CloneState returns a deep structural copy of in without JSON marshaling or unmarshaling.
func CloneState[S any](in S) S {
	return deepCloneValue(reflect.ValueOf(in)).Interface().(S)
}

// CloneConversation returns a zero S populated only with deep copies of conv's entries
// in per-conversation maps. Non-nil empty maps in src remain non-nil in the result so
// mutations can assign to conv without panicking.
func CloneConversation[S any](src *S, conv string) S {
	return CloneScoped(src, conv, false)
}

// CloneHead returns a zero S populated only with deep copies of src's cross-conversation
// head fields.
func CloneHead[S any](src *S) S {
	var out S
	CopyHead(&out, src)
	return out
}

// CloneScoped returns a zero S populated only with conv's per-conversation entries and,
// when includeHead is true, deep copies of src's cross-conversation head fields.
func CloneScoped[S any](src *S, conv string, includeHead bool) S {
	return cloneScoped(src, conv, includeHead, nil)
}

func cloneScoped[S any](src *S, conv string, includeHead bool, excludeHead []string) S {
	var out S
	srcVal := reflect.ValueOf(src).Elem()
	dstVal := reflect.ValueOf(&out).Elem()
	layout := layoutOf(srcVal.Type())
	for _, f := range layout.convFields {
		sm := srcVal.Field(f.index)
		if sm.IsNil() {
			continue
		}
		key := reflect.ValueOf(conv).Convert(f.fieldType.Key())
		entry := sm.MapIndex(key)
		if entry.IsValid() {
			dm := reflect.MakeMapWithSize(f.fieldType, 1)
			dm.SetMapIndex(key, deepCloneValue(entry))
			dstVal.Field(f.index).Set(dm)
		} else {
			dstVal.Field(f.index).Set(reflect.MakeMap(f.fieldType))
		}
	}
	if includeHead {
		for _, f := range layout.headFields {
			if len(excludeHead) > 0 && slices.Contains(excludeHead, f.jsonName) {
				continue
			}
			dstVal.Field(f.index).Set(deepCloneValue(srcVal.Field(f.index)))
		}
	}
	return out
}

// CopyConversation copies only conv's per-conversation entries from src into dst using
// structural deep cloning, deleting conv from dst maps where it is absent in src.
func CopyConversation(dst, src any, conv string) {
	srcVal := reflect.ValueOf(src).Elem()
	dstVal := reflect.ValueOf(dst).Elem()
	layout := layoutOf(dstVal.Type())
	for _, f := range layout.convFields {
		sm := srcVal.Field(f.index)
		dm := dstVal.Field(f.index)
		key := reflect.ValueOf(conv).Convert(f.fieldType.Key())
		entry := sm.MapIndex(key)
		if !entry.IsValid() {
			if !dm.IsNil() {
				dm.SetMapIndex(key, reflect.Value{})
			}
			continue
		}
		if dm.IsNil() {
			dm.Set(reflect.MakeMap(f.fieldType))
		}
		dm.SetMapIndex(key, deepCloneValue(entry))
	}
}

// CopyHead copies only the cross-conversation head fields from src into dst using
// structural deep cloning.
func CopyHead(dst, src any) {
	copyHeadExcluding(dst, src, nil)
}

func copyHeadExcluding(dst, src any, excludeHead []string) {
	srcVal := reflect.ValueOf(src).Elem()
	dstVal := reflect.ValueOf(dst).Elem()
	layout := layoutOf(dstVal.Type())
	for _, f := range layout.headFields {
		if len(excludeHead) > 0 && slices.Contains(excludeHead, f.jsonName) {
			continue
		}
		dstVal.Field(f.index).Set(deepCloneValue(srcVal.Field(f.index)))
	}
}

// CopyScoped copies conv's per-conversation entries and, when includeHead is true,
// the cross-conversation head fields from src into dst.
func CopyScoped(dst, src any, conv string, includeHead bool) {
	copyScopedExcluding(dst, src, conv, includeHead, nil)
}

func copyScopedExcluding(dst, src any, conv string, includeHead bool, excludeHead []string) {
	CopyConversation(dst, src, conv)
	if includeHead {
		copyHeadExcluding(dst, src, excludeHead)
	}
}

// EqualHead reports whether the cross-conversation head fields of a and b have
// identical canonical JSON representations, without reading any conversation maps.
func EqualHead(a, b any) bool {
	ha, errA := headSection(a)
	hb, errB := headSection(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ha, hb)
}

// StatesEqual reports whether a and b have identical canonical JSON representations,
// short-circuiting on top-level map or slice length differences without marshaling.
func StatesEqual(a, b any) bool {
	va := reflect.ValueOf(a)
	vb := reflect.ValueOf(b)
	if va.Kind() == reflect.Pointer {
		va = va.Elem()
	}
	if vb.Kind() == reflect.Pointer {
		vb = vb.Elem()
	}
	if va.Type() != vb.Type() {
		return false
	}
	layout := layoutOf(va.Type())
	for _, f := range layout.allFields {
		fa, fb := va.Field(f.index), vb.Field(f.index)
		switch fa.Kind() {
		case reflect.Map, reflect.Slice:
			if fa.Len() != fb.Len() {
				return false
			}
		}
	}
	for _, f := range layout.allFields {
		fa, fb := va.Field(f.index), vb.Field(f.index)
		if (fa.Kind() == reflect.Map || fa.Kind() == reflect.Slice) && fa.Len() == 0 && fb.Len() == 0 {
			continue
		}
		ra, errA := json.Marshal(fa.Interface())
		rb, errB := json.Marshal(fb.Interface())
		if errA != nil || errB != nil {
			return false
		}
		if !bytes.Equal(canonical(ra), canonical(rb)) {
			return false
		}
	}
	return true
}

// SyncSenderFanout merges one sender's fanout window delta (persisted -> window)
// into (*dst)[sender] without scanning or copying other senders' entries.
func SyncSenderFanout(dst *map[string]map[string]time.Time, persisted map[string]map[string]time.Time, sender string, window map[string]time.Time) {
	if sender == "" {
		return
	}
	var base, cur map[string]time.Time
	if persisted != nil {
		base = persisted[sender]
	}
	if *dst != nil {
		cur = (*dst)[sender]
	}
	merged := reconcile.MergeMapDelta(base, window, cur, func(v time.Time) time.Time { return v }, func(a, b time.Time) bool { return a.Equal(b) })
	if len(merged) == 0 {
		if *dst != nil {
			delete(*dst, sender)
		}
		return
	}
	if *dst == nil {
		*dst = map[string]map[string]time.Time{}
	}
	(*dst)[sender] = merged
}

func sliceItemKey(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(canonical(raw))
}

func sliceKeys[T any](s []T) []string {
	if len(s) == 0 {
		return nil
	}
	keys := make([]string, len(s))
	for i := range s {
		keys[i] = sliceItemKey(s[i])
	}
	return keys
}

// MergeSliceDelta replays element-wise removals and additions from (base -> target)
// onto fresh using canonical JSON identity. When target equals base, fresh is cloned
// verbatim; when fresh equals base, target is cloned verbatim.
func MergeSliceDelta[T any](base, target, fresh []T) []T {
	if len(base) == 0 && len(target) == 0 {
		if len(fresh) == 0 {
			return nil
		}
		return CloneState(fresh)
	}
	baseKeys := sliceKeys(base)
	targetKeys := sliceKeys(target)
	if slices.Equal(baseKeys, targetKeys) {
		if len(fresh) == 0 {
			return nil
		}
		return CloneState(fresh)
	}
	freshKeys := sliceKeys(fresh)
	if slices.Equal(baseKeys, freshKeys) {
		if len(target) == 0 {
			return nil
		}
		return CloneState(target)
	}
	baseCounts := make(map[string]int, len(baseKeys))
	for _, k := range baseKeys {
		baseCounts[k]++
	}
	targetCounts := make(map[string]int, len(targetKeys))
	for _, k := range targetKeys {
		targetCounts[k]++
	}
	freshCounts := make(map[string]int, len(freshKeys))
	for _, k := range freshKeys {
		freshCounts[k]++
	}
	removed := map[string]int{}
	for k, bc := range baseCounts {
		localRemoved := bc - targetCounts[k]
		if localRemoved <= 0 {
			continue
		}
		remoteRemoved := max(0, bc-freshCounts[k])
		if netRemoved := localRemoved - remoteRemoved; netRemoved > 0 {
			removed[k] = netRemoved
		}
	}
	freshAdded := map[string]int{}
	for k, fc := range freshCounts {
		if bc := baseCounts[k]; fc > bc {
			freshAdded[k] = fc - bc
		}
	}
	out := make([]T, 0, len(fresh)+len(target))
	for i, k := range freshKeys {
		if removed[k] > 0 {
			removed[k]--
			continue
		}
		out = append(out, CloneState(fresh[i]))
	}
	seenBase := make(map[string]int, len(baseCounts))
	for i, k := range targetKeys {
		if seenBase[k] < baseCounts[k] {
			seenBase[k]++
			continue
		}
		if freshAdded[k] > 0 {
			freshAdded[k]--
			continue
		}
		out = append(out, CloneState(target[i]))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
