package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/meta"
)

// The settings are kept in the database (docs/spec.md, O1): one row for each thing (a repository, the rights of a subject, an issuer, a trust, the directory, the limits of the server), and one number
// that every change raises. A change is checked against all the others and written only if nothing changed since they were read, so that what is stored is always right as a whole.

// The kinds of things.
const (
	KindRepository = "repository"
	KindRights     = "rights"
	KindIssuer     = "issuer"
	KindTrust      = "trust"
	KindLDAP       = "ldap"
	KindServer     = "server"
)

// EnvPrefix begins the name of every environment variable that settings given through the API may name: else who may change settings could send any variable of the process (the secret of blobgate)
// to a server of their own.
const EnvPrefix = "GODEPOT_CRED_"

// Limits are the settings of the server itself. A nil one has its default.
type Limits struct {
	// TokenMaxDays is the longest life a token may have (default 90).
	TokenMaxDays *int `json:"token_max_days,omitempty"`
	// MaxDownloads is how many blobs and files a replica sends at once (default 64).
	MaxDownloads *int `json:"max_downloads,omitempty"`
	// MinDownloadRate is the least speed of a client that is being sent a file, in bytes a second (default 8192; 0: none).
	MinDownloadRate *int `json:"min_download_rate,omitempty"`
	// TrashDays is how long what is removed stays in the trash (default 7; 0: removed at once).
	TrashDays *int `json:"trash_days,omitempty"`
	// CleanupSeconds is how often the cleanup policies run (default 3600).
	CleanupSeconds *int `json:"cleanup_seconds,omitempty"`
}

// Defaults of the server.
const (
	DefaultTokenMaxDays    = 90
	DefaultMaxDownloads    = 64
	DefaultMinDownloadRate = 8192
	DefaultTrashDays       = 7
	DefaultCleanupSeconds  = 3600
)

func or(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

// TokenMaxLife is the longest life of a token.
func (l Limits) TokenMaxLife() time.Duration {
	return time.Duration(or(l.TokenMaxDays, DefaultTokenMaxDays)) * 24 * time.Hour
}

// Downloads is how many files may be sent at once.
func (l Limits) Downloads() int { return or(l.MaxDownloads, DefaultMaxDownloads) }

// Rate is the least speed of a download.
func (l Limits) Rate() int { return or(l.MinDownloadRate, DefaultMinDownloadRate) }

// Trash is the days of the trash.
func (l Limits) Trash() int { return or(l.TrashDays, DefaultTrashDays) }

// CleanupEvery is how often the policies run.
func (l Limits) CleanupEvery() time.Duration {
	return time.Duration(or(l.CleanupSeconds, DefaultCleanupSeconds)) * time.Second
}

func (l Limits) check(add func(string, ...any)) {
	for _, v := range []struct {
		name     string
		v        *int
		min, max int
	}{{"token_max_days", l.TokenMaxDays, 1, 3650}, {"max_downloads", l.MaxDownloads, 1, 100_000}, {"min_download_rate", l.MinDownloadRate, 0, 1 << 30},
		{"trash_days", l.TrashDays, 0, 3650}, {"cleanup_seconds", l.CleanupSeconds, 60, 30 * 86400}} {
		if v.v != nil && (*v.v < v.min || *v.v > v.max) {
			add("server: %s is %d: it is %d to %d", v.name, *v.v, v.min, v.max)
		}
	}
}

// Errors of a change.
var (
	// ErrNotFound: there is no such thing.
	ErrNotFound = errors.New("there is no such setting")
	// ErrFixed: a word that cannot be changed.
	ErrFixed = errors.New("the format and the kind of a repository cannot be changed: remove it and make another")
	// ErrNotEmpty: a repository that holds something cannot be removed.
	ErrNotEmpty = errors.New("the repository is not empty: remove what is in it, and what of it is in the trash, first")
	// ErrBusy: others kept changing the settings.
	ErrBusy = errors.New("the settings were being changed by others: try again")
)

// Invalid says why the settings would not be right with the change.
type Invalid struct{ Err error }

func (e *Invalid) Error() string { return e.Err.Error() }
func (e *Invalid) Unwrap() error { return e.Err }

// Store keeps the settings in the database.
type Store struct {
	DB  meta.DB
	Now func() time.Time
}

func (s *Store) now() int64 {
	if s.Now != nil {
		return s.Now().Unix()
	}
	return time.Now().Unix()
}

// Revision is the number of the last change.
func (s *Store) Revision(ctx context.Context) (int64, error) {
	rows, err := s.DB.Query(ctx, meta.S(`SELECT rev FROM config_rev WHERE id = 1`))
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, errors.New("the database has no revision of the settings")
	}
	return meta.Int(rows[0][0]), nil
}

// Load reads all the settings, as they were at one moment, and the revision they are of.
func (s *Store) Load(ctx context.Context) (*Settings, int64, error) {
	rows, err := s.DB.Query(ctx, meta.S(`SELECT '' AS kind, '' AS name, CAST(rev AS TEXT) AS body FROM config_rev UNION ALL SELECT kind, name, body FROM config ORDER BY kind, name`))
	if err != nil {
		return nil, 0, err
	}
	set, rev := &Settings{}, int64(-1)
	for _, r := range rows {
		kind, name, body := meta.Str(r[0]), meta.Str(r[1]), []byte(meta.Str(r[2]))
		if kind == "" {
			if err := json.Unmarshal(body, &rev); err != nil {
				return nil, 0, err
			}
			continue
		}
		v, err := decode(kind, body)
		if err != nil {
			return nil, 0, fmt.Errorf("the stored %s %q cannot be read: %w", kind, name, err)
		}
		set.put(kind, name, v)
	}
	if rev < 0 {
		return nil, 0, errors.New("the database has no revision of the settings")
	}
	return set, rev, nil
}

func decode(kind string, body []byte) (any, error) {
	var v any
	switch kind {
	case KindRepository:
		v = &Repo{}
	case KindRights:
		v = &[]auth.Grant{}
	case KindIssuer:
		v = &Issuer{}
	case KindTrust:
		v = &Trust{}
	case KindLDAP:
		v = &LDAP{}
	case KindServer:
		v = &Limits{}
	default:
		return nil, fmt.Errorf("the kind %q is not known: a newer program wrote it", kind)
	}
	return v, json.Unmarshal(body, v)
}

// Subject names whose rights a row holds: "account:NAME" or "group:NAME".
func Subject(account, group string) string {
	if group != "" {
		return "group:" + group
	}
	return "account:" + account
}

// RightsOf are the rights of a subject.
func (s *Settings) RightsOf(subject string) []auth.Grant {
	var out []auth.Grant
	for _, g := range s.Grants {
		if Subject(g.Account, g.Group) == subject {
			out = append(out, g.Grant)
		}
	}
	return out
}

// has says whether there is a thing of the kind and name.
func (s *Settings) has(kind, name string) bool {
	switch kind {
	case KindRepository:
		return s.Repo(name) != nil
	case KindRights:
		return len(s.RightsOf(name)) > 0
	case KindIssuer:
		return slices.ContainsFunc(s.Issuers, func(i Issuer) bool { return i.Name == name })
	case KindTrust:
		return slices.ContainsFunc(s.Trusts, func(t Trust) bool { return t.Name == name })
	case KindLDAP:
		return s.LDAP != nil
	}
	return s.Server != nil
}

// put sets the thing of the kind and name to v, or removes it when v is nil. Lists stay in the order of the names.
func (s *Settings) put(kind, name string, v any) {
	switch kind {
	case KindRepository:
		s.Repositories = slices.DeleteFunc(s.Repositories, func(r Repo) bool { return r.Name == name })
		if v != nil {
			s.Repositories = append(s.Repositories, *v.(*Repo))
			slices.SortFunc(s.Repositories, func(a, b Repo) int { return strings.Compare(a.Name, b.Name) })
		}
	case KindRights:
		s.Grants = slices.DeleteFunc(s.Grants, func(g Rule) bool { return Subject(g.Account, g.Group) == name })
		if v != nil {
			who, of, _ := strings.Cut(name, ":")
			for _, g := range *v.(*[]auth.Grant) {
				r := Rule{Grant: g}
				if who == "group" {
					r.Group = of
				} else {
					r.Account = of
				}
				s.Grants = append(s.Grants, r)
			}
			slices.SortStableFunc(s.Grants, func(a, b Rule) int { return strings.Compare(Subject(a.Account, a.Group), Subject(b.Account, b.Group)) })
		}
	case KindIssuer:
		s.Issuers = slices.DeleteFunc(s.Issuers, func(i Issuer) bool { return i.Name == name })
		if v != nil {
			s.Issuers = append(s.Issuers, *v.(*Issuer))
			slices.SortFunc(s.Issuers, func(a, b Issuer) int { return strings.Compare(a.Name, b.Name) })
		}
	case KindTrust:
		s.Trusts = slices.DeleteFunc(s.Trusts, func(t Trust) bool { return t.Name == name })
		if v != nil {
			s.Trusts = append(s.Trusts, *v.(*Trust))
			slices.SortFunc(s.Trusts, func(a, b Trust) int { return strings.Compare(a.Name, b.Name) })
		}
	case KindLDAP:
		s.LDAP = nil
		if v != nil {
			s.LDAP = v.(*LDAP)
		}
	case KindServer:
		s.Server = nil
		if v != nil {
			s.Server = v.(*Limits)
		}
	}
}

// Limits are the limits of the server, with nothing set when none were given.
func (s *Settings) Limits() Limits {
	if s == nil || s.Server == nil {
		return Limits{}
	}
	return *s.Server
}

// mayNameEnv refuses what only an operator of the machine may name.
func mayNameEnv(kind string, v any) error {
	var names []string
	switch x := v.(type) {
	case *Repo:
		if x.Upstream != nil {
			names = []string{x.Upstream.PasswordEnv, x.Upstream.TokenEnv}
		}
	case *LDAP:
		names = []string{x.PasswordEnv}
		if x.CAFile != "" {
			return errors.New("ldap: ca_file is not taken: give the certificates with PUT /api/v1/ldap/ca")
		}
	}
	for _, n := range names {
		if n != "" && !strings.HasPrefix(n, EnvPrefix) {
			return fmt.Errorf("%s: %q is not taken: the name of a variable begins with %s", kind, n, EnvPrefix)
		}
	}
	return nil
}

// Set writes one thing: v is a *Repo, a *[]auth.Grant, an *Issuer, a *Trust, a *LDAP or a *Limits, by its kind.
func (s *Store) Set(ctx context.Context, kind, name string, v any, by string) error {
	if err := mayNameEnv(kind, v); err != nil {
		return &Invalid{err}
	}
	if kind == KindRepository || kind == KindIssuer || kind == KindTrust {
		if err := auth.CheckName(name); err != nil {
			return &Invalid{err}
		}
	}
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.change(ctx, func(set *Settings) ([]meta.Stmt, error) {
		if old := set.Repo(name); kind == KindRepository && old != nil && (old.Format != v.(*Repo).Format || old.Kind != v.(*Repo).Kind) {
			return nil, ErrFixed
		}
		set.put(kind, name, v)
		return []meta.Stmt{meta.S(`INSERT INTO config (kind, name, body, set_by, set_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (kind, name) DO UPDATE SET body = excluded.body, set_by = excluded.set_by, set_at = excluded.set_at`, kind, name, string(body), by, s.now())}, nil
	})
}

// holds finds anything that is kept for a repository.
const holds = `SELECT 1 FROM components WHERE repo = ? UNION ALL SELECT 1 FROM oci_blobs WHERE repo = ? UNION ALL SELECT 1 FROM oci_manifests WHERE repo = ?
	UNION ALL SELECT 1 FROM oci_uploads WHERE repo = ? UNION ALL SELECT 1 FROM trash WHERE repo = ?`

// Delete removes one thing. A repository is removed only when it holds nothing, and what is remembered about it (its claims, what its upstream lacked, its report, its stored password) goes with it.
func (s *Store) Delete(ctx context.Context, kind, name string) error {
	err := s.change(ctx, func(set *Settings) ([]meta.Stmt, error) {
		if !set.has(kind, name) {
			return nil, ErrNotFound
		}
		set.put(kind, name, nil)
		stmts := []meta.Stmt{meta.S(`DELETE FROM config WHERE kind = ? AND name = ?`, kind, name)}
		if kind == KindRepository {
			stmts = append(stmts, meta.Unless("not_empty", holds, name, name, name, name, name),
				meta.S(`DELETE FROM claims WHERE grp = ?`, name), meta.S(`DELETE FROM upstream_misses WHERE repo = ?`, name), meta.S(`DELETE FROM upstream_state WHERE repo = ?`, name),
				meta.S(`DELETE FROM cleanup_reports WHERE repo = ?`, name), meta.S(`DELETE FROM secrets WHERE name = ?`, "upstream/"+name))
		}
		return stmts, nil
	})
	if why, refused := meta.RefusedBy(err); refused && why == "not_empty" {
		return ErrNotEmpty
	}
	return err
}

// change reads the settings, lets edit apply a change to them, checks the whole, and writes what edit gave if nothing changed meanwhile.
func (s *Store) change(ctx context.Context, edit func(*Settings) ([]meta.Stmt, error)) error {
	for range 10 {
		set, rev, err := s.Load(ctx)
		if err != nil {
			return err
		}
		stmts, err := edit(set)
		if err != nil {
			return err
		}
		if err := set.Check(); err != nil {
			return &Invalid{err}
		}
		all := append([]meta.Stmt{meta.Unless("changed", `SELECT 1 FROM config_rev WHERE rev <> ?`, rev)}, stmts...)
		_, err = s.DB.Exec(ctx, append(all, meta.S(`UPDATE config_rev SET rev = rev + 1 WHERE id = 1`))...)
		if why, refused := meta.RefusedBy(err); refused && why == "changed" {
			continue
		}
		return err
	}
	return ErrBusy
}
