package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/rqtest"
	"github.com/zystem/godepot/internal/seal"
)

func runCmd(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, os.Getenv, &out, &errb)
	return code, out.String(), errb.String()
}

func TestCommandLine(t *testing.T) {
	if code, out, _ := runCmd("version"); code != 0 || out != "godepot dev\n" {
		t.Fatalf("version: %d %q", code, out)
	}
	if code, out, _ := runCmd("help"); code != 0 || !strings.Contains(out, "reconcile") {
		t.Fatalf("help: %d %q", code, out)
	}
	if code, _, errs := runCmd(); code != exitUsage || !strings.Contains(errs, "usage:") {
		t.Fatalf("no command: %d %q", code, errs)
	}
	if code, _, errs := runCmd("push"); code != exitUsage || !strings.Contains(errs, `no command "push"`) {
		t.Fatalf("unknown: %d %q", code, errs)
	}
	if code, _, errs := runCmd("validate", "-fix"); code != exitUsage || !strings.Contains(errs, "-fix is for reconcile") {
		t.Fatalf("fix: %d %q", code, errs)
	}
	if code, _, errs := runCmd("validate", "-nope"); code != exitUsage {
		t.Fatalf("flag: %d %q", code, errs)
	}
}

func TestSettingsThatAreWrongStopTheCommand(t *testing.T) {
	for _, k := range []string{"GODEPOT_RQLITE_URL", "GODEPOT_BLOBGATE_URL", "GODEPOT_BLOBGATE_TENANT", "GODEPOT_BLOBGATE_SECRET", "GODEPOT_BLOBGATE_SECRET_FILE"} {
		t.Setenv(k, "")
	}
	code, _, errs := runCmd("validate")
	if code != exitFailed || !strings.Contains(errs, "GODEPOT_RQLITE_URL is required") {
		t.Fatalf("%d %q", code, errs)
	}
}

// With the database and blobgate of tools/test/blobgate-stand.py: the commands, from outside.
func TestCommandsAgainstTheStand(t *testing.T) {
	if os.Getenv("GODEPOT_BLOBGATE_URL") == "" || os.Getenv("GODEPOT_RQLITE_URL") == "" {
		t.Skip("GODEPOT_BLOBGATE_URL and GODEPOT_RQLITE_URL are not set (tools/test/blobgate-stand.py)")
	}
	rqtest.URL(t)
	keyFile := newSealKey(t)
	standKeyFileIsRequired(t, keyFile)
	standCommandsOfTheStore(t)
	standSealKey(t, keyFile)
	t.Setenv("GODEPOT_BLOBGATE_STORE", "no-such-store")
	if code, _, errs := runCmd("check"); code != exitFailed || errs == "" {
		t.Fatalf("a store that is not there: %d %q", code, errs)
	}
}

// standKeyFileIsRequired: validate and serve want the key file named; named, it is used from here on.
func standKeyFileIsRequired(t *testing.T, keyFile string) {
	t.Setenv("GODEPOT_SEAL_KEY_FILE", "")
	if code, _, errs := runCmd("validate"); code != exitFailed || !strings.Contains(errs, "GODEPOT_SEAL_KEY_FILE is required") {
		t.Fatalf("validate with no key file named: %d %q", code, errs)
	}
	if code, _, errs := runCmd("serve"); code != exitFailed || !strings.Contains(errs, "GODEPOT_SEAL_KEY_FILE is required") {
		t.Fatalf("serve with no key file named: %d %q", code, errs)
	}
	t.Setenv("GODEPOT_SEAL_KEY_FILE", keyFile)
}

// standCommandsOfTheStore runs validate, migrate, check and reconcile.
func standCommandsOfTheStore(t *testing.T) {
	if code, out, errs := runCmd("validate"); code != 0 || !strings.HasPrefix(out, "settings: ok\ndatabase: ok\nsettings of the database: ") || !strings.HasSuffix(out, "seal key: not made yet (serve makes it)\nstore: ok\n") {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	if code, out, errs := runCmd("migrate"); code != 0 || !strings.Contains(out, "the schema of the database is at version") {
		t.Fatalf("migrate: %d %q %q", code, out, errs)
	}
	if code, out, errs := runCmd("check"); code != 0 || !strings.HasPrefix(out, "ok: the store") {
		t.Fatalf("check: %d %q %q", code, out, errs)
	}
	if code, out, errs := runCmd("reconcile"); code != 0 || !strings.Contains(out, "dry: nothing was changed") {
		t.Fatalf("reconcile: %d %q %q", code, out, errs)
	}
	if code, out, _ := runCmd("reconcile", "-fix"); code != 0 || strings.Contains(out, "dry") {
		t.Fatalf("reconcile -fix: %d %q", code, out)
	}
}

// standSealKey: the seal key made for the database as serve would, moved to another file, reset.
func standSealKey(t *testing.T, keyFile string) {
	if _, _, err := seal.Open(context.Background(), meta.NewRqlite(os.Getenv("GODEPOT_RQLITE_URL")), keyFile, time.Now()); err != nil {
		t.Fatal(err)
	}
	newFile := keyFile + ".new"
	if code, _, errs := runCmd("reseal"); code != exitUsage || !strings.Contains(errs, "path of the new key file") {
		t.Fatalf("reseal with no file: %d %q", code, errs)
	}
	if code, out, errs := runCmd("reseal", newFile); code != 0 || !strings.HasPrefix(out, "0 secrets are sealed with the key of "+newFile) {
		t.Fatalf("reseal: %d %q %q", code, out, errs)
	}
	if code, _, errs := runCmd("validate"); code != exitFailed || !strings.Contains(errs, "holds another key") {
		t.Fatalf("validate with the old key: %d %q", code, errs)
	}
	standResetSealKey(t)
}

// standResetSealKey: the reset is refused without -yes, and with it the database has a key that fits.
func standResetSealKey(t *testing.T) {
	if code, _, errs := runCmd("reset-seal-key"); code != exitUsage || !strings.Contains(errs, "say -yes") {
		t.Fatalf("reset-seal-key without -yes: %d %q", code, errs)
	}
	if code, _, errs := runCmd("migrate", "-yes"); code != exitUsage || !strings.Contains(errs, "-yes is for reset-seal-key") {
		t.Fatalf("-yes elsewhere: %d %q", code, errs)
	}
	if code, out, errs := runCmd("reset-seal-key", "-yes"); code != 0 || !strings.HasPrefix(out, "the seal key of the database is reset; passwords removed: 0\n") {
		t.Fatalf("reset-seal-key: %d %q %q", code, out, errs)
	}
	if code, out, _ := runCmd("validate"); code != 0 || !strings.Contains(out, "seal key: ok") {
		t.Fatalf("validate after the reset: %d %q", code, out)
	}
}

// Two replicas of the background work: one holds the lease, the other waits; the one that lets go is replaced at once.
func TestOnlyOneReplicaDoesTheBackgroundWork(t *testing.T) {
	url := rqtest.URL(t)
	cfg, err := loadConfig(envOf(map[string]string{"GODEPOT_RQLITE_URL": url, "GODEPOT_BLOBGATE_URL": "http://127.0.0.1:1", "GODEPOT_BLOBGATE_TENANT": "t", "GODEPOT_BLOBGATE_SECRET": "a-secret-of-16-chars"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, b := newApp(cfg, os.Stdout, os.Stderr), newApp(cfg, os.Stdout, os.Stderr)
	if err := a.start(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(ctx, meta.S("DELETE FROM lease")); err != nil {
		t.Fatal(err)
	}
	a.pass(ctx)
	b.pass(ctx)
	if a.m.leader.Value() != 1 || b.m.leader.Value() != 0 || a.m.passes.Value("") != 1 || b.m.passes.Value("") != 0 {
		t.Fatalf("a: leader %d passes %d; b: leader %d passes %d", a.m.leader.Value(), a.m.passes.Value(""), b.m.leader.Value(), b.m.passes.Value(""))
	}
	if err := a.lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	b.pass(ctx)
	if b.m.leader.Value() != 1 || b.m.passes.Value("") != 1 {
		t.Fatalf("b did not take over: leader %d", b.m.leader.Value())
	}
	if err := b.lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

func standEnv(t *testing.T) {
	t.Helper()
	if os.Getenv("GODEPOT_BLOBGATE_URL") == "" || os.Getenv("GODEPOT_RQLITE_URL") == "" {
		t.Skip("GODEPOT_BLOBGATE_URL and GODEPOT_RQLITE_URL are not set (tools/test/blobgate-stand.py)")
	}
	rqtest.URL(t)
	newSealKey(t)
}

// newSealKey gives a test a key file of its own, and takes from the database the key that an earlier test left.
func newSealKey(t *testing.T) string {
	t.Helper()
	db := meta.NewRqlite(os.Getenv("GODEPOT_RQLITE_URL"))
	forget := func() {
		for _, sql := range []string{"DELETE FROM seal", "DELETE FROM secrets"} {
			_, _ = db.Exec(context.Background(), meta.S(sql)) // a database with no tables yet has nothing to remove
		}
	}
	forget()
	t.Cleanup(forget) // the key of this test must not stop a program that is run on the stand later
	path := filepath.Join(t.TempDir(), "seal.key")
	t.Setenv("GODEPOT_SEAL_KEY_FILE", path)
	return path
}

// serve: answers /healthz, /readyz and /metrics, does the background work as the leader, and on the end of its context lets go of the lease and returns.
func TestServe(t *testing.T) {
	standEnv(t)
	sv := &serveRun{t: t}
	sv.start()
	sv.answers()
	sv.metrics()
	sv.endsAndLetsGo()
}

// serveRun is what the steps of TestServe share: the program, its context and the channel that says it ended.
type serveRun struct {
	t    *testing.T
	a    *app
	stop context.CancelFunc
	done chan error
}

func (sv *serveRun) start() {
	t := sv.t
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort, cfg.CollectEvery = 18150, 18151, time.Second
	sv.a = newApp(cfg, os.Stdout, os.Stderr)
	if err := sv.a.start(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := sv.a.db.Exec(context.Background(), meta.S("DELETE FROM lease")); err != nil { // what an earlier test left
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	sv.stop = stop
	sv.done = make(chan error, 1)
	go func() { sv.done <- sv.a.serve(ctx) }()
}

func (sv *serveRun) get(url string) (int, string) {
	for i := 0; i < 50; i++ {
		resp, err := http.Get(url)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			return resp.StatusCode, string(b)
		}
		time.Sleep(100 * time.Millisecond)
	}
	sv.t.Fatalf("%s does not answer", url)
	return 0, ""
}

func (sv *serveRun) answers() {
	t := sv.t
	if c, b := sv.get("http://127.0.0.1:18150/healthz"); c != 200 || b != "ok\n" {
		t.Fatalf("healthz: %d %q", c, b)
	}
	if c, b := sv.get("http://127.0.0.1:18150/readyz"); c != 200 || !strings.Contains(b, `"status":"ready"`) {
		t.Fatalf("readyz: %d %q", c, b)
	}
}

func (sv *serveRun) metrics() {
	deadline := time.Now().Add(15 * time.Second)
	for sv.a.m.leader.Value() != 1 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if _, b := sv.get("http://127.0.0.1:18151/metrics"); !strings.Contains(b, "\ngodepot_up 1\n") || !strings.Contains(b, "\ngodepot_leader 1\n") {
		sv.t.Fatalf("metrics: %s", b)
	}
}

// endsAndLetsGo: serve ends when told to, the gauges go to 0 and the lease is let go.
func (sv *serveRun) endsAndLetsGo() {
	t, a := sv.t, sv.a
	sv.stop()
	select {
	case err := <-sv.done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not end")
	}
	if a.m.up.Value() != 0 || a.m.leader.Value() != 0 {
		t.Fatalf("up %d leader %d after the end", a.m.up.Value(), a.m.leader.Value())
	}
	rows, err := a.db.Query(context.Background(), meta.S(`SELECT until FROM lease WHERE name = 'background' AND holder = ?`, a.lease.Holder))
	if err != nil || len(rows) != 1 || meta.Int(rows[0][0]) != 0 {
		t.Fatalf("the lease was not let go: %v %v", rows, err)
	}
}

func TestServeStopsWhenAPortIsTaken(t *testing.T) {
	standEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:18160")
	if err != nil {
		t.Skip("the port is in use here")
	}
	defer func() { _ = ln.Close() }() // read side: a failed close loses nothing
	cfg, _ := loadConfig(os.Getenv)
	cfg.Port = 18160
	a := newApp(cfg, os.Stdout, os.Stderr)
	done := make(chan error, 1)
	go func() { done <- a.serve(context.Background()) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "18160") {
			t.Fatalf("got %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve went on with a port that is taken")
	}
}

// reconcile exits with 3 and names the blob when a live blob has no bytes.
func TestReconcileSaysWhenDataIsLost(t *testing.T) {
	standEnv(t)
	cfg, _ := loadConfig(os.Getenv)
	a := newApp(cfg, os.Stdout, os.Stderr)
	ctx := context.Background()
	if err := a.start(ctx, false); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("ab", 32)
	if _, err := a.db.Exec(ctx, meta.S(`INSERT INTO blobs (digest, size, key, state, unref_since) VALUES (?, 5, ?, 'live', 1)`, digest, "blobs/sha256/ab/"+digest+"/0000000000000000")); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = a.db.Exec(ctx, meta.S(`DELETE FROM blobs WHERE digest = ?`, digest)) }() // cleanup of a test: a failure only leaves a row
	for _, cmd := range []string{"reconcile", "verify"} {
		code, out, _ := runCmd(cmd)
		if code != exitMissing || !strings.Contains(out, "MISSING: 1 live blobs") || !strings.Contains(out, digest) {
			t.Fatalf("%s: %d %q", cmd, code, out)
		}
	}
	if code, _, errs := runCmd("verify", "-fix"); code != exitUsage || !strings.Contains(errs, "-fix is for reconcile") {
		t.Fatalf("verify -fix: %d %q", code, errs)
	}
}

// A key that is not right: serve stays for a while, alive and not ready, and goes on by itself when the database's key is reset; when nothing is done it ends with the advice.
func TestServeWaitsWhenTheSealKeyIsNotRight(t *testing.T) {
	standEnv(t)
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18170, 0
	a := newApp(cfg, os.Stdout, os.Stderr)
	ctx := context.Background()
	if err := a.start(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := seal.Open(ctx, a.db, cfg.SealKeyFile+".first", time.Now()); err != nil { // the database's key is not the one of the settings
		t.Fatal(err)
	}
	a.keyWait = 2 * time.Second
	if err := a.serve(ctx); err == nil || !strings.Contains(err.Error(), "godepot reset-seal-key -yes") {
		t.Fatalf("nothing was done: %v", err)
	}

	a.keyWait = 20 * time.Second
	run, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- a.serve(run) }()
	await := func(path string, code int, body string) {
		t.Helper()
		var got string
		for range 100 {
			resp, err := http.Get("http://127.0.0.1:18170" + path)
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == code && strings.Contains(string(b), body) {
					return
				}
				got = resp.Status + " " + string(b)
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: %s", path, got)
	}
	await("/readyz", 503, `"seal_key":"fail"`)
	await("/healthz", 200, "ok")
	if code, out, errs := runCmd("reset-seal-key", "-yes"); code != 0 {
		t.Fatalf("reset: %d %q %q", code, out, errs)
	}
	await("/readyz", 200, `"status":"ready"`)
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not end")
	}
}
