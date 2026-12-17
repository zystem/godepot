package upstream

import (
	"strings"
	"testing"
	"time"
)

func TestReadToken(t *testing.T) {
	for _, c := range []struct {
		name, body string
		token      string
		life       time.Duration
		ok         bool
	}{
		{"token", `{"token":"t","expires_in":30}`, "t", 30 * time.Second, true},
		{"access_token", `{"access_token":"a","expires_in":30}`, "a", 30 * time.Second, true},
		{"token before access_token", `{"token":"t","access_token":"a"}`, "t", time.Minute, true},
		{"no life: a minute", `{"token":"t"}`, "t", time.Minute, true},
		{"negative life: a minute", `{"token":"t","expires_in":-5}`, "t", time.Minute, true},
		{"four minutes", `{"token":"t","expires_in":240}`, "t", 4 * time.Minute, true},
		{"270 seconds", `{"token":"t","expires_in":270}`, "t", 270 * time.Second, true},
		{"five minutes", `{"token":"t","expires_in":300}`, "t", 5 * time.Minute, true},
		{"over five: five", `{"token":"t","expires_in":301}`, "t", 5 * time.Minute, true},
		{"no token", `{"expires_in":30}`, "", 0, false},
		{"not JSON", `x`, "", 0, false},
		{"empty", ``, "", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			token, life, ok := readToken(strings.NewReader(c.body))
			if token != c.token || life != c.life || ok != c.ok {
				t.Fatalf("%q %v %v, want %q %v %v", token, life, ok, c.token, c.life, c.ok)
			}
		})
	}
}

func TestBearerRealm(t *testing.T) {
	for _, c := range []struct {
		h, host string
		ok      bool
	}{
		{`Bearer realm="https://auth.example/token",service="s"`, "auth.example", true},
		{`bearer realm="http://auth.example/t"`, "auth.example", true},
		{`Basic realm="x"`, "", false},
		{`Bearer realm="ftp://auth.example/t"`, "", false},
		{`Bearer realm="/token"`, "", false},
		{`Bearer`, "", false},
		{``, "", false},
	} {
		realm, params, ok := bearerRealm(c.h)
		if ok != c.ok || (ok && (realm.Host != c.host || params["realm"] == "")) {
			t.Errorf("%q: %v %v %v, want host %q ok %v", c.h, realm, params, ok, c.host, c.ok)
		}
	}
}
