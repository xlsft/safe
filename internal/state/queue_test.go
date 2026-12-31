package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestQueueAdmissionErrors(t *testing.T) {
	c := new(config.Config)
	c.Runtime.State, c.Runtime.Cache = t.TempDir(), t.TempDir()
	c.Defaults()
	dir := filepath.Join(c.Runtime.State, "outbox")
	item := filepath.Join(dir, "item.json")
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(c, item, nil, 1); err == nil || errors.Is(err, ErrQueueFull) {
		t.Fatalf("invalid queue directory: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(c, item, nil, 1); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(c, item+".next", nil, 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("full queue: %v", err)
	}
}
