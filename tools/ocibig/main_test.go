package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tool is the path of the tool built for the tests. It is built with the go tool and not run as the test binary: a test binary made with -coverpkg of other packages prints "program not built with -cover"
// at its end, after the output that the tests compare.
var tool string

// TestMain builds the tool once.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tool-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	tool = filepath.Join(dir, "tool")
	build := exec.Command("go", "build", "-o", tool, ".")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: go build: %v\n%s", err, out)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// registry is an OCI door of the test: it keeps what is sent to it, as godepot does, and can be told to answer wrongly.
type registry struct {
	mu        sync.Mutex
	uploads   map[string][]byte
	blobs     map[string][]byte
	patches   []string // the Content-Range of each PATCH
	puts      []string // the query of each PUT
	startCode int      // the status of the start of an upload, 0: 202
	patchCode int
	putCode   int
	getCode   int
	corrupt   bool // the whole layer is sent with one byte changed
	badRange  bool // a range is answered with other bytes
	rangeCode int
	gets      atomic.Int64
	ranges    []string
	slow      func(w http.ResponseWriter, r *http.Request, n int64) bool // handles a GET of a layer, and says so
	auth      string
}

func (g *registry) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.auth != "" && r.Header.Get("Authorization") != "Bearer "+g.auth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == "GET" && g.slow != nil && g.slow(w, r, g.gets.Add(1)) {
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		p := r.URL.Path
		switch {
		case r.Method == "POST" && strings.HasSuffix(p, "/blobs/uploads/"):
			g.start(w)
		case r.Method == "PATCH":
			g.patch(w, r)
		case r.Method == "PUT":
			g.put(w, r)
		case r.Method == "GET" && strings.Contains(p, "/blobs/"):
			g.get(w, r, p[strings.LastIndex(p, "/")+1:])
		default:
			w.WriteHeader(404)
		}
	})
}

func lastPart(r *http.Request) string { return r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] }

func (g *registry) start(w http.ResponseWriter) {
	if g.startCode != 0 {
		w.WriteHeader(g.startCode)
		return
	}
	id := strconv.Itoa(len(g.uploads) + 1)
	g.uploads[id] = nil
	w.Header().Set("Location", "/v2/reg/big/blobs/uploads/"+id)
	w.WriteHeader(202)
}

func (g *registry) patch(w http.ResponseWriter, r *http.Request) {
	if g.patchCode != 0 {
		w.WriteHeader(g.patchCode)
		return
	}
	b, _ := io.ReadAll(r.Body)
	g.uploads[lastPart(r)] = append(g.uploads[lastPart(r)], b...)
	g.patches = append(g.patches, r.Header.Get("Content-Range"))
	w.WriteHeader(202)
}

func (g *registry) put(w http.ResponseWriter, r *http.Request) {
	g.puts = append(g.puts, r.URL.RawQuery)
	if g.putCode != 0 {
		w.WriteHeader(g.putCode)
		_, _ = w.Write([]byte("the end of the upload was refused"))
		return
	}
	sum := sha256.Sum256(g.uploads[lastPart(r)])
	d := "sha256:" + hex.EncodeToString(sum[:])
	if r.URL.Query().Get("digest") != d {
		w.WriteHeader(400)
		return
	}
	g.blobs[d] = g.uploads[lastPart(r)]
	w.WriteHeader(201)
}

func (g *registry) get(w http.ResponseWriter, r *http.Request, d string) {
	g.gets.Add(1)
	b, ok := g.blobs[d]
	if !ok {
		w.WriteHeader(404)
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		g.ranges = append(g.ranges, rng)
		var from, to int
		_, _ = fmt.Sscanf(rng, "bytes=%d-%d", &from, &to)
		part := append([]byte(nil), b[from:to+1]...)
		if g.badRange {
			part[0] ^= 1
		}
		code := 206
		if g.rangeCode != 0 {
			code = g.rangeCode
		}
		w.WriteHeader(code)
		_, _ = w.Write(part)
		return
	}
	if g.getCode != 0 {
		w.WriteHeader(g.getCode)
		return
	}
	if g.corrupt {
		b = append([]byte(nil), b...)
		b[len(b)/2] ^= 1
	}
	_, _ = w.Write(b)
}

func newRegistry() *registry {
	return &registry{uploads: map[string][]byte{}, blobs: map[string][]byte{}}
}

var (
	times  = regexp.MustCompile(`\d+(\.\d+)?(ms|µs|s)\b|\d+m\d+(\.\d+)?s`)
	memory = regexp.MustCompile(`peak \d+ kB, now \d+ kB`)
	ptr    = regexp.MustCompile(`0x[0-9a-f]+`)
	date   = regexp.MustCompile(`Date:\[[^\]]*\]`)
)

// run runs the tool as a process and gives its exit code and its output, with the times, the memory and the pointers cut out.
func run(t *testing.T, srv *httptest.Server, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(tool, append([]string{"-url", srv.URL, "-token", "t", "-name", "reg/big"}, args...)...)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	s := memory.ReplaceAllString(string(out), "peak P kB, now N kB")
	s = date.ReplaceAllString(s, "Date:[]")
	s = ptr.ReplaceAllString(s, "PTR")
	return code, times.ReplaceAllString(s, "T")
}

func serve(t *testing.T, g *registry) *httptest.Server {
	t.Helper()
	g.auth = "t"
	srv := httptest.NewServer(g.handler())
	t.Cleanup(srv.Close)
	return srv
}

const d1 = "sha256:ae8d3b7d85b7ed070c773a5f79aae493dd9fd815dcfa3178c91de777f86c008a" // 2 MiB of the generator with the seed 7

func TestAPushAndAPullInOnePatch(t *testing.T) {
	g := newRegistry()
	code, out := run(t, serve(t, g), "-mib", "2")
	want := "memory of godepot before: n/a\n" +
		"pushed 2 MiB (" + d1 + ") in parts of 0 MiB: bytes sent in T, the end of the upload in T; n/a\n" +
		"pulled 2 MiB in T, digest equal: true; n/a\n" +
		"range of 1 KiB from the middle equal: true\n" +
		"digest: " + d1 + "\n"
	if code != 0 || out != want {
		t.Fatalf("%d %q\nwant %q", code, out, want)
	}
	if len(g.patches) != 1 || len(g.puts) != 1 || g.puts[0] != "digest="+d1 || len(g.blobs[d1]) != 2<<20 {
		t.Fatalf("patches %q, puts %q, %d bytes kept", g.patches, g.puts, len(g.blobs[d1]))
	}
}

func TestAPushInPartsKeepsToTheRanges(t *testing.T) {
	for _, c := range []struct {
		mib, chunk string
		want       []string
	}{
		{"5", "2", []string{"0-2097151", "2097152-4194303", "4194304-5242879"}},
		{"4", "2", []string{"0-2097151", "2097152-4194303"}},
		{"1", "4", []string{"0-1048575"}},
	} {
		g := newRegistry()
		code, out := run(t, serve(t, g), "-mib", c.mib, "-chunk-mib", c.chunk, "-no-pull")
		if code != 0 || !strings.Contains(out, "in parts of "+c.chunk+" MiB: bytes sent in T, the end of the upload in T; n/a\n") || strings.Contains(out, "pulled") {
			t.Fatalf("%s/%s: %d %q", c.mib, c.chunk, code, out)
		}
		if strings.Join(g.patches, "|") != strings.Join(c.want, "|") {
			t.Fatalf("%s/%s: patches %q, want %q", c.mib, c.chunk, g.patches, c.want)
		}
	}
}

func TestTheMemoryOfGodepotIsRead(t *testing.T) {
	code, out := run(t, serve(t, newRegistry()), "-mib", "1", "-pid", strconv.Itoa(os.Getpid()))
	if code != 0 || strings.Count(out, "peak P kB, now N kB") != 3 || strings.Contains(out, "n/a") {
		t.Fatalf("%d %q", code, out)
	}
	_, out = run(t, serve(t, newRegistry()), "-mib", "1", "-pid", "999999999")
	if !strings.HasPrefix(out, "memory of godepot before: n/a (open /proc/999999999/status: no such file or directory)\n") {
		t.Fatalf("a process that is not there: %q", out)
	}
}

func TestAPullThatIsNotTheLayerFails(t *testing.T) {
	g := newRegistry()
	g.corrupt = true
	code, out := run(t, serve(t, g), "-mib", "1")
	if code != 1 || !strings.Contains(out, "pulled 1 MiB in T, digest equal: false; n/a\n") || strings.Contains(out, "range") || strings.Contains(out, "digest: ") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestARangeThatIsNotRight(t *testing.T) {
	g := newRegistry()
	g.badRange = true
	code, out := run(t, serve(t, g), "-mib", "1")
	if code != 0 || !strings.Contains(out, "range of 1 KiB from the middle equal: false\ndigest: ") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestEachStepThatFailsStopsTheRunAndSaysWhich(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*registry)
		want string
	}{
		{"start", func(g *registry) { g.startCode = 500 }, "start: <nil> &{500 Internal Server Error"},
		{"patch", func(g *registry) { g.patchCode = 416 }, "patch: <nil> &{416 Requested Range Not Satisfiable"},
		{"put", func(g *registry) { g.putCode = 400 }, "put: &{400 Bad Request"},
		{"get", func(g *registry) { g.getCode = 404 }, "get: <nil> &{404 Not Found"},
		{"range", func(g *registry) { g.rangeCode = 200 }, "range: <nil> &{200 OK"},
	} {
		g := newRegistry()
		c.set(g)
		code, out := run(t, serve(t, g), "-mib", "1")
		if code != 1 || !strings.Contains(out, "\n"+c.want) {
			t.Fatalf("%s: %d %q", c.name, code, out)
		}
		if c.name == "put" && !strings.HasSuffix(out, " the end of the upload was refused\n") {
			t.Fatalf("put: the answer is not shown: %q", out)
		}
	}
	g := newRegistry()
	g.patchCode = 500
	code, out := run(t, serve(t, g), "-mib", "3", "-chunk-mib", "2")
	if code != 1 || !strings.Contains(out, "\npatch at 0: <nil> &{500 Internal Server Error") {
		t.Fatalf("a part that fails: %d %q", code, out)
	}
	code, out = run(t, serve(t, newRegistry()), "-mib", "1", "-token", "nope")
	if code != 1 || !strings.Contains(out, "\nstart: <nil> &{401 Unauthorized") {
		t.Fatalf("a token that is not right: %d %q", code, out)
	}
	srv := serve(t, newRegistry())
	srv.Close()
	if code, out = run(t, srv, "-mib", "1"); code != 1 || !strings.Contains(out, "\nstart: Post ") || !strings.Contains(out, "connect: connection refused <nil>\n") {
		t.Fatalf("a door that is not there: %d %q", code, out)
	}
}

func TestSlowClientsNeedADigest(t *testing.T) {
	for _, n := range []string{"1", "2"} {
		code, out := run(t, serve(t, newRegistry()), "-slow", n)
		if code != 1 || out != "-digest is needed\n" {
			t.Fatalf("%s: %d %q", n, code, out)
		}
	}
}

func TestOnlyA201EndsAnUploadAndTheRangeIsFromTheMiddle(t *testing.T) {
	g := newRegistry()
	g.putCode = 200
	if code, out := run(t, serve(t, g), "-mib", "1"); code != 1 || !strings.Contains(out, "\nput: &{200 OK") {
		t.Fatalf("%d %q", code, out)
	}
	g = newRegistry()
	code, out := run(t, serve(t, g), "-mib", "2")
	if code != 0 || len(g.ranges) != 1 || g.ranges[0] != "bytes=1048576-1049599" {
		t.Fatalf("%d %q: the ranges asked: %q", code, out, g.ranges)
	}
	// the generator is read up to the middle of a layer that is smaller than the buffer that skips
	code, out = run(t, serve(t, newRegistry()), "-mib", "1")
	if code != 0 || !strings.Contains(out, "range of 1 KiB from the middle equal: true\n") {
		t.Fatalf("%d %q", code, out)
	}
}

// Of 4 clients that do not read, the door sends the first two (and ends them), answers 503 to the third and sends the fourth, which it does not end.
func TestSlowClientsAreCountedByWhatTheDoorDoes(t *testing.T) {
	g := newRegistry()
	g.slow = func(w http.ResponseWriter, r *http.Request, n int64) bool {
		switch n {
		case 3:
			w.WriteHeader(503)
			return true
		case 4:
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write(make([]byte, 100))
			return true
		case 5:
			w.WriteHeader(500)
			return true
		}
		w.Header().Set("Content-Length", "10000000")
		_, _ = w.Write(make([]byte, 16<<10))
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		panic(http.ErrAbortHandler)
	}
	srv := serve(t, g)
	start := time.Now()
	code, out := run(t, srv, "-slow", "5", "-digest", "sha256:x", "-hold", "1s")
	// the counts do not depend on which client was which: the fourth sends 100 bytes and, with 4096 read, nothing is left to end it; the fifth is answered 500, which is not a refusal to wait
	if code != 0 || out != "done: open 4, 503 1, ended by godepot 2; n/a\n" {
		t.Fatalf("%d %q", code, out)
	}
	if d := time.Since(start); d < time.Second {
		t.Fatalf("the clients waited %s, the hold is 1s", d)
	}
}

func TestSlowClientsThatAreNotReachedCountNothing(t *testing.T) {
	srv := serve(t, newRegistry())
	srv.Close()
	code, out := run(t, srv, "-slow", "3", "-digest", "sha256:x", "-hold", "1s")
	if code != 0 || out != "done: open 0, 503 0, ended by godepot 0; n/a\n" {
		t.Fatalf("%d %q", code, out)
	}
}

func TestTheGeneratorIsTheSameForTheSameSeed(t *testing.T) {
	r1, r2 := &reader{}, &reader{}
	r1.g, r1.s = newGen(100000, 7)
	r2.g, r2.s = newGen(100000, 7)
	b1, _ := io.ReadAll(r1)
	b2, _ := io.ReadAll(r2)
	if len(b1) != 100000 || string(b1) != string(b2) || r1.s.n != 100000 || r1.s.hex() != r2.s.hex() {
		t.Fatal("the same seed gives other bytes, or not the size asked")
	}
	r3 := &reader{}
	r3.g, r3.s = newGen(100000, 8)
	b3, _ := io.ReadAll(r3)
	if string(b3) == string(b1) || r3.s.hex() == r1.s.hex() {
		t.Fatal("another seed gives the same bytes")
	}
	sum := sha256.Sum256(b1)
	if r1.s.hex() != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatal("the hash is not of the bytes read")
	}
}

func TestTheMemoryIsTheBiggestAndTheNowOfTheProcess(t *testing.T) {
	touch(128 << 20)
	debug.FreeOSMemory()
	m := regexp.MustCompile(`^peak (\d+) kB, now (\d+) kB$`).FindStringSubmatch(hwm(os.Getpid()))
	if m == nil {
		t.Fatalf("%q", hwm(os.Getpid()))
	}
	peak, _ := strconv.Atoi(m[1])
	now, _ := strconv.Atoi(m[2])
	if peak < 128<<10 || now >= peak {
		t.Fatalf("peak %d kB, now %d kB", peak, now)
	}
	if hwm(0) != "n/a" {
		t.Fatal("no process asked for")
	}
}

// touch uses memory of n bytes and lets it go.
func touch(n int) {
	b := make([]byte, n)
	for i := 0; i < len(b); i += 4096 {
		b[i] = 1
	}
}
