package upstream

import (
	"strings"
	"testing"
)

// FuzzParseParams: the challenge of an upstream is the upstream's own text; it must never panic, and every key is lower case.
func FuzzParseParams(f *testing.F) {
	for _, s := range []string{`realm="https://auth.example/token",service="registry",scope="repository:a/b:pull"`, `a=b, c="d"`, `a="b`, `=`, ``, `,,,`, `A="1", a="2"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for k := range parseParams(s) {
			if k != strings.ToLower(k) {
				t.Fatalf("key %q", k)
			}
		}
	})
}
