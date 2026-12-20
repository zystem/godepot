package meta

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Rqlite is a DB kept in rqlite (http://host:4001), one node or a cluster behind one address. It is safe for concurrent use.
//
// Each list given to Exec is applied once at most, however often it reaches the database. That is needed because rqlite itself sends a call twice: a node that sends a call on to the leader
// tries it at least twice by itself (cluster.Client.retry in rqlite 10.5.1, `max(1, retries)`), first over a connection of its pool and then over a new one. So a list may be applied by the
// first try and refused by the second (its guard no longer holds once the list itself was applied), or the second may change nothing and say so ("0 rows"), or the answer may be an error
// ("connection refused", "not leader") after a first try that the leader did apply. Without a mark, each of these would be taken for the wrong answer.
//
// The mark: the first statement of every list writes a row of its own into exec_marks, with an id that is new for the list, and after each statement of the list the number of rows it changed
// is added to that row. The row is written with the list or not at all. A second try of the same list is refused by the unique id at its first statement, before any statement of the list
// runs, and the numbers are read from the row. A list that gets no answer is sent again for up to RetryFor: the mark makes that safe too. A try that is not answered within TryTimeout is given
// up and the list is sent again, so a call that went to a leader that has just died (and waits for the timeout of rqlite) is not waited for to its end: the abandoned try may still be applied
// by the leader later, and then it is the one that the mark lets through and the new try is the one that is refused (or the other way round), never both.
type Rqlite struct {
	base  string
	http  *http.Client
	try   time.Duration // the most one try may take (TryTimeout; shorter in tests)
	ready atomic.Bool   // exec_marks is there
	execs atomic.Int64  // lists sent; old marks are removed with every markSweep-th
}

const (
	// CallTimeout is the most one call to the database may take, all its tries together.
	CallTimeout = 15 * time.Second
	// TryTimeout is the most one try of a call may take. A call that was sent to a leader that had just been killed may get no answer until the timeout that rqlite is given for it (12 s
	// before, which was the whole of what a client waited); the call is given up after this and sent again, to the new leader.
	TryTimeout = 5 * time.Second
	// RetryFor is how long a call that failed is sent again: about an election of rqlite (its election timeout is 1 s by default; blobgate measured 1.8 to 2.4 s). The time of a try that was
	// given up for TryTimeout does not count in it (it was not an answer), but all the tries together stay within CallTimeout.
	RetryFor = 3 * time.Second
	// markLife is how long a mark is kept: far longer than any try of its list can come (a call is given up after CallTimeout, and a try of it that was given up may still be applied by the leader a little later).
	markLife = time.Hour
	// markSweep: every so many lists, the marks older than markLife are removed.
	markSweep = 256
	// markTable is the table of the marks. It is the client's own, made when it is first needed (it is not a step of the schema, which is itself written with Exec).
	markTable = "exec_marks"
)

var retries atomic.Int64

// Retries is the number of calls sent again since the start.
func Retries() int64 { return retries.Load() }

// NewRqlite makes a client for the base URL.
func NewRqlite(base string) *Rqlite {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return &Rqlite{base: strings.TrimRight(base, "/"), http: &http.Client{Timeout: CallTimeout, Transport: tr}, try: TryTimeout}
}

// refusals are the beginnings of the errors with which SQLite says that the data, not the database, refuse a statement.
var refusals = []string{"CHECK constraint failed", "UNIQUE constraint failed", "NOT NULL constraint failed", "FOREIGN KEY constraint failed"}

// answer is what one call gave: the results, or the index and words of the statement that failed, or a failure of the database.
type answer struct {
	results []json.RawMessage
	failed  int    // the index of the statement that failed, -1 for none
	msg     string // its words
}

// once sends the statements one time.
func (c *Rqlite) once(ctx context.Context, url string, body []byte) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, c.try)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return answer{}, err
	}
	if resp.StatusCode/100 != 2 {
		return answer{}, fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, data)
	}
	var out struct {
		Results []json.RawMessage `json:"results"`
		Error   string            `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return answer{}, err
	}
	// 200 is not success: during a change of leader rqlite answers {"results":[],"error":"..."} with 200.
	if out.Error != "" {
		return answer{}, errors.New(out.Error)
	}
	// In a transaction the results end at the statement that failed, so its index is the place of the error.
	for i, r := range out.Results {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(r, &e) == nil && e.Error != "" {
			return answer{failed: i, msg: e.Error}, nil
		}
	}
	return answer{results: out.Results, failed: -1}, nil
}

// post sends the statements, and sends them again for up to RetryFor while the database fails (not a statement of the list). It is for a query, or for a list that carries a mark.
func (c *Rqlite) post(ctx context.Context, path string, stmts []Stmt) (answer, error) {
	enc := make([]any, len(stmts))
	for i, s := range stmts {
		enc[i] = append([]any{s.SQL}, s.Args...)
	}
	body, err := json.Marshal(enc)
	if err != nil {
		return answer{}, fmt.Errorf("a statement cannot be sent: %w", err)
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	// what rqlite is given for a call that its node sends on to the leader (`timeout`; its own default is 30 s): less than a try, so that rqlite says why first
	url := c.base + path + sep + "timeout=" + (c.try * 4 / 5).String()
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	start, pause, given := time.Now(), 100*time.Millisecond, time.Duration(0) // given: the time of the tries that were given up for TryTimeout
	for {
		t0 := time.Now()
		a, err := c.once(ctx, url, body)
		if err != nil && time.Since(t0) >= c.try {
			given += time.Since(t0)
		}
		if err == nil || ctx.Err() != nil || time.Since(start)-given+pause > RetryFor {
			if err != nil {
				return answer{}, &Unavailable{err.Error()}
			}
			return a, nil
		}
		retries.Add(1)
		select {
		case <-ctx.Done():
			return answer{}, &Unavailable{err.Error()}
		case <-time.After(pause):
		}
		pause = min(2*pause, 500*time.Millisecond)
	}
}

// ensure makes the table of the marks when this client has not seen it yet.
func (c *Rqlite) ensure(ctx context.Context) error {
	if c.ready.Load() {
		return nil
	}
	// Made with no mark (there is no table for one yet); sent again it changes nothing.
	a, err := c.post(ctx, "/db/execute", []Stmt{S(`CREATE TABLE IF NOT EXISTS ` + markTable + ` (id TEXT PRIMARY KEY, at INTEGER NOT NULL, n TEXT NOT NULL)`)})
	if err != nil {
		return err
	}
	if a.failed >= 0 {
		return &Unavailable{"the table of the marks cannot be made: " + a.msg}
	}
	c.ready.Store(true)
	return nil
}

// Exec implements DB. See Rqlite for how a list is applied once at most.
func (c *Rqlite) Exec(ctx context.Context, stmts ...Stmt) ([]int64, error) {
	return c.exec(ctx, true, stmts)
}

// exec is Exec; first is false when the list is sent again after the table of the marks was made again, which is done once.
func (c *Rqlite) exec(ctx context.Context, first bool, stmts []Stmt) ([]int64, error) {
	if len(stmts) == 0 {
		return nil, nil
	}
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	id, list := c.marked(stmts)
	a, err := c.post(ctx, "/db/execute?transaction", list)
	switch {
	case err != nil:
		// No answer, even after RetryFor: the list may have been applied all the same. Its mark says so.
		if n, found, qerr := c.applied(ctx, id, len(stmts)); qerr == nil && found {
			return n, nil
		}
		return nil, err
	case a.failed == 0 && strings.HasPrefix(a.msg, "UNIQUE constraint failed: "+markTable+"."):
		// An earlier try of this very list was applied (rqlite's node sent it twice, or post did after no answer).
		return c.appliedBefore(ctx, id, len(stmts))
	case a.failed == 0 && first && strings.Contains(a.msg, "no such table: "+markTable):
		// Someone removed the table of the marks; nothing of the list ran. Make it again and send the list once more.
		c.ready.Store(false)
		return c.exec(ctx, false, stmts)
	case a.failed > 0:
		return nil, statementFailed(a, stmts)
	case a.failed == 0:
		return nil, &Unavailable{"the mark of the list: " + a.msg}
	}
	return rowsChanged(a, stmts, len(list))
}

// marked is the list that is sent for the statements: the mark of the list first, after each statement the update that writes how many rows it changed, and now and then the sweep of old marks.
func (c *Rqlite) marked(stmts []Stmt) (id string, list []Stmt) {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read does not fail (Go 1.24 and later)
	id = hex.EncodeToString(b[:])
	now := time.Now().Unix()
	list = make([]Stmt, 0, 2*len(stmts)+2)
	list = append(list, S(`INSERT INTO `+markTable+` (id, at, n) VALUES (?, ?, '')`, id, now))
	for _, s := range stmts {
		list = append(list, s, S(`UPDATE `+markTable+` SET n = n || changes() || ',' WHERE id = ?`, id))
	}
	if c.execs.Add(1)%markSweep == 0 {
		list = append(list, S(`DELETE FROM `+markTable+` WHERE at < ?`, now-int64(markLife/time.Second)))
	}
	return id, list
}

// appliedBefore answers for a list that the database refused because its mark is there: what the mark says.
func (c *Rqlite) appliedBefore(ctx context.Context, id string, k int) ([]int64, error) {
	n, found, err := c.applied(ctx, id, k)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &Unavailable{"the list was refused as applied, and its mark is not there"}
	}
	return n, nil
}

// statementFailed is the error for a statement of the list that failed: a refusal of the data when SQLite says so, else a failure of the database.
func statementFailed(a answer, stmts []Stmt) error {
	i := (a.failed - 1) / 2 // the statement of the caller's list (the updates of the mark after each never fail on their own)
	if (a.failed-1)%2 == 0 {
		for _, p := range refusals {
			if strings.HasPrefix(a.msg, p) {
				return &Refused{Index: i, Why: stmts[i].Why, Msg: a.msg}
			}
		}
	}
	return &Unavailable{fmt.Sprintf("statement %d: %s", i, a.msg)}
}

// rowsChanged reads how many rows each statement of the caller changed from the results of a list that ran.
func rowsChanged(a answer, stmts []Stmt, sent int) ([]int64, error) {
	if len(a.results) != sent {
		return nil, &Unavailable{fmt.Sprintf("%d results for %d statements", len(a.results), sent)}
	}
	n := make([]int64, len(stmts))
	for i := range stmts {
		var e struct {
			Rows int64 `json:"rows_affected"`
		}
		_ = json.Unmarshal(a.results[1+2*i], &e)
		n[i] = e.Rows
	}
	return n, nil
}

// applied reads the mark of a list: whether it is there, and the number of rows each of the k statements changed.
func (c *Rqlite) applied(ctx context.Context, id string, k int) ([]int64, bool, error) {
	rows, err := c.Query(ctx, S(`SELECT n FROM `+markTable+` WHERE id = ?`, id))
	if err != nil || len(rows) == 0 {
		return nil, false, err
	}
	parts := strings.Split(strings.TrimSuffix(Str(rows[0][0]), ","), ",")
	if len(parts) != k {
		return nil, false, &Unavailable{fmt.Sprintf("the mark of the list has %d numbers for %d statements", len(parts), k)}
	}
	n := make([]int64, k)
	for i, p := range parts {
		v, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return nil, false, &Unavailable{"the mark of the list: " + err.Error()}
		}
		n[i] = v
	}
	return n, true, nil
}

// Query implements DB. The read is at the level "strong": a round of consensus, so that it sees what any replica has written. A read changes nothing, so it is sent again on any failure of the
// database for up to RetryFor.
func (c *Rqlite) Query(ctx context.Context, s Stmt) (Rows, error) {
	a, err := c.post(ctx, "/db/query?level=strong", []Stmt{s})
	if err != nil {
		return nil, err
	}
	if a.failed >= 0 {
		return nil, &Unavailable{a.msg}
	}
	if len(a.results) != 1 {
		return nil, &Unavailable{"no result"}
	}
	var r struct {
		Values [][]json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(a.results[0], &r); err != nil {
		return nil, &Unavailable{err.Error()}
	}
	rows := make(Rows, len(r.Values))
	for i, row := range r.Values {
		rows[i] = make([]any, len(row))
		for j, cell := range row {
			rows[i][j] = decodeCell(cell)
		}
	}
	return rows, nil
}

// decodeCell keeps a whole number whole: a size or a time above 2^53 must not pass through a float64.
func decodeCell(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		if i, err := n.Int64(); err == nil {
			return i
		}
		if f, err := n.Float64(); err == nil {
			return f
		}
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}
