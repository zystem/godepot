package seal_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/seal"
	"github.com/zystem/godepot/internal/testutil"
	"github.com/zystem/hsmgate/client"
)

// stand is a stand-in of hsmgate: it seals into a table in memory, binds each ciphertext to its context, counts the calls, and can be made to fail as a service that is down or locked does.
type stand struct {
	mu                sync.Mutex
	n                 int
	table             map[string][2]string // ciphertext -> context, plain
	encrypts, decrypt int
	down              error
}

func newStand() *stand { return &stand{table: map[string][2]string{}} }

func (s *stand) Encrypt(_ context.Context, aad string, plain []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.encrypts++
	if s.down != nil {
		return "", s.down
	}
	s.n++
	ct := fmt.Sprintf("vault:v1:%06d", s.n)
	s.table[ct] = [2]string{aad, string(plain)}
	return ct, nil
}

func (s *stand) Decrypt(_ context.Context, aad, ct string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decrypt++
	if s.down != nil {
		return nil, s.down
	}
	e, ok := s.table[ct]
	if !ok || e[0] != aad {
		return nil, &client.Error{Status: 403, Messages: []string{"the context does not match"}}
	}
	return []byte(e[1]), nil
}

func (s *stand) calls() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.encrypts, s.decrypt
}

func (s *stand) set(err error) { s.mu.Lock(); s.down = err; s.mu.Unlock() }

var locked = &client.Error{Status: 503, Messages: []string{"the token is locked"}, Retryable: true}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func rows(t *testing.T, stand *stand, db meta.DB, clk *clock) (*seal.Store, *seal.Hsmgate) {
	t.Helper()
	h := &seal.Hsmgate{T: stand, KeyName: "godepot", Now: clk.now}
	if err := seal.OpenRows(context.Background(), db, h, clk.t); err != nil {
		t.Fatal(err)
	}
	return &seal.Store{DB: db, Hsm: h}, h
}

func TestHsmgateRowsAreOpenedOnlyWhenTheCiphertextChanges(t *testing.T) {
	db := testutil.DB(t)
	hs, clk := newStand(), &clock{time.Unix(1_800_000_000, 0)}
	s, _ := rows(t, hs, db, clk)
	o := &openRun{t: t, ctx: context.Background(), db: db, hs: hs, s: s}
	o.other = &seal.Store{DB: db, Hsm: &seal.Hsmgate{T: hs, KeyName: "godepot", Now: clk.now}}
	o.sealARow()
	o.sameStoreKnowsIt()
	o.anotherReplicaOpensOnce()
	o.changedRowIsOpenedAgain()
	o.movedCiphertextDoesNotOpen()
	o.deletedIsGone()
}

// openRun is what the steps of TestHsmgateRowsAreOpenedOnlyWhenTheCiphertextChanges share: the two replicas, the row and the count of opens before it.
type openRun struct {
	t     *testing.T
	ctx   context.Context
	db    meta.DB
	hs    *stand
	s     *seal.Store // the replica that seals
	other *seal.Store // another replica
	row   string
	d0    int
}

func (o *openRun) sealARow() {
	t := o.t
	if err := o.s.Set(o.ctx, "upstream/hub", "hunter2hunter2", "root"); err != nil {
		t.Fatal(err)
	}
	if r, err := o.db.Query(o.ctx, meta.S(`SELECT sealed FROM secrets WHERE name = 'upstream/hub'`)); err != nil || !strings.HasPrefix(meta.Str(r[0][0]), "vault:v1:") || strings.Contains(meta.Str(r[0][0]), "hunter2") {
		t.Fatalf("the row: %v %v", r, err)
	} else {
		o.row = meta.Str(r[0][0])
	}
	_, o.d0 = o.hs.calls()
}

// sameStoreKnowsIt: the same store sealed the value, so it knows it.
func (o *openRun) sameStoreKnowsIt() {
	t := o.t
	for range 20 {
		if v, found, err := o.s.Get(o.ctx, "upstream/hub"); err != nil || !found || v != "hunter2hunter2" {
			t.Fatal(v, found, err)
		}
	}
	if _, d := o.hs.calls(); d != o.d0 {
		t.Fatalf("hsmgate was asked %d times to open a row this replica sealed", d-o.d0)
	}
}

// anotherReplicaOpensOnce: one call for its first read, none after it.
func (o *openRun) anotherReplicaOpensOnce() {
	t := o.t
	for range 20 {
		if v, _, err := o.other.Get(o.ctx, "upstream/hub"); err != nil || v != "hunter2hunter2" {
			t.Fatal(v, err)
		}
	}
	if _, d := o.hs.calls(); d != o.d0+1 {
		t.Fatalf("%d calls to open one row for twenty reads", d-o.d0)
	}
}

// changedRowIsOpenedAgain: the row is changed by the first replica: the other opens it once more.
func (o *openRun) changedRowIsOpenedAgain() {
	t := o.t
	if err := o.s.Set(o.ctx, "upstream/hub", "another-password", "root"); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if v, _, err := o.other.Get(o.ctx, "upstream/hub"); err != nil || v != "another-password" {
			t.Fatal(v, err)
		}
	}
	if _, d := o.hs.calls(); d != o.d0+2 {
		t.Fatalf("%d calls after a changed row, want 2 in all", d-o.d0)
	}
}

// movedCiphertextDoesNotOpen: a ciphertext moved to another name does not open.
func (o *openRun) movedCiphertextDoesNotOpen() {
	t := o.t
	if _, err := o.db.Exec(o.ctx, meta.S(`INSERT INTO secrets (name, sealed, set_by, set_at) VALUES ('upstream/moved', ?, 'x', 1)`, o.row)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.other.Get(o.ctx, "upstream/moved"); err == nil || errors.Is(err, seal.ErrUnavailable) || !strings.Contains(err.Error(), "context does not match") {
		t.Fatalf("a ciphertext under another name: %v", err)
	}
}

// deletedIsGone: deleted: gone from the memory too.
func (o *openRun) deletedIsGone() {
	t := o.t
	if err := o.s.Delete(o.ctx, "upstream/hub"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := o.s.Get(o.ctx, "upstream/hub"); found || err != nil {
		t.Fatal(found, err)
	}
}

// downRun is what the steps of TestHsmgateDownIsAnswerableAndNotRepeated share: the stand, the clock and a store that has opened nothing yet.
type downRun struct {
	t     *testing.T
	ctx   context.Context
	hs    *stand
	clk   *clock
	fresh *seal.Store
}

func TestHsmgateDownIsAnswerableAndNotRepeated(t *testing.T) {
	db := testutil.DB(t)
	hs, clk := newStand(), &clock{time.Unix(1_800_000_000, 0)}
	d := &downRun{t: t, ctx: context.Background(), hs: hs, clk: clk}
	d.sealTwo(db)
	d.hsmgateGoesDown()
	d.openValueStays()
	d.notOpenIsRefused()
	d.newPasswordNeedsHsmgate()
	d.refusalOfThePolicy()
}

func (d *downRun) sealTwo(db meta.DB) {
	t := d.t
	s, _ := rows(t, d.hs, db, d.clk)
	if err := s.Set(d.ctx, "ldap", "directory-password", "root"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(d.ctx, "upstream/hub", "hub-password-1", "root"); err != nil {
		t.Fatal(err)
	}
	d.fresh = &seal.Store{DB: db, Hsm: &seal.Hsmgate{T: d.hs, KeyName: "godepot", Now: d.clk.now}}
	if v, _, err := d.fresh.Get(d.ctx, "ldap"); err != nil || v != "directory-password" { // opened once, now in memory
		t.Fatal(v, err)
	}
}

func (d *downRun) hsmgateGoesDown() { d.hs.set(locked) }

// openValueStays: what is open goes on working while its row does not change.
func (d *downRun) openValueStays() {
	if v, _, err := d.fresh.Get(d.ctx, "ldap"); err != nil || v != "directory-password" {
		d.t.Fatalf("an open value while hsmgate is down: %q %v", v, err)
	}
}

// notOpenIsRefused: what is not open is refused, and hsmgate is not asked again for the pause.
func (d *downRun) notOpenIsRefused() {
	t := d.t
	_, d0 := d.hs.calls()
	for range 10 {
		if _, _, err := d.fresh.Get(d.ctx, "upstream/hub"); !errors.Is(err, seal.ErrUnavailable) {
			t.Fatalf("a row that was not open, hsmgate down: %v", err)
		}
	}
	if _, n := d.hs.calls(); n != d0+1 {
		t.Fatalf("%d calls in the pause, want 1", n-d0)
	}
	d.clk.t = d.clk.t.Add(4 * time.Second)
	if _, _, err := d.fresh.Get(d.ctx, "upstream/hub"); !errors.Is(err, seal.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, n := d.hs.calls(); n != d0+2 {
		t.Fatalf("%d calls after the pause, want 2 in all", n-d0)
	}
}

// newPasswordNeedsHsmgate: a new password needs hsmgate, and the old one is not kept in its place.
func (d *downRun) newPasswordNeedsHsmgate() {
	t := d.t
	d.clk.t = d.clk.t.Add(4 * time.Second)
	if err := d.fresh.Set(d.ctx, "upstream/hub", "hub-password-2", "root"); !errors.Is(err, seal.ErrUnavailable) {
		t.Fatalf("Set while hsmgate is down: %v", err)
	}
	d.hs.set(nil)
	d.clk.t = d.clk.t.Add(4 * time.Second)
	if v, _, err := d.fresh.Get(d.ctx, "upstream/hub"); err != nil || v != "hub-password-1" {
		t.Fatalf("the old value after a refused Set: %q %v", v, err)
	}
}

// refusalOfThePolicy: an error that waiting does not cure is not "unavailable": the key or its policy is wrong.
func (d *downRun) refusalOfThePolicy() {
	d.hs.set(&client.Error{Status: 403, Messages: []string{"the key does not allow this context"}})
	d.clk.t = d.clk.t.Add(4 * time.Second)
	if err := d.fresh.Set(d.ctx, "upstream/hub", "hub-password-3", "root"); err == nil || errors.Is(err, seal.ErrUnavailable) {
		d.t.Fatalf("a refusal of the policy: %v", err)
	}
}

func TestTheModeIsKeptInTheDatabase(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	hs, clk := newStand(), &clock{time.Unix(1_800_000_000, 0)}
	path := filepath.Join(t.TempDir(), "seal.key")
	// a database sealed with a key file refuses a replica in the mode hsmgate-rows, and tells what to do
	if _, _, err := seal.Open(ctx, db, path, clk.t); err != nil {
		t.Fatal(err)
	}
	h := &seal.Hsmgate{T: hs, KeyName: "godepot", Now: clk.now}
	if err := seal.OpenRows(ctx, db, h, clk.t); !errors.Is(err, seal.ErrWrongMode) || !strings.Contains(err.Error(), "godepot reseal -to hsmgate-rows") {
		t.Fatalf("a local database, a replica in hsmgate-rows: %v", err)
	}
	if _, err := seal.InspectRows(ctx, db, h); !errors.Is(err, seal.ErrWrongMode) {
		t.Fatalf("validate: %v", err)
	}
}

func TestMovingTheSecretsBetweenTheModes(t *testing.T) {
	db := testutil.DB(t)
	hs, clk := newStand(), &clock{time.Unix(1_800_000_000, 0)}
	m := &moveRun{t: t, ctx: context.Background(), db: db, hs: hs, clk: clk, path: filepath.Join(t.TempDir(), "seal.key")}
	m.want = map[string]string{"ldap": "directory-password", "upstream/hub": "hub-password", "upstream/npm": "npm-token-token"}
	m.sealLocally()
	m.dryRunWritesNothing()
	m.move()
	m.readWithNoKeyFile()
	m.secondMoveIsRefused()
	m.andBack()
	m.hsmgateDownStopsTheMove()
}

// moveRun is what the steps of TestMovingTheSecretsBetweenTheModes share: the database, the stand, the key and the stores of both modes.
type moveRun struct {
	t     *testing.T
	ctx   context.Context
	db    meta.DB
	hs    *stand
	clk   *clock
	path  string
	want  map[string]string
	key   *seal.Key
	local *seal.Store
	h     *seal.Hsmgate
	rows  *seal.Store
	again *seal.Store
	back  *seal.Key
}

func (m *moveRun) sealLocally() {
	t := m.t
	key, _, err := seal.Open(m.ctx, m.db, m.path, m.clk.t)
	if err != nil {
		t.Fatal(err)
	}
	m.key = key
	m.local = &seal.Store{DB: m.db, Key: key, Now: m.clk.now}
	for k, v := range m.want {
		if err := m.local.Set(m.ctx, k, v, "root"); err != nil {
			t.Fatal(err)
		}
	}
	m.h = &seal.Hsmgate{T: m.hs, KeyName: "godepot", Now: m.clk.now}
}

// dryRunWritesNothing: a dry run opens and seals, writes nothing: the database stays in the mode local.
func (m *moveRun) dryRunWritesNothing() {
	t := m.t
	if n, err := m.local.Convert(m.ctx, seal.Local(m.key), m.h, true); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if _, _, err := seal.Open(m.ctx, m.db, m.path, m.clk.t); err != nil {
		t.Fatalf("the database changed in a dry run: %v", err)
	}
}

func (m *moveRun) move() {
	t := m.t
	if n, err := m.local.Convert(m.ctx, seal.Local(m.key), m.h, false); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if _, _, err := seal.Open(m.ctx, m.db, m.path, m.clk.t); !errors.Is(err, seal.ErrWrongMode) {
		t.Fatalf("a replica with the key file after the move: %v", err)
	}
	if err := seal.OpenRows(m.ctx, m.db, m.h, m.clk.t); err != nil {
		t.Fatal(err)
	}
}

// readWithNoKeyFile: read by a program that has no key file at all.
func (m *moveRun) readWithNoKeyFile() {
	m.rows = &seal.Store{DB: m.db, Hsm: m.h}
	for k, v := range m.want {
		if got, _, err := m.rows.Get(m.ctx, k); err != nil || got != v {
			m.t.Fatalf("%s after the move: %q %v", k, got, err)
		}
	}
}

// secondMoveIsRefused: a second move from the old way is refused: the database is not in it any more, nothing is written.
func (m *moveRun) secondMoveIsRefused() {
	if _, err := m.local.Convert(m.ctx, seal.Local(m.key), m.h, false); !errors.Is(err, seal.ErrWrongMode) {
		m.t.Fatalf("a second move: %v", err)
	}
}

func (m *moveRun) andBack() {
	t := m.t
	if n, err := m.rows.Convert(m.ctx, m.h, seal.Local(m.key), false); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	back, _, err := seal.Open(m.ctx, m.db, m.path, m.clk.t)
	if err != nil {
		t.Fatal(err)
	}
	m.back = back
	m.again = &seal.Store{DB: m.db, Key: back}
	for k, v := range m.want {
		if got, _, err := m.again.Get(m.ctx, k); err != nil || got != v {
			t.Fatalf("%s after the way back: %q %v", k, got, err)
		}
	}
}

// hsmgateDownStopsTheMove: hsmgate down: the move stops and writes nothing.
func (m *moveRun) hsmgateDownStopsTheMove() {
	t := m.t
	m.hs.set(locked)
	if _, err := m.again.Convert(m.ctx, seal.Local(m.back), m.h, false); !errors.Is(err, seal.ErrUnavailable) {
		t.Fatalf("a move while hsmgate is down: %v", err)
	}
	if got, _, err := m.again.Get(m.ctx, "ldap"); err != nil || got != "directory-password" {
		t.Fatal(got, err)
	}
}

func TestSealedValuesOfOurOwn(t *testing.T) {
	hs, clk := newStand(), &clock{time.Unix(1_800_000_000, 0)}
	h := &seal.Hsmgate{T: hs, KeyName: "godepot", Now: clk.now}
	ctx := context.Background()
	ct, err := h.SealValue(ctx, seal.TenantContext("godepot"), "the-tenant-secret-16")
	if err != nil || !strings.HasPrefix(ct, "vault:") {
		t.Fatal(ct, err)
	}
	if v, err := h.OpenValue(ctx, seal.TenantContext("godepot"), ct+"\n"); err != nil || v != "the-tenant-secret-16" {
		t.Fatal(v, err)
	}
	if _, err := h.OpenValue(ctx, seal.TenantContext("another"), ct); err == nil || errors.Is(err, seal.ErrUnavailable) {
		t.Fatalf("the ciphertext of one tenant for another: %v", err)
	}
}
