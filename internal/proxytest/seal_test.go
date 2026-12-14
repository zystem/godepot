package proxytest

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zystem/godepot/internal/seal"
)

// sealedSecrets stands for the passwords that hsmgate seals (docs/hsmgate.md): while down is set the password of a repository cannot be opened.
type sealedSecrets struct {
	down  atomic.Bool
	other atomic.Bool // the error is not "unavailable": the key or its policy is wrong
}

func (s *sealedSecrets) Get(context.Context, string) (string, bool, error) {
	if s.down.Load() {
		if s.other.Load() {
			return "", false, fmt.Errorf("hsmgate cannot open the stored secret: the context does not match")
		}
		return "", false, fmt.Errorf("%w: hsmgate: the token is locked", seal.ErrUnavailable)
	}
	return "the-password", true, nil
}

// A request to a proxy repository whose password cannot be opened because hsmgate cannot be reached is answered 503 with the code seal_unavailable, not 502 (which says the upstream is at fault),
// and the upstream is not asked. When hsmgate answers again the same request is served. A password that cannot be opened for another reason stays 502.
func TestRawProxyAnswers503WhenTheSealedPasswordCannotBeOpened(t *testing.T) {
	f := newFake(t, fileServer(map[string][]byte{"/a.txt": []byte("from the upstream")}))
	r := newRig(t, proxyRaw(f, `, "username": "u"`))
	secrets := &sealedSecrets{}
	r.pool.Secrets = secrets

	secrets.down.Store(true)
	a := r.expect(r.get("/repository/up/a.txt"), http.StatusServiceUnavailable)
	if !strings.Contains(string(a.body), `"code":"seal_unavailable"`) || !strings.Contains(string(a.body), "seal_unavailable:") {
		t.Fatalf("the body: %s", a.body)
	}
	if f.count() != 0 {
		t.Fatalf("the upstream was asked %d times with a password that was not opened", f.count())
	}

	secrets.other.Store(true)
	r.pool.Forgot("up")
	b := r.expect(r.get("/repository/up/a.txt"), http.StatusBadGateway)
	if strings.Contains(string(b.body), "seal_unavailable") {
		t.Fatalf("a refusal of the policy is not unavailable: %s", b.body)
	}

	secrets.down.Store(false)
	r.pool.Forgot("up")
	r.expect(r.get("/repository/up/a.txt"), http.StatusOK)
}

func TestOCIProxyAnswers503WhenTheSealedPasswordCannotBeOpened(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
	r := newRig(t, proxyOCI(f, `, "username": "u"`))
	secrets := &sealedSecrets{}
	r.pool.Secrets = secrets

	secrets.down.Store(true)
	a := r.expect(r.get("/v2/up/library/alpine/manifests/latest", "Accept", "application/vnd.oci.image.manifest.v1+json"), http.StatusServiceUnavailable)
	if !strings.Contains(string(a.body), "seal_unavailable:") {
		t.Fatalf("the body: %s", a.body)
	}
	for _, path := range []string{"/v2/up/library/alpine/blobs/sha256:" + strings.Repeat("0", 64), "/v2/up/library/alpine/tags/list"} {
		r.expect(r.get(path), http.StatusServiceUnavailable)
	}
	if f.count() != 0 {
		t.Fatalf("the upstream was asked %d times with a password that was not opened", f.count())
	}

	secrets.other.Store(true)
	r.pool.Forgot("up")
	b := r.expect(r.get("/v2/up/library/alpine/manifests/latest", "Accept", "application/vnd.oci.image.manifest.v1+json"), http.StatusBadGateway)
	if strings.Contains(string(b.body), "seal_unavailable") {
		t.Fatalf("a refusal of the policy is not unavailable: %s", b.body)
	}
}
