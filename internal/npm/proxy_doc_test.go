package npm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/raw"
	"github.com/zystem/godepot/internal/settings"
)

// pmanifest is the manifest of a version in the document of an upstream.
func pmanifest(name, version string, extra map[string]any) json.RawMessage {
	m := map[string]any{"name": name, "version": version}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func pdist(tarball string) map[string]any {
	return map[string]any{"dist": map[string]any{"tarball": tarball, "shasum": "abc"}}
}

type pworld struct {
	p  *NPM
	q  format.Request
	up *settings.Upstream
}

func newPworld() *pworld {
	up := &settings.Upstream{}
	return &pworld{
		p:  &NPM{Raw: &raw.Raw{Now: func() time.Time { return time.Unix(1000, 0) }}},
		q:  format.Request{Repo: &settings.Repo{Upstream: up}, Address: "r"},
		up: up,
	}
}

func (w *pworld) answer(t *testing.T, kind string, d *upDoc, c *capture, accept string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", "http://h/repository/r/lib", nil)
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	w.p.answerDoc(rec, r, w.q, target{kind: kind, pkg: "lib"}, d, c)
	return rec
}

func pdoc() *upDoc {
	return &upDoc{
		Name:     "lib",
		DistTags: map[string]string{"latest": "2.0.0", "next": "3.0.0-rc.1"},
		Versions: map[string]json.RawMessage{
			"1.0.0":      pmanifest("lib", "1.0.0", pdist("https://up/lib-1.0.0.tgz")),
			"2.0.0":      pmanifest("lib", "2.0.0", pdist("https://up/lib-2.0.0.tgz")),
			"3.0.0-rc.1": pmanifest("lib", "3.0.0-rc.1", pdist("https://up/lib-3.0.0-rc.1.tgz")),
		},
		Time:     map[string]string{"1.0.0": "1970-01-01T00:00:00Z", "2.0.0": "1970-01-01T00:10:00Z", "3.0.0-rc.1": "1970-01-01T00:16:00Z"},
		Modified: "2026-01-01T00:00:00.000Z",
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) (versions map[string]map[string]any, tags map[string]string, doc map[string]any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	b, _ := json.Marshal(doc["versions"])
	_ = json.Unmarshal(b, &versions)
	b, _ = json.Marshal(doc["dist-tags"])
	_ = json.Unmarshal(b, &tags)
	return
}

func TestAnswerDocShowsOurTarballs(t *testing.T) {
	w := newPworld()
	rec := w.answer(t, kPackument, pdoc(), &capture{h: http.Header{}}, "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != mimeJSON {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	vs, tags, doc := decode(t, rec)
	if len(vs) != 3 || doc["name"] != "lib" || doc["modified"] != "2026-01-01T00:00:00.000Z" {
		t.Fatalf("%v", doc)
	}
	dist := vs["2.0.0"]["dist"].(map[string]any)
	if dist["tarball"] != "http://h/repository/r/lib/-/lib-2.0.0.tgz" || dist["shasum"] != "abc" {
		t.Fatalf("dist %v", dist)
	}
	if tags["latest"] != "2.0.0" || tags["next"] != "3.0.0-rc.1" {
		t.Fatalf("tags %v", tags)
	}
	if rec.Header().Get("Warning") != "" {
		t.Fatal("a warning that nobody sent")
	}
}

func TestAnswerDocKinds(t *testing.T) {
	w := newPworld()
	d := pdoc()
	d.Modified = ""
	rec := w.answer(t, kPackument, d, &capture{h: http.Header{}}, mimeAbbrev)
	if rec.Header().Get("Content-Type") != mimeAbbrev {
		t.Fatalf("the abbreviated form was asked for: %v", rec.Header())
	}
	if _, _, doc := decode(t, rec); doc["modified"] != nil {
		t.Fatal("no modified: none shown")
	}
	rec = w.answer(t, kTags, d, &capture{h: http.Header{}}, mimeAbbrev)
	var tags map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &tags); err != nil || tags["latest"] != "2.0.0" || len(tags) != 2 {
		t.Fatalf("tags %q %v", rec.Body, err)
	}
	if rec.Header().Get("Content-Type") != mimeJSON {
		t.Fatal("tags are plain JSON, whatever was asked")
	}
}

func TestAnswerDocStaleCopyWarns(t *testing.T) {
	c := &capture{h: http.Header{"Warning": {"110 - stale"}}}
	for _, kind := range []string{kPackument, kTags} {
		if rec := newPworld().answer(t, kind, pdoc(), c, ""); rec.Header().Get("Warning") != "110 - stale" {
			t.Fatalf("%s: %v", kind, rec.Header())
		}
	}
}

func TestAnswerDocHoldsBack(t *testing.T) {
	cases := []struct {
		name         string
		set          func(*settings.Upstream)
		want         []string
		latest, next string
	}{
		{"a cooldown holds back what is too new, and latest moves to the highest that is left", func(u *settings.Upstream) {
			c := settings.Duration(100 * time.Second)
			u.Cooldown = &c
		}, []string{"1.0.0", "2.0.0"}, "2.0.0", ""},
		{"a block list keeps a version out, and latest falls to the highest release", func(u *settings.Upstream) { u.Block = []string{"lib@2.0.0"} }, []string{"1.0.0", "3.0.0-rc.1"}, "1.0.0", "3.0.0-rc.1"},
		{"a cooldown that holds everything leaves nothing", func(u *settings.Upstream) {
			c := settings.Duration(10000 * time.Second)
			u.Cooldown = &c
		}, nil, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newPworld()
			c.set(w.up)
			rec := w.answer(t, kPackument, pdoc(), &capture{h: http.Header{}}, "")
			if c.want == nil {
				if rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such package") {
					t.Fatalf("%d %s", rec.Code, rec.Body)
				}
				return
			}
			vs, tags, _ := decode(t, rec)
			if len(vs) != len(c.want) {
				t.Fatalf("%v", vs)
			}
			for _, v := range c.want {
				if vs[v] == nil {
					t.Fatalf("%s is missing: %v", v, vs)
				}
			}
			if tags["latest"] != c.latest || tags["next"] != c.next {
				t.Fatalf("tags %v", tags)
			}
		})
	}
}

func TestShownSkipsWhatIsNotThisPackage(t *testing.T) {
	d := pdoc()
	d.Versions["bad"] = pmanifest("lib", "bad", nil)       // not a version
	d.Versions["4.0.0"] = pmanifest("other", "4.0.0", nil) // another package's manifest
	d.Versions["5.0.0"] = pmanifest("lib", "5.0.1", nil)   // names another version
	d.Versions["6.0.0"] = json.RawMessage(`"junk"`)        // not an object
	got := newPworld().p.shown(d, "lib", "http://h/r/", nil)
	if len(got) != 3 || got["1.0.0"] == nil {
		t.Fatalf("%v", got)
	}
}

func TestOurs(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"the address is replaced and the rest of dist is kept", `{"name":"lib","dist":{"tarball":"https://up/x","shasum":"s"},"x":1}`, `{"dist":{"shasum":"s","tarball":"A"},"name":"lib","x":1}`},
		{"a manifest with no dist gets one", `{"name":"lib"}`, `{"dist":{"tarball":"A"},"name":"lib"}`},
		{"a null dist gets one", `{"name":"lib","dist":null}`, `{"dist":{"tarball":"A"},"name":"lib"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := string(ours(json.RawMessage(c.in), "A")); got != c.want {
				t.Fatalf("%s", got)
			}
		})
	}
}

func TestShownTags(t *testing.T) {
	vs := map[string]json.RawMessage{"1.0.0": nil, "1.2.0": nil, "2.0.0-rc.1": nil}
	cases := []struct {
		name string
		in   map[string]string
		want map[string]string
	}{
		{"a tag of a version that is shown stays", map[string]string{"latest": "1.2.0", "beta": "1.0.0"}, map[string]string{"latest": "1.2.0", "beta": "1.0.0"}},
		{"a tag of a version that is not shown goes", map[string]string{"latest": "1.2.0", "beta": "9.9.9"}, map[string]string{"latest": "1.2.0"}},
		{"latest that is held back moves to the highest release, not the prerelease", map[string]string{"latest": "9.9.9"}, map[string]string{"latest": "1.2.0"}},
		{"no latest upstream: none is made", map[string]string{"beta": "1.0.0"}, map[string]string{"beta": "1.0.0"}},
		{"an empty latest is none", map[string]string{"latest": ""}, map[string]string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := shownTags(c.in, vs)
			if len(got) != len(c.want) {
				t.Fatalf("%v", got)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Fatalf("%v", got)
				}
			}
		})
	}
	if got := shownTags(map[string]string{"latest": "9.9.9"}, map[string]json.RawMessage{"2.0.0-rc.1": nil}); got["latest"] != "2.0.0-rc.1" {
		t.Fatalf("only a prerelease is left: %v", got)
	}
}

func TestDocUnavailable(t *testing.T) {
	cases := []struct {
		name  string
		c     capture
		retry string
		code  int
	}{
		{"the status of the upstream is ours", capture{code: 404}, "", 404},
		{"a Retry-After is passed on", capture{code: 429}, "30", 429},
		{"no status is a bad gateway", capture{}, "", 502},
		{"an answer that was too big is a bad gateway", capture{code: 200, full: true}, "", 502},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.c.h = http.Header{}
			if c.retry != "" {
				c.c.h.Set("Retry-After", c.retry)
			}
			c.c.buf.WriteString(" why\n")
			rec := httptest.NewRecorder()
			docUnavailable(rec, &c.c)
			if rec.Code != c.code || rec.Header().Get("Retry-After") != c.retry || !strings.Contains(rec.Body.String(), "is not available: why") {
				t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
			}
		})
	}
}

func TestProxyDocStopsWhenNotAuthorized(t *testing.T) {
	w := newPworld()
	w.q.Authorize = func(rw http.ResponseWriter, _, _ string) bool { rw.WriteHeader(403); return false }
	rec := httptest.NewRecorder()
	w.p.proxyDoc(rec, httptest.NewRequest("GET", "http://h/", nil), w.q, target{kind: kPackument, pkg: "lib"})
	if rec.Code != 403 || rec.Body.Len() != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPackumentSource(t *testing.T) {
	w := newPworld()
	s := packumentSource(w.q, "lib")
	if s.Path != "lib" || s.Header.Get("Accept") != mimeAbbrev+", "+mimeJSON+"; q=0.8" {
		t.Fatalf("%v", s)
	}
	c := settings.Duration(time.Hour)
	w.up.Cooldown = &c
	if s := packumentSource(w.q, "lib"); s.Header.Get("Accept") != mimeJSON {
		t.Fatalf("a cooldown needs the times: %v", s.Header)
	}
	w.q.Repo.Upstream = nil
	if s := packumentSource(w.q, "lib"); s.Header.Get("Accept") == mimeJSON {
		t.Fatal("no upstream: the abbreviated one")
	}
}

func TestSourceKinds(t *testing.T) {
	w := newPworld()
	ctx := context.Background()
	s, err := w.p.source(ctx, nil, w.q, "-/index/lib.json")
	if err != nil || s.Path != "lib" {
		t.Fatalf("%v %v", s, err)
	}
	for _, path := range []string{"", "lib", "-/package/lib/dist-tags", "lib/-/../x", "a/b/c/d"} {
		if _, err := w.p.source(ctx, nil, w.q, path); !errors.Is(err, raw.ErrNoSource) {
			t.Errorf("%q: %v", path, err)
		}
	}
}

func TestNamedBy(t *testing.T) {
	good := pdoc()
	good.Versions["1.0.0"] = pmanifest("lib", "1.0.0", map[string]any{"dist": map[string]any{"tarball": "https://up/a.tgz", "shasum": strings.Repeat("ab", 20)}})
	noTar := pdoc()
	noTar.Versions["1.0.0"] = pmanifest("lib", "1.0.0", nil)
	noHash := pdoc()
	liar := pdoc()
	liar.Versions["1.0.0"] = pmanifest("other", "1.0.0", map[string]any{"dist": map[string]any{"tarball": "https://up/a.tgz", "shasum": strings.Repeat("ab", 20)}})
	cases := []struct {
		name   string
		d      *upDoc
		c      *capture
		v      string
		url    string
		err    error
		anyErr bool
	}{
		{"a version the packument names", good, nil, "1.0.0", "https://up/a.tgz", nil, false},
		{"a version it does not name", good, nil, "7.0.0", "", raw.ErrNoSource, false},
		{"a manifest that names another package", liar, nil, "1.0.0", "", raw.ErrNoSource, false},
		{"a manifest with no tarball", noTar, nil, "1.0.0", "", raw.ErrNoSource, false},
		{"a tarball that names no hash is refused", noHash, nil, "1.0.0", "", nil, true},
		{"no packument, the upstream said 404", nil, &capture{code: 404}, "1.0.0", "", raw.ErrNoSource, false},
		{"no packument, no answer", nil, &capture{}, "1.0.0", "", raw.ErrNoSource, false},
		{"no packument and no answer at all", nil, nil, "1.0.0", "", nil, true},
		{"no packument, the upstream failed", nil, &capture{code: 500}, "1.0.0", "", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := namedBy(c.d, c.c, "lib", c.v)
			switch {
			case c.err != nil && !errors.Is(err, c.err):
				t.Fatalf("%v", err)
			case c.anyErr && (err == nil || errors.Is(err, raw.ErrNoSource)):
				t.Fatalf("%v", err)
			case c.err == nil && !c.anyErr && (err != nil || s.URL != c.url || s.Also == nil):
				t.Fatalf("%v %v", s, err)
			}
		})
	}
}
