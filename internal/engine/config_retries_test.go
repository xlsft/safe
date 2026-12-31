package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestRejectMissingRetriesBeforeActivation(t *testing.T) {
	for _, value := range []*int{nil, new(-1), new(11)} {
		for _, global := range []bool{false, true} {
			c, err := config.Load("../../safe.yaml")
			must(t, err)
			path := "limits.retries"
			if global {
				c.Limits.Retries = value
			} else {
				source := c.Sources["web"]
				source.Limits.Retries = value
				c.Sources["web"] = source
				path = "sources.web." + path
			}
			if a, err := Open(t.Context(), c, Options{}); err == nil {
				a.Close()
				t.Fatal("accepted missing or invalid retries")
			} else if !strings.HasPrefix(err.Error(), path) {
				t.Fatal(err)
			}
		}
	}
}
