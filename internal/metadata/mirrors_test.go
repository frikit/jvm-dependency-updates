package metadata

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestParseCoursierMirrors(t *testing.T) {
	text := `
b.from=https://repo1.maven.org/maven2/;https://repo.example.com/m2
b.to=https://nexus.example.com:8443/central/
b.type=maven
a.from=https://repo.example.org
a.to=https://tree.example.com/root
c.from=https://x.example.com
c.to=https://y.example.com
c.type=other
d.to=https://no-from.example.com
e.from=https://x.example.com
e.to=https://user:pw@creds.example.com
`
	got, warnings := parseCoursierMirrors(text, "mirror.properties")
	want := []coursierMirror{
		{name: "a", from: []string{"https://repo.example.org"}, to: "https://tree.example.com/root", tree: true, file: "mirror.properties"},
		{name: "b", from: []string{"https://repo1.maven.org/maven2", "https://repo.example.com/m2"}, to: "https://nexus.example.com:8443/central", file: "mirror.properties"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	all := strings.Join(warnings, "\n")
	for _, w := range []string{"mirror c in mirror.properties not used: unknown type other", "mirror d in", "mirror e in"} {
		if !strings.Contains(all, w) {
			t.Errorf("warnings %q lack %q", all, w)
		}
	}
	if strings.Contains(all, "pw") {
		t.Errorf("warning shows a password: %q", all)
	}
}

func TestCoursierMirrorReplace(t *testing.T) {
	maven := coursierMirror{from: []string{"https://repo1.maven.org/maven2"}, to: "https://nexus.example.com:8443/central"}
	any := coursierMirror{from: []string{"*"}, to: "https://all.example.com/m2"}
	tree := coursierMirror{from: []string{"https://repo.example.org"}, to: "https://tree.example.com/root", tree: true}
	central := model.Repository{ID: "central", URL: "https://repo1.maven.org/maven2/"}
	ivy := model.Repository{ID: "ivy", URL: "https://repo.example.org/ivy-releases/", Layout: "ivy"}
	for _, tc := range []struct {
		name string
		m    coursierMirror
		r    model.Repository
		want model.Repository
		ok   bool
	}{
		{"maven exact, port kept in the ID", maven, central, model.Repository{ID: "nexus.example.com:8443", URL: "https://nexus.example.com:8443/central"}, true},
		{"maven needs the exact root", maven, model.Repository{URL: "https://repo1.maven.org/maven2/sub"}, model.Repository{}, false},
		{"maven * mirrors every Maven repository", any, central, model.Repository{ID: "all.example.com", URL: "https://all.example.com/m2"}, true},
		{"maven never mirrors Ivy", any, ivy, model.Repository{}, false},
		{"tree keeps the rest of the path, Ivy too", tree, ivy, model.Repository{ID: "tree.example.com", URL: "https://tree.example.com/root/ivy-releases", Layout: "ivy"}, true},
		{"tree root itself", tree, model.Repository{URL: "https://repo.example.org/"}, model.Repository{ID: "tree.example.com", URL: "https://tree.example.com/root"}, true},
		{"tree is a path prefix, not a text prefix", tree, model.Repository{URL: "https://repo.example.org2/x"}, model.Repository{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.m.replace(tc.r)
			if ok != tc.ok || (ok && !reflect.DeepEqual(got, tc.want)) {
				t.Errorf("got %+v, %v", got, ok)
			}
		})
	}
}

func TestReadCoursierMirrors(t *testing.T) {
	home, cfg := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{
		".config/coursier/mirror.properties":             "home.from=https://h.example\nhome.to=https://hm.example\n",
		"Library/Preferences/Coursier/mirror.properties": "mac.from=https://m.example\nmac.to=https://mm.example\n",
	})
	writeFiles(t, cfg, map[string]string{
		"env.properties":          "env.from=https://e.example\nenv.to=https://em.example\n",
		"extra.properties":        "extra.from=https://x.example\nextra.to=https://xm.example\n",
		"dir/mirror.properties":   "dir.from=https://d.example\ndir.to=https://dm.example\n",
		"unreadable.properties/x": "",
	})
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	names := func(goos string) []string {
		ms, _ := readCoursierMirrors(goos, home, getenv)
		var out []string
		for _, m := range ms {
			out = append(out, m.name)
		}
		return out
	}
	check := func(goos string, want ...string) {
		t.Helper()
		if got := names(goos); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", goos, got, want)
		}
	}
	check("linux", "home")
	check("darwin", "mac")
	env["COURSIER_CONFIG_DIR"] = filepath.Join(cfg, "dir")
	check("linux", "dir")
	env["COURSIER_MIRRORS"] = filepath.Join(cfg, "env.properties")
	env["COURSIER_EXTRA_MIRRORS"] = filepath.Join(cfg, "extra.properties")
	check("linux", "env", "extra")
	env["COURSIER_MIRRORS"] = filepath.Join(cfg, "unreadable.properties")
	if _, w := readCoursierMirrors("linux", home, getenv); len(w) != 1 || !strings.Contains(w[0], "cannot be read") {
		t.Errorf("warnings %v", w)
	}
}

// coursier's mirrors come before settings.xml mirrors, and only for builds
// that resolve with coursier.
func TestCoursierMirrorsInClient(t *testing.T) {
	home := t.TempDir()
	writeFiles(t, home, map[string]string{
		".m2/settings.xml":   `<settings><mirrors><mirror><id>m2</id><url>https://maven-mirror.example.com/</url><mirrorOf>*</mirrorOf></mirror></mirrors></settings>`,
		"mirrors.properties": "c.from=https://repo1.maven.org/maven2\nc.to=https://cs-mirror.example.com/m2\nc.type=maven\nbad.to=https://x.example\n",
	})
	t.Setenv("COURSIER_MIRRORS", filepath.Join(home, "mirrors.properties"))
	t.Setenv("COURSIER_EXTRA_MIRRORS", "")
	central := model.Repository{ID: "central", URL: "https://repo1.maven.org/maven2/"}
	for tool, want := range map[string]string{"sbt": "https://cs-mirror.example.com/m2", "gradle": "https://maven-mirror.example.com/"} {
		c := NewClient(Options{HomeDir: home, Tool: tool, ProjectDir: t.TempDir()})
		w := c.Warnings()
		r, err := c.settings.effective(central)
		if err != nil || r.URL != want {
			t.Errorf("%s: %+v, %v", tool, r, err)
		}
		if tool == "sbt" && (len(w) != 1 || !strings.Contains(w[0], "mirror bad")) {
			t.Errorf("sbt warnings %v", w)
		}
		if tool == "gradle" && len(w) != 0 {
			t.Errorf("gradle warnings %v", w)
		}
	}
}
