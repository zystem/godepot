package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/testutil"
)

const rawSettings = `{
 "repositories": [{"name": "files", "format": "raw", "kind": "hosted"}],
 "grants": [{"account": "ci-build", "repositories": ["files"], "actions": ["read", "write"]}]
}`

// The whole program with a real rqlite and a real blobgate: the accounts and the token are made by the commands, a file is written and read by HTTP, and a change of the settings is taken while it runs.
func TestRawThroughTheProgram(t *testing.T) {
	standEnv(t)
	r := &rawRun{t: t, ctx: context.Background(), base: "http://127.0.0.1:18170"}
	if err := testutil.Reset(r.ctx, mustDB(t)); err != nil {
		t.Fatal(err)
	}
	week := 7
	r.store = putSettings(t, rawSettings, &settings.Limits{TokenMaxDays: &week})
	r.makeAccountAndToken()
	r.startServing()
	r.bigFile()
	r.settingsChange()
	r.listAndMetrics()
	r.stopServing()
}

// rawRun is what the steps of TestRawThroughTheProgram share: the settings, the token and the running program.
type rawRun struct {
	t     *testing.T
	ctx   context.Context
	base  string
	store *settings.Store
	tok   string
	a     *app
	stop  context.CancelFunc
	done  chan error
}

// makeAccountAndToken runs the commands that make an account and a token, and the ways they are refused.
func (r *rawRun) makeAccountAndToken() {
	t := r.t
	if code, out, errs := runCmd("validate"); code != 0 || !strings.Contains(out, "settings of the database: ok (1 repositories, 1 rights)") {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	if code, out, _ := runCmd("new-account", "ci-build", "-robot"); code != 0 || !strings.Contains(out, "account ci-build (robot) made") {
		t.Fatalf("new-account: %d %q", code, out)
	}
	if code, _, errs := runCmd("new-account", "ci-build"); code != exitFailed || !strings.Contains(errs, "exists") {
		t.Fatalf("a second account of the name: %d %q", code, errs)
	}
	if code, _, _ := runCmd("new-account", "ci$x"); code != exitFailed {
		t.Fatalf("a name with $: %d", code)
	}
	if code, _, _ := runCmd("new-account"); code != exitUsage {
		t.Fatalf("no name: %d", code)
	}
	if code, _, errs := runCmd("validate", "extra"); code != exitUsage || !strings.Contains(errs, "takes no arguments") {
		t.Fatalf("an argument: %d %q", code, errs)
	}
	r.makeAToken()
}

// makeAToken: a token needs a life, a scope, and a life that is not longer than the longest; a good one is shown once.
func (r *rawRun) makeAToken() {
	t := r.t
	for _, args := range [][]string{
		{"new-token", "ci-build", "-repositories", "files", "-actions", "read"},
		{"new-token", "ci-build", "-life", "1h", "-actions", "read"},
		{"new-token", "ci-build", "-life", "1h", "-repositories", "files"},
		{"new-token", "ci-build", "-life", "200h", "-repositories", "files", "-actions", "read"},
		{"new-token", "nobody", "-life", "1h", "-repositories", "files", "-actions", "read"},
	} {
		if code, out, _ := runCmd(args...); code != exitFailed || strings.Contains(out, "gd_") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	code, out, errs := runCmd("new-token", "ci-build", "-life", "2h", "-repositories", "files", "-actions", "read,write", "-note", "for the test")
	r.tok = strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(r.tok, "gd_") || strings.Contains(errs, r.tok) || !strings.Contains(errs, "only time") {
		t.Fatalf("new-token: %d %q %q", code, out, errs)
	}
}

func (r *rawRun) startServing() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort, cfg.CollectEvery = 18170, 18171, time.Second
	r.a = newApp(cfg, os.Stdout, &bytes.Buffer{}) // the log is not wanted in the output of the test
	sctx, stop := context.WithCancel(r.ctx)
	r.stop = stop
	r.done = make(chan error, 1)
	go func() { r.done <- r.a.serve(sctx) }()
}

// call asks the program, and tries again while it is not yet there.
func (r *rawRun) call(method, path, token string, body io.Reader, hdr ...string) (int, []byte) {
	t := r.t
	t.Helper()
	var resp *http.Response
	var err error
	for i := 0; i < 50; i++ {
		req, _ := http.NewRequest(method, r.base+path, body)
		if token != "" {
			req.SetBasicAuth("x", token)
		}
		for j := 0; j+1 < len(hdr); j += 2 {
			req.Header.Set(hdr[j], hdr[j+1])
		}
		if resp, err = http.DefaultClient.Do(req); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// bigFile writes a file bigger than one block of blobgate and reads it back, whole and by range.
func (r *rawRun) bigFile() {
	t := r.t
	data := make([]byte, 20<<20+123)
	_, _ = rand.Read(data)
	if c, b := r.call("PUT", "/repository/files/big/data.bin", r.tok, bytes.NewReader(data)); c != 201 {
		t.Fatalf("put: %d %s", c, b)
	}
	if c, b := r.call("GET", "/repository/files/big/data.bin", r.tok, nil); c != 200 || !bytes.Equal(b, data) {
		t.Fatalf("get: %d, %d bytes of %d", c, len(b), len(data))
	}
	if c, b := r.call("GET", "/repository/files/big/data.bin", r.tok, nil, "Range", "bytes=10000000-10000099"); c != 206 || !bytes.Equal(b, data[10000000:10000100]) {
		t.Fatalf("range: %d", c)
	}
	if c, _ := r.call("GET", "/repository/files/big/data.bin", "", nil); c != 401 {
		t.Fatalf("no token: %d", c)
	}
	if c, _ := r.call("GET", "/repository/docs/x", r.tok, nil); c != 404 {
		t.Fatalf("a repository that is not in the file: %d", c)
	}
}

func (r *rawRun) waitFor(what string, ok func() bool) {
	r.t.Helper()
	for i := 0; i < 100; i++ {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatalf("%s did not happen", what)
}

// settingsChange: what is changed in the database (by another replica, say) is taken into use by itself; settings that are not right are refused and those in use stay.
func (r *rawRun) settingsChange() {
	t := r.t
	if err := r.store.Set(r.ctx, settings.KindRepository, "docs", &settings.Repo{Name: "docs", Format: "raw", Kind: "hosted"}, "test"); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the new repository", func() bool { c, _ := r.call("GET", "/repository/docs/x", r.tok, nil); return c == 403 })
	if _, err := mustDB(t).Exec(r.ctx, meta.S(`UPDATE config SET body = '{"name":"files","format":"nonsense","kind":"hosted"}' WHERE kind = 'repository' AND name = 'files'`),
		meta.S(`UPDATE config_rev SET rev = rev + 1`)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testutil.Reset(context.Background(), mustDB(t)) }) // the settings of this test, one of them broken, must not stop the tests that follow
	_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
	time.Sleep(500 * time.Millisecond)
	if c, _ := r.call("GET", "/repository/files/big/data.bin", r.tok, nil, "Range", "bytes=0-9"); c != 206 {
		t.Fatalf("after settings that are not right the ones in use stay: %d", c)
	}
}

func (r *rawRun) listAndMetrics() {
	t := r.t
	if c, b := r.call("GET", "/repository/files/", r.tok, nil); c != 200 || !strings.Contains(string(b), "big/data.bin") {
		t.Fatalf("list: %d %s", c, b)
	}
	if c, b := r.call("GET", "/", "", nil); c == 0 {
		t.Fatalf("%s", b)
	}
	m := &bytes.Buffer{}
	r.a.reg.Render(m)
	for _, want := range []string{`godepot_writes_total{repo="files"} 1`, `godepot_refused_total{reason="unauthenticated"}`} {
		if !strings.Contains(m.String(), want) {
			t.Errorf("the metrics lack %s:\n%s", want, m)
		}
	}
}

func (r *rawRun) stopServing() {
	r.stop()
	select {
	case err := <-r.done:
		if err != nil {
			r.t.Fatalf("serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		r.t.Fatal("serve did not end")
	}
}

func mustDB(t *testing.T) *rqliteDB {
	t.Helper()
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	return newApp(cfg, io.Discard, io.Discard).db
}

type rqliteDB = meta.Rqlite
