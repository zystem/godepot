package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zystem/godepot/internal/testutil"
)

const ociSettings = `{"repositories": [{"name": "reg", "format": "oci", "kind": "hosted", "immutable_tags": ["v*"]}], "grants": []}`

// The whole program with a real rqlite and a real blobgate, spoken to as an OCI client does: a check of the door with a token, a layer of more than one block of blobgate sent in parts, a config and
// a manifest, and the pull back by tag and by digest, in the words of the specification.
func TestOCIThroughTheProgram(t *testing.T) {
	standEnv(t)
	o := &ociRun{t: t, ctx: context.Background(), base: "http://127.0.0.1:18172"}
	if err := testutil.Reset(o.ctx, mustDB(t)); err != nil {
		t.Fatal(err)
	}
	putSettings(t, ociSettings, nil)
	o.makeToken()
	o.startServing()
	o.checkTheDoor()
	o.pushAnImage()
	o.pullItBack()
	o.metrics()
	o.stopServing()
}

// ociRun is what the steps of TestOCIThroughTheProgram share: the token, the running program and the image that is pushed.
type ociRun struct {
	t      *testing.T
	ctx    context.Context
	base   string
	tok    string
	a      *app
	stop   context.CancelFunc
	done   chan error
	layer  []byte
	config []byte
	ld, cd string // the digests of the layer and of the config
	m      []byte // the manifest
}

func ociSum(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }

func (o *ociRun) makeToken() {
	if code, out, errs := runCmd("new-account", "root", "-admin"); code != 0 {
		o.t.Fatalf("new-account: %d %q %q", code, out, errs)
	}
	code, out, errs := runCmd("new-token", "root", "-life", "2h", "-repositories", "*", "-actions", "read,write,delete")
	o.tok = strings.TrimSpace(out)
	if code != 0 {
		o.t.Fatalf("new-token: %d %q", code, errs)
	}
}

func (o *ociRun) startServing() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		o.t.Fatal(err)
	}
	cfg.Port, cfg.MetricsPort, cfg.CollectEvery = 18172, 18173, time.Second
	o.a = newApp(cfg, os.Stdout, &bytes.Buffer{})
	sctx, stop := context.WithCancel(o.ctx)
	o.stop = stop
	o.done = make(chan error, 1)
	go func() { o.done <- o.a.serve(sctx) }()
}

// call asks the program, and tries again while it is not yet there.
func (o *ociRun) call(method, path, token string, body io.Reader, hdr ...string) (int, http.Header, []byte) {
	t := o.t
	t.Helper()
	var resp *http.Response
	var err error
	for i := 0; i < 50; i++ {
		req, _ := http.NewRequest(method, o.base+path, body)
		if token != "" {
			req.SetBasicAuth("x", token)
		}
		for j := 0; j+1 < len(hdr); j += 2 {
			req.Header.Set(hdr[j], hdr[j+1])
		}
		if resp, err = http.DefaultClient.Do(req); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // read side: a failed close loses nothing
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

// checkTheDoor: the check of /v2/ without a token asks for one, and with a token it is answered.
func (o *ociRun) checkTheDoor() {
	if c, h, _ := o.call("GET", "/v2/", "", nil); c != 401 || h.Get("Www-Authenticate") == "" {
		o.t.Fatalf("the check without a token: %d %v", c, h)
	}
	if c, _, b := o.call("GET", "/v2/", o.tok, nil); c != 200 {
		o.t.Fatalf("the check with a token: %d %s", c, b)
	}
}

// push sends a blob in parts and says its digest.
func (o *ociRun) push(data []byte, parts int) string {
	t := o.t
	t.Helper()
	c, h, b := o.call("POST", "/v2/reg/app/blobs/uploads/", o.tok, nil)
	if c != 202 {
		t.Fatalf("start: %d %s", c, b)
	}
	loc := h.Get("Location")
	step := (len(data) + parts - 1) / parts
	for off := 0; off < len(data); off += step {
		end := min(off+step, len(data))
		if c, _, b := o.call("PATCH", loc, o.tok, bytes.NewReader(data[off:end])); c != 202 {
			t.Fatalf("patch: %d %s", c, b)
		}
	}
	if c, _, b := o.call("PUT", loc+"?digest="+ociSum(data), o.tok, nil); c != 201 {
		t.Fatalf("put: %d %s", c, b)
	}
	return ociSum(data)
}

// pushAnImage sends a layer of more than one block of blobgate in parts, a config and the manifest.
func (o *ociRun) pushAnImage() {
	o.layer = make([]byte, 20<<20+321) // more than two blocks of blobgate
	_, _ = rand.Read(o.layer)
	o.config = []byte(`{"architecture":"amd64","os":"linux"}`)
	o.ld, o.cd = o.push(o.layer, 3), o.push(o.config, 1)
	o.m, _ = json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": o.cd, "size": len(o.config)},
		"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar", "digest": o.ld, "size": len(o.layer)}}})
	if c, _, b := o.call("PUT", "/v2/reg/app/manifests/v1", o.tok, bytes.NewReader(o.m), "Content-Type", "application/vnd.oci.image.manifest.v1+json"); c != 201 {
		o.t.Fatalf("manifest: %d %s", c, b)
	}
}

// pullItBack reads the layer, a range of it and the manifest, refuses to move an immutable tag, lists the tags and refuses a call with no token.
func (o *ociRun) pullItBack() {
	t, m := o.t, o.m
	if c, _, b := o.call("GET", "/v2/reg/app/blobs/"+o.ld, o.tok, nil); c != 200 || !bytes.Equal(b, o.layer) {
		t.Fatalf("layer: %d, %d bytes of %d", c, len(b), len(o.layer))
	}
	if c, _, b := o.call("GET", "/v2/reg/app/blobs/"+o.ld, o.tok, nil, "Range", "bytes=10000000-10000099"); c != 206 || !bytes.Equal(b, o.layer[10000000:10000100]) {
		t.Fatalf("range: %d", c)
	}
	if c, h, b := o.call("GET", "/v2/reg/app/manifests/v1", o.tok, nil); c != 200 || !bytes.Equal(b, m) || h.Get("Docker-Content-Digest") != ociSum(m) {
		t.Fatalf("manifest read: %d %v", c, h)
	}
	if c, _, _ := o.call("PUT", "/v2/reg/app/manifests/v1", o.tok, bytes.NewReader(bytes.Replace(m, []byte(`"mediaType"`), []byte(`"mediaType" `), 1)), "Content-Type", "application/vnd.oci.image.manifest.v1+json"); c != 409 {
		t.Fatalf("an immutable tag moved: %d", c)
	}
	if c, _, b := o.call("GET", "/v2/reg/app/tags/list", o.tok, nil); c != 200 || !strings.Contains(string(b), `"v1"`) {
		t.Fatalf("tags: %d %s", c, b)
	}
	if c, _, _ := o.call("GET", "/v2/reg/app/manifests/v1", "", nil); c != 401 {
		t.Fatalf("no token: %d", c)
	}
}

func (o *ociRun) metrics() {
	mt := &bytes.Buffer{}
	o.a.reg.Render(mt)
	for _, want := range []string{`godepot_writes_total{repo="reg"}`, `godepot_downloads_active 0`, `godepot_refused_total{reason="conflict"} 1`} {
		if !strings.Contains(mt.String(), want) {
			o.t.Errorf("the metrics lack %s:\n%s", want, mt)
		}
	}
}

func (o *ociRun) stopServing() {
	o.stop()
	select {
	case err := <-o.done:
		if err != nil {
			o.t.Fatalf("serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		o.t.Fatal("serve did not end")
	}
}
