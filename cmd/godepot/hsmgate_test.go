package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/seal"
)

// hsmgateStandIn answers the Transit calls of the client as hsmgate does (PUT /v1/transit/encrypt|decrypt/<key>, a JSON body, the context in base64), binding each ciphertext to its context.
// Stopped, it is a service that is down. It does not seal anything: this is the wire, not the cryptography.
type hsmgateStandIn struct {
	*httptest.Server
	mu       sync.Mutex
	down     bool // the connection is dropped, as by a service that is not there
	n        int
	table    map[string][2]string // ciphertext -> context, plain
	contexts []string
}

func newHsmgateStandIn(t *testing.T) *hsmgateStandIn {
	t.Helper()
	h := &hsmgateStandIn{table: map[string][2]string{}}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.down {
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = c.Close()
			}
			return
		}
		reply := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		var in struct{ Plaintext, Ciphertext, Context string }
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &in)
		ctx, _ := base64.StdEncoding.DecodeString(in.Context)
		h.contexts = append(h.contexts, string(ctx))
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/transit/encrypt/"):
			plain, _ := base64.StdEncoding.DecodeString(in.Plaintext)
			h.n++
			ct := fmt.Sprintf("vault:v1:%06d", h.n)
			h.table[ct] = [2]string{string(ctx), string(plain)}
			reply(200, map[string]any{"data": map[string]any{"ciphertext": ct}})
		case strings.HasPrefix(r.URL.Path, "/v1/transit/decrypt/"):
			e, ok := h.table[in.Ciphertext]
			if !ok || e[0] != string(ctx) {
				reply(403, map[string]any{"errors": []string{"the context does not match"}})
				return
			}
			reply(200, map[string]any{"data": map[string]any{"plaintext": base64.StdEncoding.EncodeToString([]byte(e[1]))}})
		default:
			reply(404, map[string]any{"errors": []string{"no such path"}})
		}
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hsmgateStandIn) setDown(down bool) {
	h.mu.Lock()
	h.down = down
	h.mu.Unlock()
}

// sawContext says whether a call came with this context.
func (h *hsmgateStandIn) sawContext(want string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.contexts {
		if c == want {
			return true
		}
	}
	return false
}

func hsmgateEnv(t *testing.T, url string) {
	t.Helper()
	dummy := filepath.Join(t.TempDir(), "unused.pem") // the client reads no certificate for a plain http address of loopback
	if err := os.WriteFile(dummy, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GODEPOT_HSMGATE_URL", url)
	t.Setenv("GODEPOT_HSMGATE_KEY", "godepot")
	t.Setenv("GODEPOT_HSMGATE_CERT", dummy)
	t.Setenv("GODEPOT_HSMGATE_KEYFILE", dummy)
}

func TestHsmgateSettings(t *testing.T) {
	base := map[string]string{"GODEPOT_RQLITE_URL": "http://r:4001", "GODEPOT_BLOBGATE_URL": "http://b:18090", "GODEPOT_BLOBGATE_TENANT": "t"}
	load := func(extra map[string]string) (*Config, error) {
		return loadConfig(func(k string) string {
			if v, ok := extra[k]; ok {
				return v
			}
			return base[k]
		})
	}
	hs := map[string]string{"GODEPOT_HSMGATE_URL": "https://hsmgate:8443", "GODEPOT_HSMGATE_KEY": "godepot", "GODEPOT_HSMGATE_CERT": "/c", "GODEPOT_HSMGATE_KEYFILE": "/k"}
	with := func(m ...map[string]string) map[string]string {
		out := map[string]string{}
		for _, x := range m {
			for k, v := range x {
				out[k] = v
			}
		}
		return out
	}
	for _, c := range []struct {
		name string
		env  map[string]string
		want string // "" is accepted
	}{
		{"a plain secret, as before", with(map[string]string{"GODEPOT_BLOBGATE_SECRET": "a-godepot-secret-16-chars"}), ""},
		{"an unknown mode", with(map[string]string{"GODEPOT_BLOBGATE_SECRET": "a-godepot-secret-16-chars", "GODEPOT_SEAL_MODE": "vault"}), "GODEPOT_SEAL_MODE is \"vault\""},
		{"hsmgate-rows with no settings of hsmgate", with(map[string]string{"GODEPOT_BLOBGATE_SECRET": "a-godepot-secret-16-chars", "GODEPOT_SEAL_MODE": "hsmgate-rows"}), "GODEPOT_HSMGATE_URL is required"},
		{"hsmgate-rows with them", with(hs, map[string]string{"GODEPOT_BLOBGATE_SECRET": "a-godepot-secret-16-chars", "GODEPOT_SEAL_MODE": "hsmgate-rows"}), ""},
		{"a sealed secret with no settings of hsmgate", with(map[string]string{"GODEPOT_BLOBGATE_SECRET_SEALED": "vault:v1:abc"}), "GODEPOT_HSMGATE_KEY is required"},
		{"a sealed secret", with(hs, map[string]string{"GODEPOT_BLOBGATE_SECRET_SEALED": "vault:v1:abc"}), ""},
		{"both the plain and the sealed secret", with(hs, map[string]string{"GODEPOT_BLOBGATE_SECRET_SEALED": "vault:v1:abc", "GODEPOT_BLOBGATE_SECRET": "a-godepot-secret-16-chars"}), "say which one is meant"},
		{"no secret at all", with(), "GODEPOT_BLOBGATE_SECRET_SEALED"},
	} {
		_, err := load(c.env)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// The whole of it through the commands and the program: a tenant secret sealed by hsmgate opens at start and blobgate is used with it, the secrets move to hsmgate and back, a replica in the wrong mode is
// refused, and with hsmgate down what has to be opened is answered 503 seal_unavailable. The service is a stand-in on a loopback address; docs/hsmgate.md says what was run against the real one.
func TestHsmgateModes(t *testing.T) {
	hsmgateModes(t, newHsmgateStandIn(t))
}

// hsmService is the hsmgate that hsmgateModes runs against: the stand-in, or the real service (TestHsmgateModesWithTheRealService).
type hsmService interface {
	setup(t *testing.T) Hsmgate // sets the GODEPOT_HSMGATE_* variables of the program, and returns the same settings
	setDown(down bool)          // the service is not there; false: it is there again (the same key)
	sawContext(want string) bool
}

func (h *hsmgateStandIn) setup(t *testing.T) Hsmgate {
	hsmgateEnv(t, h.URL)
	return Hsmgate{URL: h.URL, Key: "godepot", CertFile: "x", KeyFile: "x"}
}

// modesRun is one run of hsmgateModes: what its steps share.
type modesRun struct {
	t            *testing.T
	hs           hsmService
	hcfg         Hsmgate
	ctx          context.Context
	db           *meta.Rqlite
	h            *seal.Hsmgate // the client of hsmgate, made when the database is in the mode hsmgate-rows
	keyFile      string
	tenantSecret string
	sealed       string // the tenant secret, sealed by hsmgate
}

func hsmgateModes(t *testing.T, hs hsmService) {
	standEnv(t)
	m := &modesRun{t: t, hs: hs, ctx: context.Background(), hcfg: hs.setup(t)}
	m.keyFile = os.Getenv("GODEPOT_SEAL_KEY_FILE")
	m.tenantSecret = os.Getenv("GODEPOT_BLOBGATE_SECRET")
	if err := os.Remove(m.keyFile); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	m.sealTheTenantSecret()
	m.validateWithTheSealedSecret()
	m.makeALocalDatabase()
	m.moveToHsmgate()
	m.serveInTheModeHsmgateRows()
	m.backToTheKeyFile()
}

// read gives a secret of a store, and stops the test when it cannot.
func (m *modesRun) read(s *seal.Store, name string) string {
	m.t.Helper()
	v, _, err := s.Get(m.ctx, name)
	if err != nil {
		m.t.Fatalf("%s: %v", name, err)
	}
	return v
}

// sealTheTenantSecret seals it from the command line: the context names the tenant, and only an opened-again value is printed.
func (m *modesRun) sealTheTenantSecret() {
	t := m.t
	stdinWas := stdin
	stdin = strings.NewReader(m.tenantSecret + "\n")
	code, out, errs := runCmd("seal-blobgate-secret")
	stdin = stdinWas
	m.sealed = strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(m.sealed, "vault:v1:") || !m.hs.sawContext("godepot/blobgate-secret/v1|"+os.Getenv("GODEPOT_BLOBGATE_TENANT")) {
		t.Fatalf("seal-blobgate-secret: %d %q %q", code, out, errs)
	}
	if strings.Contains(out+errs, m.tenantSecret) {
		t.Fatal("the secret was printed")
	}
	stdin = strings.NewReader("short\n")
	if code, _, errs := runCmd("seal-blobgate-secret"); code != exitFailed || !strings.Contains(errs, "at least 16") {
		t.Fatalf("a short secret: %d %q", code, errs)
	}
	stdin = stdinWas
}

// validateWithTheSealedSecret runs a program with only the sealed secret: validate opens it and uses blobgate with it; both given is refused.
func (m *modesRun) validateWithTheSealedSecret() {
	t := m.t
	t.Setenv("GODEPOT_BLOBGATE_SECRET", "")
	t.Setenv("GODEPOT_BLOBGATE_SECRET_SEALED", m.sealed)
	code, out, errs := runCmd("validate")
	if code != 0 || !strings.Contains(out, "blobgate secret: sealed by hsmgate, and opened") || !strings.Contains(out, "store: ok") {
		t.Fatalf("validate with the sealed secret: %d %q %q", code, out, errs)
	}
	t.Setenv("GODEPOT_BLOBGATE_SECRET", m.tenantSecret)
	if code, _, errs = runCmd("validate"); code != exitFailed || !strings.Contains(errs, "say which one is meant") {
		t.Fatalf("both secrets: %d %q", code, errs)
	}
	t.Setenv("GODEPOT_BLOBGATE_SECRET", "")
	t.Setenv("GODEPOT_BLOBGATE_SECRET_SEALED", "vault:v1:000000-not-ours")
	if code, _, errs = runCmd("validate"); code != exitFailed || !strings.Contains(errs, "GODEPOT_BLOBGATE_SECRET_SEALED") {
		t.Fatalf("a ciphertext that does not open: %d %q", code, errs)
	}
	t.Setenv("GODEPOT_BLOBGATE_SECRET_SEALED", m.sealed)
}

// makeALocalDatabase makes a database in the mode local, with passwords in it (and the proxy repositories that two of them are for).
func (m *modesRun) makeALocalDatabase() {
	t := m.t
	m.db = meta.NewRqlite(os.Getenv("GODEPOT_RQLITE_URL"))
	putSettings(t, `{"repositories": [
	  {"name": "hub", "format": "raw", "kind": "proxy", "upstream": {"url": "https://example.org", "username": "u"}},
	  {"name": "npm", "format": "npm", "kind": "proxy", "upstream": {"url": "https://registry.npmjs.org"}}], "grants": []}`, nil)
	key, _, err := seal.Open(m.ctx, m.db, m.keyFile, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	local := &seal.Store{DB: m.db, Key: key}
	for name, v := range map[string]string{"upstream/hub": "hub-password-hub", "ldap": "directory-password"} {
		if err := local.Set(m.ctx, name, v, "root"); err != nil {
			t.Fatal(err)
		}
	}
}

// moveToHsmgate moves the secrets: a dry run writes nothing, the real one moves both, a second one has nothing to do; a replica in the mode local is refused.
func (m *modesRun) moveToHsmgate() {
	t := m.t
	code, out, errs := runCmd("reseal", "-to", "hsmgate-rows", "-dry-run")
	if code != 0 || !strings.Contains(out, "dry run: 2 secrets") || !strings.Contains(out, "nothing was written") {
		t.Fatalf("dry run: %d %q %q", code, out, errs)
	}
	t.Logf("reseal -to hsmgate-rows -dry-run:\n%s", out)
	if code, out, _ := runCmd("validate"); code != 0 || !strings.Contains(out, "seal key: ok") {
		t.Fatalf("the database must still be in the mode local after a dry run: %d %q", code, out)
	}
	if code, out, errs = runCmd("reseal", "-to", "hsmgate-rows"); code != 0 || !strings.Contains(out, "2 secrets are sealed by hsmgate") {
		t.Fatalf("reseal -to hsmgate-rows: %d %q %q", code, out, errs)
	}
	t.Logf("reseal -to hsmgate-rows:\n%s", out)
	if code, out, _ = runCmd("reseal", "-to", "hsmgate-rows"); code != 0 || !strings.Contains(out, "nothing to do") {
		t.Fatalf("a second move: %d %q", code, out)
	}
	// a replica that is still in the mode local is refused, and says what to do
	if code, _, errs = runCmd("validate"); code != exitFailed || !strings.Contains(errs, "sealed by hsmgate") || !strings.Contains(errs, "GODEPOT_SEAL_MODE=hsmgate-rows") {
		t.Fatalf("validate in the wrong mode: %d %q", code, errs)
	}
	t.Logf("validate in the mode local, the database in hsmgate-rows:\n%s", errs)
	m.validateInTheModeHsmgateRows()
}

// validateInTheModeHsmgateRows switches the mode on, with no key file at all, and reads the moved passwords.
func (m *modesRun) validateInTheModeHsmgateRows() {
	t := m.t
	t.Setenv("GODEPOT_SEAL_MODE", "hsmgate-rows")
	t.Setenv("GODEPOT_SEAL_KEY_FILE", "")
	code, out, errs := runCmd("validate")
	if code != 0 || !strings.Contains(out, "seal: hsmgate-rows") {
		t.Fatalf("validate in hsmgate-rows: %d %q %q", code, out, errs)
	}
	t.Logf("validate in hsmgate-rows:\n%s", out)
	h, err := newHsmgate(m.hcfg)
	if err != nil {
		t.Fatal(err)
	}
	m.h = h
	rows := &seal.Store{DB: m.db, Hsm: h}
	if m.read(rows, "upstream/hub") != "hub-password-hub" || m.read(rows, "ldap") != "directory-password" {
		t.Fatal("the passwords after the move")
	}
	if !m.hs.sawContext(seal.RowContext("upstream/hub")) {
		t.Fatal("the context of a row was not sent")
	}
}

// adminToken makes an administrator and a token of his, and gives the token.
func (m *modesRun) adminToken() string {
	t := m.t
	admin := fmt.Sprintf("hsm-admin-%d", time.Now().UnixNano())
	if code, _, errs := runCmd("new-account", admin, "-admin"); code != 0 {
		t.Fatalf("new-account: %d %q", code, errs)
	}
	code, out, errs := runCmd("new-token", admin, "-life", "1h", "-repositories", "*", "-actions", "admin")
	tok := strings.TrimSpace(out)
	if code != 0 || tok == "" {
		t.Fatalf("new-token: %d %q", code, errs)
	}
	return tok
}

// startServing runs the program on the ports below 32768, waits until it is ready, and gives the function that stops it (it may be called twice).
func (m *modesRun) startServing() (stop func()) {
	t := m.t
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18192, 18193 // below 32768
	a := newApp(cfg, io.Discard, io.Discard)
	sctx, stopServing := context.WithCancel(m.ctx)
	done := make(chan error, 1)
	go func() { done <- a.serve(sctx) }()
	stopped := false
	stop = func() {
		stopServing()
		if !stopped {
			ended(t, done)
			stopped = true
		}
	}
	for i := 0; ; i++ {
		resp, err := http.Get("http://127.0.0.1:18192/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return stop
			}
		}
		if i == 300 {
			stop()
			t.Fatal("godepot did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// putCredential gives a password through the API and says the status and the body.
func (m *modesRun) putCredential(tok, name, value string) (int, string) {
	req, _ := http.NewRequest("PUT", "http://127.0.0.1:18192/api/v1/credentials/"+name, strings.NewReader(value))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(bytes.TrimSpace(b))
}

// serveInTheModeHsmgateRows runs the program in that mode: the API gives a password, and with hsmgate down it says 503 seal_unavailable.
func (m *modesRun) serveInTheModeHsmgateRows() {
	t := m.t
	tok := m.adminToken()
	stop := m.startServing()
	defer stop()
	if c, b := m.putCredential(tok, "upstream/npm", "npm-token-token"); c != 204 {
		t.Fatalf("a password given with hsmgate up: %d %s", c, b)
	}
	fresh := &seal.Store{DB: m.db, Hsm: m.h}
	if m.read(fresh, "upstream/npm") != "npm-token-token" {
		t.Fatal("the password given with the API")
	}
	m.hs.setDown(true)
	c, b := m.putCredential(tok, "upstream/npm", "another-token-1")
	if c != http.StatusServiceUnavailable || !strings.Contains(b, `"code":"seal_unavailable"`) {
		t.Fatalf("a password given with hsmgate down: %d %s", c, b)
	}
	if m.read(fresh, "upstream/npm") != "npm-token-token" { // opened before: it stays in memory, and the refused change was not written
		t.Fatal("the old password was lost or replaced")
	}
	m.hs.setDown(false)
	stop()
}

// backToTheKeyFile moves the secrets back: the same file, with no other key made.
func (m *modesRun) backToTheKeyFile() {
	t := m.t
	t.Setenv("GODEPOT_SEAL_MODE", "local")
	t.Setenv("GODEPOT_SEAL_KEY_FILE", m.keyFile)
	code, out, errs := runCmd("reseal", "-to", "local")
	if code != 0 || !strings.Contains(out, "3 secrets are sealed with the key of "+m.keyFile) {
		t.Fatalf("reseal -to local: %d %q %q", code, out, errs)
	}
	t.Logf("reseal -to local:\n%s", out)
	if code, out, errs = runCmd("validate"); code != 0 || !strings.Contains(out, "seal key: ok") {
		t.Fatalf("validate after the way back: %d %q %q", code, out, errs)
	}
	back, _, err := seal.Open(m.ctx, m.db, m.keyFile, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	again := &seal.Store{DB: m.db, Key: back}
	if m.read(again, "upstream/hub") != "hub-password-hub" || m.read(again, "ldap") != "directory-password" || m.read(again, "upstream/npm") != "npm-token-token" {
		t.Fatal("the passwords after the way back")
	}
}

// The same run against the real service: `hsmgate dev` of the program that GODEPOT_TEST_HSMGATE_BIN names (a release of hsmgate; docs/testing.md). The service is started in a directory of its own with a key
// "godepot" whose allow: has the two contexts of godepot, over TLS 1.3 with a client certificate; "down" stops it and "up" starts it again with the same key.
type realHsmgate struct {
	bin, dir, addr string
	cmd            *exec.Cmd
	log            *bytes.Buffer
}

func newRealHsmgate(t *testing.T, bin string) *realHsmgate {
	t.Helper()
	r := &realHsmgate{bin: bin, dir: filepath.Join(t.TempDir(), "dev"), addr: "127.0.0.1:18444", log: &bytes.Buffer{}} // below 32768
	if l, err := net.Listen("tcp", r.addr); err != nil {
		t.Fatalf("the port of the service is taken: %v", err)
	} else {
		_ = l.Close()
	}
	r.start(t) // makes the files
	r.stop()
	cfg := filepath.Join(r.dir, "hsmgate.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	y := string(b)
	key := "  demo-ctx:\n    versions: [{token: soft, label: m1}]\n    aad: {mode: context, allow: [\"demo/\"]}\n"
	grant := "      demo-ctx: {ops: [encrypt, decrypt, rewrap]}\n"
	if !strings.Contains(y, key) || !strings.Contains(y, grant) {
		t.Fatalf("hsmgate dev wrote a configuration that this test does not know:\n%s", y)
	}
	y = strings.Replace(y, key, key+"  godepot:\n    versions: [{token: soft, label: m1}]\n    aad: {mode: context, allow: [\"godepot/seal/v1|\", \"godepot/blobgate-secret/v1|\"]}\n", 1)
	y = strings.Replace(y, grant, grant+"      godepot: {ops: [encrypt, decrypt, rewrap]}\n", 1)
	if err := os.WriteFile(cfg, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	r.start(t)
	t.Cleanup(r.stop)
	return r
}

// start runs the service and waits until it listens.
func (r *realHsmgate) start(t *testing.T) {
	t.Helper()
	r.cmd = exec.Command(r.bin, "dev", "-dir", r.dir, "-listen", r.addr) // the program is the one the person who runs the test names
	r.log.Reset()
	r.cmd.Stdout, r.cmd.Stderr = r.log, r.log
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if c, err := net.DialTimeout("tcp", r.addr, 200*time.Millisecond); err == nil {
			_ = c.Close()
			return
		}
		if i == 100 {
			t.Fatalf("hsmgate did not listen:\n%s", r.log.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *realHsmgate) stop() {
	if r.cmd != nil && r.cmd.Process != nil {
		_ = r.cmd.Process.Signal(os.Interrupt)
		_ = r.cmd.Wait()
		r.cmd = nil
	}
}

func (r *realHsmgate) setDown(down bool) {
	if down {
		r.stop()
		return
	}
	if r.cmd == nil {
		r.cmd = exec.Command(r.bin, "dev", "-dir", r.dir, "-listen", r.addr)
		r.cmd.Stdout, r.cmd.Stderr = r.log, r.log
		if err := r.cmd.Start(); err != nil {
			panic(err)
		}
		for range 100 {
			if c, err := net.DialTimeout("tcp", r.addr, 200*time.Millisecond); err == nil {
				_ = c.Close()
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func (r *realHsmgate) setup(t *testing.T) Hsmgate {
	h := Hsmgate{URL: "https://" + r.addr, Key: "godepot", CAFile: filepath.Join(r.dir, "clients", "ca.pem"), CertFile: filepath.Join(r.dir, "clients", "demo.pem"), KeyFile: filepath.Join(r.dir, "clients", "demo.key")}
	t.Setenv("GODEPOT_HSMGATE_URL", h.URL)
	t.Setenv("GODEPOT_HSMGATE_KEY", h.Key)
	t.Setenv("GODEPOT_HSMGATE_CA", h.CAFile)
	t.Setenv("GODEPOT_HSMGATE_CERT", h.CertFile)
	t.Setenv("GODEPOT_HSMGATE_KEYFILE", h.KeyFile)
	return h
}

// sawContext looks in the audit log of the service: it names the context of each call.
func (r *realHsmgate) sawContext(want string) bool {
	b, err := os.ReadFile(filepath.Join(r.dir, "audit.log"))
	return err == nil && strings.Contains(string(b), want)
}

func TestHsmgateModesWithTheRealService(t *testing.T) {
	bin := os.Getenv("GODEPOT_TEST_HSMGATE_BIN")
	if bin == "" {
		t.Skip("GODEPOT_TEST_HSMGATE_BIN is not set: the run against the real hsmgate did not happen (docs/testing.md says where it is run)")
	}
	hsmgateModes(t, newRealHsmgate(t, bin))
}
