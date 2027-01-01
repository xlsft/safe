package repository

import (
	"context"
	"encoding/json"
	"errors"
)

// Publication is the final, already authorized decision. Keep the source
// prefix and other manifest metadata encrypted even in the local journal.
type Publication struct {
	Snapshot
	Review, Reject bool
}

func (r *Repo) ReadPublication(data []byte) (Publication, error) {
	var p Publication
	raw, err := r.cipher.Decrypt(data, []byte(r.ID+"/pending"))
	if err != nil || json.Unmarshal(raw, &p) != nil {
		return p, ErrCorrupt
	}
	return p, nil
}

func (r *Repo) putReceipt(ctx context.Context, p Publication, kind string, body []byte) error {
	var clear func()
	if r.Retry != nil {
		if *r.Retry != p {
			return ErrCorrupt
		}
	} else if r.Journal != nil {
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		sealed, err := r.cipher.Encrypt(raw, []byte(r.ID+"/pending"))
		if err != nil {
			return err
		}
		clear, err = r.Journal(sealed)
		if err != nil {
			return err
		}
	}
	err := r.putObject(ctx, r.record(p.Snapshot, kind), body, true)
	if clear != nil && !errors.Is(err, ErrUnconfirmed) {
		clear()
	}
	return err
}

// A 404 can precede an accepted PUT. Only a definitive client error on the
// first attempt lets the caller discard the journal on a missing readback.
func refused(err error) bool {
	var response interface{ HTTPStatusCode() int }
	if errors.Is(err, ErrUnconfirmed) || !errors.As(err, &response) {
		return false
	}
	code := response.HTTPStatusCode()
	return code >= 400 && code < 500 && code != 408
}
