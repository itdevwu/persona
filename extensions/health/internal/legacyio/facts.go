package legacyio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
)

// JSONEqual compares two JSON values semantically: object field order and
// insignificant whitespace do not matter, while numbers keep their literal
// value through json.Number.
func JSONEqual(a, b []byte) bool {
	decode := func(raw []byte) (any, bool) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		return value, true
	}
	left, lok := decode(a)
	right, rok := decode(b)
	if !lok || !rok {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(left, right)
}

// Fact is one independently decoded target business fact. The Manager's
// reconciliation path can decode committed RecordStore rows into these and
// compare them with the frozen source using the same canonical form.
type Fact struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	SourceSeq  int64           `json:"source_seq,omitempty"`
	Value      json.RawMessage `json:"value"`
}

// Facts is the canonical sorted fact set.
type Facts []Fact

// NormalizeFacts accepts raw stored values keyed by collection and key,
// validates JSON and returns a stable ordering. It intentionally does not
// trust the migration's own digest.
func NormalizeFacts(input map[string]map[string][]byte) (Facts, error) {
	facts := make(Facts, 0)
	for collection, rows := range input {
		if !Collections[collection] {
			return nil, fmt.Errorf("unknown collection %q", collection)
		}
		for key, value := range rows {
			if len(value) == 0 {
				return nil, fmt.Errorf("%s/%s: empty value", collection, key)
			}
			if json.Valid(value) {
				var canonical any
				decoder := json.NewDecoder(bytes.NewReader(value))
				decoder.UseNumber()
				if err := decoder.Decode(&canonical); err != nil {
					return nil, fmt.Errorf("%s/%s: %w", collection, key, err)
				}
				compacted, err := json.Marshal(canonical)
				if err != nil {
					return nil, err
				}
				value = compacted
			}
			facts = append(facts, Fact{Collection: collection, Key: key, Value: append([]byte(nil), value...)})
		}
	}
	sort.Slice(facts, func(i, j int) bool {
		if facts[i].Collection != facts[j].Collection {
			return facts[i].Collection < facts[j].Collection
		}
		return facts[i].Key < facts[j].Key
	})
	return facts, nil
}

// FromOps returns canonical facts directly from the converter output. It is
// the test/forward form; the Manager should prefer NormalizeFacts on rows read
// back from the target.
func FromOps(ops []Op) Facts {
	facts := make(Facts, 0, len(ops))
	for _, op := range ops {
		facts = append(facts, Fact{Collection: op.Collection, Key: op.Key, SourceSeq: op.SourceSeq, Value: append([]byte(nil), op.Value...)})
	}
	sort.Slice(facts, func(i, j int) bool {
		if facts[i].Collection != facts[j].Collection {
			return facts[i].Collection < facts[j].Collection
		}
		return facts[i].Key < facts[j].Key
	})
	return facts
}
