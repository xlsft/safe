package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	local "github.com/xlsft/safe/internal/state"
)

// Keep one fixed-size checkpoint per source outside the rotating verification
// cursor. Retirement and review add records but never remove a commit or hold.
// Count both kinds before History filters them, including after collection.
type receiptPin struct {
	Source, Latest string
	Through        time.Time
	Count          uint64
	Sum            [sha256.Size]byte
	// Old checkpoints did not cover rejections. Start tracking decisions
	// only after validating the original commit and hold digest.
	Rejected   time.Time         `json:",omitzero"`
	Rejections [sha256.Size]byte `json:",omitzero"`
}

func (p *receiptPin) add(s repo.Snapshot) [sha256.Size]byte {
	p.Source = s.Source
	if s.Completed.After(p.Through) || s.Completed.Equal(p.Through) && s.ID > p.Latest {
		p.Through, p.Latest = s.Completed.UTC(), s.ID
	}
	// Listings need not arrive in publication order. Every receipt is
	// authenticated separately by the repository and unique by kind and run.
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %s %t", s.Source, s.Run, s.ID, s.Reason != ""))
	for i, b := range sum {
		p.Sum[i] ^= b
	}
	p.Count++
	return sum
}

func (p *receiptPin) reject(s repo.Snapshot) {
	if s.Completed.After(p.Rejected) {
		p.Rejected = s.Completed.UTC()
	}
	for i, b := range sha256.Sum256([]byte(s.ID)) {
		p.Rejections[i] ^= b
	}
}

type receiptScan struct {
	previous receiptPin // durable before this operation
	known    receiptPin // observed through the previous cutoff
	current  receiptPin // all observed receipts
	evidence []receiptEvidence
}

type receiptEvidence struct {
	completed time.Time
	sum       [sha256.Size]byte
	rejected  string
}

// A first import can miss a range of old receipts. Try each chronological
// window of the excess length, undoing its contribution to both digests.
// Only an exact reconstruction of the durable pin permits expansion.
func (s *receiptScan) includesPrevious() bool {
	old, known := s.previous, s.known
	if known == old {
		return true
	}
	if known.Count < old.Count {
		return false
	}
	slices.SortFunc(s.evidence, func(a, b receiptEvidence) int {
		return a.completed.Compare(b.completed)
	})
	if known.Count == old.Count {
		// A marker can return without its hold having been missing. All
		// other fields, including the last rejection time, must still match.
		previous := old.Rejections
		old.Rejections = known.Rejections
		return known == old && s.includesRejections(previous, known.Rejections)
	}
	excess := int(known.Count - old.Count)
	known.Count = old.Count
	toggle := func(row receiptEvidence) {
		for i, b := range row.sum {
			known.Sum[i] ^= b
		}
		if row.rejected != "" {
			for i, b := range sha256.Sum256([]byte(row.rejected)) {
				known.Rejections[i] ^= b
			}
		}
	}
	for i, row := range s.evidence {
		toggle(row)
		if i >= excess {
			toggle(s.evidence[i-excess])
		}
		if i+1 >= excess && known == old {
			return true
		}
	}
	return false
}

// Checkpoints have no rejection count. For each possible end of a restored
// range, remove the prefix through that end from the observed digest. It must
// match the old digest with a shorter prefix removed (the range's start).
func (s *receiptScan) includesRejections(old, known [sha256.Size]byte) bool {
	starts := map[[sha256.Size]byte]bool{old: true}
	for _, row := range s.evidence {
		if row.rejected == "" {
			continue
		}
		for i, b := range sha256.Sum256([]byte(row.rejected)) {
			known[i] ^= b
			old[i] ^= b
		}
		if starts[known] {
			return true
		}
		starts[old] = true
	}
	return false
}

type receiptPins struct {
	base    string
	sources map[string]*receiptScan
	commits map[string]bool
	// Keep the requested run even if review or retirement filters it out.
	commitID, holdID string
	heldAt           time.Time
	rejected         bool
}

func (p receiptPins) path(source string) string {
	return fmt.Sprintf("%s%x", verificationBase(p.base), sha256.Sum256([]byte(source)))
}

func (p receiptPins) observe(s repo.Snapshot) {
	scan := p.sources[s.Source]
	if scan == nil {
		scan = &receiptScan{}
		p.sources[s.Source] = scan
	}
	scan.current.add(s)
	// A publication may have reached the repository just before a crash.
	// Newer rows must never compensate for a missing older receipt.
	if scan.previous.Count != 0 && !s.Completed.After(scan.previous.Through) {
		sum := scan.known.add(s)
		scan.evidence = append(scan.evidence, receiptEvidence{completed: s.Completed, sum: sum})
	}
}

func (p receiptPins) reject(s repo.Snapshot) {
	scan := p.sources[s.Source]
	scan.current.reject(s)
	if !s.Completed.After(scan.previous.Rejected) {
		scan.known.reject(s)
	}
}

func (p receiptPins) save(c *config.Config) error {
	for source, scan := range p.sources {
		if scan.previous == scan.current {
			continue
		}
		path := p.path(source)
		if err := checkJournalPath(c, path); err != nil {
			return err
		}
		b, err := json.Marshal(scan.current)
		if err != nil {
			return err
		}
		if err = local.Write(c, path, b, false); err != nil {
			return err
		}
	}
	return nil
}

func (p receiptPins) load(c *config.Config, source string) error {
	dir := filepath.Dir(verificationBase(p.base))
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected private verification directory")
	}
	paths := []string{p.path(source)}
	if source == "" {
		// Enumerate pins independently of remote rows. A source may have
		// disappeared entirely, even after removal from the current plan.
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		paths = nil
		for _, f := range files {
			if strings.HasPrefix(f.Name(), filepath.Base(p.base)) {
				paths = append(paths, filepath.Join(dir, f.Name()))
			}
		}
	}
	for _, path := range paths {
		if err := checkJournalPath(c, path); err != nil {
			return err
		}
		data, err := secret.File(path, true)
		if source != "" && os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		var pin receiptPin
		if json.Unmarshal(data, &pin) != nil || pin.Count == 0 || pin.Source == "" || path != p.path(pin.Source) {
			return errors.New("invalid receipt checkpoint")
		}
		p.sources[pin.Source] = &receiptScan{previous: pin}
	}
	return nil
}

// Call under the store lock (or the source writer lock for one source).
func checkedHistory(ctx context.Context, c *config.Config, r *repo.Repo, source string) (rows, held []repo.Snapshot, pins receiptPins, err error) {
	return checkedRunHistory(ctx, c, r, source, "")
}

func checkedRunHistory(ctx context.Context, c *config.Config, r *repo.Repo, source, run string) (rows, held []repo.Snapshot, pins receiptPins, err error) {
	return checkedHistoryFor(ctx, c, r, source, run, nil)
}

// A retry can refer to a hold already filtered out of the active inventory.
type reviewedHold struct {
	id, state string
	completed time.Time
}

func checkedHistoryFor(ctx context.Context, c *config.Config, r *repo.Repo, source, run string, review *reviewedHold) (rows, held []repo.Snapshot, pins receiptPins, err error) {
	rows, held, pins, err = readRunHistory(ctx, c, r, source, run, review)
	if err == nil {
		err = prepareVerification(pins.base)
	}
	if err == nil {
		err = pins.save(c)
	}
	return
}

// Readers check existing pins without claiming a writer lock or creating state.
func readCheckedHistory(ctx context.Context, c *config.Config, r *repo.Repo, source string) (rows, held []repo.Snapshot, pins receiptPins, err error) {
	return readRunHistory(ctx, c, r, source, "", nil)
}

func readRunHistory(ctx context.Context, c *config.Config, r *repo.Repo, source, run string, review *reviewedHold) (rows, held []repo.Snapshot, pins receiptPins, err error) {
	pins = receiptPins{
		base:    filepath.Join(c.Runtime.State, fmt.Sprintf("receipts-%x-", sha256.Sum256([]byte(r.ID)))),
		sources: make(map[string]*receiptScan),
		commits: make(map[string]bool),
	}
	if err = pins.load(c, source); err != nil {
		return
	}
	if rows, err = r.ObserveHistory(ctx, source, false, func(s repo.Snapshot) {
		if s.Run == run {
			pins.commitID = s.ID
		}
		pins.commits[s.ID] = true
		pins.observe(s)
	}); err != nil {
		return
	}
	if held, err = r.ObserveHolds(ctx, source, func(s repo.Snapshot) {
		if s.Run == run {
			pins.holdID = s.ID
			pins.heldAt = s.Completed
		}
		pins.observe(s)
	}, func(s repo.Snapshot, state string) error {
		if review != nil && review.id == s.ID {
			review.state, review.completed = state, s.Completed
		}
		if state == "rejected" {
			if s.Run == run {
				pins.rejected = true
			}
			pins.reject(s)
			scan := pins.sources[s.Source]
			if !s.Completed.After(scan.previous.Rejected) && len(scan.evidence) > 0 {
				scan.evidence[len(scan.evidence)-1].rejected = s.ID
			}
		}
		if state == "commits" && !pins.commits[s.ID] {
			return fmt.Errorf("approval missing from inventory for %q: %w", s.Source, repo.ErrCorrupt)
		}
		return nil
	}); err != nil {
		return
	}
	for name, scan := range pins.sources {
		if !scan.includesPrevious() {
			return nil, nil, pins, fmt.Errorf("missing or changed snapshot receipt for %q (last recorded ID %s): %w", name, scan.previous.Latest, repo.ErrCorrupt)
		}
	}
	return
}
