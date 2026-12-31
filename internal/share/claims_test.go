package share

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func claimFrom(h http.Handler, ip, id, secret string, s *Service) int {
	v := url.Values{"token": {id}, "code": {secret}}
	r := httptest.NewRequest("POST", "/claim", strings.NewReader(v.Encode()))
	r.RemoteAddr = ip
	r.Header.Set("Origin", s.App.Config().Share.URL)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Forwarded-For", "203.0.113.1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestIndependentClaims(t *testing.T) {
	s := testService(t)
	h := s.Public()
	for i := 1; i <= 26; i++ {
		id := fmt.Sprint(i)
		addGrant(s, id, "payload")
		addr := fmt.Sprintf("192.0.2.%d:1234", min(i, 13))
		if code := claimFrom(h, addr, id, "secret"+id, s); code != 303 {
			t.Fatalf("claim %d = %d", i, code)
		}
	}
}

func TestClaimLimitsThroughGateway(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "safe-claim-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	s := testService(t)
	for _, id := range []string{"A", "B", "C"} {
		addGrant(s, id, "payload")
	}
	sock := dir + "/gateway.sock"
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	worker := &http.Server{Handler: s.Public()}
	go worker.Serve(l)
	defer worker.Close()
	h := Gateway(sock)
	check := func(ip, id, secret string, want int) {
		t.Helper()
		if code := claimFrom(h, ip, id, secret, s); code != want {
			t.Fatalf("%s %s got %d, want %d", ip, id, code, want)
		}
	}
	for i := 1; i <= 12; i++ {
		check(fmt.Sprintf("192.0.2.%d:1234", i), "A", "bad", 403)
		check(fmt.Sprintf("192.0.2.20:%d", i), "missing", "bad", 403)
	}
	check("192.0.2.21:1234", "A", "secretA", 403)
	check("192.0.2.20:1234", "B", "secretB", 403)
	check("192.0.2.21:1234", "B", "secretB", 303)
	check("192.0.2.22:1234", "C", "secretC", 303)
	w := httptest.NewRecorder()
	s.App.Metrics().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "safe_share_claim_rate_limited_total 2\n") {
		t.Fatalf("unexpected metrics %s", w.Body)
	}
}

func TestClaimLimitsCleanup(t *testing.T) {
	s := testService(t)
	h := s.Public()
	addGrant(s, "A", "payload")
	s.clients["refilled"] = rate.NewLimiter(claimRate, claimBurst)
	active := rate.NewLimiter(claimRate, claimBurst)
	active.AllowN(time.Now(), claimBurst)
	s.clients["active"] = active
	s.overall = rate.NewLimiter(0, 1)
	if claimFrom(h, "192.0.2.1:44", "missing", "bad", s) != 403 {
		t.Fatal("unknown grant accepted")
	}
	if s.clients["refilled"] != nil || s.clients["active"] != active || s.clients["192.0.2.1"] == nil {
		t.Fatal("failed to retire only replenished client budgets")
	}
	if claimFrom(h, "192.0.2.2:55", "A", "secretA", s) != 403 || s.grants["A"].info.Claimed {
		t.Fatal("worker limit ignored")
	}
}
