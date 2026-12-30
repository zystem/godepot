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
	b := &browseRun{t: t, r: r}
	b.writer = r.token("ci-build", time.Hour, auth.Grant{Repositories: []string{"files"}, Paths: []string{"releases/**"}, Actions: []string{auth.Read, auth.Write}})
	for _, f := range []string{"releases/a.txt", "releases/b.txt", "releases/sub/c.txt", "latest/x.txt"} {
		if code, _, body := r.do("PUT", "/repository/files/"+f, r.admin, strings.NewReader("hello "+f)); code != 201 {
			t.Fatalf("put %s: %d %s", f, code, body)
		}
	}
	b.reader = r.token("reader", time.Hour, auth.Grant{Repositories: []string{"*"}, Actions: []string{auth.Read}})
	b.repositories()
	b.files()
	b.pages()
	b.aLimitedToken()
	b.refusals()
}

// browseRun is what the steps of TestBrowseShowsWhatTheTokenMayRead share: the rig and the two tokens.
type browseRun struct {
	t              *testing.T
	r              *rig
	reader, writer string
}

// repositories: an admin sees all three; the reader the two it has rights on, not "small"; one that is not there and one that may not be seen answer alike.
func (b *browseRun) repositories() {
	t, r := b.t, b.r
	if got := names(r.browse("/api/v1/browse", r.admin, 200)); got != "files,small,public" {
		t.Errorf("admin: %s", got)
	}
	if got := names(r.browse("/api/v1/browse", b.reader, 200)); got != "files,public" {
		t.Errorf("reader: %s", got)
	}
	for _, name := range []string{"nope", "small"} {
		code, _, body := r.do("GET", "/api/v1/browse/"+name, b.reader, nil)
		if code != 404 || !strings.Contains(string(body), "no such repository") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

// files, in the order of their paths, with their size, digest and who made them.
func (b *browseRun) files() {
	t, r := b.t, b.r
	all := r.browse("/api/v1/browse/files", b.reader, 200)
	if got := paths(all); got != "latest/x.txt,releases/a.txt,releases/b.txt,releases/sub/c.txt" {
		t.Errorf("files: %s", got)
	}
	if f := all.Files[1]; f.Size != int64(len("hello releases/a.txt")) || len(f.Digest) < 32 || f.CreatedBy != "root" || f.Component != "releases/a.txt" {
		t.Errorf("a file: %+v", f)
	}
	if all.Next != "" {
		t.Errorf("next with everything shown: %q", all.Next)
	}
	if got := paths(r.browse("/api/v1/browse/files?prefix=releases/", b.reader, 200)); got != "releases/a.txt,releases/b.txt,releases/sub/c.txt" {
		t.Errorf("prefix: %s", got)
	}
	if got := paths(r.browse("/api/v1/browse/files?prefix=releases/sub", b.reader, 200)); got != "releases/sub/c.txt" {
		t.Errorf("prefix sub: %s", got)
	}
}

// pages: the next page starts after the last path looked at.
func (b *browseRun) pages() {
	t, r := b.t, b.r
	p1 := r.browse("/api/v1/browse/files?limit=3", b.reader, 200)
	if paths(p1) != "latest/x.txt,releases/a.txt,releases/b.txt" || p1.Next != "releases/b.txt" {
		t.Errorf("page 1: %s next %q", paths(p1), p1.Next)
	}
	p2 := r.browse("/api/v1/browse/files?limit=3&after="+p1.Next, b.reader, 200)
	if paths(p2) != "releases/sub/c.txt" || p2.Next != "" {
		t.Errorf("page 2: %s next %q", paths(p2), p2.Next)
	}
}

// aLimitedToken sees those paths, whatever is asked, and its page counts what was looked at.
func (b *browseRun) aLimitedToken() {
	t, r := b.t, b.r
	if got := paths(r.browse("/api/v1/browse/files", b.writer, 200)); got != "releases/a.txt,releases/b.txt,releases/sub/c.txt" {
		t.Errorf("limited token: %s", got)
	}
	lim := r.browse("/api/v1/browse/files?limit=1", b.writer, 200)
	if len(lim.Files) != 0 || lim.Next != "latest/x.txt" {
		t.Errorf("limited page: %+v", lim)
	}
	if got := names(r.browse("/api/v1/browse", b.writer, 200)); got != "public" { // no right at the root of "files": not listed (only "public", which anyone may read), though its files can be looked at
		t.Errorf("limited token lists: %q", got)
	}
}

// refusals and bad questions.
func (b *browseRun) refusals() {
	t, r := b.t, b.r
	r.browse("/api/v1/browse", "", 401)
	r.browse("/api/v1/browse/files?limit=0", b.reader, 400)
	r.browse("/api/v1/browse/files?limit=1001", b.reader, 400)
	r.browse("/api/v1/browse/files?limit=x", b.reader, 400)
	r.browse("/api/v1/browse/files/extra", b.reader, 404)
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
