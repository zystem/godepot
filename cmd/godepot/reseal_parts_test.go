package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/seal"
)

// resealCase is one move of the secrets: the state of the database and of the settings before it, and what it must print, say and leave.
type resealCase struct {
	name    string
	state   string // none (no seal), local0 (the mode local, no secrets), local3 (three secrets), rows3 (three secrets sealed by hsmgate)
	to      string
	dry     bool
	hsm     string // full, none (not given), keyonly (only the name of the key), nokey (all but the name of the key), other (a key of another name)
	keyFile string // valid, missing, garbage, unset
	down    bool

	wantOut   string // the whole of what was printed ("DIR" for the folder of the key file)
	wantErr   string // a part of the error
	wantMode  string
	wantKey   string // the name of the key of hsmgate for the mode hsmgate-rows
	wantRows  int
	wantAudit string // the detail of the audit line, none when empty
}

type resealResult struct {
	out, err, mode, key, audit string
	cause                      error // the error itself
	rows                       int
	opened                     map[string]string // the secrets opened with the key file, in the mode local
}

const resealPlain = "value-of-the-secret-0123456789"

// resealRun makes the state of c, runs the move and reads what it left.
func resealRun(t *testing.T, c resealCase) resealResult {
	t.Helper()
	standEnv(t)
	ctx := context.Background()
	cfg, err := loadConfig(envOf(map[string]string{
		"GODEPOT_RQLITE_URL": os.Getenv("GODEPOT_RQLITE_URL"), "GODEPOT_BLOBGATE_URL": os.Getenv("GODEPOT_BLOBGATE_URL"),
		"GODEPOT_BLOBGATE_TENANT": os.Getenv("GODEPOT_BLOBGATE_TENANT"), "GODEPOT_BLOBGATE_SECRET": os.Getenv("GODEPOT_BLOBGATE_SECRET"),
	}))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := newApp(cfg, &out, io.Discard)
	a.hsmWait = time.Nanosecond
	if err := a.start(ctx, false); err != nil { // the tables
		t.Fatal(err)
	}
	clean := func() {
		for _, q := range []string{"DELETE FROM secrets", "DELETE FROM seal", "DELETE FROM audit WHERE action = 'seal.reseal'"} {
			if _, err := a.db.Exec(ctx, meta.S(q)); err != nil {
				t.Fatal(err)
			}
		}
	}
	clean()
	t.Cleanup(clean)
	hs := newHsmgateStandIn(t)
	hcfg := hs.setup(t)
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "seal.key")
	resealState(t, a, c, hcfg, keyFile)
	cfg.SealKeyFile = keyFile
	if c.keyFile == "unset" {
		cfg.SealKeyFile = ""
	}
	cfg.Hsmgate = resealSettings(c.hsm, hcfg)
	hs.setDown(c.down)
	rerr := a.resealTo(ctx, c.to, c.dry)
	return resealRead(t, a, &out, rerr, keyFile, dir)
}

// resealState makes the database as c says, the key file as c says, and leaves a.cfg alone.
func resealState(t *testing.T, a *app, c resealCase, hcfg Hsmgate, keyFile string) {
	t.Helper()
	ctx := context.Background()
	if c.state != "none" {
		key, _, err := seal.Open(ctx, a.db, keyFile, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		local := &seal.Store{DB: a.db, Key: key}
		for _, n := range []string{"upstream/a", "upstream/b", "ldap"}[:map[string]int{"local0": 0, "local3": 3, "rows3": 3}[c.state]] {
			if err := local.Set(ctx, n, resealPlain+n, "root"); err != nil {
				t.Fatal(err)
			}
		}
		if c.state == "rows3" {
			h, err := newHsmgate(hcfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := (&seal.Store{DB: a.db}).Convert(ctx, seal.Local(key), h, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	switch c.keyFile {
	case "missing":
		if err := os.Remove(keyFile); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	case "garbage":
		if err := os.WriteFile(keyFile, []byte("not a key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func resealSettings(kind string, h Hsmgate) Hsmgate {
	switch kind {
	case "none":
		return Hsmgate{}
	case "keyonly":
		return Hsmgate{Key: h.Key}
	case "nokey":
		h.Key = ""
	case "other":
		h.Key = "other"
	}
	return h
}

// resealRead reads what a move left: what it printed, the mode, the secrets, the key file and the audit line.
func resealRead(t *testing.T, a *app, out *bytes.Buffer, rerr error, keyFile, dir string) resealResult {
	t.Helper()
	ctx := context.Background()
	r := resealResult{out: strings.ReplaceAll(out.String(), dir, "DIR"), opened: map[string]string{}}
	if rerr != nil {
		r.cause = rerr
		r.err = strings.ReplaceAll(rerr.Error(), dir, "DIR")
	}
	var err error
	if r.mode, r.key, err = seal.ModeOfDatabase(ctx, a.db); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(ctx, meta.S(`SELECT name FROM secrets ORDER BY name`))
	if err != nil {
		t.Fatal(err)
	}
	r.rows = len(rows)
	if k, kerr := seal.ReadKey(keyFile); kerr == nil && r.mode == seal.ModeLocal {
		st := &seal.Store{DB: a.db, Key: k}
		for _, row := range rows {
			name, _ := row[0].(string)
			v, _, gerr := st.Get(ctx, name)
			if gerr != nil {
				t.Fatalf("%s cannot be opened with the key file: %v", name, gerr)
			}
			r.opened[name] = v
		}
	}
	au, err := a.db.Query(ctx, meta.S(`SELECT detail FROM audit WHERE action = 'seal.reseal' AND actor = 'cli' AND result = ?`, string(audit.OK)))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range au {
		r.audit += row[0].(string)
	}
	return r
}

func checkReseal(t *testing.T, c resealCase) {
	t.Helper()
	r := resealRun(t, c)
	if r.out != c.wantOut {
		t.Errorf("printed %q, want %q", r.out, c.wantOut)
	}
	if (c.wantErr == "") != (r.err == "") || !strings.Contains(r.err, c.wantErr) {
		t.Errorf("error %q, want one with %q", r.err, c.wantErr)
	}
	if r.mode == seal.ModeLocal {
		r.key = "" // the mode local keeps the check value of the key, which is a new one after a move
	}
	if r.mode != c.wantMode || r.key != c.wantKey || r.rows != c.wantRows {
		t.Errorf("mode %q key %q rows %d, want %q %q %d", r.mode, r.key, r.rows, c.wantMode, c.wantKey, c.wantRows)
	}
	if c.down && c.wantErr != "" && !errors.Is(r.cause, seal.ErrUnavailable) {
		t.Errorf("the error %v does not say that hsmgate was not reached (seal.ErrUnavailable)", r.cause)
	}
	if r.audit != c.wantAudit {
		t.Errorf("audit %q, want %q", r.audit, c.wantAudit)
	}
	if r.mode == seal.ModeLocal {
		for n, v := range r.opened {
			if v != resealPlain+n {
				t.Errorf("%s opens as %q with the key file", n, v)
			}
		}
	}
}

func TestResealRefusesBeforeItReadsAnything(t *testing.T) {
	cases := []resealCase{
		{name: "already local", state: "local3", to: "local", hsm: "full", keyFile: "valid",
			wantOut: "the database is sealed in the mode local already: nothing to do\n", wantMode: "local", wantRows: 3},
		{name: "already in hsmgate-rows with this key", state: "rows3", to: "hsmgate-rows", hsm: "full", keyFile: "valid",
			wantOut: "the database is sealed in the mode hsmgate-rows already: nothing to do\n", wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
		{name: "to rows with no name of a key", state: "local3", to: "hsmgate-rows", hsm: "nokey", keyFile: "valid",
			wantErr: "reseal -to hsmgate-rows: GODEPOT_HSMGATE_URL, _KEY, _CERT and _KEYFILE are required", wantMode: "local", wantRows: 3},
		{name: "to rows with no settings at all", state: "local3", to: "hsmgate-rows", hsm: "none", keyFile: "valid",
			wantErr: "reseal -to hsmgate-rows: GODEPOT_HSMGATE_URL, _KEY, _CERT and _KEYFILE are required", wantMode: "local", wantRows: 3},
		{name: "no key file", state: "rows3", to: "local", hsm: "full", keyFile: "unset",
			wantErr: "reseal -to local: GODEPOT_SEAL_KEY_FILE is required", wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
		{name: "no key file, and no settings of hsmgate, to rows", state: "none", to: "hsmgate-rows", hsm: "full", keyFile: "unset",
			wantErr: "reseal -to hsmgate-rows: GODEPOT_SEAL_KEY_FILE is required"},
		{name: "settings that cannot make a client", state: "rows3", to: "local", hsm: "keyonly", keyFile: "valid",
			wantErr: "reseal -to local: hsmgate: ", wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
		{name: "rows to another key", state: "rows3", to: "hsmgate-rows", hsm: "other", keyFile: "valid",
			wantErr:  `reseal -to hsmgate-rows: the database is sealed with the key "godepot" of hsmgate: a move to another key is not made by this command`,
			wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
		{name: "to local with no settings of hsmgate", state: "rows3", to: "local", hsm: "none", keyFile: "valid",
			wantErr:  "reseal -to local: the database is sealed by hsmgate: its settings (GODEPOT_HSMGATE_*) are needed to open the secrets",
			wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkReseal(t, c) })
	}
}

func TestResealToHsmgateRows(t *testing.T) {
	cases := []resealCase{
		{name: "a database with no seal", state: "none", to: "hsmgate-rows", hsm: "full", keyFile: "missing",
			wantOut: "the database had no secrets sealed: it is now in the mode hsmgate-rows, with the key \"godepot\"\n", wantMode: "hsmgate-rows", wantKey: "godepot"},
		{name: "a dry run writes nothing", state: "local3", to: "hsmgate-rows", dry: true, hsm: "full", keyFile: "valid",
			wantOut: "dry run: 3 secrets were opened and sealed again and opened once more, and nothing was written; the database is still in the mode local\n", wantMode: "local", wantRows: 3},
		{name: "the move", state: "local3", to: "hsmgate-rows", hsm: "full", keyFile: "valid",
			wantOut:  "3 secrets are sealed by hsmgate (key \"godepot\"): give every replica GODEPOT_SEAL_MODE=hsmgate-rows and the settings of hsmgate, and restart it; the key file may be kept as a copy\n",
			wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3, wantAudit: "3 secrets, mode local to hsmgate-rows"},
		{name: "the move of a database with no secrets", state: "local0", to: "hsmgate-rows", hsm: "full", keyFile: "valid",
			wantOut:  "0 secrets are sealed by hsmgate (key \"godepot\"): give every replica GODEPOT_SEAL_MODE=hsmgate-rows and the settings of hsmgate, and restart it; the key file may be kept as a copy\n",
			wantMode: "hsmgate-rows", wantKey: "godepot", wantAudit: "0 secrets, mode local to hsmgate-rows"},
		{name: "a key file that is not there", state: "local3", to: "hsmgate-rows", hsm: "full", keyFile: "missing",
			wantErr: "reseal -to hsmgate-rows: the seal key: open DIR/seal.key: no such file or directory", wantMode: "local", wantRows: 3},
		{name: "a key file that is not a key", state: "local3", to: "hsmgate-rows", hsm: "full", keyFile: "garbage",
			wantErr: "reseal -to hsmgate-rows: the seal key: DIR/seal.key is not a seal key", wantMode: "local", wantRows: 3},
		{name: "hsmgate does not answer the move", state: "local3", to: "hsmgate-rows", hsm: "full", keyFile: "valid", down: true,
			wantErr: "reseal -to hsmgate-rows: hsmgate does not answer (the move; waited up to 1ns)", wantMode: "local", wantRows: 3},
		{name: "hsmgate does not answer the test", state: "none", to: "hsmgate-rows", hsm: "full", keyFile: "valid", down: true,
			wantErr: "reseal -to hsmgate-rows: hsmgate does not answer (the seal test; waited up to 1ns)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkReseal(t, c) })
	}
}

func TestResealToLocal(t *testing.T) {
	cases := []resealCase{
		{name: "a database with no seal", state: "none", to: "local", hsm: "full", keyFile: "missing",
			wantOut: "the database had no secrets sealed: it is now in the mode local\n", wantMode: "local"},
		{name: "a database with no seal, hsmgate down: it is not asked", state: "none", to: "local", hsm: "full", keyFile: "missing", down: true,
			wantOut: "the database had no secrets sealed: it is now in the mode local\n", wantMode: "local"},
		{name: "a dry run writes nothing", state: "rows3", to: "local", dry: true, hsm: "full", keyFile: "missing",
			wantOut:  "dry run: 3 secrets were opened and sealed again and opened once more, and nothing was written; the database is still in the mode hsmgate-rows\n",
			wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
		{name: "the move", state: "rows3", to: "local", hsm: "full", keyFile: "missing",
			wantOut:  "3 secrets are sealed with the key of DIR/seal.key: take GODEPOT_SEAL_MODE=hsmgate-rows out (or set it to local), give every replica that file as GODEPOT_SEAL_KEY_FILE, and restart it\n",
			wantMode: "local", wantRows: 3, wantAudit: "3 secrets, mode hsmgate-rows to local"},
		{name: "a key file that is not a key", state: "rows3", to: "local", hsm: "full", keyFile: "garbage",
			wantErr: "reseal -to local: the seal key: DIR/seal.key is not a seal key", wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
		{name: "hsmgate does not answer", state: "rows3", to: "local", hsm: "full", keyFile: "missing", down: true,
			wantErr: "reseal -to local: hsmgate does not answer (the move; waited up to 1ns)", wantMode: "hsmgate-rows", wantKey: "godepot", wantRows: 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkReseal(t, c) })
	}
}
