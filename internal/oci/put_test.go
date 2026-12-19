package oci

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
)

var pnormRE = regexp.MustCompile(`[0-9a-f]{16}`)

func pnorm(s string) string { return pnormRE.ReplaceAllString(s, "X") }

type plog struct {
	mu sync.Mutex
	l  []string
}

func (w *plog) add(s string) { w.mu.Lock(); w.l = append(w.l, pnorm(s)); w.mu.Unlock() }

type pdb struct {
	w       *plog
	have    string // "all", "none", "first"
	state   string
	qfail   bool
	execs   int
	failAt  int
	failHow string
}

func (d *pdb) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.w.add(fmt.Sprint("query ", strings.Join(strings.Fields(s.SQL), " "), s.Args))
	if strings.Contains(s.SQL, "FROM oci_blobs") || strings.Contains(s.SQL, "FROM oci_manifests") {
		if d.qfail {
			return nil, &meta.Unavailable{Msg: "down"}
		}
		var rows meta.Rows
		for i, a := range s.Args[2:] {
			if d.have == "all" || (d.have == "first" && i == 0) {
				rows = append(rows, []any{a})
			}
		}
		return rows, nil
	}
	if strings.HasPrefix(s.SQL, "SELECT key, state FROM blobs") {
		return meta.Rows{{"blobs/k", d.state}}, nil
	}
	return nil, nil
}

func (d *pdb) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.execs++
	var parts []string
	for _, s := range stmts {
		parts = append(parts, fmt.Sprintf("%+v", s))
	}
	d.w.add("exec " + strings.Join(parts, " | "))
	if d.failAt > 0 && d.execs == d.failAt {
		switch d.failHow {
		case "unavail":
			return nil, &meta.Unavailable{Msg: "down"}
		case "plain":
			return nil, errors.New("plain")
		}
		return nil, &meta.Refused{Why: d.failHow}
	}
	return make([]int64, len(stmts)), nil
}

type pstore struct {
	w    *plog
	mode int
	link bool
}

func (s *pstore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	s.w.add("put " + key)
	if s.mode == 1 {
		return 0, errors.New("store down")
	}
	return io.Copy(io.Discard, r)
}
func (s *pstore) Link(context.Context, string, string, int64) (bool, error) {
	s.w.add("link")
	return s.link, nil
}
func (s *pstore) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, blob.ErrNotFound
}
func (s *pstore) Delete(_ context.Context, key string) error                 { s.w.add("delete " + key); return nil }
func (s *pstore) List(context.Context, string, func(blob.Entry) error) error { return nil }

type pcase struct {
	ref      string
	body     string
	ctype    string
	allow    bool
	immut    bool
	have     string
	qfail    bool
	failAt   int
	failHow  string
	store    int
	link     bool
	state    string
	maxMan   int64
	bodyFail bool
	address  string
}

type perrReader struct{ s string }

func (e *perrReader) Read(p []byte) (int, error) {
	if e.s == "" {
		return 0, errors.New("broken")
	}
	n := copy(p, e.s)
	e.s = e.s[n:]
	return n, nil
}

type pout struct {
	code   int
	header http.Header
	body   string
	log    []string
	counts string
}

func prun(c pcase) pout {
	lw := &plog{}
	db := &pdb{w: lw, have: c.have, state: c.state, qfail: c.qfail, failAt: c.failAt, failHow: c.failHow}
	st := &pstore{w: lw, mode: c.store, link: c.link}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	writes := reg.Counter("writes", "x", "repo")
	refused := reg.Counter("refused", "x", "reason")
	h := &OCI{Blobs: &blob.Layer{DB: db, Store: st, Now: fixed}, DB: db, Audit: &audit.Log{DB: db, Now: fixed},
		Writes: writes, Refused: refused, Now: fixed, MaxManifest: c.maxMan}
	repo := &settings.Repo{Name: "r"}
	if c.immut {
		repo.ImmutableTags = []string{"latest"}
	}
	q := format.Request{Repo: repo, Principal: &auth.Principal{}, Address: c.address, Remote: "1.2.3.4",
		Authorize: func(w http.ResponseWriter, action, path string) bool {
			lw.add("authorize " + action + " " + path)
			if !c.allow {
				http.Error(w, "denied", http.StatusForbidden)
			}
			return c.allow
		},
	}
	var rd io.Reader = strings.NewReader(c.body)
	if c.bodyFail {
		rd = &perrReader{s: c.body[:len(c.body)/2]}
	}
	r := httptest.NewRequest("PUT", "/v2/r/img/manifests/"+c.ref, rd)
	if c.ctype != "" {
		r.Header.Set("Content-Type", c.ctype)
	}
	rec := httptest.NewRecorder()
	rt := route{image: "img", kind: "manifests", ref: c.ref}
	func() {
		defer func() {
			if p := recover(); p != nil {
				lw.add(fmt.Sprint("PANIC ", p))
			}
		}()
		h.putManifest(rec, r, q, rt)
	}()
	o := pout{code: rec.Code, header: rec.Header(), body: pnorm(rec.Body.String()), log: lw.l}
	o.counts = fmt.Sprint("writes=", writes.Value("r"), " ", refused.Value("digest"), refused.Value("conflict"))
	return o
}

func manifestJSON(m map[string]any) string { b, _ := json.Marshal(m); return string(b) }

func sumOf(body string) string { x := sha256.Sum256([]byte(body)); return hex.EncodeToString(x[:]) }

// pwant is what a case of TestPutManifest expects.
type pwant struct {
	name   string
	c      pcase
	code   int
	errors string            // the code of the error in the body
	has    []string          // pieces that the log must hold
	not    []string          // pieces that it must not hold
	head   map[string]string // "-" is none
	count  string
	times  map[string]int // how many times a piece is in the log
	body   []string       // pieces of the body of the answer
}

func (c pwant) check(t *testing.T, o pout) {
	log := strings.Join(o.log, "\n")
	var e struct {
		Errors []struct{ Code string }
	}
	_ = json.Unmarshal([]byte(o.body), &e)
	got := ""
	if len(e.Errors) > 0 {
		got = e.Errors[0].Code
	}
	if o.code != c.code || got != c.errors {
		t.Fatalf("code %d, error %q (%s)\n%s", o.code, got, o.body, log)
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

// A manifest is put against a database, a store and a request that are made up in the test: every call they get is written down, in order.
func TestPutManifest(t *testing.T) {
	cfg := "sha256:" + strings.Repeat("a", 64)
	lay := "sha256:" + strings.Repeat("b", 64)
	sub := "sha256:" + strings.Repeat("c", 64)
	image := manifestJSON(map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest, "artifactType": "application/x-art",
		"config": map[string]any{"mediaType": "x", "size": 1, "digest": cfg}, "layers": []any{map[string]any{"mediaType": "y", "size": 2, "digest": lay}},
		"subject": map[string]any{"mediaType": mtOCIManifest, "size": 3, "digest": sub}, "annotations": map[string]string{"k": "v"}})
	plain := manifestJSON(map[string]any{"schemaVersion": 2, "config": map[string]any{"mediaType": "application/x-config", "size": 1, "digest": cfg}})
	index := manifestJSON(map[string]any{"schemaVersion": 2, "manifests": []any{map[string]any{"mediaType": mtOCIManifest, "size": 3, "digest": sub}}})
	padded := func(n int) string {
		m := map[string]any{"schemaVersion": 2, "config": map[string]any{"mediaType": "x", "size": 1, "digest": cfg}, "annotations": map[string]string{"big": ""}}
		m["annotations"] = map[string]string{"big": strings.Repeat("x", n-len(manifestJSON(m)))}
		return manifestJSON(m)
	}
	hasDigest := func(body string) string { return "sha256:" + sumOf(body) }
	for _, c := range []pwant{
		{name: "an image under a tag", c: pcase{ref: "v1", body: image, ctype: mtOCIManifest, allow: true, have: "all"},
			code: 201, has: []string{"INSERT OR IGNORE INTO oci_manifests", "INSERT INTO oci_tags", "INSERT OR IGNORE INTO oci_links", "'blob'", "INSERT INTO audit", " XXXX application/x-art {\"k\":\"v\"} anonymous 1000", "authorize write img\n",
				"XXXX XXXX 2] Why:blob_unknown}", fmt.Sprintf("ok sha256:XXXX %d bytes %s", len(image), mtOCIManifest), "put r img/manifests/v1 ok"},
			not: []string{"immutable_tag", "put uploads/"}, count: "writes=1 0 0",
			head: map[string]string{"Location": "/v2/r/img/manifests/sha256:" + sumOf(image), "Docker-Content-Digest": hasDigest(image), "OCI-Subject": sub, "Content-Length": "0"}},
		{name: "a group is the address of the Location", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, have: "all", address: "grp"},
			code: 201, head: map[string]string{"Location": "/v2/grp/img/manifests/sha256:" + sumOf(plain), "OCI-Subject": "-"}},
		{name: "an artifact type that falls back to the config", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, have: "all"},
			code: 201, has: []string{"  application/x-config  anonymous 1000"}},
		{name: "an image under its digest has no tag", c: pcase{ref: hasDigest(plain), body: plain, ctype: mtOCIManifest, allow: true, have: "all"},
			code: 201, not: []string{"INSERT INTO oci_tags"}},
		{name: "an index names its children", c: pcase{ref: "v1", body: index, ctype: mtOCIIndex, allow: true, have: "all"},
			code: 201, has: []string{"'child'", "FROM oci_manifests", "XXXX 1] Why:blob_unknown}"}},
		{name: "a media type with a parameter", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest + "; charset=utf-8", allow: true, have: "all"}, code: 201},
		{name: "who may not write is refused", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, have: "all"},
			code: 403, has: []string{"authorize"}, not: []string{"exec "}},
		{name: "a tag that is not one", c: pcase{ref: ".bad", body: plain, ctype: mtOCIManifest, allow: true}, code: 400, errors: "TAG_INVALID", not: []string{"authorize"}},
		{name: "a digest that is not one", c: pcase{ref: "sha256:zz", body: plain, ctype: mtOCIManifest, allow: true}, code: 400, errors: "DIGEST_INVALID"},
		{name: "a body that has not the digest of the address", c: pcase{ref: "sha256:" + strings.Repeat("1", 64), body: plain, ctype: mtOCIManifest, allow: true, have: "all"},
			code: 400, errors: "DIGEST_INVALID", body: []string{`"digest":"sha256:XXXX"`}, has: []string{"put r img/manifests/sha256:XXXX refused the bytes do not have the digest of the address"}, count: "writes=0 1 0", not: []string{"INSERT OR IGNORE INTO oci_manifests"}},
		{name: "a body that cannot be read", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, bodyFail: true}, code: 400, errors: "MANIFEST_INVALID", body: []string{"the body could not be read"}},
		{name: "a body that is too large", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, maxMan: 20}, code: 413, errors: "MANIFEST_INVALID"},
		{name: "a body of the largest size is taken", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, have: "all", maxMan: int64(len(plain))}, code: 201},
		{name: "no Content-Type", c: pcase{ref: "v1", body: plain, allow: true}, code: 400, errors: "MANIFEST_INVALID", body: []string{"the Content-Type is the media type of the manifest"}},
		{name: "a body that is not JSON", c: pcase{ref: "v1", body: "no", ctype: mtOCIManifest, allow: true}, code: 400, errors: "MANIFEST_INVALID"},
		{name: "a body that is not UTF-8", c: pcase{ref: "v1", body: "{\"a\":\"\xff\"}", ctype: mtOCIManifest, allow: true}, code: 400, errors: "MANIFEST_INVALID"},
		{name: "a mediaType that is not the Content-Type", c: pcase{ref: "v1", body: image, ctype: mtDockerManifest, allow: true, have: "all"}, code: 400, errors: "MANIFEST_INVALID",
			body: []string{`"mediaType":"` + mtOCIManifest + `"`, `"contentType":"` + mtDockerManifest + `"`}},
		{name: "a media type that is not taken", c: pcase{ref: "v1", body: plain, ctype: "text/plain", allow: true}, code: 400, errors: "MANIFEST_INVALID"},
		{name: "a blob that the name does not have", c: pcase{ref: "v1", body: image, ctype: mtOCIManifest, allow: true, have: "none"}, code: 400, errors: "MANIFEST_BLOB_UNKNOWN"},
		{name: "a database that cannot be asked", c: pcase{ref: "v1", body: image, ctype: mtOCIManifest, allow: true, have: "all", qfail: true}, code: 503, errors: "UNAVAILABLE"},
		{name: "a small manifest is a row", c: pcase{ref: "v1", body: padded(inlineManifest), ctype: mtOCIManifest, allow: true, have: "all", maxMan: 1 << 20, link: true, state: "incoming"},
			code: 201, not: []string{"put uploads/"}},
		{name: "a large manifest is a blob", c: pcase{ref: "v1", body: padded(inlineManifest + 1), ctype: mtOCIManifest, allow: true, have: "all", maxMan: 1 << 20, link: true, state: "incoming"},
			code: 201, has: []string{"put uploads/", "link"}},
		{name: "a large manifest that the store cannot take", c: pcase{ref: "v1", body: padded(inlineManifest + 1), ctype: mtOCIManifest, allow: true, have: "all", maxMan: 1 << 20, store: 1},
			code: 502, errors: "UNAVAILABLE", not: []string{"INSERT OR IGNORE INTO oci_manifests"}},
		{name: "a tag that cannot move", c: pcase{ref: "latest", body: plain, ctype: mtOCIManifest, allow: true, have: "all", immut: true, failAt: 1, failHow: "immutable_tag"},
			code: 409, errors: "DENIED", has: []string{"Why:immutable_tag}", "AND digest <> ?", "refused the tag is immutable and names another manifest"}, body: []string{`"tag":"latest"`}, count: "writes=0 0 1"},
		{name: "a tag that may move has no guard", c: pcase{ref: "latest", body: plain, ctype: mtOCIManifest, allow: true, have: "all"}, code: 201, not: []string{"immutable_tag"}},
		{name: "a large manifest is given up when its tag cannot move", c: pcase{ref: "latest", body: padded(inlineManifest + 1), ctype: mtOCIManifest, allow: true, have: "all", immut: true,
			maxMan: 1 << 20, link: true, state: "incoming", failAt: 6, failHow: "immutable_tag"}, code: 409, errors: "DENIED", has: []string{"INSERT INTO oci_tags"}, times: map[string]int{"DELETE FROM uploads WHERE id": 2}},
		{name: "a blob that went while the manifest was put", c: pcase{ref: "v1", body: image, ctype: mtOCIManifest, allow: true, have: "all", failAt: 1, failHow: "blob_unknown"},
			code: 400, errors: "MANIFEST_BLOB_UNKNOWN", has: []string{"Why:blob_unknown"}},
		{name: "another refusal is the database's", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, have: "all", failAt: 1, failHow: "other"}, code: 502, errors: "UNAVAILABLE"},
		{name: "a database that is down", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, have: "all", failAt: 1, failHow: "unavail"}, code: 503, errors: "UNAVAILABLE", count: "writes=0 0 0"},
		{name: "a failure of the store", c: pcase{ref: "v1", body: plain, ctype: mtOCIManifest, allow: true, have: "all", failAt: 1, failHow: "plain"}, code: 502, errors: "UNAVAILABLE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.check(t, prun(c.c))
		})
	}
}
