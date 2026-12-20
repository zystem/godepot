package npm

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/settings"
)

func TestHostedRoute(t *testing.T) {
	type key struct{ kind, method string }
	allowed := map[key]hostedCall{
		{kPackument, "GET"}:  callDoc,
		{kPackument, "HEAD"}: callDoc,
		{kPackument, "PUT"}:  callPublish,
		{kRev, "PUT"}:        callPublishRev,
		{kRev, "DELETE"}:     callUnpublish,
		{kTarRev, "DELETE"}:  callUnpublish,
		{kTarball, "GET"}:    callTarball,
		{kTarball, "HEAD"}:   callTarball,
		{kTags, "GET"}:       callDoc,
		{kTags, "HEAD"}:      callDoc,
	}
	kinds := []string{kPackument, kTarball, kManifest, kCached, kTags, kRev, kTarRev, kPing, kWhoami, kUser, kOther, ""}
	methods := []string{"GET", "HEAD", "PUT", "DELETE", "POST", "PATCH", "OPTIONS", "get", ""}
	for _, k := range kinds {
		for _, m := range methods {
			want := callRefuse
			if c, ok := allowed[key{k, m}]; ok {
				want = c
			}
			if k == kTags && (m == "PUT" || m == "DELETE") {
				// a tag changes only at an address that names it
				if got := hostedRoute(target{kind: k, pkg: "p"}, m); got != callRefuse {
					t.Errorf("%s %s with no tag: %v", k, m, got)
				}
				if got := hostedRoute(target{kind: k, pkg: "p", file: "beta"}, m); got != callTag {
					t.Errorf("%s %s with a tag: %v", k, m, got)
				}
				continue
			}
			if got := hostedRoute(target{kind: k, pkg: "p", file: "beta"}, m); got != want {
				t.Errorf("%s %s: %v, want %v", k, m, got, want)
			}
		}
	}
}

// hosted gives each call to the handler that asks for the right of its own: a read for a document, a write for a publish and a tag, a delete for an unpublish.
func TestHostedDispatch(t *testing.T) {
	cases := []struct {
		method string
		t      target
		action string
	}{
		{"GET", target{kind: kPackument, pkg: "lib"}, auth.Read},
		{"GET", target{kind: kTags, pkg: "lib"}, auth.Read},
		{"PUT", target{kind: kPackument, pkg: "lib"}, auth.Write},
		{"PUT", target{kind: kRev, pkg: "lib", rev: "1-x"}, auth.Write},
		{"PUT", target{kind: kTags, pkg: "lib", file: "beta"}, auth.Write},
		{"DELETE", target{kind: kTags, pkg: "lib", file: "beta"}, auth.Write},
		{"DELETE", target{kind: kRev, pkg: "lib", rev: "1-x"}, auth.Delete},
		{"DELETE", target{kind: kTarRev, pkg: "lib", file: "lib-1.0.0.tgz", rev: "1-x"}, auth.Delete},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.t.kind, func(t *testing.T) {
			var action, pkg string
			q := format.Request{Repo: &settings.Repo{Name: "r"}, Principal: &auth.Principal{Account: "a", Token: "t"}, Authorize: func(w http.ResponseWriter, a, p string) bool {
				action, pkg = a, p
				w.WriteHeader(http.StatusForbidden)
				return false
			}}
			rec := httptest.NewRecorder()
			(&NPM{}).hosted(rec, httptest.NewRequest(c.method, "/", nil), q, c.t)
			if action != c.action || pkg != "lib" || rec.Code != http.StatusForbidden {
				t.Fatalf("%q %q %d", action, pkg, rec.Code)
			}
		})
	}
}

func TestHostedRefusesWhatItDoesNotDo(t *testing.T) {
	for _, c := range []struct {
		method string
		t      target
	}{
		{"POST", target{kind: kPackument, pkg: "lib"}},
		{"DELETE", target{kind: kPackument, pkg: "lib"}},
		{"GET", target{kind: kRev, pkg: "lib"}},
		{"PUT", target{kind: kTarball, pkg: "lib"}},
		{"PUT", target{kind: kTags, pkg: "lib"}},
	} {
		rec := httptest.NewRecorder()
		(&NPM{}).hosted(rec, httptest.NewRequest(c.method, "/", nil), format.Request{}, c.t)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD, PUT, DELETE" {
			t.Errorf("%s %s: %d %v", c.method, c.t.kind, rec.Code, rec.Header())
		}
	}
}
