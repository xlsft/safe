// Package telegram delivers plain-text event summaries.
package telegram

import (
	"context"
	"fmt"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/integration/webhook"
	"strings"
)

func Send(ctx context.Context, token, chat string, v event.Event) error {
	summary := fmt.Sprintf("Safe · %s · %s %s · %s", v.Kind, v.Store, v.Source, v.Reason)
	return webhook.Post(ctx, "https://api.telegram.org/bot"+strings.TrimSpace(token)+"/sendMessage", "", map[string]string{"chat_id": chat, "text": summary})
}
