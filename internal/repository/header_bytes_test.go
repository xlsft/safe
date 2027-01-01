package repository

import (
	"bytes"
	"encoding/json"
	"maps"
	"testing"
)

func TestHeaderEncodingCompatibility(t *testing.T) {
	var v Entry
	const legacy = `"Headers":{"disposition":"café"},"Metadata":{"empty":""}`
	must(t, json.Unmarshal([]byte("{"+legacy+"}"), &v))
	b, err := json.Marshal(v)
	must(t, err)
	if !bytes.Contains(b, []byte(legacy)) {
		t.Fatalf("legacy encoding changed: %s", b)
	}
	v.Headers["disposition"] = "caf\xe9"
	v.Metadata["binary"] = "\xff"
	b, err = json.Marshal(v)
	must(t, err)
	var old struct{ Headers, Metadata map[string]string }
	failed(t, json.Unmarshal(b, &old))
	var restored Entry
	must(t, json.Unmarshal(b, &restored))
	if !maps.Equal(v.Headers, restored.Headers) || !maps.Equal(v.Metadata, restored.Metadata) {
		t.Fatalf("restored headers %q metadata %q", restored.Headers, restored.Metadata)
	}
	second, err := json.Marshal(restored)
	must(t, err)
	if !bytes.Equal(b, second) {
		t.Fatal("non-deterministic header encoding")
	}
}

func TestInvalidHeaderEncoding(t *testing.T) {
	for _, raw := range []string{
		`{"Headers":[]}`,
		`{"Headers":[{"Name":"/w==","Value":"YQ=="}]}`,
		`{"Headers":[{"Name":"YQ==","Value":"Cg=="}]}`,
		`{"Headers":[{"Name":"YQ=="}]}`,
		`{"Metadata":[{"Name":"YQ==","Value":""},{"Name":"YQ==","Value":"Yg=="}]}`,
		"{\"Headers\":{\"type\":\"\xff\"}}",
	} {
		failed(t, json.Unmarshal([]byte(raw), new(Entry)))
	}
	for _, key := range []string{"", "bad\x00", "\xff"} {
		_, err := json.Marshal(Entry{Metadata: map[string]string{key: "value"}})
		failed(t, err)
	}
}
