package relayrows

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
)

// conversationFields are the JSON names of the sections keyed by conversation.
var conversationFields = []string{"queue", "hops", "spawned", "spoke", "handed", "fanout", "setup_notified"}

// canonical is raw with sorted keys, so stored jsonb and a fresh marshal compare.
func canonical(raw []byte) []byte {
	if len(raw) == 0 {
		return []byte(empty)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

type sections = map[string]json.RawMessage

// split takes the per-conversation sections out of doc.
func split(doc []byte) ([]byte, map[string]json.RawMessage, error) {
	var top sections
	if err := json.Unmarshal(doc, &top); err != nil {
		return nil, nil, fmt.Errorf("split relay state: %w", err)
	}
	byConv := map[string]sections{}
	for _, field := range conversationFields {
		var m sections
		if raw, ok := top[field]; ok {
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, nil, fmt.Errorf("split relay %s: %w", field, err)
			}
			delete(top, field)
		}
		for conv, v := range m {
			if byConv[conv] == nil {
				byConv[conv] = sections{}
			}
			byConv[conv][field] = v
		}
	}
	rows := make(map[string]json.RawMessage, len(byConv))
	for conv, s := range byConv {
		raw, err := json.Marshal(s)
		if err != nil {
			return nil, nil, err
		}
		rows[conv] = raw
	}
	head, err := json.Marshal(top)
	return head, rows, err
}

// join puts the rows back into head. A section still in head was written by a
// build that keeps one document, after the row: it wins, and its queue follows
// the row's queue. legacy reports that head held such a section.
func join(head []byte, rows map[string]json.RawMessage) (doc []byte, legacy bool, err error) {
	top := sections{}
	if len(head) > 0 && string(head) != "null" {
		if err := json.Unmarshal(head, &top); err != nil {
			return nil, false, fmt.Errorf("join relay state: %w", err)
		}
	}
	merged := map[string]sections{}
	for _, field := range conversationFields {
		if raw, ok := top[field]; ok {
			var m sections
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, false, fmt.Errorf("join relay %s: %w", field, err)
			}
			merged[field], legacy = m, legacy || len(m) > 0
		}
	}
	for conv, raw := range rows {
		var s sections
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, false, fmt.Errorf("join relay row: %w", err)
		}
		for field, v := range s {
			if !slices.Contains(conversationFields, field) {
				continue
			}
			if merged[field] == nil {
				merged[field] = sections{}
			}
			newer, ok := merged[field][conv]
			switch {
			case !ok:
				merged[field][conv] = v
			case field == "queue":
				if merged[field][conv], err = joinQueue(v, newer); err != nil {
					return nil, false, err
				}
			}
		}
	}
	for field, m := range merged {
		if top[field], err = json.Marshal(m); err != nil {
			return nil, false, err
		}
	}
	doc, err = json.Marshal(top)
	return doc, legacy, err
}

func joinQueue(older, newer json.RawMessage) (json.RawMessage, error) {
	var a, b []json.RawMessage
	if err := json.Unmarshal(older, &a); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(newer, &b); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range b {
		seen[messageKey(m)] = true
	}
	out := slices.DeleteFunc(a, func(m json.RawMessage) bool { return seen[messageKey(m)] })
	return json.Marshal(append(out, b...))
}

func messageKey(raw json.RawMessage) string {
	var m struct {
		OnceID string `json:"once_id"`
	}
	if json.Unmarshal(raw, &m) == nil && m.OnceID != "" {
		return m.OnceID
	}
	return string(canonical(raw))
}

// section is one conversation's row as state holds it.
func section(state any, conv string) (json.RawMessage, error) {
	v := reflect.ValueOf(state).Elem()
	layout := layoutOf(v.Type())
	out := make(map[string]any, len(layout.convFields))
	for _, f := range layout.convFields {
		m := v.Field(f.index)
		if m.IsNil() {
			continue
		}
		if e := m.MapIndex(reflect.ValueOf(conv).Convert(f.fieldType.Key())); e.IsValid() {
			out[f.jsonName] = e.Interface()
		}
	}
	return json.Marshal(out)
}

// headSection encodes only the cross-conversation head fields of state into canonical
// JSON without reading or marshaling any per-conversation maps.
func headSection(state any) (json.RawMessage, error) {
	return headSectionExcluding(state, nil)
}

func headSectionExcluding(state any, exclude []string) (json.RawMessage, error) {
	v := reflect.ValueOf(state).Elem()
	t := v.Type()
	layout := layoutOf(t)
	if len(layout.headFields) == 0 {
		return json.RawMessage(empty), nil
	}
	headOnly := reflect.New(t).Elem()
	stripExcluded := false
	for _, f := range layout.headFields {
		if len(exclude) > 0 && slices.Contains(exclude, f.jsonName) {
			if !f.omitEmpty {
				stripExcluded = true
			}
			continue
		}
		headOnly.Field(f.index).Set(v.Field(f.index))
	}
	raw, err := json.Marshal(headOnly.Interface())
	if err != nil {
		return nil, err
	}
	if !layout.allConvOmitEmpty || stripExcluded {
		var top sections
		if err := json.Unmarshal(raw, &top); err != nil {
			return nil, err
		}
		for _, f := range layout.convFields {
			delete(top, f.jsonName)
		}
		for _, name := range exclude {
			delete(top, name)
		}
		raw, err = json.Marshal(top)
		if err != nil {
			return nil, err
		}
	}
	return canonical(raw), nil
}

// applySection replaces dst's per-conversation entries for conv with those encoded in raw.
func applySection(dst any, conv string, raw json.RawMessage) error {
	s := sections{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
	}
	v := reflect.ValueOf(dst).Elem()
	layout := layoutOf(v.Type())
	for _, f := range layout.convFields {
		to := v.Field(f.index)
		key := reflect.ValueOf(conv).Convert(f.fieldType.Key())
		val, ok := s[f.jsonName]
		if !ok {
			if !to.IsNil() {
				to.SetMapIndex(key, reflect.Value{})
			}
			continue
		}
		clone := reflect.New(f.fieldType.Elem())
		if err := json.Unmarshal(val, clone.Interface()); err != nil {
			return err
		}
		if to.IsNil() {
			to.Set(reflect.MakeMap(f.fieldType))
		}
		to.SetMapIndex(key, clone.Elem())
	}
	return nil
}

// applyHeadSection replaces dst's cross-conversation head fields with those encoded in raw,
// leaving all per-conversation maps in dst untouched.
func applyHeadSection(dst any, raw json.RawMessage) error {
	return applyHeadSectionExcluding(dst, raw, nil)
}

func applyHeadSectionExcluding(dst any, raw json.RawMessage, exclude []string) error {
	v := reflect.ValueOf(dst).Elem()
	t := v.Type()
	layout := layoutOf(t)
	tmp := reflect.New(t)
	if len(raw) > 0 && string(raw) != "null" && string(raw) != empty {
		if err := json.Unmarshal(raw, tmp.Interface()); err != nil {
			return err
		}
	}
	src := tmp.Elem()
	for _, f := range layout.headFields {
		if len(exclude) > 0 && slices.Contains(exclude, f.jsonName) {
			continue
		}
		v.Field(f.index).Set(src.Field(f.index))
	}
	return nil
}

// rawHasNonEmptyKeys reports whether raw JSON object contains any key in keys with a
// non-empty value (not null, {}, [], "", 0, or false).
func rawHasNonEmptyKeys(raw json.RawMessage, keys []string) bool {
	if len(keys) == 0 || len(raw) == 0 || string(raw) == empty || string(raw) == "null" {
		return false
	}
	var top sections
	if err := json.Unmarshal(raw, &top); err != nil {
		return false
	}
	for _, k := range keys {
		val, ok := top[k]
		if !ok {
			continue
		}
		switch string(canonical(val)) {
		case "", "null", "{}", "[]", `""`, "0", "false":
			continue
		default:
			return true
		}
	}
	return false
}

// copyConversation makes dst hold a deep copy of src's entries for conv.
func copyConversation(dst, src any, conv string) error {
	CopyConversation(dst, src, conv)
	return nil
}
