package settings

import (
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/zystem/godepot/internal/auth"
)

func hash(t *testing.T, cost int) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte("correct horse battery"), cost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func TestUsersFile(t *testing.T) {
	h := hash(t, MinBcryptCost)
	y := strings.Replace(h, "$2a$", "$2y$", 1) // as htpasswd writes it
	u, err := ParseUsers(strings.NewReader(`
users:
  alice:
    password_hash: "` + y + `"   # a comment
    rights:
      - repositories: [files, images]
        actions: [read, write]
  ci-build:
    robot: true
    rights:
      - {repositories: [files], paths: ["releases/**"], actions: [read]}
groups:
  Domain Users:
    rights:
      - repositories: ["*"]
        actions: [read]
`))
	if err != nil {
		t.Fatal(err)
	}
	if u.Hash("alice") != y || u.Hash("ci-build") != "" || u.Hash("nobody") != "" || !auth.CheckPassword(y, "correct horse battery") || auth.CheckPassword(y, "wrong horse battery!") {
		t.Fatal("hashes")
	}
	if !u.Has("account:alice") || !u.Has("group:Domain Users") || u.Has("account:bob") || u.Has("group:alice") {
		t.Fatal("subjects")
	}
	db := &Settings{Grants: []Rule{
		{Account: "alice", Grant: auth.Grant{Repositories: []string{"old"}, Actions: []string{"delete"}}},
		{Account: "bob", Grant: auth.Grant{Repositories: []string{"files"}, Actions: []string{"read"}}},
	}}
	got := db.With(u)
	var said []string
	for _, g := range got.Grants {
		said = append(said, Subject(g.Account, g.Group)+" "+strings.Join(g.Repositories, ",")+" "+g.Source)
	}
	if want := "account:alice files,images file|account:bob files |account:ci-build files file|group:Domain Users * file"; strings.Join(said, "|") != want {
		t.Fatalf("%q", strings.Join(said, "|"))
	}
	if len(db.Grants) != 2 || db.With(nil) != db {
		t.Fatal("the settings of the database were changed")
	}
}

func TestNoUsersFile(t *testing.T) {
	var none *Users
	if none.Has("account:alice") || none.Hash("alice") != "" || len(none.Names()) != 0 {
		t.Fatal("no file")
	}
	if e, err := ParseUsers(strings.NewReader("# nobody\n")); err != nil || len(e.Users) != 0 {
		t.Fatal("an empty file", err)
	}
}

// What godepot hash-password prints is taken; a cut one, or one with too few rounds, is not.
func TestUsersFileOwnHashes(t *testing.T) {
	h, err := auth.HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	file := func(h string) error {
		_, err := ParseUsers(strings.NewReader("users:\n  alice:\n    password_hash: '" + h + "'\n"))
		return err
	}
	if err := file(h); err != nil || !auth.CheckPassword(h, "correct horse battery") {
		t.Fatal(err)
	}
	for want, bad := range map[string]string{
		"rounds":         strings.Replace(h, "$600000$", "$1000$", 1),
		"cut or changed": h[:len(h)-5],
		"cut or has too": h + "$more",
		"hash-password":  "pbkdf2-sha1$1$a$b",
	} {
		if err := file(bad); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q: %v", want, err)
		}
	}
}

func TestUsersFileThatIsWrong(t *testing.T) {
	good := hash(t, MinBcryptCost)
	weak := hash(t, bcrypt.MinCost)
	for want, text := range map[string]string{
		"field password not found":  "users:\n  a:\n    password: x\n",
		"field extra not found":     "extra: 1\n",
		"already defined":           "users:\n  a: {}\n  a: {robot: true}\n",
		"more than one document":    "users: {}\n---\nusers: {}\n",
		"not valid":                 "users: [\n",
		"cannot unmarshal":          "users:\n  a:\n    robot: [1]\n",
		"is not allowed":            "users:\n  Bad Name: {}\n",
		"a robot has no password":   "users:\n  a: {robot: true, password_hash: '" + good + "'}\n",
		"not a hash that is taken":  "users:\n  a: {password_hash: secret-in-clear}\n",
		"has the bcrypt cost 4":     "users:\n  a: {password_hash: '" + weak + "'}\n",
		"user \"a\": ":              "users:\n  a: {rights: [{repositories: [x], actions: [fly]}]}\n",
		"group \"g\": rights":       "groups:\n  g: {}\n",
		"group \"h\": ":             "groups:\n  h: {rights: [{actions: [read]}]}\n",
		"longer than 1048576 bytes": "#" + strings.Repeat("x", maxUsersFile),
	} {
		_, err := ParseUsers(strings.NewReader(text))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q: %v", want, err)
			continue
		}
		if strings.Contains(err.Error(), "secret-in-clear") && want == "not a hash that is taken" {
			t.Errorf("the value is in the message: %v", err)
		}
	}
}
