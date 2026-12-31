package bucket

import (
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
	"io"
	"net/http"
	"testing"
)

func TestListingAndCapture(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"version", "etag", "missing", "no-id", "race", "head", "list", "changed", "excluded", "unread", "sink", "truncated", "prefix", "next"} {
		t.Run(mode, func(t *testing.T) {
			visits := 0
			pages := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				if r.URL.Query().Has("list-type") {
					pages++
					if mode == "list" {
						return s3test.Response(403, "<Error><Code>AccessDenied</Code></Error>")
					}
					if mode == "truncated" {
						return s3test.Response(200, "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>")
					}
					if mode == "next" && pages == 1 {
						return s3test.Response(200, "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken></ListBucketResult>")
					}
					k := "p/a"
					if mode == "prefix" {
						k = "elsewhere"
					}
					return s3test.Response(200, "<ListBucketResult><Contents><Key>"+k+"</Key></Contents></ListBucketResult>")
				}
				if r.Method == "HEAD" {
					if mode == "head" {
						return s3test.Response(404, "")
					}
					v := s3test.Response(200, "abc")
					if mode == "version" {
						v.Header.Set("X-Amz-Version-Id", "v2")
					} else if mode != "no-id" {
						v.Header.Set("ETag", "etag")
					}
					return v
				}
				if mode == "version" {
					if r.URL.Query().Get("versionId") != "v2" {
						t.Fatal("not pinned")
					}
				} else if r.Header.Get("If-Match") != "etag" {
					t.Fatal("missing precondition")
				}
				if mode == "missing" || mode == "race" {
					return s3test.Response(412, "<Error><Code>PreconditionFailed</Code></Error>")
				}
				if mode == "changed" {
					return s3test.Response(200, "xx")
				}
				v := s3test.Response(200, "abc")
				v.Header.Set("Content-Type", "text/plain")
				v.Header.Set("Expires", "Fri, 01 Jun 2040 00:00:00 GMT")
				v.Header.Set("X-Amz-Website-Redirect-Location", "/new-page")
				return v
			})
			if mode == "excluded" {
				c.Config.Exclude = []string{"a"}
			}
			e := Capture(ctx, c, func(ent repo.Entry, r io.Reader) error {
				visits++
				if mode == "sink" {
					return io.ErrClosedPipe
				}
				if mode == "unread" {
					return nil
				}
				b, e := io.ReadAll(r)
				if string(b) != "abc" || string(ent.Path) != "p/a" || ent.Headers["type"] != "text/plain" {
					t.Fatal(ent)
				}
				if ent.Headers["expires"] != "Fri, 01 Jun 2040 00:00:00 GMT" || ent.Headers["redirect"] != "/new-page" {
					t.Fatal(ent.Headers)
				}
				return e
			})
			switch mode {
			case "version", "etag", "next":
				if e != nil || visits != 1 || mode == "next" && pages != 2 {
					t.Fatal(visits, e)
				}
			case "excluded":
				if e != nil || visits != 0 {
					t.Fatal(e)
				}
			default:
				if e == nil {
					t.Fatal("accepted incomplete scan")
				}
			}
		})
	}
}

func TestCaptureRejectsInvalidContinuation(t *testing.T) {
	for name, tokens := range map[string][]string{
		"empty":   {""},
		"stalled": {"a", "a"},
		"cycle":   {"a", "b", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			pages := 0
			c := s3test.New(func(r *http.Request) *http.Response {
				if pages >= len(tokens) {
					t.Fatal("requested another page after invalid token")
				}
				token := tokens[pages]
				pages++
				return s3test.Response(200, "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>"+token+"</NextContinuationToken></ListBucketResult>")
			})
			if e := Capture(t.Context(), c, nil); e == nil || pages != len(tokens) {
				t.Fatalf("pages=%d error=%v", pages, e)
			}
		})
	}
}
