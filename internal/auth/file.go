package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zystem/godepot/internal/meta"
)

// Accounts of the users file (docs/users-file.md). The file holds the password hashes and the rights; the database holds that the account exists, so that it can have tokens, and the count of failed
// logins. An account that left the file is disabled, with its tokens, and comes back when the file names it again.

// SourceFile marks an account that the users file made.
const SourceFile = "file"

// ErrTaken is returned when a name of the file belongs to an account that was not made by the file.
var ErrTaken = errors.New("the users file names an account that exists already (made by a command, the API or a login at the directory)")

type fileAccount struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// SyncFile makes the accounts of the file what the database says of them: kinds is name to "user" or "robot". Nothing is written when one of the names is taken.
func (s *Store) SyncFile(ctx context.Context, kinds map[string]string) error {
	list := make([]fileAccount, 0, len(kinds))
	for name, kind := range kinds {
		list = append(list, fileAccount{name, kind})
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	names := string(b)
	_, err = s.DB.Exec(ctx,
		meta.Unless("taken", `SELECT 1 FROM accounts WHERE source <> ? AND name IN (SELECT value ->> 'name' FROM json_each(?))`, SourceFile, names),
		meta.S(`INSERT INTO accounts (name, kind, admin, created_at, source) SELECT value ->> 'name', value ->> 'kind', 0, ?, ? FROM json_each(?) WHERE true
			ON CONFLICT (name) DO UPDATE SET kind = excluded.kind, disabled = 0`, s.now().Unix(), SourceFile, names),
		meta.S(`UPDATE accounts SET disabled = 1 WHERE source = ? AND name NOT IN (SELECT value ->> 'name' FROM json_each(?))`, SourceFile, names))
	if why, refused := meta.RefusedBy(err); refused && why == "taken" {
		taken, qerr := s.TakenByOthers(ctx, kinds)
		if qerr != nil {
			return ErrTaken
		}
		return fmt.Errorf("%w: %v", ErrTaken, taken)
	}
	return err
}

// TakenByOthers are the names of kinds that accounts not made by the file have.
func (s *Store) TakenByOthers(ctx context.Context, kinds map[string]string) ([]string, error) {
	rows, err := s.DB.Query(ctx, meta.S(`SELECT name FROM accounts WHERE source <> ? ORDER BY name`, SourceFile))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if _, ok := kinds[meta.Str(r[0])]; ok {
			out = append(out, meta.Str(r[0]))
		}
	}
	return out, nil
}
