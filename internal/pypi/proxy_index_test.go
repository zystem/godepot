package pypi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/raw"
	"github.com/zystem/godepot/internal/settings"
)

var indexNow = time.Unix(1_700_000_000, 0)

func hex64(c string) string { return strings.Repeat(c, 64) }

// indexOf reads the JSON of an index into the structure that cached makes.
func indexOf(t *testing.T, files ...string) *upIndex {
	t.Helper()
	var idx upIndex
	if err := json.Unmarshal([]byte(`{"files":[`+strings.Join(files, ",")+`]}`), &idx); err != nil {
		t.Fatal(err)
	}
	return &idx
}

func ifile(name, sha, extra string) string {
	s := `{"filename":"` + name + `","url":"https://x/` + name + `","hashes":{"sha256":"` + sha + `"}`
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

func indexAnswer(t *testing.T, up *settings.Upstream, idx *upIndex, c *capture, err error) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	p := &PyPI{Raw: &raw.Raw{Now: func() time.Time { return indexNow }}}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/simple/demo/", nil)
	r.Header.Set("Accept", mimeJSON)
	p.answerIndex(rec, r, format.Request{Repo: &settings.Repo{Name: "r", Upstream: up}}, "demo", idx, c, err)
	var out struct{ Files []struct{ Filename string } }
	var names []string
	if rec.Code == http.StatusOK {
		if e := json.Unmarshal(rec.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		for _, f := range out.Files {
			names = append(names, f.Filename)
		}
	}
	return rec, names
}

func TestAnswerIndexWithFiles(t *testing.T) {
	day := settings.Duration(24 * time.Hour)
	old := indexNow.Add(-72 * time.Hour).UTC().Format(time.RFC3339)
	young := indexNow.Add(-time.Hour).UTC().Format(time.RFC3339)
	a, b := hex64("a"), hex64("b")
	for _, c := range []struct {
		name  string
		up    settings.Upstream
		files []string
		want  []string // the names in the answer, in order; nil is the answer 404
	}{
		{"every file of the project", settings.Upstream{}, []string{ifile("demo-1.0.tar.gz", a, ""), ifile("demo-1.1.tar.gz", b, "")}, []string{"demo-1.0.tar.gz", "demo-1.1.tar.gz"}},
		{"a file of another project is left out", settings.Upstream{}, []string{ifile("other-1.0.tar.gz", a, ""), ifile("demo-1.0.tar.gz", a, "")}, []string{"demo-1.0.tar.gz"}},
		{"a name that is not a file name is left out", settings.Upstream{}, []string{ifile("junk", a, "")}, nil},
		{"a hash that is not 64 characters is left out", settings.Upstream{}, []string{ifile("demo-1.0.tar.gz", hex64("a")[:63], ""), ifile("demo-1.1.tar.gz", hex64("a")+"a", ""), ifile("demo-2.0.tar.gz", "", "")}, nil},
		{"a file with no hash is left out", settings.Upstream{}, []string{`{"filename":"demo-1.0.tar.gz","url":"u"}`}, nil},
		{"a name is told once, by its first file", settings.Upstream{}, []string{ifile("demo-1.0.tar.gz", a, `"size":1`), ifile("demo-1.0.tar.gz", b, `"size":2`)}, []string{"demo-1.0.tar.gz"}},
		{"a version held back by the cooldown is left out", settings.Upstream{Cooldown: &day},
			[]string{ifile("demo-1.0.tar.gz", a, `"upload-time":"`+old+`"`), ifile("demo-1.1.tar.gz", b, `"upload-time":"`+young+`"`)}, []string{"demo-1.0.tar.gz"}},
		{"a version with no time cannot be checked against the cooldown", settings.Upstream{Cooldown: &day}, []string{ifile("demo-1.0.tar.gz", a, "")}, nil},
		{"the allow list lifts the cooldown", settings.Upstream{Cooldown: &day, Allow: []string{"demo@1.1"}},
			[]string{ifile("demo-1.0.tar.gz", a, `"upload-time":"`+young+`"`), ifile("demo-1.1.tar.gz", b, `"upload-time":"`+young+`"`)}, []string{"demo-1.1.tar.gz"}},
		{"a version on the block list is left out", settings.Upstream{Block: []string{"demo@1.0"}}, []string{ifile("demo-1.0.tar.gz", a, ""), ifile("demo-1.1.tar.gz", b, "")}, []string{"demo-1.1.tar.gz"}},
		{"a digest on the block list is left out", settings.Upstream{Block: []string{"sha256:" + a}}, []string{ifile("demo-1.0.tar.gz", a, ""), ifile("demo-1.1.tar.gz", b, "")}, []string{"demo-1.1.tar.gz"}},
		{"a hash in capitals is read as the one in lower case", settings.Upstream{Block: []string{"sha256:" + a}}, []string{ifile("demo-1.0.tar.gz", strings.ToUpper(a), "")}, nil},
		{"a blocked file does not take its name: a later file of the same name can be told", settings.Upstream{Block: []string{"sha256:" + a}},
			[]string{ifile("demo-1.0.tar.gz", a, ""), ifile("demo-1.0.tar.gz", b, "")}, []string{"demo-1.0.tar.gz"}},
		{"no file", settings.Upstream{}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := c.up
			rec, names := indexAnswer(t, &up, indexOf(t, c.files...), &capture{h: http.Header{}, code: 200}, nil)
			if c.want == nil {
				if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no such project") {
					t.Fatalf("%d %s", rec.Code, rec.Body)
				}
				return
			}
			if rec.Code != http.StatusOK || !reflect.DeepEqual(names, c.want) {
				t.Fatalf("%d %v, want %v", rec.Code, names, c.want)
			}
		})
	}
}

func TestAnswerIndexSecondFileOfTheSameNameIsTold(t *testing.T) {
	// the sizes tell which of two files of one name is in the answer
	idx := indexOf(t, ifile("demo-1.0.tar.gz", hex64("a"), `"size":1`), ifile("demo-1.0.tar.gz", hex64("b"), `"size":2`))
	rec, _ := indexAnswer(t, &settings.Upstream{}, idx, &capture{h: http.Header{}, code: 200}, nil)
	if !strings.Contains(rec.Body.String(), `"size":1`) || strings.Contains(rec.Body.String(), `"size":2`) {
		t.Fatal(rec.Body)
	}
}

func TestAnswerIndexHashInCapitalsIsToldInLowerCase(t *testing.T) {
	idx := indexOf(t, ifile("demo-1.0.tar.gz", strings.ToUpper(hex64("a")), ""))
	rec, names := indexAnswer(t, &settings.Upstream{}, idx, &capture{h: http.Header{}, code: 200}, nil)
	if len(names) != 1 || !strings.Contains(rec.Body.String(), hex64("a")) || strings.Contains(rec.Body.String(), hex64("A")) {
		t.Fatal(rec.Body)
	}
}

func TestAnswerIndexNotThere(t *testing.T) {
	full := func(code int, body string, retry string, isFull bool) *capture {
		c := &capture{h: http.Header{}, code: code, full: isFull}
		c.buf.WriteString(body)
		if retry != "" {
			c.h.Set("Retry-After", retry)
		}
		return c
	}
	for _, c := range []struct {
		name  string
		idx   *upIndex
		cap   *capture
		err   error
		code  int
		retry string
		body  string
	}{
		{"an error of cached is a bad gateway", nil, nil, errors.New("not the JSON"), 502, "", "not the JSON"},
		{"the status of the answer is kept, with its Retry-After and its words", nil, full(503, " paused \n", "7", false), nil, 503, "7", "the index of this project is not available: paused"},
		{"a 404 is a 404", nil, full(404, "no such file", "", false), nil, 404, "", "not available: no such file"},
		{"no status is a bad gateway", nil, full(0, "", "", false), nil, 502, "", "not available: "},
		{"an answer that was too big is a bad gateway whatever its status", nil, full(404, "x", "", true), nil, 502, "", "not available: x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, _ := indexAnswer(t, &settings.Upstream{}, c.idx, c.cap, c.err)
			if rec.Code != c.code || rec.Header().Get("Retry-After") != c.retry || !strings.Contains(rec.Body.String(), c.body) {
				t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body)
			}
		})
	}
}

func TestAnswerIndexStaleCopy(t *testing.T) {
	idx := indexOf(t, ifile("demo-1.0.tar.gz", hex64("a"), ""))
	for _, w := range []string{`110 godepot "Response is stale"`, ""} {
		c := &capture{h: http.Header{}, code: 200}
		if w != "" {
			c.h.Set("Warning", w)
		}
		rec, names := indexAnswer(t, &settings.Upstream{}, idx, c, nil)
		if rec.Code != 200 || len(names) != 1 || rec.Header().Get("Warning") != w {
			t.Fatalf("%q: %d %v %v", w, rec.Code, names, rec.Header())
		}
	}
}

func TestIndexEntry(t *testing.T) {
	sum := hex64("c")
	for _, c := range []struct {
		name  string
		extra string
		want  entry
	}{
		{"nothing more", "", entry{}},
		{"yanked false", `"yanked":false`, entry{}},
		{"yanked with spaces false", `"yanked":" false "`, entry{Yanked: true, YankedReason: " false "}},
		{"yanked true", `"yanked":true`, entry{Yanked: true}},
		{"yanked with a reason", `"yanked":"broken"`, entry{Yanked: true, YankedReason: "broken"}},
		{"yanked null", `"yanked":null`, entry{Yanked: true}},
		{"a metadata file that is told by true", `"core-metadata":true`, entry{Metadata: true}},
		{"false is no metadata file", `"core-metadata":false,"dist-info-metadata":false`, entry{}},
		{"the hash of the metadata, in lower case", `"core-metadata":{"sha256":"` + strings.ToUpper(sum) + `"}`, entry{Metadata: true, MetadataSHA256: sum}},
		{"the old name of the field is read", `"dist-info-metadata":{"sha256":"` + sum + `"}`, entry{Metadata: true, MetadataSHA256: sum}},
		{"the first field that names a file wins", `"core-metadata":{"sha256":"` + sum + `"},"dist-info-metadata":{"sha256":"` + hex64("d") + `"}`, entry{Metadata: true, MetadataSHA256: sum}},
		{"the second is read when the first says false", `"core-metadata":false,"dist-info-metadata":{"sha256":"` + sum + `"}`, entry{Metadata: true, MetadataSHA256: sum}},
		{"a field that is not a table has no hash", `"core-metadata":[1]`, entry{Metadata: true}},
		{"a table with no hash", `"core-metadata":{"md5":"x"}`, entry{Metadata: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var f upFile
			j := `{"filename":"demo-1.0.tar.gz","requires-python":">=3.8","size":9,"upload-time":"t"` + map[bool]string{true: "," + c.extra, false: ""}[c.extra != ""] + `}`
			if err := json.Unmarshal([]byte(j), &f); err != nil {
				t.Fatal(err)
			}
			want := c.want
			want.Filename, want.SHA256, want.RequiresPython, want.Size, want.UploadTime = "demo-1.0.tar.gz", "sha", ">=3.8", 9, "t"
			if got := indexEntry(f, "sha"); got != want {
				t.Fatalf("%+v\nwant %+v", got, want)
			}
		})
	}
}

func TestPresent(t *testing.T) {
	for in, want := range map[string]bool{"": false, " ": false, "false": false, " false\n": false, "true": true, "null": true, `"false"`: true, "0": true} {
		if got := present(json.RawMessage(in)); got != want {
			t.Errorf("%q is %v", in, got)
		}
	}
}
