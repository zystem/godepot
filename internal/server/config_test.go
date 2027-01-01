package server_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/server"
	"github.com/zystem/godepot/internal/settings"
)

// configured is a rig whose settings are kept in the database and are none yet.
func configured(t *testing.T) *rig {
	r := newRig(t)
	r.srv.Config = &settings.Store{DB: r.db}
	if err := r.srv.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

// A server with nothing set up is set up by calls alone, and what is written is what is read.
// settingsRun carries what the steps of TestSettingsByAPI share.
type settingsRun struct {
	t       *testing.T
	r       *rig
	a       string // the token of the admin
	tok     string // the token of the account ci-build
	repo    string
	rights  string
	applied *settings.Settings
}

func TestSettingsByAPI(t *testing.T) {
	r := configured(t)
	x := &settingsRun{t: t, r: r, a: r.admin}
	r.srv.Applied = func(s *settings.Settings) { x.applied = s }
	x.repositories()
	x.rightsOfAccountsAndGroups()
	x.trusts()
	x.limits()
	x.refused()
	x.repositoriesThatStay()
}

func (x *settingsRun) repositories() {
	t, r, a := x.t, x.r, x.a
	_, b := r.want(200, "GET", "/api/v1/repositories", a, "")
	if strings.TrimSpace(string(b)) != `{"items":[]}` {
		t.Fatalf("%s", b)
	}
	r.want(404, "GET", "/repository/files/x", a, "")
	x.repo = `{"name":"files","format":"raw","kind":"hosted"}`
	repo := x.repo
	r.want(200, "PUT", "/api/v1/repositories/files", a, repo)
	r.want(200, "PUT", "/api/v1/repositories/files", a, repo) // the same write twice
	_, b = r.want(200, "GET", "/api/v1/repositories/files", a, "")
	if strings.TrimSpace(string(b)) != repo {
		t.Fatalf("read back: %s", b)
	}
	r.want(404, "GET", "/repository/files/x", a, "") // the repository is there; the file is not
	if x.applied == nil || x.applied.Repo("files") == nil {
		t.Fatal("the change was not taken into use")
	}
}

// rights of an account and of a group
func (x *settingsRun) rightsOfAccountsAndGroups() {
	t, r, a := x.t, x.r, x.a
	x.tok = r.token("ci-build", time.Hour, auth.Grant{Repositories: []string{"*"}, Actions: []string{auth.Read, auth.Write, auth.Delete}})
	tok := x.tok
	r.want(403, "PUT", "/repository/files/a.txt", tok, "x")
	x.rights = `{"rights":[{"repositories":["files"],"actions":["read","write","delete"]}]}`
	rights := x.rights
	if _, b := r.want(200, "PUT", "/api/v1/accounts/ci-build/rights", a, rights); strings.TrimSpace(string(b)) != rights {
		t.Fatalf("the answer: %s", b)
	}
	r.want(201, "PUT", "/repository/files/a.txt", tok, "x")
	_, b := r.want(200, "GET", "/api/v1/accounts/ci-build/rights", a, "")
	if !strings.Contains(string(b), `"write"`) {
		t.Fatalf("%s", b)
	}
	r.want(400, "PUT", "/api/v1/groups/Domain%20Users/rights", a, rights) // no directory yet
	r.want(200, "PUT", "/api/v1/ldap", a, `{"url":"ldaps://dc.example.com:636","bind_dn":"cn=bind","user_base":"dc=x","user_filter":"(uid={user})","group_base":"dc=x"}`)
	r.want(200, "PUT", "/api/v1/groups/Domain%20Users/rights", a, rights)
	r.want(200, "PUT", "/api/v1/groups/a/b/rights", a, rights)
	_, b = r.want(200, "GET", "/api/v1/rights", a, "")
	for _, want := range []string{`"account":"ci-build"`, `"group":"Domain Users"`, `"group":"a/b"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("no %s in %s", want, b)
		}
	}
	r.want(409, "DELETE", "/api/v1/ldap", a, "") // the grants of groups need it
	r.want(204, "DELETE", "/api/v1/groups/Domain%20Users/rights", a, "")
	r.want(204, "DELETE", "/api/v1/groups/a/b/rights", a, "")
	r.want(204, "DELETE", "/api/v1/ldap", a, "")
	r.want(404, "GET", "/api/v1/ldap", a, "")
	r.want(404, "DELETE", "/api/v1/ldap", a, "")
}

// a trust needs its issuer, and an issuer that a trust needs stays
func (x *settingsRun) trusts() {
	r, a := x.r, x.a
	trust := `{"issuer":"gh","account":"ci-build","claims":{"repository":"corp/app"}}`
	r.want(400, "PUT", "/api/v1/trusts/app", a, trust)
	r.want(200, "PUT", "/api/v1/issuers/gh", a, `{"url":"https://token.example.com","audience":"godepot"}`)
	r.want(200, "PUT", "/api/v1/trusts/app", a, trust)
	r.want(200, "GET", "/api/v1/trusts/app", a, "")
	r.want(200, "GET", "/api/v1/issuers", a, "")
	r.want(200, "GET", "/api/v1/trusts", a, "")
	r.want(409, "DELETE", "/api/v1/issuers/gh", a, "")
	r.want(204, "DELETE", "/api/v1/trusts/app", a, "")
	r.want(204, "DELETE", "/api/v1/issuers/gh", a, "")
}

// the limits of the server
func (x *settingsRun) limits() {
	t, r, a := x.t, x.r, x.a
	_, b := r.want(200, "GET", "/api/v1/server", a, "")
	if strings.TrimSpace(string(b)) != `{}` {
		t.Fatalf("%s", b)
	}
	r.want(400, "PUT", "/api/v1/server", a, `{"max_downloads":0}`)
	r.want(200, "PUT", "/api/v1/server", a, `{"max_downloads":3,"trash_days":0}`)
	if l := r.srv.Settings.Load().Limits(); l.Downloads() != 3 || l.Trash() != 0 || l.TokenMaxLife().Hours() != 90*24 || l.Rate() != 8192 || l.CleanupEvery().Hours() != 1 {
		t.Fatalf("%+v", l)
	}
}

// what is refused
func (x *settingsRun) refused() {
	t, r, a, tok, repo := x.t, x.r, x.a, x.tok, x.repo
	r.want(400, "PUT", "/api/v1/repositories/files", a, `{"name":"other","format":"raw","kind":"hosted"}`)
	r.want(400, "PUT", "/api/v1/repositories/Bad%20Name", a, `{"format":"raw","kind":"hosted"}`)
	r.want(400, "PUT", "/api/v1/repositories/x", a, `{"format":"raw","kind":"hosted","nonsense":1}`)
	r.want(409, "PUT", "/api/v1/repositories/files", a, `{"format":"oci","kind":"hosted"}`)
	r.want(400, "PUT", "/api/v1/accounts/ci-build/rights", a, `{"rights":[]}`)
	for _, up := range []string{
		`{"format":"raw","kind":"proxy","upstream":{"url":"https://up.example","username":"u","password_env":"GODEPOT_BLOBGATE_SECRET"}}`,
		`{"format":"raw","kind":"proxy","upstream":{"url":"https://up.example","token_env":"HOME"}}`,
	} {
		if _, b := r.want(400, "PUT", "/api/v1/repositories/up", a, up); !strings.Contains(string(b), settings.EnvPrefix) {
			t.Fatalf("%s", b)
		}
	}
	r.want(400, "PUT", "/api/v1/ldap", a, `{"url":"ldaps://dc.example.com","bind_dn":"cn=bind","user_base":"dc=x","user_filter":"(uid={user})","ca_file":"/etc/passwd"}`)
	r.want(405, "POST", "/api/v1/repositories/files", a, repo)
	r.want(405, "PUT", "/api/v1/repositories", a, repo)
	r.want(403, "PUT", "/api/v1/repositories/mine", tok, repo)
	r.want(403, "GET", "/api/v1/settings", tok, "")
	r.want(403, "DELETE", "/api/v1/repositories/files", tok, "")
}

// a repository that a group needs, or that holds something, stays
func (x *settingsRun) repositoriesThatStay() {
	t, r, a := x.t, x.r, x.a
	r.want(200, "PUT", "/api/v1/repositories/empty", a, `{"format":"raw","kind":"hosted"}`)
	r.want(200, "PUT", "/api/v1/repositories/all", a, `{"format":"raw","kind":"group","members":["empty","files"]}`)
	r.want(409, "DELETE", "/api/v1/repositories/empty", a, "")
	r.want(204, "DELETE", "/api/v1/repositories/all", a, "")
	r.want(204, "DELETE", "/api/v1/repositories/empty", a, "")
	r.want(404, "DELETE", "/api/v1/repositories/empty", a, "")
	if _, b := r.want(409, "DELETE", "/api/v1/repositories/files", a, ""); !strings.Contains(string(b), "not empty") {
		t.Fatalf("%s", b)
	}
	if len(r.auditRows("settings.write")) == 0 || len(r.auditRows("settings.delete")) == 0 {
		t.Fatal("no audit lines")
	}
}

// Another replica sees a change when it reads again, and changes made at once are all kept.
func TestSettingsOfSeveralReplicas(t *testing.T) {
	r := configured(t)
	ctx := context.Background()
	other := &server.Server{Config: &settings.Store{DB: r.db}}
	if err := other.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.srv.Config.Set(ctx, settings.KindRepository, name, &settings.Repo{Name: name, Format: "raw", Kind: "hosted"}, "test"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(other.Settings.Load().Repositories) != 0 {
		t.Fatal("read before it was asked to")
	}
	if err := other.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(other.Settings.Load().Repositories); n != 6 {
		t.Fatalf("%d of 6", n)
	}
}
