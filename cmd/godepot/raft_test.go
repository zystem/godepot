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
	c, err := rqtest.Start(rqtest.Options{Nodes: 3})
	if err != nil {
		t.Fatalf("a rqlite cluster for the test (Docker is needed): %v", err)
	}
	t.Cleanup(c.Close)
	t.Setenv("GODEPOT_RQLITE_URL", c.URL)
	newSealKey(t)
	ctx := context.Background()
	putSettings(t, rawSettings, nil)
	if code, _, errs := runCmd("new-account", "ci-build", "-robot"); code != 0 {
		t.Fatalf("new-account: %d %s", code, errs)
	}
	code, out, errs := runCmd("new-token", "ci-build", "-life", "1h", "-repositories", "files", "-actions", "read,write")
	tok := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(tok, "gd_") {
		t.Fatalf("new-token: %d %s", code, errs)
	}

	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort = 18180, 18181 // below 32768
	a := newApp(cfg, io.Discard, io.Discard)
	sctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- a.serve(sctx) }()
	t.Cleanup(func() { stop(); ended(t, done) })
	base := "http://127.0.0.1:18180/repository/files/"
	call := func(method, path string, body []byte) (int, []byte, error) {
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
		req.SetBasicAuth("x", tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, b, err
	}
	for i := 0; ; i++ {
		if c, _, err := call("GET", "", nil); err == nil && c == 200 {
			break
		}
		if i == 100 {
			t.Fatal("godepot did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// the load: writers that put new files until told to stop
	var (
		mu       sync.Mutex
		acked    = map[string][]byte{}
		answers  = map[int]int{}
		wrong    []string
		afterAck atomic.Int64
		killed   atomic.Bool
		halt     atomic.Bool
		wg       sync.WaitGroup
	)
	for w := range 8 {
		wg.Go(func() {
			for i := 0; !halt.Load(); i++ {
				path := fmt.Sprintf("w%d/f%d.bin", w, i)
				body := []byte(fmt.Sprintf("%s %d", path, time.Now().UnixNano()))
				code, b, err := call("PUT", path, body)
				mu.Lock()
				answers[code]++
				switch {
				case err != nil:
					wrong = append(wrong, fmt.Sprintf("%s: %v", path, err))
				case code == http.StatusCreated:
					acked[path] = body
					if killed.Load() {
						afterAck.Add(1)
					}
				case code == http.StatusServiceUnavailable:
				default:
					wrong = append(wrong, fmt.Sprintf("%s: %d %.200s", path, code, b))
				}
				mu.Unlock()
			}
		})
	}
	time.Sleep(2 * time.Second)
	leader := c.Leader()
	if leader == "" {
		t.Fatal("the cluster has no leader")
	}
	if err := c.Kill(leader); err != nil {
		t.Fatal(err)
	}
	killed.Store(true)
	// A call that was on its way to the dead leader may wait for the forward timeout of rqlite (12 s) or for meta.CallTimeout (15 s) before it is answered, so the first
	// acknowledged write after the kill is waited for up to 20 s, not for a time chosen by guess; the writers then go on for 3 s more.
	const firstAck = 20 * time.Second
	for waited := time.Duration(0); afterAck.Load() == 0 && waited < firstAck; waited += 100 * time.Millisecond {
		time.Sleep(100 * time.Millisecond)
	}
	if afterAck.Load() > 0 {
		time.Sleep(3 * time.Second)
	}
	halt.Store(true)
	wg.Wait()

	t.Logf("answers %v; %d files acknowledged, %d after the leader %s was killed; calls sent again by the client: %d", answers, len(acked), afterAck.Load(), leader, meta.Retries())
	for _, w := range wrong {
		t.Errorf("an answer that is not documented: %s", w)
	}
	if afterAck.Load() == 0 {
		t.Fatal("no write was acknowledged in 20 s after the leader was killed: the cluster did not get a new leader, or the test saw nothing")
	}
	// every acknowledged file is there, with its bytes
	lost := 0
	for path, body := range acked {
		code, b, err := call("GET", path, nil)
		if err != nil || code != 200 || !bytes.Equal(b, body) {
			lost++
			if lost <= 10 {
				t.Errorf("%s was acknowledged and reads %d %q %v", path, code, b, err)
			}
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d acknowledged files are lost", lost, len(acked))
	}
}
