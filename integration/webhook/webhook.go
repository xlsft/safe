// Package webhook sends redacted events to HTTPS endpoints.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/xlsft/safe/event"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func Post(ctx context.Context, endpoint, token string, data any) error {
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("invalid integration endpoint")
	}
	var body bytes.Buffer
	if data != nil {
		if e = json.NewEncoder(&body).Encode(data); e != nil {
			return e
		}
	}
	req, e := http.NewRequestWithContext(ctx, "POST", endpoint, &body)
	if e != nil {
		return errors.New("invalid integration request")
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	cl := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := cl.Do(req)
	if e != nil {
		return errors.New("integration request failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("integration rejected event")
	}
	return nil
}
func Send(ctx context.Context, endpoint, token string, v event.Event) error {
	return Post(ctx, endpoint, token, v)
}
