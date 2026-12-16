package server_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/auth"
)

type browsed struct {
	Repositories []struct{ Name, Format, Kind string } `json:"repositories"`
	Files        []struct {
		Path, Digest, Component string
		CreatedBy               string `json:"created_by"`
		Size                    int64
	} `json:"files"`
	Next string `json:"next"`
}

func (r *rig) browse(path, token string, want int) browsed {
	r.t.Helper()
	code, _, body := r.do("GET", path, token, nil)
	if code != want {
		r.t.Fatalf("GET %s: %d %s, want %d", path, code, body, want)
	}
	var b browsed
	if want == 200 {
		if err := json.Unmarshal(body, &b); err != nil {
			r.t.Fatalf("%s: %v: %s", path, err, body)
		}
	}
	return b
}

func TestBrowseShowsWhatTheTokenMayRead(t *testing.T) {
	r := newRig(t)
	writer := r.token("ci-build", time.Hour, auth.Grant{Repositories: []string{"files"}, Paths: []string{"releases/**"}, Actions: []string{auth.Read, auth.Write}})
	for _, f := range []string{"releases/a.txt", "releases/b.txt", "releases/sub/c.txt", "latest/x.txt"} {
		if code, _, body := r.do("PUT", "/repository/files/"+f, r.admin, strings.NewReader("hello "+f)); code != 201 {
			t.Fatalf("put %s: %d %s", f, code, body)
		}
	}
	reader := r.token("reader", time.Hour, auth.Grant{Repositories: []string{"*"}, Actions: []string{auth.Read}})

	// the repositories: an admin sees all three; the reader the two it has rights on, not "small"
	if got := names(r.browse("/api/v1/browse", r.admin, 200)); got != "files,small,public" {
		t.Errorf("admin: %s", got)
	}
	if got := names(r.browse("/api/v1/browse", reader, 200)); got != "files,public" {
		t.Errorf("reader: %s", got)
	}
	// a repository that is not there and one that may not be seen answer alike
	for _, name := range []string{"nope", "small"} {
		code, _, body := r.do("GET", "/api/v1/browse/"+name, reader, nil)
		if code != 404 || !strings.Contains(string(body), "no such repository") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}

	// the files, in the order of their paths, with their size, digest and who made them
	all := r.browse("/api/v1/browse/files", reader, 200)
	if got := paths(all); got != "latest/x.txt,releases/a.txt,releases/b.txt,releases/sub/c.txt" {
		t.Errorf("files: %s", got)
	}
	if f := all.Files[1]; f.Size != int64(len("hello releases/a.txt")) || len(f.Digest) < 32 || f.CreatedBy != "root" || f.Component != "releases/a.txt" {
		t.Errorf("a file: %+v", f)
	}
	if all.Next != "" {
		t.Errorf("next with everything shown: %q", all.Next)
	}
	if got := paths(r.browse("/api/v1/browse/files?prefix=releases/", reader, 200)); got != "releases/a.txt,releases/b.txt,releases/sub/c.txt" {
		t.Errorf("prefix: %s", got)
	}
	if got := paths(r.browse("/api/v1/browse/files?prefix=releases/sub", reader, 200)); got != "releases/sub/c.txt" {
		t.Errorf("prefix sub: %s", got)
	}

	// pages: the next page starts after the last path looked at
	p1 := r.browse("/api/v1/browse/files?limit=3", reader, 200)
	if paths(p1) != "latest/x.txt,releases/a.txt,releases/b.txt" || p1.Next != "releases/b.txt" {
		t.Errorf("page 1: %s next %q", paths(p1), p1.Next)
	}
	p2 := r.browse("/api/v1/browse/files?limit=3&after="+p1.Next, reader, 200)
	if paths(p2) != "releases/sub/c.txt" || p2.Next != "" {
		t.Errorf("page 2: %s next %q", paths(p2), p2.Next)
	}

	// a token limited to some paths sees those, whatever is asked, and its page counts what was looked at
	if got := paths(r.browse("/api/v1/browse/files", writer, 200)); got != "releases/a.txt,releases/b.txt,releases/sub/c.txt" {
		t.Errorf("limited token: %s", got)
	}
	lim := r.browse("/api/v1/browse/files?limit=1", writer, 200)
	if len(lim.Files) != 0 || lim.Next != "latest/x.txt" {
		t.Errorf("limited page: %+v", lim)
	}
	if got := names(r.browse("/api/v1/browse", writer, 200)); got != "public" { // no right at the root of "files": not listed (only "public", which anyone may read), though its files can be looked at
		t.Errorf("limited token lists: %q", got)
	}

	// refusals and bad questions
	r.browse("/api/v1/browse", "", 401)
	r.browse("/api/v1/browse/files?limit=0", reader, 400)
	r.browse("/api/v1/browse/files?limit=1001", reader, 400)
	r.browse("/api/v1/browse/files?limit=x", reader, 400)
	r.browse("/api/v1/browse/files/extra", reader, 404)
	if code, _, _ := r.do("POST", "/api/v1/browse", r.admin, strings.NewReader("{}")); code != 405 {
		t.Errorf("POST: %d", code)
	}
}

func names(b browsed) string {
	var s []string
	for _, x := range b.Repositories {
		s = append(s, x.Name)
	}
	return strings.Join(s, ",")
}

func paths(b browsed) string {
	var s []string
	for _, x := range b.Files {
		s = append(s, x.Path)
	}
	return strings.Join(s, ",")
}
