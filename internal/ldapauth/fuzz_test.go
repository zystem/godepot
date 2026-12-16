package ldapauth_test

import (
	"encoding/pem"
	"testing"

	"github.com/zystem/godepot/internal/ldapauth"
)

// FuzzParseCA: a PEM that an admin gives is parsed with no panic, and a private key in it is never taken.
func FuzzParseCA(f *testing.F) {
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	f.Add([]byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"))
	f.Add([]byte("text only"))
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, b []byte) {
		certs, err := ldapauth.ParseCA(b)
		if err != nil {
			return
		}
		for rest := b; ; {
			blk, after := pem.Decode(rest)
			if blk == nil {
				break
			}
			if blk.Type != "CERTIFICATE" {
				t.Fatalf("a block %q was taken", blk.Type)
			}
			rest = after
		}
		for _, c := range certs {
			if c == nil || len(c.Raw) == 0 {
				t.Fatal("an empty certificate")
			}
		}
	})
}
