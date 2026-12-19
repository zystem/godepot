package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/raw"
	"github.com/zystem/godepot/internal/settings"
)

var chnormRE = regexp.MustCompile(`[0-9a-f]{16}`)

func chnorm(s string) string { return chnormRE.ReplaceAllString(s, "X") }

type cver struct {
	v       string
	created int64
	props   string // the props of the component, JSON
	body    string // the manifest
}

type cdb struct {
	log      []string
	vers     []cver
	loadFail bool
	files    map[string]bool // paths that are there, for the delete
	execs    int
	failAt   int
	failHow  string
	bodies   map[string]string
}

func (d *cdb) add(s string) { d.log = append(d.log, chnorm(s)) }

func (d *cdb) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.add(fmt.Sprint("query ", strings.Join(strings.Fields(s.SQL), " "), s.Args))
	switch {
	case strings.HasPrefix(s.SQL, "SELECT a.path, a.digest"):
		if d.loadFail {
			return nil, &meta.Unavailable{Msg: "down"}
		}
		pkg := strings.TrimSuffix(s.Args[2].(string), "/-/")
		rows := meta.Rows{{pkg + "/-/junk.txt", "d", int64(1), "{}"}, {pkg + "/-/not a version.json", "d", int64(1), "{}"}}
		for _, v := range d.vers {
			rows = append(rows, []any{pkg + "/-/" + v.v + ".json", blob.SumHex([]byte(v.body)), v.created, v.props})
		}
		return rows, nil
	case strings.HasPrefix(s.SQL, "SELECT size, key FROM blobs"):
		dg := s.Args[0].(string)
		if b, ok := d.bodies[dg]; ok {
			return meta.Rows{{int64(len(b)), "k:" + dg}}, nil
		}
	case strings.Contains(s.SQL, "FROM assets a JOIN components c ON c.id = a.component_id WHERE a.repo = ? AND a.path = ?"):
		if d.files[s.Args[1].(string)] {
			return meta.Rows{{"aid", "comp", "dg", int64(3), "x", int64(1), "{}", "", int64(0)}}, nil
		}
	}
	return nil, nil
}

func (d *cdb) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.execs++
	var parts []string
	for _, s := range stmts {
		parts = append(parts, fmt.Sprintf("%+v", s))
	}
	sort.Strings(parts) // the order of the statements follows the order of a map
	d.add("exec " + strings.Join(parts, " | "))
	if d.failAt > 0 && d.execs == d.failAt {
		if d.failHow == "unavail" {
			return nil, &meta.Unavailable{Msg: "down"}
		}
		return nil, &meta.Refused{Why: d.failHow}
	}
	return make([]int64, len(stmts)), nil
}

type cstore struct{ d *cdb }

func (s *cstore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	return io.Copy(io.Discard, r)
}
func (s *cstore) Link(context.Context, string, string, int64) (bool, error) { return true, nil }
func (s *cstore) Get(_ context.Context, key string, from, to int64) (io.ReadCloser, error) {
	b, ok := s.d.bodies[strings.TrimPrefix(key, "k:")]
	if !ok {
		return nil, blob.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(b)), nil
}
func (s *cstore) Delete(context.Context, string) error                       { return nil }
func (s *cstore) List(context.Context, string, func(blob.Entry) error) error { return nil }

// chlogWriter writes what the audit log says into the calls that are written down.
type chlogWriter struct{ d *cdb }

func (w chlogWriter) Write(b []byte) (int, error) {
	w.d.add("log " + strings.TrimSpace(string(b)))
	return len(b), nil
}

type ccase struct {
	pkg      string
	vers     []cver
	files    map[string]bool
	loadFail bool
	d        doc
	pathRev  string
	deny     bool
	failAt   int
	failHow  string
}

type cout struct {
	code   int
	header http.Header
	body   string
	log    []string
}

func newChangeWorld(c ccase) (*NPM, *cdb) {
	db := &cdb{vers: c.vers, loadFail: c.loadFail, files: c.files, failAt: c.failAt, failHow: c.failHow, bodies: map[string]string{}}
	for _, v := range c.vers {
		db.bodies[blob.SumHex([]byte(v.body))] = v.body
	}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	logger := slog.New(slog.NewTextHandler(chlogWriter{db}, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	base := &raw.Raw{Blobs: &blob.Layer{DB: db, Store: &cstore{d: db}, Now: fixed}, DB: db, Audit: &audit.Log{DB: db, Log: logger, Now: fixed},
		Writes: reg.Counter("w", "x", "repo"), Deletes: reg.Counter("d", "x", "repo"), Refused: reg.Counter("r", "x", "reason"), Now: fixed}
	return &NPM{Raw: base}, db
}

func crun(c ccase) cout {
	p, db := newChangeWorld(c)
	q := format.Request{Repo: &settings.Repo{Name: "r"}, Principal: &auth.Principal{Account: "u", Token: "t"}, Remote: "1.2.3.4",
		Authorize: func(w http.ResponseWriter, action, path string) bool {
			db.add("authorize " + action + " " + path)
			if c.deny {
				http.Error(w, "denied", http.StatusForbidden)
			}
			return !c.deny
		}}
	r := httptest.NewRequest("PUT", "/pkg", nil)
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if x := recover(); x != nil {
				db.add(fmt.Sprint("PANIC ", x))
			}
		}()
		p.change(rec, r, q, c.pkg, c.pathRev, c.d)
	}()
	sort.Strings(db.log)
	return cout{code: rec.Code, header: rec.Header(), body: chnorm(rec.Body.String()), log: db.log}
}

// changing is a packument of the package demo as it is now, which a case changes.
type changing struct {
	d       doc
	pathRev string
	c       ccase
	code    int
	body    []string
	has     []string
	not     []string
	times   map[string]int
}

// world: 1.0.0 has the tag latest, 1.1.0 has the tag next and the deprecation "old", 2.0.0 has nothing.
func changeWorld() ccase {
	c := ccase{pkg: "demo", files: map[string]bool{}}
	for _, v := range []cver{
		{v: "1.0.0", created: 1, props: `{"tag.latest":"1"}`},
		{v: "1.1.0", created: 2, props: `{"tag.next":"1","deprecated":"old"}`},
		{v: "2.0.0", created: 3, props: `{}`},
	} {
		v.body = fmt.Sprintf(`{"name":"demo","version":%q}`, v.v)
		c.vers = append(c.vers, v)
		c.files["demo/-/"+v.v+".json"] = true
		c.files["demo/-/"+tarball("demo", v.v)] = true
	}
	return c
}

func current() doc {
	return doc{Name: "demo", DistTags: map[string]string{"latest": "1.0.0", "next": "1.1.0"},
		Versions: map[string]json.RawMessage{"1.0.0": []byte(`{}`), "1.1.0": []byte(`{"deprecated":"old"}`), "2.0.0": []byte(`{}`)}}
}

func (c changing) check(t *testing.T) {
	cc := changeWorld()
	cc.loadFail, cc.deny, cc.failAt, cc.failHow = c.c.loadFail, c.c.deny, c.c.failAt, c.c.failHow
	if c.c.vers != nil {
		cc.vers = c.c.vers
	}
	cc.d, cc.pathRev = c.d, c.pathRev
	if c.d.Name == "" {
		cc.d = current()
	}
	o := crun(cc)
	log := strings.Join(o.log, "\n")
	if o.code != c.code {
		t.Fatalf("code %d, want %d: %s\n%s", o.code, c.code, o.body, log)
	}
	checkChange(t, o, log, c)
}

func checkChange(t *testing.T, o cout, log string, c changing) {
	t.Helper()
	for _, p := range c.body {
		if !strings.Contains(o.body, p) {
			t.Errorf("the body %q does not hold %q", o.body, p)
		}
	}
	for _, p := range c.has {
		if !strings.Contains(log, p) {
			t.Errorf("the calls do not hold %q:\n%s", p, log)
		}
	}
	for _, p := range c.not {
		if strings.Contains(log, p) {
			t.Errorf("the calls hold %q:\n%s", p, log)
		}
	}
	for p, n := range c.times {
		if got := strings.Count(log, p); got != n {
			t.Errorf("%q is in the calls %d times, want %d:\n%s", p, got, n, log)
		}
	}
}

// with makes a packument from the current one.
func with(mod func(d *doc)) doc {
	d := current()
	mod(&d)
	return d
}

func revOf(t *testing.T) string {
	t.Helper()
	p, _ := newChangeWorld(changeWorld())
	vs, err := p.load(context.Background(), "r", "demo")
	if err != nil {
		t.Fatal(err)
	}
	return rev(vs)
}

// A packument without a tarball changes a package against a database, a store and a request that are made up in the test: every call they get is written down.
func TestChange(t *testing.T) {
	right := revOf(t)
	unpublish := with(func(d *doc) { delete(d.Versions, "2.0.0") })
	for _, c := range []struct {
		name string
		c    changing
	}{
		{"nothing changes", changing{code: 200, body: []string{`"ok":true`, `"id":"demo"`}, not: []string{"exec", "log ", "authorize"}}},
		{"no such package", changing{c: ccase{vers: []cver{}}, code: 404, body: []string{"no such package"}}},
		{"a database that is down", changing{c: ccase{loadFail: true}, code: 503, body: []string{"not available"}}},
		{"the revision of the packument is right", changing{d: with(func(d *doc) { d.Rev = right }), code: 200}},
		{"the revision of the packument is wrong", changing{d: with(func(d *doc) { d.Rev = "wrong" }), code: 409, body: []string{"the package changed since it was read: read it again"}}},
		{"the revision of the address is right", changing{pathRev: right, code: 200}},
		{"the revision of the address is wrong", changing{pathRev: "wrong", code: 409, body: []string{"the package changed since it was read"}}},
		{"a new version", changing{d: with(func(d *doc) { d.Versions["9.9.9"] = []byte(`{}`) }), code: 400, body: []string{"a new version comes with its tarball: 9.9.9"}}},
		{"a version taken away with no revision", changing{d: unpublish, code: 400, body: []string{"versions are taken away by npm unpublish, which writes to a revision"}, not: []string{"authorize"}}},
		{"a version taken away by who may not delete", changing{d: unpublish, pathRev: right, c: ccase{deny: true}, code: 403, has: []string{"authorize delete demo"}, not: []string{"exec"}}},
		{"a version taken away", changing{d: unpublish, pathRev: right, code: 200, has: []string{"authorize delete demo", "demo/-/2.0.0.json", "demo/-/demo-2.0.0.tgz"}, not: []string{"npm_change"}}},
		{"a version taken away with a change", changing{d: with(func(d *doc) {
			delete(d.Versions, "2.0.0")
			d.Versions["1.0.0"] = []byte(`{"deprecated":"x"}`)
		}), pathRev: right, code: 200, has: []string{"1 changes, 1 versions gone", "demo/-/demo-2.0.0.tgz", `action=npm_change repo=r path=demo result=ok detail="1 changes, 1 versions gone"`}}},
		{"a tag that is a version", changing{d: with(func(d *doc) { d.DistTags = map[string]string{"1.0.0": "1.0.0"} }), code: 400, body: []string{`the tag \"1.0.0\" names a version that is not there`}}},
		{"a tag that is not a word", changing{d: with(func(d *doc) { d.DistTags = map[string]string{"Bad Tag": "1.0.0"} }), code: 400, body: []string{`the tag \"Bad Tag\" names`}}},
		{"a tag of a version that is not there", changing{d: with(func(d *doc) { d.DistTags = map[string]string{"stable": "9.9.9"} }), code: 400, body: []string{`the tag \"stable\" names a version that is not there`}}},
		{"a tag of a version that is taken away", changing{d: with(func(d *doc) {
			delete(d.Versions, "2.0.0")
			d.DistTags = map[string]string{"latest": "2.0.0", "next": "1.1.0"}
		}), pathRev: right, code: 400, body: []string{`the tag \"latest\" names a version that is not there`}}},
		{"a tag that is taken off", changing{d: with(func(d *doc) { d.DistTags = map[string]string{"latest": "1.0.0"} }), code: 200,
			has: []string{`$."tag.next"`, "demo/-/1.1.0.json", "1 changes, 0 versions gone", "log level=INFO msg=audit"[:0] + "npm_change"}, times: map[string]int{"json_remove": 1}}},
		{"a tag of a version that is taken away is not taken off", changing{d: with(func(d *doc) {
			delete(d.Versions, "1.1.0")
			d.DistTags = map[string]string{"latest": "1.0.0"}
		}), pathRev: right, code: 200, not: []string{`$."tag.next"`, "npm_change"}, has: []string{"authorize delete demo", "demo/-/1.1.0.json"}}},
		{"a tag that moves", changing{d: with(func(d *doc) { d.DistTags["latest"] = "2.0.0" }), code: 200,
			has: []string{`$."tag.latest"`, "demo/-/2.0.0.json]", "2 changes, 0 versions gone", "json_set(props, ?, '1')"}}},
		{"a new tag", changing{d: with(func(d *doc) { d.DistTags["beta"] = "2.0.0" }), code: 200, has: []string{`$."tag.beta"`, "2 changes, 0 versions gone"}}},
		{"a tag that stays", changing{d: with(func(d *doc) { d.DistTags["next"] = "1.1.0" }), code: 200, not: []string{"exec"}}},
		{"a deprecation", changing{d: with(func(d *doc) { d.Versions["2.0.0"] = []byte(`{"deprecated":"do not use"}`) }), code: 200,
			has: []string{"json_set(props, '$.deprecated', ?)", "do not use", "demo/-/2.0.0.json]", "1 changes, 0 versions gone"}}},
		{"a deprecation that is lifted by an empty message", changing{d: with(func(d *doc) { d.Versions["1.1.0"] = []byte(`{"deprecated":""}`) }), code: 200,
			has: []string{"json_remove(props, '$.deprecated')", "demo/-/1.1.0.json]"}}},
		{"a deprecation that is lifted by none", changing{d: with(func(d *doc) { d.Versions["1.1.0"] = []byte(`{}`) }), code: 200, has: []string{"json_remove(props, '$.deprecated')"}}},
		{"a deprecation that is lifted by null", changing{d: with(func(d *doc) { d.Versions["1.1.0"] = []byte(`{"deprecated":null}`) }), code: 200, has: []string{"json_remove(props, '$.deprecated')"}}},
		{"a deprecation that stays", changing{d: with(func(d *doc) { d.Versions["1.1.0"] = []byte(`{"deprecated":"old"}`) }), code: 200, not: []string{"exec"}}},
		{"a deprecation that is not JSON", changing{d: with(func(d *doc) { d.Versions["2.0.0"] = []byte(`no`) }), code: 200, not: []string{"exec"}}},
		{"a deprecation message of the largest length", changing{d: with(func(d *doc) {
			d.Versions["2.0.0"] = []byte(`{"deprecated":"` + strings.Repeat("d", 4096) + `"}`)
		}), code: 200, has: []string{"json_set"}}},
		{"a deprecation message that is too long", changing{d: with(func(d *doc) {
			d.Versions["2.0.0"] = []byte(`{"deprecated":"` + strings.Repeat("d", 4097) + `"}`)
		}), code: 400, body: []string{"a deprecation message is at most 4096 bytes"}, not: []string{"exec"}}},
		{"a database that is down at the change", changing{d: with(func(d *doc) { d.Versions["2.0.0"] = []byte(`{"deprecated":"x"}`) }), c: ccase{failAt: 1, failHow: "unavail"}, code: 503,
			not: []string{"log "}}},
		{"a failure that is a refusal", changing{d: with(func(d *doc) { d.Versions["2.0.0"] = []byte(`{"deprecated":"x"}`) }), c: ccase{failAt: 1, failHow: "other"}, code: 503}},
		{"a delete that fails", changing{d: unpublish, pathRev: right, c: ccase{failAt: 2, failHow: "unavail"}, code: 503}},
	} {
		t.Run(c.name, c.c.check)
	}
}
