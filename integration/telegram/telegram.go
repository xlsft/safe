// Package telegram delivers plain-text event summaries.
package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/integration/webhook"
)

func Send(ctx context.Context, token, chat string, v event.Event) error {
	summary := fmt.Sprintf("Safe · %s · %s %s · %s", v.Kind, v.Store, v.Source, v.Reason)
	return webhook.PostWithRetryAfter(ctx, "https://api.telegram.org/bot"+strings.TrimSpace(token)+"/sendMessage", "", map[string]string{"chat_id": chat, "text": summary}, retryAfter)
}

func retryAfter(body []byte) time.Duration {
	var result struct {
		Parameters struct {
			Seconds uint64 `json:"retry_after"`
		} `json:"parameters"`
	}
	if json.Unmarshal(body, &result) != nil || result.Parameters.Seconds > uint64(math.MaxInt64/time.Second) {
		return 0
	}
	return time.Duration(result.Parameters.Seconds) * time.Second
}
