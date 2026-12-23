// Package server is the HTTP door: it finds the repository an address names, checks the token, and hands the request to the format of the repository; and it serves the API of accounts, tokens and the
// audit log. Nothing here writes a secret to a log: a token is read from the header Authorization only, never from an address, and only its id is ever named.
package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/cleanup"
	"github.com/zystem/godepot/internal/format"
	"github.com/zystem/godepot/internal/ldapauth"
	"github.com/zystem/godepot/internal/metrics"
	"github.com/zystem/godepot/internal/oidc"
	"github.com/zystem/godepot/internal/seal"
	"github.com/zystem/godepot/internal/settings"
	"github.com/zystem/godepot/internal/trash"
)

// Server is the door.
type Server struct {
	Settings atomic.Pointer[settings.Settings] // the copy in use of what the database holds (Reload)
	// Config keeps the settings; nil: they are what was stored in Settings and cannot be changed by a call.
	Config *settings.Store
	// Applied is told the settings that were just taken into use.
	Applied func(*settings.Settings)
	loaded  loaded
	users   atomic.Pointer[settings.Users]
	Auth    *auth.Store
	Audit   *audit.Log
	Formats map[string]format.Format
	// Cleanup runs the policies of the repositories and Trash holds what they and people remove (docs/spec.md, C1 to C3); nil: the calls that need them answer 404.
	Cleanup *cleanup.Engine
	Trash   *trash.Trash
	// Secrets keeps the passwords of the directory and of upstreams that were given with the API; nil: the calls that need it answer 404.
	Secrets *seal.Store
	// CredentialChanged is told the repository whose upstream credential was changed here.
	CredentialChanged func(repo string)
	// LoginLife is how long a token that a login makes lives when the login does not say (default 12 hours).
	LoginLife time.Duration
	// OIDC checks the signed tokens of CI jobs and keeps the keys of their issuers; the zero value is ready.
	OIDC oidc.Verifier

	fails ipFails
	dir   directory
	// Refused counts the refusals by reason (unauthenticated, forbidden); nil: not counted.
	Refused *metrics.Counter
}

const (
	repoPrefix = "/repository/"
	apiPrefix  = "/api/v1/"
	v2Prefix   = "/v2/"
)

// Handles says whether the address is one of this door's (the rest is for the caller's own mux).
func Handles(path string) bool {
	return strings.HasPrefix(path, repoPrefix) || strings.HasPrefix(path, apiPrefix) || path == "/v2" || strings.HasPrefix(path, v2Prefix) || path == uiPrefix || strings.HasPrefix(path, uiPrefix+"/")
}

// ServeHTTP answers a request whose address Handles.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, repoPrefix):
		s.repository(w, r)
	case strings.HasPrefix(r.URL.Path, apiPrefix):
		s.api(w, r)
	case r.URL.Path == uiPrefix || strings.HasPrefix(r.URL.Path, uiPrefix+"/"):
		s.ui(w, r)
	case r.URL.Path == "/v2" || strings.HasPrefix(r.URL.Path, v2Prefix):
		s.v2(w, r)
	default:
		http.NotFound(w, r)
	}
}

type problem struct {
	Error string `json:"error"`
	Info  any    `json:"info,omitempty"`
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) { reply(w, code, problem{Error: msg}) }

// refuser writes an answer that refuses a request, in the words of the door's own protocol (JSON with "error", or the "errors" list of the OCI distribution API).
type refuser func(w http.ResponseWriter, code int, msg string)

func remote(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// token reads the token of a request: "Authorization: Bearer <token>", or Basic with the token as the password (any user name; the account is the token's own). ok is false when the header is there
// but is not one of the two.
func token(r *http.Request) (tok string, present, ok bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false, true
	}
	scheme, rest, _ := strings.Cut(h, " ")
	switch strings.ToLower(scheme) {
	case "bearer":
		return strings.TrimSpace(rest), true, true
	case "basic":
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
		if err != nil {
			return "", true, false
		}
		_, pass, found := strings.Cut(string(b), ":")
		if !found {
			return "", true, false
		}
		return pass, true, true
	}
	return "", true, false
}

// basicLogin reads the user name and the password of basic authentication.
func basicLogin(r *http.Request) (user, pass string, ok bool) {
	h := r.Header.Get("Authorization")
	scheme, rest, _ := strings.Cut(h, " ")
	if !strings.EqualFold(scheme, "basic") {
		return "", "", false
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil {
		return "", "", false
	}
	user, pass, found := strings.Cut(string(b), ":")
	return user, pass, found
}

func unauthorized(w http.ResponseWriter, refuse refuser) {
	w.Header().Set("WWW-Authenticate", `Basic realm="godepot", charset="UTF-8"`)
	refuse(w, http.StatusUnauthorized, "a token or a password is needed: send a token as a bearer token or as the password of basic authentication, or the password of an account with its name")
}

// principal finds who the request is from. It answers 401 itself (and audits it) when a token is sent and is not good; the principal is then nil.
func (s *Server) principal(w http.ResponseWriter, r *http.Request, refuse refuser) *auth.Principal {
	tok, present, ok := token(r)
	if !present {
		return &auth.Principal{}
	}
	var (
		p       *auth.Principal
		err     error
		stopped bool
	)
	if user, pass, isBasic := basicLogin(r); isBasic && user != "" && !strings.HasPrefix(pass, "gd_") {
		// The password of an account, sent as the password of basic authentication (what `mvn`, `pip` and `docker login` send).
		p, err = s.password(r, user, pass)
		if s.loginStopped(w, r, refuse, user, err) {
			return nil
		}
		if err == nil {
			return p
		}
	} else if ok {
		if p, stopped, err = s.bearer(w, r, refuse, tok); stopped {
			return nil
		}
	} else {
		err = errors.New("the Authorization header is not understood")
	}
	if err != nil {
		s.credentialsRefused(w, r, refuse, err, ok)
		return nil
	}
	return p
}

// loginStopped answers a password that was not taken because of the state of the login (a lock, a throttle, a directory that is down) and says whether it did. Any other error is left to the caller.
func (s *Server) loginStopped(w http.ResponseWriter, r *http.Request, refuse refuser, user string, err error) bool {
	var locked *auth.LockedError
	switch {
	case errors.As(err, &locked):
		w.Header().Set("Retry-After", strconv.Itoa(int(max(1, time.Until(locked.Until).Seconds()))))
		s.count("locked")
		s.Audit.Record(r.Context(), audit.Event{Actor: user, Remote: remote(r), Action: "login", Result: audit.Refused, Detail: "locked"})
		refuse(w, http.StatusTooManyRequests, "too many failed logins: try again later")
	case errors.Is(err, errThrottled) || errors.Is(err, auth.ErrBusy):
		w.Header().Set("Retry-After", "5")
		refuse(w, http.StatusTooManyRequests, "too many logins: try again later")
	case errors.Is(err, ldapauth.ErrUnavailable):
		directoryDown(w, refuse)
	default:
		return false
	}
	return true
}

// bearer finds the principal of a token, and sees that what is kept of a person of the directory is new enough. When the directory is needed and is down it answers 503 and says so (stopped).
func (s *Server) bearer(w http.ResponseWriter, r *http.Request, refuse refuser, tok string) (p *auth.Principal, stopped bool, err error) {
	p, err = s.Auth.Authenticate(r.Context(), tok)
	if err != nil {
		return p, false, err
	}
	err = s.current(r.Context(), p)
	if errors.Is(err, ldapauth.ErrUnavailable) {
		s.directoryFailed(r, p.Account, err)
		directoryDown(w, refuse)
		return p, true, err
	}
	return p, false, err
}

// credentialsRefused answers what could not be taken as credentials: 503 when the database failed, else 401 with the audit line. ok is whether the header was understood.
func (s *Server) credentialsRefused(w http.ResponseWriter, r *http.Request, refuse refuser, err error, ok bool) {
	if !errors.Is(err, auth.ErrInvalid) && ok {
		refuse(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	s.count("unauthenticated")
	s.Audit.Record(r.Context(), audit.Event{Remote: remote(r), Action: "auth", Result: audit.Refused, Detail: err.Error()})
	unauthorized(w, refuse)
}

func (s *Server) directoryFailed(r *http.Request, user string, err error) {
	s.Audit.Record(r.Context(), audit.Event{Actor: user, Remote: remote(r), Action: "directory", Result: audit.Refused, Detail: clip(err.Error(), 500)})
}

func (s *Server) count(reason string) {
	if s.Refused != nil {
		s.Refused.Add(reason, 1)
	}
}

func (s *Server) repository(w http.ResponseWriter, r *http.Request) {
	name, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, repoPrefix), "/")
	set := s.Settings.Load()
	var repo *settings.Repo
	if set != nil {
		repo = set.Repo(name)
	}
	if repo == nil {
		fail(w, http.StatusNotFound, "no such repository")
		return
	}
	f := s.Formats[repo.Format]
	if f == nil {
		fail(w, http.StatusNotImplemented, "this format has no door yet")
		return
	}
	p := s.principal(w, r, fail)
	if p == nil {
		return
	}
	rem := remote(r)
	f.Serve(w, r, format.Request{
		Repo: repo, Path: path, Principal: p, Remote: rem, Set: set, Address: repo.Name,
		Authorize: func(w http.ResponseWriter, action, path string) bool {
			return s.authorize(w, r.Context(), set, p, rem, repo.Name, path, action, fail)
		},
		Allowed: func(action, path string) bool { return set.Allows(p, repo.Name, path, action) },
		Login: func(ctx context.Context, account, password, note string) (string, error) {
			return s.loginToken(r, account, password, note)
		},
	})
}

// authorize checks one action and, when it is refused, answers (401 for a request with no token, 403 for one with a token) and audits it.
func (s *Server) authorize(w http.ResponseWriter, ctx context.Context, set *settings.Settings, p *auth.Principal, rem, repo, path, action string, refuse refuser) bool {
	if set.Allows(p, repo, path, action) {
		return true
	}
	actor, tok := "anonymous", ""
	if !p.Anonymous() {
		actor, tok = p.Account, p.Token
	}
	reason := "forbidden"
	if p.Anonymous() {
		reason = "unauthenticated"
	}
	s.count(reason)
	s.Audit.Record(ctx, audit.Event{Actor: actor, Token: tok, Remote: rem, Action: action, Repo: repo, Path: path, Result: audit.Refused, Detail: reason})
	if p.Anonymous() {
		unauthorized(w, refuse)
	} else {
		refuse(w, http.StatusForbidden, "this token may not "+action+" here")
	}
	return false
}
