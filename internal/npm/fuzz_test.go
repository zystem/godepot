package npm

import (
	"strings"
	"testing"
)

// FuzzParse: an accepted address names a package and a file that cannot leave the repository.
func FuzzParse(f *testing.F) {
	for _, p := range []string{"left-pad", "@scope/name", "left-pad/-/left-pad-1.0.0.tgz", "@s/n/-/n-1.0.0.tgz", "-/ping", "-/whoami", "-/user/org.couchdb.user:x", "-/index/left-pad.json", "-/package/left-pad/dist-tags/latest", "../x", "a/../b", "", "/", "@s"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		tg, ok := parse(p)
		if !ok {
			return
		}
		for _, s := range []string{tg.pkg, tg.file, tg.rev} {
			for _, e := range strings.Split(s, "/") {
				if e == ".." || e == "." {
					t.Fatalf("%q gave %+v", p, tg)
				}
			}
		}
	})
}
