package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/event"
	"github.com/xlsft/safe/internal/secret"
	local "github.com/xlsft/safe/internal/state"
)

// The scheduler lock excludes other schedulers. Serialize this scheduler's
// incident transitions and its delivery workers without holding a lock for I/O
// to the provider.
func pendingIncidents(path string) ([]event.Event, error) {
	b, err := secret.File(path, true)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pending []event.Event
	err = json.Unmarshal(b, &pending)
	return pending, err
}

func (a *App) enqueueIncident(c *config.Config, name string, v event.Event) error {
	a.incidentMu.Lock()
	defer a.incidentMu.Unlock()
	path := filepath.Join(c.Runtime.State, "incidents", name+".json")
	pending, err := pendingIncidents(path)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		if err = queueEvent(c, name, v); !errors.Is(err, local.ErrQueueFull) {
			return err
		}
	}
	// While blocked, retain the first expiry ID and the current state. A new
	// expiry supersedes an undelivered recovery for the same incident.
	appendEvent := true
	last := -1
	for i := len(pending) - 1; i >= 0; i-- {
		if pending[i].Source != v.Source {
			continue
		}
		if last == -1 {
			if pending[i].Kind == v.Kind {
				return nil
			}
			last = i
		} else if v.Kind == "expired" {
			pending = slices.Delete(pending, last, last+1)
			appendEvent = false
			break
		}
	}
	if appendEvent {
		pending = append(pending, v)
	}
	b, _ := json.Marshal(pending)
	return local.Write(c, path, b, false)
}

func (a *App) promoteIncident(c *config.Config, name string) error {
	a.incidentMu.Lock()
	defer a.incidentMu.Unlock()
	path := filepath.Join(c.Runtime.State, "incidents", name+".json")
	pending, err := pendingIncidents(path)
	if err != nil || len(pending) == 0 {
		return err
	}
	// A crash between these two writes leaves the same stable ID in both.
	err = queueEvent(c, name, pending[0])
	if errors.Is(err, local.ErrQueueFull) {
		return nil
	}
	if err != nil && !os.IsExist(err) {
		return err
	}
	if len(pending) == 1 {
		return os.Remove(path)
	}
	b, _ := json.Marshal(pending[1:])
	return local.Write(c, path, b, false)
}
