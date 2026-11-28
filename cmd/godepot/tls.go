package main

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// certificate is the pair of files that HTTPS is served with. It is read again when one of the files changes, so that a renewed certificate needs no restart.
// No name in it is checked against the address godepot is reached by: that is the client's business.
type certificate struct {
	certFile, keyFile string
	log               *slog.Logger
	// every is the least time between two looks at the files.
	every time.Duration

	mu      sync.Mutex
	pair    *tls.Certificate
	stamp   string
	looked  time.Time
	refused string // the last reason why a changed pair was not taken, so that it is logged once
}

// newCertificate reads the pair; a pair that cannot be used is an error, so that serve does not start with it.
func newCertificate(certFile, keyFile string, log *slog.Logger) (*certificate, error) {
	c := &certificate{certFile: certFile, keyFile: keyFile, log: log, every: time.Second}
	stamp := c.files()
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("the TLS certificate and key (GODEPOT_TLS_CERT_FILE, GODEPOT_TLS_KEY_FILE): %w", err)
	}
	c.pair, c.stamp, c.looked = &pair, stamp, time.Now()
	return c, nil
}

// files says when the two files were last written and how long they are.
func (c *certificate) files() string {
	var sb strings.Builder
	for _, f := range []string{c.certFile, c.keyFile} {
		if i, err := os.Stat(f); err == nil { // follows a link: a Secret of Kubernetes is renewed by moving one
			fmt.Fprintf(&sb, "%d %d;", i.ModTime().UnixNano(), i.Size())
		} else {
			sb.WriteString("gone;")
		}
	}
	return sb.String()
}

// get is the certificate of a new connection. A pair that is changed and cannot be used (half written, a key that is not the certificate's) is not taken: the one in use stays.
func (c *certificate) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.looked) < c.every {
		return c.pair, nil
	}
	c.looked = time.Now()
	stamp := c.files()
	if stamp == c.stamp {
		return c.pair, nil
	}
	pair, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
	if err != nil {
		if err.Error() != c.refused {
			c.refused = err.Error()
			c.log.Error("the new TLS certificate or key cannot be used; the ones in use stay", "error", err.Error())
		}
		return c.pair, nil
	}
	c.pair, c.stamp, c.refused = &pair, stamp, ""
	c.log.Info("the TLS certificate was read again", "ends", c.ends())
	return c.pair, nil
}

// ends is the day the certificate in use stops being valid.
func (c *certificate) ends() string { return c.pair.Leaf.NotAfter.UTC().Format("2006-01-02") }

// serveOn serves on the listener: HTTPS with a certificate, plain HTTP without one.
func serveOn(s *http.Server, ln net.Listener, c *certificate) error {
	if c == nil {
		return s.Serve(ln)
	}
	// HTTP/1.1 only: what godepot does about slow and large transfers was tried with it and not with HTTP/2.
	s.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.get, NextProtos: []string{"http/1.1"}}
	s.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	return s.ServeTLS(ln, "", "")
}
