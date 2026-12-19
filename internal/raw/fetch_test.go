package raw

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/upstream"
)

var fnormRE = regexp.MustCompile(`[0-9a-f]{16}|127\.0\.0\.1:[0-9]+`)

func fnorm(s string) string { return fnormRE.ReplaceAllString(s, "X") }

type flog struct {
	mu sync.Mutex
	l  []string
}

func (w *flog) add(s string) { w.mu.Lock(); w.l = append(w.l, fnorm(s)); w.mu.Unlock() }

type fdb struct {
	w       *flog
	paused  bool
	state   string
	execs   int
	failAt  int    // the Exec that fails (0: none)
	failHow string // "unavail" or a refusal word
}

func (d *fdb) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.w.add(fmt.Sprint("query ", strings.Join(strings.Fields(s.SQL), " "), s.Args))
	if d.paused && strings.HasPrefix(s.SQL, "SELECT pause_until") {
		return meta.Rows{{int64(9999999999), "last error"}}, nil
	}
	if strings.HasPrefix(s.SQL, "SELECT key, state FROM blobs") {
		return meta.Rows{{"blobs/k", d.state}}, nil
	}
	return nil, nil
}

func (d *fdb) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.execs++
	var parts []string
	for _, s := range stmts {
		parts = append(parts, fmt.Sprintf("%+v", s))
	}
	d.w.add(fmt.Sprint("exec ", strings.Join(parts, " | ")))
	if d.failAt > 0 && d.execs == d.failAt {
		if d.failHow == "unavail" {
			return nil, &meta.Unavailable{Msg: "down"}
		}
		return nil, &meta.Refused{Why: d.failHow}
	}
	return make([]int64, len(stmts)), nil
}

type fstore struct {
	w    *flog
	mode int // 0 good; 1 fails after reading all; 2 fails at once
	link bool
}

func (s *fstore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	s.w.add("put " + key)
	if s.mode == 2 {
		return 0, errors.New("store down")
	}
	n, err := io.Copy(io.Discard, r)
	if err != nil {
		s.w.add("put read error " + err.Error())
		return n, err
	}
	if s.mode == 1 {
		return n, errors.New("store full")
	}
	return n, nil
}
func (s *fstore) Link(context.Context, string, string, int64) (bool, error) {
	s.w.add("link")
	return s.link, nil
}
func (s *fstore) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	s.w.add("get")
	return nil, blob.ErrNotFound
}
func (s *fstore) Delete(_ context.Context, key string) error                 { s.w.add("delete " + key); return nil }
func (s *fstore) List(context.Context, string, func(blob.Entry) error) error { return nil }

// what the upstream does
type fscen struct {
	status int
	etag   string
	ctype  string
	sum    string // X-Checksum-Sha256
	body   string
	cut    bool // the body is shorter than Content-Length
	nolen  bool // chunked
	retry  string
}

var fsrv struct {
	mu sync.Mutex
	sc *fscen
	w  *flog
}

func fhandler(w http.ResponseWriter, r *http.Request) {
	fsrv.mu.Lock()
	sc, lw := fsrv.sc, fsrv.w
	fsrv.mu.Unlock()
	lw.add(fmt.Sprint("server ", r.Method, " ", r.URL.Path, " inm=", r.Header.Get("If-None-Match"), " x=", r.Header.Get("X-Src")))
	h := w.Header()
	if sc.etag != "" {
		h.Set("ETag", sc.etag)
	}
	if sc.ctype != "" {
		h.Set("Content-Type", sc.ctype)
	} else {
		h["Content-Type"] = nil
	}
	if sc.sum != "" {
		h.Set("X-Checksum-Sha256", sc.sum)
	}
	if sc.retry != "" {
		h.Set("Retry-After", sc.retry)
	}
	if sc.status != 200 {
		w.WriteHeader(sc.status)
		_, _ = io.WriteString(w, "no")
		return
	}
	if !sc.nolen {
		n := len(sc.body)
		if sc.cut {
			n += 10
		}
		h.Set("Content-Length", fmt.Sprint(n))
	}
	w.WriteHeader(200)
	_, _ = io.WriteString(w, sc.body)
	if sc.cut {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

type fout struct {
	code   int
	header http.Header
	body   string
	ferr   string
	abort  bool
	log    []string
	counts string
}

func shaHex(s string) string { x := sha256.Sum256([]byte(s)); return hex.EncodeToString(x[:]) }

type fcase struct {
	sc        fscen
	old       *asset
	immutable bool
	blockSum  string
	layout    int // 0 none, 1 Source nil, 2 no source, 3 source error, 4 path, 5 url, 6 url on another host
	srcSHA    string
	also      int // 0 none, 1 right, 2 wrong
	srcHeader bool
	busy      bool
	paused    bool
	failAt    int
	failHow   string
	storeMode int
	link      bool
	kind      string
	hasUp     bool
	path      string
	state     string
}

func frun(t *testing.T, c fcase, srv *httptest.Server) fout {
	lw := &flog{}
	fsrv.mu.Lock()
	fsrv.sc, fsrv.w = &c.sc, lw
	fsrv.mu.Unlock()
	db := &fdb{w: lw, state: c.state, paused: c.paused, failAt: c.failAt, failHow: c.failHow}
	st := &fstore{w: lw, mode: c.storeMode, link: c.link}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	refused := reg.Counter("refused", "x", "reason")
	stale := reg.Counter("stale", "x", "repo")
	changed := reg.Counter("changed", "x", "repo")
	h := &Raw{
		Blobs: &blob.Layer{DB: db, Store: st, Now: fixed}, DB: db, Audit: &audit.Log{DB: db, Now: fixed},
		Refused: refused, Now: fixed,
	}
	if c.hasUp {
		h.Up = &upstream.Pool{M: &upstream.Metrics{Stale: stale, Changed: changed}}
	}
	if c.busy {
		h.Downloads = format.NewGate(1, 0)
		_, _ = h.Downloads.Acquire(context.Background())
	}
	up := settings.Upstream{URL: srv.URL, AllowPrivate: true}
	if c.immutable {
		up.ImmutablePaths = []string{"**"}
	}
	if c.blockSum != "" {
		up.Block = []string{"sha256:" + c.blockSum}
	}
	repo := &settings.Repo{Name: "r", Kind: c.kind, Upstream: &up}
	cl, err := upstream.New("r", up, db, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	cl.Now = fixed
	if c.layout > 0 {
		h.Layout = &Layout{}
		if c.layout > 1 {
			h.Layout.Source = func(_ context.Context, _ *Raw, _ format.Request, path string) (*Source, error) {
				lw.add("source " + path)
				return fsource(c, srv.URL, path)
			}
		}
	}
	q := format.Request{Repo: repo, Path: c.path, Principal: &auth.Principal{}, Authorize: func(http.ResponseWriter, string, string) bool { return true }}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/raw/r/"+c.path, nil)
	var ferr error
	var abort bool
	func() {
		defer func() {
			if p := recover(); p != nil {
				ferr = fmt.Errorf("panic %v", p)
			}
		}()
		ferr, abort = h.fetch(rec, r, q, cl, c.old)
	}()
	o := fout{code: rec.Code, header: rec.Header(), body: fnorm(rec.Body.String()), abort: abort, log: lw.l}
	if ferr != nil {
		o.ferr = fnorm(ferr.Error())
	}
	o.counts = fmt.Sprint("upstream=", refused.Value("upstream"), " busy=", refused.Value("busy"), " conflict=", refused.Value("conflict"),
		" stale=", stale.Value("r"), " changed=", changed.Value("r"))
	return o
}

// fsource is what the layout of the case says of the file: where it is, and what the upstream names of it.
func fsource(c fcase, base, path string) (*Source, error) {
	var s *Source
	switch c.layout {
	case 2:
		return nil, ErrNoSource
	case 3:
		return nil, errors.New("layout failed")
	case 4:
		s = &Source{Path: "via/" + path}
	case 5:
		s = &Source{URL: base + "/direct/" + path}
	default: // another host than the upstream's
		other, _ := url.Parse(base)
		s = &Source{URL: "http://" + strings.Replace(other.Host, "127.0.0.1", "localhost", 1) + "/elsewhere"}
	}
	s.SHA256 = c.srcSHA
	if c.srcHeader {
		s.Header = http.Header{"X-Src": {"yes"}}
	}
	switch c.also {
	case 1:
		sum := sha512.Sum512([]byte(c.sc.body))
		s.Also = &Hash{New: func() hash.Hash { return sha512.New() }, Sum: sum[:]}
	case 2:
		s.Also = &Hash{New: func() hash.Hash { return sha512.New() }, Sum: []byte("wrong")}
	}
	return s, nil
}

// fwant is what a case of TestFetch expects.
type fwant struct {
	name  string
	c     fcase
	code  int
	ferr  string
	abort bool
	has   []string // pieces that the log must hold
	not   []string // pieces that it must not hold
	count string
	head  map[string]string // headers of the answer; "-" is none
	body  []string          // pieces of the body of the answer
	times map[string]int    // how many times a piece is in the log
}

func (c fwant) check(t *testing.T, o fout) {
	log := strings.Join(o.log, "\n")
	if o.code != c.code || o.abort != c.abort || (c.ferr == "") != (o.ferr == "") || !strings.Contains(o.ferr, c.ferr) {
		t.Fatalf("code %d, error %q, abort %v\n%s", o.code, o.ferr, o.abort, log)
	}
	checkCalls(t, log, c.has, c.not, c.times)
	if c.count != "" && o.counts != c.count {
		t.Errorf("counts %q, want %q", o.counts, c.count)
	}
	checkAnswer(t, o.body, c.body, o.header, c.head)
}

// checkCalls says whether the written-down calls hold the pieces that must be there, hold none of those that must not, and hold others as many times as said.
func checkCalls(t *testing.T, log string, has, not []string, times map[string]int) {
	t.Helper()
	for _, p := range has {
		if !strings.Contains(log, p) {
			t.Errorf("the calls do not hold %q:\n%s", p, log)
		}
	}
	for _, p := range not {
		if strings.Contains(log, p) {
			t.Errorf("the calls hold %q:\n%s", p, log)
		}
	}
	for p, n := range times {
		if got := strings.Count(log, p); got != n {
			t.Errorf("%q is in the calls %d times, want %d:\n%s", p, got, n, log)
		}
	}
}

// checkAnswer says whether the body of the answer holds the pieces, and the headers are as said ("-" is none).
func checkAnswer(t *testing.T, body string, pieces []string, header http.Header, want map[string]string) {
	t.Helper()
	for _, p := range pieces {
		if !strings.Contains(body, p) {
			t.Errorf("the body %q does not hold %q", body, p)
		}
	}
	for k, v := range want {
		if got := header.Get(k); got != v && (v != "-" || got != "") {
			t.Errorf("header %s is %q, want %q", k, got, v)
		}
	}
}

// A fetch against a database, a store and an upstream that are made up in the test: every call they get is written down, in order.
func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(fhandler))
	defer srv.Close()
	hello := shaHex("hello")
	old := func(digest, etag string) *asset {
		return &asset{id: "old1", component: "c", digest: digest, etag: etag}
	}
	for _, c := range []fwant{
		{name: "a new file is kept and sent", c: fcase{sc: fscen{status: 200, body: "hello", ctype: "text/plain"}, link: true},
			code: 200, has: []string{"INSERT INTO assets", "INSERT INTO components"}, count: "upstream=0 busy=0 conflict=0 stale=0 changed=0",
			head: map[string]string{"Content-Type": "text/plain", "X-Content-Type-Options": "nosniff", "Content-Security-Policy": "sandbox", "Content-Length": "5"}},
		{name: "no Content-Type is a stream of bytes", c: fcase{sc: fscen{status: 200, body: "hello"}, link: true},
			code: 200, head: map[string]string{"Content-Type": "application/octet-stream"}},
		{name: "a chunked answer has no length", c: fcase{sc: fscen{status: 200, body: strings.Repeat("a", 5000), nolen: true}, link: true},
			code: 200, head: map[string]string{"Content-Length": "-"}},
		{name: "the Content-Type that is kept is 255 bytes at most", c: fcase{sc: fscen{status: 200, body: "hello", ctype: strings.Repeat("t", 300)}, link: true},
			code: 200, has: []string{strings.Repeat("t", 255) + " "}, not: []string{strings.Repeat("t", 256)}, head: map[string]string{"Content-Type": strings.Repeat("t", 255)}},
		{name: "the ETag of what is cached is sent", c: fcase{sc: fscen{status: 304}, old: old(hello, `"e0"`)},
			code: 404, has: []string{`inm="e0"`, "UPDATE assets SET checked_at"}},
		{name: "304 touches the cached file", c: fcase{sc: fscen{status: 304}, old: old(hello, "")},
			code: 404, has: []string{"UPDATE assets SET checked_at"}},
		{name: "a file the upstream dropped stays", c: fcase{sc: fscen{status: 404}, old: old(hello, "")},
			code: 404, has: []string{"UPDATE assets SET checked_at"}, not: []string{"upstream_misses"}},
		{name: "a file that nobody has is remembered as missing", c: fcase{sc: fscen{status: 404}},
			code: 404, ferr: "the upstream has no such file", has: []string{"INSERT INTO upstream_misses", "raw:f"}},
		{name: "another status is a bad gateway", c: fcase{sc: fscen{status: 418}},
			code: 502, ferr: "the upstream answered 418", body: []string{"the upstream answered 418"}},
		{name: "an empty file has a length", c: fcase{sc: fscen{status: 200, body: ""}, link: true},
			code: 200, head: map[string]string{"Content-Length": "0"}},
		{name: "a Content-Type of 256 bytes is cut", c: fcase{sc: fscen{status: 200, body: "hello", ctype: strings.Repeat("t", 256)}, link: true},
			code: 200, head: map[string]string{"Content-Type": strings.Repeat("t", 255)}},
		{name: "an error of the upstream is a pause", c: fcase{sc: fscen{status: 500}},
			code: 503, ferr: "answered 500", has: []string{"INSERT INTO upstream_state"}},
		{name: "a paused upstream is told so", c: fcase{sc: fscen{status: 200, body: "hello"}, paused: true},
			code: 503, ferr: "paused", not: []string{"server "}},
		{name: "a layout that has no such file", c: fcase{layout: 2, sc: fscen{status: 200, body: "hello"}},
			code: 404, ferr: "the upstream has no such file", not: []string{"server "}},
		{name: "a layout that fails", c: fcase{layout: 3, sc: fscen{status: 200, body: "hello"}},
			code: 502, ferr: "layout failed", not: []string{"server "}},
		{name: "a layout names the path", c: fcase{layout: 4, srcHeader: true, link: true, sc: fscen{status: 200, body: "hello"}},
			code: 200, has: []string{"source f", "server GET /via/f", "x=yes"}},
		{name: "a layout names an address", c: fcase{layout: 5, link: true, sc: fscen{status: 200, body: "hello"}},
			code: 200, has: []string{"server GET /direct/f"}},
		{name: "a layout names a host that is not the upstream's", c: fcase{layout: 6, sc: fscen{status: 200, body: "hello"}},
			code: 502, ferr: "not in file_hosts", not: []string{"server "}},
		{name: "a file that cannot change and is the same", c: fcase{immutable: true, link: true, old: old(hello, ""), sc: fscen{status: 200, body: "hello"}},
			code: 404, has: []string{"UPDATE assets SET checked_at"}, not: []string{"upstream_changed"}, count: "upstream=0 busy=0 conflict=0 stale=0 changed=0"},
		{name: "a file that cannot change and is not", c: fcase{immutable: true, link: true, hasUp: true, old: old(shaHex("before"), ""), sc: fscen{status: 200, body: "hello"}},
			code: 404, has: []string{"upstream_changed r f refused the upstream gave", "the cached", "UPDATE assets SET checked_at"}, count: "upstream=0 busy=0 conflict=0 stale=0 changed=1"},
		{name: "a file that cannot change and the store fails", c: fcase{immutable: true, storeMode: 2, old: old(hello, ""), sc: fscen{status: 200, body: "hello"}},
			code: 404, ferr: "store down", not: []string{"UPDATE assets SET checked_at"}},
		{name: "too many downloads", c: fcase{busy: true, sc: fscen{status: 200, body: "hello"}},
			code: 503, ferr: "busy", count: "upstream=0 busy=1 conflict=0 stale=0 changed=0", head: map[string]string{"Retry-After": "5"}},
		{name: "bytes that are not the named ones, when nothing was sent yet", c: fcase{hasUp: true, link: true, sc: fscen{status: 200, body: "x", sum: shaHex("other")}},
			code: 502, ferr: "digest", has: []string{"upstream_changed r f refused the bytes do not have the digest"}, count: "upstream=1 busy=0 conflict=0 stale=0 changed=1",
			head: map[string]string{"Content-Length": "-"}},
		{name: "bytes that are not the named ones, when the status was sent", c: fcase{hasUp: true, link: true, sc: fscen{status: 200, body: "hello", sum: shaHex("other")}},
			code: 200, abort: true, ferr: "digest", has: []string{"upstream_changed"}, count: "upstream=0 busy=0 conflict=0 stale=0 changed=1"},
		{name: "a digest of the layout wins over the one of the upstream", c: fcase{layout: 4, link: true, srcSHA: shaHex("other"), sc: fscen{status: 200, body: "x", sum: shaHex("x")}},
			code: 502, ferr: "digest"},
		{name: "a digest in capitals is read", c: fcase{link: true, sc: fscen{status: 200, body: "hello", sum: strings.ToUpper(hello)}},
			code: 200},
		{name: "a digest that is not one is not asked", c: fcase{link: true, sc: fscen{status: 200, body: "hello", sum: "zz"}},
			code: 200},
		{name: "a second hash that is wrong", c: fcase{layout: 4, also: 2, link: true, sc: fscen{status: 200, body: "x"}},
			code: 502, ferr: "digest", has: []string{"upstream_changed"}},
		{name: "a second hash that is right", c: fcase{layout: 4, also: 1, link: true, sc: fscen{status: 200, body: "hello"}},
			code: 200},
		{name: "a digest on the block list is never kept", c: fcase{blockSum: shaHex("x"), link: true, sc: fscen{status: 200, body: "x"}},
			code: 403, ferr: "block list", has: []string{"blocked r f refused", "the bytes are on the block list by their digest"}, head: map[string]string{"Content-Length": "-"}},
		{name: "another digest is not blocked", c: fcase{blockSum: shaHex("other"), link: true, sc: fscen{status: 200, body: "x"}},
			code: 200, not: []string{"blocked"}},
		{name: "a body that is cut is the upstream's fault", c: fcase{link: true, sc: fscen{status: 200, body: "hello", cut: true}},
			code: 200, abort: true, ferr: "unexpected EOF", has: []string{"INSERT INTO upstream_state"}},
		{name: "a store that fails is not the upstream's fault", c: fcase{storeMode: 2, sc: fscen{status: 200, body: "hello"}},
			code: 502, ferr: "store down", not: []string{"INSERT INTO upstream_state"}, count: "upstream=1 busy=0 conflict=0 stale=0 changed=0"},
		{name: "a refused commit leaves the file uncached", c: fcase{link: true, failAt: 7, failHow: "changed", sc: fscen{status: 200, body: "hello"}},
			code: 200, has: []string{"INSERT INTO assets"}, times: map[string]int{"DELETE FROM uploads WHERE id": 2}},
		{name: "a commit that is cut by the database leaves the file uncached", c: fcase{link: true, failAt: 7, failHow: "unavail", sc: fscen{status: 200, body: "hello"}},
			code: 200, has: []string{"INSERT INTO assets"}, times: map[string]int{"DELETE FROM uploads WHERE id": 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.c.path, c.c.kind, c.c.state = "f", "proxy", "incoming"
			c.check(t, frun(t, c.c, srv))
		})
	}
}
