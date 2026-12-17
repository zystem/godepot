package trash

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/meta"
)

// movedDB answers the queries of Move from maps and keeps the list that Move sends.
type movedDB struct {
	assets map[string][]any // by id
	byComp map[string][]string
	comps  map[string][]any
	got    []meta.Stmt
}

func (d *movedDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	switch {
	case strings.HasPrefix(s.SQL, "SELECT id, component_id, repo"):
		if r, ok := d.assets[s.Args[0].(string)]; ok && r[2] == s.Args[1] {
			return meta.Rows{r}, nil
		}
		return nil, nil
	case strings.HasPrefix(s.SQL, "SELECT id FROM assets WHERE component_id"):
		var rows meta.Rows
		for _, id := range d.byComp[s.Args[0].(string)] {
			rows = append(rows, []any{id})
		}
		return rows, nil
	case strings.HasPrefix(s.SQL, "SELECT id, repo, namespace"):
		if r, ok := d.comps[s.Args[0].(string)]; ok {
			return meta.Rows{r}, nil
		}
		return nil, nil
	}
	return nil, errors.New("query " + s.SQL)
}

func (d *movedDB) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.got = stmts
	return make([]int64, len(stmts)), nil
}

func asset(id, comp, repo string, size int64) []any {
	return []any{id, comp, repo, "p/" + id, "sha256:" + id, "text/plain", "etag", size, int64(100), int64(200)}
}

func newMoved() *movedDB {
	return &movedDB{
		assets: map[string][]any{"a1": asset("a1", "c1", "r", 10), "a2": asset("a2", "c1", "r", 20), "a3": asset("a3", "c2", "r", 5), "x": asset("x", "c3", "other", 1)},
		byComp: map[string][]string{"c1": {"a1", "a2"}, "c2": {"a3", "a4"}},
		comps:  map[string][]any{"c1": {"c1", "r", "", "n", "1.0", "{}", "by", int64(1), int64(2)}},
	}
}

func (d *movedDB) sqls() string {
	var b strings.Builder
	for _, s := range d.got {
		b.WriteString(s.SQL[:min(len(s.SQL), 30)] + "\n")
	}
	return b.String()
}

func trashOf(d *movedDB, days int) *Trash {
	return &Trash{DB: d, Blobs: &blob.Layer{DB: d}, Audit: &audit.Log{DB: d}, Now: func() time.Time { return time.Unix(9000, 0) }, Days: days}
}

func TestMove(t *testing.T) {
	ctx := context.Background()
	d := newMoved()
	id, err := trashOf(d, 7).Move(ctx, "r", []string{"a1", "a2", "a3"}, "n", "1.0", "me", "why")
	if err != nil || id == "" {
		t.Fatalf("%q %v", id, err)
	}
	s := d.sqls()
	for _, want := range []string{"INSERT INTO guard", "INSERT OR IGNORE INTO refs", "DELETE FROM assets", "DELETE FROM components", "INSERT INTO trash", "INSERT INTO audit"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Count(s, "DELETE FROM components") != 1 {
		t.Errorf("c1 is left with no asset and goes, c2 still has a4:\n%s", s)
	}
	if strings.Index(s, "INSERT OR IGNORE INTO refs") > strings.Index(s, "DELETE FROM assets") {
		t.Errorf("the trash holds the blobs before the owners let go:\n%s", s)
	}
	last := d.got[len(d.got)-2]
	if !strings.Contains(last.SQL, "INSERT INTO trash") || last.Args[7] != int64(35) || last.Args[8] != 3 {
		t.Errorf("the row of the trash: %v", last.Args)
	}
}

func TestMoveWithoutTheTrash(t *testing.T) {
	d := newMoved()
	id, err := trashOf(d, 0).Move(context.Background(), "r", []string{"a1", "a2"}, "n", "1.0", "me", "why")
	if err != nil || id != "" {
		t.Fatalf("%q %v: with no days a removal frees at once and has no item", id, err)
	}
	if s := d.sqls(); strings.Contains(s, "INSERT INTO trash") || strings.Contains(s, "INSERT OR IGNORE INTO refs") {
		t.Errorf("nothing goes to the trash:\n%s", s)
	}
}

func TestMoveRefusals(t *testing.T) {
	ctx := context.Background()
	if _, err := trashOf(newMoved(), 7).Move(ctx, "r", nil, "n", "1", "me", "why"); err == nil || err.Error() != "nothing to move" {
		t.Errorf("no assets: %v", err)
	}
	for _, ids := range [][]string{{"missing"}, {"a1", "x"}} { // not there, and in another repository
		d := newMoved()
		_, err := trashOf(d, 7).Move(ctx, "r", ids, "n", "1", "me", "why")
		var ref *meta.Refused
		if !errors.As(err, &ref) || ref.Why != "changed" || d.got != nil {
			t.Errorf("%v: %v, sent %v", ids, err, d.got)
		}
	}
}
