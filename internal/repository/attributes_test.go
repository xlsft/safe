package repository

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"testing"
)

func TestBinaryAttributeManifest(t *testing.T) {
	want := map[string][]byte{"user.raw\xff": {0xff, 0, 0x80}, "user.raw\ufffd": {1}, "user.raw\xfe": nil}
	r, _ := fresh(t)
	w := r.Begin(t.Context(), "files", "server", "root", Nonce())
	must(t, w.Add(Entry{Kind: "file", Path: []byte("test"), Attrs: want}, nil))
	s, err := w.Finish()
	must(t, err)
	var got map[string][]byte
	must(t, r.Each(t.Context(), s, func(v Entry, _ io.Reader) error { got = v.Attrs; return nil }))
	if !maps.EqualFunc(want, got, bytes.Equal) {
		t.Fatalf("restored attributes %q, want %q", got, want)
	}
}

func TestAttributeEncodingCompatibility(t *testing.T) {
	var v Entry
	must(t, json.Unmarshal([]byte(`{"Attrs":{"user.π":"AP8="}}`), &v))
	raw, err := json.Marshal(v)
	must(t, err)
	if !bytes.Contains(raw, []byte(`"Attrs":{"user.π":"AP8="}`)) {
		t.Fatal("legacy encoding changed")
	}
	v.Attrs["user.\xff"] = []byte{1}
	raw, err = json.Marshal(v)
	must(t, err)
	// Readers predating binary names must reject the entire entry.
	var legacy struct{ Attrs map[string][]byte }
	failed(t, json.Unmarshal(raw, &legacy))
	var copy Entry
	must(t, json.Unmarshal(raw, &copy))
	reencoded, err := json.Marshal(copy)
	must(t, err)
	if !bytes.Equal(raw, reencoded) {
		t.Fatal("unstable attribute encoding")
	}
}

func TestMalformedBinaryAttributes(t *testing.T) {
	for _, attrs := range []string{
		`[{"Name":"/w==","Value":"eA=="},{"Name":"/w==","Value":""}]`,
		`[{"Name":"AA==","Value":""}]`,
		`[{"Name":"","Value":""}]`,
		`[{"Name":"invalid base64","Value":""}]`,
		`[{"Name":"/w=="}]`,
		`[{"Name":"/w==","Value":"bad data"}]`,
		`[]`,
		"{\"a\xff\":\"\"}",
	} {
		if err := json.Unmarshal([]byte(`{"Attrs":`+attrs+`}`), new(Entry)); err == nil {
			t.Errorf("accepted %s", attrs)
		}
	}
}
