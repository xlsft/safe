package share

import (
	"context"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fake struct{ closed bool }

func (f *fake) Close() { f.closed = true }
func (f *fake) WriteRange(_ context.Context, w io.Writer, start, n int64) error {
	_, e := io.WriteString(w, "abcdef"[start:start+n])
	return e
}
func TestClaimOnce(t *testing.T) {
	c, e := config.Load("../../examples/fleet/safe.yaml")
	if e != nil {
		t.Fatal(e)
	}
	a, e := engine.Open(t.Context(), c, engine.Options{AllowHooks: true})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	s := New(a)
	f := new(fake)
	g := &grant{data: f, token: digest("token"), code: digest("abc"), info: Info{Source: "gitlab", ID: "one", Size: 6, Expires: time.Now().Add(time.Hour)}}
	s.grants[g.info.ID] = g
	h := s.Public()
	post := func(code string) *httptest.ResponseRecorder {
		v := url.Values{"token": {"token"}, "code": {code}}
		r := httptest.NewRequest("POST", "/claim", strings.NewReader(v.Encode()))
		r.Header.Set("Origin", c.Share.URL)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if post("bad").Code != 403 {
		t.Fatal("wrong secret")
	}
	w := post("abc")
	if w.Code != 303 || post("abc").Code != 403 {
		t.Fatal("replay")
	}
	location := w.Header().Get("Location")
	ck := w.Result().Cookies()[0]
	if !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
		t.Fatal("cookie")
	}
	get := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", location, nil)
		r.AddCookie(ck)
		r.Header.Set("Range", "bytes=1-3")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	v := get()
	if v.Code != 206 || v.Body.String() != "bcd" {
		t.Fatal(v.Code)
	}
	s.sweep(true)
	if get().Code != 403 || !f.closed {
		t.Fatal("revoked")
	}
}
