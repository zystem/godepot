package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/blobgate"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/rqtest"
)

// tool is the path of the tool built for the tests. It is built with the go tool and run as a process, as a person runs it: it reads the memory of a process, kills one, and ends with os.Exit.
var tool string

// TestMain builds the tool once.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "probe-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	tool = filepath.Join(dir, "probe")
	if out, err := exec.Command("go", "build", "-o", tool, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: go build: %v\n%s", err, out)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// The tool is for a stand that it may empty: it drops the tables it knows, wipes the tenant, and the tests of the other packages make their tables again when they start. The tables of the stand are
// all dropped before each run (but exec_marks, which the client of the database keeps for itself), since the tool drops only the tables of the first steps of the schema and then fails on the others that are there.
func clearDatabase(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	db := meta.NewRqlite(rqtest.URL(t))
	rows, err := db.Query(ctx, meta.S("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'exec_marks'"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(ctx, meta.S(`DROP TABLE IF EXISTS "`+r[0].(string)+`"`)); err != nil {
			t.Fatal(err)
		}
	}
}

// keysInTheStore counts the keys of the tenant in the store.
func keysInTheStore(t *testing.T) int {
	t.Helper()
	store := os.Getenv("GODEPOT_BLOBGATE_STORE")
	if store == "" {
		store = "main" // as the tool does
	}
	st := blobgate.New(os.Getenv("GODEPOT_BLOBGATE_URL"), os.Getenv("GODEPOT_BLOBGATE_TENANT"), os.Getenv("GODEPOT_BLOBGATE_SECRET"), store)
	n := 0
	if err := st.List(context.Background(), "", func(blob.Entry) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

// standForProbe gives the stand a directory with a pid file that names this test process: the tool reads the memory of that process, and resets its peak, as it does for the program of blobgate.
func standForProbe(t *testing.T) string {
	t.Helper()
	for _, k := range []string{"GODEPOT_RQLITE_URL", "GODEPOT_BLOBGATE_URL", "GODEPOT_BLOBGATE_TENANT", "GODEPOT_BLOBGATE_SECRET"} {
		if os.Getenv(k) == "" {
			t.Skip(k + " is not set (tools/test/blobgate-stand.py)")
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

type probeRun struct {
	code   int
	lines  []string // what it said, with the time at the start of each line cut off
	stderr string
}

var clock = regexp.MustCompile(`^\d\d:\d\d:\d\d `)

// runProbe runs the tool with the environment of the stand, and these changes: "K=V" sets, "K" removes.
func runProbe(t *testing.T, env []string, cwd string, args ...string) probeRun {
	t.Helper()
	cmd := exec.Command(tool, args...)
	cmd.Dir = cwd
	drop := map[string]bool{}
	for _, e := range env {
		drop[strings.SplitN(e, "=", 2)[0]] = true
	}
	for _, kv := range os.Environ() {
		if !drop[strings.SplitN(kv, "=", 2)[0]] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for _, e := range env {
		if strings.Contains(e, "=") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
		if l != "" {
			lines = append(lines, clock.ReplaceAllString(l, ""))
		}
	}
	return probeRun{code, lines, strings.TrimSpace(errb.String())}
}

const (
	num = `[0-9][0-9.,]*`
	dur = `[0-9][0-9.]*(?:ns|µs|ms|s|m)`
)

// expect checks that the lines are these patterns, one for each line, each a whole line. A pattern is a regular expression, with num and dur for a measurement.
func expect(t *testing.T, got []string, patterns ...string) {
	t.Helper()
	if len(got) != len(patterns) {
		t.Errorf("%d lines, want %d:\n%s", len(got), len(patterns), strings.Join(got, "\n"))
		return
	}
	for i, p := range patterns {
		if !regexp.MustCompile("^" + p + "$").MatchString(got[i]) {
			t.Errorf("line %d:\n  got  %q\n  want %q", i+1, got[i], p)
		}
	}
}

func TestBigObject(t *testing.T) {
	dir := standForProbe(t)
	clearDatabase(t)
	r := runProbe(t, []string{"GODEPOT_STAND_DIR=" + dir}, "", "big", "-mib", "16")
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("%d %q\n%s", r.code, r.stderr, strings.Join(r.lines, "\n"))
	}
	expect(t, r.lines,
		`free on the disk of the stand: `+num+` GiB; object: 16 MiB`,
		`ingest \(stream of unknown length, put \+ link \+ delete of the staged key\): `+dur+` = `+num+` MiB/s; blobgate peak RSS `+num+` MiB; free `+num+` GiB`,
		`read of all, digest equal: `+dur+` = `+num+` MiB/s; blobgate peak RSS `+num+` MiB`,
		`20 reads of 8 MiB at random offsets: p50 `+dur+`, max `+dur,
		`the same bytes again: `+dur+` \(the stream is sent again, the digest is the same: true\); free on disk changed by -?`+num+` GiB`,
		`collected: `+dur+`; free on the disk `+num+` GiB \(it was `+num+` at the start of the stand\)`,
		`keys left in the store: 0`)
	if n := keysInTheStore(t); n != 0 {
		t.Errorf("%d keys are left in the store", n)
	}
}

func TestSlowReaders(t *testing.T) {
	dir := standForProbe(t)
	clearDatabase(t)
	r := runProbe(t, []string{"GODEPOT_STAND_DIR=" + dir}, "", "slow", "-readers", "2", "-mib", "8", "-kbps", "1024", "-dur", "2s")
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("%d %q\n%s", r.code, r.stderr, strings.Join(r.lines, "\n"))
	}
	expect(t, r.lines,
		`no slow readers: a fast read of a small blob p50 `+dur+` max `+dur+`; a fast read of the 8 MiB object `+dur,
		`2 slow readers of 1024 KiB/s for 2s: 2 got their first byte \(time to it p50 `+dur+`, max `+dur+`\); `+num+` MiB went through; blobgate peak RSS `+num+` MiB \(now `+num+`\)`,
		`a fast read of a small blob meanwhile: (?:[1-9]|1[0-2]) done, 0 failed; p50 `+dur+` p95 `+dur+` max `+dur+`; 0 took more than a second`)
}

func TestManyObjects(t *testing.T) {
	dir := standForProbe(t)
	for _, flags := range [][]string{{}, {"-seq"}, {"-unique"}, {"-seq", "-unique"}} {
		clearDatabase(t)
		r := runProbe(t, []string{"GODEPOT_STAND_DIR=" + dir}, "", append([]string{"many", "-n", "300", "-c", "4", "-every", "20ms"}, flags...)...)
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("%v: %d %q\n%s", flags, r.code, r.stderr, strings.Join(r.lines, "\n"))
		}
		var rest []string
		for _, l := range r.lines {
			if regexp.MustCompile(`^` + num + ` of 300 written; ` + num + `/s over the last 30 s; blobgate RSS ` + num + ` MiB$`).MatchString(l) {
				continue // how many of these there are depends on the time
			}
			rest = append(rest, l)
		}
		expect(t, rest,
			`300 objects of 100 bytes written by 4 writers: `+dur+` = `+num+`/s; blobgate peak RSS `+num+` MiB`,
			`a listing of all: 300 keys in `+dur+` \(`+num+` keys/s\)`,
			`20 listings of one shard \(1 keys each on average\), the way Reconcile does: p50 `+dur+` max `+dur+`; a full Reconcile would take about `+dur,
			`500 reads of random objects while all are there: p50 `+dur+` p99 `+dur,
			`deleted all: `+dur+` = `+num+`/s`)
		if n := keysInTheStore(t); n != 0 {
			t.Errorf("%v: %d keys are left in the store after the objects were deleted", flags, n)
		}
	}
}

// The kill steps kill the program of blobgate, so they need the stand that runs the program (BLOBGATE_BIN), not the image, and its directory (GODEPOT_STAND_DIR):
//
//	eval "$(BLOBGATE_BIN=/path/to/blobgate GODEPOT_STAND_DIR=/some/dir tools/test/blobgate-stand.py start)"; GODEPOT_STAND_DIR=/some/dir BLOBGATE_BIN=/path/to/blobgate go test ./tools/probe
//
// It takes several minutes, so the CI job that runs the stand with the image does not run it, and says so: the test is skipped there, and it is run where the program of blobgate is.
func TestKillSteps(t *testing.T) {
	standForProbe(t)
	dir := os.Getenv("GODEPOT_STAND_DIR")
	if os.Getenv("BLOBGATE_BIN") == "" || dir == "" {
		t.Skip("the kill steps are not run: they kill the program of blobgate, so they need the stand that runs it (BLOBGATE_BIN and GODEPOT_STAND_DIR, see the comment of this test); the stand of the CI job runs the image")
	}
	if _, err := os.Stat(filepath.Join(dir, "pid")); err != nil {
		t.Skip("the kill steps are not run: " + err.Error())
	}
	clearDatabase(t)
	r := runProbe(t, nil, "../..", "kill") // the script of the stand is tools/test/blobgate-stand.py, from the root of the repository
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("%d %q\n%s", r.code, r.stderr, strings.Join(r.lines, "\n"))
	}
	var want []string
	for _, name := range []string{"during the write of the bytes", "after the write, before the claim", "after the claim, before the link", "after the link, before the row is live", "after the row is live, before the staged copy is deleted"} {
		want = append(want,
			`--- kill -9 of blobgate `+regexp.QuoteMeta(name),
			`the first try ended: .+ \(killed: true\)`,
			`blobgate is up again`,
			`the second try: ok; the blob reads back equal: true`,
			`reconcile: \{Missing:\[\] Strays:`+num+` Checked:`+num+`\} no error`,
			`RESULT: nothing is left, in the store or in the database`)
	}
	expect(t, r.lines, want...)
}

// What the tool says when it cannot start, or a step fails.
func TestWhatIsToldWhenItCannotRun(t *testing.T) {
	dir := standForProbe(t)
	clearDatabase(t)
	good := []string{"GODEPOT_STAND_DIR=" + dir}
	cases := []struct {
		name string
		env  []string
		cwd  string
		args []string
		want string // the start of what is said on the standard error
	}{
		{"no subcommand", good, "", nil, "probe: usage: probe big|slow|many|kill [flags]"},
		{"a subcommand that is not there", good, "", []string{"nope"}, `probe: no probe "nope"`},
		{"no database", append([]string{"GODEPOT_RQLITE_URL"}, good...), "", []string{"big"}, "probe: GODEPOT_RQLITE_URL is not set: eval the output of tools/test/blobgate-stand.py start"},
		{"no blobgate", append([]string{"GODEPOT_BLOBGATE_URL"}, good...), "", []string{"big"}, "probe: GODEPOT_BLOBGATE_URL is not set: "},
		{"no tenant", append([]string{"GODEPOT_BLOBGATE_TENANT"}, good...), "", []string{"slow"}, "probe: GODEPOT_BLOBGATE_TENANT is not set: "},
		{"no secret", append([]string{"GODEPOT_BLOBGATE_SECRET"}, good...), "", []string{"many"}, "probe: GODEPOT_BLOBGATE_SECRET is not set: "},
		{"a store that is not there", append([]string{"GODEPOT_BLOBGATE_STORE=no-such-store"}, good...), "", []string{"kill"}, "probe: the store: "},
		{"no pid file", []string{"GODEPOT_STAND_DIR=" + t.TempDir()}, "", []string{"big", "-mib", "16"}, "probe: no pid file in "},
		{"a script that fails", append([]string{"GODEPOT_STAND_SCRIPT=/bin/false"}, good...), "", []string{"kill"}, "probe: stand script kill-blobgate: exit status 1:"},
		{"the script of the repository, from a folder that has none", append([]string{"GODEPOT_STAND_SCRIPT"}, good...), t.TempDir(), []string{"kill"}, "probe: stand script kill-blobgate: fork/exec tools/test/blobgate-stand.py: no such file or directory"},
	}
	for _, c := range cases {
		clearDatabase(t)
		r := runProbe(t, c.env, c.cwd, c.args...)
		if r.code != 1 || !strings.HasPrefix(r.stderr, c.want) {
			t.Errorf("%s: code %d, told %q, want it to start with %q", c.name, r.code, r.stderr, c.want)
		}
	}
}
