package npm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

var anormRE = regexp.MustCompile(`[0-9a-f]{16}`)

func anorm(s string) string { return anormRE.ReplaceAllString(s, "X") }

type adb struct {
	log     []string
	have    map[string]string // path -> digest of the files that are there
	qfail   string            // a path whose lookup fails
	execs   int
	failAt  int
	failHow string
	state   string
}

func (d *adb) add(s string) { d.log = append(d.log, anorm(s)) }

func (d *adb) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.add(fmt.Sprint("query ", strings.Join(strings.Fields(s.SQL), " "), s.Args))
	if strings.Contains(s.SQL, "FROM assets a JOIN components c") {
		path := s.Args[1].(string)
		if path == d.qfail {
			return nil, &meta.Unavailable{Msg: "down"}
		}
		if dg, ok := d.have[path]; ok {
			return meta.Rows{{"aid", "comp", dg, int64(3), "x", int64(1), "{}", "", int64(0)}}, nil
		}
		return nil, nil
	}
	if strings.HasPrefix(s.SQL, "SELECT key, state FROM blobs") {
		return meta.Rows{{"blobs/k", d.state}}, nil
	}
	return nil, nil
}

func (d *adb) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.execs++
	var parts []string
	for _, s := range stmts {
		parts = append(parts, fmt.Sprintf("%+v", s))
	}
	d.add("exec " + strings.Join(parts, " | "))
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

type astore struct {
	d    *adb
	puts int
	fail int // the put that fails (0: none)
}

func (s *astore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	s.puts++
	s.d.add("put " + key)
	b, _ := io.ReadAll(r)
	n := int64(len(b))
	if len(b) > 0 && b[0] == '{' && len(b) < 3000 {
		s.d.add("body " + string(b))
	}
	if s.fail > 0 && s.puts == s.fail {
		return n, errors.New("store down")
	}
	return n, nil
}
func (s *astore) Link(context.Context, string, string, int64) (bool, error) { return true, nil }
func (s *astore) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, blob.ErrNotFound
}
func (s *astore) Delete(_ context.Context, key string) error                 { s.d.add("delete " + key); return nil }
func (s *astore) List(context.Context, string, func(blob.Entry) error) error { return nil }

type acase struct {
	pkg     string
	d       doc
	have    map[string]string
	qfail   string
	failAt  int
	failHow string
	putFail int
	state   string
}

type aout struct {
	code   int
	header http.Header
	body   string
	log    []string
	counts string
}

func arun(c acase) aout {
	db := &adb{have: c.have, qfail: c.qfail, failAt: c.failAt, failHow: c.failHow, state: c.state}
	st := &astore{d: db, fail: c.putFail}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	writes := reg.Counter("writes", "x", "repo")
	refused := reg.Counter("refused", "x", "reason")
	base := &raw.Raw{Blobs: &blob.Layer{DB: db, Store: st, Now: fixed}, DB: db, Audit: &audit.Log{DB: db, Now: fixed}, Writes: writes, Refused: refused, Now: fixed}
	p := &NPM{Raw: base}
	q := format.Request{Repo: &settings.Repo{Name: "r"}, Principal: &auth.Principal{}, Remote: "1.2.3.4"}
	r := httptest.NewRequest("PUT", "/pkg", nil)
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if x := recover(); x != nil {
				db.add(fmt.Sprint("PANIC ", x))
			}
		}()
		p.add(rec, r, q, c.pkg, c.d)
	}()
	return aout{code: rec.Code, header: rec.Header(), body: anorm(rec.Body.String()), log: db.log,
		counts: fmt.Sprint(writes.Value("r"), " ", refused.Value("conflict"), refused.Value("quota"))}
}

// tgz makes a tarball of npm: a gzip of a tar with the files under "package/".
func tgz(files map[string]string) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(files[n])), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(files[n]))
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

// publishing is a packument that publishes demo 1.0.0 with the tarball that is made for it; a case changes what it wants to.
type publishing struct {
	pkg, v, tag string
	pj          map[string]any    // the package.json in the tarball
	extra       map[string]string // more files in the tarball
	man         map[string]any    // the manifest that the client sends
	rawMan      json.RawMessage   // or this, as it is
	data        []byte            // or this tarball
	key         string            // the name of the attachment
	length      int64
	b64         string
}

func (b publishing) doc() (string, doc) {
	pkg, v, tag := b.pkg, b.v, b.tag
	if pkg == "" {
		pkg = "demo"
	}
	if v == "" {
		v = "1.0.0"
	}
	if tag == "" {
		tag = "latest"
	}
	pj := map[string]any{"name": pkg, "version": v}
	for k, x := range b.pj {
		pj[k] = x
	}
	files := map[string]string{}
	j, _ := json.Marshal(pj)
	files["package/package.json"] = string(j)
	for k, x := range b.extra {
		files[k] = x
	}
	data := b.data
	if data == nil {
		data = tgz(files)
	}
	man := map[string]any{"name": pkg, "version": v, "description": "d"}
	for k, x := range b.man {
		man[k] = x
	}
	raw := b.rawMan
	if raw == nil {
		raw, _ = json.Marshal(man)
	}
	key := b.key
	if key == "" {
		key = pkg + "-" + v + ".tgz"
	}
	at := attachment{ContentType: "application/octet-stream", Data: base64.StdEncoding.EncodeToString(data), Length: int64(len(data))}
	if b.length != 0 {
		at.Length = b.length
	}
	if b.b64 != "" {
		at.Data = b.b64
	}
	return pkg, doc{Name: pkg, DistTags: map[string]string{tag: v}, Versions: map[string]json.RawMessage{v: raw}, Attachments: map[string]attachment{key: at}}
}

// anAddCase is what a case of TestAdd expects.
type anAddCase struct {
	name   string
	p      publishing
	mod    func(pkg string, d *doc) // changes the packument as it is
	c      acase                    // the database and the store: what is there and what fails
	code   int
	body   []string // pieces of the body of the answer
	has    []string // pieces that the calls must hold
	not    []string // pieces that they must not hold
	times  map[string]int
	counts string
}

func (c anAddCase) check(t *testing.T) {
	pkg, d := c.p.doc()
	if c.mod != nil {
		c.mod(pkg, &d)
	}
	c.c.pkg, c.c.d = pkg, d
	if c.c.state == "" {
		c.c.state = "incoming"
	}
	o := arun(c.c)
	log := strings.Join(o.log, "\n")
	if o.code != c.code {
		t.Fatalf("code %d, want %d: %s\n%s", o.code, c.code, o.body, log)
	}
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
	if c.counts != "" && o.counts != c.counts {
		t.Errorf("counts %q, want %q", o.counts, c.counts)
	}
}

// A version is published against a database, a store and a request that are made up in the test: every call they get is written down, in order.
func TestAdd(t *testing.T) {
	shaOf := func(b publishing) (string, string) {
		_, d := b.doc()
		for _, at := range d.Attachments {
			data, _ := base64.StdEncoding.DecodeString(at.Data)
			return sums(data)
		}
		return "", ""
	}
	same := func(b publishing) string {
		_, d := b.doc()
		for _, at := range d.Attachments {
			data, _ := base64.StdEncoding.DecodeString(at.Data)
			return blob.SumHex(data)
		}
		return ""
	}
	base := publishing{}
	shasum, integrity := shaOf(base)
	manifestOf := func(pad int) json.RawMessage {
		return []byte(`{"name":"demo","version":"1.0.0","pad":"` + strings.Repeat("x", pad) + `"}`)
	}
	_, probe := base.doc()
	var probeData []byte
	for _, at := range probe.Attachments {
		probeData, _ = base64.StdEncoding.DecodeString(at.Data)
	}
	in, _ := inspect(probeData)
	kept, _, _ := publicationManifest("demo", "1.0.0", manifestOf(1000), probeData, in)
	exact := func(delta int) json.RawMessage { return manifestOf(1000 + maxManifest - len(kept) + delta) }
	for _, c := range []anAddCase{
		{name: "a new version", code: 201, body: []string{`"ok":true`, `"id":"demo"`},
			has:   []string{"INSERT INTO assets", "demo/-/demo-1.0.0.tgz", "demo/-/1.0.0.json", `"tag.latest":"1"`, "json_remove", "$.\"tag.latest\""},
			times: map[string]int{"INSERT INTO assets": 2, "json_remove": 1}, counts: "2 0 0",
		},
		{name: "a scoped package", p: publishing{pkg: "@corp/demo"}, code: 201, has: []string{"@corp/demo/-/demo-1.0.0.tgz", "@corp/demo/-/1.0.0.json"}},
		{name: "another tag", p: publishing{tag: "next"}, code: 201, has: []string{`"tag.next":"1"`, "$.\"tag.next\""}},
		{name: "the manifest that is kept", p: publishing{man: map[string]any{"_id": "x", "_rev": "1", "readme": "r", "deprecated": "d", "keep": "k"}}, code: 201,
			has:  []string{`"keep":"k"`, `"dist":{"integrity":"` + integrity + `","shasum":"`, shasum[len(shasum)-8:] + `"}`},
			not:  []string{`"_id"`, `"readme"`, `"deprecated"`, "hasInstallScript", "_hasShrinkwrap"},
			body: []string{`"ok":true`}},
		{name: "an install script is told", p: publishing{pj: map[string]any{"scripts": map[string]string{"postinstall": "x"}}}, code: 201, has: []string{`"hasInstallScript":true`}},
		{name: "a shrinkwrap is told", p: publishing{extra: map[string]string{"package/npm-shrinkwrap.json": "{}"}}, code: 201, has: []string{`"_hasShrinkwrap":true`}},
		{name: "a hash in dist that is right", p: publishing{man: map[string]any{"dist": map[string]string{"shasum": strings.ToUpper(shasum), "integrity": integrity}}}, code: 201},
		{name: "a name that is not one to publish", p: publishing{pkg: "Bad Name"}, code: 400, body: []string{"a name to publish is lower case"}, not: []string{"exec"}},
		{name: "a scoped package whose attachment has no scope", p: publishing{pkg: "@corp/demo", key: "demo-1.0.0.tgz"}, code: 400, body: []string{"is not"}},
		{name: "two attachments", mod: func(_ string, d *doc) { d.Attachments["second.tgz"] = attachment{} }, code: 400, body: []string{"one tarball to a publish"}},
		{name: "no attachment", mod: func(_ string, d *doc) { d.Attachments = nil }, code: 400, body: []string{"one tarball to a publish"}},
		{name: "an attachment of another name", p: publishing{key: "other-1.0.0.tgz"}, code: 400, body: []string{`the attachment \"other-1.0.0.tgz\" is not`, "tgz of this package"}},
		{name: "a version that has no manifest", mod: func(_ string, d *doc) { d.Versions = map[string]json.RawMessage{"2.0.0": []byte(`{}`)} }, code: 400, body: []string{"the packument has no manifest of the version 1.0.0"}},
		{name: "a manifest that is too large", p: publishing{rawMan: make([]byte, maxManifest+1)}, code: 413, body: []string{"the manifest of a version is at most 4 MiB"}},
		{name: "a manifest of the largest size", p: publishing{rawMan: exact(0)}, code: 201},
		{name: "a manifest that is one byte too large when kept", p: publishing{rawMan: exact(1)}, code: 413, body: []string{"the manifest of a version is at most 4 MiB"}},
		{name: "no tag", mod: func(_ string, d *doc) { d.DistTags = nil }, code: 400, body: []string{"name one tag for the version"}},
		{name: "two tags", mod: func(_ string, d *doc) { d.DistTags["next"] = "1.0.0" }, code: 400, body: []string{"name one tag for the version"}},
		{name: "a tag that is a version", p: publishing{tag: "1.0.0"}, code: 400, body: []string{"the tag must be a word that is not a version"}},
		{name: "a tag that names another version", mod: func(_ string, d *doc) { d.DistTags = map[string]string{"latest": "2.0.0"} }, code: 400, body: []string{"must name the version that is published"}},
		{name: "data that is not base64", p: publishing{b64: "!!!"}, code: 400, body: []string{"the data of the attachment is not base64"}},
		{name: "no data", mod: func(_ string, d *doc) {
			for k, a := range d.Attachments {
				a.Data = ""
				d.Attachments[k] = a
			}
		}, code: 400, body: []string{"the data of the attachment is not base64"}},
		{name: "a length that is not that of the data", p: publishing{length: 5}, code: 400, body: []string{"the length of the attachment is not that of its data"}},
		{name: "no length is fine", mod: func(_ string, d *doc) {
			for k, a := range d.Attachments {
				a.Length = 0
				d.Attachments[k] = a
			}
		}, code: 201},
		{name: "a tarball that is not a gzip", p: publishing{data: []byte("no")}, code: 400, body: []string{"the tarball is not a gzip"}},
		{name: "a tarball of another package", p: publishing{pj: map[string]any{"name": "other"}}, code: 400,
			body: []string{"the package.json in the tarball names other@1.0.0, the publish names demo@1.0.0"}},
		{name: "a tarball of another version", p: publishing{pj: map[string]any{"version": "9.9.9"}}, code: 400,
			body: []string{"the package.json in the tarball names demo@9.9.9, the publish names demo@1.0.0"}},
		{name: "a manifest that is not an object", p: publishing{rawMan: []byte(`"x"`)}, code: 400, body: []string{"the manifest of the version is not a JSON object"}},
		{name: "a manifest of another package", p: publishing{man: map[string]any{"name": "other"}}, code: 400, body: []string{"the manifest names other@1.0.0, the publish names demo@1.0.0"}},
		{name: "a manifest of another version", p: publishing{man: map[string]any{"version": "2.0.0"}}, code: 400, body: []string{"the manifest names demo@2.0.0, the publish names demo@1.0.0"}},
		{name: "a shasum that is wrong", p: publishing{man: map[string]any{"dist": map[string]string{"shasum": "bad"}}}, code: 400, body: []string{"the hash in dist is not that of the tarball"}},
		{name: "an integrity that is wrong", p: publishing{man: map[string]any{"dist": map[string]string{"integrity": "sha512-bad"}}}, code: 400, body: []string{"the hash in dist is not that of the tarball"}},
		{name: "the same version again", c: acase{have: map[string]string{"demo/-/1.0.0.json": "m", "demo/-/demo-1.0.0.tgz": same(base)}}, code: 200,
			body: []string{"the version is there with these bytes"}, not: []string{"INSERT INTO assets", "put "}},
		{name: "a version again with other bytes", c: acase{have: map[string]string{"demo/-/1.0.0.json": "m", "demo/-/demo-1.0.0.tgz": "other"}}, code: 409,
			body: []string{"you cannot publish over the previously published version demo@1.0.0"}, not: []string{"put "}},
		{name: "a lookup of the version that fails", c: acase{qfail: "demo/-/1.0.0.json"}, code: 503, body: []string{"not available"}, not: []string{"put "}},
		{name: "a lookup of the tarball that fails", c: acase{have: map[string]string{"demo/-/1.0.0.json": "m"}, qfail: "demo/-/demo-1.0.0.tgz"}, code: 503, not: []string{"put "}},
		{name: "a tarball that is there with other bytes and no manifest", c: acase{have: map[string]string{"demo/-/demo-1.0.0.tgz": "other"}}, code: 409,
			body: []string{"you cannot publish over the previously published version demo@1.0.0"}, not: []string{"1.0.0.json\""}},
		{name: "a store that fails on the tarball", c: acase{putFail: 1}, code: 503, not: []string{"INSERT INTO assets"}},
		{name: "a tarball over the quota", c: acase{failAt: 6, failHow: "quota_bytes"}, code: 413, body: []string{"over the quota of the repository"}},
		{name: "a database that is down at the tarball", c: acase{failAt: 6, failHow: "unavail"}, code: 503},
		{name: "a store that fails on the manifest", c: acase{putFail: 2}, code: 503, times: map[string]int{"INSERT INTO assets": 1}},
		{name: "a database that is down at the manifest", c: acase{failAt: 12, failHow: "unavail"}, code: 503, not: []string{"json_remove"}},
		{name: "a database that refuses the manifest", c: acase{failAt: 12, failHow: "quota_bytes"}, code: 503, not: []string{"json_remove"}},
		{name: "a failed untag changes nothing for the client", c: acase{failAt: 13, failHow: "unavail"}, code: 201, has: []string{"json_remove"}},
	} {
		t.Run(c.name, c.check)
	}
}
