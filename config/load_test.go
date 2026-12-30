package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExamples(t *testing.T) {
	b, err := os.ReadFile("../safe.schema.json")
	if err != nil || !SchemaMatches(b) {
		t.Fatal("run go generate ./config")
	}
	for _, p := range []string{"../safe.yaml", "../examples/fleet/safe.yaml"} {
		c, e := Load(p)
		if e != nil {
			t.Fatal(e)
		}
		if c.Keychain.File != "/var/lib/safe/keychain.age" || c.Keychain.Identity != "/run/secrets/safe.agekey" {
			t.Fatal(c.Keychain)
		}
		want := "8MiB"
		if len(c.Sources) > 2 {
			want = "4MiB"
		}
		if c.Stores["archive"].Repository.Block != want {
			t.Fatal(want)
		}
	}
}
func TestReject(t *testing.T) {
	b, _ := os.ReadFile("../safe.yaml")
	f := filepath.Join(t.TempDir(), "test.yaml")
	for _, pair := range [][2]string{{"to: archive", "to: bad"}, {"tags: 30", "tags: -1"}, {"tags: 30", "tags: 2\n    tags: 3"}, {"every: 6h", "every: 0h"}, {"host: backup@web.example.org", "host: web, local: true"}, {"example-uploads", "example-backups"}, {"0 2 * * *", "67 2 * * *"}, {"stores:", "include: [test.yaml]\nstores:"}, {"stores:", "include: [*.none]\nstores:"}, {"tags: 30", "tags: null"}} {
		if e := os.WriteFile(f, []byte(strings.Replace(string(b), pair[0], pair[1], 1)), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := Load(f); e == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}
