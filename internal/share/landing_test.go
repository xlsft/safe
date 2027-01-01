package share

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
)

func TestLandingReferrerPolicy(t *testing.T) {
	s := landingService(t, "https://download.example.org")
	h := s.Public()
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest("GET", "/", nil))
	if page.Code != 200 || page.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("landing page: %d %v", page.Code, page.Header())
	}

	for _, origin := range []string{"", "null", "https://other.example.org"} {
		checkLandingClaim(t, h, origin, http.StatusForbidden)
	}
	checkLandingClaim(t, h, s.App.Config().Share.URL, http.StatusSeeOther)
}

func checkLandingClaim(t *testing.T, h http.Handler, origin string, want int) {
	t.Helper()
	r := httptest.NewRequest("POST", "/claim", strings.NewReader("token=A&code=secretA"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("origin %q: status %d, policy %q", origin, w.Code, w.Header().Get("Referrer-Policy"))
	}
}

func landingService(t *testing.T, origin string) *Service {
	t.Helper()
	c, err := config.Load("../../examples/fleet/safe.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c.Runtime.State = t.TempDir()
	c.Share.URL = origin
	app, err := engine.Open(t.Context(), c, engine.Options{AllowHooks: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	s := New(app)
	addGrant(s, "A", "payload")
	return s
}

func TestLandingChrome(t *testing.T) {
	chrome := os.Getenv("SAFE_TEST_CHROME")
	if chrome == "" {
		t.Skip("set SAFE_TEST_CHROME to a Chrome executable for a loopback form submission")
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	base := "https://" + server.Listener.Addr().String()
	h := landingService(t, base).Public()
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if r.URL.Path == "/claim" {
			// Stop at the redirect so --dump-dom does not start a download.
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/file/A" {
				t.Errorf("claim from %q returned %d", r.Header.Get("Origin"), rec.Code)
			}
			w.Write([]byte("claim complete"))
			return
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		// Preserve the actual form, script nonce and response policies.
		const submit = `;document.forms[0].code.value="secretA";document.forms[0].requestSubmit()</script>`
		page := strings.Replace(rec.Body.String(), "</script>", submit, 1)
		w.WriteHeader(rec.Code)
		w.Write([]byte(page))
	})
	server.StartTLS()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--user-data-dir="+t.TempDir(),
		"--disable-background-networking", "--disable-sync", "--no-first-run",
		"--disable-component-update", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--ignore-certificate-errors", "--dump-dom", base+"/#A")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "claim complete") {
		t.Fatalf("Chrome form submission: %v\n%s", err, out)
	}
}
