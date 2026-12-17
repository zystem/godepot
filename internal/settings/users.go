package settings

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/crypto/bcrypt"

	"github.com/zystem/godepot/internal/auth"
)

// The users file (docs/users-file.md): people and robots with their password hashes and rights, and the rights of groups of the directory, in one file written by people. What is in it cannot be changed
// through the API. Admins are not made by it: a password never gives admin.

// SourceFile marks what comes from the users file.
const SourceFile = "file"

// The least and the most cost of a bcrypt hash that is taken: less is too quick to guess, more makes every login take seconds. And the largest file.
const (
	MinBcryptCost = 10
	MaxBcryptCost = 16
	maxUsersFile  = 1 << 20
)

// UserRight is a right as the users file writes it: the words of a grant.
type UserRight struct {
	Repositories []string `yaml:"repositories"`
	Paths        []string `yaml:"paths,omitempty"`
	Actions      []string `yaml:"actions"`
}

// User is one account of the file.
type User struct {
	// PasswordHash is what `godepot hash-password` prints, or a bcrypt hash. None: the account gets in with tokens.
	PasswordHash string `yaml:"password_hash,omitempty"`
	// Robot makes an account for a program: it has no password.
	Robot  bool        `yaml:"robot,omitempty"`
	Rights []UserRight `yaml:"rights,omitempty"`
}

// Group is the rights of a group of the directory.
type Group struct {
	Rights []UserRight `yaml:"rights"`
}

// Users is the file.
type Users struct {
	Users  map[string]User  `yaml:"users,omitempty"`
	Groups map[string]Group `yaml:"groups,omitempty"`
}

// ParseUsers reads and checks the file. It names every problem it can at once; a word it does not know and a name given twice are problems.
func ParseUsers(r io.Reader) (*Users, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxUsersFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxUsersFile {
		return nil, fmt.Errorf("the users file is longer than %d bytes", maxUsersFile)
	}
	u := &Users{}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(u); err != nil && !errors.Is(err, io.EOF) { // an empty file is nobody
		return nil, fmt.Errorf("the users file is not valid: %w", err)
	}
	var rest yaml.Node
	if err := dec.Decode(&rest); !errors.Is(err, io.EOF) {
		return nil, errors.New("the users file has more than one document")
	}
	return u, u.check()
}

func (u *Users) check() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	for _, name := range u.Names() {
		checkUser(fmt.Sprintf("user %q", name), name, u.Users[name], add)
	}
	for _, name := range sortedKeys(u.Groups) {
		who := fmt.Sprintf("group %q", name)
		if name == "" {
			add("%s: a group has a name", who)
		}
		if len(u.Groups[name].Rights) == 0 {
			add("%s: rights is required", who)
		}
		checkRights(who, u.Groups[name].Rights, add)
	}
	return errors.Join(errs...)
}

func checkRights(who string, list []UserRight, add func(string, ...any)) {
	for _, r := range list {
		g := auth.Grant{Repositories: r.Repositories, Paths: r.Paths, Actions: r.Actions}
		if err := g.Check(); err != nil {
			add("%s: %v", who, err)
		}
	}
}

func checkUser(who, name string, x User, add func(string, ...any)) {
	if err := auth.CheckName(name); err != nil {
		add("%s: %v", who, err)
	}
	checkPasswordHash(who, x, add)
	checkRights(who, x.Rights, add)
}

func checkPasswordHash(who string, x User, add func(string, ...any)) {
	own, ownErr := auth.IsOwnHash(x.PasswordHash)
	switch h := x.PasswordHash; {
	case h == "":
	case x.Robot:
		add("%s: a robot has no password", who)
	case own:
		if ownErr != nil {
			add("%s: password_hash: %v", who, ownErr)
		}
	default:
		// the hash itself is never named in a message
		cost, err := bcrypt.Cost([]byte(h))
		switch {
		case err != nil || len(h) != 60 || (!strings.HasPrefix(h, "$2a$") && !strings.HasPrefix(h, "$2b$") && !strings.HasPrefix(h, "$2y$")):
			add("%s: password_hash is not a hash that is taken: `godepot hash-password` prints one (a bcrypt hash is taken too)", who)
		case cost < MinBcryptCost || cost > MaxBcryptCost:
			add("%s: password_hash has the bcrypt cost %d: it is %d to %d", who, cost, MinBcryptCost, MaxBcryptCost)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Names are the accounts of the file, in order.
func (u *Users) Names() []string {
	if u == nil {
		return nil
	}
	return sortedKeys(u.Users)
}

// Hash is the password hash of an account of the file; "" when it has none or is not in it.
func (u *Users) Hash(name string) string {
	if u == nil {
		return ""
	}
	return u.Users[name].PasswordHash
}

// Has says whether the file names the subject ("account:NAME" or "group:NAME"): its rights are then those of the file, and no call changes them.
func (u *Users) Has(subject string) bool {
	if u == nil {
		return false
	}
	kind, name, _ := strings.Cut(subject, ":")
	if kind == "group" {
		_, ok := u.Groups[name]
		return ok
	}
	_, ok := u.Users[name]
	return ok
}

// With returns the settings with the rights of the file: for a subject the file names they take the place of those of the database. s is not changed.
func (s *Settings) With(u *Users) *Settings {
	if u == nil {
		return s
	}
	out := *s
	out.Grants = nil
	for _, g := range s.Grants {
		if !u.Has(Subject(g.Account, g.Group)) {
			out.Grants = append(out.Grants, g)
		}
	}
	add := func(account, group string, list []UserRight) {
		for _, r := range list {
			out.Grants = append(out.Grants, Rule{Account: account, Group: group, Source: SourceFile, Grant: auth.Grant{Repositories: r.Repositories, Paths: r.Paths, Actions: r.Actions}})
		}
	}
	for _, name := range u.Names() {
		add(name, "", u.Users[name].Rights)
	}
	for _, name := range sortedKeys(u.Groups) {
		add("", name, u.Groups[name].Rights)
	}
	slices.SortStableFunc(out.Grants, func(a, b Rule) int { return strings.Compare(Subject(a.Account, a.Group), Subject(b.Account, b.Group)) })
	return &out
}
