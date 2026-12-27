package testutil

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

// client dials the false directory as a client of the program does: TLS from the start, or in the clear to be given StartTLS.
func client(t *testing.T, d *Directory, startTLS bool) *ldap.Conn {
	t.Helper()
	pem, err := os.ReadFile(d.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	cfg := &tls.Config{RootCAs: pool, ServerName: "dc.test", MinVersion: tls.VersionTLS12}
	var c *ldap.Conn
	if startTLS {
		c, err = ldap.DialURL("ldap://" + d.Addr)
	} else {
		c, err = ldap.DialURL("ldaps://"+d.Addr, ldap.DialWithTLSConfig(cfg))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if startTLS {
		if err := c.StartTLS(cfg); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func search(c *ldap.Conn, filter string) (*ldap.SearchResult, error) {
	return c.Search(ldap.NewSearchRequest("dc=test", ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, 0, false, filter, []string{"cn", "mail"}, nil))
}

func filled(t *testing.T, startTLS bool) *Directory {
	d := NewDirectory(t, startTLS)
	d.Password("cn=svc,dc=test", "service secret")
	d.Answer("(uid=alice)", map[string]string{"dn": "cn=alice,dc=test", "mail": "alice@example.test", "cn": "Alice"})
	d.Answer("(member=cn=alice,dc=test)", map[string]string{"dn": "cn=devs,dc=test", "cn": "Devs"}, map[string]string{"dn": "cn=ops,dc=test", "cn": "Ops"})
	return d
}

func TestDirectoryBind(t *testing.T) {
	d := filled(t, false)
	c := client(t, d, false)
	for _, b := range []struct {
		name, dn, pw string
		code         uint16 // 0: success
	}{
		{"the right password", "cn=svc,dc=test", "service secret", 0},
		{"a wrong password", "cn=svc,dc=test", "wrong", ldap.LDAPResultInvalidCredentials},
		{"a name that has no password", "cn=nobody,dc=test", "x", ldap.LDAPResultInvalidCredentials},
		{"no password: bound as nobody", "cn=svc,dc=test", "", 0},
	} {
		var err error
		if b.pw == "" {
			err = c.UnauthenticatedBind(b.dn) // the client refuses to send an empty password with Bind
		} else {
			err = c.Bind(b.dn, b.pw)
		}
		if b.code == 0 && err != nil {
			t.Errorf("%s: %v", b.name, err)
		}
		if b.code != 0 && !ldap.IsErrorWithCode(err, b.code) {
			t.Errorf("%s: %v", b.name, err)
		}
	}
	if got := d.Binds.Load(); got != 4 {
		t.Errorf("%d binds", got)
	}
}

// refused sees that a search is refused for want of a bind that counts.
func refused(t *testing.T, c *ldap.Conn, why string) {
	t.Helper()
	if _, err := search(c, "(uid=alice)"); !ldap.IsErrorWithCode(err, ldap.LDAPResultInsufficientAccessRights) {
		t.Errorf("a search %s: %v", why, err)
	}
}

// answered sees the entries of the three filters that the false directory is given: one entry with attributes, two entries, and none.
func answered(t *testing.T, c *ldap.Conn) {
	t.Helper()
	res, err := search(c, "(uid=alice)")
	if err != nil || len(res.Entries) != 1 || res.Entries[0].DN != "cn=alice,dc=test" || res.Entries[0].GetAttributeValue("mail") != "alice@example.test" || res.Entries[0].GetAttributeValue("cn") != "Alice" {
		t.Fatalf("%v %v", res, err)
	}
	res, err = search(c, "(member=cn=alice,dc=test)")
	if err != nil || len(res.Entries) != 2 || res.Entries[1].GetAttributeValue("cn") != "Ops" {
		t.Fatalf("%v %v", res, err)
	}
	if res, err = search(c, "(uid=nobody)"); err != nil || len(res.Entries) != 0 {
		t.Fatalf("a filter that was not answered: %v %v", res, err)
	}
}

func TestDirectorySearch(t *testing.T) {
	d := filled(t, false)
	c := client(t, d, false)
	refused(t, c, "with no bind")
	if err := c.UnauthenticatedBind("cn=svc,dc=test"); err != nil {
		t.Fatal(err)
	}
	refused(t, c, "bound as nobody")
	if err := c.Bind("cn=svc,dc=test", "service secret"); err != nil {
		t.Fatal(err)
	}
	answered(t, c)
	// a bind that fails takes the bind away
	if err := c.Bind("cn=svc,dc=test", "wrong"); err == nil {
		t.Fatal("a wrong password was taken")
	}
	refused(t, c, "after a failed bind")
	if d.Searches.Load() != 6 || strings.Join(d.Seen, " ") != "(uid=alice) (uid=alice) (uid=alice) (member=cn=alice,dc=test) (uid=nobody) (uid=alice)" {
		t.Errorf("%d searches, filters %v", d.Searches.Load(), d.Seen)
	}
}

func TestDirectoryStartTLS(t *testing.T) {
	d := filled(t, true)
	c := client(t, d, true)
	if len(d.Clear) != 0 {
		t.Errorf("StartTLS is not told as clear: %v", d.Clear)
	}
	if err := c.Bind("cn=svc,dc=test", "service secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := search(c, "(uid=alice)"); err != nil || len(d.Clear) != 0 {
		t.Errorf("after StartTLS: %v %v", err, d.Clear)
	}
	// a bind in the clear is told
	clear, err := ldap.DialURL("ldap://" + d.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clear.Close() }()
	if err := clear.Bind("cn=svc,dc=test", "service secret"); err != nil {
		t.Fatal(err)
	}
	if got := d.Cleartext(); len(got) != 1 || got[0] != "Bind Request" {
		t.Errorf("what was said in the clear: %v", got)
	}
}

func TestDirectoryDownAndUnknownRequests(t *testing.T) {
	d := filled(t, false)
	c := client(t, d, false)
	if err := c.Bind("cn=svc,dc=test", "service secret"); err != nil {
		t.Fatal(err)
	}
	d.Down.Store(true)
	if _, err := search(c, "(uid=alice)"); err == nil {
		t.Error("a directory that is down answered")
	}
	// a request that the false directory does not know, and a message with no request in it, end the connection (and do not stop the directory)
	d.Down.Store(false)
	id := ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, 1, "id")
	del := ber.Encode(ber.ClassApplication, ber.TypePrimitive, ldap.ApplicationDelRequest, "cn=x", "del")
	for name, children := range map[string][]*ber.Packet{"an unknown request": {id, del}, "a message with one part": {id}} {
		pem, _ := os.ReadFile(d.CAFile)
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(pem)
		raw, err := tls.Dial("tcp", d.Addr, &tls.Config{RootCAs: pool, ServerName: "dc.test", MinVersion: tls.VersionTLS12})
		if err != nil {
			t.Fatal(err)
		}
		_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
		m := ber.NewSequence("message")
		for _, c := range children {
			m.AppendChild(c)
		}
		if _, err := raw.Write(m.Bytes()); err != nil {
			t.Fatal(err)
		}
		n, err := raw.Read(make([]byte, 16))
		var timeout net.Error
		if n != 0 || err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
			t.Errorf("%s: the connection went on or was not closed: %d bytes, %v", name, n, err)
		}
		_ = raw.Close()
	}
	if _, err := net.Dial("tcp", d.Addr); err != nil {
		t.Errorf("the directory itself stopped: %v", err)
	}
}
