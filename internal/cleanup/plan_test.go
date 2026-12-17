package cleanup

import (
	"context"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/settings"
)

// rowsDB answers every query with the same rows.
type rowsDB struct {
	meta.DB
	rows meta.Rows
}

func (d rowsDB) Query(context.Context, meta.Stmt) (meta.Rows, error) { return d.rows, nil }

type threeParts struct{}

func (threeParts) Unit(path string) (string, string, bool) {
	p := strings.Split(path, "/")
	if len(p) < 3 {
		return "", "", false
	}
	return p[0], p[1], true
}

// a row: component id, props, last_read, asset id, path, digest, size, created_at
func row(comp, props string, read int64, asset, path, digest string, size, created int64) []any {
	return []any{comp, props, read, asset, path, digest, size, created}
}

func TestLoadUnits(t *testing.T) {
	db := rowsDB{rows: meta.Rows{
		row("c1", `{"k":"v"}`, 5, "a1", "lib/1.0/x", "d1", 10, 100),
		row("c2", `{"k":"w","j":"z"}`, 9, "a2", "lib/1.0/y", "d2", 20, 300),
		row("c3", `{}`, 0, "a3", "lib1/0.0/x", "d3", 1, 50), // "lib1"+"0.0" is not "lib"+"10.0"
		row("c4", `{}`, 0, "a4", "lib/10.0/x", "d4", 2, 60),
		row("c5", `{}`, 0, "a5", "loose", "d5", 3, 70), // not a unit
		row("c6", `not JSON`, 0, "a6", "other/1.0/x", "d6", 4, 80),
	}}
	e := &Engine{DB: db}
	units, err := e.loadUnits(context.Background(), "r", threeParts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 4 {
		t.Fatalf("%d units, want 4 (lib 1.0, lib1 0.0, lib 10.0, other 1.0)", len(units))
	}
	x := units["lib\x001.0"]
	if x == nil || x.assets != 2 || x.bytes != 30 || x.created != 300 || x.lastRead != 9 || strings.Join(x.ids, ",") != "a1,a2" {
		t.Fatalf("lib 1.0: %+v", x)
	}
	if x.props["k"] != "v" || x.props["j"] != "z" {
		t.Fatalf("props: the first value of a key is kept, the others are added: %v", x.props)
	}
	if len(units["other\x001.0"].props) != 0 {
		t.Fatal("props that are not JSON are none")
	}
}

func TestRankAndChoose(t *testing.T) {
	mk := func(name, version string, created, read int64) *unit {
		return &unit{name: name, version: version, created: created, lastRead: read, props: map[string]string{}}
	}
	day := int64(86400)
	now := 1000 * day
	a1, a2, a3 := mk("a", "1", now-10*day, 0), mk("a", "2", now-10*day, 0), mk("a", "3", now-100*day, 0)
	b1 := mk("b", "1", now-200*day, 1000-3) // read 3 days ago
	units := map[string]*unit{"a1": a1, "a2": a2, "a3": a3, "b1": b1}
	rank := rankUnits(units)
	if rank[a2] != 0 || rank[a1] != 1 || rank[a3] != 2 || rank[b1] != 0 {
		t.Fatalf("a tie in time goes to the greater version: %d %d %d %d", rank[a2], rank[a1], rank[a3], rank[b1])
	}
	older := 30
	rep := &Report{}
	got := chooseRemoval(&settings.Cleanup{RemoveOlderDays: &older, KeepNewest: 1, KeepReadDays: 7}, units, rank, now, rep)
	var names []string
	for _, x := range got {
		names = append(names, x.name+x.version)
	}
	if strings.Join(names, ",") != "a3" || rep.Kept != 2 {
		t.Fatalf("removed %v, kept %d: want a3 removed; a2 (newest) and b1 (read) kept", names, rep.Kept)
	}
	exact := 10
	got = chooseRemoval(&settings.Cleanup{RemoveOlderDays: &exact}, units, rank, now, &Report{})
	if len(got) != 4 || got[0].name+got[0].version != "b1" || got[1].name+got[1].version != "a3" || got[2].version != "1" || got[3].version != "2" {
		t.Fatalf("a version exactly as old as the limit goes, the oldest first, a tie by name and version: %v", got)
	}
}
