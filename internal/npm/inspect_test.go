package npm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"strings"
	"testing"
)

// entry is one entry of a tarball that a test makes.
type entry struct {
	name, body, link string
	typ              byte // 0 is a regular file
	size             int64
}

// tarball makes a gzip of a tar of the entries; an entry that has a size and no body only declares it.
func gzTar(entries ...entry) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Linkname: e.link, Mode: 0o644}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
			if e.size != 0 {
				h.Size = e.size
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			break
		}
		_, _ = tw.Write([]byte(e.body))
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

const pjson = `{"name":"demo","version":"1.0.0"}`

func TestInspect(t *testing.T) {
	good := entry{name: "package/package.json", body: pjson}
	big := func(n int) entry {
		pad := n - len(`{"name":"demo","version":"1.0.0","pad":""}`)
		return entry{name: "package/package.json", body: `{"name":"demo","version":"1.0.0","pad":"` + strings.Repeat("x", pad) + `"}`}
	}
	many := func(n int) []entry {
		es := []entry{good}
		for i := 1; i < n; i++ {
			es = append(es, entry{name: fmt.Sprint("package/f", i)})
		}
		return es
	}
	for _, c := range []struct {
		name    string
		data    []byte
		want    inspected
		errWord string
	}{
		{name: "a package", data: gzTar(good), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "a name that begins with ./", data: gzTar(entry{name: "./package/package.json", body: pjson}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "another top directory than package", data: gzTar(entry{name: "pkg/package.json", body: pjson}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "the first directory is the top", data: gzTar(entry{name: "package/x"}, entry{name: "other/package.json", body: pjson}), errWord: "the tarball has no package/package.json"},
		{name: "a package.json deeper is not the package's", data: gzTar(entry{name: "package/sub/package.json", body: pjson}), errWord: "the tarball has no package/package.json"},
		{name: "a package.json that is a directory", data: gzTar(entry{name: "package/package.json", typ: tar.TypeDir}), errWord: "the tarball has no package/package.json"},
		{name: "no package.json", data: gzTar(entry{name: "package/index.js", body: "x"}), errWord: "the tarball has no package/package.json"},
		{name: "a tarball with no entry", data: gzTar(), errWord: "the tarball has no package/package.json"},
		{name: "a preinstall script", data: gzTar(entry{name: "package/package.json", body: `{"name":"demo","scripts":{"preinstall":"x"}}`}), want: inspected{name: "demo", installScript: true}},
		{name: "an install script", data: gzTar(entry{name: "package/package.json", body: `{"name":"demo","scripts":{"install":"x"}}`}), want: inspected{name: "demo", installScript: true}},
		{name: "a postinstall script", data: gzTar(entry{name: "package/package.json", body: `{"name":"demo","scripts":{"postinstall":"x"}}`}), want: inspected{name: "demo", installScript: true}},
		{name: "an empty install script is none", data: gzTar(entry{name: "package/package.json", body: `{"name":"demo","scripts":{"install":""}}`}), want: inspected{name: "demo"}},
		{name: "another script is not one", data: gzTar(entry{name: "package/package.json", body: `{"name":"demo","scripts":{"test":"x","prepare":"y"}}`}), want: inspected{name: "demo"}},
		{name: "a shrinkwrap", data: gzTar(good, entry{name: "package/npm-shrinkwrap.json", body: "{}"}), want: inspected{name: "demo", version: "1.0.0", shrinkwrap: true}},
		{name: "a shrinkwrap of another directory", data: gzTar(good, entry{name: "other/npm-shrinkwrap.json", body: "{}"}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "a shrinkwrap deeper", data: gzTar(good, entry{name: "package/x/npm-shrinkwrap.json", body: "{}"}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "not a gzip", data: []byte("no"), errWord: "the tarball is not a gzip"},
		{name: "nothing", data: nil, errWord: "the tarball is not a gzip"},
		{name: "a tar that is cut", data: gzTar(good)[:20], errWord: "the tarball is not a tar"},
		{name: "a package.json that is not JSON", data: gzTar(entry{name: "package/package.json", body: "no"}), errWord: "the package.json is not JSON"},
		{name: "a package.json of the largest size", data: gzTar(big(maxPackageJSON)), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "a package.json that is too large", data: gzTar(big(maxPackageJSON + 1)), errWord: "the package.json is too large"},
		{name: "a package.json that is cut", data: gzTar(entry{name: "package/package.json", body: pjson, size: 1000}), errWord: "the package.json cannot be read"},
		{name: "an absolute name", data: gzTar(good, entry{name: "/etc/passwd"}), errWord: `the name "/etc/passwd" is not allowed in a tarball`},
		{name: "a name with a backslash", data: gzTar(good, entry{name: `package/a\b`}), errWord: "is not allowed in a tarball"},
		{name: "a name that goes up", data: gzTar(good, entry{name: "package/../x"}), errWord: `the name "package/../x" is not allowed in a tarball`},
		{name: "a name that is .. at the end", data: gzTar(good, entry{name: "package/.."}), errWord: "is not allowed in a tarball"},
		{name: "a directory that is .. with a slash", data: gzTar(good, entry{name: "package/../", typ: tar.TypeDir}), errWord: "is not allowed in a tarball"},
		{name: "a name that only holds two dots", data: gzTar(good, entry{name: "package/a..b"}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "a symlink that stays", data: gzTar(good, entry{name: "package/l", typ: tar.TypeSymlink, link: "target"}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "a symlink to an absolute path", data: gzTar(good, entry{name: "package/l", typ: tar.TypeSymlink, link: "/etc"}), errWord: `the link "package/l" is not allowed in a tarball`},
		{name: "a symlink that goes up", data: gzTar(good, entry{name: "package/l", typ: tar.TypeSymlink, link: "../up"}), errWord: "the link"},
		{name: "a hard link to an absolute path", data: gzTar(good, entry{name: "package/l", typ: tar.TypeLink, link: "/etc"}), errWord: "the link"},
		{name: "a hard link that goes up", data: gzTar(good, entry{name: "package/l", typ: tar.TypeLink, link: "a/../b"}), errWord: "the link"},
		{name: "a hard link that stays", data: gzTar(good, entry{name: "package/l", typ: tar.TypeLink, link: "package/x"}), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "the largest number of entries", data: gzTar(many(maxEntries)...), want: inspected{name: "demo", version: "1.0.0"}},
		{name: "too many entries", data: gzTar(many(maxEntries + 1)...), errWord: fmt.Sprintf("the tarball has more than %d entries", maxEntries)},
		{name: "a size that is over what may be unpacked", data: gzTar(good, entry{name: "package/big", size: maxUnpacked + 1}), errWord: "the tarball is too large unpacked"},
		{name: "a size that is the whole of what may be unpacked", data: gzTar(good, entry{name: "package/big", size: maxUnpacked - int64(len(pjson))}), errWord: "the tarball is not a tar"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := inspect(c.data)
			if c.errWord != "" {
				if err == nil || !strings.Contains(err.Error(), c.errWord) {
					t.Fatalf("%v %v, want the error %q", got, err, c.errWord)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("%v %v, want %v", got, err, c.want)
			}
		})
	}
}
