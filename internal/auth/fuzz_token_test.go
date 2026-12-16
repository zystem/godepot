package auth

import (
	"strings"
	"testing"
)

// FuzzSplitToken: a token that is taken has the prefix, a 12-byte id and a secret of 20 bytes or more, and putting the parts together gives the token again.
func FuzzSplitToken(f *testing.F) {
	for _, s := range []string{"gd_a0b1775679ea_ARhvZfNvjPxBrHUJT1_eNYt9LfUJ8meDHWw4zDmD41E", "gd_short_x", "gd__", "", "gd_a0b1775679ea_" + strings.Repeat("x", 19), "xx_a0b1775679ea_" + strings.Repeat("x", 30)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		id, secret, ok := splitToken(s)
		if !ok {
			return
		}
		if len(id) != 12 || len(secret) < 20 || tokenPrefix+id+"_"+secret != s {
			t.Fatalf("%q gave %q and %q", s, id, secret)
		}
	})
}
