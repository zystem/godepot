package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/seal"
)

func TestCredentialCall(t *testing.T) {
	cases := []struct{ name, method, allow, action string }{
		{"", "GET", "GET", "credential.list"},
		{"", "PUT", "GET", "credential.list"},
		{"", "DELETE", "GET", "credential.list"},
		{"ldap", "PUT", "PUT, DELETE", "credential.set"},
		{"ldap", "GET", "PUT, DELETE", "credential.set"},
		{"upstream/hub", "DELETE", "PUT, DELETE", "credential.delete"},
		{"upstream/hub", "POST", "PUT, DELETE", "credential.set"},
	}
	for _, c := range cases {
		allow, action := credentialCall(c.name, c.method)
		if allow != c.allow || action != c.action {
			t.Errorf("%q %s: %q %q", c.name, c.method, allow, action)
		}
	}
}

func TestSecretBody(t *testing.T) {
	big := strings.Repeat("x", maxCredential)
	cases := []struct {
		name, body string
		want       string // "" when refused
	}{
		{"one line", "secret", "secret"},
		{"the line breaks at the end are taken off", "secret\r\n\n", "secret"},
		{"spaces are kept", " a b ", " a b "},
		{"the largest", big, big},
		{"one byte too many", big + "x", ""},
		{"empty", "", ""},
		{"only line breaks", "\r\n", ""},
		{"two lines", "a\nb", ""},
		{"a carriage return inside", "a\rb", ""},
		{"a zero byte", "a\x00b", ""},
		{"the largest with a line break is within the limit of the value, not of the body", big + "\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			got, ok := secretBody(rec, httptest.NewRequest("PUT", "/", strings.NewReader(c.body)))
			if c.want == "" {
				if ok || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "one line of at most 8 KiB") {
					t.Fatalf("%v %d %s", ok, rec.Code, rec.Body)
				}
				return
			}
			if !ok || got != c.want || rec.Body.Len() != 0 {
				t.Fatalf("%v %d", ok, len(got))
			}
		})
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("broken") }

func TestSecretBodyThatCannotBeRead(t *testing.T) {
	rec := httptest.NewRecorder()
	if _, ok := secretBody(rec, httptest.NewRequest("PUT", "/", failingBody{})); ok || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "cannot be read") {
		t.Fatalf("%v %d %s", ok, rec.Code, rec.Body)
	}
}

func TestSetFailed(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string // the code of a problem; "" when the answer has none
		text string
	}{
		{"an old seal key", seal.ErrWrongKey, "", "old seal key: restart it"},
		{"an old seal key, wrapped", fmt.Errorf("x: %w", seal.ErrWrongKey), "", "old seal key"},
		{"hsmgate cannot be asked", seal.ErrUnavailable, "seal_unavailable", "the password was not changed; try again"},
		{"hsmgate cannot be asked, wrapped", fmt.Errorf("%w: busy", seal.ErrUnavailable), "seal_unavailable", "busy"},
		{"the database", errors.New("rqlite: gone"), "", "the database is not available: try again"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			setFailed(rec, c.err)
			body := rec.Body.String()
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, c.text) || strings.Contains(body, `"seal_unavailable"`) != (c.code != "") {
				t.Fatalf("%d %s", rec.Code, body)
			}
			if strings.Contains(body, "gone") {
				t.Fatalf("what the database said is not told: %s", body)
			}
		})
	}
}
