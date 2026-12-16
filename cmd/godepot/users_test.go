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
	ctx := context.Background()
	if err := testutil.Reset(ctx, mustDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testutil.Reset(context.Background(), mustDB(t)) })
	const pw = "correct horse battery"
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 10)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "users.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	alice := "users:\n  alice:\n    password_hash: '" + string(h) + "'\n    rights: [{repositories: [files], actions: [read, write]}]\n"
	write(alice + "  ci-build: {robot: true}\n")
	t.Setenv("GODEPOT_USERS_FILE", file)
	putSettings(t, `{"repositories": [{"name": "files", "format": "raw", "kind": "hosted"}], "grants": [{"account": "bob", "repositories": ["files"], "actions": ["read"]}]}`, nil)

	if code, out, errs := runCmd("validate"); code != 0 || !strings.Contains(out, "users file: ok (2 accounts, 0 groups)\n") {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	// a token for an account of the file, with no other step: the command reads the file
	code, out, errs := runCmd("new-token", "ci-build", "-life", "1h", "-repositories", "files", "-actions", "read")
	robot := strings.TrimSpace(out)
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
	admin := strings.TrimSpace(out)
	if code != 0 {
		t.Fatal("no admin token")
	}

	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18175, 0
	a := newApp(cfg, os.Stdout, &bytes.Buffer{})
	sctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- a.serve(sctx) }()
	defer func() {
		stop()
		ended(t, done)
	}()
	call := func(method, path, auth, body string) (int, string) {
		t.Helper()
		var last error
		for range 100 {
			req, _ := http.NewRequest(method, "http://127.0.0.1:18175"+path, strings.NewReader(body))
			switch {
			case auth == "alice":
				req.SetBasicAuth("alice", pw)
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
	want := func(code int, method, path, auth, body string) string {
		t.Helper()
		c, b := call(method, path, auth, body)
		if c != code {
			t.Fatalf("%s %s: %d %s, want %d", method, path, c, b, code)
		}
		return b
	}
	want(201, "PUT", "/repository/files/a.txt", "alice", "x")
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(want(201, "POST", "/api/v1/login", "", `{"account":"alice","password":"`+pw+`"}`)), &login); err != nil {
		t.Fatal(err)
	}
	want(401, "POST", "/api/v1/login", "", `{"account":"alice","password":"not this password"}`)
	want(403, "GET", "/repository/files/a.txt", robot, "") // a token that asks to read, and an account with no right yet
	if b := want(200, "GET", "/api/v1/rights", admin, ""); !strings.Contains(b, `"account":"alice","source":"file"`) || !strings.Contains(b, `"account":"bob"`) {
		t.Fatalf("rights: %s", b)
	}
	if b := want(200, "GET", "/api/v1/accounts", admin, ""); !strings.Contains(b, `"source":"file"`) {
		t.Fatalf("accounts: %s", b)
	}
	right := `{"rights":[{"repositories":["*"],"actions":["read"]}]}`
	want(409, "PUT", "/api/v1/accounts/alice/rights", admin, right)
	want(409, "DELETE", "/api/v1/accounts/ci-build/rights", admin, "")
	want(409, "POST", "/api/v1/accounts/alice/disable", admin, "")
	want(409, "PUT", "/api/v1/accounts/alice/password", admin, `{"password":"another long password"}`)
	want(409, "POST", "/api/v1/password", "", `{"account":"alice","password":"`+pw+`","new_password":"another long password"}`)
	want(200, "PUT", "/api/v1/accounts/bob/rights", admin, right)

	wait := func(code int, method, path, auth string) {
		t.Helper()
		var c int
		var b string
		for range 60 {
			if c, b = call(method, path, auth, ""); c == code {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s %s: still %d %s", method, path, c, b)
	}
	// the robot gets a right and alice leaves
	write("users:\n  ci-build:\n    robot: true\n    rights: [{repositories: [files], actions: [read]}]\n")
	wait(200, "GET", "/repository/files/a.txt", robot)
	wait(401, "GET", "/repository/files/a.txt", login.Token) // who left the file can do nothing, not with a token either
	// a file that is not right changes nothing
	write("users: [")
	time.Sleep(3 * time.Second)
	want(200, "GET", "/repository/files/a.txt", robot, "")
	// back again, with the same account
	write(alice)
	wait(200, "GET", "/repository/files/a.txt", login.Token) // the token was only held back
	want(200, "GET", "/repository/files/a.txt", "alice", "")
	wait(401, "GET", "/repository/files/a.txt", robot) // left the file: the token is held back

	// a name that another account has stops the commands
	write("users:\n  root: {}\n")
	if code, _, errs := runCmd("validate"); code != exitFailed || !strings.Contains(errs, "exists already") {
		t.Fatalf("validate with a taken name: %d %q", code, errs)
	}
	if code, _, errs := runCmd("migrate"); code != exitFailed || !strings.Contains(errs, "[root]") {
		t.Fatalf("migrate with a taken name: %d %q", code, errs)
	}
}
