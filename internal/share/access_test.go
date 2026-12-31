package share

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
)

func testService(t *testing.T) *Service {
	t.Helper()
	return testServiceAt(t, t.TempDir())
}

func testServiceAt(t *testing.T, state string) *Service {
	t.Helper()
	c, e := config.Load("../../examples/fleet/safe.yaml")
	if e != nil {
		t.Fatal(e)
	}
	c.Runtime.State = state
	a, e := engine.Open(t.Context(), c, engine.Options{AllowHooks: true})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { a.Close() })
	return New(a)
}
func TestRejectInvalidRequests(t *testing.T) {
	s := testService(t)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{"{", 400}, {`{"Action":"unknown"}`, 404}, {`{"Action":"revoke","ID":"expired"}`, 404},
		{`{"Action":"share","Ref":"web@latest","All":true}`, 400},
		{`{"Action":"share","Ref":"gitlab@latest","All":true,"TTL":"2h"}`, 400},
		{`{"Action":"share","Ref":"gitlab@latest","Path":"../db"}`, 400},
	} {
		w := httptest.NewRecorder()
		s.admin(w, httptest.NewRequest("POST", "/", strings.NewReader(tc.body)))
		if w.Code != tc.status {
			t.Fatalf("%s: %d", tc.body, w.Code)
		}
	}
	for i, path := range []string{"/claim", "/file/test", "/claim"} {
		r := httptest.NewRequest("POST", path, strings.NewReader("token=%"))
		if path == "/file/test" {
			r.Method = "GET"
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if i == 2 {
			r.Header.Set("Origin", s.App.Config().Share.URL)
		}
		w := httptest.NewRecorder()
		s.Public().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	for _, v := range []string{"items=0-1", "bytes=2-1", "bytes=3-", "bytes=0-1,2-3"} {
		if _, _, e := parseRange(v, 3); e == nil {
			t.Fatal(v)
		}
	}
}

type interrupted struct {
	fake
	revoke func()
}

func (f *interrupted) WriteRange(ctx context.Context, _ io.Writer, _, _ int64) error {
	f.revoke()
	return ctx.Err()
}
func TestRevokeDuringStream(t *testing.T) {
	s := testService(t)
	f := new(interrupted)
	g := &grant{data: f, session: digest("valid"), info: Info{Claimed: true, Source: "gitlab", ID: "test", Expires: time.Now().Add(time.Hour), Size: 6}}
	s.grants["test"] = g
	fetch := func(header string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/file/test", nil)
		r.AddCookie(&http.Cookie{Name: cookiePrefix + "test", Value: "valid"})
		r.Header.Set("Range", header)
		w := httptest.NewRecorder()
		s.Public().ServeHTTP(w, r)
		return w
	}
	if w := fetch("bytes=9-"); w.Code != 416 || w.Header().Get("Content-Range") != "bytes */6" {
		t.Fatal(w.Code)
	}
	f.revoke = func() {
		if fetch("").Code != 403 {
			t.Error("parallel stream allowed")
		}
		s.sweep(true)
		if f.closed {
			t.Error("lock released before stream ended")
		}
	}
	defer func() {
		if recover() != http.ErrAbortHandler || !f.closed || len(s.grants) != 0 {
			t.Error("revocation did not abort and unpin")
		}
	}()
	fetch("")
}

func TestSocketConflicts(t *testing.T) {
	d, e := os.MkdirTemp("/tmp", "safe-sock-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(d)
	s := testServiceAt(t, d)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, name := range []string{"operator", "gateway"} {
		dir := d + "/" + name
		if e = os.Mkdir(dir, 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(dir+"/safe.sock", nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	if s.Serve(ctx) == nil {
		t.Fatal("replaced regular file")
	}
	var listeners []*net.UnixListener
	for _, name := range []string{"operator", "gateway"} {
		path := d + "/" + name + "/safe.sock"
		if e = os.Remove(path); e != nil {
			t.Fatal(e)
		}
		l, e := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if e != nil {
			t.Fatal(e)
		}
		l.SetUnlinkOnClose(false)
		listeners = append(listeners, l)
	}
	if e = s.Serve(ctx); e == nil || e.Error() != "socket already active" {
		t.Errorf("active socket: %v", e)
	}
	for _, l := range listeners {
		l.Close()
	}
	if e = s.Serve(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestSuffixRanges(t *testing.T) {
	s := testService(t)
	s.grants["test"] = &grant{data: new(fake), session: digest("valid"), info: Info{Claimed: true, Source: "gitlab", ID: "test", Expires: time.Now().Add(time.Hour), Size: 6}}
	handler := s.Public()
	for _, tc := range []struct {
		header, contentRange, body string
		status                     int
	}{
		{"bytes=-2", "bytes 4-5/6", "ef", 206},
		{"bytes=-6", "bytes 0-5/6", "abcdef", 206},
		{"bytes=-12", "bytes 0-5/6", "abcdef", 206},
		{"bytes=-0", "bytes */6", "", 416},
		{"bytes=-", "bytes */6", "", 416},
		{"bytes=--2", "bytes */6", "", 416},
		{"bytes=-+2", "bytes */6", "", 416},
		{"bytes=-1,-2", "bytes */6", "", 416},
		{"items=-2", "bytes */6", "", 416},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			r := httptest.NewRequest(method, "/file/test", nil)
			r.AddCookie(&http.Cookie{Name: cookiePrefix + "test", Value: "valid"})
			r.Header.Set("Range", tc.header)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			body := tc.body
			if method == "HEAD" {
				body = ""
			}
			if w.Code != tc.status || w.Header().Get("Content-Range") != tc.contentRange || w.Body.String() != body {
				t.Errorf("%s %s: got %d, %q, %q", method, tc.header, w.Code, w.Header().Get("Content-Range"), w.Body.String())
			}
		}
	}
}
