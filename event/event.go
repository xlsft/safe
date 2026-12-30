// Package event contains the redacted status contract for integrations.
package event

import "time"

type Event struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Source  string    `json:"source,omitempty"`
	Store   string    `json:"store,omitempty"`
	Run     string    `json:"run,omitempty"`
	Bytes   int64     `json:"bytes,omitempty"`
	Reason  string    `json:"reason,omitempty"`
}
