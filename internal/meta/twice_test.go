package meta

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/rqtest"
)

// twice stands between the client and rqlite and does to each list what a node of rqlite that sends it on to the leader may do (cluster.Client.retry in rqlite 10.5.1): it sends it to the
// database, then, when lost is set, drops that answer and sends the same list once more, and gives the client the second answer, or, when broken is set, an error in place of an answer.
type twice struct {
	to         string
	lost       atomic.Bool // the first answer is lost and the list is sent again
	broken     atomic.Bool // the list is applied, and the client is told the database failed
	hangAfter  atomic.Bool // the list is applied, and no answer comes until the client gives up (a node that sent it to a leader that died)
	queryHang  atomic.Bool // a query gets no answer until the client gives up
	hangBefore atomic.Bool // the list is not sent on, and no answer comes until the client gives up
	execs      atomic.Int64
}

func (p *twice) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	send := func() (*http.Response, []byte, error) {
		resp, err := http.Post(p.to+r.URL.RequestURI(), "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
		data, err := io.ReadAll(resp.Body)
		return resp, data, err
	}
	if strings.HasPrefix(r.URL.Path, "/db/query") && p.queryHang.Swap(false) {
		<-r.Context().Done()
		return
	}
	if strings.HasPrefix(r.URL.Path, "/db/execute") && p.hangBefore.Swap(false) {
		p.execs.Add(1)
		<-r.Context().Done()
		return
	}
	resp, data, err := send()
	if err == nil && strings.HasPrefix(r.URL.Path, "/db/execute") {
		p.execs.Add(1)
		if p.lost.Load() {
			resp, data, err = send()
		}
		if p.hangAfter.Swap(false) {
			<-r.Context().Done()
			return
		}
		if p.broken.Swap(false) {
			// as rqlite answers when the leader applied the list and its node lost the connection to it
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":"dial tcp 10.0.0.3:4002: connect: connection refused"}`))
			return
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

func twiceDB(t *testing.T) (*Rqlite, *twice) {
	t.Helper()
	testDB(t) // the tables of these tests
	p := &twice{to: strings.TrimRight(rqtest.URL(t), "/")}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return NewRqlite(srv.URL), p
}

// A list sent twice by the database is applied once, and its answer is that of the try that was applied: not the refusal of its guard, nor "0 rows", which the second try gives.
func TestAListSentTwiceIsAppliedOnce(t *testing.T) {
	db, p := twiceDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, S(`SELECT 1`)); err != nil { // the client makes the table of its marks first
		t.Fatal(err)
	}
	p.execs.Store(0)
	p.lost.Store(true)

	// the guard holds for the first try only: once the row is there, the second is refused
	n, err := db.Exec(ctx, Unless("there", `SELECT 1 FROM meta_t WHERE a = 1`), S(`INSERT INTO meta_t VALUES (1, 'one')`))
	if err != nil {
		t.Fatalf("the list was applied by the first try, and the answer is %v", err)
	}
	if n[1] != 1 {
		t.Fatalf("rows %v, want the insert's 1", n)
	}
	// the second try changes nothing and would say 0
	n, err = db.Exec(ctx, S(`UPDATE meta_t SET b = 'x' WHERE b = 'one'`))
	if err != nil || n[0] != 1 {
		t.Fatalf("rows %v %v, want 1: the try that changed the row is the one that counts", n, err)
	}
	if got := count(t, db); got != 1 {
		t.Fatalf("%d rows", got)
	}
	if p.execs.Load() != 2 {
		t.Fatalf("%d lists went through the stand-in, want 2", p.execs.Load())
	}

	// a refusal of the try that counted is still a refusal, with its word
	_, err = db.Exec(ctx, Guard("no_seven", `SELECT 1 FROM meta_t WHERE a = 7`), S(`DELETE FROM meta_t`))
	if why, ok := RefusedBy(err); !ok || why != "no_seven" || count(t, db) != 1 {
		t.Fatalf("got %v", err)
	}
	_, err = db.Exec(ctx, S(`INSERT INTO meta_t VALUES (1, 'again')`))
	var r *Refused
	if !errors.As(err, &r) || r.Index != 0 || r.Why != "" {
		t.Fatalf("a unique key of the caller's list: %v", err)
	}
}

// A list that the database applied and answered with an error is sent again, and the mark tells that it was applied.
func TestAListAnsweredWithAnErrorAfterItWasApplied(t *testing.T) {
	db, p := twiceDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, S(`SELECT 1`)); err != nil { // the client makes the table of its marks first
		t.Fatal(err)
	}
	before := Retries()
	p.broken.Store(true)
	n, err := db.Exec(ctx, Unless("there", `SELECT 1 FROM meta_t WHERE a = 1`), S(`INSERT INTO meta_t VALUES (1, 'one')`))
	if err != nil || n[1] != 1 {
		t.Fatalf("rows %v, %v: the list was applied", n, err)
	}
	if count(t, db) != 1 || Retries() == before {
		t.Fatalf("%d rows, %d retries", count(t, db), Retries()-before)
	}
}

// The table of the marks is made again when someone removed it, and the list is applied.
func TestTheMarksAreMadeAgain(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, S(`INSERT INTO meta_t VALUES (1, 'one')`)); err != nil {
		t.Fatal(err)
	}
	other := NewRqlite(rqtest.URL(t))
	if _, err := other.post(ctx, "/db/execute", []Stmt{S(`DROP TABLE ` + markTable)}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Exec(ctx, S(`INSERT INTO meta_t VALUES (2, 'two')`)); err != nil || n[0] != 1 {
		t.Fatalf("%v %v", n, err)
	}
	// the old marks are removed every markSweep lists
	for range markSweep {
		if _, err := db.Exec(ctx, S(`UPDATE meta_t SET b = b`)); err != nil {
			t.Fatal(err)
		}
	}
	if count(t, db) != 2 {
		t.Fatal("rows")
	}
}

// A try that gets no answer is given up after TryTimeout and the list is sent again, whether the first try was applied or never reached the database; the list is applied once, and the call is
// answered after about one try and not after the whole of the time that a node of rqlite waits for a dead leader.
func TestATryWithNoAnswerIsGivenUpAndTheListSentAgain(t *testing.T) {
	for _, mode := range []string{"applied", "not sent"} {
		t.Run(mode, func(t *testing.T) {
			db, p := twiceDB(t)
			db.try = 400 * time.Millisecond
			ctx := context.Background()
			if _, err := db.Exec(ctx, S(`SELECT 1`)); err != nil { // the client makes the table of its marks first
				t.Fatal(err)
			}
			p.execs.Store(0)
			if mode == "applied" {
				p.hangAfter.Store(true)
			} else {
				p.hangBefore.Store(true)
			}
			before := Retries()
			start := time.Now()
			n, err := db.Exec(ctx, Unless("there", `SELECT 1 FROM meta_t WHERE a = 1`), S(`INSERT INTO meta_t VALUES (1, 'one')`))
			took := time.Since(start)
			if err != nil || len(n) != 2 || n[1] != 1 {
				t.Fatalf("rows %v, %v: the list was applied once", n, err)
			}
			if took < db.try || took > 3*db.try {
				t.Fatalf("answered after %v, want about one try (%v), not the 15 s of a call", took, db.try)
			}
			if got := count(t, db); got != 1 {
				t.Fatalf("%d rows", got)
			}
			if Retries() == before || p.execs.Load() != 2 {
				t.Fatalf("%d retries, %d lists through the stand-in, want a retry and 2 lists", Retries()-before, p.execs.Load())
			}
		})
	}
}

// A query that gets no answer is given up after a try and sent again.
func TestAQueryWithNoAnswerIsSentAgain(t *testing.T) {
	db, p := twiceDB(t)
	db.try = 400 * time.Millisecond
	ctx := context.Background()
	if _, err := db.Exec(ctx, S(`INSERT INTO meta_t VALUES (5, 'five')`)); err != nil {
		t.Fatal(err)
	}
	p.queryHang.Store(true)
	start := time.Now()
	rows, err := db.Query(ctx, S(`SELECT b FROM meta_t WHERE a = 5`))
	if err != nil || len(rows) != 1 || Str(rows[0][0]) != "five" {
		t.Fatalf("%v, %v", rows, err)
	}
	if took := time.Since(start); took < db.try || took > 3*db.try {
		t.Fatalf("answered after %v, want about one try (%v)", took, db.try)
	}
}
