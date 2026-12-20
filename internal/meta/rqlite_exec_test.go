package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// xserver is a rqlite that answers a list as the test says, and writes down what it was sent.
type xserver struct {
	mu      sync.Mutex
	execute []string // the answers to the lists, in turn; the last one is kept
	query   string   // the answer to the read of a mark
	paths   []string
	bodies  []string
}

func (x *xserver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.paths = append(x.paths, r.URL.Path)
	x.bodies = append(x.bodies, string(b))
	if r.URL.Path == "/db/query" {
		_, _ = io.WriteString(w, x.query)
		return
	}
	if strings.Contains(string(b), "CREATE TABLE") {
		_, _ = io.WriteString(w, `{"results":[{}]}`)
		return
	}
	a := x.execute[0]
	if len(x.execute) > 1 {
		x.execute = x.execute[1:]
	}
	_, _ = io.WriteString(w, a)
}

// xfine is the answer to a list of n statements that all ran, the i-th of them changing i rows.
func xfine(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`{"rows_affected":%d}`, i)
	}
	return `{"results":[` + strings.Join(parts, ",") + `]}`
}

// xfailed is the answer to a list whose statement i failed with msg.
func xfailed(i int, msg string) string {
	parts := make([]string, i+1)
	for j := range parts {
		parts[j] = `{"rows_affected":1}`
	}
	parts[i] = `{"error":"` + msg + `"}`
	return `{"results":[` + strings.Join(parts, ",") + `]}`
}

func xmark(n string) string {
	return `{"results":[{"columns":["n"],"types":["text"],"values":[["` + n + `"]]}]}`
}

const xnone = `{"results":[{"columns":["n"],"types":["text"],"values":[]}]}`

func xlist() []Stmt {
	a, b := S(`UPDATE t SET a = 1`), S(`UPDATE t SET b = 2`)
	a.Why, b.Why = "first", "second"
	return []Stmt{a, b}
}

type xcase struct {
	name    string
	execute []string
	query   string
	rows    []int64 // the rows of a list that ran, or that was applied before
	refused *Refused
	unavail string // the words of an Unavailable
	lists   int    // how many lists were sent
	reads   int    // how many reads of a mark
	creates int    // how many times the table of the marks was made (0: the test does not say)
}

// checkError says whether the outcome of Exec is the one of the case.
func (c xcase) checkError(t *testing.T, rows []int64, err error) {
	t.Helper()
	var ref *Refused
	var un *Unavailable
	switch {
	case c.refused != nil:
		if !errors.As(err, &ref) || *ref != *c.refused {
			t.Fatalf("%v", err)
		}
	case c.unavail != "":
		if !errors.As(err, &un) || !strings.Contains(un.Msg, c.unavail) {
			t.Fatalf("%v", err)
		}
	case err != nil || !reflect.DeepEqual(rows, c.rows):
		t.Fatalf("%v %v", rows, err)
	}
}

// checkCalls says whether the database was asked as often as the case says.
func (c xcase) checkCalls(t *testing.T, x *xserver) {
	t.Helper()
	lists, reads, creates := 0, 0, 0
	for i, p := range x.paths {
		switch {
		case p == "/db/query":
			reads++
		case strings.Contains(x.bodies[i], "CREATE TABLE"):
			creates++
		default:
			lists++
		}
	}
	if lists != c.lists || reads != c.reads || (c.creates != 0 && creates != c.creates) {
		t.Fatalf("%d lists, %d reads, %d tables made", lists, reads, creates)
	}
}

func TestExecAnswers(t *testing.T) {
	const marks = "exec_marks"
	cases := []xcase{
		{"a list that ran gives the rows of each statement", []string{xfine(5)}, "", []int64{1, 3}, nil, "", 1, 0, 0},
		{"a statement that the data refuses is a refusal, with the word of its guard", []string{xfailed(1, "CHECK constraint failed: x")}, "", nil, &Refused{Index: 0, Why: "first", Msg: "CHECK constraint failed: x"}, "", 1, 0, 0},
		{"the second statement", []string{xfailed(3, "UNIQUE constraint failed: t.a")}, "", nil, &Refused{Index: 1, Why: "second", Msg: "UNIQUE constraint failed: t.a"}, "", 1, 0, 0},
		{"a refusal by the update of the mark (an even place) is a failure of the database", []string{xfailed(2, "CHECK constraint failed: x")}, "", nil, nil, "statement 0: CHECK constraint failed: x", 1, 0, 0},
		{"another failure of a statement is a failure of the database", []string{xfailed(1, "disk I/O error")}, "", nil, nil, "statement 0: disk I/O error", 1, 0, 0},
		{"the failure of the mark itself", []string{xfailed(0, "database is locked")}, "", nil, nil, "the mark of the list: database is locked", 1, 0, 0},
		{"a list that was applied before gives the rows of its mark", []string{xfailed(0, "UNIQUE constraint failed: "+marks+".id")}, xmark("3,4,"), []int64{3, 4}, nil, "", 1, 1, 0},
		{"a list refused as applied whose mark is not there", []string{xfailed(0, "UNIQUE constraint failed: "+marks+".id")}, xnone, nil, nil, "the list was refused as applied, and its mark is not there", 1, 1, 0},
		{"a mark that cannot be read", []string{xfailed(0, "UNIQUE constraint failed: "+marks+".id")}, `{"results":[{"error":"boom"}]}`, nil, nil, "boom", 1, 1, 0},
		{"a mark with the wrong number of numbers", []string{xfailed(0, "UNIQUE constraint failed: "+marks+".id")}, xmark("3,"), nil, nil, "the mark of the list has 1 numbers for 2 statements", 1, 1, 0},
		{"the table of the marks was removed: it is made again and the list sent once more", []string{xfailed(0, "no such table: "+marks), xfine(5)}, "", []int64{1, 3}, nil, "", 2, 0, 2},
		{"the table is removed again: no third try", []string{xfailed(0, "no such table: "+marks)}, "", nil, nil, "the mark of the list: no such table: " + marks, 2, 0, 0},
		{"another table that is missing is a failure of the mark", []string{xfailed(0, "no such table: other")}, "", nil, nil, "the mark of the list: no such table: other", 1, 0, 0},
		{"a unique key of another table is no mark", []string{xfailed(0, "UNIQUE constraint failed: t.a")}, "", nil, nil, "the mark of the list: UNIQUE constraint failed: t.a", 1, 0, 0},
		{"a missing table of the marks in a statement of the caller is that statement's failure", []string{xfailed(1, "no such table: "+marks)}, "", nil, nil, "statement 0: no such table: " + marks, 1, 0, 0},
		{"too few results", []string{xfine(4)}, "", nil, nil, "4 results for 5 statements", 1, 0, 0},
		{"too many results", []string{xfine(6)}, "", nil, nil, "6 results for 5 statements", 1, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := &xserver{execute: c.execute, query: c.query}
			srv := httptest.NewServer(x)
			defer srv.Close()
			cl := NewRqlite(srv.URL)
			rows, err := cl.Exec(context.Background(), xlist()...)
			c.checkError(t, rows, err)
			c.checkCalls(t, x)
		})
	}
}

func TestMarkedList(t *testing.T) {
	cl := NewRqlite("http://x")
	stmts := xlist()
	id, list := cl.marked(stmts)
	if len(id) != 32 || len(list) != 5 {
		t.Fatalf("%q %d", id, len(list))
	}
	if !strings.HasPrefix(list[0].SQL, "INSERT INTO "+markTable) || list[0].Args[0] != id {
		t.Fatalf("%v", list[0])
	}
	for i, s := range stmts {
		if list[1+2*i].SQL != s.SQL || list[1+2*i].Why != s.Why {
			t.Fatalf("%d: %v", i, list[1+2*i])
		}
		if u := list[2+2*i]; !strings.HasPrefix(u.SQL, "UPDATE "+markTable) || u.Args[0] != id {
			t.Fatalf("%d: %v", i, u)
		}
	}
	if id2, _ := cl.marked(stmts); id2 == id {
		t.Fatal("two lists have one mark")
	}
}

// Every markSweep-th list carries the sweep of the marks that are older than markLife.
func TestMarkedListSweeps(t *testing.T) {
	stmts := xlist()
	sweeps := 0
	cl := NewRqlite("http://x")
	for i := 0; i < 2*markSweep; i++ {
		if _, l := cl.marked(stmts[:1]); len(l) == 4 {
			sweeps++
			if !strings.HasPrefix(l[3].SQL, "DELETE FROM "+markTable) {
				t.Fatalf("%v", l[3])
			}
		}
	}
	_, l := cl.marked(stmts[:1])
	for len(l) != 4 {
		_, l = cl.marked(stmts[:1])
	}
	if at := l[3].Args[0].(int64); at > time.Now().Unix()-int64(markLife/time.Second)+5 || at < time.Now().Unix()-int64(markLife/time.Second)-5 {
		t.Fatalf("the sweep removes marks older than %d", at)
	}
	if sweeps != 2 {
		t.Fatalf("%d sweeps in %d lists", sweeps, 2*markSweep)
	}
}

func TestRowsChangedReadsTheResultsOfTheCallersStatements(t *testing.T) {
	a := answer{results: []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"rows_affected":7}`), json.RawMessage(`{}`), json.RawMessage(`{"rows_affected":9}`), json.RawMessage(`{}`)}, failed: -1}
	n, err := rowsChanged(a, xlist(), 5)
	if err != nil || !reflect.DeepEqual(n, []int64{7, 9}) {
		t.Fatalf("%v %v", n, err)
	}
	if _, err := rowsChanged(a, xlist(), 6); err == nil || !strings.Contains(err.Error(), "5 results for 6 statements") {
		t.Fatalf("%v", err)
	}
}

func TestExecOfNothingAsksNothing(t *testing.T) {
	x := &xserver{execute: []string{xfine(3)}}
	srv := httptest.NewServer(x)
	defer srv.Close()
	cl := NewRqlite(srv.URL)
	if n, err := cl.Exec(context.Background()); n != nil || err != nil || len(x.paths) != 0 {
		t.Fatalf("%v %v %v", n, err, x.paths)
	}
	if n, err := cl.Exec(context.Background(), S(`UPDATE t SET a = 1`)); err != nil || !reflect.DeepEqual(n, []int64{1}) {
		t.Fatalf("%v %v", n, err)
	}
}

// A database that gives no answer to a list (the call is sent again for RetryFor): its mark says whether it was applied.
func TestExecThatGetsNoAnswerAsksTheMark(t *testing.T) {
	for _, c := range []struct {
		name, query string
		rows        []int64
	}{
		{"applied", xmark("5,6,"), []int64{5, 6}},
		{"not applied", xnone, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			down := false
			x := &xserver{query: c.query}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.URL.Path == "/db/execute" && !strings.Contains(string(b), "CREATE TABLE") {
					down = true
					http.Error(w, "gone", 500)
					return
				}
				r.Body = io.NopCloser(strings.NewReader(string(b)))
				x.execute = []string{`{"results":[{}]}`}
				x.ServeHTTP(w, r)
			}))
			defer srv.Close()
			n, err := NewRqlite(srv.URL).Exec(context.Background(), xlist()...)
			var un *Unavailable
			switch {
			case !down:
				t.Fatal("the list was never sent")
			case c.rows != nil && (err != nil || !reflect.DeepEqual(n, c.rows)):
				t.Fatalf("%v %v", n, err)
			case c.rows == nil && (n != nil || !errors.As(err, &un)):
				t.Fatalf("%v %v", n, err)
			}
		})
	}
}
