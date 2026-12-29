package seal_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/seal"
	"github.com/zystem/godepot/internal/testutil"
)

func TestTheKeyOfADatabase(t *testing.T) {
	k := &keyRun{t: t, db: testutil.DB(t), ctx: context.Background(), dir: t.TempDir(), now: time.Unix(1_800_000_000, 0)}
	k.path = filepath.Join(k.dir, "keys", "seal.key")
	k.firstStart()
	k.otherFilesAreRefused()
	k.sealSecrets()
	k.reseal()
	k.resetTheKey()
}

// keyRun is what the steps of TestTheKeyOfADatabase share.
type keyRun struct {
	t       *testing.T
	db      meta.DB
	ctx     context.Context
	dir     string
	path    string // the key file of the database
	now     time.Time
	key     *seal.Key
	s       *seal.Store
	gone    string // a file that is not there
	nextPth string
}

func (k *keyRun) inspect(p, want, errPart string) {
	k.t.Helper()
	got, err := seal.Inspect(k.ctx, k.db, p)
	if !strings.Contains(got, want) || (errPart == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), errPart)) {
		k.t.Fatalf("Inspect = %q, %v", got, err)
	}
}

func (k *keyRun) refused(p, errPart string) {
	k.t.Helper()
	if _, _, err := seal.Open(k.ctx, k.db, p, k.now); !errors.Is(err, seal.ErrWrongKey) || !strings.Contains(err.Error(), errPart) || !strings.Contains(err.Error(), "godepot reset-seal-key -yes") {
		k.t.Fatalf("Open(%s): %v", p, err)
	}
}

func (k *keyRun) get(s *seal.Store, name, want string) {
	k.t.Helper()
	v, found, err := s.Get(k.ctx, name)
	if err != nil || v != want || found != (want != "") {
		k.t.Fatalf("%s: %q %v %v", name, v, found, err)
	}
}

// firstStart: Inspect makes no file; Open makes the key, with the mode 0600 and no temporary file left; the second start makes none.
func (k *keyRun) firstStart() {
	t := k.t
	k.inspect(k.path, "not made yet", "")
	if _, err := os.Stat(k.path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("Inspect made a file")
	}
	key, made, err := seal.Open(k.ctx, k.db, k.path, k.now)
	if err != nil || !made {
		t.Fatal(made, err)
	}
	k.key = key
	if st, err := os.Stat(k.path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(k.dir, "keys", ".seal-*")); len(left) != 0 {
		t.Fatal("a temporary file stayed", left)
	}
	if _, made, err = seal.Open(k.ctx, k.db, k.path, k.now); err != nil || made {
		t.Fatal("the second start", made, err)
	}
	k.inspect(k.path, "ok", "")
}

// otherFilesAreRefused: the database has a key, so another file is refused, and a missing one is never made.
func (k *keyRun) otherFilesAreRefused() {
	t := k.t
	k.gone = filepath.Join(k.dir, "gone.key")
	k.refused(k.gone, "never made for a database that has one")
	k.inspect(k.gone, "", "is not there")
	if _, err := os.Stat(k.gone); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a key was made for a database that has one")
	}
	wrong := filepath.Join(k.dir, "wrong.key")
	if _, _, err := seal.MakeKey(wrong); err != nil {
		t.Fatal(err)
	}
	k.refused(wrong, "another key")
	k.inspect(wrong, "", "another key")
	broken := filepath.Join(k.dir, "broken.key")
	if err := os.WriteFile(broken, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := seal.Open(k.ctx, k.db, broken, k.now); err == nil || !strings.Contains(err.Error(), "reset-seal-key -yes") || !strings.Contains(err.Error(), "remove the damaged") {
		t.Fatalf("a damaged key: %v", err)
	}
	k.inspect(broken, "", "reset-seal-key -yes")
}

// sealSecrets keeps secrets: they are sealed, a secret sealed for one name does not open under another, and a damaged one stops a reseal.
func (k *keyRun) sealSecrets() {
	t := k.t
	k.s = &seal.Store{DB: k.db, Key: k.key}
	s := k.s
	for _, c := range [][2]string{{"upstream/hub", "the hub password"}, {"ldap", "first"}, {"ldap", "the directory password"}} {
		if err := s.Set(k.ctx, c[0], c[1], "root"); err != nil {
			t.Fatal(err)
		}
	}
	k.get(s, "ldap", "the directory password")
	k.get(s, "upstream/none", "")
	rows, err := k.db.Query(k.ctx, meta.S(`SELECT sealed FROM secrets WHERE name = 'ldap'`))
	if err != nil || strings.Contains(meta.Str(rows[0][0]), "password") || !strings.HasPrefix(meta.Str(rows[0][0]), "v1:") {
		t.Fatal(rows, err)
	}
	// what is sealed for one name does not open under another
	if _, err := k.db.Exec(k.ctx, meta.S(`UPDATE secrets SET sealed = (SELECT sealed FROM secrets WHERE name = 'ldap') WHERE name = 'upstream/hub'`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(k.ctx, "upstream/hub"); err == nil {
		t.Fatal("a moved secret was opened")
	}
	if _, err := s.Reseal(k.ctx, k.key); err == nil {
		t.Fatal("reseal went over a damaged secret")
	}
	if err := s.Delete(k.ctx, "upstream/hub"); err != nil {
		t.Fatal(err)
	}
}

// reseal: the new key opens, the old one writes nothing more.
func (k *keyRun) reseal() {
	t := k.t
	oldStore := &seal.Store{DB: k.db, Key: k.key}
	k.nextPth = filepath.Join(k.dir, "next.key")
	next, _, err := seal.MakeKey(k.nextPth)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := k.s.Reseal(k.ctx, next); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	k.get(k.s, "ldap", "the directory password")
	if err := oldStore.Set(k.ctx, "ldap", "with the old key", "root"); !errors.Is(err, seal.ErrWrongKey) {
		t.Fatal("written with the old key", err)
	}
	if _, _, err := oldStore.Get(k.ctx, "ldap"); err == nil {
		t.Fatal("opened with the old key")
	}
	k.refused(k.path, "another key")
	if _, _, err := seal.Open(k.ctx, k.db, k.nextPth, k.now); err != nil {
		t.Fatal(err)
	}
	list, err := k.s.List(k.ctx)
	if err != nil || len(list) != 1 || list[0].Name != "ldap" || list[0].SetBy != "root" {
		t.Fatal(list, err)
	}
}

// resetTheKey: when the key is lost the secrets are removed, and a new key may be made; without a key nothing is written.
func (k *keyRun) resetTheKey() {
	t := k.t
	if names, err := k.s.Reset(k.ctx); err != nil || len(names) != 1 || names[0] != "ldap" {
		t.Fatal(names, err)
	}
	if _, made, err := seal.Open(k.ctx, k.db, k.gone, k.now); err != nil || !made {
		t.Fatal(made, err)
	}
	if err := (&seal.Store{DB: k.db}).Set(k.ctx, "ldap", "x", "root"); !errors.Is(err, seal.ErrNoKey) {
		t.Fatal(err)
	}
}

// Replicas that start at once on a database with no key, each with a disk of its own: one wins, the others stop and leave no file behind.
func TestReplicasThatStartAtOnce(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	dir := t.TempDir()
	const n = 6
	errs := make([]error, n)
	paths := make([]string, n)
	done := make(chan struct{})
	for i := range n {
		paths[i] = filepath.Join(dir, string(rune('a'+i)), "seal.key")
		go func() {
			_, _, errs[i] = seal.Open(ctx, db, paths[i], time.Now())
			done <- struct{}{}
		}()
	}
	for range n {
		<-done
	}
	won := 0
	for i := range n {
		_, statErr := os.Stat(paths[i])
		switch {
		case errs[i] == nil && statErr == nil:
			won++
		case errs[i] != nil && errors.Is(errs[i], seal.ErrWrongKey) && errors.Is(statErr, fs.ErrNotExist):
		default:
			t.Fatalf("replica %d: %v, file: %v", i, errs[i], statErr)
		}
	}
	if won != 1 {
		t.Fatalf("%d replicas have a key", won)
	}
}

func TestFilesThatAreNoKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k")
	for _, text := range []string{"", "not base64!", "c2hvcnQ=\n"} {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := seal.ReadKey(p); err == nil || !strings.Contains(err.Error(), "is not a seal key") {
			t.Fatalf("%q: %v", text, err)
		}
		if _, _, err := seal.MakeKey(p); err == nil {
			t.Fatalf("%q was taken or written over", text)
		}
	}
}
