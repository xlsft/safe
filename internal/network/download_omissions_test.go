package network

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xlsft/safe/internal/engine"
)

func TestDownloadOmissionsHeader(t *testing.T) {
	c := &Client{Profile: Profile{URL: "http://local"}}
	var header string
	c.http = &http.Client{Transport: fixture(func(*http.Request) (*http.Response, error) {
		h := http.Header{"Content-Type": {"application/x-tar"}}
		if header != "" {
			h.Set("X-Safe-Omitted", header)
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("tar")), ContentLength: 3}, nil
	})}
	var dst bytes.Buffer
	// Legacy parents do not provide omission counts.
	out, err := c.Do(t.Context(), Request{Action: "read"}, &dst)
	must(t, err)
	if dst.String() != "tar" || out.Omitted != nil {
		t.Fatal("legacy download changed")
	}
	dst.Reset()
	want := engine.Omissions{Hardlinks: 2, Symlinks: 1, Special: 3}
	header = encode(want)
	out, err = c.Do(t.Context(), Request{Action: "read"}, &dst)
	must(t, err)
	if dst.String() != "tar" || out.Omitted == nil || *out.Omitted != want {
		t.Fatalf("lost download counts: %+v", out.Omitted)
	}
	dst.Reset()
	for _, header = range []string{"!", encode(engine.Omissions{Hardlinks: -1})} {
		_, err = c.Do(t.Context(), Request{Action: "read"}, &dst)
		if err == nil || dst.Len() != 0 {
			t.Fatal("accepted malformed omissions")
		}
	}
}
