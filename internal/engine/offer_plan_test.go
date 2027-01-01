package engine

import (
	"testing"

	"github.com/xlsft/safe/config"
)

func TestForwardOfferOwnsRetention(t *testing.T) {
	src := config.Source{Server: &config.Server{Local: true, Root: "/"}, Keep: map[string]int{"daily": 7}}
	first := offer("system", "run", src)
	first.Keep["daily"] = 0
	if next := offer("system", "another", src); next.Keep["daily"] != 7 {
		t.Fatal("mutating a forwarded offer changed retention on the active plan")
	}
}
