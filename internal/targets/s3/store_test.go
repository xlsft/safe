package s3

import (
	"bytes"
	"context"
	"errors"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func stub(f func(*http.Request) *http.Response) *Store { return &Store{s3test.New(f)} }
func TestRepositoryBoundaries(t *testing.T) {
	ctx := t.Context()
	called := 0
	c := stub(func(r *http.Request) *http.Response {
		called++
		if !strings.HasPrefix(r.URL.Path, "/fixture/p/") {
			t.Fatal("wrong prefix")
		}
		switch r.Method {
		case "GET":
			if strings.HasSuffix(r.URL.Path, "absent") {
				return s3test.Response(404, "<Error><Code>NoSuchKey</Code></Error>")
			}
			return s3test.Response(200, "abc")
		case "PUT":
			if r.Header.Get("If-None-Match") != "*" {
				t.Fatal("missing condition")
			}
			return s3test.Response(412, "<Error><Code>PreconditionFailed</Code></Error>")
		case "DELETE":
			return s3test.Response(204, "")
		default:
			return s3test.Response(200, "")
		}
	})
	if c.Delete(ctx, "unrelated") == nil || called != 0 {
		t.Fatal("unsafe delete")
	}
	if e := c.Delete(ctx, "v1/test"); e != nil {
		t.Fatal(e)
	}
	if e := c.Head(ctx, "test"); e != nil {
		t.Fatal(e)
	}
	if _, e := c.Get(ctx, "absent", 20); !errors.Is(e, repo.ErrMissing) {
		t.Fatal(e)
	}
	if _, e := c.Get(ctx, "obj", 2); !errors.Is(e, repo.ErrCorrupt) {
		t.Fatal(e)
	}
	b, e := c.Get(ctx, "obj", 3)
	if e != nil || string(b) != "abc" {
		t.Fatal(e)
	}
	if e := c.Create(ctx, "exists", b); !errors.Is(e, repo.ErrExists) {
		t.Fatal(e)
	}
	stop := func(context.Context, int) error { return io.ErrClosedPipe }
	c.Wait = stop
	if _, e := c.Get(ctx, "obj", 3); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatal(e)
	}
	if e := c.Create(ctx, "ignored", b); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatal(e)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, r := range []transport.Throttled{{Ctx: ctx, R: bytes.NewReader(b), Wait: stop}, {Ctx: canceled, R: bytes.NewReader(b)}} {
		if _, e := r.Read(b); e == nil {
			t.Fatal("ignored throttle")
		}
	}
}
func TestRestoreMultipart(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"create", "part", "complete", "short", "success", "single"} {
		t.Run(mode, func(t *testing.T) {
			expires := "Fri, 01 Jun 2040 00:00:00 GMT"
			if mode == "single" {
				expires = "0"
			}
			n := (8 << 20) + 1
			if mode == "single" {
				n = 3
			}
			aborted := false
			completed := false
			c := stub(func(r *http.Request) *http.Response {
				if r.Method == "GET" {
					if !completed {
						t.Fatal("verification before completion")
					}
					return s3test.Response(200, strings.Repeat("\x00", n))
				}
				q := r.URL.Query()
				if q.Has("uploads") || mode == "single" {
					if r.Header.Get("Expires") != expires || r.Header.Get("X-Amz-Website-Redirect-Location") != "/new-page" {
						t.Fatal(r.Header)
					}
				}
				switch {
				case q.Has("uploads"):
					if mode == "create" {
						return s3test.Response(403, "")
					}
					return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>upload</UploadId></InitiateMultipartUploadResult>")
				case r.Method == "DELETE":
					aborted = true
					return s3test.Response(204, "")
				case r.Method == "PUT" && q.Has("partNumber"):
					if mode == "part" {
						return s3test.Response(403, "")
					}
					v := s3test.Response(200, "")
					v.Header.Set("ETag", "part")
					return v
				default:
					if r.Header.Get("If-None-Match") != "*" {
						t.Fatal("overwriting destination")
					}
					if mode == "complete" {
						return s3test.Response(412, "")
					}
					completed = true
					return s3test.Response(200, "<CompleteMultipartUploadResult><ETag>final</ETag></CompleteMultipartUploadResult>")
				}
			})
			entry := repo.Entry{Kind: "object", Path: []byte("prefix/key"), Size: int64(n), Headers: map[string]string{"type": "text/plain", "expires": expires, "redirect": "/new-page"}}
			if mode == "short" {
				n = 2
			}
			e := c.Restore(ctx, entry, bytes.NewReader(make([]byte, n)), "prefix/")
			want := mode == "success" || mode == "single"
			if (e == nil) != want || completed != want || aborted != (!want && mode != "create") {
				t.Fatalf("complete %v abort %v error %v", completed, aborted, e)
			}
		})
	}
	c := stub(func(*http.Request) *http.Response { t.Fatal("unexpected network"); return nil })
	for _, v := range []repo.Entry{
		{},
		{Kind: "object", Path: []byte("small"), Size: 1},
		{Kind: "object", Path: []byte("huge"), Size: 10_000*(5<<30) + 1},
	} {
		if e := c.Restore(ctx, v, iotest.ErrReader(io.ErrClosedPipe), ""); e == nil {
			t.Fatal("invalid restore")
		}
	}
}
