package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/ldapauth"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/settings"
)

// queryDB answers each question by the words in its SQL, and writes down what it was sent.
type queryDB struct {
	answer func(sql string) meta.Rows
	stmts  []meta.Stmt
}

func (d *queryDB) Exec(_ context.Context, s ...meta.Stmt) ([]int64, error) {
	d.stmts = append(d.stmts, s...)
	return make([]int64, len(s)), nil
}

func (d *queryDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	return d.answer(s.SQL), nil
}

func (d *queryDB) audits() []meta.Stmt {
	var out []meta.Stmt
	for _, s := range d.stmts {
		if strings.Contains(s.SQL, "INSERT INTO audit") {
			out = append(out, s)
		}
	}
	return out
}

func principalServer(db meta.DB) (*Server, *metrics.Counter) {
	now := func() time.Time { return partsNow }
	refused := metrics.New().Counter("godepot_refused_total", "refusals", "reason")
	return &Server{Auth: &auth.Store{DB: db, Now: now, MaxLife: 24 * time.Hour}, Audit: &audit.Log{DB: db, Now: now}, Refused: refused}, refused
}

// a token of an account and the row that the database would answer for it
func principalToken(t *testing.T, source, groups string, dirAt int64) (string, func(string) meta.Rows) {
	t.Helper()
	made := &scriptDB{}
	a := &auth.Store{DB: made, Now: func() time.Time { return partsNow }, MaxLife: 24 * time.Hour}
	tok, _, err := a.CreateToken(context.Background(), "alice", []auth.Grant{{Repositories: []string{"*"}, Actions: []string{auth.Read}}}, time.Hour, "n")
	if err != nil {
		t.Fatal(err)
	}
	ins := made.stmts[1].Args // id, account, digest, scope, note, created_at, expires_at
	row := meta.Rows{{ins[2], ins[3], float64(partsNow.Unix() + 3600), nil, "alice", float64(0), float64(0), source, groups, float64(dirAt)}}
	return tok, func(sql string) meta.Rows {
		if strings.Contains(sql, "FROM tokens t JOIN accounts") {
			return row
		}
		if strings.Contains(sql, "source, dir_groups, dir_at FROM accounts") {
			return meta.Rows{{source, groups, float64(dirAt)}}
		}
		return nil
	}
}

// principalPassword is a database that knows the local account "alice" with a password, and no token.
func principalPassword(t *testing.T, pass string) *queryDB {
	t.Helper()
	old := auth.Rounds
	auth.Rounds = 1000
	t.Cleanup(func() { auth.Rounds = old })
	hash, err := auth.HashPassword(pass)
	if err != nil {
		t.Fatal(err)
	}
	return &queryDB{answer: func(sql string) meta.Rows {
		if strings.Contains(sql, "FROM accounts a LEFT JOIN login_state l") {
			return meta.Rows{{float64(0), float64(0), hash, "user", float64(0), float64(0), ""}} // admin, disabled, password, kind, fails, locked_until, source
		}
		return nil
	}}
}

func principalRequest(header string) (*httptest.ResponseRecorder, *http.Request) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.7:4000"
	if header != "" {
		r.Header.Set("Authorization", header)
	}
	return httptest.NewRecorder(), r
}

type refusalCase struct {
	name  string
	err   error
	ok    bool
	code  int
	audit bool
	body  string
}

func (c refusalCase) check(t *testing.T, rec *httptest.ResponseRecorder, db *queryDB, refused *metrics.Counter) {
	t.Helper()
	if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if c.audit != (len(db.audits()) == 1) || c.audit != (refused.Value("unauthenticated") == 1) {
		t.Fatalf("the audit rows %d, the count %d", len(db.audits()), refused.Value("unauthenticated"))
	}
	if c.code == 401 != strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic realm=") {
		t.Fatalf("%v", rec.Header())
	}
	if c.audit {
		a := db.audits()[0].Args // at, actor, token, remote, action, repo, path, result, detail
		if a[1] != "anonymous" || a[3] != "192.0.2.7" || a[4] != "auth" || a[7] != audit.Refused || a[8] != c.err.Error() {
			t.Fatalf("%v", a)
		}
	}
}

func TestCredentialsRefused(t *testing.T) {
	invalid := fmt.Errorf("%w: no token abc", auth.ErrInvalid)
	cases := []refusalCase{
		{"a token that is not good", invalid, true, 401, true, "a token or a password is needed"},
		{"a header that is not understood", errors.New("the Authorization header is not understood"), false, 401, true, "a token or a password is needed"},
		{"a bad token under a header that is not understood", invalid, false, 401, true, ""},
		{"the database failed", errors.New("boom"), true, 503, false, "the database is not available: try again"},
		{"the database failed, a header that is not understood", errors.New("boom"), false, 401, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := &queryDB{}
			s, refused := principalServer(db)
			rec, r := principalRequest("")
			s.credentialsRefused(rec, r, fail, c.err, c.ok)
			c.check(t, rec, db, refused)
		})
	}
}

type stopCase struct {
	name       string
	err        error
	stopped    bool
	code       int
	retryAfter string // "~90": about 90 seconds, as long as a lock lasts
	audit      bool
	count      string
}

func (c stopCase) check(t *testing.T, rec *httptest.ResponseRecorder, db *queryDB, refused *metrics.Counter) {
	t.Helper()
	if rec.Code != c.code {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	c.checkRetryAfter(t, rec.Header().Get("Retry-After"))
	if c.code == 200 && rec.Body.Len() != 0 {
		t.Fatalf("wrote %s", rec.Body)
	}
	c.checkWritten(t, db, refused)
}

// checkWritten looks at the audit row and the count of refusals.
func (c stopCase) checkWritten(t *testing.T, db *queryDB, refused *metrics.Counter) {
	t.Helper()
	if c.audit != (len(db.audits()) == 1) {
		t.Fatalf("the audit rows: %d", len(db.audits()))
	}
	if c.audit {
		a := db.audits()[0].Args
		if a[1] != "alice" || a[3] != "192.0.2.7" || a[4] != "login" || a[7] != audit.Refused || a[8] != "locked" {
			t.Fatalf("%v", a)
		}
	}
	for _, reason := range []string{"locked", "unauthenticated"} {
		want := int64(0)
		if reason == c.count {
			want = 1
		}
		if refused.Value(reason) != want {
			t.Fatalf("%s counted %d", reason, refused.Value(reason))
		}
	}
}

func (c stopCase) checkRetryAfter(t *testing.T, ra string) {
	t.Helper()
	if c.retryAfter == "~90" {
		if ra != "89" && ra != "90" {
			t.Fatalf("Retry-After %q", ra)
		}
	} else if ra != c.retryAfter {
		t.Fatalf("Retry-After %q, want %q", ra, c.retryAfter)
	}
}

func TestLoginStopped(t *testing.T) {
	cases := []stopCase{
		{"locked", &auth.LockedError{Until: time.Now().Add(90 * time.Second)}, true, 429, "~90", true, "locked"},
		{"locked, already ended", &auth.LockedError{Until: time.Now().Add(-time.Hour)}, true, 429, "1", true, "locked"},
		{"a flood from one address", errThrottled, true, 429, "5", false, ""},
		{"too many logins at once", auth.ErrBusy, true, 429, "5", false, ""},
		{"the directory is down", fmt.Errorf("wrapped: %w", ldapauth.ErrUnavailable), true, 503, "5", false, ""},
		{"a wrong password", fmt.Errorf("%w: wrong", auth.ErrInvalid), false, 200, "", false, ""},
		{"the database failed", errors.New("boom"), false, 200, "", false, ""},
		{"no error", nil, false, 200, "", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := &queryDB{}
			s, refused := principalServer(db)
			rec, r := principalRequest("")
			if got := s.loginStopped(rec, r, fail, "alice", c.err); got != c.stopped {
				t.Fatalf("stopped %v", got)
			}
			c.check(t, rec, db, refused)
		})
	}
}

func principalLDAP(t *testing.T) *settings.Settings {
	t.Helper()
	set, err := settings.Parse(strings.NewReader(`{"repositories": [{"name": "files", "format": "raw", "kind": "hosted"}], "ldap": {"url": "ldaps://127.0.0.1:1", "bind_dn": "cn=x", "user_base": "ou=x", "user_filter": "(uid={user})"}}`))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// bearerRun is what bearer gave and wrote.
type bearerRun struct {
	p       *auth.Principal
	stopped bool
	err     error
	rec     *httptest.ResponseRecorder
	db      *queryDB
}

// bearerOf runs bearer on a token of "alice" (a local account, or one of the directory kept at dirAt) with the settings given.
func bearerOf(t *testing.T, source string, dirAt int64, set *settings.Settings, tokenOf func(string) string) bearerRun {
	t.Helper()
	tok, answer := principalToken(t, source, `["g"]`, dirAt)
	db := &queryDB{answer: answer}
	s, _ := principalServer(db)
	if set != nil {
		s.Settings.Store(set)
	}
	rec, r := principalRequest("")
	p, stopped, err := s.bearer(rec, r, fail, tokenOf(tok))
	return bearerRun{p, stopped, err, rec, db}
}

func same(tok string) string { return tok }

func TestBearerOfALocalAccount(t *testing.T) {
	b := bearerOf(t, "", 0, nil, same)
	if b.err != nil || b.stopped || b.p == nil || b.p.Account != "alice" || b.p.Directory || b.rec.Body.Len() != 0 {
		t.Fatalf("%+v %v %v %s", b.p, b.stopped, b.err, b.rec.Body)
	}
}

func TestBearerOfATokenThatIsNotGood(t *testing.T) {
	b := bearerOf(t, "", 0, nil, func(string) string { return "gd_bogus" })
	if !errors.Is(b.err, auth.ErrInvalid) || b.stopped || b.p != nil || b.rec.Body.Len() != 0 {
		t.Fatalf("%+v %v %v %s", b.p, b.stopped, b.err, b.rec.Body)
	}
}

func TestBearerOfAPersonOfTheDirectoryKeptLately(t *testing.T) {
	b := bearerOf(t, auth.SourceLDAP, partsNow.Unix()-10, principalLDAP(t), same)
	if b.err != nil || b.stopped || b.p == nil || !b.p.Directory || len(b.p.Groups) != 1 || b.rec.Body.Len() != 0 || len(b.db.audits()) != 0 {
		t.Fatalf("%+v %v %v %s", b.p, b.stopped, b.err, b.rec.Body)
	}
}

func TestBearerOfAPersonOfTheDirectoryWhenItIsDown(t *testing.T) {
	b := bearerOf(t, auth.SourceLDAP, partsNow.Unix()-7200, principalLDAP(t), same)
	if !errors.Is(b.err, ldapauth.ErrUnavailable) || !b.stopped || b.p == nil || b.p.Account != "alice" {
		t.Fatalf("%+v %v %v", b.p, b.stopped, b.err)
	}
	if b.rec.Code != 503 || b.rec.Header().Get("Retry-After") != "5" || !strings.Contains(b.rec.Body.String(), "the directory cannot be asked") {
		t.Fatalf("%d %v %s", b.rec.Code, b.rec.Header(), b.rec.Body)
	}
	a := b.db.audits()
	if len(a) != 1 || a[0].Args[1] != "alice" || a[0].Args[4] != "directory" || a[0].Args[7] != audit.Refused {
		t.Fatalf("%v", a)
	}
}

func TestBearerOfAPersonOfTheDirectoryWhenTheSettingsNameNone(t *testing.T) {
	b := bearerOf(t, auth.SourceLDAP, partsNow.Unix()-10, nil, same)
	if !errors.Is(b.err, auth.ErrInvalid) || b.stopped || b.p == nil || b.rec.Body.Len() != 0 {
		t.Fatalf("%+v %v %v %s", b.p, b.stopped, b.err, b.rec.Body)
	}
}

// principal gives each header its answer and what is written down about it.
func TestPrincipalAnswers(t *testing.T) {
	good, answer := principalToken(t, "", "", 0)
	cases := []struct {
		name   string
		header string
		code   int // 0: a principal
		who    string
		audit  string // the action of the audit row; "" none
	}{
		{"no header: nobody, as the caller reads it", "", 0, "", ""},
		{"a good bearer token", "Bearer " + good, 0, "alice", ""},
		{"a bearer token that is not good", "Bearer gd_bogus", 401, "", "auth"},
		{"a bearer with no token", "Bearer", 401, "", "auth"},
		{"a scheme that is not known", "Digest abc", 401, "", "auth"},
		{"basic that is not base64", "Basic !!!", 401, "", "auth"},
		{"basic with no colon", "Basic bm9jb2xvbg==", 401, "", "auth"},
		{"a token as the password of basic, any name", "Basic " + basicOf("whatever", good), 0, "alice", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := &queryDB{answer: answer}
			s, _ := principalServer(db)
			rec, r := principalRequest(c.header)
			p := s.principal(rec, r, fail)
			if c.code == 0 {
				if p == nil || p.Account != c.who || rec.Code != 200 {
					t.Fatalf("%+v %d", p, rec.Code)
				}
			} else if p != nil || rec.Code != c.code {
				t.Fatalf("%+v %d", p, rec.Code)
			}
			a := db.audits()
			if c.audit == "" && len(a) != 0 || c.audit != "" && (len(a) != 1 || a[0].Args[4] != c.audit) {
				t.Fatalf("%v", a)
			}
		})
	}
}

func basicOf(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
}

func TestPrincipalOfAPassword(t *testing.T) {
	cases := []struct {
		name   string
		header string
		code   int
		audit  string
		who    string
	}{
		{"the password of an account", "Basic " + basicOf("alice", "a long good password"), 0, "", "alice"},
		{"a wrong password: the login is written, and then the refusal of the credentials", "Basic " + basicOf("alice", "a long wrong password"), 401, "login auth", ""},
		{"no user name: the password is taken as a token, and is not one", "Basic " + basicOf("", "a long good password"), 401, "auth", ""},
		{"a token-looking password with a name is a token, not a password", "Basic " + basicOf("alice", "gd_notatoken"), 401, "auth", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := principalPassword(t, "a long good password")
			s, _ := principalServer(db)
			rec, r := principalRequest(c.header)
			p := s.principal(rec, r, fail)
			if c.code == 0 && (p == nil || p.Account != c.who || rec.Code != 200) || c.code != 0 && (p != nil || rec.Code != c.code) {
				t.Fatalf("%+v %d %s", p, rec.Code, rec.Body)
			}
			var actions []string
			for _, a := range db.audits() {
				actions = append(actions, a.Args[4].(string))
			}
			if got := strings.Join(actions, " "); got != c.audit {
				t.Fatalf("the audit rows: %q, want %q", got, c.audit)
			}
		})
	}
}

// A person of the directory whose token cannot be taken: the caller gets no principal, and the answer is written once.
func TestPrincipalOfAPersonOfTheDirectory(t *testing.T) {
	set := principalLDAP(t)
	cases := []struct {
		name  string
		set   *settings.Settings
		dirAt int64
		code  int
		retry string
	}{
		{"kept lately: taken", set, partsNow.Unix() - 10, 0, ""},
		{"kept long ago and the directory is down", set, partsNow.Unix() - 7200, 503, "5"},
		{"the settings name no directory", nil, partsNow.Unix() - 10, 401, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tok, answer := principalToken(t, auth.SourceLDAP, `["g"]`, c.dirAt)
			s, _ := principalServer(&queryDB{answer: answer})
			if c.set != nil {
				s.Settings.Store(c.set)
			}
			rec, r := principalRequest("Bearer " + tok)
			p := s.principal(rec, r, fail)
			if c.code == 0 {
				if p == nil || p.Account != "alice" || rec.Body.Len() != 0 {
					t.Fatalf("%+v %d %s", p, rec.Code, rec.Body)
				}
				return
			}
			if p != nil || rec.Code != c.code || rec.Header().Get("Retry-After") != c.retry || strings.Count(rec.Body.String(), "error") != 1 {
				t.Fatalf("%+v %d %v %s", p, rec.Code, rec.Header(), rec.Body)
			}
		})
	}
}
