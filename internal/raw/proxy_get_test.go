package raw

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/seal"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/upstream"
)

// pworld is what the database of a test of has and proxyGet says.
type pworld struct {
	asset     bool  // the file has a row
	checked   int64 // its checked_at
	digest    string
	findErr   bool
	prefix    bool // a file below the name has a row
	prefixErr bool
	also      map[string]bool // the paths of Layout.Also that have a row
	missed    bool
	missedAs  string // the name that is missed; empty: any
	missedErr bool
}

// pdb answers the questions of has and proxyGet from a pworld, and writes every call down.
type pdb struct {
	fdb
	p *pworld
}

func (d *pdb) Query(ctx context.Context, s meta.Stmt) (meta.Rows, error) {
	sql := strings.Join(strings.Fields(s.SQL), " ")
	down := &meta.Unavailable{Msg: "down"}
	one := meta.Rows{{int64(1)}}
	switch {
	case strings.HasPrefix(sql, "SELECT a.id"):
		d.w.add(fmt.Sprint("query find ", s.Args))
		path, _ := s.Args[1].(string)
		switch {
		case d.p.findErr:
			return nil, down
		case d.p.asset || d.p.also[path]:
			return meta.Rows{{"old1", "c", d.p.digest, int64(5), "text/plain", int64(1), `{}`, "", d.p.checked}}, nil
		}
		return nil, nil
	case strings.HasPrefix(sql, "SELECT 1 FROM assets"):
		d.w.add(fmt.Sprint("query prefix ", s.Args))
		switch {
		case d.p.prefixErr:
			return nil, down
		case d.p.prefix:
			return one, nil
		}
		return nil, nil
	case strings.HasPrefix(sql, "SELECT 1 FROM upstream_misses"):
		d.w.add(fmt.Sprint("query missed ", s.Args))
		switch {
		case d.p.missedErr:
			return nil, down
		case d.p.missed && (d.p.missedAs == "" || d.p.missedAs == s.Args[1]):
			return one, nil
		}
		return nil, nil
	}
	return d.fdb.Query(ctx, s)
}

// pSealed is a store of secrets that hsmgate cannot open.
type pSealed struct{}

func (pSealed) Get(context.Context, string) (string, bool, error) {
	return "", false, seal.ErrUnavailable
}

// pmode is the layout that a test of has and proxyGet gives the handler.
const (
	pNone  = iota // no layout: the name is the path
	pPlain        // a layout that says nothing
	pFull         // a name, a probe, the prefix of the files, other paths that show the name, a TTL of for ever
	pNamed        // a name only
	pTTL          // a TTL of 100 seconds
)

type psetup struct {
	world   pworld
	kind    string
	layout  int
	noUp    bool // the handler has no pool of clients
	noSet   bool // the repository has no upstream settings
	sealed  bool // the credential cannot be opened
	blocks  []string
	status  int
	cut     bool
	timeout bool // the request is cancelled
}

type pout struct {
	code   int
	header http.Header
	body   string // the body of the answer, and the panic if there was one
	log    string
}

func (s psetup) handler(srv *httptest.Server, lw *flog) (*Raw, *settings.Repo) {
	db := &pdb{fdb: fdb{w: lw, state: "incoming"}, p: &s.world}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	h := &Raw{Blobs: &blob.Layer{DB: db, Store: &fstore{w: lw, link: true}, Now: fixed}, DB: db, Audit: &audit.Log{DB: db, Now: fixed},
		Refused: reg.Counter("refused", "x", "reason"), Now: fixed}
	if !s.noUp {
		h.Up = &upstream.Pool{DB: db, Now: fixed, M: &upstream.Metrics{Stale: reg.Counter("stale", "x", "repo"), Changed: reg.Counter("changed", "x", "repo")}}
		if s.sealed {
			h.Up.Secrets = pSealed{}
		}
	}
	name := func(p string) string { return strings.SplitN(p, "/", 2)[0] }
	switch s.layout {
	case pPlain:
		h.Layout = &Layout{}
	case pFull:
		h.Layout = &Layout{Name: name, Probe: func(p string) string { return "probe/" + p }, AssetPrefix: func(n string) string { return "files/" + n + "/" },
			Also: func(n string) []string { return []string{"idx/" + n, "idx2/" + n} }, TTL: func(string, *settings.Upstream) time.Duration { return 0 }}
	case pNamed:
		h.Layout = &Layout{Name: name}
	case pTTL:
		h.Layout = &Layout{TTL: func(string, *settings.Upstream) time.Duration { return 100 * time.Second }}
	}
	up := settings.Upstream{URL: srv.URL, AllowPrivate: true, Block: s.blocks}
	if s.sealed {
		up.Username = "u"
	}
	repo := &settings.Repo{Name: "r", Kind: s.kind, Upstream: &up}
	if s.noSet {
		repo.Upstream = nil
	}
	return h, repo
}

// serve sets what the upstream answers.
func (s psetup) serve(lw *flog) {
	status := s.status
	if status == 0 {
		status = 200
	}
	fsrv.mu.Lock()
	fsrv.sc, fsrv.w = &fscen{status: status, body: "hello", ctype: "text/plain", cut: s.cut}, lw
	fsrv.mu.Unlock()
}

func (s psetup) hasRun(srv *httptest.Server, path string) (bool, string, error) {
	lw := &flog{}
	s.serve(lw)
	h, repo := s.handler(srv, lw)
	ok, err := h.has(context.Background(), repo, path)
	return ok, strings.Join(lw.l, "\n"), err
}

func TestHas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(fhandler))
	defer srv.Close()
	for _, c := range []struct {
		name  string
		s     psetup
		path  string
		want  bool
		err   string
		has   []string
		not   []string
		times map[string]int
	}{
		{name: "a hosted file that has a row", s: psetup{kind: "hosted", world: pworld{asset: true}}, path: "f", want: true, has: []string{"query find [r f]"}, not: []string{"server ", "query prefix"}},
		{name: "a hosted file that has none", s: psetup{kind: "hosted"}, path: "f", has: []string{"query find [r f]"}, not: []string{"server ", "query missed"}},
		{name: "the database fails on the file", s: psetup{kind: "proxy", world: pworld{findErr: true}}, path: "f", err: "down", not: []string{"server ", "query missed"}},
		{name: "a name is looked for below its prefix", s: psetup{kind: "hosted", layout: pNamed, world: pworld{prefix: true}}, path: "a/b", want: true, has: []string{"query prefix [r 2 a/]"}, not: []string{"query find"}},
		{name: "the prefix of the files is the layout's", s: psetup{kind: "hosted", layout: pFull, world: pworld{prefix: true}}, path: "a/b", want: true, has: []string{"query prefix [r 8 files/a/]"}},
		{name: "the paths that show a name are asked in turn", s: psetup{kind: "hosted", layout: pFull, world: pworld{also: map[string]bool{"idx2/a": true}}}, path: "a/b", want: true,
			has: []string{"query find [r idx/a]", "query find [r idx2/a]"}},
		{name: "the first path that shows the name ends the search", s: psetup{kind: "hosted", layout: pFull, world: pworld{also: map[string]bool{"idx/a": true}}}, path: "a/b", want: true,
			has: []string{"query find [r idx/a]"}, not: []string{"idx2/a"}},
		{name: "a file below the name ends the search", s: psetup{kind: "hosted", layout: pFull, world: pworld{prefix: true}}, path: "a/b", want: true, not: []string{"query find"}},
		{name: "no path shows the name", s: psetup{kind: "hosted", layout: pFull}, path: "a/b", has: []string{"query find [r idx/a]", "query find [r idx2/a]"}},
		{name: "a failed prefix query stops the search", s: psetup{kind: "hosted", layout: pFull, world: pworld{prefixErr: true, also: map[string]bool{"idx/a": true}}}, path: "a/b", err: "down", not: []string{"query find"}},
		{name: "the upstream has the file: a HEAD", s: psetup{kind: "proxy"}, path: "f", want: true, has: []string{"query missed [r raw:f", "server HEAD /f"}},
		{name: "a name that is more than a file is probed with a GET", s: psetup{kind: "proxy", layout: pNamed}, path: "a/b", want: true, has: []string{"query missed [r raw:a ", "server GET /a/b"}},
		{name: "the probe of the layout is asked", s: psetup{kind: "proxy", layout: pFull}, path: "x", want: true, has: []string{"server GET /probe/x"}},
		{name: "a layout that says nothing is asked as no layout", s: psetup{kind: "proxy", layout: pPlain}, path: "f", want: true, has: []string{"server HEAD /f"}},
		{name: "the upstream has no such file: it is remembered under the name", s: psetup{kind: "proxy", layout: pNamed, status: 404}, path: "a/b",
			has: []string{"INSERT INTO upstream_misses", "Args:[r raw:a "}},
		{name: "410 is the same as 404", s: psetup{kind: "proxy", status: 410}, path: "f", has: []string{"INSERT INTO upstream_misses"}},
		{name: "an error of the upstream is not remembered", s: psetup{kind: "proxy", status: 500}, path: "f", err: "answered 500", has: []string{"server HEAD /f"}, not: []string{"INSERT INTO upstream_misses"}},
		{name: "another status is not a yes", s: psetup{kind: "proxy", status: 301}, path: "f", not: []string{"upstream_misses"}},
		{name: "the name that was found missing is the one that is asked about", s: psetup{kind: "proxy", layout: pNamed, world: pworld{missed: true, missedAs: "raw:a"}}, path: "a/b", not: []string{"server "}},
		{name: "a name that was found missing lately is not asked", s: psetup{kind: "proxy", world: pworld{missed: true}}, path: "f", not: []string{"server "}},
		{name: "the database fails on the list of misses", s: psetup{kind: "proxy", world: pworld{missedErr: true}}, path: "f", err: "down", not: []string{"server "}},
		{name: "a proxy that has the file in the cache is not asked", s: psetup{kind: "proxy", world: pworld{asset: true}}, path: "f", want: true, not: []string{"server ", "query missed"}},
		{name: "a proxy that has no pool", s: psetup{kind: "proxy", noUp: true}, path: "f", err: "has no upstream", not: []string{"server "}},
		{name: "a proxy that has no settings of an upstream", s: psetup{kind: "proxy", noSet: true}, path: "f", err: "has no upstream"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ok, log, err := c.s.hasRun(srv, c.path)
			if ok != c.want || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("%v, %v, want %v, %q\n%s", ok, err, c.want, c.err, log)
			}
			checkCalls(t, log, c.has, c.not, c.times)
		})
	}
}

// pget is one request of TestProxyGet.
type pget struct {
	name   string
	s      psetup
	method string
	path   string
	deny   bool
	follow int // 0: this request fetches; 1 to 4: it waits for a fetch that ends well, with no file, with an error, with an error that a copy of the cache can answer
	code   int
	body   []string // pieces of the answer
	head   map[string]string
	has    []string
	not    []string
	times  map[string]int
}

func (c pget) run(srv *httptest.Server) pout {
	lw := &flog{}
	c.s.serve(lw)
	h, repo := c.s.handler(srv, lw)
	path := c.path
	q := format.Request{Repo: repo, Path: path, Principal: &auth.Principal{}, Authorize: func(w http.ResponseWriter, _, _ string) bool {
		lw.add("authorize " + path)
		if c.deny {
			http.Error(w, "denied", http.StatusForbidden)
		}
		return !c.deny
	}}
	ctx := context.Background()
	if c.s.timeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	method := c.method
	if method == "" {
		method = "GET"
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/raw/r/f", nil).WithContext(ctx)
	if c.follow > 0 && h.Up != nil {
		if lead, end, _ := h.Up.Flights.Join("r/" + path); lead {
			ends := []error{nil, nil, errMissing, errors.New("fetch broke"), upstream.ErrPrivate}
			go func() { time.Sleep(5 * time.Millisecond); end(ends[c.follow]) }()
		}
	}
	var pan string
	func() {
		defer func() {
			if p := recover(); p != nil {
				pan = fmt.Sprint(p)
			}
		}()
		h.proxyGet(rec, r, q)
	}()
	return pout{code: rec.Code, header: rec.Header(), body: fnorm(rec.Body.String()) + "|" + pan, log: strings.Join(lw.l, "\n")}
}

func (c pget) check(t *testing.T, o pout) {
	t.Helper()
	if o.code != c.code {
		t.Fatalf("code %d, want %d: %q\n%s", o.code, c.code, o.body, o.log)
	}
	checkCalls(t, o.log, c.has, c.not, c.times)
	checkAnswer(t, o.body, c.body, o.header, c.head)
}

// proxyGet against a database, a store and an upstream that are made up in the test.
func TestProxyGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(fhandler))
	defer srv.Close()
	hello := shaHex("hello")
	cached := pworld{asset: true, digest: hello, checked: 950}
	for _, c := range []pget{
		{name: "a path that is not allowed", s: psetup{kind: "proxy"}, path: "../x", code: 400, not: []string{"authorize", "query"}},
		{name: "a request that is not allowed", s: psetup{kind: "proxy"}, path: "f", deny: true, code: 403, body: []string{"denied"}, not: []string{"query"}},
		{name: "a repository with no upstream", s: psetup{kind: "proxy", noSet: true}, path: "f", code: 502, body: []string{"has no upstream"}, not: []string{"query"}},
		{name: "a handler with no pool of clients", s: psetup{kind: "proxy", noUp: true}, path: "f", code: 502, body: []string{"has no upstream"}},
		{name: "a credential that cannot be opened is not the upstream's fault", s: psetup{kind: "proxy", sealed: true}, path: "f", code: 503,
			body: []string{`"info":{"code":"seal_unavailable"}`}, not: []string{"query find"}},
		{name: "the database fails on the cached file", s: psetup{kind: "proxy", world: pworld{findErr: true}}, path: "f", code: 503, not: []string{"server ", "query missed"}},
		{name: "a file whose digest is blocked is not served", s: psetup{kind: "proxy", blocks: []string{"sha256:" + hello}, world: cached}, path: "f", code: 403,
			body: []string{"block list of this repository (by its digest)"}, not: []string{"server "}},
		{name: "another digest is not blocked", s: psetup{kind: "proxy", blocks: []string{"sha256:" + shaHex("other")}, world: cached}, path: "f", code: 500, body: []string{"the bytes of this file are missing"}, not: []string{"server "}},
		{name: "a path on the block list of the format raw", s: psetup{kind: "proxy", blocks: []string{"blockme"}}, path: "blockme", code: 403, not: []string{"server "}},
		{name: "another path is not blocked", s: psetup{kind: "proxy", blocks: []string{"blockme"}}, path: "f", code: 200, has: []string{"server GET /f"}},
		{name: "a layout leaves the paths to its own checks", s: psetup{kind: "proxy", layout: pPlain, blocks: []string{"blockme"}}, path: "blockme", code: 200, has: []string{"server GET /blockme"}},
		{name: "a file of the cache that is trusted for ever", s: psetup{kind: "proxy", world: cached}, path: "f", code: 500, body: []string{"the bytes of this file are missing"}, not: []string{"server ", "query missed"}, times: map[string]int{"query find": 2}},
		{name: "a file of the cache with a TTL that is not over", s: psetup{kind: "proxy", layout: pTTL, world: cached}, path: "f", code: 500, body: []string{"the bytes of this file are missing"}, not: []string{"server "}, times: map[string]int{"query find": 2}},
		{name: "a file of the cache with a TTL that is over", s: psetup{kind: "proxy", layout: pTTL, world: pworld{asset: true, digest: hello, checked: 900}}, path: "f", code: 200, has: []string{"server GET /f"}, not: []string{"query missed"}},
		{name: "a TTL that ends this very second", s: psetup{kind: "proxy", layout: pTTL, world: pworld{asset: true, digest: hello, checked: 900}}, path: "f", code: 200, has: []string{"server GET /f"}},
		{name: "a TTL that has one second left", s: psetup{kind: "proxy", layout: pTTL, world: pworld{asset: true, digest: hello, checked: 901}}, path: "f", code: 500, body: []string{"the bytes of this file are missing"}, not: []string{"server "}},
		{name: "a TTL of for ever, whatever the age", s: psetup{kind: "proxy", layout: pFull, world: pworld{asset: true, digest: hello, checked: 1}}, path: "f", code: 500, body: []string{"the bytes of this file are missing"}, not: []string{"server "}},
		{name: "a file that the upstream lately had not", s: psetup{kind: "proxy", world: pworld{missed: true}}, path: "f", code: 404, body: []string{"the upstream said so lately"}, not: []string{"server "}},
		{name: "the database fails on the list of misses", s: psetup{kind: "proxy", world: pworld{missedErr: true}}, path: "f", code: 503, not: []string{"server "}},
		{name: "a HEAD of a file that is not cached asks the upstream for the head", s: psetup{kind: "proxy"}, method: "HEAD", path: "f", code: 200, has: []string{"server HEAD /f"}, not: []string{"INSERT INTO assets"}},
		{name: "a HEAD of a file that is cached and old is a fetch", s: psetup{kind: "proxy", layout: pTTL, world: pworld{asset: true, digest: hello, checked: 1}}, method: "HEAD", path: "f", code: 200, has: []string{"server GET /f"}, not: []string{"query missed"}},
		{name: "the path that was found missing is the one that is asked about", s: psetup{kind: "proxy", layout: pNamed, world: pworld{missed: true, missedAs: "raw:a/b"}}, path: "a/b", code: 404, body: []string{"the upstream said so lately"}, not: []string{"server "}},
		{name: "a file that nobody has is fetched and kept", s: psetup{kind: "proxy"}, path: "f", code: 200, body: []string{"hello"}, has: []string{"query missed", "server GET /f", "INSERT INTO assets"}},
		{name: "a file that the upstream has not", s: psetup{kind: "proxy", status: 404}, path: "f", code: 404, has: []string{"INSERT INTO upstream_misses"}},
		{name: "a body that is cut after the status is a cut connection", s: psetup{kind: "proxy", cut: true}, path: "f", code: 200, body: []string{"net/http: abort Handler"}},
		{name: "a request that waits for the fetch that ends well reads the file", s: psetup{kind: "proxy", world: pworld{asset: true, digest: hello, checked: 1, findErr: false}, layout: pTTL}, path: "f", follow: 1, code: 500, body: []string{"the bytes of this file are missing"},
			has: []string{"query find"}, not: []string{"server ", "query missed"}},
		{name: "a request that waits for a fetch that stored nothing", s: psetup{kind: "proxy"}, path: "f", follow: 1, code: 502, body: []string{"did not end well: try again"}, not: []string{"server "}},
		{name: "a request that waits for a file that is missing", s: psetup{kind: "proxy"}, path: "f", follow: 2, code: 404, body: []string{"no such file"}, not: []string{"server ", "the upstream said"}},
		{name: "a request that waits for a fetch that failed", s: psetup{kind: "proxy"}, path: "f", follow: 3, code: 502, body: []string{"the store failed: try again"}, not: []string{"server "}},
		{name: "a request that waits for a fetch that failed is answered from the cache", s: psetup{kind: "proxy", layout: pTTL, world: pworld{asset: true, digest: hello, checked: 1}}, path: "f", follow: 4, code: 500,
			head: map[string]string{"Warning": `110 godepot "Response is stale"`}, body: []string{"the bytes of this file are missing"}, not: []string{"server "}},
		{name: "the same without a copy in the cache", s: psetup{kind: "proxy"}, path: "f", follow: 4, code: 502, head: map[string]string{"Warning": "-"}, body: []string{"the upstream cannot be used"}},
		{name: "a request that is cancelled while it waits says nothing", s: psetup{kind: "proxy", timeout: true}, path: "f", follow: 1, code: 200, body: []string{"|"}, not: []string{"server ", "did not end"}},
	} {
		t.Run(c.name, func(t *testing.T) { c.check(t, c.run(srv)) })
	}
}
