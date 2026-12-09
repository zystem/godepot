package main

import (
	"context"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/rqtest"
	"github.com/zystem/godepot/internal/settings"
)

// putSettings writes the repositories and grants of text into the database, as calls of the API would.
func putSettings(t *testing.T, text string, limits *settings.Limits) *settings.Store {
	t.Helper()
	ctx := context.Background()
	db := meta.NewRqlite(rqtest.URL(t))
	if err := meta.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	set, err := settings.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	store := &settings.Store{DB: db}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range set.Repositories {
		must(store.Set(ctx, settings.KindRepository, set.Repositories[i].Name, &set.Repositories[i], "test"))
	}
	rights := map[string][]auth.Grant{}
	for _, g := range set.Grants {
		s := settings.Subject(g.Account, g.Group)
		rights[s] = append(rights[s], g.Grant)
	}
	for subject, grants := range rights {
		must(store.Set(ctx, settings.KindRights, subject, &grants, "test"))
	}
	if limits != nil {
		must(store.Set(ctx, settings.KindServer, "", limits, "test"))
	}
	return store
}
