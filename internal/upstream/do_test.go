package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/settings"
)

// dscript is what the upstream of a test of Do answers.
type dscript struct {
	first, second int    // the status of the first request, and of the one that carries a token
	challenge     string // "good": a token service on this server; "badscheme": Basic; "": none
	tokenCode     int    // the answer of the token service; 0: it hangs up
	tokenBody     string
	retryAfter    string
	hit           func() // called when the main resource is asked, before it answers
}

// dlogMu guards the log of a test: the server and the database write to it from other goroutines.
var dlogMu sync.Mutex

func dlogAdd(log *[]string, line string) {
	dlogMu.Lock()
	defer dlogMu.Unlock()
	*log = append(*log, line)
}

var dserver struct {
	mu  sync.Mutex
	s   dscript
	log *[]string
}

func dhandler(w http.ResponseWriter, r *http.Request) {
	dserver.mu.Lock()
	s, log := dserver.s, dserver.log
	dserver.mu.Unlock()
	dlogAdd(log, fmt.Sprint("server ", r.Method, " ", r.URL.Path, " bearer=", strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "), " x=", r.Header.Get("X-A")))
	if r.URL.Path == "/token" {
		if s.tokenCode == 0 {
			if hj, ok := w.(http.Hijacker); ok {
				c, _, _ := hj.Hijack()
				_ = c.Close()
			}
			return
		}
		w.WriteHeader(s.tokenCode)
		_, _ = io.WriteString(w, s.tokenBody)
		return
	}
	if s.hit != nil {
		s.hit()
	}
	code := s.first
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer tok") {
		code = s.second
	}
	if s.retryAfter != "" {
		w.Header().Set("Retry-After", s.retryAfter)
	}
	switch {
	case code == 401 && s.challenge == "good":
		w.Header().Set("WWW-Authenticate", `Bearer realm="http://`+r.Host+`/token",service="svc",scope="repo:x"`)
	case code == 401 && s.challenge == "badscheme":
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
	}
	w.WriteHeader(code)
	_, _ = io.WriteString(w, "body")
}

// ddb writes down the calls of the pause, and says that the upstream is paused when the test wants it.
type ddb struct {
	log    *[]string
	paused bool
}

func (d *ddb) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	dlogAdd(d.log, "query "+strings.Fields(s.SQL)[1])
	if d.paused && strings.Contains(s.SQL, "pause_until, last_error") {
		return meta.Rows{{int64(9999999999), "earlier"}}, nil
	}
	return nil, nil
}

func (d *ddb) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	for _, s := range stmts {
		dlogAdd(d.log, "exec "+strings.Fields(s.SQL)[0]+" "+strings.Join(strings.Fields(s.SQL)[1:3], " ")+fmt.Sprint(s.Args))
	}
	return make([]int64, len(stmts)), nil
}

type dcase struct {
	name     string
	s        dscript
	pass     string
	token    string
	private  bool // AllowPrivate is off
	dead     bool // nothing listens at the address
	paused   bool
	full     bool // every slot is taken, and the request ends after 30 ms
	slowTick bool // the rate is one in two seconds, the first tick is not there, and the request ends after 30 ms
	method   string
	// what must be
	status  int    // the status of the answer; 0: an error
	errIs   error  // errors.Is
	errType string // "fail": a *FailError; "paused"
	failed  int    // the status in the FailError
	retry   time.Duration
	log     []string // pieces that the calls must hold
	not     []string // pieces that they must not
	rq, er  int64
	toks    int
}

// dresult is what a request ended with, and what was left of it.
type dresult struct {
	resp *http.Response
	err  error
	log  string
	cl   *Client
	m    *Metrics
}

func (c dcase) run(t *testing.T, srv *httptest.Server) dresult {
	t.Helper()
	var lines []string
	dserver.mu.Lock()
	dserver.s, dserver.log = c.s, &lines
	dserver.mu.Unlock()
	reg := metrics.New()
	m := &Metrics{Requests: reg.Counter("rq", "x", "repo"), Errors: reg.Counter("er", "x", "repo")}
	up := settings.Upstream{URL: srv.URL, AllowPrivate: !c.private, Username: "u"}
	if c.dead {
		up.URL = "http://127.0.0.1:1"
	}
	if c.slowTick {
		up.MaxPerSecond = 0.5
	}
	cl, err := New("r", up, &ddb{log: &lines, paused: c.paused}, m, c.pass, c.token)
	if err != nil {
		t.Fatal(err)
	}
	cl.Now = func() time.Time { return time.Unix(1000, 0) }
	ctx := context.Background()
	if c.full {
		for len(cl.slots) < cap(cl.slots) {
			cl.slots <- struct{}{}
		}
	}
	if c.full || c.slowTick {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancel()
	}
	method := c.method
	if method == "" {
		method = "GET"
	}
	resp, err := cl.doTarget(ctx, method, cl.base.String()+"/v/x", http.Header{"X-A": {"1"}})
	dlogMu.Lock()
	defer dlogMu.Unlock()
	return dresult{resp, err, strings.Join(lines, "\n"), cl, m}
}

func TestDoTarget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(dhandler))
	defer srv.Close()
	good := `{"token":"tok1","expires_in":300}`
	for _, c := range []dcase{
		{name: "an answer is the caller's, and the slot is kept until the body is closed", s: dscript{first: 200}, status: 200, rq: 1, log: []string{"server GET /v/x bearer=false x=1", "exec DELETE FROM"}, not: []string{"INSERT"}},
		{name: "a HEAD is sent as a HEAD", s: dscript{first: 200}, method: "HEAD", status: 200, rq: 1, log: []string{"server HEAD /v/x"}},
		{name: "a 404 is an answer, and the upstream worked", s: dscript{first: 404}, status: 404, rq: 1, log: []string{"exec DELETE FROM"}},
		{name: "a 304 is an answer", s: dscript{first: 304}, status: 304, rq: 1},
		{name: "a 401 with no credentials and no challenge is an answer", s: dscript{first: 401}, status: 401, rq: 1, not: []string{"INSERT"}},
		{name: "a pause that is on stops the request", s: dscript{first: 200}, paused: true, errType: "paused", er: 1, not: []string{"server "}},
		{name: "a 500 is an error and starts the pause", s: dscript{first: 500}, errType: "fail", failed: 500, rq: 1, er: 1, log: []string{"INSERT INTO", "answered 500"}, not: []string{"DELETE FROM"}},
		{name: "a 503 is an error", s: dscript{first: 503}, errType: "fail", failed: 503, rq: 1, er: 1},
		{name: "a 429 is an error, with the Retry-After of the upstream", s: dscript{first: 429, retryAfter: "30"}, errType: "fail", failed: 429, retry: 30 * time.Second, rq: 1, er: 1, log: []string{"[r 1 1030 answered 429]"}},
		{name: "a Retry-After that is no number is none", s: dscript{first: 500, retryAfter: "soon"}, errType: "fail", failed: 500, rq: 1, er: 1, log: []string{"[r 1 1005 answered 500]"}},
		{name: "credentials that are refused pause the upstream", s: dscript{first: 401}, pass: "p", errIs: ErrCredentials, rq: 1, er: 1, log: []string{"answered 401 to the credentials"}},
		{name: "a token is refused the same", s: dscript{first: 401}, token: "tk", errIs: ErrCredentials, rq: 1, er: 1},
		{name: "a challenge is answered with a token and the request is sent again", s: dscript{first: 401, second: 200, challenge: "good", tokenCode: 200, tokenBody: good},
			status: 200, rq: 1, toks: 1, log: []string{"server GET /v/x bearer=false", "server GET /token", "server GET /v/x bearer=true"}},
		{name: "the request is sent again with the same headers", s: dscript{first: 401, second: 404, challenge: "good", tokenCode: 200, tokenBody: good}, status: 404, rq: 1, toks: 1, log: []string{"bearer=true x=1"}},
		{name: "a token service that refuses the credentials pauses the upstream", s: dscript{first: 401, challenge: "good", tokenCode: 401}, pass: "p", errIs: ErrCredentials, rq: 1, er: 1, toks: 0, log: []string{"INSERT INTO"}},
		{name: "a token service that refuses an anonymous request leaves the 401 as it is", s: dscript{first: 401, challenge: "good", tokenCode: 401}, status: 401, rq: 1},
		{name: "a token service that fails leaves the 401, and credentials are then refused", s: dscript{first: 401, challenge: "good", tokenCode: 500}, pass: "p", errIs: ErrCredentials, rq: 1, er: 1},
		{name: "a token service that hangs up the same", s: dscript{first: 401, challenge: "good", tokenCode: 0}, status: 401, rq: 1},
		{name: "a token that is not JSON is none", s: dscript{first: 401, challenge: "good", tokenCode: 200, tokenBody: "nope"}, status: 401, rq: 1},
		{name: "a challenge that is not a bearer one is none", s: dscript{first: 401, challenge: "badscheme"}, status: 401, rq: 1, not: []string{"/token"}},
		{name: "a 401 after a token is not the credentials' fault", s: dscript{first: 401, second: 401, challenge: "good", tokenCode: 200, tokenBody: good}, pass: "p", status: 401, rq: 1, toks: 1, not: []string{"INSERT"}},
		{name: "an error after a token is an error", s: dscript{first: 401, second: 500, challenge: "good", tokenCode: 200, tokenBody: good}, errType: "fail", failed: 500, rq: 1, er: 1, toks: 1},
		{name: "an upstream that does not answer", s: dscript{first: 200}, dead: true, errType: "fail", rq: 1, er: 1, log: []string{"INSERT INTO", "refused"}},
		{name: "settings that point at a private address are no fault of the upstream", s: dscript{first: 200}, private: true, errIs: ErrPrivate, not: []string{"INSERT", "server "}},
		{name: "a request that waits for a slot ends with its caller, and does not pause", s: dscript{first: 200}, full: true, errIs: context.DeadlineExceeded, not: []string{"server ", "INSERT"}},
		{name: "a request that waits for the rate gives the slot back", s: dscript{first: 200}, slowTick: true, errIs: context.DeadlineExceeded, not: []string{"server ", "INSERT"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := c.run(t, srv)
			c.checkOutcome(t, r)
			c.checkCounts(t, r)
			c.checkCalls(t, r.log)
		})
	}
}

// checkOutcome says whether the request ended as it must: an answer whose slot is kept until the body is closed, or the error that it must be, and no slot held after an error.
func (c dcase) checkOutcome(t *testing.T, r dresult) {
	t.Helper()
	if c.status != 0 {
		c.checkAnswer(t, r)
		return
	}
	c.checkError(t, r)
	if !c.full && len(r.cl.slots) != 0 {
		t.Fatalf("%d slots are held at the end of a request that failed", len(r.cl.slots))
	}
	if c.full && len(r.cl.slots) != cap(r.cl.slots) {
		t.Fatalf("the slots that the test took are %d of %d", len(r.cl.slots), cap(r.cl.slots))
	}
}

func (c dcase) checkAnswer(t *testing.T, r dresult) {
	t.Helper()
	if r.err != nil || r.resp == nil || r.resp.StatusCode != c.status {
		t.Fatalf("%v %v\n%s", r.resp, r.err, r.log)
	}
	if len(r.cl.slots) != 1 {
		t.Fatalf("the slot is not kept while the body is open: %d", len(r.cl.slots))
	}
	if b, _ := io.ReadAll(r.resp.Body); string(b) != "body" && c.method != "HEAD" && c.status != 304 {
		t.Fatalf("body %q", b)
	}
	_ = r.resp.Body.Close()
	_ = r.resp.Body.Close()
	if len(r.cl.slots) != 0 {
		t.Fatalf("the slot is not given back when the body is closed (twice): %d", len(r.cl.slots))
	}
}

func (c dcase) checkError(t *testing.T, r dresult) {
	t.Helper()
	switch c.errType {
	case "fail":
		var fe *FailError
		if !errors.As(r.err, &fe) || fe.Status != c.failed || fe.RetryAfter != c.retry {
			t.Fatalf("%T %v\n%s", r.err, r.err, r.log)
		}
	case "paused":
		var pe *PausedError
		if !errors.As(r.err, &pe) || pe.Last != "earlier" {
			t.Fatalf("%T %v", r.err, r.err)
		}
	default:
		sentinel := c.errIs == ErrPrivate || c.errIs == ErrCredentials
		if !errors.Is(r.err, c.errIs) || (sentinel && r.err != c.errIs) {
			t.Fatalf("%T %v, want %v\n%s", r.err, r.err, c.errIs, r.log)
		}
	}
}

func (c dcase) checkCounts(t *testing.T, r dresult) {
	t.Helper()
	if got := r.m.Requests.Value("r"); got != c.rq {
		t.Errorf("requests %v, want %v", got, c.rq)
	}
	if got := r.m.Errors.Value("r"); got != c.er {
		t.Errorf("errors %v, want %v", got, c.er)
	}
	if len(r.cl.toks) != c.toks {
		t.Errorf("%d tokens kept, want %d", len(r.cl.toks), c.toks)
	}
}

func (c dcase) checkCalls(t *testing.T, log string) {
	t.Helper()
	for _, p := range c.log {
		if !strings.Contains(log, p) {
			t.Errorf("the calls do not hold %q:\n%s", p, log)
		}
	}
	for _, p := range c.not {
		if strings.Contains(log, p) {
			t.Errorf("the calls hold %q:\n%s", p, log)
		}
	}
}

func TestDoTargetCallerGoesAway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(dhandler))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var lines []string
	dserver.mu.Lock()
	dserver.s, dserver.log = dscript{first: 200, hit: cancel}, &lines
	dserver.mu.Unlock()
	up := settings.Upstream{URL: srv.URL, AllowPrivate: true}
	cl, err := New("r", up, &ddb{log: &lines}, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// the server cancels the request while it is answering a request whose answer is slow to come: ask for a path that waits
	dserver.mu.Lock()
	dserver.s.hit = func() { cancel(); time.Sleep(100 * time.Millisecond) }
	dserver.mu.Unlock()
	_, err = cl.doTarget(ctx, "GET", cl.base.String()+"/v/x", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%T %v", err, err)
	}
	if strings.Contains(strings.Join(lines, "\n"), "INSERT") || len(cl.slots) != 0 {
		t.Fatalf("the caller's own end is no fault of the upstream, and gives the slot back: %d\n%v", len(cl.slots), lines)
	}
}
