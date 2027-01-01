package repository

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReceiptCoverage(t *testing.T) {
	now := time.Now().UTC()
	for _, held := range []time.Time{{}, now.Add(-time.Minute), now.Add(time.Minute)} {
		s := Snapshot{Completed: now, HeldAt: held}
		data, err := json.Marshal(s)
		must(t, err)
		var decoded Snapshot
		must(t, json.Unmarshal(data, &decoded))
		want := now
		if !held.IsZero() && held.Before(now) {
			want = held
		}
		if !decoded.Covered().Equal(want) || !decoded.Completed.Equal(now) {
			t.Fatal(decoded, want)
		}
	}
}
