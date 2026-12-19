package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
)

// ingestWorld answers the calls of Ingest and keeps them in order.
type ingestWorld struct {
	log    []string
	state  string // the state of the row of the blob: "incoming", "live", "" for no row
	linked bool
	refuse string // the reason with which the claim is refused
}

type ingestDB struct{ w *ingestWorld }

func (d ingestDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.w.log = append(d.w.log, "query")
	if d.w.state == "" {
		return nil, nil
	}
	return meta.Rows{{"blobs/key", d.w.state}}, nil
}

func (d ingestDB) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.w.log = append(d.w.log, "exec:"+strings.Fields(stmts[len(stmts)-1].SQL)[0]+" "+fmt.Sprint(len(stmts)))
	if len(stmts) == 5 && d.w.refuse != "" { // the claim
		return nil, &meta.Refused{Why: d.w.refuse}
	}
	return make([]int64, len(stmts)), nil
}

type ingestStore struct{ w *ingestWorld }

func (s ingestStore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	s.w.log = append(s.w.log, "put")
	return io.Copy(io.Discard, r)
}
func (s ingestStore) Link(context.Context, string, string, int64) (bool, error) {
	s.w.log = append(s.w.log, "link")
	return s.w.linked, nil
}
func (s ingestStore) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	panic("get")
}
func (s ingestStore) Delete(context.Context, string) error {
	s.w.log = append(s.w.log, "delete")
	return nil
}
func (s ingestStore) List(context.Context, string, func(Entry) error) error { panic("list") }

func ingest(w *ingestWorld, body, want string) (*Upload, error) {
	l := &Layer{DB: ingestDB{w}, Store: ingestStore{w}, Now: func() time.Time { return time.Unix(50, 0) }}
	return l.Ingest(context.Background(), strings.NewReader(body), want)
}

const helloSum = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"

func TestIngest(t *testing.T) {
	for _, c := range []struct {
		name  string
		world ingestWorld
		want  string
		err   error
		text  string // a part of the error, when it is not one of the known
		log   string
	}{
		{"a new blob is linked and goes live", ingestWorld{state: "incoming", linked: true}, "", nil, "", "exec:INSERT 1 put exec:UPDATE 5 query link exec:UPDATE 1 exec:INSERT 1 delete exec:DELETE 1"},
		{"a blob that is live is not linked again", ingestWorld{state: "live"}, helloSum, nil, "", "exec:INSERT 1 put exec:UPDATE 5 query exec:INSERT 1 delete exec:DELETE 1"},
		{"other bytes than the sum", ingestWorld{state: "live"}, strings.Repeat("0", 64), ErrDigest, "", "exec:INSERT 1 put exec:INSERT 4 delete exec:DELETE 1"},
		{"a blob in another state is not linked", ingestWorld{state: "gone"}, "", nil, "", "exec:INSERT 1 put exec:UPDATE 5 query exec:INSERT 1 delete exec:DELETE 1"},
		{"a sum that is not a SHA-256", ingestWorld{}, "nope", ErrDigest, "", ""},
		{"the sweep took the upload", ingestWorld{refuse: whyUploadGone}, "", ErrExpired, "", "exec:INSERT 1 put exec:UPDATE 5 delete"},
		{"the size of the blob differs", ingestWorld{refuse: whySizeDiffers}, "", nil, "has another size", ""},
		{"no row for the blob", ingestWorld{}, "", nil, "is not in the database", ""},
		{"the bytes cannot be linked", ingestWorld{state: "incoming"}, "", ErrNotLinked, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := c.world
			up, err := ingest(&w, "hello", c.want)
			switch {
			case c.err == nil && c.text == "":
				if err != nil || up == nil || up.Digest != helloSum || up.Size != 5 || !up.gone {
					t.Fatalf("%+v %v", up, err)
				}
			case c.err != nil:
				if !errors.Is(err, c.err) {
					t.Fatalf("%v, want %v", err, c.err)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), c.text) {
					t.Fatalf("%v, want one with %q", err, c.text)
				}
			}
			if c.log != "" && strings.Join(w.log, " ") != c.log {
				t.Fatalf("calls %q, want %q", strings.Join(w.log, " "), c.log)
			}
		})
	}
}
