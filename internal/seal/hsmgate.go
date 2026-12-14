package seal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/hsmgate/client"
)

// The modes of sealing. In ModeLocal the key is a file and each secret is sealed here (the default). In ModeRows each secret is sealed by hsmgate (docs/hsmgate.md), and no key of ours exists.
const (
	ModeLocal = "local"
	ModeRows  = "hsmgate-rows"
)

// rowsPrefix begins the check value that the database keeps in the mode ModeRows; what follows is the name of the key in hsmgate. A check value of a key file is hex and never begins so.
const rowsPrefix = ModeRows + ":"

var (
	// ErrUnavailable: hsmgate cannot be asked now (it is down, locked or busy, or did not answer in time). The caller answers 503 with the code seal_unavailable and does not use an old value in its place.
	ErrUnavailable = errors.New("seal_unavailable: hsmgate cannot be reached")
	// ErrWrongMode: the database is sealed in another mode than the one this replica is set to, or with another key of hsmgate.
	ErrWrongMode = errors.New("not the sealing mode of this database")
)

// Transit is what godepot uses of the client of hsmgate (github.com/zystem/hsmgate/client): the context is the `aad` of each call.
type Transit interface {
	Encrypt(ctx context.Context, aad string, plain []byte) (string, error)
	Decrypt(ctx context.Context, aad, ciphertext string) ([]byte, error)
}

// RowContext is the context of the secret of a name: a ciphertext moved to another name does not open. The allow: of the key in hsmgate must cover this prefix.
func RowContext(name string) string { return "godepot/seal/v1|" + name }

// TenantContext is the context of the sealed secret of the tenant at blobgate (GODEPOT_BLOBGATE_SECRET_SEALED). The allow: of the key must cover this prefix too.
func TenantContext(tenant string) string { return "godepot/blobgate-secret/v1|" + tenant }

// DefaultPause is how long hsmgate is not asked again after it could not be reached.
const DefaultPause = 3 * time.Second

// Hsmgate seals with the service. A call that fails in a way that waiting can cure (down, locked, busy) is ErrUnavailable, and for Pause nothing is sent: a burst of requests does not become a burst of calls.
type Hsmgate struct {
	T       Transit
	KeyName string        // the key in hsmgate; it is part of the check value, so another key is refused at once
	Pause   time.Duration // 0 is DefaultPause
	Now     func() time.Time

	mu        sync.Mutex
	downUntil time.Time
}

func (h *Hsmgate) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Hsmgate) checkValue() string { return rowsPrefix + h.KeyName }

// gate says whether a call may be sent now.
func (h *Hsmgate) gate() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.now().Before(h.downUntil) {
		return fmt.Errorf("%w (asked again in a few seconds)", ErrUnavailable)
	}
	return nil
}

// failed turns an error of the client into ours: one that waiting can cure starts the pause.
func (h *Hsmgate) failed(err error) error {
	if err == nil {
		return nil
	}
	if client.Transient(err) {
		pause := h.Pause
		if pause == 0 {
			pause = DefaultPause
		}
		h.mu.Lock()
		h.downUntil = h.now().Add(pause)
		h.mu.Unlock()
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return err
}

func (h *Hsmgate) seal(ctx context.Context, name, value string) (string, error) {
	if err := h.gate(); err != nil {
		return "", err
	}
	ct, err := h.T.Encrypt(ctx, RowContext(name), []byte(value))
	if err != nil {
		return "", h.failed(err)
	}
	return ct, nil
}

func (h *Hsmgate) open(ctx context.Context, name, sealed string) (string, error) {
	if !strings.HasPrefix(sealed, "vault:") {
		return "", fmt.Errorf("the stored secret %q was not sealed by hsmgate: the database holds secrets of another mode (docs/hsmgate.md)", name)
	}
	if err := h.gate(); err != nil {
		return "", err
	}
	plain, err := h.T.Decrypt(ctx, RowContext(name), sealed)
	if err != nil {
		if err = h.failed(err); !errors.Is(err, ErrUnavailable) {
			return "", fmt.Errorf("hsmgate cannot open the stored secret %q (the key or its policy changed, or the row is damaged): %w", name, err)
		}
		return "", err
	}
	return string(plain), nil
}

// OpenValue opens a ciphertext of hsmgate in a context of ours (the sealed secret of the tenant).
func (h *Hsmgate) OpenValue(ctx context.Context, aad, ciphertext string) (string, error) {
	if err := h.gate(); err != nil {
		return "", err
	}
	plain, err := h.T.Decrypt(ctx, aad, strings.TrimSpace(ciphertext))
	if err != nil {
		return "", h.failed(err)
	}
	return string(plain), nil
}

// SealValue seals a value in a context of ours, opens it again, and gives the ciphertext only when the same value came back.
func (h *Hsmgate) SealValue(ctx context.Context, aad, value string) (string, error) {
	if err := h.gate(); err != nil {
		return "", err
	}
	ct, err := h.T.Encrypt(ctx, aad, []byte(value))
	if err != nil {
		return "", h.failed(err)
	}
	back, err := h.OpenValue(ctx, aad, ct)
	if err != nil {
		return "", err
	}
	if back != value {
		return "", errors.New("hsmgate gave back another value than was sealed: the ciphertext is not used")
	}
	return ct, nil
}

// Test seals and opens a value of its own once: the check that serve makes at its start, and validate. It uses the context of the rows, which the key's allow: must cover in any case.
func (h *Hsmgate) Test(ctx context.Context) error {
	const probe = "godepot start check"
	ct, err := h.seal(ctx, "_start-check", probe)
	if err != nil {
		return err
	}
	back, err := h.open(ctx, "_start-check", ct)
	if err != nil {
		return err
	}
	if back != probe {
		return errors.New("hsmgate gave back another value than was sealed")
	}
	return nil
}

// sealer is what a mode is: the two calls and the check value that the database keeps for it.
type sealer interface {
	seal(ctx context.Context, name, value string) (string, error)
	open(ctx context.Context, name, sealed string) (string, error)
	checkValue() string
}

type localSealer struct{ k *Key }

func (l localSealer) seal(_ context.Context, name, value string) (string, error) {
	return l.k.seal(name, value), nil
}

func (l localSealer) open(_ context.Context, name, sealed string) (string, error) {
	return l.k.open(name, sealed)
}

func (l localSealer) checkValue() string { return l.k.check }

// Local is a sealer of a key file, for Convert.
func Local(k *Key) sealer { return localSealer{k} }

// openOwn tells which mode the check value of a database is.
func modeOf(check string) string {
	switch {
	case check == "":
		return ""
	case strings.HasPrefix(check, rowsPrefix):
		return ModeRows
	}
	return ModeLocal
}

func wrongMode(have, want string) error {
	switch {
	case want == "": // this replica is in the mode local
		return fmt.Errorf("%w: the database is sealed by hsmgate (%s, key %q) and this replica is in the mode local: set GODEPOT_SEAL_MODE=%s with the settings of hsmgate, or move the secrets back with `godepot reseal -to local`", ErrWrongMode, ModeRows, strings.TrimPrefix(have, rowsPrefix), ModeRows)
	case modeOf(have) == ModeRows:
		return fmt.Errorf("%w: the database is sealed by hsmgate with the key %q and this replica is set to the key %q: use the same key", ErrWrongMode, strings.TrimPrefix(have, rowsPrefix), strings.TrimPrefix(want, rowsPrefix))
	}
	return fmt.Errorf("%w: the database is sealed with a key file (mode local) and this replica is set to %s (key %q): move the secrets with `godepot reseal -to %s` first, with GODEPOT_SEAL_KEY_FILE still given", ErrWrongMode, ModeRows, strings.TrimPrefix(want, rowsPrefix), ModeRows)
}

// OpenRows is Open for the mode ModeRows: a database that has no mode yet takes this one; one that has takes only the same key of hsmgate. It tests hsmgate once.
func OpenRows(ctx context.Context, db meta.DB, h *Hsmgate, now time.Time) error {
	if err := h.Test(ctx); err != nil {
		return err
	}
	have, err := stored(ctx, db)
	if err != nil {
		return err
	}
	if have == "" {
		if _, err := db.Exec(ctx, meta.S(`INSERT OR IGNORE INTO seal (id, check_value, at) VALUES (1, ?, ?)`, h.checkValue(), now.Unix())); err != nil {
			return err
		}
		if have, err = stored(ctx, db); err != nil {
			return err
		}
	}
	if have != h.checkValue() {
		return wrongMode(have, h.checkValue())
	}
	return nil
}

// InspectRows says how the database stands for the mode ModeRows, and changes nothing (godepot validate). It tests hsmgate.
func InspectRows(ctx context.Context, db meta.DB, h *Hsmgate) (string, error) {
	rows, err := db.Query(ctx, meta.S(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'seal'`))
	if err != nil {
		return "", err
	}
	var have string
	if meta.Int(rows[0][0]) > 0 {
		if have, err = stored(ctx, db); err != nil {
			return "", err
		}
	}
	if err := h.Test(ctx); err != nil {
		return "", fmt.Errorf("hsmgate: %w", err)
	}
	if have != "" && have != h.checkValue() {
		return "", wrongMode(have, h.checkValue())
	}
	return fmt.Sprintf("hsmgate-rows (key %q): ok, hsmgate sealed and opened a value", h.KeyName), nil
}

// ModeOfDatabase says how the database is sealed: ModeLocal, ModeRows (and the name of the key of hsmgate), or "" when it has no mode yet.
func ModeOfDatabase(ctx context.Context, db meta.DB) (mode, key string, err error) {
	have, err := stored(ctx, db)
	if err != nil {
		return "", "", err
	}
	return modeOf(have), strings.TrimPrefix(have, rowsPrefix), nil
}
