package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/settings"
)

func TestAPIRoute(t *testing.T) {
	const any = "*" // any method
	for _, c := range []struct {
		path    string
		methods string // the methods that take this address ("*": all of them)
		call    apiCall
	}{
		{"whoami", "GET", apiWhoami},
		{"accounts", any, apiAccounts},
		{"accounts/alice/disable", "POST", apiDisable},
		{"accounts/alice/enable", "POST", apiEnable},
		{"accounts/alice/password", any, apiSetPassword},
		{"credentials", any, apiCredentials},
		{"credentials/upstream/files", any, apiCredentials},
		{"tokens", any, apiTokens},
		{"tokens/abc", "DELETE", apiRevoke},
		{"audit", "GET", apiAudit},
		{"repositories/files/forget", "POST", apiForget},
		{"repositories/files/cleanup", "GET POST", apiCleanup},
		{"browse", any, apiBrowse},
		{"browse/files/a/b", any, apiBrowse},
		{"trash", "GET", apiTrashList},
		{"trash/x/restore", "POST", apiTrashRestore},
		{"trash/x", "DELETE", apiTrashPurge},
	} {
		for _, m := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "PATCH", ""} {
			want := apiUnknown
			if c.methods == any || strings.Contains(" "+c.methods+" ", " "+m+" ") && m != "" {
				want = c.call
			}
			if got := apiRoute(strings.Split(c.path, "/"), m); got != want {
				t.Errorf("%s %q: %v, want %v", m, c.path, got, want)
			}
		}
	}
	// what is not an address of the API
	for _, path := range []string{"", "nothing", "whoami/x", "accounts/alice", "accounts/a/b/disable", "accounts/alice/other", "tokens/a/b", "audit/x", "repositories", "repositories/files", "repositories/files/x",
		"repositories/files/forget/y", "trash/x/y", "trash/a/restore/z", "ldap", "settings"} {
		for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
			if got := apiRoute(strings.Split(path, "/"), m); got != apiUnknown {
				t.Errorf("%s %q: %v, want none", m, path, got)
			}
		}
	}
}

func TestConfigRoute(t *testing.T) {
	for _, c := range []struct {
		path             string
		list, kind, name string
		ok               bool
	}{
		{path: "settings", list: "settings", ok: true},
		{path: "rights", list: "rights", ok: true},
		{path: "repositories", list: "repositories", ok: true},
		{path: "repositories/files", kind: plural["repositories"], name: "files", ok: true},
		{path: "ldap", kind: "ldap", ok: true},
		{path: "server", kind: "server", ok: true},
		{path: "accounts/alice/rights", kind: settings.KindRights, name: settings.Subject("alice", ""), ok: true},
		{path: "groups/devs/rights", kind: settings.KindRights, name: settings.Subject("", "devs"), ok: true},
		{path: "groups/a/b/rights", kind: settings.KindRights, name: settings.Subject("", "a/b"), ok: true},
		{path: "accounts/a/b/rights"},
		{path: "groups/rights"},
		{path: "accounts/rights"},
		{path: "accounts/alice"},
		{path: "accounts"},
		{path: "nothing"},
		{path: "ldap/ca"},
		{path: "repositories/files/forget"},
		{path: "rights/x/y"},
	} {
		list, kind, name, ok := configRoute(strings.Split(c.path, "/"))
		if list != c.list || kind != c.kind || name != c.name || ok != c.ok {
			t.Errorf("%q: %q %q %q %v, want %q %q %q %v", c.path, list, kind, name, ok, c.list, c.kind, c.name, c.ok)
		}
	}
}

func TestConfigAction(t *testing.T) {
	for _, c := range []struct{ method, kind, want string }{
		{http.MethodGet, "", "settings.read"},
		{http.MethodGet, "ldap", "settings.read"},
		{http.MethodPut, "ldap", "settings.write"},
		{http.MethodPut, "", ""}, // a list is not written
		{http.MethodDelete, "ldap", "settings.delete"},
		{http.MethodDelete, "", ""},
		{http.MethodPost, "ldap", ""},
		{http.MethodHead, "ldap", ""},
		{"", "ldap", ""},
	} {
		if got := configAction(c.method, c.kind); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.method, c.kind, got, c.want)
		}
	}
}
