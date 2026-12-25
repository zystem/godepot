package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/ldapauth"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/testutil"
)

const (
	chkSvc   = "cn=svc,dc=test"
	chkAlice = "cn=alice,dc=test"
)

// chkDB is a made-up database for the check of a password: it answers by the words in the SQL, writes down every query and statement, and fails the ones that hold a given word.
type chkDB struct {
	state      []any // the row of DirectoryState: source, disabled, fails, locked_until (source nil: no such account)
	kept       bool  // the database has what is kept of the person (Directory)
	failQuery  string
	failExec   string
	queries    []string
	statements []string
}

func (d *chkDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.queries = append(d.queries, s.SQL)
	if d.failQuery != "" && strings.Contains(s.SQL, d.failQuery) {
		return nil, &meta.Unavailable{Msg: "down"}
	}
	switch {
	case strings.HasPrefix(s.SQL, "SELECT a.source, a.disabled"):
		return meta.Rows{d.state}, nil
	case strings.HasPrefix(s.SQL, "SELECT source, dir_groups, dir_at FROM accounts") && d.kept:
		return meta.Rows{{auth.SourceLDAP, `["devs"]`, int64(chkClock.Unix())}}, nil
	}
	return nil, nil
}

func (d *chkDB) Exec(_ context.Context, s ...meta.Stmt) ([]int64, error) {
	for _, st := range s {
		d.statements = append(d.statements, st.SQL)
		if d.failExec != "" && strings.Contains(st.SQL, d.failExec) {
			return nil, &meta.Unavailable{Msg: "down"}
		}
	}
	return make([]int64, len(s)), nil
}

func (d *chkDB) asked(piece string) bool {
	for _, q := range d.queries {
		if strings.Contains(q, piece) {
			return true
		}
	}
	return false
}

func (d *chkDB) wrote(piece string) bool {
	for _, q := range d.statements {
		if strings.Contains(q, piece) {
			return true
		}
	}
	return false
}

var chkClock = time.Unix(1_800_000_000, 0)

const (
	chkPassword = "alice's directory password"
	noAccount   = "no such account"
)

// chkRig is a server with a false directory (alice, in the group Devs) and a made-up database.
type chkRig struct {
	t   *testing.T
	s   *Server
	db  *chkDB
	dir *testutil.Directory
}

func newChkRig(t *testing.T, db *chkDB, ldap bool, url string) *chkRig {
	t.Helper()
	auth.Rounds = 1000
	d := testutil.NewDirectory(t, false)
	d.Password(chkSvc, "service secret")
	d.Password(chkAlice, chkPassword)
	d.Answer("(uid=alice)", map[string]string{"dn": chkAlice})
	d.Answer("(member="+chkAlice+")", map[string]string{"dn": "cn=devs,dc=test", "cn": "Devs"})
	t.Setenv("TEST_LDAP_PASSWORD", "service secret")
	if url == "" {
		url = d.URL()
	}
	text := `{"repositories": [{"name": "files", "format": "raw", "kind": "hosted"}]}`
	if ldap {
		text = fmt.Sprintf(`{"repositories": [{"name": "files", "format": "raw", "kind": "hosted"}],
		 "ldap": {"url": %q, "ca_file": %q, "bind_dn": %q, "password_env": "TEST_LDAP_PASSWORD", "user_base": "dc=test", "user_filter": "(uid={user})", "group_base": "dc=test", "refresh": "5m"}}`, url, d.CAFile, chkSvc)
	}
	set, err := settings.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return chkClock }
	s := &Server{Auth: &auth.Store{DB: db, Now: now, MaxLife: 24 * time.Hour}, Audit: &audit.Log{DB: db, Now: now}}
	s.Settings.Store(set)
	return &chkRig{t: t, s: s, db: db, dir: d}
}

// noAccountRow is what DirectoryState answers for a name that no account has.
func noAccountRow() []any { return []any{nil, int64(0), int64(0), int64(0)} }

func TestDirectoryRefusal(t *testing.T) {
	until := chkClock.Add(time.Hour)
	for _, c := range []struct {
		name   string
		st     auth.DirectoryState
		locked bool
		why    string
	}{
		{"a name that may be asked", auth.DirectoryState{Exists: true}, false, ""},
		{"locked", auth.DirectoryState{Exists: true, LockedUntil: until}, true, ""},
		{"disabled here", auth.DirectoryState{Exists: true, Disabled: true}, false, "the account alice is disabled"},
		{"locked and disabled: the lock is told", auth.DirectoryState{Exists: true, Disabled: true, LockedUntil: until}, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := directoryRefusal("alice", &c.st)
			var l *auth.LockedError
			switch {
			case c.locked:
				if !errors.As(err, &l) || !l.Until.Equal(until) {
					t.Fatalf("%v", err)
				}
			case c.why != "":
				if !errors.Is(err, auth.ErrInvalid) || !strings.Contains(err.Error(), c.why) {
					t.Fatalf("%v", err)
				}
			case err != nil:
				t.Fatalf("%v", err)
			}
		})
	}
}

// chkCase is one case of TestCheckPassword.
type chkCase struct {
	name   string
	user   string
	pass   string
	noLDAP bool
	url    string // the address of the directory (default: the false one)
	db     chkDB
	before func(*chkRig)
	// what must come of it
	account   string // the account of the principal ("" for none)
	invalid   bool   // ErrInvalid
	locked    bool
	down      bool // ldapauth.ErrUnavailable
	failed    bool // some other error
	state     bool // DirectoryState was asked
	binds     int64
	wrote     []string
	notWrote  []string
	remembers bool   // the password is remembered afterwards
	groups    string // the groups of the principal, as fmt prints them ("": not looked at)
}

func (c chkCase) check(t *testing.T, p *auth.Principal, err error, r *chkRig) {
	c.checkError(t, err)
	if c.account != "" && (p == nil || p.Account != c.account) {
		t.Errorf("principal %v", p)
	}
	if c.groups != "" && fmt.Sprint(p.Groups) != c.groups {
		t.Errorf("groups %v, want %s", p.Groups, c.groups)
	}
	if c.account == "" && p != nil && !c.failed {
		t.Errorf("principal %v where none was expected", p)
	}
	c.checkCalls(t, r)
}

// checkError sees which kind of error came of the check.
func (c chkCase) checkError(t *testing.T, err error) {
	var l *auth.LockedError
	switch {
	case c.locked:
		if !errors.As(err, &l) {
			t.Errorf("not locked: %v", err)
		}
	case c.invalid:
		if !errors.Is(err, auth.ErrInvalid) {
			t.Errorf("not invalid: %v", err)
		}
	case c.down:
		if !errors.Is(err, ldapauth.ErrUnavailable) {
			t.Errorf("not unavailable: %v", err)
		}
	case c.failed:
		if err == nil || errors.Is(err, auth.ErrInvalid) || errors.Is(err, ldapauth.ErrUnavailable) {
			t.Errorf("another error was expected: %v", err)
		}
	case err != nil:
		t.Errorf("error %v", err)
	}
}

// checkCalls sees what the database and the directory were asked and told, and whether the password is remembered.
func (c chkCase) checkCalls(t *testing.T, r *chkRig) {
	if r.db.asked("SELECT a.source, a.disabled") != c.state {
		t.Errorf("DirectoryState asked: %v", r.db.queries)
	}
	if got := r.dir.Binds.Load(); got != c.binds {
		t.Errorf("%d binds, want %d", got, c.binds)
	}
	for _, w := range c.wrote {
		if !r.db.wrote(w) {
			t.Errorf("not written: %q in %v", w, r.db.statements)
		}
	}
	for _, w := range c.notWrote {
		if r.db.wrote(w) {
			t.Errorf("written: %q in %v", w, r.db.statements)
		}
	}
	url := ""
	if l := r.s.ldap(); l != nil {
		url = l.URL
	}
	if got := r.s.dir.checked.OK("alice", chkPassword, url, chkClock); got != c.remembers {
		t.Errorf("remembered: %v, want %v", got, c.remembers)
	}
}

func TestCheckPassword(t *testing.T) {
	ldapRow := func(disabled, fails, locked int64) []any { return []any{auth.SourceLDAP, disabled, fails, locked} }
	for _, c := range []chkCase{
		{name: "no directory: the account is the local one", user: "alice", pass: chkPassword, noLDAP: true, db: chkDB{state: noAccountRow()}, invalid: true},
		{name: "a name that is not one is the local login", user: "Bad Name!", pass: chkPassword, db: chkDB{state: noAccountRow()}, invalid: true},
		{name: "an empty password is the local login", user: "alice", pass: "", db: chkDB{state: noAccountRow()}, invalid: true},
		{name: "a password that is too long is the local login", user: "alice", pass: strings.Repeat("x", auth.MaxPassword+1), db: chkDB{state: noAccountRow()}, invalid: true},
		{name: "a local account wins", user: "alice", pass: chkPassword, db: chkDB{state: []any{"local", int64(0), int64(0), int64(0)}}, state: true, invalid: true},
		{name: "a lock is told before the directory is asked", user: "alice", pass: chkPassword, db: chkDB{state: ldapRow(0, 5, chkClock.Add(time.Hour).Unix())}, state: true, locked: true},
		{name: "an account disabled here is not let in", user: "alice", pass: chkPassword, db: chkDB{state: ldapRow(1, 0, 0)}, state: true, invalid: true},
		{name: "a password that was checked lately is not asked again", user: "Alice", pass: chkPassword, db: chkDB{state: ldapRow(0, 0, 0), kept: true}, state: true, account: "alice", remembers: true,
			before: func(r *chkRig) { r.s.dir.checked.Add("alice", chkPassword, r.s.ldap().URL, chkClock) }},
		{name: "a good password is asked of the directory and remembered", user: "Alice", pass: chkPassword, db: chkDB{state: noAccountRow()}, state: true, account: "alice", binds: 2, remembers: true, groups: "[Devs]",
			wrote: []string{"INSERT INTO accounts"}, notWrote: []string{"INSERT INTO login_state"}},
		{name: "a wrong password is counted for a name that the directory has", user: "alice", pass: "wrong", db: chkDB{state: ldapRow(0, 2, 0)}, state: true, invalid: true, binds: 2, wrote: []string{"INSERT INTO login_state"}},
		{name: "a password of the longest length is asked of the directory", user: "alice", pass: strings.Repeat("x", auth.MaxPassword), db: chkDB{state: ldapRow(0, 2, 0)}, state: true, invalid: true, binds: 2, wrote: []string{"INSERT INTO login_state"}},
		{name: "a name that the directory lacks is not counted", user: "nobody", pass: "x", db: chkDB{state: noAccountRow()}, state: true, invalid: true, binds: 1, notWrote: []string{"INSERT INTO login_state"}},
		{name: "a directory that cannot be reached", user: "alice", pass: chkPassword, url: "ldaps://127.0.0.1:1", db: chkDB{state: noAccountRow()}, state: true, down: true},
		{name: "the database is down when the state is read", user: "alice", pass: chkPassword, db: chkDB{state: noAccountRow(), failQuery: "SELECT a.source, a.disabled"}, state: true, failed: true},
		{name: "the database is down when what is kept is read", user: "alice", pass: chkPassword, db: chkDB{state: ldapRow(0, 0, 0), kept: true, failQuery: "SELECT source, dir_groups"}, state: true, failed: true,
			before: func(r *chkRig) { r.s.dir.checked.Add("alice", chkPassword, r.s.ldap().URL, chkClock) }, remembers: true},
		{name: "the database is down when the certificates are read", user: "alice", pass: chkPassword, db: chkDB{state: noAccountRow(), failQuery: "FROM ldap_ca"}, state: true, failed: true},
		{name: "the database is down when the login is written", user: "alice", pass: chkPassword, db: chkDB{state: noAccountRow(), failExec: "INSERT INTO accounts"}, state: true, failed: true, binds: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := c.db
			r := newChkRig(t, &db, !c.noLDAP, c.url)
			if c.before != nil {
				c.before(r)
			}
			p, err := r.s.check(context.Background(), c.user, c.pass)
			c.check(t, p, err, r)
		})
	}
}

func TestCheckPasswordWhenTheDirectoryIsBusy(t *testing.T) {
	r := newChkRig(t, &chkDB{state: noAccountRow()}, true, "")
	for range 8 {
		if _, err := r.s.dir.slot(); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	_, err := r.s.check(context.Background(), "alice", chkPassword)
	if !errors.Is(err, auth.ErrBusy) || time.Since(started) < time.Second {
		t.Fatalf("%v after %v", err, time.Since(started))
	}
	if r.dir.Binds.Load() != 0 {
		t.Error("the directory was asked though there was no slot")
	}
}
