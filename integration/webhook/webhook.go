// Package webhook sends redacted events to HTTPS endpoints.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xlsft/safe/event"
)

// Rejection carries a provider's minimum retry delay without disclosing its response.
type Rejection struct {
	RetryAfter time.Duration
}

func (*Rejection) Error() string { return "integration rejected event" }

func retryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil && seconds <= uint64(math.MaxInt64/time.Second) {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(until))
	}
	return 0
}

func Post(ctx context.Context, endpoint, token string, data any) error {
	return PostWithRetryAfter(ctx, endpoint, token, data, nil)
}

// PostWithRetryAfter lets an integration read a provider-specific cooldown
// from a bounded 429 response. A shorter hint never overrides Retry-After.
func PostWithRetryAfter(ctx context.Context, endpoint, token string, data any, hint func([]byte) time.Duration) error {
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
		if ctx.Err() != nil && errors.Is(e, ctx.Err()) {
			return ctx.Err()
		}
		return errors.New("integration request failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		delay := retryAfter(res.Header.Get("Retry-After"))
		if res.StatusCode == http.StatusTooManyRequests && hint != nil {
			const limit = 16 << 10
			if b, err := io.ReadAll(io.LimitReader(res.Body, limit+1)); err == nil && len(b) <= limit {
				delay = max(delay, hint(b))
			}
		}
		return &Rejection{RetryAfter: delay}
	}
	return nil
}
func Send(ctx context.Context, endpoint, token string, v event.Event) error {
	return Post(ctx, endpoint, token, v)
}
