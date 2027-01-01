package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/transport/s3client/s3test"
)

func TestRestoreDestinationReadback(t *testing.T) {
	for _, tc := range []struct {
		name, data, result string
		ok                 bool
	}{
		{"same", "abc", "abc", true},
		{"empty", "", "", true},
		{"different", "abc", "xyz", false},
		{"short", "abc", "ab", false},
		{"long", "abc", "abcdef", false},
		{"missing", "abc", "", false},
		{"interrupted", "abc", "abc", false},
		{"throttled", "abc", "abc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var charged int
			c := stub(func(r *http.Request) *http.Response {
				calls = append(calls, r.Method)
				if r.URL.Path != "/fixture/p/file" {
					t.Fatal(r.URL)
				}
				if r.Method == "PUT" {
					if r.Body != nil {
						_, _ = io.Copy(io.Discard, r.Body)
					}
					return s3test.Response(200, "")
				}
				if tc.name == "missing" {
					return s3test.Response(404, "<Error><Code>NoSuchKey</Code></Error>")
				}
				res := s3test.Response(200, tc.result)
				res.ContentLength = -1
				res.Header.Del("Content-Length")
				if tc.name == "interrupted" {
					res.Body = io.NopCloser(io.MultiReader(res.Body, iotest.ErrReader(io.ErrClosedPipe)))
				}
				return res
			})
			c.Wait = func(_ context.Context, n int) error {
				if len(calls) == 2 {
					charged += n
					if tc.name == "throttled" {
						return io.ErrClosedPipe
					}
				}
				return nil
			}
			err := c.RestoreSnapshot(t.Context(), "src/", func(add func(repo.Entry, io.Reader) error) error {
				entry := repo.Entry{Kind: "object", Path: []byte("src/file"), Size: int64(len(tc.data))}
				return add(entry, strings.NewReader(tc.data))
			})
			if strings.Join(calls, " ") != "PUT GET" || (err == nil) != tc.ok {
				t.Fatalf("calls=%v err=%v", calls, err)
			}
			if (tc.name == "interrupted" || tc.name == "throttled") && !errors.Is(err, io.ErrClosedPipe) {
				t.Fatal(err)
			}
			if charged != min(len(tc.result), len(tc.data)+1) {
				t.Fatal("unexpected readback length", charged)
			}
		})
	}
}

func TestRestoreVerifiesMultipartTail(t *testing.T) {
	const size = 8<<20 + 3
	data := make([]byte, size)
	copy(data[size-3:], "abc")
	gets := 0
	c := stub(func(r *http.Request) *http.Response {
		switch {
		case r.URL.Query().Has("uploads"):
			return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>")
		case r.Method == "PUT":
			res := s3test.Response(200, "")
			res.Header.Set("ETag", "part")
			return res
		case r.Method == "POST":
			return s3test.Response(200, "<CompleteMultipartUploadResult><ETag>end</ETag></CompleteMultipartUploadResult>")
		case r.Method == "GET":
			gets++
			res := s3test.Response(200, "")
			res.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data[:size-1]), strings.NewReader("!")))
			res.ContentLength = size
			res.Header.Del("Content-Length")
			return res
		default:
			t.Fatal("unexpected request after completion", r.Method)
			return nil
		}
	})
	entry := repo.Entry{Kind: "object", Path: []byte("file"), Size: size}
	if err := c.Restore(t.Context(), entry, bytes.NewReader(data), ""); err == nil || gets != 1 {
		t.Fatalf("gets=%d err=%v", gets, err)
	}
}

func TestRestoreReadbackOnlyAfterSuccessfulWrite(t *testing.T) {
	calls := 0
	c := stub(func(r *http.Request) *http.Response {
		calls++
		if r.Method != "PUT" {
			t.Fatal(r.Method)
		}
		return s3test.Response(412, "")
	})
	entry := repo.Entry{Kind: "object", Path: []byte("file"), Size: 3}
	if err := c.Restore(t.Context(), entry, strings.NewReader("a"), ""); !errors.Is(err, repo.ErrCorrupt) || calls != 0 {
		t.Fatal(calls, err)
	}
	if err := c.Restore(t.Context(), entry, strings.NewReader("abc"), ""); err == nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestRestoreLargePartDigest(t *testing.T) {
	digest := sha256.New()
	digest.Write([]byte("first"))
	part := &hashedPart{source: strings.NewReader("second"), digest: digest}
	// An interrupted transfer, a retry and a final full replay.
	for _, n := range []int64{3, 6, 6} {
		if _, err := part.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if _, err := io.CopyN(io.Discard, part, n); err != nil || part.complete(6) != (n == 6) {
			t.Fatal(n, err)
		}
	}
	want := sha256.Sum256([]byte("firstsecond"))
	if !bytes.Equal(digest.Sum(nil), want[:]) {
		t.Fatal("replay changed object digest")
	}
}

func TestRestoreRejectsShortLargePart(t *testing.T) {
	aborts := 0
	c := stub(func(r *http.Request) *http.Response {
		switch {
		case r.URL.Query().Has("uploads"):
			return s3test.Response(200, "<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>")
		case r.Method == "PUT" && r.URL.Query().Get("partNumber") == "1":
			_, _ = io.Copy(io.Discard, r.Body)
			res := s3test.Response(200, "")
			res.Header.Set("ETag", "short")
			return res
		case r.Method == "DELETE":
			aborts++
			return s3test.Response(204, "")
		default:
			t.Fatal("continued after short read", r.Method, r.URL)
			return nil
		}
	})
	entry := repo.Entry{Kind: "object", Path: []byte("file"), Size: 10000 * (5 << 30)}
	if err := c.Restore(t.Context(), entry, strings.NewReader("abc"), ""); !errors.Is(err, io.ErrUnexpectedEOF) || aborts != 1 {
		t.Fatal(err, aborts)
	}
}
