package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/rqtest"
)

// What docs/backup.md says, run: the database of godepot is copied with rqlite's own `GET /db/backup` and put into another cluster with `POST /db/load`, while the bytes stay in blobgate.
// Two orders are tried. An OLDER database over NEWER blobs (the files written after the copy are strays: nothing names them, and the grace time protects them), and a NEWER database over
// OLDER blobs (the bytes of the files that the database names are gone: `reconcile` says which). The seal key file is the one of the first database, as the page says it must be.
func TestBackupAndRestoreOfTheDatabase(t *testing.T) {
	r := newBackupRun(t)
	c := r.twoCopies()
	r.olderOverNewer(c)
	stop := r.newerOverOlder(c)
	defer stop()
	r.otherSealKey()
}

// backupRun is what the steps of the test share: the two clusters (this test's own, so that a database can be put into an empty one), the token and the files written.
type backupRun struct {
	t     *testing.T
	ctx   context.Context
	from  *rqtest.Cluster
	into  *rqtest.Cluster
	tok   string
	files map[string][]byte
	base  string
}

// copies is what the first part leaves: the two copies of the database, and the files written before each.
type copies struct {
	copy1, copy2  []byte
	first, second []string // the paths of the files written before the first copy, and between the two
	newer         []string // the keys of the files written after the first copy
}

func newBackupRun(t *testing.T) *backupRun {
	standEnv(t) // blobgate of the stand
	r := &backupRun{t: t, ctx: context.Background(), files: map[string][]byte{}, base: "http://127.0.0.1:18190/repository/files/"}
	var err error
	if r.from, err = rqtest.Start(rqtest.Options{Nodes: 3}); err != nil {
		t.Fatalf("a rqlite cluster for the test (Docker is needed): %v", err)
	}
	t.Cleanup(r.from.Close)
	if r.into, err = rqtest.Start(rqtest.Options{Nodes: 3}); err != nil {
		t.Fatalf("a rqlite cluster for the test (Docker is needed): %v", err)
	}
	t.Cleanup(r.into.Close)

	t.Setenv("GODEPOT_RQLITE_URL", r.from.URL)
	newSealKey(t)
	putSettings(t, rawSettings, nil)
	if code, _, errs := runCmd("new-account", "ci-build", "-robot"); code != 0 {
		t.Fatalf("new-account: %d %s", code, errs)
	}
	code, out, errs := runCmd("new-token", "ci-build", "-life", "1h", "-repositories", "files", "-actions", "read,write")
	r.tok = strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(r.tok, "gd_") {
		t.Fatalf("new-token: %d %s", code, errs)
	}
	return r
}

func (r *backupRun) call(method, path string, body []byte) (int, []byte) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.base+path, bytes.NewReader(body))
	req.SetBasicAuth("x", r.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// serving starts godepot on the database that GODEPOT_RQLITE_URL names, and waits until it answers; the function it returns stops it.
func (r *backupRun) serving() func() {
	t := r.t
	t.Helper()
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18190, 18191 // below 32768
	a := newApp(cfg, io.Discard, io.Discard)
	sctx, stop := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() { done <- a.serve(sctx) }()
	for i := 0; ; i++ {
		resp, err := http.Get("http://127.0.0.1:18190/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if i == 200 {
			stop()
			t.Fatal("godepot did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return func() { stop(); ended(t, done) }
}

// app is a program started on the database that GODEPOT_RQLITE_URL names, with its output in o and e.
func (r *backupRun) app(o, e io.Writer) *app {
	r.t.Helper()
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	a := newApp(cfg, o, e)
	if err := a.start(r.ctx, false); err != nil {
		r.t.Fatal(err)
	}
	return a
}

// reconcile runs the command's own code (a dry run) with a grace time of one second, and returns its code and what it printed.
func (r *backupRun) reconcile() (int, string) {
	r.t.Helper()
	var o, e bytes.Buffer
	a := r.app(&o, &e)
	a.layer.Grace = time.Second
	time.Sleep(2 * time.Second) // what was written before now is older than the grace time
	code := a.reconcile(r.ctx, true)
	return code, o.String() + e.String()
}

// verify is the command `godepot verify`, run from the code.
func (r *backupRun) verify() (int, string) {
	r.t.Helper()
	var o, e bytes.Buffer
	a := r.app(&o, &e)
	code := a.verify(r.ctx)
	return code, o.String() + e.String()
}

func (r *backupRun) keys() []string {
	r.t.Helper()
	a := r.app(io.Discard, io.Discard)
	var ks []string
	if err := a.store.List(r.ctx, "blobs/sha256/", func(e blob.Entry) error { ks = append(ks, e.Key); return nil }); err != nil {
		r.t.Fatal(err)
	}
	return ks
}

func (r *backupRun) dropKeys(ks []string) {
	r.t.Helper()
	a := r.app(io.Discard, io.Discard)
	for _, k := range ks {
		if err := a.store.Delete(r.ctx, k); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *backupRun) backup(c *rqtest.Cluster) []byte {
	r.t.Helper()
	resp, err := http.Get(c.URL + "/db/backup")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !bytes.HasPrefix(b, []byte("SQLite format 3\x00")) {
		r.t.Fatalf("GET /db/backup: %d, %d bytes, begins %q", resp.StatusCode, len(b), b[:min(len(b), 16)])
	}
	return b
}

func (r *backupRun) load(c *rqtest.Cluster, file []byte) {
	r.t.Helper()
	resp, err := http.Post(c.URL+"/db/load", "application/octet-stream", bytes.NewReader(file))
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		r.t.Fatalf("POST /db/load: %d %s", resp.StatusCode, b)
	}
}

func (r *backupRun) write(prefix string, n int) []string {
	r.t.Helper()
	var paths []string
	for i := range n {
		p := fmt.Sprintf("backup/%s%d.bin", prefix, i)
		b := make([]byte, 4096)
		_, _ = rand.Read(b)
		if c, body := r.call("PUT", p, b); c != http.StatusCreated {
			r.t.Fatalf("put %s: %d %s", p, c, body)
		}
		r.files[p] = b
		paths = append(paths, p)
	}
	return paths
}

// twoCopies is the first moment: 20 files, a copy of the database; then 10 more files, and a second copy.
func (r *backupRun) twoCopies() copies {
	t := r.t
	var c copies
	stop := r.serving()
	c.first = r.write("a", 20)
	keysAtFirst := r.keys()
	c.copy1 = r.backup(r.from)
	c.second = r.write("b", 10)
	c.copy2 = r.backup(r.from)
	stop()
	for _, k := range r.keys() {
		if !slices.Contains(keysAtFirst, k) {
			c.newer = append(c.newer, k)
		}
	}
	if len(c.newer) < len(c.second) {
		t.Fatalf("%d new keys in the store for %d new files", len(c.newer), len(c.second))
	}
	t.Logf("the first copy %d bytes, the second %d bytes; %d keys of files written after the first copy", len(c.copy1), len(c.copy2), len(c.newer))
	return c
}

// olderOverNewer puts the first copy into an empty cluster: the files written after it are strays (nothing names them, and the grace time protects them).
func (r *backupRun) olderOverNewer(c copies) {
	t := r.t
	t.Setenv("GODEPOT_RQLITE_URL", r.into.URL)
	r.load(r.into, c.copy1)
	stop := r.serving()
	for _, p := range c.first {
		if code, b := r.call("GET", p, nil); code != 200 || !bytes.Equal(b, r.files[p]) {
			t.Fatalf("after the restore of the first copy, %s: %d", p, code)
		}
	}
	for _, p := range c.second {
		if code, _ := r.call("GET", p, nil); code != 404 {
			t.Fatalf("a file written after the first copy: %d, want 404 (the database does not know it)", code)
		}
	}
	if code, b := r.call("PUT", "backup/after-restore.bin", []byte("written after the restore")); code != http.StatusCreated {
		t.Fatalf("a write after the restore: %d %s", code, b)
	}
	stop()
	code, text := r.reconcile()
	t.Logf("older database over newer blobs, reconcile:\n%s", text)
	if code != 0 || strings.Contains(text, "MISSING") {
		t.Fatalf("reconcile %d: nothing the database names may be missing:\n%s", code, text)
	}
	code, vout := r.verify() // the strays are younger than the grace time (a day), so verify does not count them yet
	t.Logf("older database over newer blobs, verify (exit %d):\n%s", code, vout)
	if code != 0 || !strings.Contains(vout, "every live blob has its bytes in the store") {
		t.Fatalf("verify %d after the restore of the older database:\n%s", code, vout)
	}
	var strays int
	if i := strings.Index(text, "use -fix) "); i < 0 {
		t.Fatalf("no line about strays:\n%s", text)
	} else if _, err := fmt.Sscanf(text[i+len("use -fix) "):], "%d keys", &strays); err != nil || strays < len(c.second) {
		t.Fatalf("%d strays (%v), want at least the %d files written after the copy:\n%s", strays, err, len(c.second), text)
	}
}

// newerOverOlder puts the second copy over the database when the bytes of the files written after the first copy are gone (as when the bucket is restored to an earlier moment).
// The program runs when it returns, and the function it gives stops it.
func (r *backupRun) newerOverOlder(c copies) func() {
	t := r.t
	r.dropKeys(c.newer)
	r.load(r.into, c.copy2) // the cluster is not empty now: a load replaces the whole database
	code, text := r.reconcile()
	t.Logf("newer database over older blobs, reconcile:\n%s", text)
	if code != exitMissing || !strings.Contains(text, fmt.Sprintf("MISSING: %d live blobs have no bytes in the store", len(c.second))) {
		t.Fatalf("reconcile %d: the %d files whose bytes are gone must be named:\n%s", code, len(c.second), text)
	}
	code, vout := r.verify()
	t.Logf("newer database over older blobs, verify (exit %d):\n%s", code, vout)
	if code != exitMissing || !strings.Contains(vout, fmt.Sprintf("MISSING: %d live blobs", len(c.second))) {
		t.Fatalf("verify %d:\n%s", code, vout)
	}
	stop := r.serving()
	for _, p := range c.first {
		if code, b := r.call("GET", p, nil); code != 200 || !bytes.Equal(b, r.files[p]) {
			t.Fatalf("after the restore of the second copy, %s: %d", p, code)
		}
	}
	code, b := r.call("GET", c.second[0], nil)
	t.Logf("a file whose bytes are gone: %d %.200s", code, b)
	if code == 200 {
		t.Fatalf("a file whose bytes are gone was answered 200")
	}
	return stop
}

// otherSealKey: a restore with a key file that is not the one of the database is refused, and says why.
func (r *backupRun) otherSealKey() {
	r.t.Setenv("GODEPOT_SEAL_KEY_FILE", filepath.Join(r.t.TempDir(), "other.key"))
	code, _, errs := runCmd("validate")
	r.t.Logf("validate with another seal key file: %d %s", code, strings.TrimSpace(errs))
	if code == 0 || !strings.Contains(errs, "seal key") {
		r.t.Fatalf("a restored database with a seal key that is not its own: %d %q", code, errs)
	}
}
