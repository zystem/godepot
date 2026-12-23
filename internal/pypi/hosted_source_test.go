package pypi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/raw"
	"github.com/zystem/godepot/internal/settings"
)

func TestPyPIHostedRoute(t *testing.T) {
	type key struct{ kind, method string }
	allowed := map[key]hostedCall{
		{kRoot, "GET"}: callRoot, {kRoot, "HEAD"}: callRoot,
		{kIndex, "GET"}: callIndex, {kIndex, "HEAD"}: callIndex,
		{kFile, "GET"}: callServe, {kFile, "HEAD"}: callServe, {kFile, "DELETE"}: callRemove,
		{kLegacy, "POST"}: callUpload,
		{kYank, "POST"}:   callYank, {kYank, "DELETE"}: callYank,
	}
	kinds := []string{kRoot, kIndex, kFile, kLegacy, kYank, kCached, "other", ""}
	methods := []string{"GET", "HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS", "get", ""}
	for _, k := range kinds {
		for _, m := range methods {
			want := callRefuse
			if c, ok := allowed[key{k, m}]; ok {
				want = c
			}
			if got := hostedRoute(k, m); got != want {
				t.Errorf("%q %q: %v, want %v", k, m, got, want)
			}
		}
	}
}

// hosted gives each call to the handler that asks for the right of its own, and answers 405 with the methods that are taken for the rest.
func TestPyPIHostedDispatch(t *testing.T) {
	cases := []struct {
		kind, method, action string
	}{
		{kRoot, "GET", auth.Read},
		{kFile, "DELETE", auth.Delete},
		{kYank, "POST", auth.Write},
		{kYank, "DELETE", auth.Write},
	}
	for _, c := range cases {
		t.Run(c.kind+" "+c.method, func(t *testing.T) {
			var action string
			q := format.Request{Repo: &settings.Repo{Name: "r"}, Path: "p", Principal: &auth.Principal{Account: "a", Token: "t"}, Authorize: func(w http.ResponseWriter, a, p string) bool {
				action = a
				w.WriteHeader(http.StatusForbidden)
				return false
			}}
			rec := httptest.NewRecorder()
			(&PyPI{}).hosted(rec, httptest.NewRequest(c.method, "/", nil), q, target{kind: c.kind, project: "demo", filename: "demo-1.0.tar.gz"})
			if action != c.action || rec.Code != http.StatusForbidden {
				t.Fatalf("%q %d", action, rec.Code)
			}
		})
	}
	// an index of a name that is not in its normal form is sent to the normal one, by hostedIndex and not by the list of projects
	rec := httptest.NewRecorder()
	(&PyPI{}).hosted(rec, httptest.NewRequest("GET", "/", nil), format.Request{Address: "r", Authorize: func(http.ResponseWriter, string, string) bool { return true }}, target{kind: kIndex, project: "Demo_X"})
	if rec.Code != http.StatusMovedPermanently || !strings.HasSuffix(rec.Header().Get("Location"), "/simple/demo-x/") {
		t.Errorf("an index: %d %v", rec.Code, rec.Header())
	}
	// an upload reaches the handler of uploads: it reads the form first, and a request with none is a bad one, not a refused method
	rec = httptest.NewRecorder()
	(&PyPI{}).hosted(rec, httptest.NewRequest("POST", "/", nil), format.Request{Repo: &settings.Repo{Name: "r"}, Principal: &auth.Principal{Account: "a"}, Authorize: func(http.ResponseWriter, string, string) bool { return true }}, target{kind: kLegacy})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("an upload: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ kind, method string }{{kRoot, "POST"}, {kFile, "PUT"}, {kCached, "GET"}, {kLegacy, "GET"}, {kYank, "GET"}} {
		rec := httptest.NewRecorder()
		(&PyPI{}).hosted(rec, httptest.NewRequest(c.method, "/", nil), format.Request{}, target{kind: c.kind})
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD, POST, DELETE" || !strings.Contains(rec.Body.String(), "method not allowed here") {
			t.Errorf("%s %s: %d %v %s", c.kind, c.method, rec.Code, rec.Header(), rec.Body)
		}
	}
}

func TestMetadataSum(t *testing.T) {
	good := func(c string) json.RawMessage { return json.RawMessage(`{"sha256":"` + strings.Repeat(c, 64) + `"}`) }
	cases := []struct {
		name       string
		core, dist json.RawMessage
		want       string
	}{
		{"neither", nil, nil, ""},
		{"a flag only", json.RawMessage(`true`), json.RawMessage(`true`), ""},
		{"core-metadata", good("a"), nil, strings.Repeat("a", 64)},
		{"dist-info-metadata", nil, good("b"), strings.Repeat("b", 64)},
		{"both: the last one that is good", good("a"), good("b"), strings.Repeat("b", 64)},
		{"both, the last is not good: the first stays", good("a"), json.RawMessage(`{"sha256":"short"}`), strings.Repeat("a", 64)},
		{"capitals are made small", good("C"), nil, strings.Repeat("c", 64)},
		{"a hash that is not 64 characters", json.RawMessage(`{"sha256":"` + strings.Repeat("a", 63) + `"}`), nil, ""},
		{"not an object", json.RawMessage(`"str"`), json.RawMessage(`[1]`), ""},
	}
	for _, c := range cases {
		if got := metadataSum(upFile{CoreMetadata: c.core, DistInfoMetadata: c.dist}); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestListedSource(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	f := func(url string) upFile {
		return upFile{Filename: "demo-1.0.tar.gz", URL: url, Hashes: map[string]string{"sha256": strings.ToUpper(sum)}, CoreMetadata: json.RawMessage(`{"sha256":"` + strings.Repeat("CD", 32) + `"}`)}
	}
	cases := []struct {
		name string
		f    upFile
		meta bool
		want raw.Source
	}{
		{"a file at another host", f("https://files.example/demo-1.0.tar.gz"), false, raw.Source{URL: "https://files.example/demo-1.0.tar.gz", SHA256: sum}},
		{"a file on the upstream itself", f("/packages/demo-1.0.tar.gz"), false, raw.Source{Path: "packages/demo-1.0.tar.gz", SHA256: sum}},
		{"its metadata at another host", f("https://files.example/demo-1.0.tar.gz"), true, raw.Source{URL: "https://files.example/demo-1.0.tar.gz.metadata", SHA256: strings.Repeat("cd", 32)}},
		{"its metadata on the upstream itself", f("/packages/demo-1.0.tar.gz"), true, raw.Source{Path: "packages/demo-1.0.tar.gz.metadata", SHA256: strings.Repeat("cd", 32)}},
		{"metadata that names no hash has none: the file's own is not used", upFile{URL: "https://x/f", Hashes: map[string]string{"sha256": sum}}, true, raw.Source{URL: "https://x/f.metadata"}},
		{"no hash", upFile{URL: "https://x/f"}, false, raw.Source{URL: "https://x/f"}},
	}
	for _, c := range cases {
		got := listedSource(c.f, c.meta)
		if got.URL != c.want.URL || got.Path != c.want.Path || got.SHA256 != c.want.SHA256 || len(got.Header) != 0 {
			t.Errorf("%s: %+v, want %+v", c.name, *got, c.want)
		}
	}
}

func TestPickSource(t *testing.T) {
	idx := &upIndex{Files: []upFile{
		{Filename: "demo-1.0.tar.gz", URL: "https://x/first"},
		{Filename: "demo-1.0.tar.gz", URL: "https://x/second"},
		{Filename: "demo-1.0-py3-none-any.whl", URL: "/p/w", CoreMetadata: json.RawMessage(`{"sha256":"` + strings.Repeat("a", 64) + `"}`)},
	}}
	if s, err := pickSource(idx, nil, "demo-1.0.tar.gz"); err != nil || s.URL != "https://x/first" {
		t.Fatalf("the first file of a name: %+v %v", s, err)
	}
	if s, err := pickSource(idx, nil, "demo-1.0-py3-none-any.whl.metadata"); err != nil || s.Path != "p/w.metadata" || s.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("the metadata of a file: %+v %v", s, err)
	}
	if _, err := pickSource(idx, nil, "demo-2.0.tar.gz"); !errors.Is(err, raw.ErrNoSource) {
		t.Fatalf("a file that the index does not have: %v", err)
	}
	if _, err := pickSource(&upIndex{}, nil, "demo-1.0.tar.gz"); !errors.Is(err, raw.ErrNoSource) {
		t.Fatalf("an empty index: %v", err)
	}
	// with no index, what cached got instead tells why
	for _, c := range []struct {
		name string
		c    *capture
		gone bool
	}{
		{"the project is not there", &capture{code: http.StatusNotFound}, true},
		{"no answer was got", &capture{code: 0}, true},
		{"nothing is known", nil, false},
		{"the upstream failed", &capture{code: http.StatusBadGateway}, false},
		{"the answer was not the index", &capture{code: http.StatusOK}, false},
	} {
		_, err := pickSource(nil, c.c, "demo-1.0.tar.gz")
		if c.gone != errors.Is(err, raw.ErrNoSource) || err == nil || (!c.gone && !strings.Contains(err.Error(), "the index of the project is not available")) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// source: the index of a project is asked of the upstream in JSON; an address that is not a file or an index has no source.
func TestPyPISourceOfAnIndexAndOfWhatIsNotAFile(t *testing.T) {
	p := &PyPI{}
	s, err := p.source(t.Context(), nil, format.Request{}, "index/demo.json")
	if err != nil || s.Path != "simple/demo/" || s.URL != "" || s.SHA256 != "" || s.Header.Get("Accept") != mimeJSON {
		t.Fatalf("%+v %v", s, err)
	}
	for _, path := range []string{"", "nothing/here", "simple/", "simple/demo/", "legacy/", "yank/demo/demo-1.0.tar.gz"} {
		if s, err := p.source(t.Context(), nil, format.Request{}, path); !errors.Is(err, raw.ErrNoSource) || s != nil {
			t.Errorf("%q: %+v %v", path, s, err)
		}
	}
}
