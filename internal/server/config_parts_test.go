package server_test

import (
	"context"
	"encoding/json"
	"github.com/zystem/godepot/internal/auth"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/settings"
)

// What another replica wrote a moment ago is read by a read here too, and not what was loaded before.
func TestSettingsReadSeesAnotherReplica(t *testing.T) {
	r := configured(t)
	other := &settings.Store{DB: r.db}
	if err := other.Set(context.Background(), settings.KindRepository, "elsewhere", &settings.Repo{Name: "elsewhere", Format: "raw", Kind: "hosted"}, "another replica"); err != nil {
		t.Fatal(err)
	}
	if _, b := r.want(200, "GET", "/api/v1/repositories/elsewhere", r.admin, ""); !strings.Contains(string(b), `"name":"elsewhere"`) {
		t.Fatalf("%s", b)
	}
	if _, b := r.want(200, "GET", "/api/v1/repositories", r.admin, ""); !strings.Contains(string(b), `"elsewhere"`) {
		t.Fatalf("%s", b)
	}
}

// The rights of an account that the users file names are changed in the file, and a thing of another kind that has the same name is not stopped by it.
func TestSettingsAndTheUsersFile(t *testing.T) {
	r := configured(t)
	u, err := settings.ParseUsers(strings.NewReader("users:\n  ci-build:\n    robot: true\ngroups:\n  devs:\n    rights:\n      - repositories: ['*']\n        actions: [read]\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.srv.SetUsers(u)
	rights := `{"rights":[{"repositories":["*"],"actions":["read"]}]}`
	r.want(409, "PUT", "/api/v1/accounts/ci-build/rights", r.admin, rights)
	r.want(409, "DELETE", "/api/v1/accounts/ci-build/rights", r.admin, "")
	r.want(409, "PUT", "/api/v1/groups/devs/rights", r.admin, rights)
	r.want(200, "PUT", "/api/v1/accounts/reader/rights", r.admin, rights)
	// a repository, an issuer or a trust may have the name of an account of the file
	r.want(200, "PUT", "/api/v1/repositories/ci-build", r.admin, `{"name":"ci-build","format":"raw","kind":"hosted"}`)
	r.want(200, "PUT", "/api/v1/repositories/devs", r.admin, `{"name":"devs","format":"raw","kind":"hosted"}`)
}

// A call that the settings do not take is answered once: the refusal of a caller that may not is the whole answer.
func TestSettingsRefusalIsTheWholeAnswer(t *testing.T) {
	r := configured(t)
	low := r.token("reader", 3600e9, readScope())
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/v1/repositories/files", `{"name":"files","format":"raw","kind":"hosted"}`},
		{"DELETE", "/api/v1/repositories/files", ""},
		{"GET", "/api/v1/repositories", ""},
	} {
		_, b := r.want(403, c.method, c.path, low, c.body)
		dec := json.NewDecoder(strings.NewReader(string(b)))
		var first any
		if err := dec.Decode(&first); err != nil || dec.More() {
			t.Errorf("%s %s: more than one answer in %s", c.method, c.path, b)
		}
	}
}

func readScope() auth.Grant {
	return auth.Grant{Repositories: []string{"*"}, Actions: []string{auth.Read}}
}
