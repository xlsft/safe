package engine

import (
	"context"
	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"io"
	"os"
	"testing"
)

func TestParentRouting(t *testing.T) {
	f := newArchive(t)
	c, ctx := f.Config(), t.Context()
	c.Node = &config.Node{Name: "gitlab", Network: "demo", Parent: "vault"}
	c.Receive = map[string]config.Receiver{"backup": {To: "archive", Allow: []string{"gitlab/web", "gitlab/files"}}}
	for name, s := range c.Sources {
		s.Parent = "backup"
		s.To = ""
		c.Sources[name] = s
	}
	_, e := f.Run(ctx, "web")
	reject(t, e)
	plan, e := f.Plan(ctx, "web")
	must(t, e)
	if plan.Store != "parent:backup" {
		t.Fatal(plan)
	}
	_, e = f.RunOccurrence(ctx, "web", "bad")
	reject(t, e)
	// In production these are separate processes with independent slots.
	parent := &App{cfg: c, life: ctx, available: make(chan struct{}, 1)}
	var last Offer
	f.opts.Forward = func(ctx context.Context, q Offer, send Capture) (repo.Snapshot, error) {
		last = q
		return parent.Receive(ctx, "gitlab", "device", q, send)
	}
	id := repo.Nonce()
	first, e := f.RunOccurrence(ctx, "web", id)
	must(t, e)
	second, e := f.RunOccurrence(ctx, "web", id)
	must(t, e)
	if first.Source != "gitlab.web" || first.ID != second.ID {
		t.Fatal("duplicate or unqualified snapshot")
	}
	x, e := f.Export(ctx, "gitlab.web@latest", "")
	must(t, e)
	must(t, x.WriteRange(ctx, io.Discard, 0, x.Size))
	x.Close()
	_, e = parent.Receive(ctx, "gitlab", "impostor", last, nil)
	reject(t, e)
	last.Keep = map[string]int{"daily": -1}
	_, e = parent.Receive(ctx, "gitlab", "device", last, nil)
	reject(t, e)
	_, e = parent.Receive(ctx, "other", "device", last, nil)
	reject(t, e)
	_, e = parent.Export(ctx, "other.source@latest", "")
	reject(t, e)
	_, e = f.Run(ctx, "files")
	must(t, e)
	c.Sources["files"].S3.Credentials.File = f.dir + "/missing"
	_, e = f.Run(ctx, "files")
	reject(t, e)
	_, e = f.Run(ctx, "web")
	must(t, e)
	expired, e := f.Prune(ctx, "archive", config.Secret{}, false)
	must(t, e)
	if len(expired) != 1 || expired[0].ID != first.ID {
		t.Fatal(expired)
	}
	must(t, os.Remove(policyPath(c, "gitlab.web")))
	_, e = f.Export(ctx, "gitlab.web@latest", "")
	reject(t, e)
}
