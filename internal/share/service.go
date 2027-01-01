// Package share exposes separate local administrator and restricted download sockets.
package share

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xlsft/safe/internal/engine"
	"golang.org/x/time/rate"
)

const (
	cookiePrefix = "__Host-safe-"
	maxGrants    = 128
	claimRate    = 3
	claimBurst   = 12
)

type Request struct {
	Action, Ref, Path, TTL, ID string
	All                        bool
}
type Info struct {
	ID, Source, Snapshot, Path string
	Expires                    time.Time
	Size                       int64
	Omitted                    engine.Omissions
	Claimed                    bool
}
type Issued struct {
	Grant        Info
	Link, Secret string
}
type stream interface {
	WriteRange(context.Context, io.Writer, int64, int64) error
	Close()
}
type grant struct {
	owner                string
	info                 Info
	token, code, session [32]byte
	data                 stream
	cancel               context.CancelFunc
	revoked              bool
	attempts             *rate.Limiter
}
type Service struct {
	App         *engine.App
	mu          sync.Mutex
	grants      map[string]*grant
	overall     *rate.Limiter
	clients     map[string]*rate.Limiter
	nextCleanup time.Time
}

func New(a *engine.App) *Service {
	return &Service{
		App: a, grants: map[string]*grant{}, clients: map[string]*rate.Limiter{},
		overall: rate.NewLimiter(maxGrants*claimRate, maxGrants*claimBurst),
	}
}
func random(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func digest(s string) [32]byte { return sha256.Sum256([]byte(s)) }
func same(a, b [32]byte) bool  { return subtle.ConstantTimeCompare(a[:], b[:]) == 1 }
func (s *Service) allowed(g *grant) bool {
	p := s.App.Config().Share
	return !g.revoked && p != nil && slices.Contains(p.Sources, strings.Replace(g.info.Source, ".", "/", 1)) && time.Now().Before(g.info.Expires)
}
func (s *Service) drop(g *grant) {
	delete(s.grants, g.info.ID)
	g.revoked = true
	if g.cancel != nil {
		g.cancel()
	} else {
		g.data.Close()
	}
}
func (s *Service) sweep(all bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.grants {
		if all || !s.allowed(g) {
			s.drop(g)
		}
	}
}
func (s *Service) issue(ctx context.Context, q Request) (Issued, error) {
	return s.Issue(ctx, q, "", time.Time{})
}

// Issue binds a network grant to its issuing device and access deadline.
func (s *Service) Issue(ctx context.Context, q Request, owner string, until time.Time) (Issued, error) {
	p := s.App.Config().Share
	src, _, ok := strings.Cut(q.Ref, "@")
	if !ok || p == nil || !slices.Contains(p.Sources, strings.Replace(src, ".", "/", 1)) || q.All == (q.Path != "") {
		return Issued{}, errors.New("source disabled or select exactly one of --all and --path")
	}
	maxTTL, _ := time.ParseDuration(p.TTL)
	ttl := maxTTL
	if q.TTL != "" {
		ttl, _ = time.ParseDuration(q.TTL)
	}
	if ttl <= 0 || ttl > maxTTL {
		return Issued{}, errors.New("duration outside policy")
	}
	x, e := s.App.Export(ctx, q.Ref, q.Path)
	if e != nil {
		return Issued{}, e
	}
	tok, code := random(32), random(16)
	info := Info{
		ID: random(12), Source: src, Snapshot: x.Snapshot.ID, Path: q.Path,
		Size: x.Size, Omitted: x.Omitted, Expires: time.Now().UTC().Add(ttl),
	}
	g := &grant{owner: owner, info: info, data: x, token: digest(tok), code: digest(code)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !until.IsZero() && until.Before(g.info.Expires) {
		g.info.Expires = until
	}
	if ctx.Err() != nil || !s.allowed(g) || len(s.grants) >= maxGrants {
		x.Close()
		return Issued{}, errors.New("grant unavailable")
	}
	s.grants[g.info.ID] = g
	return Issued{g.info, p.URL + "/#" + tok, code}, nil
}

// RevokeOwner also interrupts any in-flight downloads for this device.
func (s *Service) RevokeOwner(owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.grants {
		if owner != "" && g.owner == owner {
			s.drop(g)
		}
	}
}

// Grants never returns a link, code or session token. An optional revoke
// is performed under the same owner check as a listing.
func (s *Service) Grants(owner string, admin bool, revoke string) ([]Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Info
	for _, g := range s.grants {
		if !admin && (owner == "" || owner != g.owner) {
			continue
		}
		if revoke != "" && revoke == g.info.ID {
			s.drop(g)
			return nil, nil
		}
		if s.allowed(g) {
			out = append(out, g.info)
		}
	}
	if revoke != "" {
		return nil, errors.New("unknown grant")
	}
	return out, nil
}

func (s *Service) admin(w http.ResponseWriter, r *http.Request) {
	var q Request
	if r.Method != "POST" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&q) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	switch q.Action {
	case "share":
		v, e := s.issue(r.Context(), q)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		enc.Encode(v)
	case "shares", "revoke":
		if q.Action == "revoke" && q.ID == "" {
			http.NotFound(w, r)
			return
		}
		if q.Action == "shares" {
			q.ID = ""
		}
		out, e := s.Grants("", true, q.ID)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		if q.Action == "revoke" {
			enc.Encode(true)
			return
		}
		if out == nil {
			out = []Info{}
		}
		enc.Encode(out)
	default:
		http.NotFound(w, r)
	}
}
func deny(w http.ResponseWriter) { http.Error(w, "Unavailable", http.StatusForbidden) }
func (s *Service) limited(w http.ResponseWriter) {
	s.App.RecordClaimLimit()
	deny(w)
}

func claimClient(r *http.Request) string {
	if _, ok := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); ok {
		// Only the private gateway socket can supply this header.
		return r.Header.Get("X-Forwarded-For")
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

// Browsers lowercase the host, serialize the port in decimal and omit HTTPS
// port 443. Normalize only the configured origin, never the request header.
func browserOrigin(origin string) string {
	origin = strings.ToLower(origin)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(origin, "https://"))
	if err != nil {
		return origin
	}
	origin = strings.TrimSuffix(origin, ":"+port)
	if port = strings.TrimLeft(port, "0"); port != "443" {
		origin += ":" + port
	}
	return origin
}

func (s *Service) claim(w http.ResponseWriter, r *http.Request) {
	p := s.App.Config().Share
	origins := r.Header.Values("Origin")
	if p == nil || len(origins) != 1 || (origins[0] != p.URL && origins[0] != browserOrigin(p.URL)) {
		deny(w)
		return
	}
	if !s.overall.Allow() {
		s.limited(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if e := r.ParseForm(); e != nil {
		deny(w)
		return
	}
	a, b := digest(r.PostForm.Get("token")), digest(r.PostForm.Get("code"))
	s.mu.Lock()
	defer s.mu.Unlock()
	// The aggregate limiter bounds new entries between cleanups. Charge
	// client budgets only for failures, since proxies can share an address.
	now := time.Now()
	if !now.Before(s.nextCleanup) {
		for ip, l := range s.clients {
			if l.TokensAt(now) >= claimBurst {
				delete(s.clients, ip)
			}
		}
		s.nextCleanup = now.Add(time.Second)
	}
	ip := claimClient(r)
	client := s.clients[ip]
	if client != nil && client.TokensAt(now) < 1 {
		s.limited(w)
		return
	}
	for _, g := range s.grants {
		if g.info.Claimed || !same(a, g.token) {
			continue
		}
		if g.attempts == nil {
			g.attempts = rate.NewLimiter(claimRate, claimBurst)
		}
		if !g.attempts.Allow() {
			s.limited(w)
			return
		}
		if same(b, g.code) && s.allowed(g) {
			v := random(32)
			g.session = digest(v)
			g.info.Claimed = true
			http.SetCookie(w, &http.Cookie{Name: cookiePrefix + g.info.ID, Value: v, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", Expires: g.info.Expires})
			http.Redirect(w, r, "/file/"+g.info.ID, http.StatusSeeOther)
			return
		}
	}
	if client == nil {
		client = rate.NewLimiter(claimRate, claimBurst)
		s.clients[ip] = client
	}
	client.Allow()
	deny(w)
}
func parseRange(header string, size int64) (int64, int64, error) {
	if header == "" {
		return 0, size, nil
	}
	unit, spec, ok := strings.Cut(header, "=")
	// Range units are ASCII tokens. EqualFold alone also matches Unicode long s.
	if !ok || len(unit) != len("bytes") || !strings.EqualFold(unit, "bytes") {
		return 0, 0, errors.New("invalid range")
	}
	if suffix, ok := strings.CutPrefix(spec, "-"); ok {
		n, err := strconv.ParseUint(suffix, 10, 63)
		if err != nil || n == 0 || size <= 0 {
			return 0, 0, errors.New("invalid range")
		}
		length := min(int64(n), size)
		return size - length, length, nil
	}
	a, b, ok := strings.Cut(spec, "-")
	start, err := strconv.ParseInt(a, 10, 64)
	if !ok || err != nil || start < 0 || start >= size {
		return 0, 0, errors.New("invalid range")
	}
	last := size - 1
	if b != "" {
		last, err = strconv.ParseInt(b, 10, 64)
		if err != nil || last < start {
			return 0, 0, errors.New("invalid range")
		}
	}
	return start, min(last, size-1) - start + 1, nil
}
func (s *Service) file(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cookies := r.CookiesNamed(cookiePrefix + id)
	if len(cookies) != 1 {
		deny(w)
		return
	}
	h := digest(cookies[0].Value)
	s.mu.Lock()
	g := s.grants[id]
	if g == nil || !g.info.Claimed || !same(g.session, h) || !s.allowed(g) || g.cancel != nil {
		s.mu.Unlock()
		deny(w)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), g.info.Expires)
	g.cancel = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		g.cancel = nil
		if g.revoked {
			g.data.Close()
		} else if !s.allowed(g) {
			s.drop(g)
		}
	}()
	// Each grant pins a single immutable representation for its entire lifetime.
	tag := strconv.Quote(g.info.ID)
	w.Header().Set("ETag", tag)
	header := r.Header.Get("Range")
	if values := r.Header.Values("If-Range"); len(values) != 0 && (len(values) != 1 || values[0] != tag) {
		header = ""
	}
	start, n, e := parseRange(header, g.info.Size)
	if e != nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", g.info.Size))
		w.WriteHeader(416)
		return
	}
	// A canceled context alone cannot interrupt a blocked socket write.
	// Wait for any running callback before net/http can reuse the connection.
	controller := http.NewResponseController(w)
	if controller.SetWriteDeadline(g.info.Expires) == nil {
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(done)
			controller.SetWriteDeadline(time.Now())
		})
		defer func() {
			if !stop() {
				<-done
			}
		}()
	}
	w.Header().Set(expiryHeader, g.info.Expires.Format(time.RFC3339Nano))
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", "attachment; filename=snapshot.tar")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", fmt.Sprint(n))
	if header != "" {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+n-1, g.info.Size))
		w.WriteHeader(206)
	}
	if r.Method == "GET" {
		if e = g.data.WriteRange(ctx, w, start, n); e != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
func (s *Service) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /claim", s.claim)
	mux.HandleFunc("GET /file/{id}", s.file)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		// With no-referrer, browsers send Origin: null on the form POST.
		w.Header().Set("Referrer-Policy", "same-origin")
		nonce := random(20)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		fmt.Fprintf(w, landing, nonce, nonce)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}
func Dial(file string) *http.Transport {
	return &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", file)
	}}
}
func (s *Service) Serve(ctx context.Context) error {
	dir := s.App.Config().Runtime.State
	done := make(chan error, 2)
	defer s.sweep(true)
	for name, h := range map[string]http.Handler{"operator": http.HandlerFunc(s.admin), "gateway": s.Public()} {
		path := filepath.Join(dir, name, "safe.sock")
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return e
		}
		if st, e := os.Lstat(path); e == nil {
			if st.Mode()&os.ModeSocket == 0 {
				return errors.New("socket path occupied")
			}
			if c, e := net.DialTimeout("unix", path, time.Second); e == nil {
				c.Close()
				return errors.New("socket already active")
			}
			if e = os.Remove(path); e != nil {
				return e
			}
		}
		l, e := net.Listen("unix", path)
		if e != nil {
			return e
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
		defer srv.Close()
		go func() { done <- srv.Serve(l) }()
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-done:
			return e
		case <-t.C:
			s.sweep(false)
		}
	}
}

const landing = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Safe · Private download</title>
<style nonce="%s">body{margin:0;background:#f3f5f2;color:#132a25;font:16px system-ui}main{max-width:24rem;margin:15vh auto;padding:2rem}strong{letter-spacing:.15em}h1{font-size:2.2rem;margin-top:2em}input,button{box-sizing:border-box;width:100%%;font:inherit;padding:1rem;border:1px solid #526961;border-radius:.5rem;margin:.6rem 0}button{background:#11493b;color:white;cursor:pointer}</style>
<main><strong>SAFE</strong><h1>Private download</h1><p>Enter the separate code you received. This link opens one download session.</p><form method="post" action="/claim"><input type="hidden" id="token" name="token"><label>Download code<input required type="password" name="code" autocomplete="off" maxlength="128"></label><button>Download archive</button></form></main>
<script nonce="%s">document.getElementById("token").value=location.hash.slice(1);history.replaceState(null,"","/")</script></html>`
