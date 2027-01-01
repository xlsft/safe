package repository

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// HeaderValues preserves S3 field bytes across manifests, transfers and
// exports. Only non-UTF-8 values need the binary array used by Attributes.
// Older map-only readers reject those entries instead of rewriting bytes.
type HeaderValues map[string]string

func validHeader(name, value string) bool {
	return name != "" && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "\x00\r\n") && !strings.ContainsAny(value, "\x00\r\n")
}

func (h HeaderValues) MarshalJSON() ([]byte, error) {
	binary := false
	for name, value := range h {
		if !validHeader(name, value) {
			return nil, errors.New("invalid S3 header name or value")
		}
		if !utf8.ValidString(value) {
			binary = true
		}
	}
	if !binary {
		return json.Marshal(map[string]string(h))
	}
	pairs := make([]rawAttribute, 0, len(h))
	for _, name := range slices.Sorted(maps.Keys(h)) {
		pairs = append(pairs, rawAttribute{[]byte(name), []byte(h[name])})
	}
	return json.Marshal(pairs)
}

func (h *HeaderValues) UnmarshalJSON(data []byte) error {
	if !bytes.HasPrefix(data, []byte("[")) {
		if !utf8.Valid(data) {
			return ErrCorrupt
		}
		return json.Unmarshal(data, (*map[string]string)(h))
	}
	var values Attributes
	if err := values.UnmarshalJSON(data); err != nil {
		return err
	}
	out := make(HeaderValues, len(values))
	for name, value := range values {
		if !validHeader(name, string(value)) {
			return ErrCorrupt
		}
		out[name] = string(value)
	}
	*h = out
	return nil
}
