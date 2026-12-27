package server_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/auth"
)

// lastAudit is the id and the action of the newest row of the audit log (0 and "" when it is empty).
func (r *rig) lastAudit() (int64, string) {
	r.t.Helper()
	_, b := r.want(200, "GET", "/api/v1/audit?limit=1", r.admin, "")
	var got struct {
		Items []struct {
			ID     int64
			Action string
		}
	}
	if err := json.Unmarshal(b, &got); err != nil {
		r.t.Fatalf("%s: %v", b, err)
	}
	if len(got.Items) == 0 {
		return 0, ""
	}
	return got.Items[0].ID, got.Items[0].Action
}

// TestAPIDispatch sends each call of the API to its handler with a token that may do nothing: the handler refuses it and writes its own action in the audit log, so the action says which handler it was.
func TestAPIDispatch(t *testing.T) {
	r := newRig(t)
	low := r.token("reader", time.Hour, auth.Grant{Repositories: []string{"*"}, Actions: []string{auth.Read}})
	for _, c := range []struct {
		method, path string
		code         int
		action       string // the action that the refusal is audited as ("": nothing is audited)
	}{
		{"GET", "whoami", 200, ""},
		{"GET", "accounts", 403, "account.list"},
		{"POST", "accounts", 403, "account.create"},
		{"POST", "accounts/x/disable", 403, "account.disable"},
		{"POST", "accounts/x/enable", 403, "account.enable"},
		{"PUT", "accounts/x/password", 403, "password.set"},
		{"GET", "credentials/upstream/files", 404, ""},
		{"GET", "tokens", 403, "token.call"},
		{"DELETE", "tokens/abc", 403, "token.revoke"},
		{"GET", "audit", 403, "audit.read"},
		{"POST", "repositories/files/forget", 403, "forget"},
		{"GET", "repositories/files/cleanup", 403, "cleanup"},
		{"POST", "repositories/files/cleanup", 403, "cleanup"},
		{"GET", "browse", 200, ""},
		{"GET", "trash", 403, "trash.list"},
		{"POST", "trash/x/restore", 403, "trash.restore"},
		{"DELETE", "trash/x", 403, "trash.purge"},
		{"GET", "ldap/ca", 403, "ldap.ca.read"},
		{"GET", "settings", 403, "settings.read"},
		{"PUT", "ldap", 403, "settings.write"},
		{"DELETE", "ldap", 403, "settings.delete"},
		{"GET", "rights", 403, "settings.read"},
		{"GET", "ldap/x", 404, ""},      // not the certificates of the directory
		{"GET", "nothing", 404, ""},     // no such call
		{"POST", "whoami", 404, ""},     // the method is not the call's
		{"PUT", "settings", 405, ""},    // a list of settings is only read
		{"DELETE", "settings", 405, ""}, // nor deleted
	} {
		before, _ := r.lastAudit()
		r.want(c.code, c.method, "/api/v1/"+c.path, low, "")
		id, action := r.lastAudit()
		switch {
		case c.action == "" && id != before:
			t.Errorf("%s %s: audited as %q", c.method, c.path, action)
		case c.action != "" && (id == before || action != c.action):
			t.Errorf("%s %s: audited as %q, want %q", c.method, c.path, action, c.action)
		}
	}
	// no token: refused and counted, and the handler is not reached
	was := r.refuse.Value("unauthenticated")
	r.want(401, "GET", "/api/v1/accounts", "", "")
	if r.refuse.Value("unauthenticated") != was+1 {
		t.Error("a call with no token is not counted as refused")
	}
	// the calls that need no token are not handed to the check of a token
	for _, c := range []struct{ method, path string }{{"POST", "login"}, {"POST", "password"}, {"POST", "oidc/token"}} {
		code, _, b := r.do(c.method, "/api/v1/"+c.path, "", strings.NewReader("{}"))
		if code == 401 && strings.Contains(string(b), "a token or a password is needed") {
			t.Errorf("%s %s asked for a token: %s", c.method, c.path, b)
		}
	}
}
