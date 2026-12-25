package oci

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/blob"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/settings"
)

const finishUpload = "0123456789abcdef0123456789abcdef"

// finDB is a made-up database for the end of an upload: the parts that the upload has, and whether its row is still there.
type finDB struct {
	log       *plog
	parts     []string // the contents of the parts, in order
	session   bool
	failQuery string
	execs     int
	failExec  int
	failWhy   string            // "": the database is down; else the guard that refuses
	put       map[string]string // what the store was given: the digest, and the bytes
}

// bytesOf finds a blob that is a part of the upload, or that the store was given.
func (d *finDB) bytesOf(digest string) (string, bool) {
	for _, c := range d.parts {
		if blob.SumHex([]byte(c)) == digest {
			return c, true
		}
	}
	c, ok := d.put[digest]
	return c, ok
}

func (d *finDB) Query(_ context.Context, s meta.Stmt) (meta.Rows, error) {
	d.log.add(fmt.Sprint("query ", strings.Join(strings.Fields(s.SQL), " "), s.Args))
	if d.failQuery != "" && strings.Contains(s.SQL, d.failQuery) {
		return nil, &meta.Unavailable{Msg: "down"}
	}
	switch {
	case strings.HasPrefix(s.SQL, "SELECT digest, size FROM oci_parts"):
		var rows meta.Rows
		for _, c := range d.parts {
			rows = append(rows, []any{blob.SumHex([]byte(c)), int64(len(c))})
		}
		return rows, nil
	case strings.HasPrefix(s.SQL, "SELECT size, parts FROM oci_uploads") && d.session:
		return meta.Rows{{int64(5), int64(len(d.parts))}}, nil
	case strings.HasPrefix(s.SQL, "SELECT size, key FROM blobs WHERE digest"):
		dg, _ := s.Args[0].(string)
		if c, ok := d.bytesOf(dg); ok {
			return meta.Rows{{int64(len(c)), "k/" + dg}}, nil
		}
	case strings.HasPrefix(s.SQL, "SELECT key, state FROM blobs"):
		return meta.Rows{{"blobs/k", "incoming"}}, nil
	}
	return nil, nil
}

func (d *finDB) Exec(_ context.Context, stmts ...meta.Stmt) ([]int64, error) {
	d.execs++
	var parts []string
	for _, s := range stmts {
		parts = append(parts, strings.Join(strings.Fields(s.SQL), " ")+fmt.Sprint(s.Args))
	}
	d.log.add("exec " + strings.Join(parts, " | "))
	if d.failExec > 0 && d.execs == d.failExec {
		if d.failWhy != "" {
			return nil, &meta.Refused{Why: d.failWhy}
		}
		return nil, &meta.Unavailable{Msg: "down"}
	}
	return make([]int64, len(stmts)), nil
}

type finStore struct {
	log     *plog
	db      *finDB
	putFail bool
	getFail bool
}

func (s *finStore) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	s.log.add(fmt.Sprint("put ", key, " ", len(b)))
	if s.db.put == nil {
		s.db.put = map[string]string{}
	}
	s.db.put[blob.SumHex(b)] = string(b)
	if s.putFail {
		return 0, errors.New("store down")
	}
	return int64(len(b)), nil
}
func (s *finStore) Link(context.Context, string, string, int64) (bool, error) { return true, nil }
func (s *finStore) Get(_ context.Context, key string, _, _ int64) (io.ReadCloser, error) {
	s.log.add("get " + key)
	if s.getFail {
		return nil, errors.New("get failed")
	}
	if c, ok := s.db.bytesOf(strings.TrimPrefix(key, "k/")); ok {
		return io.NopCloser(strings.NewReader(c)), nil
	}
	return nil, blob.ErrNotFound
}
func (s *finStore) Delete(context.Context, string) error                       { return nil }
func (s *finStore) List(context.Context, string, func(blob.Entry) error) error { return nil }

// finCase is one case of TestFinish.
type finCase struct {
	name    string
	parts   []string
	body    *string // nil: no body; the length of the request is known unless unknownLen
	unknown bool    // the length of the body is not known (-1)
	digest  string  // "match" (of all the bytes), "part" (of the first part), "other", "invalid" or "missing"
	db      finDB
	putFail bool
	getFail bool
	// what must come of it
	code    int
	errCode string
	has     []string // pieces of the log
	not     []string
	execs   int // how many Execs (0: not looked at)
	// the Exec that keeps the blob: how many of its statements end an upload (DELETE FROM uploads); nil: not looked at
	ended *int
	// how many Execs are the end of an upload that is given up (a lone UPDATE of the blob that it held); nil: not looked at
	abandons *int
	refused  int64
	writes   int64
}

func str(s string) *string { return &s }

func count(n int) *int { return &n }

func (c finCase) run(t *testing.T) {
	lw := &plog{}
	db := c.db
	db.log, db.parts = lw, c.parts
	st := &finStore{log: lw, db: &db, putFail: c.putFail, getFail: c.getFail}
	fixed := func() time.Time { return time.Unix(1000, 0) }
	reg := metrics.New()
	writes, refused := reg.Counter("writes", "x", "repo"), reg.Counter("refused", "x", "reason")
	h := &OCI{Blobs: &blob.Layer{DB: &db, Store: st, Now: fixed}, DB: &db, Audit: &audit.Log{DB: &db, Now: fixed}, Writes: writes, Refused: refused, Now: fixed}
	q := format.Request{Repo: &settings.Repo{Name: "r"}, Principal: &auth.Principal{}, Address: "r", Remote: "1.2.3.4"}
	all := strings.Join(c.parts, "")
	if c.body != nil {
		all += *c.body
	}
	url := "/v2/r/img/blobs/uploads/" + finishUpload
	switch c.digest {
	case "match":
		url += "?digest=sha256:" + blob.SumHex([]byte(all))
	case "part":
		url += "?digest=sha256:" + blob.SumHex([]byte(c.parts[0]))
	case "other":
		url += "?digest=sha256:" + strings.Repeat("0", 64)
	case "invalid":
		url += "?digest=md5:xyz"
	}
	var body io.Reader = http.NoBody
	if c.body != nil {
		body = strings.NewReader(*c.body)
	}
	rq := httptest.NewRequest("PUT", url, body)
	if c.body == nil {
		rq.ContentLength = 0
	} else if c.unknown {
		rq.ContentLength = -1
	}
	rec := httptest.NewRecorder()
	h.finish(rec, rq, q, "img", &session{id: finishUpload, size: 5, parts: int64(len(c.parts))})
	if rec.Code != c.code || (c.errCode != "" && !strings.Contains(rec.Body.String(), c.errCode)) {
		t.Errorf("%d %s, want %d %s", rec.Code, rec.Body.String(), c.code, c.errCode)
	}
	c.checkLog(t, lw.l, db.execs)
	if refused.Value("digest") != c.refused || writes.Value("r") != c.writes {
		t.Errorf("refused %d, writes %d", refused.Value("digest"), writes.Value("r"))
	}
}

// checkLog sees what the database and the store were told: the pieces that must and must not be there, the Execs that give up an upload, and the one that keeps the blob.
func (c finCase) checkLog(t *testing.T, log []string, execs int) {
	all := strings.Join(log, "\n")
	for _, p := range c.has {
		if !strings.Contains(all, p) {
			t.Errorf("no %q in\n%s", p, all)
		}
	}
	for _, p := range c.not {
		if strings.Contains(all, p) {
			t.Errorf("%q in\n%s", p, all)
		}
	}
	if c.execs != 0 && execs != c.execs {
		t.Errorf("%d Execs, want %d\n%s", execs, c.execs, all)
	}
	gave, commit := 0, ""
	for _, l := range log {
		if strings.HasPrefix(l, "exec UPDATE blobs SET unref_since = ?") {
			gave++
		}
		if strings.Contains(l, "INSERT OR IGNORE INTO oci_blobs") {
			commit = l
		}
	}
	if c.abandons != nil && gave != *c.abandons {
		t.Errorf("%d uploads given up, want %d\n%s", gave, *c.abandons, all)
	}
	if got := strings.Count(commit, "DELETE FROM uploads WHERE id = ?"); c.ended != nil && got != *c.ended {
		t.Errorf("%d uploads ended in the Exec that keeps the blob, want %d: %s", got, *c.ended, commit)
	}
}

func TestFinish(t *testing.T) {
	const committed = "INSERT OR IGNORE INTO oci_blobs"
	abandoned := "exec UPDATE blobs SET unref_since = ?" // a lone Exec of the end of an upload that is given up (a commit starts with its guards)
	for _, c := range []finCase{
		{name: "a digest that is not one", digest: "invalid", code: 400, errCode: "DIGEST_INVALID", not: []string{"query"}},
		{name: "no digest at all", digest: "missing", code: 400, errCode: "DIGEST_INVALID"},
		{name: "the database is down when the parts are read", digest: "match", db: finDB{failQuery: "oci_parts"}, code: 503, errCode: "UNAVAILABLE", not: []string{committed, "query SELECT size, parts"}},
		{name: "no parts and no body: an empty blob", digest: "match", db: finDB{session: true}, code: 201, has: []string{committed, "query SELECT size, parts FROM oci_uploads"}, writes: 1},
		{name: "no parts and no body, and the upload is gone", digest: "match", code: 404, errCode: "BLOB_UPLOAD_UNKNOWN", not: []string{committed}},
		{name: "no parts and no body, and the database is down when the upload is looked for", digest: "match", db: finDB{failQuery: "oci_uploads"}, code: 503, not: []string{committed}},
		{name: "no parts: the body is the blob", body: str("the whole blob"), digest: "match", code: 201, has: []string{committed, "put uploads/", "DELETE FROM oci_parts"}, not: []string{"query SELECT size, parts FROM oci_uploads", abandoned}, ended: count(1), writes: 1},
		{name: "no parts and a body that does not have the digest", body: str("the whole blob"), digest: "other", code: 400, errCode: "DIGEST_INVALID", not: []string{committed}, refused: 1},
		{name: "one part ends the upload with no second write", parts: []string{"only part"}, digest: "match", db: finDB{session: true}, code: 201, has: []string{committed, "DELETE FROM oci_uploads WHERE id = ?", "SELECT 1 FROM oci_uploads WHERE id = ?"}, not: []string{"put uploads/"}, execs: 1, ended: count(0), writes: 1},
		{name: "one part that does not have the digest", parts: []string{"only part"}, digest: "other", code: 400, errCode: "DIGEST_INVALID", not: []string{committed, abandoned}, refused: 1},
		{name: "one part and an empty body of unknown length: the empty one is given up", parts: []string{"only part"}, body: str(""), unknown: true, digest: "match", code: 201, has: []string{committed, "put uploads/XX 0", "XXXX 9 1000]", abandoned}, not: []string{"get k/"}, ended: count(0), abandons: count(1), writes: 1},
		{name: "one part and a body: both are written as one blob", parts: []string{"first "}, body: str("second"), digest: "match", code: 201, has: []string{committed, "get k/"}, not: []string{abandoned}, ended: count(2), writes: 1},
		{name: "one part and a body that do not have the digest: the last part is given up", parts: []string{"first "}, body: str("second"), digest: "other", code: 400, errCode: "DIGEST_INVALID", has: []string{abandoned}, not: []string{committed}, abandons: count(2), refused: 1},
		{name: "a body that is the digest of the first part only: given up", parts: []string{"first "}, body: str("second"), digest: "part", code: 400, has: []string{abandoned}, not: []string{committed}, abandons: count(2), refused: 1},
		{name: "two parts", parts: []string{"first ", "second"}, digest: "match", code: 201, has: []string{committed, "get k/"}, not: []string{abandoned}, ended: count(1), writes: 1},
		{name: "two parts that do not have the digest", parts: []string{"first ", "second"}, digest: "other", code: 400, errCode: "DIGEST_INVALID", not: []string{committed}, refused: 1},
		{name: "two parts and the store cannot be read", parts: []string{"first ", "second"}, digest: "match", getFail: true, code: 502, not: []string{committed}, abandons: count(1)},
		{name: "a part and a body, and the store cannot be read: the last part is given up", parts: []string{"first "}, body: str("second"), digest: "match", getFail: true, code: 502, has: []string{abandoned}, not: []string{committed}, abandons: count(2)},
		{name: "a part and a body, and the store cannot take the last part", parts: []string{"first "}, body: str("second"), digest: "match", putFail: true, code: 502, not: []string{committed}},
		{name: "the upload goes while it is ended", parts: []string{"only part"}, digest: "match", db: finDB{failExec: 1, failWhy: "upload_gone"}, code: 404, errCode: "BLOB_UPLOAD_UNKNOWN"},
		{name: "the database is down when the blob is committed", parts: []string{"only part"}, digest: "match", db: finDB{failExec: 1}, code: 503},
	} {
		t.Run(c.name, c.run)
	}
}
