package engine

import (
	"crypto/sha256"
	"fmt"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/state"
)

func repositoryScope(s config.S3) string {
	key := sha256.Sum256([]byte(s.Bucket + "\x00" + s.Prefix))
	return fmt.Sprintf("repository-%x", key)
}

// Retain the name lock for local journals and older clients. Reload may
// rename a store while a job still holds the previous plan. Profiles and
// credentials can also alias the same bucket and prefix.
func lockStore(c *config.Config, name string, exclusive bool) (func(), error) {
	named, err := state.Lock(c.Runtime.State, "store-"+name, exclusive)
	if err != nil {
		return nil, err
	}
	repository, err := state.Lock(c.Runtime.State, repositoryScope(c.Stores[name].S3), exclusive)
	if err != nil {
		named()
		return nil, err
	}
	return func() {
		repository()
		named()
	}, nil
}
