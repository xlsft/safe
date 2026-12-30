package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/xlsft/safe/internal/share"
	"io"
	"net/http"
	"net/http/httputil"
	"path/filepath"
	"time"
)

func manage(ctx context.Context, out io.Writer, dir string, q share.Request) error {
	b, e := json.Marshal(q)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", "http://safe/", bytes.NewReader(b))
	if e != nil {
		return e
	}
	cl := http.Client{Transport: share.Dial(filepath.Join(dir, "operator", "safe.sock"))}
	res, e := cl.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("operator: %s", b)
	}
	_, e = io.Copy(out, res.Body)
	return e
}
func gateway(ctx context.Context, socket, addr string) error {
	proxy := &httputil.ReverseProxy{Transport: share.Dial(socket), Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme = "http"
		p.Out.URL.Host = "safe"
		p.Out.Host = "safe"
	}}
	srv := http.Server{Addr: addr, Handler: proxy, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	e := srv.ListenAndServe()
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
