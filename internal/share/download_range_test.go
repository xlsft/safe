package share

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
)

func TestDownloadRangeUnitCase(t *testing.T) {
	s := testService(t)
	addGrant(s, "A", "abcdef")
	jar, _ := cookiejar.New(nil)
	_, u := redeem(s, "A", jar)
	handler := s.Public()
	for _, tc := range []struct {
		header, contentRange, body string
		status                     int
	}{
		{"Bytes=3-", "bytes 3-5/6", "def", 206},
		{"BYTES=-3", "bytes 3-5/6", "def", 206},
		{"bYtEs=2-4", "bytes 2-4/6", "cde", 206},
		{"BYTES=6-", "bytes */6", "", 416},
		{"Items=3-", "bytes */6", "", 416},
		{"byte\u017f=3-", "bytes */6", "", 416},
		{"3-", "bytes */6", "", 416},
	} {
		r := httptest.NewRequest(http.MethodGet, u.String(), nil)
		for _, c := range jar.Cookies(u) {
			r.AddCookie(c)
		}
		r.Header.Set("Range", tc.header)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		got := w.Header().Get("Content-Range")
		if w.Code != tc.status || got != tc.contentRange || w.Body.String() != tc.body {
			t.Errorf("%s: got %d, %q, %q", tc.header, w.Code, got, w.Body.String())
		}
	}
}
