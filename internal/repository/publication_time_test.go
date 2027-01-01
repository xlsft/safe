package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type slowPublicationStore struct{ memory }

func (s slowPublicationStore) Get(ctx context.Context, key string, n int64) ([]byte, error) {
	if strings.Contains(key, "/blocks/") {
		time.Sleep(time.Second)
	}
	return s.memory.Get(ctx, key, n)
}

func (s slowPublicationStore) Create(ctx context.Context, key string, data []byte) error {
	if strings.Contains(key, "/tags/") {
		time.Sleep(time.Second)
	}
	return s.memory.Create(ctx, key, data)
}

func TestReceiptTimeAfterVerification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		r, m := fresh(t)
		s := capture(t, r, "web", "data")
		r.Storage = brokenStore{m, "get", "/blocks/"}
		failed, err := r.Commit(ctx, s, "guard")
		if !errors.Is(err, outage) || !failed.Completed.IsZero() {
			t.Errorf("failed readback: completed=%v err=%v", failed.Completed, err)
		}

		r.Storage = slowPublicationStore{m}
		held := publish(t, r, s, "guard")
		if !held.Completed.Equal(time.Now()) {
			t.Errorf("hold predates verification by %v", time.Since(held.Completed))
		}
		must(t, r.Review(ctx, s.Source, s.ID, true))
		approved, err := r.Outcome(ctx, s.Source, s.Run)
		must(t, err)
		if !approved.Completed.Equal(time.Now()) || !approved.Completed.After(held.Completed) {
			t.Errorf("approval timestamp %v, want %v", approved.Completed, time.Now())
		}
		if approved.ID != s.ID || approved.Root != s.Root {
			t.Fatal("approval changed the manifest")
		}
		must(t, r.ValidateRoot(ctx, approved))
	})
}
