package policy

import "testing"

// FuzzParseRule: an accepted entry is a digest or a name, never both or neither, and written out again it reads back as the same rule.
func FuzzParseRule(f *testing.F) {
	for _, s := range []string{"left-pad", "left-pad@1.*", "@scope/name", "@scope/name@2.0.0", "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "sha256:xyz", "a@", "@", "", "**", "a@@b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseRule(s)
		if err != nil {
			return
		}
		if (r.Digest == "") == (r.Name == "") {
			t.Fatalf("%q gave %+v: a digest or a name, one of them", s, r)
		}
		back := r.Digest
		if r.Name != "" {
			back = r.Name
			if r.Version != "" {
				back += "@" + r.Version
			}
		}
		r2, err := ParseRule(back)
		if err != nil || r2 != r {
			t.Fatalf("%q gave %+v, written %q it gave %+v (%v)", s, r, back, r2, err)
		}
	})
}
