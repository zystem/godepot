package server

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// The web pages (docs/spec.md, O8): a few static files that use only the API of /api/v1/. They hold no data of their own and set no cookie: the token lives in the memory of the page and goes in
// the Authorization header, so a request that another site makes carries nothing to forge.
//
//go:embed ui
var uiFiles embed.FS

const uiPrefix = "/ui"

var uiTypes = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"app.js":     "text/javascript; charset=utf-8",
	"style.css":  "text/css; charset=utf-8",
}

// uiContentSecurityPolicy lets the page load its own script and style and call its own API, and nothing else: no inline script or style, no frame, no form, no other origin.
const uiContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// ui serves the pages: /ui and /ui/ are the index, /ui/app.js and /ui/style.css the rest. Any other address is 404, any other method than GET and HEAD is 405.
func (s *Server) ui(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", uiContentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cache-Control", "no-cache")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "GET or HEAD", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, uiPrefix), "/")
	if name == "" {
		name = "index.html"
	}
	typ, ok := uiTypes[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := fs.ReadFile(uiFiles, "ui/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", typ)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body) // #nosec G705 -- the files are those compiled in, with nosniff and a policy that allows no inline script
	}
}
