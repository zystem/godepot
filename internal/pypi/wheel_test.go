package pypi

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// wheelOf makes a zip from "name=content" entries.
func wheelOf(t *testing.T, entries ...string) *zip.Reader {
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

func TestReadWheelMetadata(t *testing.T) {
	const good = "a-1.dist-info/METADATA=Name: a\n"
	for _, c := range []struct {
		name    string
		entries []string
		want    string // a word of the error, "" for none
	}{
		{"good", []string{good, "a/__init__.py=x", "a-1.dist-info/WHEEL=y"}, ""},
		{"no METADATA", []string{"a-1.dist-info/WHEEL=y"}, "has no <name>-<version>.dist-info/METADATA"},
		{"METADATA outside a dist-info", []string{"a/METADATA=x"}, "has no <name>"},
		{"two METADATA", []string{good, "b-1.dist-info/METADATA=y"}, "more than one METADATA"},
		{"dot dot", []string{good, "../evil"}, "is not allowed in a wheel"},
		{"absolute", []string{good, "/evil"}, "is not allowed in a wheel"},
		{"backslash", []string{good, "a\\b"}, "is not allowed in a wheel"},
		{"too large", []string{"a-1.dist-info/METADATA=" + strings.Repeat("x", maxMetadata+1)}, "too large"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := readWheelMetadata(wheelOf(t, c.entries...))
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.want == "" && string(b) != "Name: a\n":
				t.Fatalf("METADATA %q", b)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("error %v, want one with %q", err, c.want)
			}
		})
	}
}
