package share

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type archiveStream struct {
	payload string
	closed  chan struct{}
	unlock  func()
}

func (a *archiveStream) Close() {
	if a.unlock != nil {
		a.unlock()
	}
	close(a.closed)
}
func (a *archiveStream) WriteRange(ctx context.Context, w io.Writer, start, n int64) error {
	for i := start; i < start+n; i += 32768 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.WriteString(w, a.payload[i:min(i+32768, start+n)]); err != nil {
			return err
		}
	}
	return nil
}
func addGrant(s *Service, id, payload string) *archiveStream {
	st := &archiveStream{payload, make(chan struct{}), nil}
	s.grants[id] = &grant{data: st, token: digest(id), code: digest("secret" + id), info: Info{ID: id, Size: int64(len(payload)), Source: "gitlab", Expires: time.Now().Add(time.Hour)}}
	return st
}
func redeem(s *Service, id string, jar http.CookieJar) (*httptest.ResponseRecorder, *url.URL) {
	v := url.Values{"token": {id}, "code": {"secret" + id}}
	base := s.App.Config().Share.URL
	r := httptest.NewRequest("POST", base+"/claim", strings.NewReader(v.Encode()))
	r.RemoteAddr = "192.0.2.1:31317"
	r.Header.Set("Origin", base)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.Public().ServeHTTP(w, r)
	jar.SetCookies(r.URL, w.Result().Cookies())
	dest, _ := r.URL.Parse(w.Header().Get("Location"))
	return w, dest
}
func TestResumeTwoGrants(t *testing.T) {
	s := testService(t)
	jar, _ := cookiejar.New(nil)
	fetch := func(u *url.URL, rng, validator string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", u.String(), nil)
		for _, ck := range jar.Cookies(u) {
			r.AddCookie(ck)
		}
		r.Header.Set("Range", rng)
		if validator != "" {
			r.Header.Set("If-Range", validator)
		}
		w := httptest.NewRecorder()
		s.Public().ServeHTTP(w, r)
		return w
	}
	makeTAR := func(name, data string) string {
		var buf strings.Builder
		wr := tar.NewWriter(&buf)
		if err := wr.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(wr, data); err != nil {
			t.Fatal(err)
		}
		if err := wr.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	addGrant(s, "A", makeTAR("a.txt", "aaaaaa"))
	second := addGrant(s, "B", makeTAR("b.txt", "bbbbbb"))
	a, u := redeem(s, "A", jar)
	if a.Code != 303 {
		t.Fatal(a.Code)
	}
	prefix := fetch(u, "bytes=0-514", "")
	b, v := redeem(s, "B", jar)
	if b.Code != 303 {
		t.Fatal(b.Code)
	}
	suffix := fetch(u, "bytes=515-", "")
	if prefix.Code != 206 || suffix.Code != 206 {
		t.Fatal(prefix.Code, suffix.Code)
	}

	tr := tar.NewReader(strings.NewReader(prefix.Body.String() + suffix.Body.String()))
	h, e := tr.Next()
	if e != nil {
		t.Fatal(e)
	}
	data, e := io.ReadAll(tr)
	if e != nil {
		t.Fatal(e)
	}
	if h.Name != "a.txt" || string(data) != "aaaaaa" {
		t.Errorf("valid tar %s after resume contains %q", h.Name, data)
	}

	tag := prefix.Header().Get("ETag")
	if u.Path == v.Path || !strings.HasPrefix(tag, `"`) || suffix.Header().Get("ETag") != tag {
		t.Fatal("missing download identity")
	}
	if w := fetch(u, "bytes=515-", tag); w.Code != 206 || w.Body.String() != suffix.Body.String() {
		t.Fatal("matching validator failed")
	}
	for _, stale := range []string{tag, "W/" + tag, "invalid"} {
		w := fetch(v, "bytes=515-", stale)
		if w.Code != 200 || w.Header().Get("Content-Range") != "" || w.Body.String() != second.payload || w.Header().Get("ETag") == tag {
			t.Fatalf("stale If-Range returned %d", w.Code)
		}
	}
}

func TestRejectMismatchedSession(t *testing.T) {
	s := testService(t)
	a, _ := cookiejar.New(nil)
	b, _ := cookiejar.New(nil)
	for _, id := range []string{"A", "B"} {
		addGrant(s, id, "payload")
	}
	_, u := redeem(s, "A", a)
	_, v := redeem(s, "B", b)
	first, other := a.Cookies(u)[0], b.Cookies(v)[0]
	for _, method := range []string{"GET", "HEAD"} {
		for i, cookies := range [][]*http.Cookie{{other}, {{Name: first.Name, Value: other.Value}}, {first, first}} {
			t.Run(fmt.Sprintf("%s/%d", method, i), func(t *testing.T) {
				r := httptest.NewRequest(method, u.String(), nil)
				for _, c := range cookies {
					r.AddCookie(c)
				}
				r.Header.Set("Range", "bytes=1-")
				w := httptest.NewRecorder()
				s.Public().ServeHTTP(w, r)
				if w.Code != 403 || w.Header().Get("ETag") != "" {
					t.Fatal(w.Code)
				}
			})
		}
	}
}
