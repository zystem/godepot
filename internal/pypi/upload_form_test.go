package pypi

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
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

var unormRE = regexp.MustCompile(`[0-9a-f]{16}`)

func unorm(s string) string { return unormRE.ReplaceAllString(s, "X") }

type udb struct {
	log     []string
	have    map[string]string
	qfail   string
	store   *ustore
	nostat  bool
	execs   int
	failAt  int
	failHow string
	state   string
}

func (d *udb) add(s string) { d.log = append(d.log, unorm(s)) }

func (d *udb) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.add(fmt.Sprint("query ", strings.Join(strings.Fields(s.SQL), " "), s.Args))
	switch {
	case strings.Contains(s.SQL, "FROM assets a JOIN components c"):
		path := s.Args[1].(string)
		if path == d.qfail {
			return nil, &meta.Unavailable{Msg: "down"}
		}
		if dg, ok := d.have[path]; ok {
			return meta.Rows{{"aid", "comp", dg, int64(3), "x", int64(1), "{}", "", int64(0)}}, nil
		}
	case strings.HasPrefix(s.SQL, "SELECT key, state FROM blobs"):
		return meta.Rows{{"blobs/k", d.state}}, nil
	case strings.HasPrefix(s.SQL, "SELECT size, key FROM blobs"):
		dg := s.Args[0].(string)
		if b, ok := d.store.bydigest[dg]; ok && !d.nostat {
			return meta.Rows{{int64(len(b)), "k:" + dg}}, nil
		}
	}
	return nil, nil
}

func (d *udb) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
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

type ustore struct {
	d        *udb
	puts     int
	fail     int
	bydigest map[string][]byte
}

func (s *ustore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	s.puts++
	s.d.add("put " + key)
	b, err := io.ReadAll(r)
	if err != nil {
		s.d.add("put read error " + unorm(err.Error()))
		return int64(len(b)), err
	}
	s.bydigest[blob.SumHex(b)] = b
	if s.fail > 0 && s.puts == s.fail {
		return int64(len(b)), errors.New("store down")
	}
	return int64(len(b)), nil
}
func (s *ustore) Link(context.Context, string, string, int64) (bool, error) { return true, nil }
func (s *ustore) Get(_ context.Context, key string, from, to int64) (io.ReadCloser, error) {
	b, ok := s.bydigest[strings.TrimPrefix(key, "k:")]
	if !ok {
		return nil, blob.ErrNotFound
	}
	if to < 0 || to >= int64(len(b)) {
		to = int64(len(b)) - 1
	}
	return io.NopCloser(bytes.NewReader(b[from : to+1])), nil
}
func (s *ustore) Delete(_ context.Context, key string) error                 { s.d.add("delete " + key); return nil }
func (s *ustore) List(context.Context, string, func(blob.Entry) error) error { return nil }

type ucase struct {
	ctype   string
	body    []byte
	anon    bool
	deny    bool
	have    map[string]string
	qfail   string
	nostat  bool
	failAt  int
	failHow string
	putFail int
	state   string
}

type uout struct {
	code   int
	header http.Header
	body   string
	log    []string
	counts string
}

func urun(c ucase) uout {
	db := &udb{have: c.have, qfail: c.qfail, nostat: c.nostat, failAt: c.failAt, failHow: c.failHow, state: c.state}
	st := &ustore{d: db, fail: c.putFail, bydigest: map[string][]byte{}}
	db.store = st
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	writes := reg.Counter("writes", "x", "repo")
	refused := reg.Counter("refused", "x", "reason")
	base := &raw.Raw{Blobs: &blob.Layer{DB: db, Store: st, Now: fixed}, DB: db, Audit: &audit.Log{DB: db, Now: fixed}, Writes: writes, Refused: refused, Now: fixed}
	p := &PyPI{Raw: base}
	pr := &auth.Principal{Account: "u", Token: "t"}
	if c.anon {
		pr = &auth.Principal{}
	}
	q := format.Request{Repo: &settings.Repo{Name: "r"}, Principal: pr, Remote: "1.2.3.4",
		Authorize: func(w http.ResponseWriter, action, path string) bool {
			db.add("authorize " + action + " " + path)
			if c.deny || c.anon {
				http.Error(w, "denied", http.StatusForbidden)
				return false
			}
			return true
		}}
	r := httptest.NewRequest("POST", "/legacy/", bytes.NewReader(c.body))
	r.Header.Set("Content-Type", c.ctype)
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if x := recover(); x != nil {
				db.add(fmt.Sprint("PANIC ", x))
			}
		}()
		p.upload(rec, r, q)
	}()
	return uout{code: rec.Code, header: rec.Header(), body: unorm(rec.Body.String()), log: db.log,
		counts: fmt.Sprint(writes.Value("r"), " ", refused.Value("conflict"), refused.Value("quota"))}
}

// wheel makes a wheel: a zip with the METADATA of the project and the version, and the extra headers; entries are more files in it.
func wheel(name, version, headers string, entries map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(n, body string) {
		w, _ := zw.Create(n)
		_, _ = w.Write([]byte(body))
	}
	add(name+"-"+version+".dist-info/METADATA", "Metadata-Version: 2.1\nName: "+name+"\nVersion: "+version+"\n"+headers+"\nbody\n")
	add("pkg/__init__.py", "")
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		add(n, entries[n])
	}
	_ = zw.Close()
	return buf.Bytes()
}

// form is the request of an upload: the fields in order, and the file in its place among them (-1 is at the end).
type form struct {
	file    string
	content []byte
	fields  [][2]string
	at      int
	second  bool // a second file
	other   bool // a file under another name
	noFile  bool
	cut     bool // the body ends in the middle
}

func (f form) request() (string, []byte) {
	file, content := f.file, f.content
	if file == "" {
		file, content = "demo-1.0.tar.gz", []byte("sdist")
	}
	fields := f.fields
	if fields == nil {
		fields = [][2]string{{"name", "demo"}, {"version", "1.0"}}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	put := func() {
		w, _ := mw.CreateFormFile("content", file)
		_, _ = w.Write(content)
	}
	at := f.at
	if at < 0 || at > len(fields) {
		at = len(fields)
	}
	for i, kv := range fields {
		if i == at && !f.noFile {
			put()
		}
		_ = mw.WriteField(kv[0], kv[1])
	}
	if at == len(fields) && !f.noFile {
		put()
	}
	if f.second {
		put()
	}
	if f.other {
		w, _ := mw.CreateFormFile("attachment", "other.txt")
		_, _ = w.Write([]byte("another"))
	}
	_ = mw.Close()
	body := buf.Bytes()
	if f.cut {
		last := bytes.LastIndex(body[:len(body)-len(mw.Boundary())-8], []byte("--"+mw.Boundary()))
		body = body[:last+len(mw.Boundary())+12] // in the headers of the last part
	}
	return mw.FormDataContentType(), body
}

// anUploadCase is what a case of TestUpload expects.
type anUploadCase struct {
	name   string
	f      form
	c      ucase // what is there and what fails; the body is made from f
	ctype  string
	code   int
	body   []string
	has    []string
	not    []string
	times  map[string]int
	counts string
}

func (c anUploadCase) check(t *testing.T) {
	ct, body := c.f.request()
	c.c.ctype, c.c.body = ct, body
	if c.ctype != "" {
		c.c.ctype = c.ctype
	}
	if c.c.state == "" {
		c.c.state = "incoming"
	}
	o := urun(c.c)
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

// A file is uploaded against a database, a store and a request that are made up in the test: every call they get is written down, in order.
func TestUpload(t *testing.T) {
	whl := "demo-1.0-py3-none-any.whl"
	wpath := "files/demo/" + whl
	good := wheel("demo", "1.0", "Requires-Python: >=3.8\n", nil)
	fields := func(kv ...string) [][2]string {
		out := [][2]string{}
		for i := 0; i < len(kv); i += 2 {
			out = append(out, [2]string{kv[i], kv[i+1]})
		}
		return out
	}
	nv := fields("name", "demo", "version", "1.0")
	released := map[string]int{"DELETE FROM uploads WHERE id": 1}
	for _, c := range []anUploadCase{
		{name: "a source distribution", code: 201, has: []string{"authorize write files/demo/demo-1.0.tar.gz", "INSERT INTO assets", `{"name":"demo","version":"1.0"}`, "application/octet-stream 1000"},
			times: map[string]int{"INSERT INTO assets": 1}, counts: "1 0 0"},
		{name: "a name that is not normal", f: form{fields: fields("name", "Demo", "version", "1.0")}, code: 201},
		{name: "a version with a dash and an underscore", f: form{file: "demo-1.0_1.tar.gz", fields: fields("name", "demo", "version", "1.0-1")}, code: 201, has: []string{`"version":"1.0_1"`}},
		{name: "a file under another name is no file", f: form{other: true}, code: 201},
		{name: "requires_python keeps its case", f: form{fields: fields("name", "demo", "version", "1.0", "requires_python", ">=3.7 Python")}, code: 201, has: []string{`"requires_python":">=3.7 Python"`}},
		{name: "the file after the fields", f: form{at: -1}, code: 201},
		{name: "the file before the fields", f: form{at: 0}, code: 201},
		{name: "requires_python of the form", f: form{fields: fields("name", "demo", "version", "1.0", "requires_python", ">=3.7")}, code: 201, has: []string{`"requires_python":">=3.7"`}},
		{name: "requires_python of 256 bytes", f: form{fields: fields("name", "demo", "version", "1.0", "requires_python", strings.Repeat("p", 256))}, code: 201, has: []string{`"requires_python"`}},
		{name: "requires_python of 257 bytes is not kept", f: form{fields: fields("name", "demo", "version", "1.0", "requires_python", strings.Repeat("p", 257))}, code: 201, not: []string{`"requires_python"`}},
		{name: "a digest in capitals", f: form{fields: fields("name", "demo", "version", "1.0", "sha256_digest", strings.ToUpper(blob.SumHex([]byte("sdist"))))}, code: 201},
		{name: "a digest that is wrong", f: form{fields: fields("name", "demo", "version", "1.0", "sha256_digest", "bad")}, code: 400, body: []string{"the sha256_digest is not that of the bytes"}, times: released},
		{name: "the action file_upload", f: form{fields: fields("name", "demo", "version", "1.0", ":action", "file_upload")}, code: 201},
		{name: "another action", f: form{fields: fields("name", "demo", "version", "1.0", ":action", "submit")}, code: 400, body: []string{"the action submit is not taken: only file_upload"}, times: released},
		{name: "another name", f: form{fields: fields("name", "other", "version", "1.0")}, code: 400, body: []string{`the name "other" is not the project of the file name (demo)`}, times: released},
		{name: "no name", f: form{fields: fields("version", "1.0")}, code: 400, body: []string{`the name "" is not the project`}},
		{name: "another version", f: form{fields: fields("name", "demo", "version", "2.0")}, code: 400, body: []string{`the version "2.0" is not that of the file name (1.0)`}},
		{name: "no version", f: form{fields: fields("name", "demo")}, code: 400, body: []string{`the version "" is not that of the file name`}},
		{name: "a field name is not read in small letters", f: form{fields: fields("name", "demo", "version", "1.0", "Name", "other")}, code: 201},
		{name: "a field called content that is not a file", f: form{fields: fields("name", "demo", "version", "1.0", "content", "text")}, code: 201},
		{name: "a wheel", f: form{file: whl, content: good}, code: 201, has: []string{wpath + ".metadata", `"requires_python":">=3.8"`, "text/plain; charset=utf-8 1000"},
			times: map[string]int{"INSERT INTO assets": 2}},
		{name: "the requires-python of the METADATA wins", f: form{file: whl, content: good, fields: fields("name", "demo", "version", "1.0", "requires_python", ">=3.1")}, code: 201,
			has: []string{`"requires_python":">=3.8"`}, not: []string{`">=3.1"`}},
		{name: "a requires-python of 256 bytes in the METADATA", f: form{file: whl, content: wheel("demo", "1.0", "Requires-Python: "+strings.Repeat("p", 256)+"\n", nil)}, code: 201, has: []string{strings.Repeat("p", 256)}},
		{name: "a requires-python of 257 bytes in the METADATA", f: form{file: whl, content: wheel("demo", "1.0", "Requires-Python: "+strings.Repeat("p", 257)+"\n", nil)}, code: 201, not: []string{strings.Repeat("p", 257)}},
		{name: "a wheel of another project", f: form{file: whl, content: wheel("other", "1.0", "", nil)}, code: 400, body: []string{"the METADATA of the wheel names"}, times: released},
		{name: "a wheel of another version", f: form{file: whl, content: wheel("demo", "2.0", "", nil)}, code: 400, body: []string{"the METADATA of the wheel names"}},
		{name: "a wheel that is not a zip", f: form{file: whl, content: []byte("no")}, code: 400, body: []string{"the wheel is not a zip"}},
		{name: "a wheel with a name that is not allowed", f: form{file: whl, content: wheel("demo", "1.0", "", map[string]string{"../evil": "x"})}, code: 400, body: []string{"is not allowed in a wheel"}},
		{name: "a wheel with two METADATA", f: form{file: whl, content: wheel("demo", "1.0", "", map[string]string{"other.dist-info/METADATA": "x"})}, code: 400, body: []string{"more than one METADATA"}},
		{name: "a wheel that cannot be read from the store", f: form{file: whl, content: good}, c: ucase{nostat: true}, code: 400, body: []string{"the wheel is not a zip"}},
		{name: "a file name that is not one", f: form{file: "bad.txt"}, code: 400, body: []string{"the file name is not that of a wheel"}, not: []string{"put "}},
		{name: "no file", f: form{noFile: true}, code: 400, body: []string{`no file: the part "content" is the file`}},
		{name: "two files", f: form{second: true}, code: 400, body: []string{"one file to an upload"}, times: released},
		{name: "a form that is cut", f: form{cut: true}, code: 400, body: []string{"the form could not be read"}},
		{name: "not a form", ctype: "text/plain", code: 400, body: []string{"an upload is a form: multipart/form-data"}, not: []string{"authorize"}},
		{name: "a form with no boundary", ctype: "multipart/form-data", code: 400, body: []string{"an upload is a form"}},
		{name: "nobody", c: ucase{anon: true}, code: 403, has: []string{"authorize write legacy/"}, not: []string{"put "}},
		{name: "an account that may not write the file", c: ucase{deny: true}, code: 403, has: []string{"authorize write files/demo/demo-1.0.tar.gz"}, not: []string{"put "}},
		{name: "128 fields", f: form{fields: append(nv, manyFields(126)...)}, code: 201},
		{name: "too many fields", f: form{fields: append(nv, manyFields(127)...)}, code: 400, body: []string{"too many fields"}, times: released},
		{name: "a field of the largest length", f: form{fields: append(nv, [2]string{"big", strings.Repeat("x", maxField)})}, code: 201},
		{name: "a field that is too long", f: form{fields: append(nv, [2]string{"big", strings.Repeat("x", maxField+1)})}, code: 400, body: []string{"a field is too long"}, times: released},
		{name: "the same bytes again", c: ucase{have: map[string]string{"files/demo/demo-1.0.tar.gz": blob.SumHex([]byte("sdist"))}}, code: 200,
			body: []string{"the file is there with these bytes"}, times: released, not: []string{"INSERT INTO assets"}},
		{name: "other bytes under the file name", c: ucase{have: map[string]string{"files/demo/demo-1.0.tar.gz": "other"}}, code: 409,
			body: []string{"this file name is taken by other bytes"}, times: released},
		{name: "a lookup that fails", c: ucase{qfail: "files/demo/demo-1.0.tar.gz"}, code: 503, times: released},
		{name: "a store that fails", c: ucase{putFail: 1}, code: 503, not: []string{"INSERT INTO assets"}},
		{name: "a store that fails on the METADATA", f: form{file: whl, content: good}, c: ucase{putFail: 2}, code: 503, times: map[string]int{"DELETE FROM uploads WHERE id": 2}},
		{name: "a database that is down at the METADATA", f: form{file: whl, content: good}, c: ucase{failAt: 11, failHow: "unavail"}, code: 503, times: map[string]int{"INSERT INTO assets": 1}},
		{name: "a refusal at the METADATA is not an error", f: form{file: whl, content: good}, c: ucase{failAt: 11, failHow: "quota_bytes"}, code: 201, times: map[string]int{"INSERT INTO assets": 2}},
		{name: "a file over the quota", c: ucase{failAt: 6, failHow: "quota_bytes"}, code: 413},
		{name: "a database that is down at the file", c: ucase{failAt: 6, failHow: "unavail"}, code: 503},
	} {
		t.Run(c.name, c.check)
	}
}

// manyFields are n more fields.
func manyFields(n int) [][2]string {
	var out [][2]string
	for i := 0; i < n; i++ {
		out = append(out, [2]string{fmt.Sprint("f", i), "v"})
	}
	return out
}
