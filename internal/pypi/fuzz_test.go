package pypi

import (
	"strings"
	"testing"
)

// FuzzParse: an accepted address does not reach out of the repository, and an accepted file name gives a project that is already normal.
func FuzzParse(f *testing.F) {
	for _, p := range []string{"simple", "simple/", "simple/requests/", "simple/Requests", "packages/requests-2.0.0-py3-none-any.whl", "packages/x-1.0.tar.gz", "legacy/", "../x", "simple/../x", ""} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		tg, ok := parse(p)
		if !ok {
			return
		}
		for _, s := range []string{tg.project, tg.filename} {
			if strings.Contains(s, "/") || s == ".." {
				t.Fatalf("%q gave %+v", p, tg)
			}
		}
	})
}

func FuzzParseFilename(f *testing.F) {
	for _, n := range []string{"requests-2.0.0-py3-none-any.whl", "My_Pkg-1.0-1-py3-none-any.whl", "x-1.0.tar.gz", "x-1.0.zip", "x.whl", "-1.0.zip", "a-.zip", ""} {
		f.Add(n)
	}
	f.Fuzz(func(t *testing.T, n string) {
		fl, ok := parseFilename(n)
		if !ok {
			return
		}
		if fl.project == "" || fl.version == "" || normalize(fl.project) != fl.project || strings.Contains(n, "/") {
			t.Fatalf("%q gave %+v", n, fl)
		}
	})
}

// FuzzParseHeaders: the METADATA of an uploaded file is the uploader's; every key is lower case and has no space around it (a key is only looked up by the fixed names of the fields).
func FuzzParseHeaders(f *testing.F) {
	for _, b := range []string{"Name: x\nVersion: 1.0\n\nbody", "Name: x\r\nName: y\r\n", " folded: x\n", "no colon\n", ""} {
		f.Add([]byte(b))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		for k := range parseHeaders(b) {
			if k != strings.ToLower(k) || k != strings.TrimSpace(k) {
				t.Fatalf("key %q", k)
			}
		}
	})
}
