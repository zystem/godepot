package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/seal"
	hsmclient "github.com/zystem/hsmgate/client"
)

// newHsmgate makes the client of hsmgate for the settings (it calls nothing yet).
func newHsmgate(h Hsmgate) (*seal.Hsmgate, error) {
	c, err := hsmclient.New(hsmclient.Config{URL: h.URL, Key: h.Key, CAFile: h.CAFile, CertFile: h.CertFile, KeyFile: h.KeyFile})
	if err != nil {
		return nil, fmt.Errorf("hsmgate: %w", err)
	}
	return &seal.Hsmgate{T: c, KeyName: h.Key}, nil
}

// hsmgate is the client of hsmgate, made once. It is an error when the settings of hsmgate were not given.
func (a *app) hsmgate() (*seal.Hsmgate, error) {
	a.hsmOnce.Do(func() {
		if !a.cfg.Hsmgate.Used() {
			a.hsmErr = errors.New("hsmgate is not set: give GODEPOT_HSMGATE_URL, _KEY, _CERT and _KEYFILE (docs/hsmgate.md)")
			return
		}
		a.hsm, a.hsmErr = newHsmgate(a.cfg.Hsmgate)
	})
	return a.hsm, a.hsmErr
}

// untilHsmgate runs f, and again while hsmgate cannot be reached, for up to a.hsmWait (two minutes): at a start hsmgate may come up after the program, as the database does. Any other error ends it at once.
func (a *app) untilHsmgate(ctx context.Context, what string, f func() error) error {
	deadline := time.Now().Add(a.hsmWait)
	for {
		err := f()
		if err == nil || !errors.Is(err, seal.ErrUnavailable) {
			return err
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("hsmgate does not answer (%s; waited up to %s): %w", what, a.hsmWait, err)
		}
		a.log.Info("waiting for hsmgate", "for", what, "error", err.Error())
		select {
		case <-ctx.Done():
		case <-time.After(seal.DefaultPause + 500*time.Millisecond): // longer than the pause of the client, which sends nothing before it ends
		}
	}
}

// openTenantSecret opens GODEPOT_BLOBGATE_SECRET_SEALED once, and gives the secret to the client of blobgate. With no sealed secret it does nothing. With wait it waits for hsmgate as a start does.
func (a *app) openTenantSecret(ctx context.Context, wait bool) error {
	if a.cfg.SecretSealed == "" {
		return nil
	}
	a.tenantMu.Lock()
	defer a.tenantMu.Unlock()
	if a.tenantOpened {
		return nil
	}
	h, err := a.hsmgate()
	if err != nil {
		return err
	}
	open := func() error {
		v, err := h.OpenValue(ctx, seal.TenantContext(a.cfg.Tenant), a.cfg.SecretSealed)
		if err != nil {
			return err
		}
		if len(v) < 16 {
			return errors.New("the opened secret is shorter than 16 characters: it is not the secret of a tenant")
		}
		a.store.C.Secret = v
		return nil
	}
	if wait {
		err = a.untilHsmgate(ctx, "the sealed secret of the tenant", open)
	} else {
		err = open()
	}
	if err != nil {
		return fmt.Errorf("GODEPOT_BLOBGATE_SECRET_SEALED: %w", err)
	}
	a.tenantOpened = true
	return nil
}

// resealTo moves every sealed secret of the database to the mode hsmgate-rows or back to local, all together or not at all. With dry it opens and seals each one to try it and writes nothing.
func (a *app) resealTo(ctx context.Context, to string, dry bool) error {
	mode, key, err := seal.ModeOfDatabase(ctx, a.db)
	if err != nil {
		return err
	}
	if mode == to && (to == seal.ModeLocal || key == a.cfg.Hsmgate.Key) {
		fmt.Fprintf(a.out, "the database is sealed in the mode %s already: nothing to do\n", to)
		return nil
	}
	fail := func(err error) error { return fmt.Errorf("reseal -to %s: %w", to, err) }
	if to == seal.ModeRows && a.cfg.Hsmgate.Key == "" {
		return fail(errors.New("GODEPOT_HSMGATE_URL, _KEY, _CERT and _KEYFILE are required"))
	}
	if a.cfg.SealKeyFile == "" {
		return fail(errNoSealKey)
	}
	h := (*seal.Hsmgate)(nil)
	if a.cfg.Hsmgate.Used() {
		if h, err = a.hsmgate(); err != nil {
			return fail(err)
		}
	}
	var n int
	switch {
	case to == seal.ModeRows && mode == seal.ModeRows:
		return fail(fmt.Errorf("the database is sealed with the key %q of hsmgate: a move to another key is not made by this command", key))
	case to == seal.ModeRows:
		// from the key file (a database with no mode has nothing to move: the file is not needed, and no key is made)
		if mode == "" {
			err = a.untilHsmgate(ctx, "the seal test", func() error { return seal.OpenRows(ctx, a.db, h, time.Now()) })
			if err != nil {
				return fail(err)
			}
			fmt.Fprintf(a.out, "the database had no secrets sealed: it is now in the mode %s, with the key %q\n", to, h.KeyName)
			return nil
		}
		old, err := seal.ReadKey(a.cfg.SealKeyFile)
		if err != nil {
			return fail(fmt.Errorf("the seal key: %w", err))
		}
		err = a.untilHsmgate(ctx, "the move", func() (e error) { n, e = a.secrets.Convert(ctx, seal.Local(old), h, dry); return e })
		if err != nil {
			return fail(err)
		}
	default: // to local, from hsmgate-rows
		if h == nil {
			return fail(errors.New("the database is sealed by hsmgate: its settings (GODEPOT_HSMGATE_*) are needed to open the secrets"))
		}
		if mode == "" {
			if _, _, err := seal.Open(ctx, a.db, a.cfg.SealKeyFile, time.Now()); err != nil {
				return fail(err)
			}
			fmt.Fprintln(a.out, "the database had no secrets sealed: it is now in the mode local")
			return nil
		}
		next, _, err := seal.MakeKey(a.cfg.SealKeyFile)
		if err != nil {
			return fail(fmt.Errorf("the seal key: %w", err))
		}
		err = a.untilHsmgate(ctx, "the move", func() (e error) { n, e = a.secrets.Convert(ctx, h, seal.Local(next), dry); return e })
		if err != nil {
			return fail(err)
		}
	}
	if dry {
		fmt.Fprintf(a.out, "dry run: %d secrets were opened and sealed again and opened once more, and nothing was written; the database is still in the mode %s\n", n, mode)
		return nil
	}
	a.audit.Record(ctx, audit.Event{Actor: "cli", Action: "seal.reseal", Result: audit.OK, Detail: fmt.Sprintf("%d secrets, mode %s to %s", n, mode, to)})
	if to == seal.ModeRows {
		fmt.Fprintf(a.out, "%d secrets are sealed by hsmgate (key %q): give every replica GODEPOT_SEAL_MODE=%s and the settings of hsmgate, and restart it; the key file may be kept as a copy\n", n, h.KeyName, seal.ModeRows)
	} else {
		fmt.Fprintf(a.out, "%d secrets are sealed with the key of %s: take GODEPOT_SEAL_MODE=%s out (or set it to local), give every replica that file as GODEPOT_SEAL_KEY_FILE, and restart it\n", n, a.cfg.SealKeyFile, seal.ModeRows)
	}
	return nil
}

// sealBlobgateSecret prints the ciphertext of the secret of the tenant, for GODEPOT_BLOBGATE_SECRET_SEALED. The secret is the first line of the standard input (never an argument). It needs only the settings
// of hsmgate and the tenant: no database and no blobgate. The ciphertext is printed only after hsmgate opened it again and gave the same secret.
func sealBlobgateSecret(args []string, env func(string) string, in io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "godepot seal-blobgate-secret takes no arguments: the secret is the first line of the standard input")
		return exitUsage
	}
	var errs []error
	h := loadHsmgate(env, true, func(err error) { errs = append(errs, err) })
	tenant := env("GODEPOT_BLOBGATE_TENANT")
	if tenant == "" {
		errs = append(errs, errors.New("GODEPOT_BLOBGATE_TENANT is required: the secret is sealed for that tenant"))
	}
	if len(errs) > 0 {
		fmt.Fprintf(stderr, "godepot seal-blobgate-secret: the settings are not right:\n%s\n", indent(errors.Join(errs...).Error()))
		return exitFailed
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(stderr, "godepot seal-blobgate-secret: the secret is the first line of the standard input")
		return exitUsage
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) < 16 {
		fmt.Fprintln(stderr, "godepot seal-blobgate-secret: the secret of a tenant is at least 16 characters")
		return exitFailed
	}
	hs, err := newHsmgate(h)
	if err != nil {
		fmt.Fprintf(stderr, "godepot seal-blobgate-secret: %v\n", err)
		return exitFailed
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ct, err := hs.SealValue(ctx, seal.TenantContext(tenant), line)
	if err != nil {
		fmt.Fprintf(stderr, "godepot seal-blobgate-secret: %v\n", err)
		return exitFailed
	}
	fmt.Fprintln(stdout, ct)
	return 0
}
