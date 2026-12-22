package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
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
)

func TestTokenListing(t *testing.T) {
	cases := []struct {
		name, own, account, all string
		whose                   string
		admin                   bool
	}{
		{"the caller's own", "me", "", "", "me", false},
		{"the caller's own, named", "me", "me", "", "me", false},
		{"the caller's own, named, with all", "me", "me", "1", "", true},
		{"another account", "me", "you", "", "you", true},
		{"another account wins over all", "me", "you", "1", "you", true},
		{"every account", "me", "", "1", "", true},
		{"all that is not 1", "me", "", "0", "me", false},
		{"all that is true", "me", "", "true", "me", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			whose, admin := tokenListing(c.own, c.account, c.all)
			if whose != c.whose || admin != c.admin {
				t.Fatalf("%q %v", whose, admin)
			}
		})
	}
}

// partsServer is a server over a scripted database, and the principals of the calls.
func partsServer(db *scriptDB) (*Server, *metrics.Counter) {
	now := func() time.Time { return partsNow }
	refused := metrics.New().Counter("godepot_refused_total", "refusals", "reason")
	return &Server{Auth: &auth.Store{DB: db, Now: now, MaxLife: 24 * time.Hour}, Audit: &audit.Log{DB: db, Now: now}, Refused: refused}, refused
}

var (
	partsAdmin = &auth.Principal{Account: "root", Admin: true, Token: "tok", Scope: []auth.Grant{{Repositories: []string{"*"}, Actions: []string{auth.Admin}}}}
	partsMaker = &auth.Principal{Account: "me", Token: "tok", Scope: []auth.Grant{{Repositories: []string{"*"}, Actions: []string{auth.Admin}}}} // a token that may make tokens, of an account that is not an admin
)

func partsDo(f func(http.ResponseWriter, *http.Request, *auth.Principal), p *auth.Principal, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f(rec, httptest.NewRequest(method, target, strings.NewReader(body)), p)
	return rec
}

func TestListTokens(t *testing.T) {
	cases := []struct {
		name, target string
		p            *auth.Principal
		code         int
		asked        string // "": every account
	}{
		{"own", "/api/v1/tokens", partsMaker, 200, "me"},
		{"own, named", "/api/v1/tokens?account=me", partsMaker, 200, "me"},
		{"another, not an admin", "/api/v1/tokens?account=you", partsMaker, 403, ""},
		{"all, not an admin", "/api/v1/tokens?all=1", partsMaker, 403, ""},
		{"another, an admin", "/api/v1/tokens?account=you", partsAdmin, 200, "you"},
		{"all, an admin", "/api/v1/tokens?all=1", partsAdmin, 200, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := &scriptDB{}
			s, refused := partsServer(db)
			rec := partsDo(s.listTokens, c.p, "GET", c.target, "")
			if rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if c.code == 403 {
				if len(db.asked) != 0 || refused.Value("forbidden") != 1 || len(db.stmts) != 1 || !strings.Contains(fmt.Sprint(db.stmts[0].Args), "token.list") {
					t.Fatalf("%v %d %v", db.asked, refused.Value("forbidden"), db.stmts)
				}
				return
			}
			if len(db.asked) != 1 || (c.asked == "") != (len(db.asked[0].Args) == 0) || (c.asked != "" && fmt.Sprint(db.asked[0].Args) != "["+c.asked+"]") || !strings.Contains(rec.Body.String(), `"items"`) {
				t.Fatalf("%v %s", db.asked, rec.Body)
			}
		})
	}
	down := &scriptDB{err: &meta.Unavailable{Msg: "down"}}
	s, _ := partsServer(down)
	if rec := partsDo(s.listTokens, partsMaker, "GET", "/api/v1/tokens", ""); rec.Code != 503 || !strings.Contains(rec.Body.String(), "the database is not available: try again") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestMakeToken(t *testing.T) {
	const good = `"scope": [{"repositories": ["*"], "actions": ["read"]}], "life_seconds": 60`
	cases := []struct {
		name, body string
		p          *auth.Principal
		db         scriptDB
		code       int
		says       string
	}{
		{"for the caller", `{` + good + `}`, partsMaker, scriptDB{}, 201, "this is the only time the token is shown"},
		{"for the caller, named", `{"account": "me", ` + good + `}`, partsMaker, scriptDB{}, 201, ""},
		{"for another one, not an admin", `{"account": "you", ` + good + `}`, partsMaker, scriptDB{}, 403, "needs an admin account"},
		{"for another one, an admin", `{"account": "you", ` + good + `}`, partsAdmin, scriptDB{}, 201, ""},
		{"no such account", `{` + good + `}`, partsMaker, scriptDB{err: &meta.Refused{Why: "no_account"}}, 404, "no such account (or it is disabled)"},
		{"a refusal of the data that is not that", `{` + good + `}`, partsMaker, scriptDB{err: &meta.Refused{Why: "other"}}, 400, "refused by statement 0 (other)"},
		{"the database is down", `{` + good + `}`, partsMaker, scriptDB{err: &meta.Unavailable{Msg: "down"}}, 503, "the database is not available: try again"},
		{"a life that is not allowed", `{"scope": [{"repositories": ["*"], "actions": ["read"]}], "life_seconds": 0}`, partsMaker, scriptDB{}, 400, "needs a life"},
		{"no scope", `{"life_seconds": 60}`, partsMaker, scriptDB{}, 400, "needs a scope"},
		{"a word that is not known", `{"other": 1}`, partsMaker, scriptDB{}, 400, "the body is not the JSON this call takes"},
		{"not JSON", `x`, partsMaker, scriptDB{}, 400, "the body is not the JSON this call takes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := c.db
			s, _ := partsServer(&db)
			rec := partsDo(s.makeToken, c.p, "POST", "/api/v1/tokens", c.body)
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.says) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if c.code != 201 {
				if rec.Header().Get("Cache-Control") != "" || strings.Contains(rec.Body.String(), "gd_") {
					t.Fatalf("%v %s", rec.Header(), rec.Body)
				}
				return
			}
			rows := fmt.Sprint(db.stmts[len(db.stmts)-1].Args)
			if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), `"token":"gd_`) || !strings.Contains(rows, "token.create") || !strings.Contains(rows, audit.OK) || !strings.Contains(rows, " until "+partsNow.Add(time.Minute).UTC().Format(time.RFC3339)) {
				t.Fatalf("%v %s %s", rec.Header(), rec.Body, rows)
			}
		})
	}
}

func partsCert(t *testing.T, name string, until time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, NotBefore: until.Add(-48 * time.Hour), NotAfter: until, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func partsPEM(cs ...*x509.Certificate) string {
	var b strings.Builder
	for _, c := range cs {
		b.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return b.String()
}

func TestGivenCA(t *testing.T) {
	s, _ := partsServer(&scriptDB{})
	good, other := partsCert(t, "good", partsNow.Add(time.Hour)), partsCert(t, "other", partsNow.Add(48*time.Hour))
	ended := partsCert(t, "ended", partsNow.Add(-time.Hour))
	cases := []struct {
		name, body string
		certs      int
		refusal    string // "": taken
	}{
		{"one", partsPEM(good), 1, ""},
		{"two", partsPEM(good, other), 2, ""},
		{"text around", "text\n" + partsPEM(good) + "tail\n", 1, ""},
		{"one that has ended", partsPEM(ended), 0, `the certificate "CN=ended" ended on ` + partsNow.Add(-time.Hour).UTC().Format(time.DateOnly)},
		{"one that has ended among the good ones", partsPEM(good, ended, other), 0, `the certificate "CN=ended" ended on `},
		{"a key", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n", 0, "only certificates are taken"},
		{"too long", strings.Repeat("x", 64<<10+1), 0, "more than 65536 bytes"},
		{"nothing", "", 0, "no certificate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			certs, refusal := s.givenCA(httptest.NewRequest("PUT", "/", strings.NewReader(c.body)))
			if c.refusal == "" && (refusal != "" || len(certs) != c.certs) || c.refusal != "" && (!strings.Contains(refusal, c.refusal) || certs != nil) {
				t.Fatalf("%d %q", len(certs), refusal)
			}
		})
	}
	if _, refusal := s.givenCA(httptest.NewRequest("PUT", "/", brokenBody{})); refusal != "the body cannot be read" {
		t.Fatalf("%q", refusal)
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, fmt.Errorf("broken") }

func TestPutDirectoryCA(t *testing.T) {
	good := partsCert(t, "good", partsNow.Add(time.Hour))
	text := "some text\n" + partsPEM(good) + "tail\n"
	db := &scriptDB{}
	s, _ := partsServer(db)
	rec := partsDo(func(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
		s.putDirectoryCA(w, r, p, "ldap.ca.set")
	}, partsAdmin, "PUT", "/", text)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"certificates"`) || !strings.Contains(rec.Body.String(), `"sha256"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(db.stmts) != 2 {
		t.Fatalf("%d statements", len(db.stmts))
	}
	if kept := fmt.Sprint(db.stmts[0].Args[0]); kept != partsPEM(good) { // no text around the certificates
		t.Fatalf("kept %q", kept)
	}
	if row := fmt.Sprint(db.stmts[1].Args); !strings.Contains(row, "ldap.ca.set") || !strings.Contains(row, "sha256 ") || !strings.Contains(row, audit.OK) {
		t.Fatalf("%s", row)
	}

	for name, body := range map[string]string{"not PEM": "garbage with -----BEGIN broken", "ended": partsPEM(partsCert(t, "old", partsNow.Add(-time.Hour)))} {
		db := &scriptDB{}
		s, _ := partsServer(db)
		rec := partsDo(func(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
			s.putDirectoryCA(w, r, p, "ldap.ca.set")
		}, partsAdmin, "PUT", "/", body)
		if rec.Code != 400 || len(db.stmts) != 0 {
			t.Fatalf("%s: %d %s %v", name, rec.Code, rec.Body, db.stmts)
		}
	}

	down := &scriptDB{err: &meta.Unavailable{Msg: "down"}}
	s, _ = partsServer(down)
	rec = partsDo(func(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
		s.putDirectoryCA(w, r, p, "ldap.ca.set")
	}, partsAdmin, "PUT", "/", text)
	if rec.Code != 503 || len(down.stmts) != 1 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, down.stmts)
	}
}

func TestReadDirectoryCA(t *testing.T) {
	good := partsCert(t, "good", partsNow.Add(time.Hour))
	cases := []struct {
		name string
		db   scriptDB
		code int
		has  []string
	}{
		{"none stored", scriptDB{}, 200, []string{`"certificates":[]`}},
		{"one stored", scriptDB{rows: meta.Rows{{partsPEM(good), "root", float64(1234)}}}, 200, []string{`"set_by":"root"`, `"set_at":1234,`, `"pem":"-----BEGIN CERTIFICATE`, `"subject"`}},
		{"what is stored is broken", scriptDB{rows: meta.Rows{{"corrupt -----BEGIN x", "root", float64(1)}}}, 500, []string{"what is stored cannot be read: set it again"}},
		{"the database is down", scriptDB{err: &meta.Unavailable{Msg: "down"}}, 503, []string{"the database is not available: try again"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := c.db
			s, _ := partsServer(&db)
			rec := httptest.NewRecorder()
			s.readDirectoryCA(rec, httptest.NewRequest("GET", "/", nil))
			if rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			for _, h := range c.has {
				if !strings.Contains(rec.Body.String(), h) {
					t.Fatalf("no %s in %s", h, rec.Body)
				}
			}
		})
	}
}

func TestPutDirectoryCAWritesTheSums(t *testing.T) {
	var certs []*x509.Certificate
	for i := 0; i < 9; i++ { // nine sums are more than the 500 bytes of a detail
		certs = append(certs, partsCert(t, fmt.Sprint("c", i), partsNow.Add(time.Hour)))
	}
	db := &scriptDB{}
	s, _ := partsServer(db)
	rec := partsDo(func(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
		s.putDirectoryCA(w, r, p, "ldap.ca.set")
	}, partsAdmin, "PUT", "/", partsPEM(certs...))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	detail := fmt.Sprint(db.stmts[1].Args[len(db.stmts[1].Args)-1])
	first := ldapauth.Describe(certs[:2])
	if len(detail) != 500 || !strings.HasPrefix(detail, "sha256 "+first[0].SHA256+" "+first[1].SHA256+" ") {
		t.Fatalf("%d %q", len(detail), detail)
	}
}

func TestTheCallsOfTokensAndCAThatAreNotKnown(t *testing.T) {
	db := &scriptDB{}
	s, _ := partsServer(db)
	rec := partsDo(s.tokens, partsMaker, "PUT", "/api/v1/tokens", "")
	if rec.Code != 405 || !strings.Contains(rec.Body.String(), `"GET or POST"`) || len(db.stmts) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, m := range []string{"POST", "PATCH"} {
		rec = partsDo(s.directoryCA, partsAdmin, m, "/api/v1/ldap/ca", "")
		if rec.Code != 405 || rec.Header().Get("Allow") != "GET, PUT, DELETE" || len(db.stmts) != 0 || len(db.asked) != 0 {
			t.Fatalf("%s: %d %v %s", m, rec.Code, rec.Header(), rec.Body)
		}
	}
	rec = partsDo(s.directoryCA, partsMaker, "GET", "/api/v1/ldap/ca", "") // an account that is not an admin
	if rec.Code != 403 || len(db.asked) != 0 || !strings.Contains(fmt.Sprint(db.stmts[0].Args), "ldap.ca.read") {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, db.stmts)
	}
	rec = partsDo(s.directoryCA, partsMaker, "DELETE", "/api/v1/ldap/ca", "")
	if rec.Code != 403 || !strings.Contains(fmt.Sprint(db.stmts[1].Args), "ldap.ca.set") {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, db.stmts)
	}
}
