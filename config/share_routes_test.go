package config

import (
	"os"
	"strings"
	"testing"
)

func TestShareParentSourceOnlyOnReceiver(t *testing.T) {
	for _, tc := range []struct{ file, source string }{
		{"gitlab", "system"},
		{"vault", "gitlab/system"},
	} {
		plan, err := os.ReadFile("../examples/network/" + tc.file + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		file := t.TempDir() + "/safe.yaml"
		plan = append(plan, []byte("\nshare: {url: https://example.org, ttl: 1h, sources: ["+tc.source+"]}\n")...)
		if err := os.WriteFile(file, plan, 0600); err != nil {
			t.Fatal(err)
		}
		_, err = Load(file)
		if tc.file == "vault" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "share.sources.0:") || !strings.Contains(err.Error(), "receiver") {
			t.Errorf("sender shared a parent-only source or omitted guidance: %v", err)
		}
	}
}
