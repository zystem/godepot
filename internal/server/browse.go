package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/settings"
)

// The calls that the web pages use to look at what the repositories hold (docs/spec.md, O8). They change nothing, and each answers with what the token may read, not with what exists:
//   - GET /api/v1/browse lists the repositories the token may read at their root.
//   - GET /api/v1/browse/<repository>?prefix=&after=&limit= lists the files of a repository of a format that keeps files (raw, go, pypi, npm, maven) in the order of their paths.
//
// Any token may ask; a request with no token is refused like every call of /api/v1/ (the repositories that allow anonymous reads are read with the client's own address, not through these pages).

const (
	browseDefault = 100
	browseMax     = 1000
)

type browseRepo struct {
	Name    string   `json:"name"`
	Format  string   `json:"format"`
	Kind    string   `json:"kind"`
	Members []string `json:"members,omitempty"`
}

type browseFile struct {
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Digest      string `json:"digest"`
	ContentType string `json:"content_type,omitempty"`
	Component   string `json:"component"`
	Version     string `json:"version,omitempty"`
	CreatedBy   string `json:"created_by"`
	CreatedAt   int64  `json:"created_at"`
}

// browse answers /api/v1/browse and /api/v1/browse/<repository>; rest is the part after "browse".
func (s *Server) browse(w http.ResponseWriter, r *http.Request, p *auth.Principal, rest []string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		fail(w, http.StatusMethodNotAllowed, "these calls only read")
		return
	}
	set := s.Settings.Load()
	if set == nil {
		fail(w, http.StatusServiceUnavailable, "the settings are not loaded yet: try again")
		return
	}
	switch len(rest) {
	case 0:
		out := []browseRepo{}
		for _, rp := range set.Repositories {
			if set.Allows(p, rp.Name, "", auth.Read) {
				out = append(out, browseRepo{Name: rp.Name, Format: rp.Format, Kind: rp.Kind, Members: rp.Members})
			}
		}
		reply(w, http.StatusOK, map[string]any{"repositories": out})
	case 1:
		s.browseFiles(w, r, p, rest[0])
	default:
		fail(w, http.StatusNotFound, "no such call")
	}
}

// keepsFiles says whether the files of the format are in the tables of components and assets. oci keeps names, tags and manifests in tables of its own and is not listed here yet.
func keepsFiles(format string) bool {
	switch format {
	case "raw", "go", "pypi", "npm", "maven":
		return true
	}
	return false
}

func (s *Server) browseFiles(w http.ResponseWriter, r *http.Request, p *auth.Principal, repo string) {
	set := s.Settings.Load()
	rp := set.Repo(repo)
	// the same answer for a repository that is not there and one that the token may not see, so that a name is not found out by asking
	if rp == nil || (!set.Allows(p, repo, "", auth.Read) && !s.mayReadSomewhere(p, repo)) {
		fail(w, http.StatusNotFound, "no such repository")
		return
	}
	switch {
	case rp.Kind == "group":
		fail(w, http.StatusBadRequest, "a group holds no files of its own: look at one of its members ("+strings.Join(rp.Members, ", ")+")")
		return
	case !keepsFiles(rp.Format):
		fail(w, http.StatusNotImplemented, "listing the repositories of the format "+rp.Format+" is not built yet")
		return
	}
	q := r.URL.Query()
	limit := browseDefault
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > browseMax {
			fail(w, http.StatusBadRequest, "limit is a number from 1 to "+strconv.Itoa(browseMax))
			return
		}
		limit = n
	}
	prefix, after := q.Get("prefix"), q.Get("after")
	// paths from prefix up to the last string that begins with it; ordered by path, the key of the table
	rows, err := s.Auth.DB.Query(r.Context(), meta.S(
		`SELECT a.path, a.size, a.digest, a.content_type, a.created_at, c.name, c.version, c.created_by
		   FROM assets a JOIN components c ON c.id = a.component_id
		  WHERE a.repo = ? AND a.path >= ? AND a.path < ? AND a.path > ?
		  ORDER BY a.path LIMIT ?`,
		repo, prefix, prefix+"\U0010FFFF", after, limit))
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	files, last := []browseFile{}, ""
	for _, row := range rows {
		f := browseFile{Path: meta.Str(row[0]), Size: meta.Int(row[1]), Digest: meta.Str(row[2]), ContentType: meta.Str(row[3]), CreatedAt: meta.Int(row[4]), Component: meta.Str(row[5]), Version: meta.Str(row[6]), CreatedBy: meta.Str(row[7])}
		last = f.Path
		if set.Allows(p, repo, f.Path, auth.Read) { // a token limited to some paths sees those
			files = append(files, f)
		}
	}
	out := map[string]any{"repository": repo, "format": rp.Format, "kind": rp.Kind, "files": files}
	if len(rows) == limit {
		out["next"] = last // pass it as ?after= for the next page: it counts the files that were looked at, not only those shown
	}
	reply(w, http.StatusOK, out)
}

// mayReadSomewhere says whether the token has a right to read in the repository at some path (a grant for `releases/**`), which is enough to look at the files it may read.
func (s *Server) mayReadSomewhere(p *auth.Principal, repo string) bool {
	set := s.Settings.Load()
	if p.Anonymous() || !scopeReads(p, repo) {
		return false
	}
	return p.Admin || grantReads(set, p, repo)
}

// scopeReads says whether the scope of the token has a right to read (or to administer) a repository of this name.
func scopeReads(p *auth.Principal, repo string) bool {
	for _, g := range p.Scope {
		for _, a := range g.Actions {
			if (a == auth.Read || a == auth.Admin) && anyRepo(g.Repositories, repo) {
				return true
			}
		}
	}
	return false
}

// grantReads says whether a right of the account, or of one of its groups, reads (or administers) a repository of this name.
func grantReads(set *settings.Settings, p *auth.Principal, repo string) bool {
	for _, g := range set.Grants {
		if ((g.Account != "" && g.Account == p.Account) || (g.Group != "" && p.InGroup(g.Group))) && anyRepo(g.Repositories, repo) {
			for _, a := range g.Actions {
				if a == auth.Read || a == auth.Admin {
					return true
				}
			}
		}
	}
	return false
}

func anyRepo(patterns []string, repo string) bool {
	for _, pat := range patterns {
		if auth.Match(pat, repo) {
			return true
		}
	}
	return false
}
