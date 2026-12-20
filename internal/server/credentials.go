package server

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/seal"
	"github.com/zystem/godepot/internal/upstream"
)

const (
	// ldapSecret is the name under which the password of the directory's service account is kept.
	ldapSecret = "ldap"
	// maxCredential bounds a password or token in bytes.
	maxCredential = 8 << 10
)

// wanted says whether the settings have a place for the credential of a name, and which variable of theirs would be used instead of what is stored.
func (s *Server) wanted(name string) (known bool, instead string) {
	set := s.Settings.Load()
	if set == nil {
		return false, ""
	}
	if name == ldapSecret {
		if set.LDAP == nil {
			return false, ""
		}
		return true, set.LDAP.PasswordEnv
	}
	repo, ok := strings.CutPrefix(name, upstream.SecretName(""))
	if !ok {
		return false, ""
	}
	if r := set.Repo(repo); r != nil && r.Kind == "proxy" && r.Upstream != nil {
		return true, r.Upstream.PasswordEnv + r.Upstream.TokenEnv
	}
	return false, ""
}

// credentials is /api/v1/credentials and /api/v1/credentials/<name>: the passwords that godepot shows to others, "ldap" and "upstream/<repository>". The body of a PUT is the secret itself
// (curl --data-binary @file); the line breaks at its end are taken off. A secret is never told back (docs/secrets.md).
func (s *Server) credentials(w http.ResponseWriter, r *http.Request, p *auth.Principal, name string) {
	if s.Secrets == nil {
		fail(w, http.StatusNotFound, "no such call")
		return
	}
	allow, action := credentialCall(name, r.Method)
	if !strings.Contains(", "+allow+",", ", "+r.Method+",") {
		w.Header().Set("Allow", allow)
		fail(w, http.StatusMethodNotAllowed, "this call takes "+allow)
		return
	}
	if !s.admin(w, r, p, action) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		list, err := s.Secrets.List(r.Context())
		if err != nil {
			credentialsDown(w)
			return
		}
		reply(w, http.StatusOK, map[string]any{"items": list})
	case http.MethodDelete:
		if err := s.Secrets.Delete(r.Context(), name); err != nil {
			credentialsDown(w)
			return
		}
		s.credentialChanged(w, r, p, name, action, clip(name, 200))
	case http.MethodPut:
		s.setCredential(w, r, p, name, action)
	}
}

// credentialCall says which methods a call takes, and the action that is audited for the method: the list (no name) is read, a name is set or deleted.
func credentialCall(name, method string) (allow, action string) {
	switch {
	case name == "":
		return "GET", "credential.list"
	case method == http.MethodDelete:
		return "PUT, DELETE", "credential.delete"
	}
	return "PUT, DELETE", "credential.set"
}

func credentialsDown(w http.ResponseWriter) {
	fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
}

// credentialChanged tells the upstream client that a credential changed, audits it and answers 204.
func (s *Server) credentialChanged(w http.ResponseWriter, r *http.Request, p *auth.Principal, name, action, detail string) {
	if repo, ok := strings.CutPrefix(name, upstream.SecretName("")); ok && s.CredentialChanged != nil {
		s.CredentialChanged(repo)
	}
	s.Audit.Record(r.Context(), s.event(r, p, action, audit.OK, detail))
	w.WriteHeader(http.StatusNoContent)
}

// setCredential keeps the secret that the body of a PUT holds, when the settings have a place for it and do not name a variable that would be used instead.
func (s *Server) setCredential(w http.ResponseWriter, r *http.Request, p *auth.Principal, name, action string) {
	known, instead := s.wanted(name)
	if !known {
		fail(w, http.StatusNotFound, "the settings have no place for this credential: it is ldap (with an ldap section) or upstream/<a proxy repository>")
		return
	}
	if instead != "" {
		fail(w, http.StatusConflict, "the settings name the variable "+instead+" for this credential, and it would be used instead: take password_env or token_env out of the settings")
		return
	}
	value, ok := secretBody(w, r)
	if !ok {
		return
	}
	if err := s.Secrets.Set(r.Context(), name, value, p.Account); err != nil {
		setFailed(w, err)
		return
	}
	s.credentialChanged(w, r, p, name, action, name)
}

// secretBody reads the secret of a body: one line of at most maxCredential bytes, the line breaks at its end taken off.
func secretBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCredential+1))
	if err != nil {
		fail(w, http.StatusBadRequest, "the body cannot be read")
		return "", false
	}
	value := strings.TrimRight(string(body), "\r\n")
	if value == "" || len(body) > maxCredential || strings.ContainsAny(value, "\r\n\x00") {
		fail(w, http.StatusBadRequest, "the body is the password or token itself: one line of at most 8 KiB")
		return "", false
	}
	return value, true
}

// setFailed answers for a secret that could not be kept: an old seal key, hsmgate that cannot be asked, or the database.
func setFailed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, seal.ErrWrongKey):
		fail(w, http.StatusServiceUnavailable, "this replica has an old seal key: restart it")
	case errors.Is(err, seal.ErrUnavailable):
		reply(w, http.StatusServiceUnavailable, problem{Error: err.Error() + ": the password was not changed; try again", Info: map[string]string{"code": "seal_unavailable"}})
	default:
		credentialsDown(w)
	}
}
