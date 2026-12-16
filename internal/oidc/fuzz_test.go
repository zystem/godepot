package oidc_test

import (
	"testing"

	"github.com/zystem/godepot/internal/oidc"
)

// FuzzPeek: the token of a CI job is read before anything about it is checked, so it must never panic, and a name it gives is not empty.
func FuzzPeek(f *testing.F) {
	for _, s := range []string{
		"eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJodHRwczovL2V4YW1wbGUifQ.c2ln",
		"a.b.c", "..", "", "e30.e30.", "eyJhIjoxfQ.eyJpc3MiOiIifQ.AA",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if iss, err := oidc.Peek(s); err == nil && iss == "" {
			t.Fatalf("%q gave no issuer and no error", s)
		}
	})
}
