package maven

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zystem/godepot/internal/meta"
	"github.com/zystem/godepot/internal/raw"
)

// mdb answers the listing of the files of an artifact with the rows that a test gives.
type mdb struct {
	rows meta.Rows
	err  error
}

func (d mdb) Query(context.Context, meta.Stmt) (meta.Rows, error) { return d.rows, d.err }
func (d mdb) Exec(context.Context, ...meta.Stmt) ([]int64, error) { return nil, nil }

func files(rows ...any) meta.Rows {
	var out meta.Rows
	for i := 0; i < len(rows); i += 2 {
		out = append(out, []any{rows[i], int64(rows[i+1].(int))})
	}
	return out
}

const (
	t1 = 1700000000 // 20231114221320
	t2 = 1700000100 // 20231114221500
	t3 = 1700000200 // 20231114221640
)

func generated(t *testing.T, rows meta.Rows, tg target) (string, int64, error) {
	t.Helper()
	m := &Maven{Raw: &raw.Raw{DB: mdb{rows: rows}}}
	body, last, err := m.generate(context.Background(), "r", tg)
	if body == nil {
		return "", last, err
	}
	return string(body), last, err
}

func TestGenerateVersions(t *testing.T) {
	tg := target{kind: kMeta, name: "com/acme/app", group: "com.acme", artifact: "app"}
	head := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata>\n  <groupId>com.acme</groupId>\n  <artifactId>app</artifactId>\n  <versioning>\n"
	for _, c := range []struct {
		name string
		rows meta.Rows
		tg   target
		want string // "" is nothing
		last int64
	}{
		{"the versions are in the order of Maven, the latest and the release are told",
			files("com/acme/app/1.0/app-1.0.jar", t1, "com/acme/app/1.10/app-1.10.jar", t2, "com/acme/app/1.2/app-1.2.pom", t1, "com/acme/app/2.0-SNAPSHOT/app-2.0-20231114.221320-1.jar", t3),
			tg, head + "    <latest>2.0-SNAPSHOT</latest>\n    <release>1.10</release>\n    <versions>\n      <version>1.0</version>\n      <version>1.2</version>\n      <version>1.10</version>\n      <version>2.0-SNAPSHOT</version>\n    </versions>\n    <lastUpdated>20231114221640</lastUpdated>\n  </versioning>\n</metadata>\n", t3},
		{"a version with several files is told once",
			files("com/acme/app/1.0/app-1.0.jar", t1, "com/acme/app/1.0/app-1.0.pom", t2, "com/acme/app/1.0/app-1.0-sources.jar", t1),
			tg, head + "    <latest>1.0</latest>\n    <release>1.0</release>\n    <versions>\n      <version>1.0</version>\n    </versions>\n    <lastUpdated>20231114221500</lastUpdated>\n  </versioning>\n</metadata>\n", t2},
		{"snapshots only have no release",
			files("com/acme/app/1.0-SNAPSHOT/app-1.0-20231114.221320-1.jar", t1),
			tg, head + "    <latest>1.0-SNAPSHOT</latest>\n    <versions>\n      <version>1.0-SNAPSHOT</version>\n    </versions>\n    <lastUpdated>20231114221320</lastUpdated>\n  </versioning>\n</metadata>\n", t1},
		{"the release is the last version that is not a snapshot",
			files("com/acme/app/1.0/app-1.0.jar", t1, "com/acme/app/1.1-SNAPSHOT/app-1.1-20231114.221320-1.jar", t2),
			tg, head + "    <latest>1.1-SNAPSHOT</latest>\n    <release>1.0</release>\n    <versions>\n      <version>1.0</version>\n      <version>1.1-SNAPSHOT</version>\n    </versions>\n    <lastUpdated>20231114221500</lastUpdated>\n  </versioning>\n</metadata>\n", t2},
		{"names are escaped",
			files("com/acme/app/1.0/app-1.0.jar", t1),
			target{kind: kMeta, name: "com/acme/app", group: "a&b", artifact: "<c>"},
			"<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata>\n  <groupId>a&amp;b</groupId>\n  <artifactId>&lt;c&gt;</artifactId>\n  <versioning>\n    <latest>1.0</latest>\n    <release>1.0</release>\n    <versions>\n      <version>1.0</version>\n    </versions>\n    <lastUpdated>20231114221320</lastUpdated>\n  </versioning>\n</metadata>\n", t1},
		{"no file is nothing", nil, tg, "", 0},
		{"the stored metadata is not a version", files("com/acme/app/1.0/maven-metadata.xml", t1, "com/acme/app/maven-metadata.xml", t1), tg, "", 0},
		{"the files of another artifact below the directory are not counted",
			files("com/acme/app/x/y/app-1.0.jar", t1, "com/acme/app/1.0/other-1.0.jar", t2, "com/acme/app/1.0/junk", t3), tg, "", 0},
		{"a file of a deeper artifact is not counted", files("com/acme/app/sub/1.0/sub-1.0.jar", t1), tg, "", 0},
		{"only the counted files give the time", files("com/acme/app/1.0/app-1.0.jar", t1, "com/acme/app/1.0/junk", t3),
			tg, head + "    <latest>1.0</latest>\n    <release>1.0</release>\n    <versions>\n      <version>1.0</version>\n    </versions>\n    <lastUpdated>20231114221320</lastUpdated>\n  </versioning>\n</metadata>\n", t1},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, last, err := generated(t, c.rows, c.tg)
			if err != nil || got != c.want || last != c.last {
				t.Fatalf("%q %d %v\nwant %q %d", got, last, err, c.want, c.last)
			}
		})
	}
}

func TestGenerateSnapshot(t *testing.T) {
	tg := target{kind: kSnapMeta, name: "com/acme/app", group: "com.acme", artifact: "app", version: "1.0-SNAPSHOT"}
	p := func(stamp string, build, ext string) string {
		return "com/acme/app/1.0-SNAPSHOT/app-1.0-" + stamp + "-" + build + ext
	}
	head := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata modelVersion=\"1.1.0\">\n  <groupId>com.acme</groupId>\n  <artifactId>app</artifactId>\n  <version>1.0-SNAPSHOT</version>\n  <versioning>\n"
	version := func(classifier, ext, value, updated string) string {
		s := "      <snapshotVersion>\n"
		if classifier != "" {
			s += "        <classifier>" + classifier + "</classifier>\n"
		}
		return s + "        <extension>" + ext + "</extension>\n        <value>" + value + "</value>\n        <updated>" + updated + "</updated>\n      </snapshotVersion>\n"
	}
	snap := func(stamp, build, last string) string {
		return "    <snapshot>\n      <timestamp>" + stamp + "</timestamp>\n      <buildNumber>" + build + "</buildNumber>\n    </snapshot>\n    <lastUpdated>" + last + "</lastUpdated>\n    <snapshotVersions>\n"
	}
	const tail = "    </snapshotVersions>\n  </versioning>\n</metadata>\n"
	for _, c := range []struct {
		name string
		rows meta.Rows
		want string
		last int64
	}{
		{"the latest build of each extension, the latest of all is the snapshot",
			files(p("20231114.221320", "1", ".jar"), t1, p("20231114.221500", "2", ".jar"), t2, p("20231114.221320", "1", ".pom"), t3),
			head + snap("20231114.221500", "2", "20231114221640") + version("", "jar", "1.0-20231114.221500-2", "20231114221500") + version("", "pom", "1.0-20231114.221320-1", "20231114221640") + tail, t3},
		{"a build number is a number, not a string",
			files(p("20231114.221320", "9", ".jar"), t1, p("20231114.221320", "10", ".jar"), t2),
			head + snap("20231114.221320", "10", "20231114221500") + version("", "jar", "1.0-20231114.221320-10", "20231114221500") + tail, t2},
		{"a later timestamp wins over a higher build number",
			files(p("20231114.221500", "1", ".jar"), t1, p("20231114.221320", "7", ".jar"), t2),
			head + snap("20231114.221500", "1", "20231114221500") + version("", "jar", "1.0-20231114.221500-1", "20231114221320") + tail, t2},
		{"the classifiers are in order, the extensions too, and an empty classifier is not told",
			files(p("20231114.221320", "1", "-sources.jar"), t1, p("20231114.221320", "1", ".pom"), t1, p("20231114.221320", "1", ".jar"), t1, p("20231114.221320", "1", "-javadoc.jar"), t1),
			head + snap("20231114.221320", "1", "20231114221320") + version("", "jar", "1.0-20231114.221320-1", "20231114221320") + version("", "pom", "1.0-20231114.221320-1", "20231114221320") +
				version("javadoc", "jar", "1.0-20231114.221320-1", "20231114221320") + version("sources", "jar", "1.0-20231114.221320-1", "20231114221320") + tail, t1},
		{"the files of another version are not counted",
			files("com/acme/app/2.0-SNAPSHOT/app-2.0-20231114.221320-1.jar", t3, p("20231114.221320", "1", ".jar"), t1),
			head + snap("20231114.221320", "1", "20231114221320") + version("", "jar", "1.0-20231114.221320-1", "20231114221320") + tail, t1},
		{"the snapshot files of an artifact below the directory are not counted",
			files("com/acme/app/sub/1.0-SNAPSHOT/sub-1.0-20231114.221320-1.jar", t3), "", 0},
		{"the time is the latest of the files, whatever their order",
			files(p("20231114.221320", "1", ".jar"), t3, p("20231114.221500", "2", ".pom"), t1),
			head + snap("20231114.221500", "2", "20231114221640") + version("", "jar", "1.0-20231114.221320-1", "20231114221640") + version("", "pom", "1.0-20231114.221500-2", "20231114221320") + tail, t3},
		{"the build number told is the one of the latest file of all",
			files(p("20231114.221320", "1", ".jar"), t1, p("20231114.221500", "5", ".pom"), t1),
			head + snap("20231114.221500", "5", "20231114221320") + version("", "jar", "1.0-20231114.221320-1", "20231114221320") + version("", "pom", "1.0-20231114.221500-5", "20231114221320") + tail, t1},
		{"a file that is not a snapshot file is not counted", files("com/acme/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar", t1, "com/acme/app/1.0-SNAPSHOT/maven-metadata.xml", t2), "", 0},
		{"no file is nothing", nil, "", 0},
		{"a build number of zero", files(p("20231114.221320", "0", ".jar"), t1),
			head + snap("20231114.221320", "0", "20231114221320") + version("", "jar", "1.0-20231114.221320-0", "20231114221320") + tail, t1},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, last, err := generated(t, c.rows, tg)
			if err != nil || got != c.want || last != c.last {
				t.Fatalf("%q %d %v\nwant %q %d", got, last, err, c.want, c.last)
			}
		})
	}
	t.Run("the group and the artifact are escaped", func(t *testing.T) {
		tg := tg
		tg.group, tg.artifact = "a&b", "<c>"
		got, _, _ := generated(t, files(p("20231114.221320", "1", ".jar"), t1), tg)
		if !strings.Contains(got, "<groupId>a&amp;b</groupId>\n  <artifactId>&lt;c&gt;</artifactId>") {
			t.Fatal(got)
		}
	})
}

func TestGenerateDatabaseFails(t *testing.T) {
	for _, kind := range []string{kMeta, kSnapMeta} {
		m := &Maven{Raw: &raw.Raw{DB: mdb{err: errors.New("down")}}}
		body, last, err := m.generate(context.Background(), "r", target{kind: kind, name: "a/b"})
		if err == nil || body != nil || last != 0 {
			t.Fatalf("%s: %q %d %v", kind, body, last, err)
		}
	}
}

func TestItoa(t *testing.T) {
	for n, want := range map[int]string{0: "0", 7: "7", 10: "10", 1234567: "1234567"} {
		if got := itoa(n); got != want {
			t.Errorf("%d is %q", n, got)
		}
	}
}
