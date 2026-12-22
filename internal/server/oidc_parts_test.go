package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/testutil"
)

// scriptDB is a database that answers what the test says and writes down what it was sent. It is no rqlite: the parts of a call are tested alone with it, and the whole call against a real cluster.
type scriptDB struct {
	rows  meta.Rows
	err   error
	stmts []meta.Stmt
	asked []meta.Stmt // the questions
}

func (d *scriptDB) Exec(_ context.Context, s ...meta.Stmt) ([]int64, error) {
	d.stmts = append(d.stmts, s...)
	if d.err != nil {
		return nil, d.err
	}
	n := make([]int64, len(s))
	for i := range n {
		n[i] = 1
	}
	return n, nil
}

func (d *scriptDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.asked = append(d.asked, s)
	return d.rows, d.err
}

var partsNow = time.Unix(1_800_000_000, 0)

// partsCall is a call of the exchange over a database that is scripted.
func partsCall(db *scriptDB, ip string) (*exchangeCall, *httptest.ResponseRecorder, *metrics.Counter) {
	now := func() time.Time { return partsNow }
	refused := metrics.New().Counter("godepot_refused_total", "refusals", "reason")
	s := &Server{Auth: &auth.Store{DB: db, Now: now, MaxLife: 24 * time.Hour}, Audit: &audit.Log{DB: db, Now: now}, Refused: refused}
	rec := httptest.NewRecorder()
	return &exchangeCall{s: s, w: rec, r: httptest.NewRequest("POST", "/api/v1/oidc/token", nil), ip: ip}, rec, refused
}

func TestExchangeRobot(t *testing.T) {
	// the row of an account: name, kind, admin, disabled, created_at, source
	row := func(kind string, admin, disabled int) meta.Rows {
		return meta.Rows{{"ci", kind, float64(admin), float64(disabled), float64(1), ""}}
	}
	cases := []struct {
		name string
		db   scriptDB
		code int    // 0: the account is given
		why  string // the audit detail that begins so
	}{
		{"an enabled robot", scriptDB{rows: row("robot", 0, 0)}, 0, ""},
		{"no such account", scriptDB{}, 403, "the account ci does not exist: who"},
		{"a user", scriptDB{rows: row("user", 0, 0)}, 403, "the account ci is not an enabled robot that is not an admin: who"},
		{"an admin robot", scriptDB{rows: row("robot", 1, 0)}, 403, "the account ci is not an enabled robot that is not an admin: who"},
		{"a disabled robot", scriptDB{rows: row("robot", 0, 1)}, 403, "the account ci is not an enabled robot that is not an admin: who"},
		{"the database is down", scriptDB{err: &meta.Unavailable{Msg: "down"}}, 503, ""},
		{"another failure", scriptDB{err: errors.New("odd")}, 503, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := c.db
			call, rec, refused := partsCall(&db, "192.0.2.1")
			a, ok := call.robot(&settings.Trust{Account: "ci"}, "who")
			switch {
			case c.code == 0:
				if !ok || a == nil || a.Name != "ci" || rec.Body.Len() != 0 || len(db.stmts) != 0 {
					t.Fatalf("%v %v %d %s", ok, a, rec.Code, rec.Body)
				}
			case ok || a != nil || rec.Code != c.code:
				t.Fatalf("%v %v %d %s", ok, a, rec.Code, rec.Body)
			case c.why == "":
				robotDown(t, rec, refused, &db)
			default:
				robotRefused(t, rec, refused, &db, c.why)
			}
		})
	}
}

// robotDown: a database that does not answer is no reason to refuse: nothing is counted or written down.
func robotDown(t *testing.T, rec *httptest.ResponseRecorder, refused *metrics.Counter, db *scriptDB) {
	t.Helper()
	if refused.Value("forbidden") != 0 || len(db.stmts) != 0 || !strings.Contains(rec.Body.String(), "the database is not available: try again") {
		t.Fatalf("%d %v %s", refused.Value("forbidden"), db.stmts, rec.Body)
	}
}

func robotRefused(t *testing.T, rec *httptest.ResponseRecorder, refused *metrics.Counter, db *scriptDB, why string) {
	t.Helper()
	if refused.Value("forbidden") != 1 || len(db.stmts) != 1 || !strings.Contains(fmt.Sprint(db.stmts[0].Args), why) || !strings.Contains(rec.Body.String(), "the account of the trust cannot be used") {
		t.Fatalf("%d %v %s", refused.Value("forbidden"), db.stmts, rec.Body)
	}
	if !strings.Contains(fmt.Sprint(db.stmts[0].Args), "oidc") || !strings.Contains(fmt.Sprint(db.stmts[0].Args), "192.0.2.1") {
		t.Fatalf("%v", db.stmts[0].Args)
	}
}

func TestExchangeIssue(t *testing.T) {
	trust := &settings.Trust{Account: "ci", Repositories: []string{"files"}, Paths: []string{"a/**"}, Actions: []string{"read"}}
	long := strings.Repeat("w", 600)

	db := &scriptDB{}
	call, rec, _ := partsCall(db, "192.0.2.1")
	call.issue(&auth.Account{Name: "ci"}, trust, long)
	var got struct {
		Token, Account string
		ExpiresAt      int64 `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusCreated || rec.Header().Get("Cache-Control") != "no-store" || got.Account != "ci" || !strings.HasPrefix(got.Token, "gd_") || got.ExpiresAt != partsNow.Add(15*time.Minute).Unix() {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if len(db.stmts) != 3 { // the guard and the token, then the audit row
		t.Fatalf("%d statements", len(db.stmts))
	}
	token := fmt.Sprint(db.stmts[1].Args)
	if !strings.Contains(token, `"repositories":["files"]`) || !strings.Contains(token, "oidc "+long[:195]) || strings.Contains(token, long[:196]) {
		t.Fatalf("the note is cut to 200 bytes and the scope is the trust's: %s", token)
	}
	issuedRow(t, db.stmts[2].Args, fmt.Sprint(db.stmts[1].Args[0]), long)
}

// issuedRow checks the audit row of a token that was given: who, the token twice (its column and the detail), the address, and a detail cut to 500 bytes.
func issuedRow(t *testing.T, row []any, id, long string) {
	t.Helper()
	text := fmt.Sprint(row)
	if strings.Count(text, id) != 2 {
		t.Fatalf("the row names the token %s twice: %v", id, row)
	}
	for _, want := range []string{"ci", audit.OK, "192.0.2.1", "token ", long[:480]} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q: %v", want, row)
		}
	}
	if strings.Contains(text, long[:481]) {
		t.Fatalf("the detail is cut to 500 bytes: %v", row)
	}
}

func TestExchangeIssueFails(t *testing.T) {
	down := &scriptDB{err: &meta.Unavailable{Msg: "down"}}
	call, rec, refused := partsCall(down, "192.0.2.1")
	call.issue(&auth.Account{Name: "ci"}, &settings.Trust{Account: "ci"}, "who")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "" || refused.Value("forbidden") != 0 || strings.Contains(rec.Body.String(), "gd_") {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if len(down.stmts) != 2 { // the token was tried (its guard and its row), and no audit row says it was given
		t.Fatalf("%d statements", len(down.stmts))
	}
}

func TestNotAcceptedCountsAgainstTheAddress(t *testing.T) {
	call, rec, refused := partsCall(&scriptDB{}, "192.0.2.7")
	for i := 0; i < ipFailsMax-1; i++ {
		call.notAccepted("bad")
	}
	if call.s.fails.blocked("192.0.2.7", time.Now()) || call.s.fails.blocked("192.0.2.8", time.Now()) {
		t.Fatal("blocked too soon")
	}
	call.notAccepted("bad")
	if !call.s.fails.blocked("192.0.2.7", time.Now()) || call.s.fails.blocked("192.0.2.8", time.Now()) {
		t.Fatal("the address that failed is blocked, another one is not")
	}
	if rec.Code != http.StatusUnauthorized || refused.Value("unauthenticated") != int64(ipFailsMax) || !strings.Contains(rec.Body.String(), "the token is not accepted") {
		t.Fatalf("%d %d %s", rec.Code, refused.Value("unauthenticated"), rec.Body)
	}
}

func TestExchangeBody(t *testing.T) {
	cases := []struct {
		name, method, body string
		code               int // 0: read
	}{
		{"a call", "POST", `{"token": "a.b.c", "account": "ci"}`, 0},
		{"only the token", "POST", `{"token": "a.b.c"}`, 0},
		{"GET", "GET", ``, 405},
		{"PUT", "PUT", `{"token": "x"}`, 405},
		{"not JSON", "POST", `nope`, 400},
		{"a word that is not known", "POST", `{"token": "x", "other": 1}`, 400},
		{"a token that is a number", "POST", `{"token": 5}`, 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			body, ok := exchangeBody(rec, httptest.NewRequest(c.method, "/", strings.NewReader(c.body)))
			if c.code == 0 {
				if !ok || body.Token != "a.b.c" || rec.Body.Len() != 0 || (body.Account != "" && body.Account != "ci") {
					t.Fatalf("%v %v %s", ok, body, rec.Body)
				}
				return
			}
			if ok || rec.Code != c.code {
				t.Fatalf("%v %d %s", ok, rec.Code, rec.Body)
			}
			if c.code == 405 && !strings.Contains(rec.Body.String(), `"POST"`) {
				t.Fatalf("%s", rec.Body)
			}
			if c.name == "a token that is a number" && !strings.Contains(rec.Body.String(), "Go struct field .token") {
				t.Fatalf("clients have seen this message: %s", rec.Body) // the type of the body has no name
			}
		})
	}
}

func TestTrustFor(t *testing.T) {
	set := &settings.Settings{Trusts: []settings.Trust{
		{Issuer: "other", Account: "a", Claims: map[string]string{"repository": "corp/app"}},
		{Issuer: "ci", Account: "none"}, // no condition: fits nobody
		{Issuer: "ci", Account: "b", Claims: map[string]string{"repository": "corp/app", "ref": "refs/heads/**"}},
		{Issuer: "ci", Account: "c", Claims: map[string]string{"repository": "corp/app"}},
		{Issuer: "ci", Account: "d", Claims: map[string]string{"run": "7"}},
	}}
	claims := map[string]any{"repository": "corp/app", "ref": "refs/heads/main", "run": "7"}
	cases := []struct {
		name, issuer, account string
		claims                map[string]any
		want                  string // the account of the trust; "" for none
	}{
		{"the first that fits", "ci", "", claims, "b"},
		{"by account", "ci", "c", claims, "c"},
		{"by another account", "ci", "d", claims, "d"},
		{"an account that has no trust", "ci", "z", claims, ""},
		{"an account whose conditions do not hold", "ci", "b", map[string]any{"repository": "corp/app", "ref": "refs/tags/v1"}, ""},
		{"the issuer is not the trust's", "another", "", claims, ""},
		{"another issuer's trust", "other", "", claims, "a"},
		{"no condition fits nobody", "ci", "none", claims, ""},
		{"a claim that is missing", "ci", "", map[string]any{"ref": "refs/heads/main"}, ""},
		{"no claims", "ci", "", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := trustFor(set, c.issuer, c.account, c.claims)
			switch {
			case c.want == "" && got != nil:
				t.Fatalf("%v", got)
			case c.want != "" && (got == nil || got.Account != c.want):
				t.Fatalf("%v", got)
			case got != nil && got != &set.Trusts[indexOfTrust(set, c.want)]:
				t.Fatal("it is the trust of the settings, not a copy")
			}
		})
	}
}

func indexOfTrust(set *settings.Settings, account string) int {
	for i, t := range set.Trusts {
		if t.Account == account {
			return i
		}
	}
	return -1
}

// exchangeOver runs the whole call over a scripted database, with the issuer and the trusts of the test ("" for settings that are not there at all).
func exchangeOver(t *testing.T, db *scriptDB, issuer *testutil.Issuer, claims map[string]any, withSettings bool) (*httptest.ResponseRecorder, *metrics.Counter) {
	t.Helper()
	s, refused := partsServer(db)
	if withSettings {
		set := &settings.Settings{
			Issuers: []settings.Issuer{{Name: "ci", URL: issuer.URL, Audience: "godepot", AllowPrivate: true}},
			Trusts:  []settings.Trust{{Issuer: "ci", Account: "ci", Claims: map[string]string{"repository": "corp/none"}}},
		}
		s.Settings.Store(set)
	}
	body := fmt.Sprintf(`{"token": %q}`, issuer.Sign(t, "RS256", claims, nil))
	req := httptest.NewRequest("POST", "/api/v1/oidc/token", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.9:1"
	rec := httptest.NewRecorder()
	s.exchange(rec, req)
	return rec, refused
}

func TestExchangeWithNoTrust(t *testing.T) {
	i := testutil.NewIssuer(t)
	db := &scriptDB{}
	rec, refused := exchangeOver(t, db, i, i.Claims(nil), true)
	row := fmt.Sprint(db.stmts[0].Args)
	if rec.Code != 403 || refused.Value("forbidden") != 1 || !strings.Contains(row, "no trust fits: issuer ci, sub repo:corp/app:ref:refs/heads/main") || !strings.Contains(row, "oidc") || !strings.Contains(row, "192.0.2.9") || !strings.Contains(rec.Body.String(), "no trust of this server fits the token") {
		t.Fatalf("%d %s %s", rec.Code, rec.Body, row)
	}
}

func TestExchangeWhenTheIssuerIsDown(t *testing.T) {
	i := testutil.NewIssuer(t)
	i.Down.Store(true)
	rec, refused := exchangeOver(t, &scriptDB{}, i, i.Claims(nil), true)
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "5" || refused.Value("upstream") != 1 || refused.Value("forbidden") != 0 || refused.Value("unauthenticated") != 0 || !strings.Contains(rec.Body.String(), "the keys of the issuer cannot be read: try again") {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

// no settings at all: the token is not accepted, and nothing breaks
func TestExchangeWithNoSettings(t *testing.T) {
	i := testutil.NewIssuer(t)
	db := &scriptDB{}
	rec, refused := exchangeOver(t, db, i, i.Claims(nil), false)
	if rec.Code != 401 || refused.Value("unauthenticated") != 1 || !strings.Contains(fmt.Sprint(db.stmts[0].Args), "no issuer of the settings is") {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, db.stmts)
	}
}

func TestRefusedWritesWhatItIs(t *testing.T) {
	db := &scriptDB{}
	call, rec, refused := partsCall(db, "192.0.2.5")
	call.refused(http.StatusForbidden, "forbidden", strings.Repeat("d", 600), "the message")
	args := db.stmts[0].Args
	has := func(want any) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	if !has("oidc") || !has("192.0.2.5") || !has("oidc.exchange") || !has(audit.Refused) || !has(strings.Repeat("d", 500)) || has(strings.Repeat("d", 501)) {
		t.Fatalf("the actor, the address, the action, the result and the detail cut to 500 bytes: %v", args)
	}
	if rec.Code != 403 || refused.Value("forbidden") != 1 || !strings.Contains(rec.Body.String(), "the message") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
