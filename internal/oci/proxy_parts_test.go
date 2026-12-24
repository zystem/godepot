package oci

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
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
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/upstream"
)

// partsDB is a made-up database for the parts of the proxy: it answers by the start of the query and writes down what it was asked.
type partsDB struct {
	log                   *plog
	manifest, tag, missed bool
	tagDigest             string
	tagAt                 int64
	failQuery             string // a part of the SQL whose query fails
	failExec              int    // the number of the Exec that fails (0: none)
	execs                 int
	paused                bool
	blobRow               bool
}

func (d *partsDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.log.add("query " + strings.Join(strings.Fields(s.SQL), " ") + fmt.Sprint(s.Args))
	if d.failQuery != "" && strings.Contains(s.SQL, d.failQuery) {
		return nil, &meta.Unavailable{Msg: "down"}
	}
	for _, a := range []struct {
		prefix string
		when   bool
		rows   meta.Rows
	}{
		{"SELECT 1 FROM oci_manifests", d.manifest, meta.Rows{{int64(1)}}},
		{"SELECT digest, updated_at FROM oci_tags", d.tag, meta.Rows{{d.tagDigest, d.tagAt}}},
		{"SELECT digest FROM oci_tags", d.tag, meta.Rows{{d.tagDigest}}},
		{"SELECT media_type, size, body FROM oci_manifests", d.manifest || d.tag, meta.Rows{{mtOCIManifest, int64(5), "hello"}}},
		{"SELECT 1 FROM upstream_misses", d.missed, meta.Rows{{int64(1)}}},
		{"SELECT pause_until, last_error FROM upstream_state", d.paused, meta.Rows{{int64(5000), "earlier"}}},
		{"SELECT key, state FROM blobs", d.blobRow, meta.Rows{{"blobs/k", "incoming"}}},
	} {
		if a.when && strings.HasPrefix(s.SQL, a.prefix) {
			return a.rows, nil
		}
	}
	return nil, nil
}

func (d *partsDB) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.execs++
	var parts []string
	for _, s := range stmts {
		parts = append(parts, strings.Join(strings.Fields(s.SQL), " ")+fmt.Sprint(s.Args))
	}
	d.log.add("exec " + strings.Join(parts, " | "))
	if d.failExec > 0 && d.execs == d.failExec {
		return nil, &meta.Unavailable{Msg: "down"}
	}
	return make([]int64, len(stmts)), nil
}

// partsRig is an OCI handler with a made-up database, a made-up store and an upstream that is a real HTTP server.
type partsRig struct {
	t       *testing.T
	h       *OCI
	db      *partsDB
	log     *plog
	pool    *upstream.Pool
	um      *upstream.Metrics
	writes  *metrics.Counter
	refused *metrics.Counter
	client  *upstream.Client
	q       format.Request
	asked   []string
}

func newPartsRig(t *testing.T, serve http.HandlerFunc) *partsRig {
	t.Helper()
	r := &partsRig{t: t, log: &plog{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		r.asked = append(r.asked, rq.Method+" "+rq.URL.Path)
		serve(w, rq)
	}))
	t.Cleanup(srv.Close)
	r.db = &partsDB{log: r.log, tagAt: 1, blobRow: true}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	r.writes, r.refused = reg.Counter("writes", "x", "repo"), reg.Counter("refused", "x", "reason")
	r.um = &upstream.Metrics{Requests: reg.Counter("req", "x", "repo"), Errors: reg.Counter("err", "x", "repo"), Stale: reg.Counter("stale", "x", "repo"), Changed: reg.Counter("changed", "x", "repo")}
	r.pool = &upstream.Pool{DB: r.db, M: r.um, Now: fixed}
	r.h = &OCI{Blobs: &blob.Layer{DB: r.db, Store: &pstore{w: r.log, link: true}, Now: fixed}, DB: r.db, Audit: &audit.Log{DB: r.db, Now: fixed}, Up: r.pool,
		Writes: r.writes, Refused: r.refused, Now: fixed}
	repo := &settings.Repo{Name: "r", Kind: "proxy", Format: "oci", Upstream: &settings.Upstream{URL: srv.URL, AllowPrivate: true}}
	cl, err := r.pool.Client(repo)
	if err != nil {
		t.Fatal(err)
	}
	r.client = cl
	r.q = format.Request{Repo: repo, Principal: &auth.Principal{}, Address: "r", Remote: "1.2.3.4"}
	return r
}

func (r *partsRig) logged(piece string) bool {
	for _, l := range r.log.l {
		if strings.Contains(l, piece) {
			return true
		}
	}
	return false
}

func TestManifestFacts(t *testing.T) {
	sub := "sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct {
		name                string
		m                   manifest
		art, subject, annot string
	}{
		{"nothing", manifest{}, "", "", ""},
		{"the artifact type of the manifest", manifest{ArtifactType: "x/y", Config: &descriptor{MediaType: "c/t"}}, "x/y", "", ""},
		{"else the media type of the config", manifest{Config: &descriptor{MediaType: "c/t"}}, "c/t", "", ""},
		{"a subject", manifest{Subject: &descriptor{Digest: sub}}, "", strings.Repeat("a", 64), ""},
		{"a subject that is not a digest is kept as it came (ValidDigest gives back what it was given)", manifest{Subject: &descriptor{Digest: "nope"}}, "", "nope", ""},
		{"annotations are JSON", manifest{Annotations: map[string]string{"b": "2", "a": "1"}}, "", "", `{"a":"1","b":"2"}`},
		{"empty annotations are none", manifest{Annotations: map[string]string{}}, "", "", ""},
	} {
		art, subject, annot := manifestFacts(&c.m)
		if art != c.art || subject != c.subject || annot != c.annot {
			t.Errorf("%s: %q %q %q, want %q %q %q", c.name, art, subject, annot, c.art, c.subject, c.annot)
		}
	}
}

func TestFetchedStmts(t *testing.T) {
	h := &OCI{Now: func() time.Time { return time.Unix(1000, 0) }}
	m := &manifest{ArtifactType: "x/y"}
	stmts := h.fetchedStmts("r", "img", "dig", "mt", "", m, "body", 4, []string{"b1", "b2"}, []string{"c1"})
	var sqls []string
	for _, s := range stmts {
		sqls = append(sqls, strings.Join(strings.Fields(s.SQL), " ")[:30])
	}
	want := []string{"INSERT OR IGNORE INTO oci_mani", "INSERT OR IGNORE INTO oci_link", "INSERT OR IGNORE INTO oci_link", "INSERT OR IGNORE INTO oci_link"}
	if fmt.Sprint(sqls) != fmt.Sprint(want) {
		t.Fatalf("without a tag: %v", sqls)
	}
	if got := fmt.Sprint(stmts[0].Args); got != "[r img dig mt 4 body  x/y  proxy 1000]" {
		t.Errorf("the row of the manifest: %s", got)
	}
	for i, kind := range []string{"b1 blob", "b2 blob", "c1 child"} {
		a := stmts[i+1]
		if got := fmt.Sprint(a.Args[3], " ", a.Args[2]); got == "" || !strings.HasSuffix(strings.Join(strings.Fields(a.SQL), " "), "'"+strings.Fields(kind)[1]+"')") || a.Args[3] != strings.Fields(kind)[0] {
			t.Errorf("link %d: %v %s", i, a.Args, a.SQL)
		}
	}
	with := h.fetchedStmts("r", "img", "dig", "mt", "latest", m, nil, 4, nil, nil)
	if len(with) != 2 || !strings.Contains(with[1].SQL, "INTO oci_tags") || fmt.Sprint(with[1].Args) != "[r img latest dig 1000]" {
		t.Errorf("with a tag: %v", with)
	}
	if with[0].Args[5] != nil {
		t.Errorf("a manifest that is a blob has no body in its row: %v", with[0].Args[5])
	}
}

func TestManifestDigest(t *testing.T) {
	body := []byte("some manifest bytes")
	sum := hexOf(body)
	for _, c := range []struct {
		name    string
		ref     string
		tag     string
		noPool  bool
		changed bool
	}{
		{"a tag has no digest to hold to", "latest", "latest", false, false},
		{"a digest that matches", "sha256:" + sum, "", false, false},
		{"a digest that does not match is a change of the upstream", "sha256:" + strings.Repeat("0", 64), "", false, true},
		{"with no pool the audit line is still written", "sha256:" + strings.Repeat("0", 64), "", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, nil)
			if c.noPool {
				r.h.Up = nil
			}
			d, err := r.h.manifestDigest(context.Background(), "r", "img", c.ref, c.tag, body)
			if !c.changed {
				if err != nil || d != sum || len(r.log.l) != 0 {
					t.Fatalf("%q %v %v", d, err, r.log.l)
				}
				return
			}
			if !errors.Is(err, errChanged) || d != "" {
				t.Fatalf("%q %v", d, err)
			}
			if got := r.um.Changed.Value("r"); (got == 1) == c.noPool {
				t.Errorf("changed=%d", got)
			}
			if !r.logged("the upstream gave bytes of sha256:") || !r.logged("img/manifests/sha256:") || !r.logged(" refused ") {
				t.Errorf("the audit line does not say what was given and for what: %v", r.log.l)
			}
		})
	}
}

func TestTagStillNames(t *testing.T) {
	cached := strings.Repeat("c", 64)
	for _, c := range []struct {
		name   string
		status int
		digest string
		done   bool
		fails  bool
		touch  bool
	}{
		{"the same digest keeps the cache", 200, "sha256:" + cached, true, false, true},
		{"another digest means a fetch", 200, "sha256:" + strings.Repeat("d", 64), false, false, false},
		{"a digest that is not one means a fetch", 200, "md5:zz", false, false, false},
		{"no digest means a fetch", 200, "", false, false, false},
		{"a tag the upstream dropped (404) keeps the cache", 404, "", true, false, true},
		{"401 keeps the cache", 401, "", true, false, true},
		{"403 keeps the cache", 403, "", true, false, true},
		{"another status is an error", 418, "", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, func(w http.ResponseWriter, rq *http.Request) {
				if c.digest != "" {
					w.Header().Set("Docker-Content-Digest", c.digest)
				}
				w.WriteHeader(c.status)
			})
			done, err := r.h.tagStillNames(context.Background(), r.client, "r", "img", "latest", "latest", cached, http.Header{"Accept": {"x/y"}})
			if done != c.done || (err != nil) != c.fails {
				t.Fatalf("done=%v err=%v", done, err)
			}
			if c.fails && !strings.Contains(err.Error(), "answered 418") {
				t.Errorf("%v", err)
			}
			if r.logged("UPDATE oci_tags SET updated_at") != c.touch {
				t.Errorf("touch: %v", r.log.l)
			}
			if len(r.asked) != 1 || r.asked[0] != "HEAD /v2/img/manifests/latest" {
				t.Errorf("asked %v", r.asked)
			}
		})
	}
}

func TestFetchedBody(t *testing.T) {
	type res struct {
		body  string
		err   string
		miss  bool
		pause bool
	}
	for _, c := range []struct {
		name   string
		status int
		body   string
		cut    bool
		max    int64
		want   res
	}{
		{"a good manifest", 200, "hello", false, 0, res{body: "hello"}},
		{"not found is remembered as missing", 404, "", false, 0, res{err: errMissing.Error(), miss: true}},
		{"401 is missing too", 401, "", false, 0, res{err: errMissing.Error(), miss: true}},
		{"403 is missing too", 403, "", false, 0, res{err: errMissing.Error(), miss: true}},
		{"another status", 418, "", false, 0, res{err: "the upstream answered 418"}},
		{"at the limit", 200, strings.Repeat("x", 10), false, 10, res{body: strings.Repeat("x", 10)}},
		{"over the limit", 200, strings.Repeat("x", 11), false, 10, res{err: "the manifest is over 10 bytes"}},
		{"a body that is cut starts the pause", 200, "0123456789", true, 0, res{err: "unexpected EOF", pause: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, func(w http.ResponseWriter, rq *http.Request) {
				if c.cut {
					w.Header().Set("Content-Length", "100")
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			})
			r.h.MaxManifest = c.max
			resp, err := r.client.Do(context.Background(), http.MethodGet, "/v2/img/manifests/latest", nil)
			if err != nil {
				if c.status != 418 {
					t.Fatal(err)
				}
			}
			var got res
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
				b, err := r.h.fetchedBody(context.Background(), r.client, resp, "img", "latest")
				got.body = string(b)
				if err != nil {
					got.err = err.Error()
					var f *upstream.FailError
					if errors.As(err, &f) {
						got.err = f.Err.Error()
					}
				}
			}
			got.miss = r.logged("INSERT INTO upstream_misses")
			got.pause = r.logged("INSERT INTO upstream_state")
			if got != c.want {
				t.Errorf("%+v, want %+v", got, c.want)
			}
		})
	}
}

func TestManifestInCache(t *testing.T) {
	r := newPartsRig(t, nil)
	r.h.Now = func() time.Time { return time.Unix(1000, 0) } // a tag is fresh for 300 s
	ctx := context.Background()
	for _, c := range []struct {
		name         string
		tag          string
		manifest     bool
		row          bool
		at           int64
		cached       string
		serve, fails bool
		qfail        string
	}{
		{"a digest that is there", "", true, false, 0, "", true, false, ""},
		{"a digest that is not", "", false, false, 0, "", false, false, ""},
		{"a digest and the database is down", "", true, false, 0, "", false, true, "oci_manifests"},
		{"a tag that is fresh", "latest", false, true, 800, "dig", true, false, ""},
		{"a tag at the edge of its time", "latest", false, true, 700, "dig", false, false, ""},
		{"a tag that is stale", "latest", false, true, 1, "dig", false, false, ""},
		{"a tag that is not there", "latest", false, false, 0, "", false, false, ""},
		{"a tag and the database is down", "latest", false, true, 800, "", false, true, "oci_tags"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.db.manifest, r.db.tag, r.db.tagDigest, r.db.tagAt, r.db.failQuery = c.manifest, c.row, "dig", c.at, c.qfail
			cached, serve, err := r.h.manifestInCache(ctx, r.q, "img", "dgst", c.tag)
			if cached != c.cached || serve != c.serve || (err != nil) != c.fails {
				t.Errorf("%q %v %v", cached, serve, err)
			}
		})
	}
}

func TestManifestAnswer(t *testing.T) {
	for _, c := range []struct {
		name   string
		cached string
		err    error
		code   int
		stale  bool
	}{
		{"fetched", "", nil, 404, false}, // the cache of the made-up database has nothing: getManifest says 404
		{"the upstream has none", "", errMissing, 404, false},
		{"the upstream has none, though the cache has the tag", "dig", errMissing, 404, false},
		{"the upstream cannot answer and the tag is cached", "dig", &upstream.FailError{Err: errors.New("x")}, 404, true},
		{"the upstream changed its bytes, so the cache is not served", "dig", errChanged, 502, false},
		{"the upstream cannot answer and nothing is cached", "", &upstream.FailError{Err: errors.New("x")}, 503, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, nil)
			r.q.Authorize = func(http.ResponseWriter, string, string) bool { return true }
			rec := httptest.NewRecorder()
			rq := httptest.NewRequest("GET", "/v2/r/img/manifests/latest", nil)
			r.h.manifestAnswer(rec, rq, r.q, route{image: "img", kind: kManifest, ref: "latest"}, c.cached, c.err)
			if rec.Code != c.code {
				t.Errorf("status %d, want %d: %s", rec.Code, c.code, rec.Body)
			}
			if (rec.Header().Get("Warning") != "") != c.stale || (r.um.Stale.Value("r") == 1) != c.stale {
				t.Errorf("stale: %q %d", rec.Header().Get("Warning"), r.um.Stale.Value("r"))
			}
		})
	}
}

func TestManifestMissed(t *testing.T) {
	for _, c := range []struct {
		name   string
		missed bool
		qfail  string
		stop   bool
		code   int
	}{
		{"not missed", false, "", false, 200},
		{"missed lately", true, "", true, 404},
		{"the database is down", false, "upstream_misses", true, 503},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, nil)
			r.db.missed, r.db.failQuery = c.missed, c.qfail
			rec := httptest.NewRecorder()
			stop := r.h.manifestMissed(rec, context.Background(), r.client, route{image: "img", kind: kManifest, ref: "latest"})
			if stop != c.stop || rec.Code != c.code {
				t.Errorf("%v %d: %s", stop, rec.Code, rec.Body)
			}
			if !r.logged("manifest:img@latest") {
				t.Errorf("the name that is asked about: %v", r.log.l)
			}
		})
	}
}

func TestManifestPulled(t *testing.T) {
	rt := route{image: "img", kind: kManifest, ref: "latest"}
	t.Run("the leader fetches and tells the others", func(t *testing.T) {
		var wait func(context.Context) error
		var r *partsRig
		r = newPartsRig(t, func(w http.ResponseWriter, rq *http.Request) {
			leader, _, w2 := r.pool.Flights.Join("m:r/img/latest") // a request that comes while the leader fetches
			if leader {
				t.Error("a second leader")
			}
			wait = w2
			w.WriteHeader(404)
		})
		ferr, gone := r.h.manifestPulled(context.Background(), r.q, r.client, rt, "latest", "")
		if !errors.Is(ferr, errMissing) || gone {
			t.Fatalf("%v %v", ferr, gone)
		}
		if err := wait(context.Background()); !errors.Is(err, errMissing) {
			t.Errorf("the one that waited was told %v", err)
		}
		if len(r.asked) != 1 || r.asked[0] != "GET /v2/img/manifests/latest" {
			t.Errorf("asked %v", r.asked)
		}
		if leader, _, _ := r.pool.Flights.Join("m:r/img/latest"); !leader {
			t.Error("the flight was not ended")
		}
	})
	t.Run("a follower gets what the leader got, and asks nothing", func(t *testing.T) {
		r := newPartsRig(t, nil)
		_, end, _ := r.pool.Flights.Join("m:r/img/latest")
		go func() { time.Sleep(5 * time.Millisecond); end(errChanged) }()
		ferr, gone := r.h.manifestPulled(context.Background(), r.q, r.client, rt, "latest", "")
		if !errors.Is(ferr, errChanged) || gone || len(r.asked) != 0 {
			t.Fatalf("%v %v %v", ferr, gone, r.asked)
		}
	})
	t.Run("a follower that goes away is gone", func(t *testing.T) {
		r := newPartsRig(t, nil)
		r.pool.Flights.Join("m:r/img/latest")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, gone := r.h.manifestPulled(ctx, r.q, r.client, rt, "latest", ""); !gone {
			t.Fatal("not gone")
		}
	})
	t.Run("a flight is one for each repository, image and reference", func(t *testing.T) {
		r := newPartsRig(t, func(w http.ResponseWriter, rq *http.Request) { w.WriteHeader(404) })
		r.pool.Flights.Join("m:r/img/other")
		r.pool.Flights.Join("m:r/other/latest")
		r.pool.Flights.Join("m:other/img/latest")
		ferr, gone := r.h.manifestPulled(context.Background(), r.q, r.client, rt, "latest", "")
		if !errors.Is(ferr, errMissing) || gone {
			t.Fatalf("%v %v", ferr, gone)
		}
	})
}

// storeCase is one case of TestStoreFetched: what is stored, and what the database and the store were told.
type storeCase struct {
	name    string
	body    string
	mt      string
	tag     string
	failAt  int
	storeIn int
	err     string
	has     []string
	not     []string
	inMain  []string // pieces of the one Exec that keeps the manifest
	execs   int      // how many Execs there were
	writes  int64
}

// check sees what the log of the rig says: the pieces that must and must not be there, the Exec that keeps the manifest and how many Execs there were.
func (c storeCase) check(t *testing.T, r *partsRig) {
	for _, p := range c.has {
		if !r.logged(p) {
			t.Errorf("no %q in %v", p, r.log.l)
		}
	}
	for _, p := range c.not {
		if r.logged(p) {
			t.Errorf("%q in %v", p, r.log.l)
		}
	}
	main, execs := "", 0
	for _, l := range r.log.l {
		if strings.HasPrefix(l, "exec ") {
			execs++
		}
		if strings.Contains(l, "INSERT OR IGNORE INTO oci_manifests") {
			main = l
		}
	}
	if main != "" && !strings.Contains(main, fmt.Sprintf("%s %d ", c.mt, len(c.body))) {
		t.Errorf("the size of the manifest, %d, is not in its row: %s", len(c.body), main)
	}
	for _, p := range c.inMain {
		if !strings.Contains(main, p) {
			t.Errorf("no %q in the Exec that keeps the manifest: %s", p, main)
		}
	}
	if c.execs != 0 && execs != c.execs {
		t.Errorf("%d Execs, want %d", execs, c.execs)
	}
	if got := r.writes.Value("r"); got != c.writes {
		t.Errorf("writes %d, want %d", got, c.writes)
	}
}

func TestStoreFetched(t *testing.T) {
	small := bodyOf("image", rand.New(rand.NewSource(1)))
	large := bodyOf("large", rand.New(rand.NewSource(2)))
	exact := bodyOf("exact", rand.New(rand.NewSource(4)))
	if len(exact) != inlineManifest {
		t.Fatalf("the manifest of the largest size of a row is %d bytes", len(exact))
	}
	for _, c := range []storeCase{
		{name: "a small manifest is a row of the database", body: small, mt: mtOCIManifest, tag: "latest", has: []string{"INSERT OR IGNORE INTO oci_manifests", "INSERT INTO oci_tags", "INSERT INTO audit", `{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json"`, "fetch r img/manifests/", " ok sha256:"}, not: []string{"INSERT INTO uploads", "INSERT OR IGNORE INTO refs"}, execs: 1, writes: 1},
		{name: "a manifest by its digest has no tag", body: small, mt: mtOCIManifest, has: []string{"INSERT OR IGNORE INTO oci_manifests"}, not: []string{"INSERT INTO oci_tags"}, writes: 1},
		{name: "a manifest of exactly the largest size of a row is a row", body: exact, mt: mtOCIManifest, has: []string{"INSERT OR IGNORE INTO oci_manifests"}, not: []string{"INSERT INTO uploads"}, writes: 1},
		{name: "a large manifest is a blob that the manifest holds", body: large, mt: mtOCIManifest, tag: "latest", has: []string{"INSERT INTO uploads", "INSERT OR IGNORE INTO oci_manifests", "INSERT OR IGNORE INTO refs", "fetch r img/manifests/"}, not: []string{`{"schemaVersion": 2, "mediaType"`}, inMain: []string{"ocimanifest:r/img@sha256:XXXX", "DELETE FROM uploads WHERE id = ?"}, execs: 6, writes: 1},
		{name: "not JSON", body: "not json {", mt: mtOCIManifest, err: "the upstream sent a manifest that is not JSON", not: []string{"exec"}},
		{name: "not UTF-8", body: "{\"schemaVersion\": 2, \"x\": \"\xff\"}", mt: mtOCIManifest, err: "the upstream sent a manifest that is not JSON", not: []string{"exec"}},
		{name: "a media type that is not taken", body: small, mt: "text/plain", err: "the upstream sent a manifest that is not taken: the media type text/plain", not: []string{"exec"}},
		{name: "a manifest that is not valid", body: bodyOf("badschema", rand.New(rand.NewSource(3))), mt: mtOCIManifest, err: "the upstream sent a manifest that is not taken: schemaVersion is 2", not: []string{"exec"}},
		{name: "the database fails", body: small, mt: mtOCIManifest, tag: "latest", failAt: 1, err: "down", has: []string{"INSERT OR IGNORE INTO oci_manifests"}},
		{name: "the store fails for a large manifest", body: large, mt: mtOCIManifest, storeIn: 1, err: "store down", not: []string{"INSERT OR IGNORE INTO oci_manifests"}},
		{name: "the database fails after a large manifest was stored: the upload is given up", body: large, mt: mtOCIManifest, tag: "latest", failAt: 6, err: "down", execs: 7},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, nil)
			r.db.failExec = c.failAt
			r.h.Blobs.Store = &pstore{w: r.log, mode: c.storeIn, link: true}
			err := r.h.storeFetched(context.Background(), r.q, "img", hexOf([]byte(c.body)), c.mt, []byte(c.body), c.tag)
			if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("error %v, want %q", err, c.err)
			}
			c.check(t, r)
		})
	}
}

// upstreamOf is an upstream that has one manifest: HEAD says its digest, GET sends it.
func upstreamOf(body, ctype string, head, get int) http.HandlerFunc {
	return func(w http.ResponseWriter, rq *http.Request) {
		if rq.Method == http.MethodHead {
			w.Header().Set("Docker-Content-Digest", "sha256:"+hexOf([]byte(body)))
			w.WriteHeader(head)
			return
		}
		if ctype != "" {
			w.Header().Set("Content-Type", ctype)
		}
		w.WriteHeader(get)
		if get == 200 {
			_, _ = w.Write([]byte(body))
		}
	}
}

// pullCase is one case of TestPullManifest: what pullManifest is given, what the upstream says, and what must have happened.
type pullCase struct {
	name   string
	ref    string
	tag    string
	cached string
	ctype  string
	head   int
	get    int
	err    string
	asked  string
	stored bool
	touch  bool
	change bool
}

// check sees what the upstream was asked, what was written to the database and counted.
func (c pullCase) check(t *testing.T, r *partsRig) {
	var asked []string
	for _, a := range r.asked {
		asked = append(asked, strings.Fields(a)[0])
	}
	if strings.Join(asked, " ") != c.asked {
		t.Errorf("asked %v, want %s", r.asked, c.asked)
	}
	if r.logged("INSERT OR IGNORE INTO oci_manifests") != c.stored {
		t.Errorf("stored: %v", r.log.l)
	}
	if r.logged("UPDATE oci_tags SET updated_at") != c.touch {
		t.Errorf("touch: %v", r.log.l)
	}
	if (r.um.Changed.Value("r") == 1) != c.change || (c.change && !r.logged(" refused ")) {
		t.Errorf("change: %d %v", r.um.Changed.Value("r"), r.log.l)
	}
	if r.logged("INSERT INTO oci_tags") != (c.stored && c.tag != "") {
		t.Errorf("the tag: %v", r.log.l)
	}
	if c.stored && !r.logged(` ok sha256:`) {
		t.Errorf("the audit line of the fetch is not ok: %v", r.log.l)
	}
}

func TestPullManifest(t *testing.T) {
	body := bodyOf("image", rand.New(rand.NewSource(7)))
	sum := hexOf([]byte(body))
	other := strings.Repeat("e", 64)
	for _, c := range []pullCase{
		{name: "a tag that the cache does not have is fetched", ref: "latest", tag: "latest", ctype: mtOCIManifest, head: 200, get: 200, asked: "GET", stored: true},
		{name: "a tag that still names what the cache has is only touched", ref: "latest", tag: "latest", cached: sum, ctype: mtOCIManifest, head: 200, get: 200, asked: "HEAD", touch: true},
		{name: "a tag that names another manifest now is fetched", ref: "latest", tag: "latest", cached: other, ctype: mtOCIManifest, head: 200, get: 200, asked: "HEAD GET", stored: true},
		{name: "a tag that was dropped keeps what the cache has", ref: "latest", tag: "latest", cached: other, head: 404, get: 200, asked: "HEAD", touch: true},
		{name: "a HEAD that is not understood is an error", ref: "latest", tag: "latest", cached: other, head: 418, get: 200, err: "answered 418", asked: "HEAD"},
		{name: "a manifest by its digest is fetched", ref: "sha256:" + sum, ctype: mtOCIManifest, head: 200, get: 200, asked: "GET", stored: true},
		{name: "a manifest by its digest that the upstream does not have", ref: "sha256:" + sum, head: 200, get: 404, err: errMissing.Error(), asked: "GET"},
		{name: "other bytes for a digest are refused and counted", ref: "sha256:" + other, ctype: mtOCIManifest, head: 200, get: 200, err: errChanged.Error(), asked: "GET", change: true},
		{name: "a manifest with no media type is refused", ref: "latest", tag: "latest", ctype: ";;;", head: 200, get: 200, err: "no media type", asked: "GET"},
		{name: "a media type that is not taken is refused", ref: "latest", tag: "latest", ctype: "text/plain", head: 200, get: 200, err: "is not taken", asked: "GET"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPartsRig(t, upstreamOf(body, c.ctype, c.head, c.get))
			err := r.h.pullManifest(context.Background(), r.q, r.client, "img", c.ref, c.tag, c.cached)
			if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("error %v, want %q", err, c.err)
			}
			c.check(t, r)
		})
	}
}

func TestProxyManifest(t *testing.T) {
	body := bodyOf("image", rand.New(rand.NewSource(8)))
	sum := hexOf([]byte(body))
	for _, c := range []struct {
		name     string
		ref      string
		manifest bool // the cache has the manifest (by its digest)
		tag      bool // the cache has the tag
		at       int64
		missed   bool
		qfail    string
		deny     bool
		follower bool // another request is fetching it
		gone     bool // and this one goes away while it waits
		get      int  // what the upstream answers to a GET (default 200)
		code     int
		asked    int
		stale    bool
		stored   bool
	}{
		{name: "a reference that is not one: nothing is there under it", ref: "!!bad!!", code: 404},
		{name: "not allowed", ref: "latest", deny: true, code: 403},
		{name: "a digest in the cache is served with no word to the upstream", ref: "sha256:" + sum, manifest: true, code: 200},
		{name: "a tag that is fresh is served with no word to the upstream", ref: "latest", tag: true, at: 900, code: 200},
		{name: "the database is down", ref: "latest", qfail: "oci_tags", code: 503},
		{name: "a name that the upstream lacked lately is not asked again", ref: "latest", missed: true, code: 404},
		{name: "a tag that is not cached is fetched and kept", ref: "latest", code: 404, asked: 1, stored: true}, // the made-up database answers nothing, so it is a 404 after
		{name: "the upstream has none", ref: "latest", get: 404, code: 404, asked: 1},
		{name: "the upstream fails and nothing is cached", ref: "latest", get: 500, code: 503, asked: 1},
		{name: "the upstream fails and the tag is cached: served as it was, and said to be stale", ref: "latest", tag: true, at: 1, get: 500, code: 200, asked: 2, stale: true},
		{name: "a request that waits for the one that fetches", ref: "latest", follower: true, code: 404},
		{name: "a request that goes away while it waits", ref: "latest", follower: true, gone: true, code: 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			get := c.get
			if get == 0 {
				get = 200
			}
			r := newPartsRig(t, upstreamOf(body, mtOCIManifest, 200, get))
			r.db.manifest, r.db.tag, r.db.tagDigest, r.db.tagAt, r.db.missed, r.db.failQuery = c.manifest, c.tag, strings.Repeat("c", 64), c.at, c.missed, c.qfail
			r.q.Authorize = func(w http.ResponseWriter, _, _ string) bool {
				if c.deny {
					http.Error(w, "denied", http.StatusForbidden)
				}
				return !c.deny
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.follower {
				_, end, _ := r.pool.Flights.Join("m:r/img/" + c.ref)
				if c.gone {
					cancel()
				} else {
					go func() { time.Sleep(5 * time.Millisecond); end(nil) }()
				}
			}
			rec := httptest.NewRecorder()
			rq := httptest.NewRequest("GET", "/v2/r/img/manifests/"+c.ref, nil).WithContext(ctx)
			r.h.proxyManifest(rec, rq, r.q, route{image: "img", kind: kManifest, ref: c.ref})
			if rec.Code != c.code {
				t.Errorf("status %d, want %d: %s", rec.Code, c.code, rec.Body)
			}
			if len(r.asked) != c.asked {
				t.Errorf("the upstream was asked %v, want %d times", r.asked, c.asked)
			}
			if (rec.Header().Get("Warning") != "") != c.stale || (r.um.Stale.Value("r") == 1) != c.stale {
				t.Errorf("stale: %q %d", rec.Header().Get("Warning"), r.um.Stale.Value("r"))
			}
			if r.logged("INSERT OR IGNORE INTO oci_manifests") != c.stored {
				t.Errorf("stored: %v", r.log.l)
			}
		})
	}
}

// bodyOf builds the manifest that a test needs: an image, a large one (a blob, not a row), one of exactly the size that is still a row, or an image that is not valid.
func bodyOf(kind string, r *rand.Rand) string {
	random := func() string { b := make([]byte, 32); r.Read(b); return fmt.Sprintf("%x", b) }
	desc := func(mt string) string {
		return fmt.Sprintf(`{"mediaType": %q, "digest": "sha256:%s", "size": %d}`, mt, random(), r.Intn(5000)+1)
	}
	config, l1, l2 := desc("application/vnd.oci.image.config.v1+json"), desc("application/vnd.oci.image.layer.v1.tar+gzip"), desc("application/vnd.oci.image.layer.v1.tar+gzip")
	schema := 2
	build := func(pad int) string {
		extra := ""
		if pad >= 0 {
			extra = fmt.Sprintf(`, "annotations": {"pad": %q}`, strings.Repeat("x", pad))
		}
		return fmt.Sprintf(`{"schemaVersion": %d, "mediaType": %q, "config": %s, "layers": [%s, %s]%s}`, schema, mtOCIManifest, config, l1, l2, extra)
	}
	switch kind {
	case "badschema":
		schema = 1
	case "large":
		return build(inlineManifest + 10)
	case "exact":
		return build(inlineManifest - len(build(0)))
	}
	return build(-1)
}

func hexOf(b []byte) string { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }
