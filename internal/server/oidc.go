package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/oidc"
	"github.com/zystem/godepot/internal/settings"
)

// jobLife is how long the token that a CI job gets lives (docs/spec.md, A3). It is not a setting: a job that runs longer exchanges again.
const jobLife = 15 * time.Minute

// exchange is POST /api/v1/oidc/token: the signed token of a CI job for a token of godepot. It needs no token of godepot: the signature of a trusted issuer is the credential. The body is
// {"token": "<the job's token>", "account": "<the account of a trust, when more than one fits>"}.
func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	body, ok := exchangeBody(w, r)
	if !ok {
		return
	}
	c := &exchangeCall{s: s, w: w, r: r, ip: remote(r)}
	if s.fails.blocked(c.ip, time.Now()) {
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusTooManyRequests, "too many failed logins: try again later")
		return
	}
	set := s.Settings.Load()
	issuer, claims, ok := c.verified(set, body.Token)
	if !ok {
		return
	}
	// From here the claims are the issuer's own words.
	who := fmt.Sprintf("issuer %s, sub %s", issuer.Name, claim(claims["sub"]))
	trust := trustFor(set, issuer.Name, body.Account, claims)
	if trust == nil {
		c.refused(http.StatusForbidden, "forbidden", "no trust fits: "+who, "no trust of this server fits the token: the audit log says what the token is")
		return
	}
	if a, ok := c.robot(trust, who); ok {
		c.issue(a, trust, who)
	}
}

// exchangeIn is the body of the call: the token of the job and, when it wants one trust, the account. It is an alias of a struct with no name, so that a body that does not fit is told as
// "Go struct field .token", which clients have seen; a name would be in the message.
type exchangeIn = struct {
	Token   string `json:"token"`
	Account string `json:"account"`
}

// exchangeBody reads the call: a POST with a body that is the JSON of exchangeIn.
func exchangeBody(w http.ResponseWriter, r *http.Request) (body exchangeIn, ok bool) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "POST")
		return body, false
	}
	return body, readJSON(w, r, &body)
}

// exchangeCall is one call of exchange: where it came from and where the answer goes.
type exchangeCall struct {
	s  *Server
	w  http.ResponseWriter
	r  *http.Request
	ip string
}

// refused counts a refusal, writes it into the audit log and answers it.
func (c *exchangeCall) refused(code int, reason, detail, msg string) {
	c.s.count(reason)
	c.s.Audit.Record(c.r.Context(), audit.Event{Actor: "oidc", Remote: c.ip, Action: "oidc.exchange", Result: audit.Refused, Detail: clip(detail, 500)})
	fail(c.w, code, msg)
}

// notAccepted refuses a token that is not good, and counts it against the address.
func (c *exchangeCall) notAccepted(detail string) {
	c.s.fails.add(c.ip, time.Now())
	c.refused(http.StatusUnauthorized, "unauthenticated", detail, "the token is not accepted")
}

// verified finds the issuer of the settings that the token names and checks the token with its keys. It answers the call itself when it cannot.
func (c *exchangeCall) verified(set *settings.Settings, token string) (*settings.Issuer, map[string]any, bool) {
	iss, err := oidc.Peek(token)
	if err != nil {
		c.notAccepted(err.Error())
		return nil, nil, false
	}
	var issuer *settings.Issuer
	if set != nil {
		issuer = set.IssuerByURL(iss)
	}
	if issuer == nil {
		c.notAccepted(fmt.Sprintf("no issuer of the settings is %q", iss))
		return nil, nil, false
	}
	claims, err := c.s.OIDC.Verify(c.r.Context(), oidc.Issuer{URL: issuer.URL, Audience: issuer.Audience, JWKSURL: issuer.JWKSURL, AllowPrivate: issuer.AllowPrivate}, token)
	if errors.Is(err, oidc.ErrUnavailable) {
		c.w.Header().Set("Retry-After", "5")
		c.refused(http.StatusServiceUnavailable, "upstream", err.Error(), "the keys of the issuer cannot be read: try again")
		return nil, nil, false
	}
	if err != nil {
		c.notAccepted(err.Error())
		return nil, nil, false
	}
	return issuer, claims, true
}

// trustFor is the first trust of the settings that is for this issuer, for the account that was asked for (any, when none was), and whose conditions hold for the claims. nil: none.
func trustFor(set *settings.Settings, issuer, account string, claims map[string]any) *settings.Trust {
	for i := range set.Trusts {
		t := &set.Trusts[i]
		if t.Issuer == issuer && (account == "" || account == t.Account) && fits(t.Claims, claims) {
			return t
		}
	}
	return nil
}

// robot gives the account of the trust, when it may be used by a job: an enabled robot that is not an admin.
func (c *exchangeCall) robot(trust *settings.Trust, who string) (*auth.Account, bool) {
	a, err := c.s.Auth.Account(c.r.Context(), trust.Account)
	switch {
	case errors.Is(err, auth.ErrNoAccount):
		c.refused(http.StatusForbidden, "forbidden", "the account "+trust.Account+" does not exist: "+who, "the account of the trust cannot be used")
	case err != nil:
		fail(c.w, http.StatusServiceUnavailable, "the database is not available: try again")
	case a.Kind != "robot" || a.Admin || a.Disabled:
		c.refused(http.StatusForbidden, "forbidden", "the account "+trust.Account+" is not an enabled robot that is not an admin: "+who, "the account of the trust cannot be used")
	default:
		return a, true
	}
	return nil, false
}

// issue makes the short token of the job, narrowed by the trust, and gives it.
func (c *exchangeCall) issue(a *auth.Account, trust *settings.Trust, who string) {
	tok, info, err := c.s.Auth.CreateToken(c.r.Context(), a.Name, trust.Scope(), jobLife, clip("oidc "+who, 200))
	if err != nil {
		fail(c.w, http.StatusServiceUnavailable, "the database is not available: try again")
		return
	}
	c.s.Audit.Record(c.r.Context(), audit.Event{Actor: a.Name, Token: info.ID, Remote: c.ip, Action: "oidc.exchange", Result: audit.OK, Detail: clip("token "+info.ID+", "+who, 500)})
	c.w.Header().Set("Cache-Control", "no-store")
	reply(c.w, http.StatusCreated, map[string]any{"token": tok, "account": a.Name, "expires_at": info.Expires})
}

// claim is the text of a claim that a condition may be put on: a string, a number or a boolean. "" for a list or an object, which no condition fits.
func claim(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case json.Number:
		return c.String()
	case bool:
		return strconv.FormatBool(c)
	}
	return ""
}

// fits says whether every condition of a trust holds: the claim is there and its text fits the pattern.
func fits(conditions map[string]string, claims map[string]any) bool {
	names := make([]string, 0, len(conditions))
	for n := range conditions {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		v := claim(claims[n])
		if v == "" || !auth.Match(conditions[n], v) {
			return false
		}
	}
	return len(conditions) > 0 // a trust with no condition fits nobody
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
