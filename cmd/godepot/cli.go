package main

import (
	"bufio"
	"context"
	"flag"
	"io"
	"strings"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/seal"
)

// plainCommand runs a command that needs no settings and no database, or refuses a name that is no command. done is false for a command that goes on.
func plainCommand(cmd string, args []string, env func(string) string, stdout, stderr io.Writer) (code int, done bool) {
	switch cmd {
	case "version", "-version", "--version":
		fprintln(stdout, "godepot", version)
		return 0, true
	case "help", "-h", "--help":
		fprint(stdout, usage)
		return 0, true
	case "hash-password": // needs no setting and no database: it can be run anywhere
		return hashPassword(args, stdin, stdout, stderr), true
	case "seal-blobgate-secret": // needs only the settings of hsmgate and the tenant: no database, no blobgate
		return sealBlobgateSecret(args, env, stdin, stdout, stderr), true
	case "serve", "validate", "migrate", "check", "reconcile", "verify", "new-account", "new-token", "set-password", "reseal", "reset-seal-key":
		return 0, false
	}
	fprintf(stderr, "godepot: no command %q\n\n%s", cmd, usage)
	return exitUsage, true
}

// cliFlags are the flags of the commands, and the words that are not flags.
type cliFlags struct {
	fix, robot, admin, yes, dry bool
	life                        time.Duration
	repos, paths, acts, note    string
	to                          string
	rest                        []string
}

// readFlags reads the flags of a command; they may follow the name, as in `new-account ci-build -robot`. ok is false when the command must stop with code (-h, or a flag that is wrong).
func readFlags(cmd string, args []string, stderr io.Writer) (f *cliFlags, code int, ok bool) {
	f = &cliFlags{}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&f.fix, "fix", false, "reconcile: remove the keys that nothing names (without it nothing is removed)")
	fs.BoolVar(&f.robot, "robot", false, "new-account: a robot (an account for a program), not a user")
	fs.BoolVar(&f.admin, "admin", false, "new-account: an admin account (every action on every repository; its tokens still have their own scope)")
	fs.DurationVar(&f.life, "life", 0, "new-token: how long the token lives, like 720h (required; at most the token_max_days of the server)")
	fs.StringVar(&f.repos, "repositories", "", "new-token: the repositories (or patterns) the token is for, separated by commas")
	fs.StringVar(&f.paths, "paths", "", "new-token: the paths (patterns) the token is for, separated by commas; none is every path")
	fs.StringVar(&f.acts, "actions", "", "new-token: what the token may do: read, write, delete, promote, admin, separated by commas")
	fs.StringVar(&f.note, "note", "", "new-token: a note for the list of tokens")
	fs.BoolVar(&f.yes, "yes", false, "reset-seal-key: do it (without it nothing is removed)")
	fs.StringVar(&f.to, "to", "", "reseal: move the passwords to the mode hsmgate-rows or local, instead of to the key of another file")
	fs.BoolVar(&f.dry, "dry-run", false, "reseal -to: open and seal every password to try it, and write nothing")
	for {
		if err := fs.Parse(args); err != nil {
			return nil, exitUsage, false
		}
		if fs.NArg() == 0 {
			return f, 0, true
		}
		f.rest = append(f.rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// fits checks that the flags and the words go with the command, in this order; the first that does not is told and ends it with the code of a wrong use.
func (f *cliFlags) fits(cmd string, stderr io.Writer) (int, bool) {
	for _, check := range []func(string, io.Writer) bool{f.flagsFit, f.resealFit, f.argsFit, f.nameFit} {
		if !check(cmd, stderr) {
			return exitUsage, false
		}
	}
	return 0, true
}

func (f *cliFlags) flagsFit(cmd string, stderr io.Writer) bool {
	switch {
	case f.fix && cmd != "reconcile":
		fprintln(stderr, "godepot: -fix is for reconcile")
	case f.yes && cmd != "reset-seal-key":
		fprintln(stderr, "godepot: -yes is for reset-seal-key")
	case cmd == "reset-seal-key" && !f.yes:
		fprintln(stderr, "godepot reset-seal-key: this removes every password kept in the database (they must be given again); stop the replicas and say -yes to do it")
	default:
		return true
	}
	return false
}

func (f *cliFlags) resealFit(cmd string, stderr io.Writer) bool {
	switch {
	case (f.to != "" || f.dry) && cmd != "reseal":
		fprintln(stderr, "godepot: -to and -dry-run are for reseal")
	case f.dry && f.to == "":
		fprintln(stderr, "godepot reseal: -dry-run goes with -to hsmgate-rows or -to local")
	case cmd == "reseal" && f.to != "" && f.to != seal.ModeRows && f.to != seal.ModeLocal:
		fprintf(stderr, "godepot reseal: -to is %s or %s\n", seal.ModeRows, seal.ModeLocal)
	default:
		return true
	}
	return false
}

func (f *cliFlags) argsFit(cmd string, stderr io.Writer) bool {
	switch {
	case cmd == "reseal" && ((f.to == "" && len(f.rest) != 1) || (f.to != "" && len(f.rest) != 0)):
		fprintf(stderr, "godepot: reseal takes the path of the new key file, or -to hsmgate-rows|local and no path\n\n%s", usage)
	case cmd != "new-account" && cmd != "new-token" && cmd != "set-password" && cmd != "reseal" && len(f.rest) > 0:
		fprintf(stderr, "godepot: %s takes no arguments (it has %q)\n", cmd, f.rest[0])
	default:
		return true
	}
	return false
}

func (f *cliFlags) nameFit(cmd string, stderr io.Writer) bool {
	if (cmd == "new-account" || cmd == "new-token" || cmd == "set-password") && len(f.rest) != 1 {
		fprintf(stderr, "godepot: %s takes the name of one account\n\n%s", cmd, usage)
		return false
	}
	return true
}

// command runs the command on the settings. An error is told by run and ends it with code 1; a command that has a code of its own (reconcile, verify, a wrong use) gives it with no error.
func (a *app) command(ctx context.Context, cmd string, f *cliFlags) (int, error) {
	switch cmd {
	case "validate":
		return 0, a.validate(ctx)
	case "migrate":
		return 0, a.cmdMigrate(ctx)
	case "check":
		return 0, a.cmdCheck(ctx)
	case "reconcile":
		return a.cmdReconcile(ctx, !f.fix)
	case "verify":
		return a.cmdVerify(ctx)
	case "serve":
		return 0, a.serve(ctx)
	case "new-account":
		return 0, a.cmdNewAccount(ctx, f.rest[0], f.robot, f.admin)
	case "set-password":
		return a.cmdSetPassword(ctx, f.rest[0])
	case "reseal":
		return 0, a.cmdReseal(ctx, f)
	case "reset-seal-key":
		return 0, a.cmdResetSealKey(ctx)
	case "new-token":
		return 0, a.cmdNewToken(ctx, f)
	}
	return 0, nil
}

func (a *app) cmdMigrate(ctx context.Context) error {
	if err := a.start(ctx, false); err != nil {
		return err
	}
	fprintf(a.out, "the schema of the database is at version %d\n", meta.Version)
	return nil
}

func (a *app) cmdCheck(ctx context.Context) error {
	if err := a.openTenantSecret(ctx, true); err != nil {
		return err
	}
	if err := a.store.Check(ctx); err != nil {
		return err
	}
	fprintf(a.out, "ok: the store %q of tenant %q can be written, linked, read in ranges, listed and deleted\n", a.cfg.Store, a.cfg.Tenant)
	return nil
}

func (a *app) cmdReconcile(ctx context.Context, dry bool) (int, error) {
	if err := a.start(ctx, false); err != nil {
		return 0, err
	}
	return a.reconcile(ctx, dry), nil
}

func (a *app) cmdVerify(ctx context.Context) (int, error) {
	if err := a.start(ctx, false); err != nil {
		return 0, err
	}
	return a.verify(ctx), nil
}

func (a *app) cmdNewAccount(ctx context.Context, name string, robot, admin bool) error {
	if err := a.start(ctx, false); err != nil {
		return err
	}
	kind := "user"
	if robot {
		kind = "robot"
	}
	if err := a.auth.CreateAccount(ctx, name, kind, admin); err != nil {
		return err
	}
	a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "account.create", Result: audit.OK, Detail: name + " " + kind})
	fprintf(a.out, "account %s (%s) made\n", name, kind)
	return nil
}

// cmdSetPassword sets the password of an account. The password is read from the standard input, never from an argument (an argument is in the list of processes and in the history of a shell).
func (a *app) cmdSetPassword(ctx context.Context, name string) (int, error) {
	pw, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && pw == "" {
		fprintln(a.errOut, "godepot set-password: the password is the first line of the standard input")
		return exitUsage, nil
	}
	pw = strings.TrimRight(pw, "\r\n")
	if err := a.start(ctx, false); err != nil {
		return 0, err
	}
	if err := a.auth.SetPassword(ctx, name, pw); err != nil {
		return 0, err
	}
	a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "password.set", Result: audit.OK, Detail: name})
	fprintf(a.out, "the password of %s is set\n", name)
	return 0, nil
}

func (a *app) cmdReseal(ctx context.Context, f *cliFlags) error {
	if err := a.start(ctx, false); err != nil {
		return err
	}
	if f.to != "" {
		return a.resealTo(ctx, f.to, f.dry)
	}
	return a.reseal(ctx, f.rest[0])
}

func (a *app) cmdResetSealKey(ctx context.Context) error {
	if err := a.start(ctx, false); err != nil {
		return err
	}
	return a.resetSealKey(ctx)
}

func (a *app) cmdNewToken(ctx context.Context, f *cliFlags) error {
	if err := a.start(ctx, false); err != nil {
		return err
	}
	return a.newToken(ctx, f.rest[0], f.life, splitList(f.repos), splitList(f.paths), splitList(f.acts), f.note)
}
