package engine

import (
	"errors"
	"testing"

	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/state"
)

func TestUnboundProbeKeepsPendingPublication(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	r, err := f.repository(ctx, c, "archive", nil)
	must(t, err)
	const source = "node.system"
	must(t, state.Write(c, publicationPath(c, r, source), []byte("pending"), true))
	_, err = f.lookupReceipt(ctx, c, source, repo.Nonce(), c.Sources["web"], true)
	if !errors.Is(err, ErrUnconfirmed) || errors.Is(err, repo.ErrMissing) {
		t.Fatal("pending publication reported absent", err)
	}
}
