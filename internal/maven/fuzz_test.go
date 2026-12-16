package maven

import (
	"strings"
	"testing"
)

// FuzzParse: an address of a known shape names a group, an artifact, a version and a file that cannot leave the repository.
func FuzzParse(f *testing.F) {
	for _, p := range []string{"com/acme/app/1.0/app-1.0.jar", "com/acme/app/1.0/app-1.0.pom.sha1", "com/acme/app/maven-metadata.xml", "com/acme/app/1.0-SNAPSHOT/app-1.0-20200101.120000-1.jar", "com/acme/app/1.0-SNAPSHOT/maven-metadata.xml", "com/acme/app/1.0/app-1.0-sources.jar", "../x", "a/b", "", "com/acme/app/1.0/app-1.0.jar.sha1.sha1"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		tg := parse(p)
		if tg.kind == kOther {
			return
		}
		for _, s := range []string{tg.name, tg.group, tg.artifact, tg.version, tg.file} {
			for _, e := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' }) {
				if e == ".." || e == "." {
					t.Fatalf("%q gave %+v", p, tg)
				}
			}
		}
		if strings.Contains(tg.file, "/") || strings.Contains(tg.artifact, "/") || strings.Contains(tg.version, "/") {
			t.Fatalf("%q gave %+v", p, tg)
		}
	})
}
