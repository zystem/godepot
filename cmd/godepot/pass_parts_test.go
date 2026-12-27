package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/rqtest"
)

// flakyDB is a database whose nth Exec (1-based) fails (fail) or changes no row; the others go through.
type flakyDB struct {
	meta.DB
	n    atomic.Int64
	at   int64
	fail bool
}

func (f *flakyDB) Exec(ctx context.Context, stmts ...meta.Stmt) ([]int64, error) {
	if f.at > 0 && f.n.Add(1) == f.at {
		if f.fail {
			return nil, &meta.Unavailable{}
		}
		return make([]int64, len(stmts)), nil
	}
	return f.DB.Exec(ctx, stmts...)
}

// passRig is an app on the stand with a lease of its own and what a pass finds to do.
type passRig struct {
	t   *testing.T
	ctx context.Context
	db  *meta.Rqlite
	a   *app
	log bytes.Buffer
}

func newPassRig(t *testing.T, url string, batch int) *passRig {
	t.Helper()
	r := &passRig{t: t, ctx: context.Background(), db: meta.NewRqlite(rqtest.URL(t))}
	cfg, err := loadConfig(envOf(map[string]string{"GODEPOT_RQLITE_URL": url, "GODEPOT_BLOBGATE_URL": os.Getenv("GODEPOT_BLOBGATE_URL"),
		"GODEPOT_BLOBGATE_TENANT": os.Getenv("GODEPOT_BLOBGATE_TENANT"), "GODEPOT_BLOBGATE_SECRET": os.Getenv("GODEPOT_BLOBGATE_SECRET")}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.CollectBatch = batch
	r.a = newApp(cfg, io.Discard, &r.log)
	if url == os.Getenv("GODEPOT_RQLITE_URL") { // the tables
		if err := newApp(cfg, io.Discard, io.Discard).start(r.ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	r.clear()
	t.Cleanup(r.clear)
	return r
}

func (r *passRig) clear() {
	for _, s := range []string{"DELETE FROM lease", "DELETE FROM graves", "DELETE FROM uploads", "DELETE FROM oci_uploads", "DELETE FROM blobs WHERE digest LIKE 'zz%'"} {
		if _, err := r.db.Exec(r.ctx, meta.S(s)); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *passRig) put(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Exec(r.ctx, meta.S(sql, args...)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *passRig) graves(n int) {
	for i := 0; i < n; i++ {
		r.put("INSERT INTO graves (key, since) VALUES (?, 1)", fmt.Sprintf("zz/g%d", i))
	}
}

func (r *passRig) count(table string) int64 {
	r.t.Helper()
	rows, err := r.db.Query(r.ctx, meta.S("SELECT COUNT(*) FROM "+table))
	if err != nil {
		r.t.Fatal(err)
	}
	return meta.Int(rows[0][0])
}

// seen is the metrics that a pass sets: leader, passes, errors, and what was collected of each kind.
func (r *passRig) seen() string {
	m := r.a.m
	return fmt.Sprintf("leader %d passes %d errors %d graves %d uploads %d blobs %d oci %d", m.leader.Value(), m.passes.Value(""), m.passErrors.Value(""),
		m.collected.Value("graves"), m.collected.Value("uploads"), m.collected.Value("blobs"), m.collected.Value("oci_uploads"))
}

func (r *passRig) expect(want string, logHas ...string) {
	r.t.Helper()
	if got := r.seen(); got != want {
		r.t.Fatalf("metrics: %s, want %s\nlog: %s", got, want, r.log.String())
	}
	for _, s := range logHas {
		if !strings.Contains(r.log.String(), s) {
			r.t.Fatalf("the log has no %q: %s", s, r.log.String())
		}
	}
}

func TestPassGoesOnWhileABatchIsFull(t *testing.T) {
	url := rqtest.URL(t)
	r := newPassRig(t, url, 2)
	r.graves(5)
	r.a.pass(r.ctx)
	// 2, 2 and 1 graves: the third batch is not full, so the pass ends; the lease was asked for before each of the next passes
	r.expect("leader 1 passes 3 errors 0 graves 5 uploads 0 blobs 0 oci 0", `"graves":1`)
	if n := r.count("graves"); n != 0 {
		t.Fatalf("%d graves are left", n)
	}
	// a pass that finds nothing is one pass
	r.a.m.passes.Add("", -3)
	r.a.pass(r.ctx)
	if got := r.a.m.passes.Value(""); got != 1 {
		t.Fatalf("an empty pass: %d passes", got)
	}
}

func TestPassEachKindOfAFullBatchGoesOn(t *testing.T) {
	url := rqtest.URL(t)
	for _, kind := range []string{"graves", "uploads", "blobs"} {
		r := newPassRig(t, url, 1)
		switch kind {
		case "graves":
			r.graves(1)
		case "uploads":
			r.put("INSERT INTO uploads (id, key, started) VALUES ('zzu1', 'zz/u1', 1)")
		case "blobs":
			r.put("INSERT INTO blobs (digest, size, key, state, unref_since) VALUES ('zzb1', 1, 'zz/b1', 'live', 1)")
		}
		r.a.pass(r.ctx)
		if got := r.a.m.passes.Value(""); got != 2 {
			t.Fatalf("%s: %d passes, want 2 (one full batch, then an empty one)", kind, got)
		}
	}
}

func TestPassStopsAtTwentyPasses(t *testing.T) {
	r := newPassRig(t, rqtest.URL(t), 1)
	r.graves(22)
	r.a.pass(r.ctx)
	r.expect("leader 1 passes 20 errors 0 graves 20 uploads 0 blobs 0 oci 0")
	if n := r.count("graves"); n != 2 {
		t.Fatalf("%d graves are left, want 2", n)
	}
}

func TestPassNeedsTheLease(t *testing.T) {
	url := rqtest.URL(t)
	r := newPassRig(t, url, 2)
	r.graves(3)
	r.put("INSERT INTO lease (name, holder, until) VALUES ('background', 'another', 99999999999)")
	r.a.m.leader.Set(1)
	r.a.pass(r.ctx)
	r.expect("leader 0 passes 0 errors 0 graves 0 uploads 0 blobs 0 oci 0")
	if n := r.count("graves"); n != 3 {
		t.Fatalf("a replica that does not hold the lease collected: %d graves are left", n)
	}
	if r.log.Len() != 0 {
		t.Fatalf("not holding the lease is no event: %s", r.log.String())
	}
	// a database that does not answer: told, and the same state
	dead := newPassRig(t, "http://127.0.0.1:1", 2)
	dead.a.m.leader.Set(1)
	dead.a.pass(dead.ctx)
	dead.expect("leader 0 passes 0 errors 0 graves 0 uploads 0 blobs 0 oci 0", `"msg":"the lease cannot be asked for"`)
	// the same with the context that is over: the end of a program is no event
	gone := newPassRig(t, url, 2)
	ctx, cancel := context.WithCancel(gone.ctx)
	cancel()
	gone.a.m.leader.Set(1)
	gone.a.pass(ctx)
	gone.expect("leader 0 passes 0 errors 0 graves 0 uploads 0 blobs 0 oci 0")
	if gone.log.Len() != 0 {
		t.Fatalf("a context that is over is told: %s", gone.log.String())
	}
}

func TestPassLosesTheLeaseBetweenPasses(t *testing.T) {
	for _, fail := range []bool{false, true} {
		r := newPassRig(t, rqtest.URL(t), 1)
		r.graves(4)
		// the first Exec is the lease asked for at the start, the second is the one after the first pass
		r.a.lease.DB = &flakyDB{DB: r.a.lease.DB, at: 2, fail: fail}
		r.a.pass(r.ctx)
		r.expect("leader 1 passes 1 errors 0 graves 1 uploads 0 blobs 0 oci 0")
		if n := r.count("graves"); n != 3 {
			t.Fatalf("fail=%v: %d graves are left, want 3", fail, n)
		}
	}
}

func TestPassSweepsTheUploadsOfOCI(t *testing.T) {
	r := newPassRig(t, rqtest.URL(t), 5)
	r.put("INSERT INTO oci_uploads (id, repo, image, started) VALUES ('zzo1', 'r', 'i', 1), ('zzo2', 'r', 'i', 1)")
	r.a.pass(r.ctx)
	r.expect("leader 1 passes 1 errors 0 graves 0 uploads 0 blobs 0 oci 2", `"oci_uploads":2`)
	// nothing to sweep is not told
	r.log.Reset()
	r.a.pass(r.ctx)
	if strings.Contains(r.log.String(), "oci_uploads") {
		t.Fatalf("a sweep that found nothing is told: %s", r.log.String())
	}
	if n := r.count("oci_uploads"); n != 0 {
		t.Fatalf("%d uploads are left", n)
	}
	// a sweep that fails is one error, told, and the pass goes on to collect
	r2 := newPassRig(t, rqtest.URL(t), 5)
	r2.graves(1)
	r2.put("ALTER TABLE oci_uploads RENAME TO oci_uploads_zz")
	defer r2.put("ALTER TABLE oci_uploads_zz RENAME TO oci_uploads")
	r2.a.pass(r2.ctx)
	r2.expect("leader 1 passes 1 errors 1 graves 1 uploads 0 blobs 0 oci 0", `"msg":"the sweep of OCI uploads failed"`)
}

func TestPassTellsAFailedCollection(t *testing.T) {
	r := newPassRig(t, rqtest.URL(t), 5)
	r.put("ALTER TABLE uploads RENAME TO uploads_zz")
	r.a.pass(r.ctx)
	r.put("ALTER TABLE uploads_zz RENAME TO uploads")
	// the pass is counted, the error is counted and told, and the pass ends
	r.expect("leader 1 passes 1 errors 1 graves 0 uploads 0 blobs 0 oci 0", `"msg":"a pass of the collector failed"`)
	// the same when the context is over: counted, not told
	r2 := newPassRig(t, rqtest.URL(t), 5)
	r2.put("ALTER TABLE uploads RENAME TO uploads_yy")
	defer r2.put("ALTER TABLE uploads_yy RENAME TO uploads")
	ctx, cancel := context.WithCancel(r2.ctx)
	r2.a.lease.DB = &cancelAfterLease{DB: r2.a.lease.DB, cancel: cancel}
	r2.a.pass(ctx)
	if got := r2.a.m.passErrors.Value(""); got < 1 || strings.Contains(r2.log.String(), "a pass of the collector failed") {
		t.Fatalf("a context that is over: %d errors, log %s", got, r2.log.String())
	}
}

// cancelAfterLease ends the context once the lease has been taken, so that what comes after meets a context that is over.
type cancelAfterLease struct {
	meta.DB
	cancel context.CancelFunc
}

func (c *cancelAfterLease) Exec(ctx context.Context, stmts ...meta.Stmt) ([]int64, error) {
	n, err := c.DB.Exec(ctx, stmts...)
	c.cancel()
	return n, err
}

func TestPassEmptiesTheTrashOrSaysWhy(t *testing.T) {
	r := newPassRig(t, rqtest.URL(t), 5)
	r.a.trash.Keep = func() int { return 1 }
	r.put("ALTER TABLE trash RENAME TO trash_zz")
	r.a.pass(r.ctx)
	r.put("ALTER TABLE trash_zz RENAME TO trash")
	// the policies run in a pass: a trash that cannot be read is one error, told, and the pass goes on to collect
	r.expect("leader 1 passes 1 errors 1 graves 0 uploads 0 blobs 0 oci 0", `"msg":"emptying the trash failed"`)
}
