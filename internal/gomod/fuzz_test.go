package gomod

import (
	"strings"
	"testing"
)

// FuzzParse: an accepted address names a module whose path cannot leave the repository, and a version that is a version.
func FuzzParse(f *testing.F) {
	for _, p := range []string{"example.com/m/@v/list", "example.com/m/@latest", "example.com/m/@v/v1.2.3.info", "example.com/m/@v/v1.2.3.zip", "example.com/!m/@v/v1.0.0-rc.1+incompatible.mod", "a/../b/@v/list", "a/@v/@v/list", "", "/@v/list", "a/@v/v1.2.3.zip/"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		tg, ok := parse(p)
		if !ok {
			return
		}
		for _, e := range strings.Split(tg.module, "/") {
			if e == "" || e == "." || e == ".." || strings.Contains(e, "..") {
				t.Fatalf("%q gave the module %q", p, tg.module)
			}
		}
		if tg.version != "" {
			if u, ok := unescape(tg.version); !ok {
				t.Fatalf("%q gave the version %q that does not unescape", p, tg.version)
			} else if _, ok := parseSemver(u); !ok {
				t.Fatalf("%q gave the version %q that is not semver", p, u)
			}
		}
	})
}

func FuzzParseSemver(f *testing.F) {
	for _, v := range []string{"v1.2.3", "v0.0.0-20200101000000-abcdef", "v2.0.0+incompatible", "v01.2.3", "v1.2", "v99999999999999999999.0.0", ""} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if s, ok := parseSemver(v); ok && len(s.pre) == 0 && strings.Contains(v, "-") && !strings.HasSuffix(v, "+incompatible") {
			t.Fatalf("%q lost its pre-release part", v)
		}
	})
}
