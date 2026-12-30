package bucket

import (
	"bytes"
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

type httpFunc func(*http.Request) *http.Response

func (f httpFunc) Do(r *http.Request) (*http.Response, error) {
	res := f(r)
	res.Request = r
	return res, nil
}
func response(status int, b string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Length": {strconv.Itoa(len(b))}}, ContentLength: int64(len(b)), Body: io.NopCloser(strings.NewReader(b))}
}
func mock(f httpFunc) *Client {
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, HTTPClient: f, RetryMaxAttempts: 1}
	return &Client{Config: config.S3{Bucket: "fixture", Prefix: "p/"}, API: s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })}
}
func TestS3Configuration(t *testing.T) {
	for _, k := range []string{"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(k, "")
	}
	f := t.TempDir() + "/config"
	t.Setenv("AWS_CONFIG_FILE", f)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", f+".none")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	cfg := config.S3{Profile: "safe", Credentials: config.Secret{Key: "source"}}
	raw := []byte(`{"access_key_id":"example","secret_access_key":"testing","session_token":"temporary"}`)
	var err error
	resolve := func(config.Secret) ([]byte, error) { return raw, err }
	open := func() (*Client, error) { return New(WithRetries(t.Context(), 0), cfg, resolve) }
	bad := func() {
		t.Helper()
		if _, e := open(); e == nil {
			t.Error("accepted invalid profile")
		}
	}
	bad()
	if e := os.WriteFile(f, []byte("[profile safe]\noutput=json\n"), 0600); e != nil {
		t.Fatal(e)
	}
	bad()
	if e := os.WriteFile(f, []byte("[profile safe]\nregion=us-east-1\n"), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := open()
	if e != nil {
		t.Fatal(e)
	}
	v, e := c.API.Options().Credentials.Retrieve(t.Context())
	if e != nil || v.SessionToken != "temporary" {
		t.Fatal("credential resolution")
	}
	raw = []byte("{}")
	bad()
	err = io.ErrUnexpectedEOF
	bad()
}
func TestRepositoryBoundaries(t *testing.T) {
	ctx := t.Context()
	called := 0
	c := mock(func(r *http.Request) *http.Response {
		called++
		if !strings.HasPrefix(r.URL.Path, "/fixture/p/") {
			t.Fatal("wrong prefix")
		}
		switch r.Method {
		case "GET":
			if strings.HasSuffix(r.URL.Path, "absent") {
				return response(404, "<Error><Code>NoSuchKey</Code></Error>")
			}
			return response(200, "abc")
		case "PUT":
			if r.Header.Get("If-None-Match") != "*" {
				t.Fatal("missing condition")
			}
			return response(412, "<Error><Code>PreconditionFailed</Code></Error>")
		case "DELETE":
			return response(204, "")
		default:
			return response(200, "")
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
	for _, r := range []Throttled{{ctx, bytes.NewReader(b), stop}, {canceled, bytes.NewReader(b), nil}} {
		if _, e := r.Read(b); e == nil {
			t.Fatal("ignored throttle")
		}
	}
}
func TestListingAndCapture(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"version", "etag", "missing", "no-id", "race", "head", "list", "changed", "excluded", "unread", "sink", "truncated", "prefix", "next"} {
		t.Run(mode, func(t *testing.T) {
			visits := 0
			pages := 0
			c := mock(func(r *http.Request) *http.Response {
				if r.URL.Query().Has("list-type") {
					pages++
					if mode == "list" {
						return response(403, "<Error><Code>AccessDenied</Code></Error>")
					}
					if mode == "truncated" {
						return response(200, "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>")
					}
					if mode == "next" && pages == 1 {
						return response(200, "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken></ListBucketResult>")
					}
					k := "p/a"
					if mode == "prefix" {
						k = "elsewhere"
					}
					return response(200, "<ListBucketResult><Contents><Key>"+k+"</Key></Contents></ListBucketResult>")
				}
				if r.Method == "HEAD" {
					if mode == "head" {
						return response(404, "")
					}
					v := response(200, "abc")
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
					return response(412, "<Error><Code>PreconditionFailed</Code></Error>")
				}
				if mode == "changed" {
					return response(200, "xx")
				}
				v := response(200, "abc")
				v.Header.Set("Content-Type", "text/plain")
				return v
			})
			if mode == "excluded" {
				c.Config.Exclude = []string{"a"}
			}
			e := c.Capture(ctx, func(ent repo.Entry, r io.Reader) error {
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
func TestRestoreMultipart(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"create", "part", "complete", "short", "success", "single"} {
		t.Run(mode, func(t *testing.T) {
			aborted := false
			completed := false
			c := mock(func(r *http.Request) *http.Response {
				q := r.URL.Query()
				switch {
				case q.Has("uploads"):
					if mode == "create" {
						return response(403, "")
					}
					return response(200, "<InitiateMultipartUploadResult><UploadId>upload</UploadId></InitiateMultipartUploadResult>")
				case r.Method == "DELETE":
					aborted = true
					return response(204, "")
				case r.Method == "PUT" && q.Has("partNumber"):
					if mode == "part" {
						return response(403, "")
					}
					v := response(200, "")
					v.Header.Set("ETag", "part")
					return v
				default:
					if r.Header.Get("If-None-Match") != "*" {
						t.Fatal("overwriting destination")
					}
					if mode == "complete" {
						return response(412, "")
					}
					completed = true
					return response(200, "<CompleteMultipartUploadResult><ETag>final</ETag></CompleteMultipartUploadResult>")
				}
			})
			n := (8 << 20) + 1
			if mode == "single" {
				n = 3
			}
			entry := repo.Entry{Kind: "object", Path: []byte("prefix/key"), Size: int64(n), Headers: map[string]string{"type": "text/plain"}}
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
	c := mock(func(*http.Request) *http.Response { t.Fatal("unexpected network"); return nil })
	for _, v := range []repo.Entry{{}, {Kind: "object", Size: 1}, {Kind: "object", Size: 10001 << 23}} {
		if e := c.Restore(ctx, v, iotest.ErrReader(io.ErrClosedPipe), ""); e == nil {
			t.Fatal("invalid restore")
		}
	}
}
