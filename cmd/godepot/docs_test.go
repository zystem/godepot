package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/settings"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func goFiles(t *testing.T, dir string, tests bool) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") && strings.HasSuffix(p, "_test.go") == tests {
			sb.WriteString(read(t, p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

// A setting, a metric or a command that the program has and its page does not mention fails the build (docs/writing-docs.md).
func TestEverySettingMetricAndCommandIsInTheDocs(t *testing.T) {
	src := goFiles(t, "../../cmd", false) + goFiles(t, "../../internal", false)
	conf, mets := read(t, "../../docs/configuration.md"), read(t, "../../docs/metrics.md")
	for _, name := range regexp.MustCompile(`GODEPOT_[A-Z_]+[A-Z]`).FindAllString(src, -1) {
		if !strings.Contains(conf, name) {
			t.Errorf("%s is read by the program and is not in docs/configuration.md", name)
		}
	}
	for _, m := range regexp.MustCompile(`"(godepot_[a-z_]+)"`).FindAllStringSubmatch(src, -1) {
		if !strings.Contains(mets, m[1]) {
			t.Errorf("metric %s is not in docs/metrics.md", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z-]+) {2,}`).FindAllStringSubmatch(usage, -1) {
		if !strings.Contains(conf, "`godepot "+m[1]) {
			t.Errorf("the command %s is not in docs/configuration.md", m[1])
		}
	}
	for _, flag := range []string{"-fix", "-robot", "-admin", "-life", "-repositories", "-paths", "-actions", "-note"} {
		if !strings.Contains(conf, flag) {
			t.Errorf("the flag %s is not in docs/configuration.md", flag)
		}
	}
	// every exit code
	for _, c := range []string{"0", "1", "2", "3"} {
		if !strings.Contains(conf, "| "+c+" |") {
			t.Errorf("the exit code %s is not in docs/configuration.md", c)
		}
	}
	// what the tests read is in the page about the tests
	testing_ := read(t, "../../docs/testing.md")
	all := goFiles(t, "../..", true) + read(t, "../../tools/test/blobgate-stand.py")
	for _, name := range regexp.MustCompile(`GODEPOT_[A-Z_]+[A-Z]`).FindAllString(all, -1) {
		if !strings.Contains(testing_, name) && !strings.Contains(conf, name) {
			t.Errorf("%s is read by the tests and is not in docs/testing.md", name)
		}
	}
}

// Every error word of the layer that a caller sees is named in docs/blob-layer.md.
func TestTheBlobLayerPageNamesWhatItReturns(t *testing.T) {
	page := read(t, "../../docs/blob-layer.md")
	for _, w := range []string{"ErrExpired", "ErrDigest", "ErrNotFound", "ErrNotLinked", "blob_not_live", "upload_gone"} {
		if !strings.Contains(page, w) {
			t.Errorf("%s is not in docs/blob-layer.md", w)
		}
	}
}

// Every word of the settings file has its line in docs/settings.md (the words are read from the structures the file is read into).
func TestEveryWordOfTheSettingsFileIsInItsPage(t *testing.T) {
	page := read(t, "../../docs/settings.md")
	var walk func(reflect.Type)
	walk = func(ty reflect.Type) {
		for i := 0; i < ty.NumField(); i++ {
			f := ty.Field(i)
			if f.Anonymous {
				walk(f.Type)
				continue
			}
			word, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if word != "" && !strings.Contains(page, "`"+word+"`") {
				t.Errorf("the word %q of the settings file is not in docs/settings.md", word)
			}
			if f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Struct {
				walk(f.Type.Elem())
			}
			if f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct {
				walk(f.Type.Elem())
			}
		}
	}
	walk(reflect.TypeOf(settings.Settings{}))
	_ = auth.Read
}

// Every word of the users file has its line in docs/users-file.md.
func TestEveryWordOfTheUsersFileIsInItsPage(t *testing.T) {
	page := read(t, "../../docs/users-file.md")
	for _, ty := range []reflect.Type{reflect.TypeOf(settings.Users{}), reflect.TypeOf(settings.User{}), reflect.TypeOf(settings.UserRight{}), reflect.TypeOf(settings.Group{})} {
		for i := range ty.NumField() {
			word, _, _ := strings.Cut(ty.Field(i).Tag.Get("yaml"), ",")
			if !strings.Contains(page, "`"+word+"`") {
				t.Errorf("the word %q of the users file is not in docs/users-file.md", word)
			}
		}
	}
}

// Every call of the API, every header of the format raw and every action is in its page.
func TestTheAPIAndTheFormatAreInTheirPages(t *testing.T) {
	access, rawPage := read(t, "../../docs/api.md"), read(t, "../../docs/raw.md")
	api := read(t, "../../internal/server/api.go")
	for _, m := range regexp.MustCompile(`parts\[0\] == "([a-z]+)"`).FindAllStringSubmatch(api, -1) {
		if !regexp.MustCompile("/api/v1/" + m[1] + `\b`).MatchString(access) {
			t.Errorf("the call /api/v1/%s is not in docs/api.md", m[1])
		}
	}
	for _, h := range []string{"X-Checksum-Sha256", "X-Godepot-Property-", "Content-Type", "If-None-Match", "Range"} {
		if !strings.Contains(rawPage, h) {
			t.Errorf("the header %s is not in docs/raw.md", h)
		}
	}
	for _, a := range []string{auth.Read, auth.Write, auth.Delete, auth.Promote, auth.Admin} {
		if !strings.Contains(read(t, "../../docs/settings.md"), "`"+a+"`") {
			t.Errorf("the action %s is not in docs/settings.md", a)
		}
	}
	for _, code := range []string{"200", "201", "204", "304", "400", "401", "403", "404", "409", "413", "416", "503"} {
		if !strings.Contains(rawPage+access, "`"+code+"`") {
			t.Errorf("the status %s is not in docs/raw.md or docs/api.md", code)
		}
	}
}

// Every error code, every route and every media type of the OCI door is in docs/oci.md.
func TestTheOCIDoorIsInItsPage(t *testing.T) {
	page := read(t, "../../docs/oci.md")
	src := goFiles(t, "../../internal/oci", false) + read(t, "../../internal/format/oci_errors.go")
	for _, m := range regexp.MustCompile(`"([A-Z]+_[A-Z_]+|UNSUPPORTED|UNAVAILABLE|DENIED|UNAUTHORIZED)"`).FindAllStringSubmatch(src, -1) {
		if !strings.Contains(page, m[1]) {
			t.Errorf("the error code %s is not in docs/oci.md", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`"(application/vnd\.[a-z0-9.+-]+)"`).FindAllStringSubmatch(src, -1) {
		if !strings.Contains(page, m[1]) {
			t.Errorf("the media type %s is not in docs/oci.md", m[1])
		}
	}
	for _, r := range []string{"/blobs/", "/blobs/uploads/", "/manifests/", "/tags/list", "/referrers/", "immutable_tags", "max_downloads", "min_download_rate", "Docker-Content-Digest", "OCI-Subject", "OCI-Filters-Applied", "Docker-Upload-UUID", "Content-Range", "Retry-After"} {
		if !strings.Contains(page, r) {
			t.Errorf("%s is not in docs/oci.md", r)
		}
	}
	for _, code := range []string{"200", "201", "202", "204", "206", "400", "401", "403", "404", "405", "409", "413", "416", "502", "503"} {
		if !strings.Contains(page, "`"+code) {
			t.Errorf("the status %s is not in docs/oci.md", code)
		}
	}
}

// Every action that a proxy writes to the audit log, and every key under which a "not found" is remembered, is in docs/proxy.md; so is every word of the pause and the limits that the program has.
func TestTheProxyPageNamesWhatItWrites(t *testing.T) {
	page := read(t, "../../docs/proxy.md")
	src := read(t, "../../internal/raw/proxy.go") + read(t, "../../internal/oci/proxy.go") + read(t, "../../internal/server/api.go")
	for _, m := range regexp.MustCompile(`(?:Action: |event\(q, )"([a-z_]+)"`).FindAllStringSubmatch(src, -1) {
		if m[1] == "put" || m[1] == "delete" {
			continue
		}
		if !strings.Contains(page, "`"+m[1]+"`") && !strings.Contains(page, "action `"+m[1]+"`") {
			t.Errorf("the audit action %q is not in docs/proxy.md", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`Miss(?:ed)?\([^"\n]*"([a-z]+):"`).FindAllStringSubmatch(src, -1) {
		if !strings.Contains(page, "`"+m[1]+":") {
			t.Errorf("the key %q: of the remembered misses is not in docs/proxy.md", m[1])
		}
	}
	for _, w := range []string{"MinPause", "MaxPause"} {
		if !strings.Contains(read(t, "../../internal/upstream/upstream.go"), w) {
			t.Errorf("%s is gone from the program: change docs/proxy.md (5 seconds to 5 minutes)", w)
		}
	}
	for _, w := range []string{"5 seconds", "5 minutes", "10m", "5m", "16", "2 hours"} {
		if !strings.Contains(page+read(t, "../../docs/settings.md"), w) {
			t.Errorf("the default %q is not in docs/proxy.md or docs/settings.md", w)
		}
	}
}
