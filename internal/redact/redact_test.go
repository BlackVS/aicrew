package redact

import (
	"strings"
	"testing"
)

// The exact secrets are removed whatever their shape; the shapes are
// removed whatever the exact list.
func TestText(t *testing.T) {
	got := Text("a plainsecret, ghs_abcdefgh123 and eyJa.b.c, and plainsecretX", "plainsecret", "")
	for _, s := range []string{"plainsecret", "ghs_abcdefgh123", "eyJa.b.c"} {
		if strings.Contains(got, s) {
			t.Fatalf("%q left in %q", s, got)
		}
	}
	if Text("no secret here") != "no secret here" {
		t.Fatal("plain text changed")
	}
}
