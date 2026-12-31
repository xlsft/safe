package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestCLIRejectsIgnoredArguments(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("SAFE_HOME", t.TempDir())
	for _, tc := range []struct{ args, want string }{
		{"run first second", "argument"},
		{"run --allow-hooks", "argument"},
		{"restore archive first@latest --path /one --into dest", "--path"},
		{"restore --into dest archive id extra", "argument"},
		{"prune archive web --apply", "argument"},
		{"prune --full archive", "--full"},
		{"prune archive --full=false", "--full"},
		{"prune -- archive --apply", "argument"},
		{"prune archive -- web --apply", "argument"},
		{"prune archive --maintenance-file credentials", "--apply"},
		{"prune --remote archive --maintenance-file credentials --apply", "--maintenance-file"},
		{"prune --remote archive@web --apply", "selector"},
		{"prune archive --apply --apply=false", "--apply"},
		{"run --network demo web", "--network"},
		{"run web/files -c config", "-c"},
		{"serve --apply", "--apply"},
		{"share web@latest --all --path /one", "--path"},
		{"download web/tree@latest --into tar", "--path"},
		{"download web/tree@latest --all", "--into"},
		{"download web/tree@latest --path= --all --into tar", "--path"},
		{"recover archive --bundle key --path /one", "--path"},
		{"recover archive old --bundle key --into dest", "bundle"},
		{"recover archive old", "--into"},
		{"recover archive --bundle key", "--into"},
		{"verify archive --apply", "--apply"},
		{"keychain init name", "argument"},
		{"keychain put", "argument"},
		{"keychain list --apply", "--apply"},
		{"keygen --out private extra", "argument"},
		{"keygen --out --apply", "--out"},
		{"keygen --out -apply", "--out"},
		{"keygen --out --", "--out"},
		{"keygen --out a --out b", "--out"},
		{"version --apply", "--apply"},
		{"help extra", "argument"},
		{"read --apply", "--apply"},
		{"network", "subcommand"},
		{"network bad", "unknown network"},
		{"network identity extra", "argument"},
		{"network create", "argument"},
		{"network admin --ttl 1h", "--ttl"},
		{"network --pin abc join one two", "argument"},
		{"network invite web --allow read", "--allow"},
		{"network invite web", "--id"},
		{"network revoke device --id other", "--id"},
		{"network ls --network demo", "--network"},
		{"network use demo extra", "argument"},
		{"user invite guest --allow run", "--on"},
		{"user invite guest --on node/src", "--allow"},
		{"user invite guest --ttl 0m", "invalid ttl"},
		{"network invite web --access 0d", "invalid access"},
		{"login url extra", "argument"},
		{"status web/tree extra", "argument"},
		{"nodes web", "argument"},
		{"members --remote", "--remote"},
		{"restore web/tree@latest --into local", "receiver's configured restore root"},
		{"restore web/tree@latest --path /one", "--path"},
		{"revoke -- -abcDEF01234567_ --remote", "argument"},
	} {
		err := run(t.Context(), strings.Fields(tc.args), io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.args, err, tc.want)
		}
	}
	rejected(t, "run", "")
	for _, path := range []string{"private", "--apply", "-apply", "--", "a", "b", "tar", "dest"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("unexpected output %q: %v", path, err)
		}
	}
}

func TestCLIRejectsAmbiguousOperationsBeforeWrites(t *testing.T) {
	d := setupS3(t)
	rejected(t, "run", "web", "other")
	if rows := string(invoke(t, "snapshots", "archive")); strings.Contains(rows, "web") {
		t.Fatal("run with extra arguments published a snapshot")
	}
	invoke(t, "run", "-c", "safe.yaml", "web")
	rejected(t, "restore", "archive", "web@latest", "--path", "/item", "--into", d+"/dest")
	if _, err := os.Stat(d + "/dest"); !os.IsNotExist(err) {
		t.Fatal("restore with unsupported subtree selection wrote a destination")
	}
	rejected(t, "prune", "archive", "web")
	invoke(t, "verify", "--full", "archive", "-c=safe.yaml")
	invoke(t, "restore", "--into", d+"/dest", "--", "archive", "web@latest")
}
