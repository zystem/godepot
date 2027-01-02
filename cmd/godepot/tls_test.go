package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
)

// writePair makes a self-signed certificate that ends at end, writes it and its key, and returns what a client trusts. It names no host that the tests use: godepot checks no name.
func writePair(t *testing.T, certFile, keyFile string, end time.Time) *x509.CertPool {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "godepot test"}, NotBefore: end.Add(-48 * time.Hour), NotAfter: end,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cert)
	return pool
}

// client makes a new connection for every request, so that each sees the certificate of the moment.
func client(roots *x509.CertPool, maxVersion uint16) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{RootCAs: roots, MaxVersion: maxVersion}}} //nolint:gosec // the test of an old version
}

// certRun carries what the steps of TestCertificateIsReadAgain share.
type certRun struct {
	t                 *testing.T
	certFile, keyFile string
	logged            strings.Builder
	ln                net.Listener
	s                 *http.Server
	done              chan error
	url               string
	first             *x509.CertPool
}

func TestCertificateIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	x := &certRun{t: t, certFile: filepath.Join(dir, "tls.crt"), keyFile: filepath.Join(dir, "tls.key")}
	if _, err := newCertificate(x.certFile, x.keyFile, slog.Default()); err == nil {
		t.Fatal("no files, no error")
	}
	x.start()
	defer func() { _ = x.s.Close(); ended(t, x.done) }()
	x.firstCertificate()
	x.halfARenewal()
	x.newCertificate()
}

func (x *certRun) start() {
	t := x.t
	x.first = writePair(t, x.certFile, x.keyFile, time.Now().Add(24*time.Hour))
	c, err := newCertificate(x.certFile, x.keyFile, slog.New(slog.NewTextHandler(&x.logged, nil)))
	if err != nil {
		t.Fatal(err)
	}
	c.every = 0
	x.ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x.s = &http.Server{Handler: http.HandlerFunc(healthz), ReadHeaderTimeout: time.Second}
	x.done = make(chan error, 1)
	go func() { x.done <- serveOn(x.s, x.ln, c) }()
	x.url = "https://" + x.ln.Addr().String()
}

func (x *certRun) get(roots *x509.CertPool) (string, error) {
	resp, err := client(roots, 0).Get(x.url)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, err := io.ReadAll(resp.Body)
	return resp.Proto + " " + string(b), err
}

func (x *certRun) firstCertificate() {
	t := x.t
	if got, err := x.get(x.first); err != nil || got != "HTTP/1.1 ok\n" {
		t.Fatalf("the first certificate: %q %v", got, err)
	}
	if _, err := client(x.first, tls.VersionTLS11).Get(x.url); err == nil {
		t.Fatal("TLS 1.1 was taken")
	}
	resp, err := http.Get("http://" + x.ln.Addr().String()) // a client that speaks plain HTTP to the port
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain HTTP to the HTTPS port: %s", resp.Status)
	}
}

// half a renewal: the key does not fit, so the certificate in use stays
func (x *certRun) halfARenewal() {
	t := x.t
	if err := os.WriteFile(x.keyFile, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := x.get(x.first); err != nil {
			t.Fatalf("a bad key took the service down: %v", err)
		}
	}
	if n := strings.Count(x.logged.String(), "cannot be used"); n != 1 {
		t.Fatalf("logged %d times: %s", n, x.logged.String())
	}
}

func (x *certRun) newCertificate() {
	t := x.t
	second := writePair(t, x.certFile, x.keyFile, time.Now().Add(48*time.Hour))
	if got, err := x.get(second); err != nil || got != "HTTP/1.1 ok\n" {
		t.Fatalf("the new certificate: %q %v", got, err)
	}
	if _, err := x.get(x.first); err == nil {
		t.Fatal("the old certificate is still served")
	}
}

func TestTLSSettingsGoTogether(t *testing.T) {
	for _, one := range []string{"GODEPOT_TLS_CERT_FILE", "GODEPOT_TLS_KEY_FILE"} {
		_, err := loadConfig(func(name string) string {
			if name == one {
				return "/some/file"
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), "go together") {
			t.Fatalf("%s alone: %v", one, err)
		}
	}
}

// serve with a certificate: HTTPS on the port, plain HTTP on the metrics port; validate says when the certificate ends.
func TestServeTLS(t *testing.T) {
	standEnv(t)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	end := time.Now().Add(24 * time.Hour)
	roots := writePair(t, certFile, keyFile, end)
	t.Setenv("GODEPOT_TLS_CERT_FILE", certFile)
	t.Setenv("GODEPOT_TLS_KEY_FILE", keyFile)
	if code, out, errs := runCmd("validate"); code != 0 || !strings.Contains(out, "tls: ok (the certificate ends "+end.UTC().Format("2006-01-02")+")\n") {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18180, 18181
	a := newApp(cfg, os.Stdout, os.Stderr)
	if err := a.start(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(context.Background(), meta.S("DELETE FROM lease")); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.serve(ctx) }()
	await := func(c *http.Client, url string) {
		t.Helper()
		var last error
		for range 100 {
			resp, err := c.Get(url)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == 200 {
					return
				}
				t.Fatalf("%s: %s", url, resp.Status)
			}
			last = err
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s does not answer: %v", url, last)
	}
	await(client(roots, 0), "https://127.0.0.1:18180/readyz")
	await(http.DefaultClient, "http://127.0.0.1:18181/metrics")
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not end")
	}
}

// ended waits until the server of a test has returned, and says what it returned: serve stops with an error that is not a fault of the test only if its context was cancelled, so it is logged, not failed.
func ended(t testing.TB, done <-chan error) {
	t.Helper()
	if err := <-done; err != nil {
		t.Logf("the server ended with: %v", err)
	}
}
