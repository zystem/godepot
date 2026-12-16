package settings_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/settings"
)

// FuzzParse: settings that are accepted can be written out and read again, and what is read is the same.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`{}`,
		`{"repositories":[{"name":"files","kind":"hosted","format":"raw"}]}`,
		`{"repositories":[{"name":"p","kind":"proxy","format":"raw","upstream":{"url":"https://example.com/"}}]}`,
		`{"server":{"token_max_days":30}}`,
		`{"repositories":[{"name":"g","kind":"group","format":"raw","members":["a"]}]}`,
		`{"x":1}`, `[]`, `{} {}`, ``,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		a, err := settings.Parse(strings.NewReader(s))
		if err != nil {
			return
		}
		out, err := json.Marshal(a)
		if err != nil {
			t.Fatalf("%q was accepted and cannot be written: %v", s, err)
		}
		b, err := settings.Parse(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("%q was accepted, written as %s, and then refused: %v", s, out, err)
		}
		again, _ := json.Marshal(b)
		if !bytes.Equal(out, again) {
			t.Fatalf("%q: written %s, read and written again %s", s, out, again)
		}
	})
}

// FuzzParseUsers: a users file that is accepted can be written out and read again.
func FuzzParseUsers(f *testing.F) {
	for _, s := range []string{"", "users: {}\n", "users:\n  ann:\n    password_hash: x\n", "groups:\n  g: {}\n", "a: 1\n", "---\n---\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		a, err := settings.ParseUsers(strings.NewReader(s))
		if err != nil {
			return
		}
		out, err := yamlOut(a)
		if err != nil {
			t.Fatalf("%q was accepted and cannot be written: %v", s, err)
		}
		if _, err := settings.ParseUsers(bytes.NewReader(out)); err != nil {
			t.Fatalf("%q was accepted, written as %q, and then refused: %v", s, out, err)
		}
	})
}
