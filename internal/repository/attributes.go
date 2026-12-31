package repository

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"unicode/utf8"
)

// Attributes keeps Unix names as byte strings. The same encoding is used
// for manifest pages, SSH transfers and network streams.
type Attributes map[string][]byte

type rawAttribute struct {
	Name, Value []byte
}

func (a Attributes) MarshalJSON() ([]byte, error) {
	for name := range a {
		if utf8.ValidString(name) {
			continue
		}
		// JSON object keys cannot round-trip arbitrary bytes. A sorted
		// array is deterministic and causes old map-only readers to fail
		// before they can silently discard or merge attribute names.
		pairs := make([]rawAttribute, 0, len(a))
		for _, key := range slices.Sorted(maps.Keys(a)) {
			value := a[key]
			if value == nil {
				value = []byte{} // Distinguish an empty value from a missing field.
			}
			pairs = append(pairs, rawAttribute{[]byte(key), value})
		}
		return json.Marshal(pairs)
	}
	return json.Marshal(map[string][]byte(a))
}

func (a *Attributes) UnmarshalJSON(data []byte) error {
	if !bytes.HasPrefix(data, []byte("[")) {
		if !utf8.Valid(data) {
			return ErrCorrupt
		}
		return json.Unmarshal(data, (*map[string][]byte)(a))
	}
	var pairs []rawAttribute
	if err := json.Unmarshal(data, &pairs); err != nil || len(pairs) == 0 {
		return ErrCorrupt
	}
	out := make(Attributes, len(pairs))
	for _, pair := range pairs {
		if len(pair.Name) == 0 || bytes.IndexByte(pair.Name, 0) >= 0 || pair.Value == nil {
			return ErrCorrupt
		}
		key := string(pair.Name)
		if _, duplicate := out[key]; duplicate {
			return ErrCorrupt
		}
		out[key] = pair.Value
	}
	*a = out
	return nil
}
