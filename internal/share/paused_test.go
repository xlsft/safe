package share

import (
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/internal/state"
)

func TestPausedDownloadReleasesPin(t *testing.T) {
	for _, mode := range []string{"revoke", "gateway-revoke", "gateway-expire"} {
		t.Run(mode, func(t *testing.T) {
			// Use a short path for Unix sockets on macOS.
			dir, err := os.MkdirTemp("/tmp", "safe-share-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			s := testService(t)
			st := addGrant(s, "A", strings.Repeat("a", 32<<20))
			st.unlock, err = state.Lock(dir, "store-archive", false)
			if err != nil {
				t.Fatal(err)
			}
			defer s.sweep(true)
			jar, _ := cookiejar.New(nil)
			w, u := redeem(s, "A", jar)
			if w.Code != 303 {
				t.Fatal(w.Code)
			}
			if mode == "gateway-expire" {
				s.grants["A"].info.Expires = time.Now().Add(time.Second)
			}
			sock := dir + "/gateway.sock"
			l, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			worker := &http.Server{Handler: s.Public()}
			go worker.Serve(l)
			defer worker.Close()
			client := &http.Client{Transport: Dial(sock)}
			base := "http://safe"
			finished := make(chan struct{})
			if strings.HasPrefix(mode, "gateway-") {
				h := Gateway(sock)
				public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(finished)
					h.ServeHTTP(w, r)
				}))
				defer public.Close()
				client, base = public.Client(), public.URL
			}
			req, err := http.NewRequest("GET", base+u.Path, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range jar.Cookies(u) {
				req.AddCookie(c)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatal(resp.StatusCode)
			}
			if mode != "revoke" && resp.Header.Get(expiryHeader) != "" {
				t.Fatal("leaked internal header")
			}
			// Let socket buffers fill. Do not read or close the body until
			// after checking that the worker released its shared lock.
			time.Sleep(150 * time.Millisecond)
			if unlock, err := state.Lock(dir, "store-archive", true); err == nil {
				unlock()
				t.Fatal("missing pin")
			}
			if mode != "gateway-expire" {
				if _, err := s.Grants("", true, "A"); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-st.closed:
			case <-time.After(2 * time.Second):
				t.Fatal("paused download retained its pin")
			}
			unlock, err := state.Lock(dir, "store-archive", true)
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			if mode == "gateway-expire" {
				select {
				case <-finished:
				case <-time.After(time.Second):
					t.Fatal("gateway remained blocked past expiry")
				}
			}
		})
	}
}
