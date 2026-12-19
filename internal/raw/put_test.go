package raw

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/settings"
)

func TestPutHeaders(t *testing.T) {
	hello := "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	for _, c := range []struct {
		name string
		set  map[string]string
		want string
		why  string
		prop string
	}{
		{"nothing", nil, "", "", ""},
		{"a sum in capitals is read in small letters", map[string]string{"X-Checksum-Sha256": strings.ToUpper(hello)}, hello, "", ""},
		{"a sum that is not a SHA-256", map[string]string{"X-Checksum-Sha256": "abc"}, "", "X-Checksum-Sha256 is not a SHA-256 in hex", ""},
		{"a property", map[string]string{propHeader + "k": "v"}, "", "", "v"},
		{"a bad property name", map[string]string{propHeader + "Bad Key": "v"}, "", "the property name", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("PUT", "/x", nil)
			for k, v := range c.set {
				r.Header.Set(k, v)
			}
			props, want, why := putHeaders(r)
			if want != c.want || !strings.HasPrefix(why, c.why) || (c.why != "" && why == "") || props["k"] != c.prop {
				t.Fatalf("%v %q %q", props, want, why)
			}
		})
	}
}

// a handler that only builds statements: no database is asked
func statementsOf(h *Raw, q format.Request, path string, old *asset) []string {
	up := &blob.Upload{ID: "u", Digest: strings.Repeat("a", 64), Size: 5}
	stmts, _ := h.commitStatements(q, path, up, "text/plain", `{"k":"v"}`, old)
	var out []string
	for _, s := range stmts {
		out = append(out, s.SQL)
	}
	return out
}

func TestCommitStatements(t *testing.T) {
	h := &Raw{Blobs: &blob.Layer{}, Audit: &audit.Log{}, Now: func() time.Time { return time.Unix(70, 0) }}
	repo := &settings.Repo{Name: "r", QuotaBytes: 100, QuotaComponents: 3}
	q := format.Request{Repo: repo}
	has := func(list []string, part string) bool {
		for _, s := range list {
			if strings.Contains(s, part) {
				return true
			}
		}
		return false
	}
	fresh := statementsOf(h, q, "a/b", nil)
	for _, want := range []string{"INSERT INTO components", "INSERT INTO assets", "(SELECT COUNT(*) FROM components", "(SELECT COALESCE(SUM(size), 0) FROM assets", "DELETE FROM uploads"} {
		if !has(fresh, want) {
			t.Errorf("a new file has no %q: %q", want, fresh)
		}
	}
	if has(fresh, "DELETE FROM assets") || has(fresh, "UPDATE components") {
		t.Errorf("a new file replaces nothing: %q", fresh)
	}
}

func TestCommitStatementsOfAReplacement(t *testing.T) {
	h := &Raw{Blobs: &blob.Layer{}, Audit: &audit.Log{}, Now: func() time.Time { return time.Unix(70, 0) }}
	q := format.Request{Repo: &settings.Repo{Name: "r", QuotaBytes: 100, QuotaComponents: 3}}
	has := func(list []string, part string) bool {
		for _, s := range list {
			if strings.Contains(s, part) {
				return true
			}
		}
		return false
	}
	replaced := statementsOf(h, q, "a/b", &asset{id: "old", component: "comp", digest: strings.Repeat("b", 64), size: 4})
	for _, want := range []string{"DELETE FROM assets WHERE id", "UPDATE components SET props", "INSERT INTO assets"} {
		if !has(replaced, want) {
			t.Errorf("a replacement has no %q: %q", want, replaced)
		}
	}
	up := &blob.Upload{ID: "u", Digest: strings.Repeat("a", 64), Size: 5}
	stmts, _ := h.commitStatements(q, "a/b", up, "text/plain", `{"k":"v"}`, &asset{id: "old", component: "comp", digest: strings.Repeat("b", 64), size: 4})
	for _, s := range stmts {
		if strings.HasPrefix(s.SQL, "UPDATE components SET props") && (s.Args[0] != `{"k":"v"}` || s.Args[3] != "comp") {
			t.Errorf("the component of the old file gets the new properties: %v", s.Args)
		}
	}
	if has(replaced, "INSERT INTO components") || has(replaced, "(SELECT COUNT(*) FROM components") {
		t.Errorf("a replacement makes no component and does not count them: %q", replaced)
	}
}

func TestCommitStatementsWithNoQuota(t *testing.T) {
	h := &Raw{Blobs: &blob.Layer{}, Audit: &audit.Log{}, Now: func() time.Time { return time.Unix(70, 0) }}
	q := format.Request{Repo: &settings.Repo{Name: "r"}}
	free := statementsOf(h, q, "a/b", nil)
	for _, s := range free {
		if strings.Contains(s, "WHERE (SELECT") {
			t.Errorf("with no quota nothing is counted: %q", free)
		}
	}
}

var _ = http.StatusOK
