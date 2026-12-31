package share

import (
	"net/http"
	"net/http/httputil"
	"time"
)

// Gateway proxies the public download endpoints over the worker's private socket.
func Gateway(socket string) http.Handler {
	proxy := &httputil.ReverseProxy{Transport: Dial(socket), Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme = "http"
		p.Out.URL.Host = "safe"
		p.Out.Host = "safe"
		// Rewrite receives a clean header map without inbound forwarding headers.
		p.SetXForwarded()
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(&gatewayWriter{ResponseWriter: w}, r)
	})
}

const expiryHeader = "Safe-Download-Expires"

type gatewayWriter struct {
	http.ResponseWriter
	expires time.Time
}

func (w *gatewayWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *gatewayWriter) WriteHeader(status int) {
	if value := w.Header().Get(expiryHeader); value != "" {
		w.Header().Del(expiryHeader)
		expires, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		w.expires = expires
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *gatewayWriter) Write(p []byte) (int, error) {
	// A stalled downstream client can prevent the proxy from observing an
	// upstream abort. Bound each write without limiting the full transfer.
	deadline := time.Now().Add(15 * time.Second)
	if !w.expires.IsZero() && w.expires.Before(deadline) {
		deadline = w.expires
	}
	http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
	return w.ResponseWriter.Write(p)
}
