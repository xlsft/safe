package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/state"
)

func publicationPath(c *config.Config, r *repo.Repo, source string) string {
	base := verificationBase(filepath.Join(c.Runtime.State, fmt.Sprintf("pending-%x-", sha256.Sum256([]byte(r.ID)))))
	if source == "" {
		return base
	}
	return fmt.Sprintf("%s%x", base, sha256.Sum256([]byte(source)))
}

// Collection cannot decide whether an in-flight publication still needs
// unreferenced blocks. Only a source writer can retry a missing receipt.
func checkPublications(c *config.Config, r *repo.Repo) error {
	base := publicationPath(c, r, "")
	files, err := os.ReadDir(filepath.Dir(base))
	if err != nil {
		return err
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), filepath.Base(base)) {
			return ErrUnconfirmed
		}
	}
	return nil
}

// Call under the writer lock after checking and pinning history. A direct
// read alone isn't enough to drop the journal if LIST is still behind.
func pendingPublication(ctx context.Context, c *config.Config, r *repo.Repo, source string, rows, held []repo.Snapshot) (*repo.Publication, error) {
	path := publicationPath(c, r, source)
	if err := checkJournalPath(c, path); err != nil {
		return nil, err
	}
	r.Journal = func(data []byte) (func(), error) {
		err := state.Write(c, path, data, true)
		return func() { _ = os.Remove(path) }, err
	}
	raw, err := secret.File(path, true)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := r.ReadPublication(raw)
	if err != nil || p.Source != source {
		return nil, repo.ErrCorrupt
	}
	s, err := r.Outcome(ctx, source, p.Run)
	switch {
	case !p.Review && errors.Is(err, repo.ErrMissing):
		var baseline string
		if len(rows) > 0 {
			baseline = rows[0].ID
		}
		if len(held) != 0 || baseline != p.Baseline {
			return nil, ErrUnconfirmed
		}
		return &p, nil
	case p.Review && err == nil && s.ID == p.ID && s.Reason != "" && slices.Contains(held, s):
		return &p, nil
	case p.Reject && errors.Is(err, repo.ErrRejected) && s == p.Snapshot && !slices.Contains(held, s):
	case !p.Reject && err == nil && s == p.Snapshot && (slices.Contains(rows, s) || slices.Contains(held, s)):
	default:
		return nil, ErrUnconfirmed
	}
	if err = os.Remove(path); err != nil {
		return nil, err
	}
	return nil, nil
}
