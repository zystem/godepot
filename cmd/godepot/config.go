package main

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/zystem/godepot/internal/secret"
)

// Config is everything the program reads from its environment. docs/configuration.md says each setting; a test fails when one is missing there.
type Config struct {
	RqliteURL    string
	BlobgateURL  string
	Tenant       string
	Secret       string
	Store        string
	Port         int
	MetricsPort  int
	Grace        time.Duration
	UploadTTL    time.Duration
	CollectEvery time.Duration
	CollectBatch int
	LeaseTTL     time.Duration
	// UsersFile is the users file (docs/users-file.md); "" is none.
	UsersFile string
	// SealKeyFile is the file with the key that the secrets of the database are sealed with; serve and validate need it in the mode local.
	SealKeyFile string
	// SealMode is "local" (the default: the key is SealKeyFile) or "hsmgate-rows" (each secret is sealed by hsmgate).
	SealMode string
	// Hsmgate says where hsmgate is and who we are to it; used by the mode hsmgate-rows and by a sealed tenant secret.
	Hsmgate Hsmgate
	// SecretSealed is the secret of the tenant as a ciphertext of hsmgate, in place of Secret (which is then empty until it is opened at start).
	SecretSealed string
	// TLSCertFile and TLSKeyFile are the certificate and the key that the port is served with over HTTPS; both empty is plain HTTP.
	TLSCertFile, TLSKeyFile string
}

// Hsmgate is the settings of the client of hsmgate (docs/hsmgate.md).
type Hsmgate struct {
	URL, Key, CAFile, CertFile, KeyFile string
}

// Used says whether any setting of hsmgate was given.
func (h Hsmgate) Used() bool { return h != Hsmgate{} }

// loadHsmgate reads the settings of hsmgate. They are required (except the CA) when need is true; when they are not needed and given, they are still checked.
func loadHsmgate(env func(string) string, need bool, add func(error)) Hsmgate {
	h := Hsmgate{URL: env("GODEPOT_HSMGATE_URL"), Key: env("GODEPOT_HSMGATE_KEY"), CAFile: env("GODEPOT_HSMGATE_CA"), CertFile: env("GODEPOT_HSMGATE_CERT"), KeyFile: env("GODEPOT_HSMGATE_KEYFILE")}
	if !need && !h.Used() {
		return h
	}
	for _, r := range []struct{ name, v, what string }{
		{"GODEPOT_HSMGATE_URL", h.URL, "the address of hsmgate, like https://hsmgate:8443"},
		{"GODEPOT_HSMGATE_KEY", h.Key, "the name of the key in hsmgate"},
		{"GODEPOT_HSMGATE_CERT", h.CertFile, "the client certificate (PEM) that hsmgate knows godepot by"},
		{"GODEPOT_HSMGATE_KEYFILE", h.KeyFile, "the private key (PEM) of that certificate"},
	} {
		if r.v == "" {
			add(fmt.Errorf("%s is required when hsmgate is used (GODEPOT_SEAL_MODE=hsmgate-rows or GODEPOT_BLOBGATE_SECRET_SEALED): %s", r.name, r.what))
		}
	}
	if h.URL != "" {
		if p, err := url.Parse(h.URL); err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" {
			add(fmt.Errorf("GODEPOT_HSMGATE_URL is %q: it must be an address like https://hsmgate:8443", h.URL))
		}
	}
	return h
}

func number(env func(string) string, name string, def int, min int) (int, error) {
	s := env(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min {
		return 0, fmt.Errorf("%s is %q: it must be a whole number of at least %d", name, s, min)
	}
	return n, nil
}

// loadConfig reads and checks the settings. It returns every problem at once, not the first.
func loadConfig(env func(string) string) (*Config, error) {
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	c := &Config{Store: "_default"}
	loadBasics(env, c, add)
	secretRead := loadSecrets(env, c, add)
	checkAddresses(c, add)
	if secretRead && c.SecretSealed == "" && len(c.Secret) < 16 {
		add(errors.New("GODEPOT_BLOBGATE_SECRET (or GODEPOT_BLOBGATE_SECRET_FILE) is required, at least 16 characters: the secret of that tenant (or GODEPOT_BLOBGATE_SECRET_SEALED: the same, sealed by hsmgate)"))
	}
	loadNumbers(env, c, add)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}

// loadBasics reads the names of the places, the seal mode and the certificate files.
func loadBasics(env func(string) string, c *Config, add func(error)) {
	c.RqliteURL = env("GODEPOT_RQLITE_URL")
	c.BlobgateURL = env("GODEPOT_BLOBGATE_URL")
	c.Tenant = env("GODEPOT_BLOBGATE_TENANT")
	c.SealKeyFile = env("GODEPOT_SEAL_KEY_FILE")
	switch c.SealMode = env("GODEPOT_SEAL_MODE"); c.SealMode {
	case "":
		c.SealMode = "local"
	case "local", "hsmgate-rows":
	default:
		add(fmt.Errorf("GODEPOT_SEAL_MODE is %q: it is local (the key is the file GODEPOT_SEAL_KEY_FILE, the default) or hsmgate-rows (each secret is sealed by hsmgate)", c.SealMode))
	}
	c.UsersFile = env("GODEPOT_USERS_FILE")
	c.TLSCertFile, c.TLSKeyFile = env("GODEPOT_TLS_CERT_FILE"), env("GODEPOT_TLS_KEY_FILE")
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		add(errors.New("GODEPOT_TLS_CERT_FILE and GODEPOT_TLS_KEY_FILE go together: give both for HTTPS, neither for plain HTTP"))
	}
	if s := env("GODEPOT_BLOBGATE_STORE"); s != "" {
		c.Store = s
	}
}

// loadSecrets reads the secret of the tenant and the settings of hsmgate. It says whether both secrets could be read.
func loadSecrets(env func(string) string, c *Config, add func(error)) bool {
	var err, serr error
	c.Secret, err = secret.Read(env, "GODEPOT_BLOBGATE_SECRET")
	add(err)
	c.SecretSealed, serr = secret.Read(env, "GODEPOT_BLOBGATE_SECRET_SEALED")
	add(serr)
	if c.SecretSealed != "" && c.Secret != "" {
		add(errors.New("GODEPOT_BLOBGATE_SECRET and GODEPOT_BLOBGATE_SECRET_SEALED are both given: say which one is meant, and take the other out"))
	}
	c.Hsmgate = loadHsmgate(env, c.SealMode == "hsmgate-rows" || c.SecretSealed != "", add)
	return err == nil && serr == nil
}

// checkAddresses wants the two addresses and the tenant.
func checkAddresses(c *Config, add func(error)) {
	for _, u := range []struct{ name, v string }{{"GODEPOT_RQLITE_URL", c.RqliteURL}, {"GODEPOT_BLOBGATE_URL", c.BlobgateURL}} {
		if u.v == "" {
			add(fmt.Errorf("%s is required", u.name))
		} else if p, perr := url.Parse(u.v); perr != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			add(fmt.Errorf("%s is %q: it must be an address like http://host:4001", u.name, u.v))
		}
	}
	if c.Tenant == "" {
		add(errors.New("GODEPOT_BLOBGATE_TENANT is required: the name of the tenant of blobgate that godepot writes as"))
	}
}

// loadNumbers reads the ports and the times.
func loadNumbers(env func(string) string, c *Config, add func(error)) {
	num := func(name string, def, min int) int {
		n, err := number(env, name, def, min)
		add(err)
		return n
	}
	c.Port = num("GODEPOT_PORT", 18100, 1)
	c.MetricsPort = num("GODEPOT_METRICS_PORT", 0, 0)
	if c.MetricsPort != 0 && c.MetricsPort == c.Port {
		add(errors.New("GODEPOT_METRICS_PORT is the same as GODEPOT_PORT: use another, or 0 for none"))
	}
	secs := func(name string, def, min int) time.Duration { return time.Duration(num(name, def, min)) * time.Second }
	c.Grace = secs("GODEPOT_GRACE_SECONDS", 86400, 60)
	c.UploadTTL = secs("GODEPOT_UPLOAD_TTL_SECONDS", 86400, 60)
	c.CollectEvery = secs("GODEPOT_COLLECT_SECONDS", 60, 1)
	c.LeaseTTL = secs("GODEPOT_LEASE_SECONDS", 120, 10)
	c.CollectBatch = num("GODEPOT_COLLECT_BATCH", 200, 1)
	if c.LeaseTTL > 0 && c.CollectEvery > 0 && c.LeaseTTL < 2*c.CollectEvery {
		add(fmt.Errorf("GODEPOT_LEASE_SECONDS (%d) is less than twice GODEPOT_COLLECT_SECONDS (%d): the lease would run out between two renewals", c.LeaseTTL/time.Second, c.CollectEvery/time.Second))
	}
}
