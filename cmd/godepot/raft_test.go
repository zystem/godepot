package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/rqtest"
)

// The leader of godepot's rqlite is killed while files are written: every write that was answered 201 is there with its bytes, and every answer is one that the documentation names
// (201, or 503 while the cluster has no leader). godepot reaches the cluster through one address that sends each connection to a ready node in turn, so its calls go through the forwarding
// of a follower to the leader, which tries a call twice by itself (see meta.Rqlite).
func TestRqliteLeaderIsKilled(t *testing.T) {
	standEnv(t) // blobgate of the stand; the rqlite is a cluster of this test's own, so that its leader can be killed
	r := &raftRun{t: t}
	r.startCluster()
	r.makeAccountAndToken()
	r.startServing()
	r.startWriters()
	time.Sleep(2 * time.Second)
	leader := r.killTheLeader()
	r.waitForTheFirstAck()
	r.stopWriters()
	r.report(leader)
	r.everyAcknowledgedFileIsThere()
}

// raftRun is what the steps of TestRqliteLeaderIsKilled share: the cluster, the token, the address, and what the writers saw.
type raftRun struct {
	t       *testing.T
	c       *rqtest.Cluster
	tok     string
	base    string
	mu      sync.Mutex
	acked   map[string][]byte
	answers map[int]int
	wrong   []string
	// afterAck counts the writes acknowledged after the kill; halt stops the writers.
	afterAck atomic.Int64
	killed   atomic.Bool
	halt     atomic.Bool
	wg       sync.WaitGroup
}

func (r *raftRun) startCluster() {
	t := r.t
	c, err := rqtest.Start(rqtest.Options{Nodes: 3})
	if err != nil {
		t.Fatalf("a rqlite cluster for the test (Docker is needed): %v", err)
	}
	r.c = c
	t.Cleanup(c.Close)
	t.Setenv("GODEPOT_RQLITE_URL", c.URL)
	newSealKey(t)
	putSettings(t, rawSettings, nil)
}

func (r *raftRun) makeAccountAndToken() {
	t := r.t
	if code, _, errs := runCmd("new-account", "ci-build", "-robot"); code != 0 {
		t.Fatalf("new-account: %d %s", code, errs)
	}
	code, out, errs := runCmd("new-token", "ci-build", "-life", "1h", "-repositories", "files", "-actions", "read,write")
	r.tok = strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(r.tok, "gd_") {
		t.Fatalf("new-token: %d %s", code, errs)
	}
}

func (r *raftRun) call(method, path string, body []byte) (int, []byte, error) {
	req, _ := http.NewRequest(method, r.base+path, bytes.NewReader(body))
	req.SetBasicAuth("x", r.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func (r *raftRun) startServing() {
	t := r.t
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18180, 18181 // below 32768
	a := newApp(cfg, io.Discard, io.Discard)
	sctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.serve(sctx) }()
	t.Cleanup(func() { stop(); ended(t, done) })
	r.base = "http://127.0.0.1:18180/repository/files/"
	for i := 0; ; i++ {
		if c, _, err := r.call("GET", "", nil); err == nil && c == 200 {
			break
		}
		if i == 100 {
			t.Fatal("godepot did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// startWriters starts the load: writers that put new files until told to stop.
func (r *raftRun) startWriters() {
	r.acked = map[string][]byte{}
	r.answers = map[int]int{}
	for w := range 8 {
		r.wg.Go(func() { r.write(w) })
	}
}

func (r *raftRun) write(w int) {
	for i := 0; !r.halt.Load(); i++ {
		path := fmt.Sprintf("w%d/f%d.bin", w, i)
		body := []byte(fmt.Sprintf("%s %d", path, time.Now().UnixNano()))
		code, b, err := r.call("PUT", path, body)
		r.mu.Lock()
		r.answers[code]++
		switch {
		case err != nil:
			r.wrong = append(r.wrong, fmt.Sprintf("%s: %v", path, err))
		case code == http.StatusCreated:
			r.acked[path] = body
			if r.killed.Load() {
				r.afterAck.Add(1)
			}
		case code == http.StatusServiceUnavailable:
		default:
			r.wrong = append(r.wrong, fmt.Sprintf("%s: %d %.200s", path, code, b))
		}
		r.mu.Unlock()
	}
}

func (r *raftRun) killTheLeader() string {
	leader := r.c.Leader()
	if leader == "" {
		r.t.Fatal("the cluster has no leader")
	}
	if err := r.c.Kill(leader); err != nil {
		r.t.Fatal(err)
	}
	r.killed.Store(true)
	return leader
}

// waitForTheFirstAck: a call that was on its way to the dead leader may wait for the forward timeout of rqlite (12 s) or for meta.CallTimeout (15 s) before it is answered, so the first
// acknowledged write after the kill is waited for up to 20 s, not for a time chosen by guess; the writers then go on for 3 s more.
func (r *raftRun) waitForTheFirstAck() {
	const firstAck = 20 * time.Second
	for waited := time.Duration(0); r.afterAck.Load() == 0 && waited < firstAck; waited += 100 * time.Millisecond {
		time.Sleep(100 * time.Millisecond)
	}
	if r.afterAck.Load() > 0 {
		time.Sleep(3 * time.Second)
	}
}

func (r *raftRun) stopWriters() {
	r.halt.Store(true)
	r.wg.Wait()
}

func (r *raftRun) report(leader string) {
	t := r.t
	t.Logf("answers %v; %d files acknowledged, %d after the leader %s was killed; calls sent again by the client: %d", r.answers, len(r.acked), r.afterAck.Load(), leader, meta.Retries())
	for _, w := range r.wrong {
		t.Errorf("an answer that is not documented: %s", w)
	}
	if r.afterAck.Load() == 0 {
		t.Fatal("no write was acknowledged in 20 s after the leader was killed: the cluster did not get a new leader, or the test saw nothing")
	}
}

// everyAcknowledgedFileIsThere: every acknowledged file is there, with its bytes.
func (r *raftRun) everyAcknowledgedFileIsThere() {
	t := r.t
	lost := 0
	for path, body := range r.acked {
		code, b, err := r.call("GET", path, nil)
		if err != nil || code != 200 || !bytes.Equal(b, body) {
			lost++
			if lost <= 10 {
				t.Errorf("%s was acknowledged and reads %d %q %v", path, code, b, err)
			}
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d acknowledged files are lost", lost, len(r.acked))
	}
}
