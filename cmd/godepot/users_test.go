package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/testutil"
)

// hash-password needs no setting and no database, takes the password from the standard input only, and prints a hash that a users file takes.
func TestHashPassword(t *testing.T) {
	hash := func(input string, args ...string) (int, string, string) {
		old := stdin
		stdin = strings.NewReader(input)
		defer func() { stdin = old }()
		var out, errs bytes.Buffer
		code := run(append([]string{"hash-password"}, args...), func(string) string { return "" }, &out, &errs)
		return code, out.String(), errs.String()
	}
	const pw = "correct horse battery"
	code, out, errs := hash(pw + "\nsecond line\n")
	h := strings.TrimSpace(out)
	if code != 0 || errs != "" || !auth.CheckPassword(h, pw) || strings.Contains(out, pw) {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	if _, err := settings.ParseUsers(strings.NewReader("users:\n  alice:\n    password_hash: '" + h + "'\n")); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := hash("short\n"); code != exitFailed || out != "" || errs == "" {
		t.Fatalf("a short password: %d %q %q", code, out, errs)
	}
	if code, _, _ := hash(""); code != exitUsage {
		t.Fatalf("no password: %d", code)
	}
	if code, out, errs := hash("", pw); code != exitUsage || strings.Contains(out+errs, pw) {
		t.Fatalf("a password as an argument: %d %q", code, errs)
	}
}

// The users file through the program: its people log in, have its rights and cannot be changed by calls; a change of the file is taken; who leaves it loses their tokens.
func TestUsersFileThroughTheProgram(t *testing.T) {
	standEnv(t)
	u := &usersRun{t: t}
	u.prepare()
	u.makeTokens()
	u.startServing()
	u.peopleLogIn()
	u.callsCannotChangeThem()
	u.theFileChanges()
	u.aTakenNameStopsTheCommands()
}

// usersRun is what the steps of TestUsersFileThroughTheProgram share: the users file, the password and the tokens.
type usersRun struct {
	t     *testing.T
	file  string
	alice string
	robot string
	admin string
	login string
}

const usersPW = "correct horse battery"

func (u *usersRun) write(text string) {
	u.t.Helper()
	if err := os.WriteFile(u.file, []byte(text), 0o600); err != nil {
		u.t.Fatal(err)
	}
}

func (u *usersRun) prepare() {
	t := u.t
	ctx := context.Background()
	if err := testutil.Reset(ctx, mustDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testutil.Reset(context.Background(), mustDB(t)) })
	h, err := bcrypt.GenerateFromPassword([]byte(usersPW), 10)
	if err != nil {
		t.Fatal(err)
	}
	u.file = filepath.Join(t.TempDir(), "users.yaml")
	u.alice = "users:\n  alice:\n    password_hash: '" + string(h) + "'\n    rights: [{repositories: [files], actions: [read, write]}]\n"
	u.write(u.alice + "  ci-build: {robot: true}\n")
	t.Setenv("GODEPOT_USERS_FILE", u.file)
	putSettings(t, `{"repositories": [{"name": "files", "format": "raw", "kind": "hosted"}], "grants": [{"account": "bob", "repositories": ["files"], "actions": ["read"]}]}`, nil)
}

func (u *usersRun) makeTokens() {
	t := u.t
	if code, out, errs := runCmd("validate"); code != 0 || !strings.Contains(out, "users file: ok (2 accounts, 0 groups)\n") {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	// a token for an account of the file, with no other step: the command reads the file
	code, out, errs := runCmd("new-token", "ci-build", "-life", "1h", "-repositories", "files", "-actions", "read")
	u.robot = strings.TrimSpace(out)
	if code != 0 {
		t.Fatalf("new-token: %d %q", code, errs)
	}
	if code, _, errs := runCmd("set-password", "alice"); code == 0 {
		t.Fatalf("set-password of an account of the file: %d %q", code, errs)
	}
	if code, _, errs := runCmd("new-account", "root", "-admin"); code != 0 {
		t.Fatalf("new-account: %q", errs)
	}
	code, out, _ = runCmd("new-token", "root", "-life", "1h", "-repositories", "*", "-actions", "admin")
	u.admin = strings.TrimSpace(out)
	if code != 0 {
		t.Fatal("no admin token")
	}
}

func (u *usersRun) startServing() {
	t := u.t
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18175, 0
	a := newApp(cfg, os.Stdout, &bytes.Buffer{})
	sctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.serve(sctx) }()
	t.Cleanup(func() {
		stop()
		ended(t, done)
	})
}

func (u *usersRun) call(method, path, auth, body string) (int, string) {
	t := u.t
	t.Helper()
	var last error
	for range 100 {
		req, _ := http.NewRequest(method, "http://127.0.0.1:18175"+path, strings.NewReader(body))
		switch {
		case auth == "alice":
			req.SetBasicAuth("alice", usersPW)
		case auth != "":
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(b)
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal(last)
	return 0, ""
}

func (u *usersRun) want(code int, method, path, auth, body string) string {
	u.t.Helper()
	c, b := u.call(method, path, auth, body)
	if c != code {
		u.t.Fatalf("%s %s: %d %s, want %d", method, path, c, b, code)
	}
	return b
}

func (u *usersRun) wait(code int, method, path, auth string) {
	u.t.Helper()
	var c int
	var b string
	for range 60 {
		if c, b = u.call(method, path, auth, ""); c == code {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	u.t.Fatalf("%s %s: still %d %s", method, path, c, b)
}

func (u *usersRun) peopleLogIn() {
	t := u.t
	u.want(201, "PUT", "/repository/files/a.txt", "alice", "x")
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(u.want(201, "POST", "/api/v1/login", "", `{"account":"alice","password":"`+usersPW+`"}`)), &login); err != nil {
		t.Fatal(err)
	}
	u.login = login.Token
	u.want(401, "POST", "/api/v1/login", "", `{"account":"alice","password":"not this password"}`)
	u.want(403, "GET", "/repository/files/a.txt", u.robot, "") // a token that asks to read, and an account with no right yet
	if b := u.want(200, "GET", "/api/v1/rights", u.admin, ""); !strings.Contains(b, `"account":"alice","source":"file"`) || !strings.Contains(b, `"account":"bob"`) {
		t.Fatalf("rights: %s", b)
	}
	if b := u.want(200, "GET", "/api/v1/accounts", u.admin, ""); !strings.Contains(b, `"source":"file"`) {
		t.Fatalf("accounts: %s", b)
	}
}

func (u *usersRun) callsCannotChangeThem() {
	right := `{"rights":[{"repositories":["*"],"actions":["read"]}]}`
	u.want(409, "PUT", "/api/v1/accounts/alice/rights", u.admin, right)
	u.want(409, "DELETE", "/api/v1/accounts/ci-build/rights", u.admin, "")
	u.want(409, "POST", "/api/v1/accounts/alice/disable", u.admin, "")
	u.want(409, "PUT", "/api/v1/accounts/alice/password", u.admin, `{"password":"another long password"}`)
	u.want(409, "POST", "/api/v1/password", "", `{"account":"alice","password":"`+usersPW+`","new_password":"another long password"}`)
	u.want(200, "PUT", "/api/v1/accounts/bob/rights", u.admin, right)
}

func (u *usersRun) theFileChanges() {
	// the robot gets a right and alice leaves
	u.write("users:\n  ci-build:\n    robot: true\n    rights: [{repositories: [files], actions: [read]}]\n")
	u.wait(200, "GET", "/repository/files/a.txt", u.robot)
	u.wait(401, "GET", "/repository/files/a.txt", u.login) // who left the file can do nothing, not with a token either
	// a file that is not right changes nothing
	u.write("users: [")
	time.Sleep(3 * time.Second)
	u.want(200, "GET", "/repository/files/a.txt", u.robot, "")
	// back again, with the same account
	u.write(u.alice)
	u.wait(200, "GET", "/repository/files/a.txt", u.login) // the token was only held back
	u.want(200, "GET", "/repository/files/a.txt", "alice", "")
	u.wait(401, "GET", "/repository/files/a.txt", u.robot) // left the file: the token is held back
}

// aTakenNameStopsTheCommands: a name that another account has stops the commands.
func (u *usersRun) aTakenNameStopsTheCommands() {
	t := u.t
	u.write("users:\n  root: {}\n")
	if code, _, errs := runCmd("validate"); code != exitFailed || !strings.Contains(errs, "exists already") {
		t.Fatalf("validate with a taken name: %d %q", code, errs)
	}
	if code, _, errs := runCmd("migrate"); code != exitFailed || !strings.Contains(errs, "[root]") {
		t.Fatalf("migrate with a taken name: %d %q", code, errs)
	}
}
