package npm

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/settings"
)

func TestServeRoute(t *testing.T) {
	kinds := []string{kPackument, kTarball, kManifest, kCached, kTags, kRev, kTarRev, kPing, kWhoami, kUser, kOther, "unknown", ""}
	methods := []string{"GET", "HEAD", "PUT", "POST", "DELETE", "PATCH", "OPTIONS", ""}
	// what a proxy does for a read, by kind of address
	proxyRead := map[string]serveCall{kPackument: serveProxyDoc, kTags: serveProxyDoc, kTarball: serveProxyTarball}
	fixed := map[string]serveCall{kPing: servePing, kWhoami: serveWhoami, kUser: serveLogin, kOther: serveOther, kManifest: serveNotFound, kCached: serveNotFound}
	for _, k := range kinds {
		for _, m := range methods {
			for _, repo := range []string{"hosted", "proxy", "group", "raw", ""} {
				got := serveRoute(target{kind: k}, true, repo, m)
				want, isFixed := fixed[k]
				switch {
				case isFixed:
				case repo == "hosted":
					want = serveHosted
				case repo == "group":
					want = serveGroup
				case repo == "proxy" && m != "GET" && m != "HEAD":
					want = serveProxyReadOnly
				case repo == "proxy":
					if want = proxyRead[k]; want == serveNotFound { // not in the table: the zero value is serveNotFound
						want = serveProxyNotFound
					}
				default:
					want = serveNothing
				}
				if got != want {
					t.Errorf("%q in %q by %q: %v, want %v", k, repo, m, got, want)
				}
				if nf := serveRoute(target{kind: k}, false, repo, m); nf != serveNotFound {
					t.Errorf("an address that was not understood (%q in %q by %q): %v", k, repo, m, nf)
				}
			}
		}
	}
}

// TestServeWithoutADatabase is what Serve answers on its own: the answers that need no database, and the 405 of a proxy.
func TestServeWithoutADatabase(t *testing.T) {
	for _, c := range []struct {
		name      string
		path      string
		repo      string
		method    string
		anonymous bool
		code      int
		body      string
		allow     string
		asked     string
	}{
		{name: "ping", path: "-/ping", repo: "hosted", method: "GET", code: 200, body: "{}"},
		{name: "whoami of a person", path: "-/whoami", repo: "hosted", method: "GET", code: 200, body: `"username":"alice"`},
		{name: "whoami of nobody asks for a token", path: "-/whoami", repo: "hosted", method: "GET", anonymous: true, code: 401, asked: "write -/whoami"},
		{name: "audit and search are not built", path: "-/npm/v1/security/audits", repo: "hosted", method: "POST", code: 404, body: "audit and search are not built"},
		{name: "an address that is not one", path: "pkg/-/1.0.0.json", repo: "hosted", method: "GET", code: 404, body: "not an address of this repository"},
		{name: "a proxy is read-only", path: "pkg", repo: "proxy", method: "PUT", code: 405, allow: "GET, HEAD", body: "read-only"},
		{name: "a proxy has no other address", path: "pkg/-rev/1-abc", repo: "proxy", method: "GET", code: 404, body: "not an address of a proxy repository"},
		{name: "a tarball on the block list of a proxy is refused before anything is asked", path: "pkg/-/pkg-1.0.0.tgz", repo: "proxy", method: "GET", code: 403, body: "block list"},
		{name: "a repository of another kind answers nothing", path: "pkg", repo: "raw", method: "GET", code: 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			pr := &auth.Principal{Account: "alice"}
			if c.anonymous {
				pr = &auth.Principal{}
			}
			asked := ""
			repo := &settings.Repo{Name: "r", Kind: c.repo}
			if c.repo == "proxy" {
				repo.Upstream = &settings.Upstream{URL: "https://registry.example", Block: []string{"pkg@1.0.0"}}
			}
			q := format.Request{Repo: repo, Path: c.path, Principal: pr,
				Authorize: func(w http.ResponseWriter, a, p string) bool { asked = a + " " + p; w.WriteHeader(401); return false }}
			rec := httptest.NewRecorder()
			(&NPM{}).Serve(rec, httptest.NewRequest(c.method, "/repository/r/"+c.path, nil), q)
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) || rec.Header().Get("Allow") != c.allow || asked != c.asked {
				t.Errorf("%d %q allow=%q asked=%q", rec.Code, rec.Body.String(), rec.Header().Get("Allow"), asked)
			}
			if c.body == "" && rec.Body.Len() != 0 {
				t.Errorf("a body where there should be none: %q", rec.Body.String())
			}
		})
	}
}
