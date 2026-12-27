// godepot is a repository manager on top of blobgate. This release has the blob layer and the background work (docs/blob-layer.md), accounts and tokens, and one format, raw (docs/raw.md); docs/spec.md
// and docs/plan.md say what comes next.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/blobgate"
	"github.com/zystem/godepot/internal/cleanup"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/gomod"
	"github.com/zystem/godepot/internal/lease"
	"github.com/zystem/godepot/internal/maven"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/npm"
	"github.com/zystem/godepot/internal/oci"
	"github.com/zystem/godepot/internal/pypi"
	"github.com/zystem/godepot/internal/raw"
	"github.com/zystem/godepot/internal/seal"
	"github.com/zystem/godepot/internal/server"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/trash"
	"github.com/zystem/godepot/internal/upstream"
)

var version = "dev"

// stdin is where set-password reads the password (a test replaces it).
var stdin io.Reader = os.Stdin

const usage = `usage: godepot <command>

  serve        run: migrate the database, serve the repositories and the API, do the background work while holding the lease
  validate     check the settings of the environment and of the database, and that the database and blobgate can be used (writes nothing that stays)
  new-account  make an account: new-account NAME [-robot] [-admin]
  hash-password print the hash of a password for the users file: the password is the first line of the standard input
  set-password set the password of a user account: the password is the first line of the standard input: set-password NAME
  new-token    make a token and print it once: new-token ACCOUNT -life 720h -repositories files -actions read,write [-paths 'releases/**']
  migrate      bring the schema of the database to the one this program writes, and stop
  check        try the store: a write of unknown length, a link, a range, a listing, a delete
  reconcile    compare the store with the database; with -fix, remove the keys that nothing names
  verify       check that every live blob of the database has its bytes in the store, and name what is missing; changes nothing (run it after a restore)
  reseal       seal the passwords of the database with the key of another file, made when it is not there: reseal NEWFILE; or move them to or from hsmgate: reseal -to hsmgate-rows|local [-dry-run]
  seal-blobgate-secret  seal the secret of the tenant with hsmgate: the secret is the first line of the standard input; prints the ciphertext for GODEPOT_BLOBGATE_SECRET_SEALED
  reset-seal-key  when the seal key is lost: remove the passwords sealed with it, so that a new key is taken: reset-seal-key -yes
  version      print the version

The settings are environment variables; docs/configuration.md says each one.
`

func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }

// Exit codes: 0 done, 1 failed, 2 wrong use, 3 reconcile or verify found live blobs whose bytes are gone.
const (
	exitFailed  = 1
	exitUsage   = 2
	exitMissing = 3
)

func run(args []string, env func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fprint(stderr, usage)
		return exitUsage
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "version", "-version", "--version":
		fprintln(stdout, "godepot", version)
		return 0
	case "help", "-h", "--help":
		fprint(stdout, usage)
		return 0
	case "hash-password": // needs no setting and no database: it can be run anywhere
		return hashPassword(args, stdin, stdout, stderr)
	case "seal-blobgate-secret": // needs only the settings of hsmgate and the tenant: no database, no blobgate
		return sealBlobgateSecret(args, env, stdin, stdout, stderr)
	case "serve", "validate", "migrate", "check", "reconcile", "verify", "new-account", "new-token", "set-password", "reseal", "reset-seal-key":
	default:
		fprintf(stderr, "godepot: no command %q\n\n%s", cmd, usage)
		return exitUsage
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fix := fs.Bool("fix", false, "reconcile: remove the keys that nothing names (without it nothing is removed)")
	robot := fs.Bool("robot", false, "new-account: a robot (an account for a program), not a user")
	admin := fs.Bool("admin", false, "new-account: an admin account (every action on every repository; its tokens still have their own scope)")
	life := fs.Duration("life", 0, "new-token: how long the token lives, like 720h (required; at most the token_max_days of the server)")
	repos := fs.String("repositories", "", "new-token: the repositories (or patterns) the token is for, separated by commas")
	paths := fs.String("paths", "", "new-token: the paths (patterns) the token is for, separated by commas; none is every path")
	acts := fs.String("actions", "", "new-token: what the token may do: read, write, delete, promote, admin, separated by commas")
	note := fs.String("note", "", "new-token: a note for the list of tokens")
	yes := fs.Bool("yes", false, "reset-seal-key: do it (without it nothing is removed)")
	to := fs.String("to", "", "reseal: move the passwords to the mode hsmgate-rows or local, instead of to the key of another file")
	dry := fs.Bool("dry-run", false, "reseal -to: open and seal every password to try it, and write nothing")
	// flags may follow the name, as in `new-account ci-build -robot`
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return exitUsage
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if *fix && cmd != "reconcile" {
		fprintln(stderr, "godepot: -fix is for reconcile")
		return exitUsage
	}
	if *yes && cmd != "reset-seal-key" {
		fprintln(stderr, "godepot: -yes is for reset-seal-key")
		return exitUsage
	}
	if cmd == "reset-seal-key" && !*yes {
		fprintln(stderr, "godepot reset-seal-key: this removes every password kept in the database (they must be given again); stop the replicas and say -yes to do it")
		return exitUsage
	}
	if (*to != "" || *dry) && cmd != "reseal" {
		fprintln(stderr, "godepot: -to and -dry-run are for reseal")
		return exitUsage
	}
	if *dry && *to == "" {
		fprintln(stderr, "godepot reseal: -dry-run goes with -to hsmgate-rows or -to local")
		return exitUsage
	}
	if cmd == "reseal" && *to != "" && *to != seal.ModeRows && *to != seal.ModeLocal {
		fprintf(stderr, "godepot reseal: -to is %s or %s\n", seal.ModeRows, seal.ModeLocal)
		return exitUsage
	}
	if cmd == "reseal" && ((*to == "" && len(rest) != 1) || (*to != "" && len(rest) != 0)) {
		fprintf(stderr, "godepot: reseal takes the path of the new key file, or -to hsmgate-rows|local and no path\n\n%s", usage)
		return exitUsage
	}
	if cmd != "new-account" && cmd != "new-token" && cmd != "set-password" && cmd != "reseal" && len(rest) > 0 {
		fprintf(stderr, "godepot: %s takes no arguments (it has %q)\n", cmd, rest[0])
		return exitUsage
	}
	if (cmd == "new-account" || cmd == "new-token" || cmd == "set-password") && len(rest) != 1 {
		fprintf(stderr, "godepot: %s takes the name of one account\n\n%s", cmd, usage)
		return exitUsage
	}
	cfg, err := loadConfig(env)
	if err != nil {
		fprintf(stderr, "godepot: the settings are not right:\n%s\n", indent(err.Error()))
		return exitFailed
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	a := newApp(cfg, stdout, stderr)
	var rerr error
	switch cmd {
	case "validate":
		rerr = a.validate(ctx)
	case "migrate":
		if rerr = a.start(ctx, false); rerr == nil {
			fprintf(stdout, "the schema of the database is at version %d\n", meta.Version)
		}
	case "check":
		if rerr = a.openTenantSecret(ctx, true); rerr == nil {
			rerr = a.store.Check(ctx)
		}
		if rerr == nil {
			fprintf(stdout, "ok: the store %q of tenant %q can be written, linked, read in ranges, listed and deleted\n", cfg.Store, cfg.Tenant)
		}
	case "reconcile":
		if rerr = a.start(ctx, false); rerr == nil {
			return a.reconcile(ctx, !*fix)
		}
	case "verify":
		if rerr = a.start(ctx, false); rerr == nil {
			return a.verify(ctx)
		}
	case "serve":
		rerr = a.serve(ctx)
	case "new-account":
		if rerr = a.start(ctx, false); rerr == nil {
			kind := "user"
			if *robot {
				kind = "robot"
			}
			if rerr = a.auth.CreateAccount(ctx, rest[0], kind, *admin); rerr == nil {
				a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "account.create", Result: audit.OK, Detail: rest[0] + " " + kind})
				fprintf(stdout, "account %s (%s) made\n", rest[0], kind)
			}
		}
	case "set-password":
		// The password is read from the standard input, never from an argument (an argument is in the list of processes and in the history of a shell).
		pw, perr := bufio.NewReader(stdin).ReadString('\n')
		if perr != nil && pw == "" {
			fprintln(stderr, "godepot set-password: the password is the first line of the standard input")
			return exitUsage
		}
		pw = strings.TrimRight(pw, "\r\n")
		if rerr = a.start(ctx, false); rerr == nil {
			if rerr = a.auth.SetPassword(ctx, rest[0], pw); rerr == nil {
				a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "password.set", Result: audit.OK, Detail: rest[0]})
				fprintf(stdout, "the password of %s is set\n", rest[0])
			}
		}
	case "reseal":
		if rerr = a.start(ctx, false); rerr == nil {
			if *to != "" {
				rerr = a.resealTo(ctx, *to, *dry)
			} else {
				rerr = a.reseal(ctx, rest[0])
			}
		}
	case "reset-seal-key":
		if rerr = a.start(ctx, false); rerr == nil {
			rerr = a.resetSealKey(ctx)
		}
	case "new-token":
		if rerr = a.start(ctx, false); rerr == nil {
			rerr = a.newToken(ctx, rest[0], *life, splitList(*repos), splitList(*paths), splitList(*acts), *note)
		}
	}
	if rerr != nil {
		fprintf(stderr, "godepot %s: %v\n", cmd, rerr)
		return exitFailed
	}
	return 0
}

// hashPassword prints the hash of the password on the first line of the standard input, for the users file. The password is never an argument.
func hashPassword(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fprintln(stderr, "godepot hash-password takes no arguments: the password is the first line of the standard input")
		return exitUsage
	}
	pw, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && pw == "" {
		fprintln(stderr, "godepot hash-password: the password is the first line of the standard input")
		return exitUsage
	}
	pw = strings.TrimRight(pw, "\r\n")
	if err := auth.CheckNewPassword(pw); err != nil {
		fprintf(stderr, "godepot hash-password: %v\n", err)
		return exitFailed
	}
	h, err := auth.HashPassword(pw)
	if err != nil {
		fprintf(stderr, "godepot hash-password: %v\n", err)
		return exitFailed
	}
	fprintln(stdout, h)
	return 0
}

func indent(s string) string { return "  " + strings.ReplaceAll(s, "\n", "\n  ") }

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

type app struct {
	cfg     *Config
	secrets *seal.Store
	auth    *auth.Store
	audit   *audit.Log
	srv     *server.Server
	db      *meta.Rqlite
	store   *blobgate.Store
	layer   *blob.Layer
	oci     *oci.OCI
	trash   *trash.Trash
	clean   *cleanup.Engine
	reads   *format.ReadLog
	lease   *lease.Lease
	// lastCleanup is when this replica, as the leader, last ran the policies.
	lastCleanup time.Time
	// keyWait is how long serve waits, alive and not ready, for a seal key that is not right, before it ends.
	keyWait time.Duration
	// hsm is the client of hsmgate, made at the first use; hsmErr is why it could not be made.
	hsmOnce sync.Once
	hsm     *seal.Hsmgate
	hsmErr  error
	// hsmWait is how long a start waits for hsmgate before it ends.
	hsmWait time.Duration
	// tenantOpened says that the sealed secret of the tenant was opened (or there was none).
	tenantMu     sync.Mutex
	tenantOpened bool
	// usersSum is of the contents of the users file in use.
	usersMu  sync.Mutex
	usersSum [sha256.Size]byte
	// cert is what serve speaks HTTPS with; nil is plain HTTP.
	cert   *certificate
	m      *appMetrics
	reg    *metrics.Registry
	out    io.Writer
	errOut io.Writer
	log    *slog.Logger
}

type appMetrics struct {
	passes, passErrors, collected *metrics.Counter
	reads, writes, deletes        *metrics.Counter
	refused                       *metrics.Counter
	upstream                      *upstream.Metrics
	leader, up, active            *metrics.Gauge
}

func newApp(cfg *Config, out, errOut io.Writer) *app {
	reg := metrics.New()
	a := &app{cfg: cfg, reg: reg, keyWait: keyWait, hsmWait: 2 * time.Minute, out: out, errOut: errOut, log: slog.New(slog.NewJSONHandler(errOut, nil))}
	a.m = &appMetrics{
		passes:     reg.Counter("godepot_collect_passes_total", "Passes of the collector that this replica made while holding the lease.", ""),
		passErrors: reg.Counter("godepot_collect_errors_total", "Passes of the collector that ended with an error.", ""),
		collected:  reg.Counter("godepot_collected_total", "Things the collector removed, by kind: graves (keys deleted from the store), uploads (swept), blobs (nothing named them).", "kind"),
		reads:      reg.Counter("godepot_reads_total", "Files read, by repository.", "repo"),
		writes:     reg.Counter("godepot_writes_total", "Files written (new or changed), by repository.", "repo"),
		deletes:    reg.Counter("godepot_deletes_total", "Files deleted, by repository.", "repo"),
		refused:    reg.Counter("godepot_refused_total", "Requests refused, by reason: unauthenticated, forbidden, conflict (a file is immutable), quota, digest (the bytes were not the ones named).", "reason"),
		upstream: &upstream.Metrics{
			Requests: reg.Counter("godepot_upstream_requests_total", "Requests sent to upstreams of proxy repositories, by repository.", "repo"),
			Errors:   reg.Counter("godepot_upstream_errors_total", "Requests to upstreams that ended in an error, a 429 or a 5xx (each starts or lengthens a pause), and requests not sent because the upstream was paused, by repository.", "repo"),
			Stale:    reg.Counter("godepot_upstream_stale_total", "Answers served from the cache, marked stale, because the upstream could not be asked, by repository.", "repo"),
			Changed:  reg.Counter("godepot_upstream_changed_total", "Times an upstream gave other bytes for what cannot change (a digest, an immutable path), by repository: the cached bytes stay.", "repo"),
		},
		leader: reg.Gauge("godepot_leader", "1 while this replica holds the lease of the background work, else 0."),
		up:     reg.Gauge("godepot_up", "1 while the program is running."),
		active: reg.Gauge("godepot_downloads_active", "Files and blobs being sent to clients now (about 10 MiB of blobgate's memory each); the most is the max_downloads of the server."),
	}
	a.db = meta.NewRqlite(cfg.RqliteURL)
	a.store = blobgate.New(cfg.BlobgateURL, cfg.Tenant, cfg.Secret, cfg.Store)
	a.layer = &blob.Layer{DB: a.db, Store: a.store, Grace: cfg.Grace, UploadTTL: cfg.UploadTTL}
	a.auth = &auth.Store{DB: a.db, Life: func() time.Duration { return a.limits().TokenMaxLife() }}
	a.audit = &audit.Log{DB: a.db, Log: a.log}
	gate := format.NewGate(settings.DefaultMaxDownloads, 5*time.Second) // one for every door: what limits is the memory of blobgate
	rate := &format.Speed{}
	rate.Set(settings.DefaultMinDownloadRate)
	a.secrets = &seal.Store{DB: a.db}
	pool := &upstream.Pool{DB: a.db, M: a.m.upstream, Secrets: a.secrets}
	a.oci = &oci.OCI{Up: pool, Blobs: a.layer, DB: a.db, Audit: a.audit, Reads: a.m.reads, Writes: a.m.writes, Deletes: a.m.deletes, Refused: a.m.refused, Active: a.m.active,
		Downloads: gate, Rate: rate, UploadTTL: cfg.UploadTTL}
	a.trash = &trash.Trash{DB: a.db, Blobs: a.layer, Audit: a.audit, Keep: func() int { return a.limits().Trash() }}
	a.reads = &format.ReadLog{}
	rawFormat := &raw.Raw{Up: pool, Blobs: a.layer, DB: a.db, Audit: a.audit, Reads: a.m.reads, Writes: a.m.writes, Deletes: a.m.deletes, Refused: a.m.refused,
		Downloads: gate, Rate: rate, Active: a.m.active, LastRead: a.reads, Trash: a.trash}
	a.srv = &server.Server{Auth: a.auth, Audit: a.audit, Refused: a.m.refused, Formats: map[string]format.Format{
		"raw":   rawFormat,
		"go":    gomod.New(rawFormat),
		"pypi":  pypi.New(rawFormat),
		"npm":   npm.New(rawFormat),
		"maven": maven.New(rawFormat),
		"oci":   a.oci,
	}}
	a.clean = &cleanup.Engine{DB: a.db, Trash: a.trash, Audit: a.audit, Units: map[string]cleanup.Unitor{}}
	for name, f := range a.srv.Formats {
		if u, ok := f.(cleanup.Unitor); ok {
			a.clean.Units[name] = u
		}
	}
	a.srv.Cleanup, a.srv.Trash = a.clean, a.trash
	a.srv.Secrets, a.srv.CredentialChanged = a.secrets, pool.Forgot
	a.srv.Settings.Store(&settings.Settings{})
	a.srv.Config = &settings.Store{DB: a.db}
	a.auth.FileHash = func(name string) string { return a.srv.Users().Hash(name) }
	a.srv.Applied = func(set *settings.Settings) {
		l := set.Limits()
		gate.SetLimit(l.Downloads())
		rate.Set(int64(l.Rate()))
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	host, _ := os.Hostname()
	a.lease = &lease.Lease{DB: a.db, Name: "background", Holder: host + "-" + hex.EncodeToString(rnd[:]), TTL: cfg.LeaseTTL}
	return a
}

// waitDB waits for the database for up to two minutes: in a cluster it often starts after the program.
func (a *app) waitDB(ctx context.Context) error {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		_, err := a.db.Query(ctx, meta.S("SELECT 1"))
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("the database does not answer: %w", err)
		}
		a.log.Info("waiting for the database", "error", err.Error())
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

// start waits for the database, brings its schema up to date and, with checkStore, tries the store.
func (a *app) start(ctx context.Context, checkStore bool) error {
	if err := a.waitDB(ctx); err != nil {
		return err
	}
	if err := a.openTenantSecret(ctx, true); err != nil {
		return err
	}
	if err := meta.Migrate(ctx, a.db); err != nil {
		return err
	}
	if err := a.applyUsers(ctx); err != nil {
		return err
	}
	if err := a.srv.Reload(ctx); err != nil {
		return fmt.Errorf("the settings: %w", err)
	}
	if checkStore {
		if err := a.store.Check(ctx); err != nil {
			return fmt.Errorf("the store cannot be used: %w", err)
		}
	}
	return nil
}

// noSealKey is what serve and validate say when no file is named: a default would put the key where nobody keeps it.
var errNoSealKey = errors.New("GODEPOT_SEAL_KEY_FILE is required: the file of the key that passwords in the database are sealed with; it is made when it is not there, on a disk that lasts (docs/secrets.md)")

// keyWait is the time an operator has to act while a replica with a key that is not right is still there: to run godepot reset-seal-key in its container, or to put the key back.
const keyWait = 30 * time.Second

// awaitSealKey is openSealKey for serve. A key that is not right does not end the program at once: for keyWait it answers /healthz, says it is not ready, and tries the key again every second.
// When the key is put right in that time (or the database's key is reset) it goes on; else it ends with the error.
func (a *app) awaitSealKey(ctx context.Context) error {
	err := a.openSealKey(ctx)
	if !errors.Is(err, seal.ErrWrongKey) && !errors.Is(err, seal.ErrWrongMode) {
		return err
	}
	a.log.Error("the seal key is not right: waiting before the end", "wait", a.keyWait.String(), "error", err.Error())
	ln, lerr := net.Listen("tcp", fmt.Sprintf(":%d", a.cfg.Port))
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		notReady(w, "seal_key")
	})
	waiting := a.server("", mux)
	go func() { _ = serveOn(waiting, ln, a.cert) }() // the same protocol as later, so that a probe sees it
	defer func() { _ = waiting.Close() }()
	end := time.NewTimer(a.keyWait)
	defer end.Stop()
	again := time.NewTicker(time.Second)
	defer again.Stop()
	for {
		select {
		case <-ctx.Done():
			return err
		case <-end.C:
			return err
		case <-again.C:
			if err = a.openSealKey(ctx); err == nil {
				a.log.Info("the seal key is right now")
				return nil
			}
		}
	}
}

func healthz(w http.ResponseWriter, _ *http.Request) { fprintln(w, "ok") }

func notReady(w http.ResponseWriter, check string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	fprintf(w, `{"checks":{%q:"fail"},"status":"not ready"}`, check)
}

// openSealKey takes the key of the file for the database, or makes it for a database that has none.
func (a *app) openSealKey(ctx context.Context) error {
	if a.cfg.SealMode == seal.ModeRows {
		h, err := a.hsmgate()
		if err != nil {
			return err
		}
		if err := a.untilHsmgate(ctx, "the seal test", func() error { return seal.OpenRows(ctx, a.db, h, time.Now()) }); err != nil {
			return fmt.Errorf("the seal mode %s: %w", seal.ModeRows, err)
		}
		a.secrets.Hsm, a.secrets.Key = h, nil
		return nil
	}
	if a.cfg.SealKeyFile == "" {
		return errNoSealKey
	}
	key, made, err := seal.Open(ctx, a.db, a.cfg.SealKeyFile, time.Now())
	if err != nil {
		return fmt.Errorf("the seal key: %w", err)
	}
	if made {
		a.log.Warn("a new seal key was made: keep a copy of the file, and give every replica the same", "file", a.cfg.SealKeyFile)
	}
	a.secrets.Key = key
	return nil
}

// reseal seals every secret of the database with the key of another file, which is made when it is not there.
func (a *app) reseal(ctx context.Context, newFile string) error {
	if a.cfg.SealKeyFile == "" {
		return errNoSealKey
	}
	// Not openSealKey: a database with no key has nothing to seal again, and no key must be made for it here.
	old, err := seal.ReadKey(a.cfg.SealKeyFile)
	if err != nil {
		return fmt.Errorf("the seal key: %w", err)
	}
	next, _, err := seal.MakeKey(newFile)
	if err != nil {
		return fmt.Errorf("the new seal key: %w", err)
	}
	a.secrets.Key = old
	n, err := a.secrets.Reseal(ctx, next)
	if err != nil {
		return err
	}
	a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "seal.reseal", Result: audit.OK, Detail: fmt.Sprintf("%d secrets", n)})
	fprintf(a.out, "%d secrets are sealed with the key of %s: give every replica that file as GODEPOT_SEAL_KEY_FILE and restart it\n", n, newFile)
	return nil
}

// resetSealKey is the way back when the key is lost: what was sealed with it cannot be opened by anybody, so it is removed, and the next serve takes a key again.
func (a *app) resetSealKey(ctx context.Context) error {
	names, err := a.secrets.Reset(ctx)
	if err != nil {
		return err
	}
	a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "seal.reset", Result: audit.OK, Detail: strings.Join(names, " ")})
	fprintf(a.out, "the seal key of the database is reset; passwords removed: %d\n", len(names))
	for _, n := range names {
		fprintf(a.out, "  give again: %s\n", n)
	}
	fprintln(a.out, "the next serve takes the key of GODEPOT_SEAL_KEY_FILE, and makes one when the file is not there")
	return nil
}

// limits are the limits of the server as the settings in use give them.
func (a *app) limits() settings.Limits { return a.srv.Settings.Load().Limits() }

// settingsEvery is how long a replica may go on with settings that another replica changed.
const settingsEvery = 2 * time.Second

// followSettings takes into use what was changed in the database, and also reads it at once on SIGHUP.
func (a *app) followSettings(ctx context.Context, hup <-chan os.Signal) {
	tick := time.NewTicker(settingsEvery)
	defer tick.Stop()
	said := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
		case <-tick.C:
		}
		err := a.applyUsers(ctx)
		if rerr := a.srv.Reload(ctx); err == nil {
			err = rerr
		}
		if err != nil {
			if ctx.Err() == nil && err.Error() != said { // once for each reason, not every two seconds
				said = err.Error()
				a.log.Error("the settings or the users file were not read again; the ones in use stay", "error", said)
			}
		} else {
			said = ""
		}
	}
}

func (a *app) newToken(ctx context.Context, account string, life time.Duration, repos, paths, acts []string, note string) error {
	tok, info, err := a.auth.CreateToken(ctx, account, []auth.Grant{{Repositories: repos, Paths: paths, Actions: acts}}, life, note)
	if err != nil {
		return err
	}
	a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "token.create", Result: audit.OK, Detail: info.ID + " for " + account})
	fprintf(a.errOut, "token %s for %s, valid until %s. This is the only time it is shown; it is not kept.\n", info.ID, account, time.Unix(info.Expires, 0).UTC().Format(time.RFC3339))
	fprintln(a.out, tok)
	return nil
}

func (a *app) validate(ctx context.Context) error {
	fprintln(a.out, "settings: ok")
	if err := a.openCertificate(); err != nil {
		return err
	}
	if a.cert != nil {
		fprintf(a.out, "tls: ok (the certificate ends %s)\n", a.cert.ends())
	}
	if _, err := a.db.Query(ctx, meta.S("SELECT 1")); err != nil {
		return fmt.Errorf("the database does not answer: %w", err)
	}
	fprintln(a.out, "database: ok")
	for _, step := range []func(context.Context) error{a.validateUsers, a.validateStoredSettings, a.validateSeal, a.validateTenantSecret} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	if err := a.store.Check(ctx); err != nil {
		return fmt.Errorf("the store cannot be used: %w", err)
	}
	fprintln(a.out, "store: ok")
	return nil
}

// validateUsers reads the users file, when there is one, and sees that no account of it is one that another kind of account holds.
func (a *app) validateUsers(ctx context.Context) error {
	if a.cfg.UsersFile == "" {
		return nil
	}
	u, _, err := a.readUsers()
	if err != nil {
		return err
	}
	if taken, err := a.auth.TakenByOthers(ctx, kinds(u)); err == nil && len(taken) > 0 { // a database with no tables yet has no account
		return fmt.Errorf("%s: %w: %v", a.cfg.UsersFile, auth.ErrTaken, taken)
	}
	fprintf(a.out, "users file: ok (%d accounts, %d groups)\n", len(u.Users), len(u.Groups))
	return nil
}

// validateStoredSettings checks the settings that the database holds.
func (a *app) validateStoredSettings(ctx context.Context) error {
	set, _, err := a.srv.Config.Load(ctx)
	if err != nil {
		// a database that was never migrated has no table of them yet
		if rows, qerr := a.db.Query(ctx, meta.S(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'config'`)); qerr != nil || len(rows) > 0 {
			return fmt.Errorf("the settings: %w", err)
		}
		fprintln(a.out, "settings of the database: none yet (migrate or serve makes the tables)")
		return nil
	}
	if err := set.Check(); err != nil {
		return fmt.Errorf("the settings: %w", err)
	}
	fprintf(a.out, "settings of the database: ok (%d repositories, %d rights)\n", len(set.Repositories), len(set.Grants))
	return nil
}

// validateSeal looks at the key that seals the secrets: in the rows by hsmgate, or in a file.
func (a *app) validateSeal(ctx context.Context) error {
	if a.cfg.SealMode == seal.ModeRows {
		h, err := a.hsmgate()
		if err != nil {
			return err
		}
		state, err := seal.InspectRows(ctx, a.db, h)
		if err != nil {
			return fmt.Errorf("the seal mode %s: %w", seal.ModeRows, err)
		}
		fprintln(a.out, "seal: "+state)
		return nil
	}
	if a.cfg.SealKeyFile == "" {
		return errNoSealKey
	}
	state, err := seal.Inspect(ctx, a.db, a.cfg.SealKeyFile)
	if err != nil {
		return fmt.Errorf("the seal key: %w", err)
	}
	fprintln(a.out, "seal key: "+state)
	return nil
}

// validateTenantSecret opens the secret of the tenant, when hsmgate seals it.
func (a *app) validateTenantSecret(ctx context.Context) error {
	if a.cfg.SecretSealed == "" {
		return nil
	}
	if err := a.openTenantSecret(ctx, false); err != nil {
		return err
	}
	fprintln(a.out, "blobgate secret: sealed by hsmgate, and opened")
	return nil
}

// verify checks, from the database to the store, that every live blob has its bytes (with their size), and changes nothing. It is the check to run after a restore of the database or of
// the store. Exit 0: all there; exit 3 (exitMissing): the first of the missing digests are listed. The keys in the store that nothing names are told, and are not a failure: a restore of an
// older database leaves them, and `reconcile -fix` removes them when they are older than the grace time.
func (a *app) verify(ctx context.Context) int {
	rep, err := a.layer.Reconcile(ctx, true)
	if err != nil {
		fprintf(a.errOut, "godepot verify: %v\n", err)
		return exitFailed
	}
	fprintf(a.out, "checked %d live blobs\n", rep.Checked)
	if rep.Strays > 0 {
		fprintf(a.out, "%d keys in the store that nothing names (not a failure: `godepot reconcile -fix` removes them once they are older than the grace time)\n", rep.Strays)
	}
	if len(rep.Missing) > 0 {
		a.printMissing(rep.Missing)
		return exitMissing
	}
	fprintln(a.out, "every live blob has its bytes in the store")
	return 0
}

// printMissing lists the first digests whose bytes are gone.
func (a *app) printMissing(missing []string) {
	fprintf(a.out, "MISSING: %d live blobs have no bytes in the store (data is lost; restore the store). The first:\n", len(missing))
	for i, d := range missing {
		if i == 20 {
			fprintf(a.out, "  ... and %d more\n", len(missing)-20)
			break
		}
		fprintf(a.out, "  %s\n", d)
	}
}

func (a *app) reconcile(ctx context.Context, dry bool) int {
	rep, err := a.layer.Reconcile(ctx, dry)
	if err != nil {
		fprintf(a.errOut, "godepot reconcile: %v\n", err)
		return exitFailed
	}
	mode := "removed"
	if dry {
		mode = "would remove (dry: nothing was changed, use -fix)"
	}
	fprintf(a.out, "checked %d live blobs\n%s %d keys that nothing names\n", rep.Checked, mode, rep.Strays)
	if len(rep.Missing) > 0 {
		a.printMissing(rep.Missing)
		return exitMissing
	}
	return 0
}

// openCertificate reads the certificate of the settings, if there is one.
func (a *app) openCertificate() error {
	if a.cfg.TLSCertFile == "" {
		return nil
	}
	c, err := newCertificate(a.cfg.TLSCertFile, a.cfg.TLSKeyFile, a.log)
	if err != nil {
		return err
	}
	if time.Now().After(c.pair.Leaf.NotAfter) {
		a.log.Warn("the TLS certificate has ended: clients that check it will refuse it", "ended", c.ends())
	}
	a.cert = c
	return nil
}

func (a *app) server(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(a.log.Handler(), slog.LevelWarn)}
}

func (a *app) serve(ctx context.Context) error {
	if err := a.openCertificate(); err != nil {
		return err
	}
	if err := a.start(ctx, true); err != nil {
		return err
	}
	if err := a.awaitSealKey(ctx); err != nil {
		return err
	}
	a.m.up.Set(1)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	go a.followSettings(ctx, hup)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		c, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "application/json")
		if _, err := a.db.Query(c, meta.S("SELECT 1")); err != nil {
			notReady(w, "database")
			return
		}
		fprint(w, `{"checks":{"database":"ok"},"status":"ready"}`)
	})
	door := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if server.Handles(r.URL.Path) { // before the mux, which would send a path with "//" in it to another address
			a.srv.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	servers := []*http.Server{a.server(fmt.Sprintf(":%d", a.cfg.Port), door)}
	certs := []*certificate{a.cert}
	if a.cfg.MetricsPort != 0 {
		mm := http.NewServeMux()
		mm.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			a.reg.Render(w)
		})
		servers, certs = append(servers, a.server(fmt.Sprintf(":%d", a.cfg.MetricsPort), mm)), append(certs, nil) // plain HTTP: this port is for inside only
	}
	failed := make(chan error, len(servers))
	for i, s := range servers {
		go func() {
			ln, err := net.Listen("tcp", s.Addr)
			if err == nil {
				err = serveOn(s, ln, certs[i])
				_ = ln.Close()
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("serving %s: %w", s.Addr, err)
			}
		}()
	}
	if a.cert == nil {
		a.log.Warn("serving plain HTTP: tokens and passwords cross the network in the clear unless something in front of godepot encrypts them")
	}
	a.log.Info("serving", "version", version, "port", a.cfg.Port, "tls", a.cert != nil, "metrics_port", a.cfg.MetricsPort, "holder", a.lease.Holder)

	// The background work stops when the context ends, and also when a server fails: a replica whose port is taken must end, not go on with no way to be asked whether it is well.
	bgCtx, endBackground := context.WithCancel(ctx)
	defer endBackground()
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); a.background(bgCtx) }()
	go a.flushReads(bgCtx) // every replica notes the reads it served
	var err error
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	endBackground()
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(stopCtx)
	}
	<-loopDone
	a.m.up.Set(0)
	return err
}

// background does the work of the replica that holds the lease: every CollectEvery, a pass of the collector (and more at once while a pass finds a full batch).
func (a *app) background(ctx context.Context) {
	tick := time.NewTicker(a.cfg.CollectEvery)
	defer tick.Stop()
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := a.lease.Release(c); err != nil {
			a.log.Warn("the lease was not released", "error", err.Error())
		}
		a.m.leader.Set(0)
	}()
	for {
		a.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// flushReads writes the day of the last read of the components that were read, once a minute (docs/spec.md, C4); a last write is made when the program ends.
func (a *app) flushReads(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = a.reads.Flush(c, a.db)
			cancel()
			return
		case <-tick.C:
			if err := a.reads.Flush(ctx, a.db); err != nil && ctx.Err() == nil {
				a.log.Warn("the last reads were not written", "error", err.Error())
			}
		}
	}
}

// policies runs the cleanup policies of the repositories (every CleanupEvery) and empties the trash of what is old.
func (a *app) policies(ctx context.Context) {
	if n, err := a.trash.Sweep(ctx, a.cfg.CollectBatch); err != nil {
		a.m.passErrors.Add("", 1)
		if ctx.Err() == nil {
			a.log.Error("emptying the trash failed", "error", err.Error())
		}
	} else if n > 0 {
		a.m.collected.Add("trash", int64(n))
		a.log.Info("collected", "trash", n)
	}
	if time.Since(a.lastCleanup) < a.limits().CleanupEvery() {
		return
	}
	a.lastCleanup = time.Now()
	set := a.srv.Settings.Load()
	if set == nil {
		return
	}
	for i := range set.Repositories {
		r := &set.Repositories[i]
		if r.Cleanup == nil || ctx.Err() != nil {
			continue
		}
		rep, err := a.clean.Run(ctx, r, r.Cleanup.Enforce, "cleanup")
		if err != nil {
			a.m.passErrors.Add("", 1)
			a.log.Error("a cleanup policy failed", "repository", r.Name, "error", err.Error())
			continue
		}
		a.log.Info("cleanup", "repository", r.Name, "enforced", rep.Enforced, "versions", len(rep.Remove), "bytes", rep.Bytes, "freed", rep.Freed)
	}
}

func (a *app) pass(ctx context.Context) {
	if !a.holdLease(ctx) {
		return
	}
	a.sweepUploads(ctx)
	a.policies(ctx)
	for i := 0; i < 20 && ctx.Err() == nil; i++ { // a full batch means there is more: go on at once, but give the lease a turn
		if !a.collectOnce(ctx) {
			return
		}
		if ok, err := a.lease.Acquire(ctx); err != nil || !ok {
			return
		}
	}
}

// holdLease asks for the lease of the background work and sets the gauge of the leader; false: this replica does not hold it.
func (a *app) holdLease(ctx context.Context) bool {
	held, err := a.lease.Acquire(ctx)
	if err != nil {
		a.m.leader.Set(0)
		if ctx.Err() == nil {
			a.log.Warn("the lease cannot be asked for", "error", err.Error())
		}
		return false
	}
	if !held {
		a.m.leader.Set(0)
		return false
	}
	a.m.leader.Set(1)
	return true
}

// sweepUploads removes the OCI uploads that nobody finished.
func (a *app) sweepUploads(ctx context.Context) {
	n, err := a.oci.Sweep(ctx, a.cfg.CollectBatch)
	if err != nil {
		a.m.passErrors.Add("", 1)
		if ctx.Err() == nil {
			a.log.Error("the sweep of OCI uploads failed", "error", err.Error())
		}
		return
	}
	if n > 0 {
		a.m.collected.Add("oci_uploads", int64(n))
		a.log.Info("collected", "oci_uploads", n)
	}
}

// collectOnce makes one pass of the collector; true: the batch was full, so there may be more to collect.
func (a *app) collectOnce(ctx context.Context) bool {
	got, err := a.layer.Collect(ctx, a.cfg.CollectBatch)
	a.m.passes.Add("", 1)
	a.m.collected.Add("graves", int64(got.Graves))
	a.m.collected.Add("uploads", int64(got.Uploads))
	a.m.collected.Add("blobs", int64(got.Blobs))
	if err != nil {
		a.m.passErrors.Add("", 1)
		if ctx.Err() == nil {
			a.log.Error("a pass of the collector failed", "error", err.Error())
		}
		return false
	}
	if got.Graves+got.Uploads+got.Blobs > 0 {
		a.log.Info("collected", "graves", got.Graves, "uploads", got.Uploads, "blobs", got.Blobs)
	}
	batch := a.cfg.CollectBatch
	return got.Graves >= batch || got.Uploads >= batch || got.Blobs >= batch
}

// fprintf, fprintln and fprint write to the standard output or error of a command, or to the writer a test gives it. A write that fails there (a closed pipe, a terminal that has gone) has nobody
// to be told, so the error is dropped here, in one place, and not at each of the lines that print.
func fprintf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
func fprintln(w io.Writer, a ...any)               { _, _ = fmt.Fprintln(w, a...) }
func fprint(w io.Writer, a ...any)                 { _, _ = fmt.Fprint(w, a...) }
