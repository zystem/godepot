package gomod

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// zipOf makes a zip from "name=content" entries; a name that ends in "/" is a directory.
func zipOf(t *testing.T, entries ...string) *zip.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		n, c, _ := strings.Cut(e, "=")
		f, err := w.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return zr
}

func TestCheckFiles(t *testing.T) {
	good := "m@v1/go.mod=module m\n"
	for _, c := range []struct {
		name    string
		entries []string
		want    string // a word of the error, "" for none
	}{
		{"good", []string{good, "m@v1/a.go=x", "m@v1/d/"}, ""},
		{"outside the prefix", []string{good, "x/a.go=x"}, "is not under"},
		{"backslash", []string{good, "m@v1/a\\b"}, "is not allowed"},
		{"empty part", []string{good, "m@v1/a//b"}, "is not allowed"},
		{"twice", []string{good, good}, "twice"},
		{"dot dot", []string{good, "m@v1/a/../b"}, "has a \"..\" part"},
		{"dot", []string{good, "m@v1/./b"}, "has a \".\" part"},
		{"no go.mod", []string{"m@v1/a.go=x"}, "no go.mod"},
		{"go.mod in a directory only", []string{"m@v1/sub/go.mod=module m"}, "no go.mod"},
		{"other module", []string{"m@v1/go.mod=module x\n"}, "names the module"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := checkFiles(zipOf(t, c.entries...), "m", "v1")
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.want == "" && string(b) != "module m\n":
				t.Fatalf("go.mod %q", b)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("error %v, want one with %q", err, c.want)
			}
		})
	}
}
