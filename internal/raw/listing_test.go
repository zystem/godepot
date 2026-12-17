package raw

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/meta"
)

func TestListQuery(t *testing.T) {
	for _, c := range []struct {
		name, qs string
		limit    int
		why      string
		tail     string // the end of the query
		args     []any
	}{
		{"default", "", 1000, "", "ORDER BY a.path LIMIT ?", []any{"r", 4, "dir/", "", 1001}},
		{"limit and after", "limit=5&after=dir/f1", 5, "", "ORDER BY a.path LIMIT ?", []any{"r", 4, "dir/", "dir/f1", 6}},
		{"property", "property=k:v", 1000, "", "json_extract(c.props, ?) = ? ORDER BY a.path LIMIT ?", []any{"r", 4, "dir/", "", `$."k"`, "v", 1001}},
		{"a value with a colon", "property=k:a:b", 1000, "", "ORDER BY a.path LIMIT ?", []any{"r", 4, "dir/", "", `$."k"`, "a:b", 1001}},
		{"the largest limit", "limit=10000", 10000, "", "LIMIT ?", []any{"r", 4, "dir/", "", 10001}},
		{"limit 0", "limit=0", 0, "limit is a number from 1 to 10000", "", nil},
		{"limit too large", "limit=10001", 0, "limit is a number from 1 to 10000", "", nil},
		{"limit not a number", "limit=x", 0, "limit is a number from 1 to 10000", "", nil},
		{"property with no colon", "property=k", 0, "property is name:value", "", nil},
		{"property with a bad name", "property=K:v", 0, "property is name:value", "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			qs, err := url.ParseQuery(c.qs)
			if err != nil {
				t.Fatal(err)
			}
			sql, args, limit, why := listQuery(qs, "r", "dir/")
			if why != c.why || limit != c.limit {
				t.Fatalf("limit %d, why %q; want %d, %q", limit, why, c.limit, c.why)
			}
			if c.why == "" && (!strings.HasSuffix(sql, c.tail) || !reflect.DeepEqual(args, c.args)) {
				t.Fatalf("%s\n%v\nwant the end %q and %v", sql, args, c.tail, c.args)
			}
		})
	}
}

func TestListed(t *testing.T) {
	row := func(path, props string) []any { return []any{path, int64(3), "sha", "text/plain", int64(7), props} }
	rows := meta.Rows{row("a", `{"k":"v"}`), row("b", `{}`), row("c", `bad`)}
	got := listed(rows, 2) // a third row means there is a next page
	if len(got.Items) != 2 || got.Next != "b" || got.Items[0].Properties["k"] != "v" || got.Items[1].Properties != nil {
		t.Fatalf("%+v", got)
	}
	got = listed(rows, 3)
	if len(got.Items) != 3 || got.Next != "" || got.Items[2].Properties != nil {
		t.Fatalf("%+v", got)
	}
	if got := listed(nil, 5); got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("an empty listing has an empty list, not null: %+v", got)
	}
}

func TestFileHeaders(t *testing.T) {
	hd := http.Header{}
	setFileHeaders(hd, &asset{digest: "abc", props: map[string]string{"k": "v"}}, `"abc"`)
	for k, want := range map[string]string{
		"Etag": `"abc"`, "X-Checksum-Sha256": "abc", "Accept-Ranges": "bytes", "Content-Type": "application/octet-stream",
		"X-Content-Type-Options": "nosniff", "Content-Security-Policy": "sandbox", propHeader + "k": "v",
	} {
		if got := hd.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	hd = http.Header{}
	setFileHeaders(hd, &asset{digest: "abc", contentType: "text/plain"}, `"abc"`)
	if hd.Get("Content-Type") != "text/plain" {
		t.Errorf("the type of the file is kept: %q", hd.Get("Content-Type"))
	}
}
