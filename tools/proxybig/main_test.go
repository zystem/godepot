package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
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

// layerBytes are the bytes of the layer of the tool: ChaCha8 with the seed 7.
func layerBytes(size int64) []byte {
	var key [32]byte
	key[0] = 7
	b := make([]byte, size)
	_, _ = rand.NewChaCha8(key).Read(b)
	return b
}

// fakeGodepot is a godepot of the test: it refuses the first refuse asks for the layer with 503, and then sends it (a corrupt copy when corrupt says so) after one fetch from the false registry
// (when fetch is true), as a proxy repository does.
type fakeGodepot struct {
	refuse     int64
	retryAfter string
	fetch      bool
	corrupt    func(n int64) bool
	short      bool
	manifest   int // the status of the manifest, 0: 200
	listen     string
	size       int64
	asks       atomic.Int64
	once       sync.Once
}

func (f *fakeGodepot) start(t *testing.T) *httptest.Server {
	t.Helper()
	layer := layerBytes(f.size)
	sum := sha256.Sum256(layer)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/manifests/"):
			if f.manifest != 0 {
				w.WriteHeader(f.manifest)
			}
		case strings.HasSuffix(r.URL.Path, "/blobs/"+digest):
			n := f.asks.Add(1)
			if n <= f.refuse {
				if f.retryAfter != "" {
					w.Header().Set("Retry-After", f.retryAfter)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if f.fetch {
				f.once.Do(func() {
					if resp, err := http.Get("http://" + f.listen + "/v2/big/blobs/" + digest); err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
					}
				})
			}
			body := layer
			if f.corrupt != nil && f.corrupt(n) {
				body = append([]byte(nil), layer...)
				body[len(body)/2] ^= 1
			}
			if f.short {
				body = body[:len(body)-1]
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var (
	times  = regexp.MustCompile(`\d+(\.\d+)?(ms|µs|s)\b|\d+m\d+(\.\d+)?s`)
	memory = regexp.MustCompile(`peak \d+ kB, now \d+ kB`)
)

// ports are the false registry's: each run has its own, below the range of the kernel.
var ports atomic.Int64

func nextListen(t *testing.T) string {
	t.Helper()
	for {
		p := 18300 + ports.Add(1)
		if p >= 32768 {
			t.Fatal("no port is left below 32768")
		}
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		if ln, err := net.Listen("tcp", addr); err == nil {
			_ = ln.Close()
			return addr
		}
	}
}

// run runs the tool as a process and gives its exit code and its output, with the times and the memory cut out.
func run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(tool, args...)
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
	return code, times.ReplaceAllString(s, "T")
}

func args(listen, url string, extra ...string) []string {
	return append([]string{"-listen", listen, "-url", url, "-token", "t", "-name", "up/big", "-mib", "1"}, extra...)
}

const hashed = "layer of 1 MiB, sha256:7a0b5ad8fe5bfdbbb829a5315c91967e8987c3ae530a292319aa41c41c1b226e (hashed in T)\n"

func TestOneClientPullsColdAndThenFromTheCache(t *testing.T) {
	f := &fakeGodepot{fetch: true, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	code, out := run(t, args(f.listen, srv.URL)...)
	want := hashed + "memory of godepot before: n/a\n" +
		"cold pull: first byte after T, the whole layer after T, digest equal: true; the false registry was asked for the layer 1 time(s); memory of godepot: n/a\n" +
		"second pull (the cache): first byte after T, the whole layer after T, digest equal: true; the false registry was asked for the layer 1 time(s) in all; memory of godepot: n/a\n"
	if code != 0 || out != want {
		t.Fatalf("%d %q\nwant %q", code, out, want)
	}
}

func TestTheMemoryOfGodepotIsRead(t *testing.T) {
	f := &fakeGodepot{fetch: true, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	code, out := run(t, args(f.listen, srv.URL, "-pid", fmt.Sprint(os.Getpid()))...)
	if code != 0 || strings.Count(out, "peak P kB, now N kB") != 3 || strings.Contains(out, "n/a") {
		t.Fatalf("%d %q", code, out)
	}
	if _, out := run(t, args(f.listen, srv.URL, "-pid", "999999999")...); !strings.Contains(out, "memory of godepot before: n/a\n") {
		t.Fatalf("a process that is not there: %q", out)
	}
}

func TestOneClientFailsWhenTheUpstreamWasNotAsked(t *testing.T) {
	f := &fakeGodepot{fetch: false, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	code, out := run(t, args(f.listen, srv.URL)...)
	if code != 1 || !strings.Contains(out, "digest equal: true; the false registry was asked for the layer 0 time(s); memory") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestOneClientFailsOnAnyWrongLayer(t *testing.T) {
	for name, f := range map[string]*fakeGodepot{
		"changed byte":                  {fetch: true, size: 1 << 20, corrupt: func(int64) bool { return true }},
		"short layer":                   {fetch: true, size: 1 << 20, short: true},
		"only the first pull is wrong":  {fetch: true, size: 1 << 20, corrupt: func(n int64) bool { return n == 1 }},
		"only the second pull is wrong": {fetch: true, size: 1 << 20, corrupt: func(n int64) bool { return n == 2 }},
	} {
		f.listen = nextListen(t)
		srv := f.start(t)
		code, out := run(t, args(f.listen, srv.URL)...)
		if code != 1 || !strings.Contains(out, "digest equal: false") {
			t.Fatalf("%s: %d %q", name, code, out)
		}
	}
}

func TestARefusedPullIsAskedAgain(t *testing.T) {
	f := &fakeGodepot{refuse: 2, retryAfter: "0", fetch: true, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	code, out := run(t, args(f.listen, srv.URL, "-clients", "3")...)
	want := hashed + "memory of godepot before: n/a\n" +
		"3 clients asked the cold layer: 3 got the whole layer with the right digest, 0 did not (2 answers of 503 with Retry-After were retried); the false registry was asked for the layer 1 time(s); all done after T; memory of godepot: n/a\n"
	if code != 0 || out != want {
		t.Fatalf("%d %q\nwant %q", code, out, want)
	}
}

func TestARefusedPullIsAskedAtMostSixtyOneTimes(t *testing.T) {
	f := &fakeGodepot{refuse: 1000, retryAfter: "0", fetch: true, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	start := time.Now()
	code, out := run(t, args(f.listen, srv.URL)...)
	if d := time.Since(start); d > 30*time.Second { // "Retry-After: 0" is no wait: 122 asks that waited a second each would take two minutes
		t.Fatalf("it took %s", d)
	}
	if code != 1 || !strings.Contains(out, "cold pull: first byte after T, the whole layer after T, digest equal: false;") {
		t.Fatalf("%d %q", code, out)
	}
	if n := f.asks.Load(); n != 122 { // 61 asks for each of the two pulls
		t.Fatalf("godepot was asked %d times, want 122", n)
	}
	f2 := &fakeGodepot{refuse: 1000, retryAfter: "0", fetch: true, size: 1 << 20, listen: nextListen(t)}
	srv2 := f2.start(t)
	code, out = run(t, args(f2.listen, srv2.URL, "-clients", "2")...)
	if code != 1 || !strings.Contains(out, "0 got the whole layer with the right digest, 2 did not (120 answers of 503") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestARefusalWithNoWaitIsAskedAgainAtOnce(t *testing.T) {
	f := &fakeGodepot{refuse: 3, retryAfter: "", fetch: true, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	start := time.Now()
	code, out := run(t, args(f.listen, srv.URL, "-clients", "2")...)
	if code != 0 || !strings.Contains(out, "(3 answers of 503 with Retry-After were retried)") || time.Since(start) > 5*time.Second {
		t.Fatalf("%d %q after %s", code, out, time.Since(start))
	}
}

func TestManyClientsAreCountedOneByOne(t *testing.T) {
	// every second answer is a layer that is not right
	f := &fakeGodepot{fetch: true, size: 1 << 20, listen: nextListen(t), corrupt: func(n int64) bool { return n%2 == 0 }}
	srv := f.start(t)
	code, out := run(t, args(f.listen, srv.URL, "-clients", "4")...)
	if code != 1 || !strings.Contains(out, "4 clients asked the cold layer: 2 got the whole layer with the right digest, 2 did not (0 answers") {
		t.Fatalf("%d %q", code, out)
	}
	// all right, but godepot never asked the false registry
	g := &fakeGodepot{fetch: false, size: 1 << 20, listen: nextListen(t)}
	srv = g.start(t)
	code, out = run(t, args(g.listen, srv.URL, "-clients", "2")...)
	if code != 1 || !strings.Contains(out, "2 got the whole layer with the right digest, 0 did not (0 answers of 503 with Retry-After were retried); the false registry was asked for the layer 0 time(s)") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestTheRunStopsAtOnceWhenItCannotStart(t *testing.T) {
	f := &fakeGodepot{manifest: http.StatusUnauthorized, size: 1 << 20, listen: nextListen(t)}
	srv := f.start(t)
	code, out := run(t, args(f.listen, srv.URL)...)
	if code != 1 || !strings.HasPrefix(out, hashed+"manifest: <nil> &{401 Unauthorized") || strings.Contains(out, "memory of godepot before") {
		t.Fatalf("a manifest that is refused: %d %q", code, out)
	}
	code, out = run(t, args(f.listen, "http://127.0.0.1:1")...)
	if code != 1 || !strings.HasPrefix(out, hashed+"manifest: Get \"http://127.0.0.1:1/v2/up/big/manifests/v\": dial tcp 127.0.0.1:1: connect: connection refused <nil>") {
		t.Fatalf("godepot that is not there: %d %q", code, out)
	}
	ln, err := net.Listen("tcp", f.listen)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	code, out = run(t, args(f.listen, srv.URL)...)
	if code != 1 || !strings.HasPrefix(out, hashed+"listen: listen tcp "+f.listen+": bind: address already in use") {
		t.Fatalf("a port that is taken: %d %q", code, out)
	}
}

// askRegistry gives a false registry on a server and a function that asks it.
func askRegistry(t *testing.T) (*registry, func(method, path string) (int, http.Header, string)) {
	t.Helper()
	g := newRegistry("sha256:abc", 7)
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	*name = "up/big"
	g.image = "big"
	return g, func(method, path string) (int, http.Header, string) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
}

func TestTheFalseRegistryAnswersTheManifest(t *testing.T) {
	g, get := askRegistry(t)
	code, h, body := get("GET", "/v2/big/manifests/v")
	if code != 200 || h.Get("Docker-Content-Digest") != g.mdigest || h.Get("Content-Length") != fmt.Sprint(len(g.manifest)) || body != string(g.manifest) ||
		!strings.HasPrefix(h.Get("Content-Type"), "application/vnd.oci.image.manifest.v1+json") {
		t.Fatalf("manifest: %d %v %q", code, h, body)
	}
	if !strings.Contains(body, `"size":7`) || !strings.Contains(body, fmt.Sprintf(`"mediaType":"application/vnd.oci.image.config.v1+json","size":%d}`, len(g.config))) {
		t.Fatalf("the sizes in the manifest: %q", body)
	}
	if code, h, body = get("HEAD", "/v2/big/manifests/v"); code != 200 || body != "" || h.Get("Content-Length") != fmt.Sprint(len(g.manifest)) {
		t.Fatalf("manifest by HEAD: %d %v %q", code, h, body)
	}
	if g.otherGets.Load() != 2 || g.layerGets.Load() != 0 {
		t.Fatalf("counts: layer %d, other %d", g.layerGets.Load(), g.otherGets.Load())
	}
}

func TestTheFalseRegistryAnswersTheConfigAndRefusesTheRest(t *testing.T) {
	g, get := askRegistry(t)
	if code, _, body := get("GET", "/v2/big/blobs/"+g.cdigest); code != 200 || body != string(g.config) {
		t.Fatalf("config: %d %q", code, body)
	}
	for _, p := range []string{"/v2/big/blobs/sha256:other", "/v2/other/manifests/v", "/v2/"} {
		if code, _, _ := get("GET", p); code != 404 {
			t.Fatalf("%s: %d", p, code)
		}
	}
	if g.layerGets.Load() != 0 || g.otherGets.Load() != 1 {
		t.Fatalf("counts: layer %d, other %d", g.layerGets.Load(), g.otherGets.Load())
	}
}

func TestTheFalseRegistryAnswersTheLayer(t *testing.T) {
	g, get := askRegistry(t)
	*rate = 100
	if code, h, body := get("HEAD", "/v2/big/blobs/sha256:abc"); code != 200 || body != "" || h.Get("Content-Length") != "7" || g.layerGets.Load() != 1 {
		t.Fatalf("layer by HEAD: %d %v %q", code, h, body)
	}
	if code, _, body := get("GET", "/v2/big/blobs/sha256:abc"); code != 200 || body != string(layerBytes(7)) || g.layerGets.Load() != 2 {
		t.Fatalf("layer: %d %q", code, body)
	}
}

func TestStreamIsTheSameForTheSameSeedAndKeepsToTheRate(t *testing.T) {
	var a, b strings.Builder
	if err := stream(&a, 600<<10, 7, 0, nil); err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	_ = stream(&b, 600<<10, 7, 0, h)
	if a.String() != b.String() || a.Len() != 600<<10 || a.String() != string(layerBytes(600<<10)) {
		t.Fatal("the same seed gives other bytes, or not the bytes asked")
	}
	if hex.EncodeToString(h.Sum(nil)) != fmt.Sprintf("%x", sha256.Sum256([]byte(a.String()))) {
		t.Fatal("the hash is not of the bytes sent")
	}
	var c strings.Builder
	_ = stream(&c, 1, 8, 0, nil)
	if c.String() == a.String()[:1] && func() bool {
		var d strings.Builder
		_ = stream(&d, 64, 8, 0, nil)
		return d.String() == a.String()[:64]
	}() {
		t.Fatal("another seed gives the same bytes")
	}
	start := time.Now()
	_ = stream(io.Discard, 300<<10, 7, 600<<10, nil) // 300 KiB at 600 KiB a second: half a second
	if d := time.Since(start); d < 400*time.Millisecond || d > 3*time.Second {
		t.Fatalf("300 KiB at 600 KiB a second took %s", d)
	}
	if err := stream(failingWriter{}, 10, 7, 0, nil); err == nil {
		t.Fatal("a write that fails is not told")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestAPullSaysWhenTheFirstByteCameAndWhenTheLast(t *testing.T) {
	layer := layerBytes(1 << 20)
	sum := sha256.Sum256(layer)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(layer)))
		_, _ = w.Write(layer[:1000])
		w.(http.Flusher).Flush()
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write(layer[1000:])
	}))
	defer srv.Close()
	*url, *token, *name = srv.URL, "t", "up/big"
	c := &client{layer: digest, size: 1 << 20}
	first, total, ok := c.pull()
	if !ok || first <= 0 || first > 300*time.Millisecond || total < 400*time.Millisecond || total < first {
		t.Fatalf("first %s, total %s, ok %v", first, total, ok)
	}
	c2 := &client{layer: digest, size: 1<<20 + 1}
	if _, _, ok := c2.pull(); ok {
		t.Fatal("a layer of another size is taken")
	}
}

func TestTheMemoryIsTheBiggestAndTheNowOfTheProcess(t *testing.T) {
	touch(128 << 20)
	debug.FreeOSMemory()
	got := hwm(os.Getpid())
	m := regexp.MustCompile(`^peak (\d+) kB, now (\d+) kB$`).FindStringSubmatch(got)
	if m == nil {
		t.Fatalf("%q", got)
	}
	peak, now := atoi(m[1]), atoi(m[2])
	if peak < 128<<10 || now >= peak {
		t.Fatalf("peak %d kB, now %d kB", peak, now)
	}
	if hwm(0) != "n/a" || hwm(999999999) != "n/a" {
		t.Fatal("a process that is not there")
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// touch uses memory of n bytes and lets it go.
func touch(n int) {
	b := make([]byte, n)
	for i := 0; i < len(b); i += 4096 {
		b[i] = 1
	}
}
