package server_test

import (
	"regexp"
	"strings"
	"testing"
)

// The pages are served with a policy that allows no inline script or style, set no cookie, change nothing by themselves, and the API takes no credential but its header.
// webRun carries what the steps of TestWebPages share.
type webRun struct {
	t *testing.T
	r *rig
}

func TestWebPages(t *testing.T) {
	x := &webRun{t: t, r: newRig(t)}
	x.headersOfEachFile()
	x.noInlineScript()
	x.noHTMLFromTheServer()
	x.onlyKnownFiles()
	x.forgedRequests()
}

func (x *webRun) headersOfEachFile() {
	t, r := x.t, x.r
	for _, c := range []struct{ path, typ string }{
		{"/ui", "text/html"}, {"/ui/", "text/html"}, {"/ui/app.js", "text/javascript"}, {"/ui/style.css", "text/css"},
	} {
		h, b := r.want(200, "GET", c.path, "", "")
		if !strings.HasPrefix(h.Get("Content-Type"), c.typ) {
			t.Errorf("%s: type %q", c.path, h.Get("Content-Type"))
		}
		csp := h.Get("Content-Security-Policy")
		for _, need := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "form-action 'none'"} {
			if !strings.Contains(csp, need) {
				t.Errorf("%s: the policy %q lacks %q", c.path, csp, need)
			}
		}
		if strings.Contains(csp, "unsafe") {
			t.Errorf("%s: %q", c.path, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers %v", c.path, h)
		}
		if h.Get("Set-Cookie") != "" {
			t.Errorf("%s sets a cookie", c.path)
		}
		if len(b) == 0 {
			t.Errorf("%s is empty", c.path)
		}
	}
}

// the page has no inline script, no inline style, no handler in an attribute: the policy would stop them, and the page must not need them
func (x *webRun) noInlineScript() {
	t, r := x.t, x.r
	_, page := r.want(200, "GET", "/ui/", "", "")
	for _, bad := range []*regexp.Regexp{
		regexp.MustCompile(`(?i)<script(\s[^>]*)?>\s*[^<\s]`), regexp.MustCompile(`(?i)<style`), regexp.MustCompile(`(?i)\sstyle\s*=`), regexp.MustCompile(`(?i)\son[a-z]+\s*=`), regexp.MustCompile(`(?i)javascript:`),
	} {
		if bad.Match(page) {
			t.Errorf("the page has %v", bad)
		}
	}
}

// nothing that the server sends is put into the page as HTML, and no cookie or storage is used for the token
func (x *webRun) noHTMLFromTheServer() {
	t, r := x.t, x.r
	_, js := r.want(200, "GET", "/ui/app.js", "", "")
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "document.cookie", "localStorage", "sessionStorage"} {
		if strings.Contains(string(js), bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
	if !strings.Contains(string(js), `credentials: "omit"`) {
		t.Error("app.js must send no cookie")
	}
}

// only the known files; only GET and HEAD
func (x *webRun) onlyKnownFiles() {
	t, r := x.t, x.r
	r.want(404, "GET", "/ui/secret", "", "")
	r.want(404, "GET", "/ui/../api/v1/whoami", "", "")
	r.want(404, "GET", "/ui/ui/app.js", "", "")
	r.want(405, "POST", "/ui/", "", "")
	r.want(405, "PUT", "/ui/app.js", "", "")
	h, b := r.want(200, "HEAD", "/ui/", "", "")
	if len(b) != 0 || h.Get("Content-Type") == "" {
		t.Errorf("HEAD: %q %v", b, h)
	}
}

// a forged request has no header to carry: a cookie is not a credential, and the pages' own call for a token needs the password
func (x *webRun) forgedRequests() {
	t, r := x.t, x.r
	r.want(401, "GET", "/api/v1/accounts", "", "", "Cookie", "token="+r.admin, "Origin", "https://evil.example")
	r.want(401, "POST", "/api/v1/accounts", "", `{"name":"forged","kind":"user"}`, "Cookie", "token="+r.admin)
	r.want(200, "GET", "/api/v1/accounts", r.admin, "")
	_, b := r.want(200, "GET", "/api/v1/accounts", r.admin, "")
	if strings.Contains(string(b), `"forged"`) {
		t.Fatal("a request with a cookie made an account")
	}
}
