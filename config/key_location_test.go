package config

import (
	"os"
	"strings"
	"testing"
)

func TestIncludedPropertyNameLocation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/safe.yaml", []byte("include: [part.yaml]"), 0600); err != nil {
		t.Fatal(err)
	}
	const base = `sources:
  web:
    server: {local: true}
    to: archive
    schedule: {every: 1h}
    keep: {daily: 30}
integrations:
  uptime:
    heartbeat: {url: {key: ping}, every: 5m}
`
	for _, tc := range []struct{ from, to, want string }{
		{"daily: 30", "daliy: 30", "part.yaml:6:12: sources.web.keep.daliy: invalid key"},
		{"  web:", "  Web:", "part.yaml:2:3: sources.Web: invalid key"},
		{"  uptime:", "  Invalid:", "part.yaml:8:3: integrations.Invalid: invalid key"},
	} {
		bad := strings.Replace(base, tc.from, tc.to, 1)
		if err := os.WriteFile(dir+"/part.yaml", []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir + "/safe.yaml"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %q, got %v", tc.want, err)
		}
	}
}
