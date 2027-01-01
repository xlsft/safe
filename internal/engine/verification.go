package engine

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
	local "github.com/xlsft/safe/internal/state"
)

type verification struct {
	ID, Inventory string
	Parts, Cursor int
	Rows          []repo.Snapshot
	Generation    string   `json:",omitempty"`
	Pages         []string `json:",omitempty"`
	Failed        bool
	Checksum      string `json:",omitempty"`
}

// History is ordered by completion time and manifest ID. An ID covers the
// immutable root. Include the receipt so approval of a hold changes the set.
func inventory(rows, expired []repo.Snapshot) string {
	retired := make(map[string]bool, len(expired))
	for _, s := range expired {
		retired[s.ID] = true
	}
	h := sha256.New()
	for _, s := range rows {
		if !retired[s.ID] {
			fmt.Fprintf(h, "%s %s %q %q\n", s.ID, s.Completed.Format(time.RFC3339Nano), s.Tag, s.Reason)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// Cover the partition number as well as the page list. Even an in-range
// bit flip could otherwise skip part of the frozen inventory.
func (v verification) checksum() (string, error) {
	v.Checksum = ""
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

func (v verification) save(c *config.Config, path string) error {
	sum, err := v.checksum()
	if err != nil {
		return err
	}
	v.Checksum = sum
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if len(b) > journalLimit {
		return errors.New("verification journal too large")
	}
	return local.Write(c, path, b, false)
}

const journalLimit = 16 << 20 // secret.File read limit

// Only the cursor predates the private verification directory. Never sweep
// lookalike page or fallback names alongside user files in the state root.
func verificationBase(path string) string {
	return filepath.Join(filepath.Dir(path), ".safe-verify", filepath.Base(path))
}

func prepareVerification(path string) error {
	dir := filepath.Dir(verificationBase(path))
	if e := os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected private verification directory")
	}
	return nil
}

func checkJournalPath(c *config.Config, path string) error {
	info, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return errors.New("expected regular verification file")
	}
	for _, name := range secret.Paths(c) {
		if filepath.Clean(name) == path {
			return errors.New("verification file conflicts with credentials")
		}
		if info != nil {
			other, e := os.Stat(name)
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			if e == nil && os.SameFile(info, other) {
				return errors.New("verification file aliases credentials")
			}
		}
	}
	return nil
}

var verificationHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (v verification) valid() bool {
	// Older journals have no checksum. Validate their shape as well, and
	// upgrade them on the next successful write.
	if v.Checksum != "" {
		if sum, err := v.checksum(); err != nil || sum != v.Checksum {
			return false
		}
	}
	frozen := v.Rows != nil || len(v.Pages) != 0
	if v.ID == "" {
		// Failure before the very first repository open.
		return v.Failed && v.Parts == 0 && v.Cursor == 0 && !frozen && v.Inventory == "" && v.Generation == ""
	}
	if v.Parts < 1 || v.Parts > 256 || v.Cursor < 0 || v.Cursor >= v.Parts || !verificationHash.MatchString(v.Inventory) {
		return false
	}
	if len(v.Pages) != 0 {
		if v.Rows != nil || !verificationPage.MatchString(v.Generation+"-0") {
			return false
		}
		for _, sum := range v.Pages {
			if !verificationHash.MatchString(sum) {
				return false
			}
		}
	} else if v.Generation != "" || v.Rows != nil && v.Inventory != inventory(v.Rows, nil) {
		return false
	}
	// At partition zero the only frozen cursor is the failure record
	// published immediately before checking the first partition.
	if frozen {
		return v.Parts > 1 && (v.Cursor != 0 || v.Failed)
	}
	return v.Cursor == 0
}

// Legacy writers always put ID first. Recover just that binding even if
// the inline rows are damaged. Bound the read in case the ID is damaged too.
func legacyCursorID(path string, previous os.FileInfo) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, previous) || info.Mode() != previous.Mode() ||
		info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", errors.New("verification cursor changed")
	}
	dec := json.NewDecoder(io.LimitReader(f, 4096))
	for _, want := range []json.Token{json.Delim('{'), "ID"} {
		if got, err := dec.Token(); err != nil || got != want {
			return "", errors.New("invalid legacy verification journal")
		}
	}
	var id string
	if dec.Decode(&id) != nil || id == "" {
		return "", errors.New("invalid legacy verification ID")
	}
	return id, nil
}

// A read-only cursor is a durable failure hold when neither the page
// directory nor scratch space can accept an ordinary failure record.
// A successful journal replacement restores mode 0600, carrying the hold
// in Failed until a full check succeeds.
func readCursor(c *config.Config, path string, full bool) (verification, os.FileInfo, error) {
	var v verification
	if err := checkJournalPath(c, path); err != nil {
		return v, nil, err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return v, nil, nil
	}
	if err != nil {
		return v, nil, err
	}
	if info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Mode().Perm() != 0600 && info.Mode().Perm() != 0400 {
		return v, nil, errors.New("expected a private verification cursor without hard links")
	}
	// Only a full scan may replace an oversized legacy inventory.
	if full && info.Size() > journalLimit {
		id, err := legacyCursorID(path, info)
		if err != nil {
			return v, nil, err
		}
		return verification{ID: id, Failed: true}, info, nil
	}
	b, err := secret.File(path, true)
	if err != nil {
		return v, nil, err
	}
	if json.Unmarshal(b, &v) != nil {
		return verification{}, nil, errors.New("invalid verification journal")
	}
	if !v.valid() {
		if !full || v.ID == "" {
			return verification{}, nil, errors.New("invalid verification cursor, run a full verification")
		}
		// A full scan can discard corrupt progress, but must still check
		// that we are about to verify the same repository.
		v = verification{ID: v.ID, Failed: true}
	}
	v.Failed = v.Failed || info.Mode().Perm() == 0400
	return v, info, nil
}

func repositoryHoldPath(c *config.Config, name string) string {
	return filepath.Join(c.Runtime.State, repositoryScope(c.Stores[name].S3)+".failed")
}

// A store can be renamed before even opening the repository. Keep a hold
// beside its lock, independent of the named journal and page directory.
// An empty, exclusive marker needs no staging file or scratch reservation.
func holdRepository(c *config.Config, path string) (bool, error) {
	if err := checkJournalPath(c, path); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0400)
	if os.IsExist(err) {
		return true, checkRepositoryHold(path)
	}
	if err != nil {
		return false, err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return false, err
	}
	dir, err := os.Open(c.Runtime.State)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	return false, dir.Sync()
}

func checkRepositoryHold(path string) error {
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0400 || info.Size() != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("invalid repository verification hold")
	}
	return nil
}

// Only touch a previously validated cursor under the exclusive store lock.
// No file data is rewritten and no additional directory entry is required.
func holdCursor(path string, previous os.FileInfo) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, previous) || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("cannot mark unrecognized verification cursor")
	}
	if err := f.Chmod(0400); err != nil {
		return err
	}
	return f.Sync()
}

func (v verification) pagePath(path string, i int) string {
	return fmt.Sprintf("%s.page-%s-%d", verificationBase(path), v.Generation, i)
}

var verificationPage = regexp.MustCompile(`^[0-9a-f]{32}-[0-9]+$`)

// The exclusive store lock protects both publication and reclamation. A
// crash can leave pages from either side of the atomic cursor replacement.
func reclaimPages(c *config.Config, path, active string) error {
	path = verificationBase(path)
	dir, prefix := filepath.Dir(path), filepath.Base(path)+".page-"
	files, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	for _, file := range files {
		id, ok := strings.CutPrefix(file.Name(), prefix)
		if !ok || !file.Type().IsRegular() || !verificationPage.MatchString(id) || strings.HasPrefix(id, active+"-") {
			continue
		}
		page := filepath.Join(dir, file.Name())
		if e := checkJournalPath(c, page); e != nil {
			return e
		}
		if e := os.Remove(page); e != nil {
			return e
		}
	}
	return nil
}

// Keep small inventories inline. Large inventories live in immutable pages
// for the duration of this cycle, with checksums in the atomic cursor file.
func (v *verification) freeze(c *config.Config, path string, rows []repo.Snapshot) error {
	// Leave room for the inline cursor fields and filesystem block rounding.
	// A larger individual row gets its own page, still subject to local.Write.
	limit := int(min(int64(journalLimit), config.Bytes(c.Limits.Disk.Max)) / 2)
	page := []byte{'['}
	flush := func() error {
		page = append(page, ']')
		if v.Generation == "" {
			v.Generation = repo.Nonce()
		}
		if e := prepareVerification(path); e != nil {
			return e
		}
		dest := v.pagePath(path, len(v.Pages))
		if e := checkJournalPath(c, dest); e != nil {
			return e
		}
		if e := local.Write(c, dest, page, true); e != nil {
			return e
		}
		v.Pages = append(v.Pages, fmt.Sprintf("%x", sha256.Sum256(page)))
		page = page[:1]
		return nil
	}
	for _, s := range rows {
		b, e := json.Marshal(s)
		if e != nil {
			return e
		}
		if len(b)+2 > journalLimit {
			return errors.New("verification entry too large")
		}
		if len(page) > 1 && len(page)+len(b)+2 > limit {
			if e = flush(); e != nil {
				return e
			}
		}
		if len(page) > 1 {
			page = append(page, ',')
		}
		page = append(page, b...)
	}
	if len(v.Pages) > 0 || len(page)+1 > limit {
		return flush()
	}
	v.Rows = rows
	return nil
}

func (v verification) eachPage(path string, check func([]repo.Snapshot) error) error {
	if len(v.Pages) == 0 {
		if v.Inventory != inventory(v.Rows, nil) {
			return errors.New("invalid verification inventory")
		}
		return check(v.Rows)
	}
	if !verificationPage.MatchString(v.Generation + "-0") {
		return errors.New("invalid verification page generation")
	}
	for i, sum := range v.Pages {
		b, e := secret.File(v.pagePath(path, i), true)
		if e != nil {
			return e
		}
		var page []repo.Snapshot
		if fmt.Sprintf("%x", sha256.Sum256(b)) != sum || json.Unmarshal(b, &page) != nil {
			return errors.New("invalid verification page")
		}
		if e = check(page); e != nil {
			return e
		}
	}
	return nil
}

// A crash can leave both the failed cursor and its replacement.
func verificationFallback(c *config.Config, path, marker string) (string, error) {
	if err := prepareVerification(path); err != nil {
		return "", err
	}
	if err := checkJournalPath(c, marker); err != nil {
		return "", err
	}
	b, err := secret.File(marker, true)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var old verification
	if json.Unmarshal(b, &old) != nil || old.ID == "" {
		return "", errors.New("invalid verification fallback")
	}
	return old.ID, nil
}
