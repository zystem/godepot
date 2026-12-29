package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
)

// runEnv runs the program with the given settings only, and the given standard input.
func runEnv(env map[string]string, in string, args ...string) (int, string, string) {
	stdinWas := stdin
	stdin = strings.NewReader(in)
	defer func() { stdin = stdinWas }()
	var out, errb bytes.Buffer
	code := run(args, envOf(env), &out, &errb)
	return code, out.String(), errb.String()
}

func TestReadFlagsOfANewToken(t *testing.T) {
	f, code, ok := readFlags("new-token", []string{"ci", "-life", "2h", "-repositories", "a,b", "-paths=x/**", "-actions", "read", "-note", "n"}, io.Discard)
	if !ok || code != 0 || len(f.rest) != 1 || f.rest[0] != "ci" || f.life != 2*time.Hour || f.repos != "a,b" || f.paths != "x/**" || f.acts != "read" || f.note != "n" {
		t.Fatalf("%+v %d %v", f, code, ok)
	}
}

func TestReadFlagsBetweenTheNames(t *testing.T) {
	f, _, ok := readFlags("new-account", []string{"-robot", "one", "-admin", "two", "three"}, io.Discard)
	if !ok || !f.robot || !f.admin || strings.Join(f.rest, " ") != "one two three" {
		t.Fatalf("flags between the names: %+v", f)
	}
	f, _, ok = readFlags("reseal", []string{"-to", "local", "-dry-run", "-fix", "-yes"}, io.Discard)
	if !ok || f.to != "local" || !f.dry || !f.fix || !f.yes || len(f.rest) != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestReadFlagsDefaults(t *testing.T) {
	f, _, ok := readFlags("check", nil, io.Discard)
	if !ok || !reflect.DeepEqual(*f, cliFlags{}) {
		t.Fatalf("defaults: %+v", f)
	}
}

func TestReadFlagsThatAreWrong(t *testing.T) {
	var errb bytes.Buffer
	for _, args := range [][]string{{"-nope"}, {"-h"}, {"-life", "soon"}, {"x", "-life"}} {
		errb.Reset()
		if f, code, ok := readFlags("new-token", args, &errb); ok || f != nil || code != exitUsage || errb.Len() == 0 {
			t.Errorf("%q: %v %d %v %q", args, f, code, ok, errb.String())
		}
	}
	if !strings.Contains(errb.String(), "life") {
		t.Errorf("a flag with no value is told: %q", errb.String())
	}
}

// Every refusal of a wrong use, in the order the checks are made: the first that fits is told, and the code is 2.
func TestWrongUseIsRefusedInOrder(t *testing.T) {
	const usageHead = "usage: godepot <command>"
	cases := []struct {
		args []string
		want string // the start of what is told
		full string // the whole of it, when it has no usage after it
	}{
		{args: []string{"validate", "-fix"}, full: "godepot: -fix is for reconcile\n"},
		{args: []string{"validate", "-fix", "-yes"}, full: "godepot: -fix is for reconcile\n"},
		{args: []string{"migrate", "-yes"}, full: "godepot: -yes is for reset-seal-key\n"},
		{args: []string{"reset-seal-key"}, want: "godepot reset-seal-key: this removes every password kept in the database (they must be given again); stop the replicas and say -yes to do it\n"},
		{args: []string{"reset-seal-key", "-fix"}, full: "godepot: -fix is for reconcile\n"},
		{args: []string{"reset-seal-key", "extra", "-yes", "-to=local"}, full: "godepot: -to and -dry-run are for reseal\n"},
		{args: []string{"validate", "-fix", "-to=local"}, full: "godepot: -fix is for reconcile\n"},
		{args: []string{"validate", "-to=local"}, full: "godepot: -to and -dry-run are for reseal\n"},
		{args: []string{"validate", "-dry-run"}, full: "godepot: -to and -dry-run are for reseal\n"},
		{args: []string{"reseal", "-dry-run"}, full: "godepot reseal: -dry-run goes with -to hsmgate-rows or -to local\n"},
		{args: []string{"reseal", "-dry-run", "file"}, full: "godepot reseal: -dry-run goes with -to hsmgate-rows or -to local\n"},
		{args: []string{"reseal", "-to=other", "file"}, full: "godepot reseal: -to is hsmgate-rows or local\n"},
		{args: []string{"reseal"}, want: "godepot: reseal takes the path of the new key file, or -to hsmgate-rows|local and no path\n\n" + usageHead},
		{args: []string{"reseal", "a", "b"}, want: "godepot: reseal takes the path of the new key file, or -to hsmgate-rows|local and no path\n\n" + usageHead},
		{args: []string{"reseal", "-to=local", "a"}, want: "godepot: reseal takes the path of the new key file, or -to hsmgate-rows|local and no path\n\n" + usageHead},
		{args: []string{"reseal", "-to", "hsmgate-rows", "-dry-run", "a"}, want: "godepot: reseal takes the path of the new key file"},
		{args: []string{"validate", "extra"}, full: "godepot: validate takes no arguments (it has \"extra\")\n"},
		{args: []string{"serve", "a", "b"}, full: "godepot: serve takes no arguments (it has \"a\")\n"},
		{args: []string{"reconcile", "-fix", "x"}, full: "godepot: reconcile takes no arguments (it has \"x\")\n"},
		{args: []string{"new-account"}, want: "godepot: new-account takes the name of one account\n\n" + usageHead},
		{args: []string{"new-account", "a", "b"}, want: "godepot: new-account takes the name of one account\n\n" + usageHead},
		{args: []string{"new-token"}, want: "godepot: new-token takes the name of one account\n\n" + usageHead},
		{args: []string{"new-token", "a", "b"}, want: "godepot: new-token takes the name of one account\n\n" + usageHead},
		{args: []string{"set-password"}, want: "godepot: set-password takes the name of one account\n\n" + usageHead},
		{args: []string{"set-password", "a", "b"}, want: "godepot: set-password takes the name of one account\n\n" + usageHead},
	}
	for _, c := range cases {
		code, out, errs := runEnv(nil, "", c.args...) // no settings: a use that is wrong is told before the settings are read
		if code != exitUsage || out != "" {
			t.Errorf("%q: code %d, out %q", c.args, code, out)
		}
		if c.full != "" && errs != c.full {
			t.Errorf("%q: told %q, want %q", c.args, errs, c.full)
		}
		if c.want != "" && !strings.HasPrefix(errs, c.want) {
			t.Errorf("%q: told %q, want it to start with %q", c.args, errs, c.want)
		}
	}
}

// A use that is right goes on to the settings, whatever the command.
func TestRightUseGoesToTheSettings(t *testing.T) {
	for _, args := range [][]string{
		{"serve"}, {"validate"}, {"migrate"}, {"check"}, {"reconcile"}, {"reconcile", "-fix"}, {"verify"}, {"new-account", "a"}, {"new-account", "-robot", "-admin", "a"},
		{"new-token", "a", "-life", "1h"}, {"set-password", "a"}, {"reseal", "file"}, {"reseal", "-to=local"}, {"reseal", "-to", "hsmgate-rows", "-dry-run"}, {"reset-seal-key", "-yes"},
	} {
		code, out, errs := runEnv(nil, "secret-password-1\n", args...)
		if code != exitFailed || out != "" || !strings.HasPrefix(errs, "godepot: the settings are not right:\n  GODEPOT_RQLITE_URL is required") {
			t.Errorf("%q: %d %q %q", args, code, out, errs)
		}
	}
}

// runWant is what a run must give: the code, and the output and the told text each exactly, or by its start (Pre) or a part of it (Has).
type runWant struct {
	code                 int
	out, outPre          string
	errs, errPre, errHas string
}

// runResult is what a run gave.
type runResult struct {
	code      int
	out, errs string
}

func (w runWant) check(t *testing.T, label string, got runResult) {
	t.Helper()
	code, out, errs := got.code, got.out, got.errs
	if code != w.code {
		t.Errorf("%s: code %d, want %d (out %q, told %q)", label, code, w.code, out, errs)
	}
	if (w.outPre != "" && !strings.HasPrefix(out, w.outPre)) || (w.outPre == "" && out != w.out) {
		t.Errorf("%s: out %q, want %q%q", label, out, w.out, w.outPre)
	}
	switch {
	case w.errPre != "" && !strings.HasPrefix(errs, w.errPre):
		t.Errorf("%s: told %q, want it to start with %q", label, errs, w.errPre)
	case w.errHas != "" && !strings.Contains(errs, w.errHas):
		t.Errorf("%s: told %q, want it to have %q", label, errs, w.errHas)
	case w.errPre == "" && w.errHas == "" && errs != w.errs:
		t.Errorf("%s: told %q, want %q", label, errs, w.errs)
	}
}

// What needs no settings and no database is done before them, and a word that is no command is refused.
func TestCommandsThatNeedNoSettings(t *testing.T) {
	cases := []struct {
		args []string
		in   string
		want runWant
	}{
		{args: []string{"version"}, want: runWant{out: "godepot dev\n"}},
		{args: []string{"-version"}, want: runWant{out: "godepot dev\n"}},
		{args: []string{"--version"}, want: runWant{out: "godepot dev\n"}},
		{args: []string{"help"}, want: runWant{out: usage}},
		{args: []string{"-h"}, want: runWant{out: usage}},
		{args: []string{"--help"}, want: runWant{out: usage}},
		{args: []string{"hash-password"}, want: runWant{code: exitUsage, errHas: "the password is the first line of the standard input"}},
		{args: []string{"hash-password"}, in: "a-good-password-1\n", want: runWant{outPre: "pbkdf2-sha256$"}},
		{args: []string{"hash-password", "x"}, in: "a-good-password-1\n", want: runWant{code: exitUsage, errPre: "godepot hash-password takes no arguments"}},
		{args: []string{"seal-blobgate-secret", "x"}, want: runWant{code: exitUsage, errPre: "godepot seal-blobgate-secret takes no arguments"}},
		{args: []string{"push"}, want: runWant{code: exitUsage, errPre: "godepot: no command \"push\"\n\nusage:"}},
		{args: []string{""}, want: runWant{code: exitUsage, errPre: "godepot: no command \"\"\n\nusage:"}},
		{args: []string{"Validate"}, want: runWant{code: exitUsage, errPre: "godepot: no command \"Validate\"\n\nusage:"}},
		{args: []string{"-fix"}, want: runWant{code: exitUsage, errPre: "godepot: no command \"-fix\"\n\nusage:"}},
		{args: nil, want: runWant{code: exitUsage, errs: usage}},
	}
	for _, c := range cases {
		code, out, errs := runEnv(nil, c.in, c.args...)
		c.want.check(t, strings.Join(c.args, " "), runResult{code, out, errs})
	}
}

// A database that cannot be asked stops each command that needs it, with an error and no output: command gives the error, and run tells it by the name of the command. The context is already ended, so
// the wait for the database (two minutes) does not start.
func TestACommandWithNoDatabaseGivesAnError(t *testing.T) {
	cfg, err := loadConfig(envOf(map[string]string{"GODEPOT_RQLITE_URL": "http://127.0.0.1:1", "GODEPOT_BLOBGATE_URL": "http://127.0.0.1:1", "GODEPOT_BLOBGATE_TENANT": "t", "GODEPOT_BLOBGATE_SECRET": "a-secret-of-16-chars", "GODEPOT_SEAL_KEY_FILE": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, v := range [][]string{
		{"migrate"}, {"new-account", "a"}, {"new-token", "a", "-life", "1h"}, {"reseal", "file"}, {"reseal", "-to=local"}, {"reset-seal-key", "-yes"}, {"reconcile"}, {"verify"}, {"check"},
	} {
		f, _, ok := readFlags(v[0], v[1:], io.Discard)
		if !ok {
			t.Fatalf("%q", v)
		}
		var out, errb bytes.Buffer
		code, err := newApp(cfg, &out, &errb).command(ctx, v[0], f)
		if err == nil || code != 0 || out.Len() != 0 {
			t.Errorf("%q: %d %v %q", v, code, err, out.String())
		}
	}
	stdinWas := stdin
	stdin = strings.NewReader("a-good-password-1\n")
	defer func() { stdin = stdinWas }()
	f, _, _ := readFlags("set-password", []string{"a"}, io.Discard)
	var out, errb bytes.Buffer
	if code, err := newApp(cfg, &out, &errb).command(ctx, "set-password", f); err == nil || code != 0 || out.Len() != 0 {
		t.Errorf("set-password: %d %v %q", code, err, out.String())
	}
	stdin = strings.NewReader("")
	if code, err := newApp(cfg, &out, &errb).command(ctx, "set-password", f); err != nil || code != exitUsage || out.Len() != 0 || errb.String() != "godepot set-password: the password is the first line of the standard input\n" {
		t.Errorf("set-password with no input is told before the database is asked: %d %v %q %q", code, err, out.String(), errb.String())
	}
}

// cliRig is the stand with no account of these tests, and the settings as a program has them.
type cliRig struct {
	t   *testing.T
	ctx context.Context
	db  *meta.Rqlite
	cfg *Config
}

func newCliRig(t *testing.T) *cliRig {
	t.Helper()
	standEnv(t)
	if code, _, errs := runCmd("migrate"); code != 0 {
		t.Fatal(errs)
	}
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	r := &cliRig{t: t, ctx: context.Background(), db: meta.NewRqlite(os.Getenv("GODEPOT_RQLITE_URL")), cfg: cfg}
	r.clean()
	t.Cleanup(r.clean)
	return r
}

func (r *cliRig) clean() {
	for _, q := range []string{"DELETE FROM tokens WHERE account LIKE 'zz-cli-%'", "DELETE FROM accounts WHERE name LIKE 'zz-cli-%'", "DELETE FROM audit WHERE actor = 'cli'"} {
		if _, err := r.db.Exec(r.ctx, meta.S(q)); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *cliRig) query(sql string) string {
	r.t.Helper()
	rows, err := r.db.Query(r.ctx, meta.S(sql))
	if err != nil {
		r.t.Fatal(err)
	}
	return fmt.Sprint(rows)
}

func TestCheckAndMigrateSayWhatTheyDid(t *testing.T) {
	r := newCliRig(t)
	runWant{out: fmt.Sprintf("ok: the store %q of tenant %q can be written, linked, read in ranges, listed and deleted\n", r.cfg.Store, r.cfg.Tenant)}.check(t, "check", runEnvOS2("check"))
	runWant{out: fmt.Sprintf("the schema of the database is at version %d\n", meta.Version)}.check(t, "migrate", runEnvOS2("migrate"))
}

func TestNewAccountOfTheCommand(t *testing.T) {
	r := newCliRig(t)
	runWant{out: "account zz-cli-u (user) made\n", errHas: `"action":"account.create"`}.check(t, "user", runEnvOS2("new-account", "zz-cli-u"))
	runWant{out: "account zz-cli-r (robot) made\n", errHas: `"detail":"zz-cli-r robot"`}.check(t, "robot", runEnvOS2("new-account", "-robot", "zz-cli-r"))
	runWant{out: "account zz-cli-a (user) made\n", errHas: `"detail":"zz-cli-a user"`}.check(t, "admin", runEnvOS2("new-account", "zz-cli-a", "-admin"))
	if got := r.query("SELECT name, kind, admin FROM accounts WHERE name LIKE 'zz-cli-%' ORDER BY name"); got != "[[zz-cli-a user 1] [zz-cli-r robot 0] [zz-cli-u user 0]]" {
		t.Fatalf("accounts: %s", got)
	}
	runWant{code: exitFailed, errPre: "godepot new-account: "}.check(t, "an account that is there", runEnvOS2("new-account", "zz-cli-u"))
	if got := r.query("SELECT detail FROM audit WHERE actor = 'cli' AND action = 'account.create' ORDER BY id"); got != "[[zz-cli-u user] [zz-cli-r robot] [zz-cli-a user]]" {
		t.Fatalf("audit: %s", got)
	}
}

func TestSetPasswordOfTheCommand(t *testing.T) {
	r := newCliRig(t)
	runWant{out: "account zz-cli-u (user) made\n", errHas: "account.create"}.check(t, "new-account", runEnvOS2("new-account", "zz-cli-u"))
	runWant{out: "the password of zz-cli-u is set\n", errHas: `"action":"password.set"`}.check(t, "set", runEnvIn("a-good-password-1\n", "set-password", "zz-cli-u"))
	runWant{out: "the password of zz-cli-u is set\n", errHas: `"detail":"zz-cli-u"`}.check(t, "no end of line", runEnvIn("a-good-password-2", "set-password", "zz-cli-u"))
	if _, err := newApp(r.cfg, io.Discard, io.Discard).auth.Login(r.ctx, "zz-cli-u", "a-good-password-2"); err != nil {
		t.Fatalf("the password that was set does not log in: %v", err)
	}
	runWant{code: exitFailed, errPre: "godepot set-password: "}.check(t, "too short", runEnvIn("short\n", "set-password", "zz-cli-u"))
	runWant{code: exitUsage, errs: "godepot set-password: the password is the first line of the standard input\n"}.check(t, "no password", runEnvIn("", "set-password", "zz-cli-u"))
	runWant{code: exitFailed, errPre: "godepot set-password: "}.check(t, "no such account", runEnvIn("a-good-password-1\n", "set-password", "zz-cli-none"))
}

func TestNewTokenOfTheCommand(t *testing.T) {
	r := newCliRig(t)
	runEnvOS2("new-account", "zz-cli-u")
	got := runEnvOS2("new-token", "zz-cli-u", "-life", "1h", "-repositories", "files,x", "-paths", "a/**", "-actions", "read,write", "-note", "for a test")
	if got.code != 0 || strings.Count(got.out, "\n") != 1 || !strings.Contains(got.errs, `"action":"token.create"`) || !strings.Contains(got.errs, "token ") {
		t.Fatalf("new-token: %+v", got)
	}
	rows := r.query("SELECT scope, note FROM tokens WHERE account = 'zz-cli-u'")
	for _, want := range []string{`"repositories":["files","x"]`, `"paths":["a/**"]`, `"actions":["read","write"]`, "for a test"} {
		if !strings.Contains(rows, want) {
			t.Errorf("the token %s has no %s", rows, want)
		}
	}
	runWant{code: exitFailed, errPre: "godepot new-token: "}.check(t, "no life", runEnvOS2("new-token", "zz-cli-u", "-actions", "read"))
	runWant{code: exitFailed, errPre: "godepot new-token: "}.check(t, "no such account", runEnvOS2("new-token", "zz-cli-none", "-life", "1h", "-actions", "read", "-repositories", "files"))
}

// runEnvOS runs the program with the settings of the process (the stand), and the given standard input.
func runEnvOS(in string, args ...string) (int, string, string) {
	stdinWas := stdin
	stdin = strings.NewReader(in)
	defer func() { stdin = stdinWas }()
	return runCmd(args...)
}

// runEnvOS2 is runEnvOS with no standard input; runEnvIn gives the input first, so that the three values go to runWant.check after the label.
func runEnvOS2(args ...string) runResult {
	c, o, e := runEnvOS("", args...)
	return runResult{c, o, e}
}

func runEnvIn(in string, args ...string) runResult {
	c, o, e := runEnvOS(in, args...)
	return runResult{c, o, e}
}
