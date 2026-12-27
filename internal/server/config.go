package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/settings"
)

// The settings over the API (docs/api.md): one address for each thing, GET reads it, PUT writes it whole (the same write may be made twice), DELETE removes it. Every call needs an admin.

// loaded is what the server holds of the settings of the database.
type loaded struct {
	mu  sync.Mutex
	rev int64
	any bool
}

// Reload reads the settings of the database, if they changed since the last time, and takes them into use. It is called at start, every few seconds, and after a change made here.
func (s *Server) Reload(ctx context.Context) error {
	if s.Config == nil {
		return nil
	}
	s.loaded.mu.Lock()
	defer s.loaded.mu.Unlock()
	rev, err := s.Config.Revision(ctx)
	if err != nil || (s.loaded.any && rev == s.loaded.rev) {
		return err
	}
	set, rev, err := s.Config.Load(ctx)
	if err != nil {
		return err
	}
	if err := set.Check(); err != nil {
		return errors.Join(errors.New("the stored settings are not right; the ones in use stay"), err)
	}
	set = set.With(s.users.Load())
	s.Settings.Store(set)
	s.loaded.rev, s.loaded.any = rev, true
	if s.Applied != nil {
		s.Applied(set)
	}
	return nil
}

// SetUsers takes the users file into use: its rights are in the settings from the next Reload on, which this makes read again.
func (s *Server) SetUsers(u *settings.Users) {
	s.loaded.mu.Lock()
	defer s.loaded.mu.Unlock()
	s.users.Store(u)
	s.loaded.any = false
}

// Users is the users file in use; nil when there is none.
func (s *Server) Users() *settings.Users { return s.users.Load() }

// kinds of the addresses: the word of the address, the kind of the store.
var plural = map[string]string{"repositories": settings.KindRepository, "issuers": settings.KindIssuer, "trusts": settings.KindTrust}

// configure answers the calls of the settings; false when the address is not one of them.
func (s *Server) configure(w http.ResponseWriter, r *http.Request, p *auth.Principal, parts []string) bool {
	list, kind, name, ok := configRoute(parts)
	if !ok {
		return false
	}
	action := configAction(r.Method, kind)
	if action == "" {
		fail(w, http.StatusMethodNotAllowed, "GET, PUT or DELETE")
		return true
	}
	if !s.admin(w, r, p, action) {
		return true
	}
	if r.Method == http.MethodGet {
		s.configRead(w, r, list, kind, name)
		return true
	}
	if s.Config == nil {
		fail(w, http.StatusNotFound, "the settings cannot be changed here")
		return true
	}
	if kind == settings.KindRights && s.users.Load().Has(name) {
		fail(w, http.StatusConflict, "the rights of this one are in the users file: change them there")
		return true
	}
	s.write(w, r, p, kind, name)
	return true
}

// configRoute says what an address of the API is about, when it is about the settings: a list of them (list), or one of a kind (kind and name); ok is false when it is not about the settings.
func configRoute(parts []string) (list, kind, name string, ok bool) {
	switch {
	case len(parts) == 1 && (plural[parts[0]] != "" || parts[0] == "rights" || parts[0] == "settings"):
		return parts[0], "", "", true
	case len(parts) == 2 && plural[parts[0]] != "":
		return "", plural[parts[0]], parts[1], true
	case len(parts) == 1 && (parts[0] == "ldap" || parts[0] == "server"):
		return "", parts[0], "", true // the kinds have these words
	}
	if subject, ok := rightsSubject(parts); ok {
		return "", settings.KindRights, subject, true
	}
	return "", "", "", false
}

// rightsSubject is the subject of an address that is about rights: accounts/<name>/rights or groups/<name>/rights (the name of a group of a directory may have "/" in it).
func rightsSubject(parts []string) (string, bool) {
	if len(parts) < 3 || (parts[0] != "accounts" && parts[0] != "groups") || parts[len(parts)-1] != "rights" {
		return "", false
	}
	of := strings.Join(parts[1:len(parts)-1], "/")
	if parts[0] == "accounts" {
		return settings.Subject(of, ""), len(parts) == 3
	}
	return settings.Subject("", of), true
}

// configAction is the name of the action that a call on the settings is audited as, and so what it needs the right for; "" for a method that the call does not take (a write or a delete of a list).
func configAction(method, kind string) string {
	switch {
	case method == http.MethodGet:
		return "settings.read"
	case method == http.MethodPut && kind != "":
		return "settings.write"
	case method == http.MethodDelete && kind != "":
		return "settings.delete"
	}
	return ""
}

// configRead answers a read of the settings: a list, or one of a kind. What another replica wrote a moment ago is read here too.
func (s *Server) configRead(w http.ResponseWriter, r *http.Request, list, kind, name string) {
	set := s.Settings.Load()
	if err := s.Reload(r.Context()); err == nil {
		set = s.Settings.Load()
	}
	if list != "" {
		listSettings(w, set, list)
	} else if v := one(set, kind, name); v != nil {
		reply(w, http.StatusOK, v)
	} else {
		fail(w, http.StatusNotFound, settings.ErrNotFound.Error())
	}
}

type rights struct {
	Account string       `json:"account,omitempty"`
	Group   string       `json:"group,omitempty"`
	Source  string       `json:"source,omitempty"`
	Rights  []auth.Grant `json:"rights"`
}

func listSettings(w http.ResponseWriter, set *settings.Settings, what string) {
	var items any
	switch what {
	case "settings":
		reply(w, http.StatusOK, set)
		return
	case "repositories":
		items = append([]settings.Repo{}, set.Repositories...)
	case "issuers":
		items = append([]settings.Issuer{}, set.Issuers...)
	case "trusts":
		items = append([]settings.Trust{}, set.Trusts...)
	case "rights":
		out := []*rights{}
		for _, g := range set.Grants { // sorted by subject
			if n := len(out); n == 0 || out[n-1].Account != g.Account || out[n-1].Group != g.Group {
				out = append(out, &rights{Account: g.Account, Group: g.Group, Source: g.Source})
			}
			out[len(out)-1].Rights = append(out[len(out)-1].Rights, g.Grant)
		}
		items = out
	}
	reply(w, http.StatusOK, map[string]any{"items": items})
}

// one is the thing of the kind and name, or nil.
func one(set *settings.Settings, kind, name string) any {
	switch kind {
	case settings.KindRepository:
		if r := set.Repo(name); r != nil {
			return r
		}
	case settings.KindIssuer:
		for i := range set.Issuers {
			if set.Issuers[i].Name == name {
				return &set.Issuers[i]
			}
		}
	case settings.KindTrust:
		for i := range set.Trusts {
			if set.Trusts[i].Name == name {
				return &set.Trusts[i]
			}
		}
	case settings.KindRights:
		if g := set.RightsOf(name); len(g) > 0 {
			return map[string]any{"rights": g}
		}
	case settings.KindLDAP:
		if set.LDAP != nil {
			return set.LDAP
		}
	case settings.KindServer:
		l := set.Limits()
		return &l
	}
	return nil
}

// read reads the body of a PUT as the thing of its kind. A name in the body may be left out; one that is there is the name of the address.
func read(w http.ResponseWriter, r *http.Request, kind, name string) (any, bool) {
	switch kind {
	case settings.KindRepository:
		v := &settings.Repo{}
		return v, readJSON(w, r, v) && sameName(w, &v.Name, name)
	case settings.KindIssuer:
		v := &settings.Issuer{}
		return v, readJSON(w, r, v) && sameName(w, &v.Name, name)
	case settings.KindTrust:
		v := &settings.Trust{}
		return v, readJSON(w, r, v) && sameName(w, &v.Name, name)
	case settings.KindRights:
		return readRights(w, r)
	case settings.KindLDAP:
		v := &settings.LDAP{}
		return v, readJSON(w, r, v)
	}
	v := &settings.Limits{}
	return v, readJSON(w, r, v)
}

// sameName gives a name that was left out the name of the address, and refuses one that is not that name.
func sameName(w http.ResponseWriter, in *string, name string) bool {
	if *in != "" && *in != name {
		fail(w, http.StatusBadRequest, "the name in the body is not the name of the address")
		return false
	}
	*in = name
	return true
}

// readRights reads {"rights": [...]}: at least one right, and nothing that says whose.
func readRights(w http.ResponseWriter, r *http.Request) (any, bool) {
	var v rights
	if !readJSON(w, r, &v) {
		return nil, false
	}
	if len(v.Rights) == 0 || v.Account != "" || v.Group != "" || v.Source != "" {
		fail(w, http.StatusBadRequest, `the body is {"rights": [...]} with at least one; to take every right away, DELETE`)
		return nil, false
	}
	return &v.Rights, true
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, p *auth.Principal, kind, name string) {
	var err error
	var v any
	what := strings.TrimSpace(kind + " " + name)
	action := "settings.write"
	if r.Method == http.MethodDelete {
		action = "settings.delete"
		err = s.Config.Delete(r.Context(), kind, name)
	} else {
		var ok bool
		if v, ok = read(w, r, kind, name); !ok {
			return
		}
		err = s.Config.Set(r.Context(), kind, name, v, p.Account)
	}
	var invalid *settings.Invalid
	switch {
	case errors.Is(err, settings.ErrNotFound):
		fail(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, settings.ErrFixed), errors.Is(err, settings.ErrNotEmpty):
		fail(w, http.StatusConflict, err.Error())
		return
	case errors.As(err, &invalid):
		code := http.StatusBadRequest
		if r.Method == http.MethodDelete {
			code = http.StatusConflict // something else needs what was to be removed
		}
		fail(w, code, err.Error())
		return
	case err != nil:
		fail(w, http.StatusServiceUnavailable, "the settings were not changed: "+unavailable(err))
		return
	}
	s.Audit.Record(r.Context(), s.event(r, p, action, audit.OK, what))
	_ = s.Reload(r.Context()) // the change is written; when it cannot be read back now, this replica reads it within a few seconds like the others
	if r.Method == http.MethodDelete {
		if kind == settings.KindRepository && s.CredentialChanged != nil {
			s.CredentialChanged(name)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if kind == settings.KindRights {
		reply(w, http.StatusOK, map[string]any{"rights": v}) // as GET answers
		return
	}
	reply(w, http.StatusOK, v)
}

func unavailable(err error) string {
	if errors.Is(err, settings.ErrBusy) {
		return err.Error()
	}
	return "the database is not available: try again"
}
