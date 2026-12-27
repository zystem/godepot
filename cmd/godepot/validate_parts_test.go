package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
)

// validateRig is an app made for the stand, with the files that a case may name.
type validateRig struct {
	t   *testing.T
	ctx context.Context
	db  *meta.Rqlite
	dir string
	env map[string]string
}

func newValidateRig(t *testing.T) *validateRig {
	t.Helper()
	standEnv(t)
	r := &validateRig{t: t, ctx: context.Background(), db: meta.NewRqlite(os.Getenv("GODEPOT_RQLITE_URL")), dir: t.TempDir()}
	r.env = map[string]string{
		"GODEPOT_RQLITE_URL": os.Getenv("GODEPOT_RQLITE_URL"), "GODEPOT_BLOBGATE_URL": os.Getenv("GODEPOT_BLOBGATE_URL"),
		"GODEPOT_BLOBGATE_TENANT": os.Getenv("GODEPOT_BLOBGATE_TENANT"), "GODEPOT_BLOBGATE_SECRET": os.Getenv("GODEPOT_BLOBGATE_SECRET"),
		"GODEPOT_SEAL_KEY_FILE": os.Getenv("GODEPOT_SEAL_KEY_FILE"),
	}
	if err := newApp(r.config(), io.Discard, io.Discard).start(r.ctx, false); err != nil { // the tables
		t.Fatal(err)
	}
	r.exec("DELETE FROM config")
	r.exec("DELETE FROM accounts WHERE name LIKE 'zz-%'")
	t.Cleanup(func() {
		r.exec("DELETE FROM config")
		r.exec("DELETE FROM accounts WHERE name LIKE 'zz-%'")
	})
	return r
}

func (r *validateRig) exec(sql string) {
	r.t.Helper()
	if _, err := r.db.Exec(r.ctx, meta.S(sql)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *validateRig) config() *Config {
	r.t.Helper()
	cfg, err := loadConfig(envOf(r.env))
	if err != nil {
		r.t.Fatal(err)
	}
	return cfg
}

func (r *validateRig) file(name, body string) string {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return p
}

// validate runs the command and gives what it printed and the error text.
func (r *validateRig) validate(configure func(*app)) (string, string) {
	r.t.Helper()
	var out bytes.Buffer
	a := newApp(r.config(), &out, io.Discard)
	if configure != nil {
		configure(a)
	}
	if err := a.validate(r.ctx); err != nil {
		return out.String(), err.Error()
	}
	return out.String(), ""
}

const (
	vSettings = "settings: ok\n"
	vDatabase = "database: ok\n"
	vStored   = "settings of the database: ok (0 repositories, 0 rights)\n"
	vNoKey    = "seal key: not made yet (serve makes it)\n"
	vStore    = "store: ok\n"
)

func TestValidateGoesStepByStep(t *testing.T) {
	r := newValidateRig(t)
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "seal.key") // a key that is not made yet
	out, err := r.validate(nil)
	if want := vSettings + vDatabase + vStored + vNoKey + vStore; out != want || err != "" {
		t.Fatalf("everything right: %q %q, want %q", out, err, want)
	}
	// each step that fails ends the command, after what the steps before it printed
	r.env["GODEPOT_BLOBGATE_STORE"] = "no-such-store"
	if out, err := r.validate(nil); out != vSettings+vDatabase+vStored+vNoKey || !strings.HasPrefix(err, "the store cannot be used: ") {
		t.Fatalf("a store that is not there: %q %q", out, err)
	}
	delete(r.env, "GODEPOT_BLOBGATE_STORE")
	r.env["GODEPOT_RQLITE_URL"] = "http://127.0.0.1:1"
	if out, err := r.validate(nil); out != vSettings || !strings.HasPrefix(err, "the database does not answer: ") {
		t.Fatalf("a database that is down: %q %q", out, err)
	}
	r.env["GODEPOT_RQLITE_URL"] = os.Getenv("GODEPOT_RQLITE_URL")
	r.env["GODEPOT_TLS_CERT_FILE"], r.env["GODEPOT_TLS_KEY_FILE"] = filepath.Join(r.dir, "no.crt"), filepath.Join(r.dir, "no.key")
	if out, err := r.validate(nil); out != vSettings || !strings.HasPrefix(err, "the TLS certificate and key") {
		t.Fatalf("a certificate that is not there: %q %q", out, err)
	}
}

func TestValidateUsersFile(t *testing.T) {
	r := newValidateRig(t)
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "seal.key")
	r.env["GODEPOT_USERS_FILE"] = r.file("users.yaml", "users:\n  zz-one: {robot: true}\n  zz-two:\n    robot: true\n")
	head := vSettings + vDatabase
	if out, err := r.validate(nil); out != head+"users file: ok (2 accounts, 0 groups)\n"+vStored+vNoKey+vStore || err != "" {
		t.Fatalf("a good file: %q %q", out, err)
	}
	// a name that the database holds as an account of another source is refused
	if err := newApp(r.config(), io.Discard, io.Discard).auth.CreateAccount(r.ctx, "zz-two", "robot", false); err != nil {
		t.Fatal(err)
	}
	if out, err := r.validate(nil); out != head || !strings.HasPrefix(err, r.env["GODEPOT_USERS_FILE"]+": ") || !strings.Contains(err, "[zz-two]") {
		t.Fatalf("an account that another source holds: %q %q", out, err)
	}
	r.exec("DELETE FROM accounts WHERE name = 'zz-two'")
	r.env["GODEPOT_USERS_FILE"] = r.file("bad.yaml", "users: [")
	if out, err := r.validate(nil); out != head || !strings.HasPrefix(err, r.env["GODEPOT_USERS_FILE"]+": ") {
		t.Fatalf("a file that is not YAML: %q %q", out, err)
	}
	r.env["GODEPOT_USERS_FILE"] = filepath.Join(r.dir, "none.yaml")
	if out, err := r.validate(nil); out != head || !strings.HasPrefix(err, "GODEPOT_USERS_FILE: ") {
		t.Fatalf("a file that is not there: %q %q", out, err)
	}
}

func TestValidateStoredSettings(t *testing.T) {
	r := newValidateRig(t)
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "seal.key")
	head := vSettings + vDatabase
	put := func(body string) {
		r.exec("DELETE FROM config")
		r.exec(`INSERT INTO config (kind, name, body, set_by, set_at) VALUES ('repository', 'zz', '` + body + `', 'zz', 1)`)
	}
	put(`{"name":"zz","format":"raw","kind":"hosted"}`)
	if out, err := r.validate(nil); out != head+"settings of the database: ok (1 repositories, 0 rights)\n"+vNoKey+vStore || err != "" {
		t.Fatalf("a good row: %q %q", out, err)
	}
	put(`not json`)
	if out, err := r.validate(nil); out != head || !strings.HasPrefix(err, "the settings: ") {
		t.Fatalf("a row that cannot be read: %q %q", out, err)
	}
	put(`{"name":"zz","format":"nonsense","kind":"hosted"}`)
	if out, err := r.validate(nil); out != head || !strings.HasPrefix(err, "the settings: ") {
		t.Fatalf("settings that are not right: %q %q", out, err)
	}
	// a database that was never migrated has no table of them yet
	r.exec("ALTER TABLE config RENAME TO config_zz")
	defer r.exec("ALTER TABLE config_zz RENAME TO config")
	if out, err := r.validate(nil); out != head+"settings of the database: none yet (migrate or serve makes the tables)\n"+vNoKey+vStore || err != "" {
		t.Fatalf("no table: %q %q", out, err)
	}
}

func TestValidateSeal(t *testing.T) {
	r := newValidateRig(t)
	head := vSettings + vDatabase + vStored
	r.env["GODEPOT_SEAL_KEY_FILE"] = ""
	if out, err := r.validate(nil); out != head || err != errNoSealKey.Error() {
		t.Fatalf("no key file: %q %q", out, err)
	}
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "seal.key")
	if out, err := r.validate(func(a *app) { a.cfg.SealMode = "hsmgate-rows" }); out != head || !strings.HasPrefix(err, "hsmgate is not set") {
		t.Fatalf("the mode of rows without hsmgate: %q %q", out, err)
	}
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "dir", "seal.key")
	if err := os.Mkdir(filepath.Join(r.dir, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.env["GODEPOT_SEAL_KEY_FILE"], []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := r.validate(nil); out != head || !strings.HasPrefix(err, "the seal key: ") {
		t.Fatalf("a key file that is not a key: %q %q", out, err)
	}
}

func TestValidateTheSealedSecretOfTheTenant(t *testing.T) {
	r := newValidateRig(t)
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "seal.key")
	head := vSettings + vDatabase + vStored + vNoKey
	sealed := func(opened bool) func(*app) {
		return func(a *app) {
			a.cfg.SecretSealed = "a-ciphertext"
			a.tenantOpened = opened
		}
	}
	if out, err := r.validate(sealed(true)); out != head+"blobgate secret: sealed by hsmgate, and opened\n"+vStore || err != "" {
		t.Fatalf("opened: %q %q", out, err)
	}
	if out, err := r.validate(sealed(false)); out != head || !strings.HasPrefix(err, "hsmgate is not set") {
		t.Fatalf("not opened, no hsmgate: %q %q", out, err)
	}
}

// validate tries hsmgate once, as a command that a person runs: it does not wait for it as a start does.
func TestValidateDoesNotWaitForHsmgate(t *testing.T) {
	r := newValidateRig(t)
	r.env["GODEPOT_SEAL_KEY_FILE"] = filepath.Join(r.dir, "seal.key")
	h := newHsmgateStandIn(t)
	h.setup(t)
	for _, k := range []string{"GODEPOT_HSMGATE_URL", "GODEPOT_HSMGATE_KEY", "GODEPOT_HSMGATE_CERT", "GODEPOT_HSMGATE_KEYFILE"} {
		r.env[k] = os.Getenv(k)
	}
	h.setDown(true)
	out, err := r.validate(func(a *app) {
		a.cfg.SecretSealed = "vault:v1:abc"
		a.hsmWait = time.Millisecond // a start would try again until this has passed, and say so
	})
	if out != vSettings+vDatabase+vStored+vNoKey || !strings.HasPrefix(err, "GODEPOT_BLOBGATE_SECRET_SEALED: ") || strings.Contains(err, "waited up to") {
		t.Fatalf("hsmgate that is down: %q %q", out, err)
	}
}
