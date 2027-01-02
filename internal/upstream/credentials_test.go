package upstream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/settings"
)

// The credentials of an upstream come from the variable or from the file of NAME_FILE, and a new one in the file makes a new client.
// filesRun is what the steps of TestCredentialsFromFiles share: the file of the secret, the pool, the repository and the client last made.
type filesRun struct {
	t    *testing.T
	file string
	pool *Pool
	repo *settings.Repo
	a    *Client
}

func TestCredentialsFromFiles(t *testing.T) {
	f := &filesRun{t: t, file: filepath.Join(t.TempDir(), "secret")}
	t.Setenv("TEST_UP_PASSWORD_FILE", f.file)
	t.Setenv("TEST_UP_TOKEN", "a-token")
	f.pool = &Pool{}
	f.repo = &settings.Repo{Name: "hub", Upstream: &settings.Upstream{URL: "https://upstream.example", Username: "bot", PasswordEnv: "TEST_UP_PASSWORD"}}
	f.firstPassword()
	f.newPasswordMakesNewClient()
	f.errors()
	f.token()
}

func (f *filesRun) write(s string) {
	if err := os.WriteFile(f.file, []byte(s), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *filesRun) firstPassword() {
	t := f.t
	f.write("first\n")
	a, err := f.pool.Client(f.repo)
	if err != nil || a.user != "bot" || a.pass != "first" {
		t.Fatal(a, err)
	}
	f.a = a
	if b, err := f.pool.Client(f.repo); err != nil || b != a {
		t.Fatal("a new client for the same password", err)
	}
}

func (f *filesRun) newPasswordMakesNewClient() {
	f.write("second\n")
	b, err := f.pool.Client(f.repo)
	if err != nil || b == f.a || b.pass != "second" {
		f.t.Fatal("the new password of the file was not taken", err)
	}
}

func (f *filesRun) errors() {
	t := f.t
	// in this order: each case builds on the one before
	for _, c := range []struct {
		want   string
		change func()
	}{
		{"is not set", func() { f.write("\n") }},
		{"password_env", func() { _ = os.Remove(f.file) }},
		{"both set", func() { t.Setenv("TEST_UP_PASSWORD", "x") }},
	} {
		c.change()
		if _, err := f.pool.Client(f.repo); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("want an error with %q: %v", c.want, err)
		}
	}
}

func (f *filesRun) token() {
	c, err := f.pool.Client(&settings.Repo{Name: "other", Upstream: &settings.Upstream{URL: "https://upstream.example", TokenEnv: "TEST_UP_TOKEN"}})
	if err != nil || c.token != "a-token" || c.pass != "" {
		f.t.Fatal(c, err)
	}
}

// A request that waits for the rate of a client goes on after the client was replaced.
func TestAReplacedClientStillTicks(t *testing.T) {
	c, err := New("hub", settings.Upstream{URL: "https://upstream.example", MaxPerSecond: 100}, nil, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	select {
	case <-c.tick.C:
	case <-time.After(5 * time.Second):
		t.Fatal("a request would wait for ever")
	}
}

type fakeSecrets struct {
	values map[string]string
	asked  int
	err    error
}

func (f *fakeSecrets) Get(_ context.Context, name string) (string, bool, error) {
	f.asked++
	v, ok := f.values[name]
	return v, ok, f.err
}

// With no variable in the settings the credential is the one kept in the database: read again after storedFor, or at once when it was changed here.
func TestCredentialsFromTheDatabase(t *testing.T) {
	c := &credRun{t: t, db: &fakeSecrets{values: map[string]string{}}, now: time.Unix(1_800_000_000, 0)}
	c.pool = &Pool{Secrets: c.db, Now: func() time.Time { return c.now }}
	c.user = &settings.Repo{Name: "hub", Upstream: &settings.Upstream{URL: "https://upstream.example", Username: "bot"}}
	c.anon = &settings.Repo{Name: "open", Upstream: &settings.Upstream{URL: "https://upstream.example"}}
	c.noPassword()
	c.passwordIsTaken()
	c.newPasswordAfterTheTime()
	c.databaseIsGone()
}

// credRun is what the steps of TestCredentialsFromTheDatabase share: the pool, its clock, the two repositories and the client last made for the user.
type credRun struct {
	t    *testing.T
	db   *fakeSecrets
	now  time.Time
	pool *Pool
	user *settings.Repo
	anon *settings.Repo
	c    *Client
}

func (c *credRun) noPassword() {
	t := c.t
	if _, err := c.pool.Client(c.user); err == nil || !strings.Contains(err.Error(), "PUT /api/v1/credentials/upstream/hub") {
		t.Fatal("a user with no password", err)
	}
	cl, err := c.pool.Client(c.anon)
	if err != nil || cl.user != "" || cl.pass != "" || cl.token != "" {
		t.Fatal(cl, err)
	}
}

func (c *credRun) passwordIsTaken() {
	t := c.t
	c.db.values["upstream/hub"], c.db.values["upstream/open"] = "first", "a-token"
	c.pool.Forgot("hub")
	var err error
	if c.c, err = c.pool.Client(c.user); err != nil || c.c.user != "bot" || c.c.pass != "first" || c.c.token != "" {
		t.Fatal(c.c, err)
	}
	asked := c.db.asked
	if again, err := c.pool.Client(c.user); err != nil || again != c.c || c.db.asked != asked {
		t.Fatal("the database was asked again at once", err)
	}
}

func (c *credRun) newPasswordAfterTheTime() {
	t := c.t
	c.db.values["upstream/hub"] = "second"
	c.now = c.now.Add(storedFor)
	var err error
	if c.c, err = c.pool.Client(c.user); err != nil || c.c.pass != "second" {
		t.Fatal("the new password was not taken", err)
	}
	if c.c, err = c.pool.Client(c.anon); err != nil || c.c.token != "a-token" || c.c.user != "" {
		t.Fatal(c.c, err)
	}
}

func (c *credRun) databaseIsGone() {
	c.db.err = errors.New("the database is gone")
	c.now = c.now.Add(storedFor)
	if _, err := c.pool.Client(c.user); err == nil || !strings.Contains(err.Error(), "the database is gone") {
		c.t.Fatal(err)
	}
}
