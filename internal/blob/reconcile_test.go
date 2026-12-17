package blob

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
)

// listedStore lists fixed entries and records what is deleted.
type listedStore struct {
	entries []Entry
	deleted []string
	failOn  string // a prefix whose listing fails
}

func (s *listedStore) Put(context.Context, string, io.Reader) (int64, error) { panic("put") }
func (s *listedStore) Link(context.Context, string, string, int64) (bool, error) {
	panic("link")
}
func (s *listedStore) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	panic("get")
}
func (s *listedStore) Delete(_ context.Context, key string) error {
	s.deleted = append(s.deleted, key)
	return nil
}
func (s *listedStore) List(_ context.Context, prefix string, f func(Entry) error) error {
	if s.failOn != "" && prefix == s.failOn {
		return errors.New("the store is down")
	}
	for _, e := range s.entries {
		if strings.HasPrefix(e.Key, prefix) {
			if err := f(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// knownDB answers the queries of Reconcile from sets.
type knownDB struct {
	blobs   [][4]any // key, size, state, digest
	graves  map[string]bool
	uploads map[string]bool
	exec    []string
}

func (d *knownDB) Query(_ context.Context, q meta.Stmt) (meta.Rows, error) {
	one := meta.Rows{{int64(1)}}
	switch {
	case strings.HasPrefix(q.SQL, "SELECT key, size, state, digest FROM blobs"):
		var rows meta.Rows
		for _, b := range d.blobs {
			if dg := b[3].(string); dg >= q.Args[0].(string) && dg < q.Args[1].(string) {
				rows = append(rows, b[:])
			}
		}
		return rows, nil
	case strings.HasPrefix(q.SQL, "SELECT 1 FROM uploads WHERE key"):
		if d.uploads[q.Args[0].(string)] {
			return one, nil
		}
		return nil, nil
	case strings.HasPrefix(q.SQL, "SELECT 1 FROM graves"):
		if k := q.Args[0].(string); d.graves[k] || d.uploads[k] {
			return one, nil
		}
		return nil, nil
	}
	return nil, errors.New("query " + q.SQL)
}

func (d *knownDB) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	for _, s := range stmts {
		d.exec = append(d.exec, s.SQL[:min(len(s.SQL), 20)])
	}
	return make([]int64, len(stmts)), nil
}

func key(d string) string { return "blobs/sha256/" + d[:2] + "/" + d }

func TestReconcile(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	old := now.Add(-48 * time.Hour)
	ok, short, gone, lost := "ab"+strings.Repeat("1", 62), "ab"+strings.Repeat("2", 62), "cd"+strings.Repeat("3", 62), "ef"+strings.Repeat("4", 62)
	stray, young, grave := "ab"+strings.Repeat("5", 62), "ab"+strings.Repeat("6", 62), "ab"+strings.Repeat("7", 62)
	big, edge := "ab"+strings.Repeat("8", 62), "ab"+strings.Repeat("9", 62)
	db := &knownDB{
		blobs:   [][4]any{{key(ok), int64(5), "live", ok}, {key(short), int64(5), "live", short}, {key(gone), int64(5), "gone", gone}, {key(lost), int64(5), "live", lost}, {key(big), int64(5), "live", big}},
		graves:  map[string]bool{key(grave): true},
		uploads: map[string]bool{"uploads/known": true},
	}
	st := &listedStore{entries: []Entry{
		{key(ok), 5, now}, {key(short), 4, now}, {key(big), 6, now}, // right size, smaller, larger
		{key(edge), 3, now.Add(-24 * time.Hour)},                                         // exactly as old as the grace time: a stray
		{key(stray), 3, old}, {key(young), 3, now.Add(-time.Hour)}, {key(grave), 3, old}, // a stray, one too young, one with a grave
		{"uploads/known", 1, old}, {"uploads/lost", 1, old}, {"uploads/new", 1, now},
	}}
	run := func(dry bool) Report {
		st.deleted, db.exec = nil, nil
		rep, err := (&Layer{DB: db, Store: st, Now: func() time.Time { return now }}).Reconcile(context.Background(), dry)
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(rep.Missing)
		return rep
	}
	rep := run(true)
	wantMissing := []string{short, lost, big}
	sort.Strings(wantMissing)
	if rep.Checked != 4 || rep.Strays != 3 || strings.Join(rep.Missing, ",") != strings.Join(wantMissing, ",") {
		t.Fatalf("%+v: four live blobs; the smaller, the larger and the one the store has not are missing; three strays (two blobs and an upload)", rep)
	}
	if len(st.deleted) != 0 || len(db.exec) != 0 {
		t.Fatalf("a dry run changes nothing: %v %v", st.deleted, db.exec)
	}
	run(false)
	sort.Strings(st.deleted)
	want := []string{key(edge), key(stray), "uploads/lost"}
	sort.Strings(want)
	if strings.Join(st.deleted, ",") != strings.Join(want, ",") {
		t.Fatalf("deleted %v, want %v", st.deleted, want)
	}
	if len(db.exec) != 6 { // a grave and its removal for each
		t.Fatalf("%v", db.exec)
	}
}

func TestReconcileSaysWhereTheStoreFails(t *testing.T) {
	for _, prefix := range []string{"blobs/sha256/00/", "uploads/"} {
		st := &listedStore{failOn: prefix}
		_, err := (&Layer{DB: &knownDB{}, Store: st}).Reconcile(context.Background(), true)
		if err == nil || !strings.Contains(err.Error(), "listing the store") {
			t.Errorf("%s: %v", prefix, err)
		}
	}
}
