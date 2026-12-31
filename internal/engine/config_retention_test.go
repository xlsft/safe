package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestRejectInvalidRetentionBeforeActivation(t *testing.T) {
	c, err := config.Load("../../safe.yaml")
	must(t, err)
	s := c.Sources["web"]
	s.Tags = 0 // no tag would protect the newest snapshot
	for _, invalid := range []map[string]int{
		{}, {"daliy": 30}, {"last": 0}, {"daily": -1}, {"yearly": 1, "last": 0},
	} {
		s.Keep = invalid
		c.Sources["web"] = s
		if a, err := Open(t.Context(), c, Options{}); err == nil {
			a.Close()
			t.Errorf("accepted keep=%v", invalid)
		} else if !strings.Contains(err.Error(), "sources.web.keep") {
			t.Errorf("keep=%v: %v", invalid, err)
		}
	}
	s.Keep = map[string]int{"last": 1, "daily": 1, "weekly": 1, "monthly": 1, "yearly": 1}
	c.Sources["web"] = s
	must(t, c.Validate())
	s.Keep = nil
	s.Tags = -1
	c.Sources["web"] = s
	reject(t, c.Validate())
}
