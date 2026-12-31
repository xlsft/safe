package server

import (
	"strings"
	"testing"
)

func TestRejectResizedAttributes(t *testing.T) {
	for _, change := range []struct {
		name          string
		before, after int
	}{
		{"list grows", 0, 0},
		{"empty value grows", 0, 1},
		{"value shrinks", 1, 0},
	} {
		t.Run(change.name, func(t *testing.T) {
			const names = "user.test\x00"
			list := func(_ string, buf []byte) (int, error) {
				copy(buf, names)
				if change.name == "list grows" && buf != nil {
					return len(names) + 1, nil
				}
				return len(names), nil
			}
			get := func(_, _ string, buf []byte) (int, error) {
				// A zero-length read is another size query and may
				// return a positive size without ERANGE.
				if buf == nil {
					return change.before, nil
				}
				return change.after, nil
			}
			_, err := readAttrs("example", list, get)
			if err == nil || !strings.Contains(err.Error(), "example") {
				t.Fatalf("expected a capture error naming the changed file, got %v", err)
			}
		})
	}
}
