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
	standEnv(t) // blobgate of the stand; the rqlite clusters are this test's own, so that a database can be put into an empty one
	ctx := context.Background()
	from, err := rqtest.Start(rqtest.Options{Nodes: 3})
	if err != nil {
		t.Fatalf("a rqlite cluster for the test (Docker is needed): %v", err)
	}
	t.Cleanup(from.Close)
	into, err := rqtest.Start(rqtest.Options{Nodes: 3})
	if err != nil {
		t.Fatalf("a rqlite cluster for the test (Docker is needed): %v", err)
	}
	t.Cleanup(into.Close)

	t.Setenv("GODEPOT_RQLITE_URL", from.URL)
	newSealKey(t)
	putSettings(t, rawSettings, nil)
	if code, _, errs := runCmd("new-account", "ci-build", "-robot"); code != 0 {
		t.Fatalf("new-account: %d %s", code, errs)
	}
	code, out, errs := runCmd("new-token", "ci-build", "-life", "1h", "-repositories", "files", "-actions", "read,write")
	tok := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(tok, "gd_") {
		t.Fatalf("new-token: %d %s", code, errs)
	}

	base := "http://127.0.0.1:18190/repository/files/"
	call := func(method, path string, body []byte) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
		req.SetBasicAuth("x", tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	// serving starts godepot on the database that GODEPOT_RQLITE_URL names, and waits until it answers; the function it returns stops it.
	serving := func() func() {
		t.Helper()
		cfg, err := loadConfig(os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Port, cfg.MetricsPort = 18190, 18191 // below 32768
		a := newApp(cfg, io.Discard, io.Discard)
		sctx, stop := context.WithCancel(ctx)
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
	// reconcile runs the command's own code (a dry run) with a grace time of one second, and returns its code and what it printed
	reconcile := func() (int, string) {
		t.Helper()
		cfg, err := loadConfig(os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		var o, e bytes.Buffer
		a := newApp(cfg, &o, &e)
		if err := a.start(ctx, false); err != nil {
			t.Fatal(err)
		}
		a.layer.Grace = time.Second
		time.Sleep(2 * time.Second) // what was written before now is older than the grace time
		code := a.reconcile(ctx, true)
		return code, o.String() + e.String()
	}
	// verify is the command `godepot verify`, run from the code
	verify := func() (int, string) {
		t.Helper()
		cfg, err := loadConfig(os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		var o, e bytes.Buffer
		a := newApp(cfg, &o, &e)
		if err := a.start(ctx, false); err != nil {
			t.Fatal(err)
		}
		code := a.verify(ctx)
		return code, o.String() + e.String()
	}
	keys := func() []string {
		t.Helper()
		cfg, err := loadConfig(os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		a := newApp(cfg, io.Discard, io.Discard)
		if err := a.start(ctx, false); err != nil {
			t.Fatal(err)
		}
		var ks []string
		if err := a.store.List(ctx, "blobs/sha256/", func(e blob.Entry) error { ks = append(ks, e.Key); return nil }); err != nil {
			t.Fatal(err)
		}
		return ks
	}
	dropKeys := func(ks []string) {
		t.Helper()
		cfg, _ := loadConfig(os.Getenv)
		a := newApp(cfg, io.Discard, io.Discard)
		if err := a.start(ctx, false); err != nil {
			t.Fatal(err)
		}
		for _, k := range ks {
			if err := a.store.Delete(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
	}
	backup := func(c *rqtest.Cluster) []byte {
		t.Helper()
		resp, err := http.Get(c.URL + "/db/backup")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || !bytes.HasPrefix(b, []byte("SQLite format 3\x00")) {
			t.Fatalf("GET /db/backup: %d, %d bytes, begins %q", resp.StatusCode, len(b), b[:min(len(b), 16)])
		}
		return b
	}
	load := func(c *rqtest.Cluster, file []byte) {
		t.Helper()
		resp, err := http.Post(c.URL+"/db/load", "application/octet-stream", bytes.NewReader(file))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("POST /db/load: %d %s", resp.StatusCode, b)
		}
	}
	files := map[string][]byte{}
	write := func(prefix string, n int) []string {
		t.Helper()
		var paths []string
		for i := range n {
			p := fmt.Sprintf("backup/%s%d.bin", prefix, i)
			b := make([]byte, 4096)
			_, _ = rand.Read(b)
			if c, body := call("PUT", p, b); c != http.StatusCreated {
				t.Fatalf("put %s: %d %s", p, c, body)
			}
			files[p] = b
			paths = append(paths, p)
		}
		return paths
	}

	// the first moment: 20 files, a copy of the database; then 10 more files, and a second copy
	stop := serving()
	first := write("a", 20)
	keysAtFirst := keys()
	copy1 := backup(from)
	second := write("b", 10)
	copy2 := backup(from)
	stop()
	keysAtSecond := keys()
	var newer []string // the keys of the files written after the first copy
	for _, k := range keysAtSecond {
		if !slices.Contains(keysAtFirst, k) {
			newer = append(newer, k)
		}
	}
	if len(newer) < len(second) {
		t.Fatalf("%d new keys in the store for %d new files", len(newer), len(second))
	}
	t.Logf("the first copy %d bytes, the second %d bytes; %d keys of files written after the first copy", len(copy1), len(copy2), len(newer))

	// OLDER database over NEWER blobs: the first copy, put into an empty cluster
	t.Setenv("GODEPOT_RQLITE_URL", into.URL)
	load(into, copy1)
	stop = serving()
	for _, p := range first {
		if c, b := call("GET", p, nil); c != 200 || !bytes.Equal(b, files[p]) {
			t.Fatalf("after the restore of the first copy, %s: %d", p, c)
		}
	}
	for _, p := range second {
		if c, _ := call("GET", p, nil); c != 404 {
			t.Fatalf("a file written after the first copy: %d, want 404 (the database does not know it)", c)
		}
	}
	if c, b := call("PUT", "backup/after-restore.bin", []byte("written after the restore")); c != http.StatusCreated {
		t.Fatalf("a write after the restore: %d %s", c, b)
	}
	stop()
	code, text := reconcile()
	t.Logf("older database over newer blobs, reconcile:\n%s", text)
	if code != 0 || strings.Contains(text, "MISSING") {
		t.Fatalf("reconcile %d: nothing the database names may be missing:\n%s", code, text)
	}
	code, vout := verify() // the strays are younger than the grace time (a day), so verify does not count them yet
	t.Logf("older database over newer blobs, verify (exit %d):\n%s", code, vout)
	if code != 0 || !strings.Contains(vout, "every live blob has its bytes in the store") {
		t.Fatalf("verify %d after the restore of the older database:\n%s", code, vout)
	}
	var strays int
	if i := strings.Index(text, "use -fix) "); i < 0 {
		t.Fatalf("no line about strays:\n%s", text)
	} else if _, err := fmt.Sscanf(text[i+len("use -fix) "):], "%d keys", &strays); err != nil || strays < len(second) {
		t.Fatalf("%d strays (%v), want at least the %d files written after the copy:\n%s", strays, err, len(second), text)
	}

	// NEWER database over OLDER blobs: the second copy, and the bytes of the files written after the first copy gone (as when the bucket is restored to an earlier moment)
	dropKeys(newer)
	load(into, copy2) // the cluster is not empty now: a load replaces the whole database
	code, text = reconcile()
	t.Logf("newer database over older blobs, reconcile:\n%s", text)
	if code != exitMissing || !strings.Contains(text, fmt.Sprintf("MISSING: %d live blobs have no bytes in the store", len(second))) {
		t.Fatalf("reconcile %d: the %d files whose bytes are gone must be named:\n%s", code, len(second), text)
	}
	code, vout = verify()
	t.Logf("newer database over older blobs, verify (exit %d):\n%s", code, vout)
	if code != exitMissing || !strings.Contains(vout, fmt.Sprintf("MISSING: %d live blobs", len(second))) {
		t.Fatalf("verify %d:\n%s", code, vout)
	}
	stop = serving()
	defer stop()
	for _, p := range first {
		if c, b := call("GET", p, nil); c != 200 || !bytes.Equal(b, files[p]) {
			t.Fatalf("after the restore of the second copy, %s: %d", p, c)
		}
	}
	c, b := call("GET", second[0], nil)
	t.Logf("a file whose bytes are gone: %d %.200s", c, b)
	if c == 200 {
		t.Fatalf("a file whose bytes are gone was answered 200")
	}

	// the database without its seal key: a restore with a key file that is not the one of the database is refused, and says why
	t.Setenv("GODEPOT_SEAL_KEY_FILE", filepath.Join(t.TempDir(), "other.key"))
	code, _, errs = runCmd("validate")
	t.Logf("validate with another seal key file: %d %s", code, strings.TrimSpace(errs))
	if code == 0 || !strings.Contains(errs, "seal key") {
		t.Fatalf("a restored database with a seal key that is not its own: %d %q", code, errs)
	}
}
