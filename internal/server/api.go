package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/upstream"
)

// The API of accounts, tokens and the audit log. Who may do what:
//   - login, password, oidc/token: no token; the password, or the signed token of a trusted issuer, is the credential.
//   - whoami: any token.
//   - tokens: a token whose scope has "admin" on every repository ("*") makes tokens for its own account and lists and revokes its own; an admin account does so for any account.
//   - accounts, the audit log and the settings (config.go): an admin account whose token has that scope.
//
// A token never has more than its account has (the account's grants and the token's scope must both allow), so making a token with a wide scope gives nothing that the account lacks.
func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, apiPrefix), "/")
	if s.apiOpen(w, r, rest) {
		return
	}
	p := s.principal(w, r, fail)
	if p == nil {
		return
	}
	if p.Anonymous() {
		s.count("unauthenticated")
		unauthorized(w, fail)
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) == 2 && parts[0] == "ldap" && parts[1] == "ca" {
		s.directoryCA(w, r, p)
		return
	}
	if s.configure(w, r, p, parts) {
		return
	}
	s.apiCalled(w, r, p, parts)
}

// apiOpen answers the calls that need no token (the password, or the signature of a trusted issuer, is the credential) and says whether it did.
func (s *Server) apiOpen(w http.ResponseWriter, r *http.Request, rest string) bool {
	switch rest {
	case "login":
		s.login(w, r)
	case "password":
		s.changePassword(w, r)
	case "oidc/token":
		s.exchange(w, r)
	default:
		return false
	}
	return true
}

// apiCall is what the API does for a call that needs a token and is not one of the settings.
type apiCall int

const (
	apiUnknown      apiCall = iota // 404: no such call
	apiWhoami                      // who the token is
	apiAccounts                    // list and create
	apiDisable                     // disable an account
	apiEnable                      // enable it again
	apiSetPassword                 // set or clear the password of an account
	apiCredentials                 // the credentials of the upstreams and of the directory
	apiTokens                      // list and create
	apiRevoke                      // revoke a token
	apiAudit                       // the audit log
	apiForget                      // forget what a proxy remembers as missing
	apiCleanup                     // the cleanup of a repository
	apiBrowse                      // what a token may read
	apiTrashList                   // the trash
	apiTrashRestore                // take something out of the trash
	apiTrashPurge                  // remove something from it for good
)

// apiRule is one of the rules by which apiRoute chooses: the first part of the address, how many parts it has (0: any), what the third part is ("": any) and which methods take it (nil: any).
type apiRule struct {
	first   string
	parts   int
	third   string
	methods []string
	call    apiCall
}

// apiRules are tried in order, and the first that fits is the call.
var apiRules = []apiRule{
	{"whoami", 1, "", []string{http.MethodGet}, apiWhoami},
	{"accounts", 1, "", nil, apiAccounts},
	{"accounts", 3, "disable", []string{http.MethodPost}, apiDisable},
	{"accounts", 3, "enable", []string{http.MethodPost}, apiEnable},
	{"accounts", 3, "password", nil, apiSetPassword},
	{"credentials", 0, "", nil, apiCredentials},
	{"tokens", 1, "", nil, apiTokens},
	{"tokens", 2, "", []string{http.MethodDelete}, apiRevoke},
	{"audit", 1, "", []string{http.MethodGet}, apiAudit},
	{"repositories", 3, "forget", []string{http.MethodPost}, apiForget},
	{"repositories", 3, "cleanup", []string{http.MethodGet, http.MethodPost}, apiCleanup},
	{"browse", 0, "", nil, apiBrowse},
	{"trash", 1, "", []string{http.MethodGet}, apiTrashList},
	{"trash", 3, "restore", []string{http.MethodPost}, apiTrashRestore},
	{"trash", 2, "", []string{http.MethodDelete}, apiTrashPurge},
}

func (a apiRule) fits(parts []string, method string) bool {
	if parts[0] != a.first || (a.parts != 0 && len(parts) != a.parts) || (a.third != "" && parts[2] != a.third) {
		return false
	}
	return a.methods == nil || slices.Contains(a.methods, method)
}

// apiRoute says what the API does for the parts of an address (the path after /api/v1/, split at the slashes) and a method.
func apiRoute(parts []string, method string) apiCall {
	for _, rule := range apiRules {
		if rule.fits(parts, method) {
			return rule.call
		}
	}
	return apiUnknown
}

// apiCalled answers a call that needs a token and is not one of the settings.
func (s *Server) apiCalled(w http.ResponseWriter, r *http.Request, p *auth.Principal, parts []string) {
	call := apiRoute(parts, r.Method)
	if call >= apiForget {
		s.apiCalledOfRepositories(w, r, p, parts, call)
		return
	}
	switch call {
	case apiWhoami:
		reply(w, http.StatusOK, map[string]any{"account": p.Account, "admin": p.Admin, "token": p.Token, "scope": p.Scope})
	case apiAccounts:
		s.accounts(w, r, p)
	case apiDisable:
		s.disable(w, r, p, parts[1], true)
	case apiEnable:
		s.disable(w, r, p, parts[1], false)
	case apiSetPassword:
		s.setPassword(w, r, p, parts[1])
	case apiCredentials:
		s.credentials(w, r, p, strings.Join(parts[1:], "/"))
	case apiTokens:
		s.tokens(w, r, p)
	case apiRevoke:
		s.revoke(w, r, p, parts[1])
	case apiAudit:
		s.auditList(w, r, p)
	default:
		fail(w, http.StatusNotFound, "no such call")
	}
}

// apiCalledOfRepositories answers the calls on the repositories, on what a token may browse and on the trash: the ones from apiForget on.
func (s *Server) apiCalledOfRepositories(w http.ResponseWriter, r *http.Request, p *auth.Principal, parts []string, call apiCall) {
	switch call {
	case apiForget:
		s.forget(w, r, p, parts[1])
	case apiCleanup:
		s.cleanup(w, r, p, parts[1])
	case apiBrowse:
		s.browse(w, r, p, parts[1:])
	case apiTrashList:
		s.trashList(w, r, p)
	case apiTrashRestore:
		s.trashRestore(w, r, p, parts[1])
	case apiTrashPurge:
		s.trashPurge(w, r, p, parts[1])
	}
}

// forget clears what a proxy repository remembers as missing, and ends the pause after errors of its upstream (docs/spec.md, P4): all of it, or the one name given as ?name=.
func (s *Server) forget(w http.ResponseWriter, r *http.Request, p *auth.Principal, repo string) {
	if !s.admin(w, r, p, "forget") {
		return
	}
	set := s.Settings.Load()
	if set == nil || set.Repo(repo) == nil || set.Repo(repo).Kind != "proxy" {
		fail(w, http.StatusNotFound, "no such proxy repository")
		return
	}
	n, err := upstream.Forget(r.Context(), s.Auth.DB, repo, r.URL.Query().Get("name"))
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	s.Audit.Record(r.Context(), s.event(r, p, "forget", audit.OK, repo))
	reply(w, http.StatusOK, map[string]any{"repository": repo, "forgotten": n})
}

// admin checks that the principal is an admin account with a token that has admin on everything; otherwise it answers 403 and audits.
func (s *Server) admin(w http.ResponseWriter, r *http.Request, p *auth.Principal, action string) bool {
	if p.Admin && p.ScopeAllows("*", "", auth.Admin) {
		return true
	}
	s.count("forbidden")
	s.Audit.Record(r.Context(), audit.Event{Actor: p.Account, Token: p.Token, Remote: remote(r), Action: action, Result: audit.Refused, Detail: "forbidden"})
	fail(w, http.StatusForbidden, "this needs an admin account and a token with the action admin on every repository")
	return false
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "the body is not the JSON this call takes: "+err.Error())
		return false
	}
	return true
}

func (s *Server) event(r *http.Request, p *auth.Principal, action, result, detail string) audit.Event {
	return audit.Event{Actor: p.Account, Token: p.Token, Remote: remote(r), Action: action, Result: result, Detail: detail}
}

func (s *Server) accounts(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	switch r.Method {
	case http.MethodGet:
		if !s.admin(w, r, p, "account.list") {
			return
		}
		list, err := s.Auth.Accounts(r.Context())
		if err != nil {
			fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
			return
		}
		reply(w, http.StatusOK, map[string]any{"items": list})
	case http.MethodPost:
		if !s.admin(w, r, p, "account.create") {
			return
		}
		var body struct {
			Name  string `json:"name"`
			Kind  string `json:"kind"`
			Admin bool   `json:"admin"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		if body.Kind == "" {
			body.Kind = "user"
		}
		err := s.Auth.CreateAccount(r.Context(), body.Name, body.Kind, body.Admin)
		switch {
		case errors.Is(err, auth.ErrExists):
			fail(w, http.StatusConflict, err.Error())
		case err != nil && strings.Contains(err.Error(), "not allowed"):
			fail(w, http.StatusBadRequest, err.Error())
		case err != nil:
			fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		default:
			s.Audit.Record(r.Context(), s.event(r, p, "account.create", audit.OK, body.Name+" "+body.Kind))
			reply(w, http.StatusCreated, map[string]any{"name": body.Name, "kind": body.Kind, "admin": body.Admin})
		}
	default:
		fail(w, http.StatusMethodNotAllowed, "GET or POST")
	}
}

func (s *Server) disable(w http.ResponseWriter, r *http.Request, p *auth.Principal, name string, off bool) {
	action := "account.enable"
	if off {
		action = "account.disable"
	}
	if !s.admin(w, r, p, action) {
		return
	}
	if s.fromFile(w, r, name) {
		return
	}
	if err := s.Auth.SetDisabled(r.Context(), name, off); err != nil {
		if errors.Is(err, auth.ErrNoAccount) {
			fail(w, http.StatusNotFound, err.Error())
			return
		}
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	s.Audit.Record(r.Context(), s.event(r, p, action, audit.OK, name))
	w.WriteHeader(http.StatusNoContent)
}

// fromFile refuses a change of an account that the users file made.
func (s *Server) fromFile(w http.ResponseWriter, r *http.Request, name string) bool {
	if a, err := s.Auth.Account(r.Context(), name); err == nil && a.Source == auth.SourceFile {
		fail(w, http.StatusConflict, "this account is in the users file: change it there")
		return true
	}
	return false
}

// mayMakeTokens says whether the token may make, list and revoke tokens of its own account.
func mayMakeTokens(p *auth.Principal) bool { return p.ScopeAllows("*", "", auth.Admin) }

func (s *Server) tokens(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	if !mayMakeTokens(p) {
		s.count("forbidden")
		s.Audit.Record(r.Context(), s.event(r, p, "token.call", audit.Refused, "the token has no admin scope"))
		fail(w, http.StatusForbidden, "making and listing tokens needs a token with the action admin on every repository")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.listTokens(w, r, p)
	case http.MethodPost:
		s.makeToken(w, r, p)
	default:
		fail(w, http.StatusMethodNotAllowed, "GET or POST")
	}
}

// tokenListing says whose tokens a list asks for, and whether that needs an admin: the caller's own by default, the account of "account", every account's when "all" is 1 (and "account" is not another one's).
func tokenListing(own, account, all string) (whose string, needsAdmin bool) {
	switch {
	case account != "" && account != own:
		return account, true
	case all == "1":
		return "", true
	}
	return own, false
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	q := r.URL.Query()
	account, needsAdmin := tokenListing(p.Account, q.Get("account"), q.Get("all"))
	if needsAdmin && !s.admin(w, r, p, "token.list") {
		return
	}
	list, err := s.Auth.Tokens(r.Context(), account)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	reply(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) makeToken(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	var body struct {
		Account     string       `json:"account"`
		Scope       []auth.Grant `json:"scope"`
		LifeSeconds int64        `json:"life_seconds"`
		Note        string       `json:"note"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Account == "" {
		body.Account = p.Account
	}
	if body.Account != p.Account && !s.admin(w, r, p, "token.create") {
		return
	}
	tok, info, err := s.Auth.CreateToken(r.Context(), body.Account, body.Scope, time.Duration(body.LifeSeconds)*time.Second, body.Note)
	switch {
	case errors.Is(err, auth.ErrNoAccount):
		fail(w, http.StatusNotFound, "no such account (or it is disabled)")
	case err != nil && !isUnavailable(err):
		fail(w, http.StatusBadRequest, err.Error())
	case err != nil:
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
	default:
		s.Audit.Record(r.Context(), s.event(r, p, "token.create", audit.OK, info.ID+" for "+info.Account+" until "+time.Unix(info.Expires, 0).UTC().Format(time.RFC3339)))
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusCreated, map[string]any{"token": tok, "info": info, "note": "this is the only time the token is shown"})
	}
}

func isUnavailable(err error) bool {
	var u *meta.Unavailable
	return errors.As(err, &u)
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request, p *auth.Principal, id string) {
	if !mayMakeTokens(p) {
		s.count("forbidden")
		s.Audit.Record(r.Context(), s.event(r, p, "token.revoke", audit.Refused, "the token has no admin scope"))
		fail(w, http.StatusForbidden, "revoking tokens needs a token with the action admin on every repository")
		return
	}
	all, err := s.Auth.Tokens(r.Context(), "")
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	var owner string
	for _, t := range all {
		if t.ID == id {
			owner = t.Account
		}
	}
	if owner == "" {
		fail(w, http.StatusNotFound, "no such token")
		return
	}
	if owner != p.Account && !s.admin(w, r, p, "token.revoke") {
		return
	}
	if err := s.Auth.Revoke(r.Context(), id); err != nil {
		if errors.Is(err, auth.ErrNoToken) {
			fail(w, http.StatusNotFound, "no such token, or it is revoked already")
			return
		}
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	s.Audit.Record(r.Context(), s.event(r, p, "token.revoke", audit.OK, id+" of "+owner))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) auditList(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	if !s.admin(w, r, p, "audit.read") {
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	rows, err := s.Audit.List(r.Context(), before, limit, q.Get("action"), q.Get("actor"))
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	next := int64(0)
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	if len(rows) == limit {
		next = rows[len(rows)-1].ID
	}
	reply(w, http.StatusOK, map[string]any{"items": rows, "next": next})
}
