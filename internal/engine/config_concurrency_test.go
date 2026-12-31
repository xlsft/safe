package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestRejectInvalidConcurrencyBeforeAllocation(t *testing.T) {
	c, err := config.Load("../../examples/network/vault.yaml")
	must(t, err)
	a, err := Open(t.Context(), c, Options{})
	must(t, err)
	defer a.Close()
	for _, slots := range []int{-1, 0} {
		c.Limits.Concurrency = slots
		if err := a.Reload(t.Context(), c); err == nil || !strings.Contains(err.Error(), "limits.concurrency") {
			t.Errorf("concurrency %d: %v", slots, err)
		}
	}
	c.Limits.Concurrency = 1
	for _, slots := range []int{-1, 0, 129} {
		receiver := c.Receive["archive"]
		receiver.Concurrency = slots
		c.Receive["archive"] = receiver
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "receive.archive.concurrency") {
			t.Errorf("receiver concurrency %d: %v", slots, err)
		}
	}
}
