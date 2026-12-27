package metadata

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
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
		{"maven never mirrors Ivy with [orgPath]", any, model.Repository{URL: "https://repo.example.org/ivy/", Layout: model.LayoutIvyOrgPath}, model.Repository{}, false},
		{"tree keeps the rest of the path, Ivy too", tree, ivy, model.Repository{ID: "tree.example.com", URL: "https://tree.example.com/root/ivy-releases", Layout: "ivy"}, true},
		{"tree root itself", tree, model.Repository{URL: "https://repo.example.org/"}, model.Repository{ID: "tree.example.com", URL: "https://tree.example.com/root"}, true},
		{"tree is a path prefix, not a text prefix", tree, model.Repository{URL: "https://repo.example.org2/x"}, model.Repository{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.m.replace(tc.r, "")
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
	unsetenv(t, "COURSIER_MAVEN_SETTINGS")
	unsetenv(t, "CS_MAVEN_HOME")
	unsetenv(t, "MAVEN_HOME")
	// Gradle does not read settings.xml mirrors.
	for tool, want := range map[string]string{"sbt": "https://cs-mirror.example.com/m2", "gradle": "https://repo1.maven.org/maven2/", "maven": "https://maven-mirror.example.com/"} {
		c := NewClient(Options{HomeDir: home, Tool: tool, ProjectDir: t.TempDir()})
		w := c.Warnings()
		r, err := c.settings.effective(central)
		if err != nil || r.URL != want {
			t.Errorf("%s: %+v, %v", tool, r, err)
		}
		if tool == "sbt" && (len(w) != 1 || !strings.Contains(w[0], "mirror bad")) {
			t.Errorf("sbt warnings %v", w)
		}
		if tool != "sbt" && len(w) != 0 {
			t.Errorf("%s warnings %v", tool, w)
		}
	}
}

func TestSettingsMirrorMode(t *testing.T) {
	for _, tc := range []struct {
		tool, version, env string
		want               mirrorMode
	}{
		{"maven", "3.10.3", "", mavenMirrors},
		{"clojure", "", "", mavenMirrors},
		{"scripts", "", "", mavenMirrors},
		{"", "", "", mavenMirrors},
		{"gradle", "9.9.4", "", noMirrors},
		{"mill", "1.4.1", "/s.xml", noMirrors},
		{"pants", "", "", noMirrors},
		{"scala-cli", "", "", coursierMirrors},
		{"bleep", "", "", coursierMirrors},
		{"sbt", "1.13.1", "", noMirrors},
		{"sbt", "1.9.9", "/s.xml", noMirrors},
		{"sbt", "1.13.2", "", coursierMirrors},
		{"sbt", "1.14.0", "", coursierMirrors},
		{"sbt", "2.1.2", "", noMirrors},
		{"sbt", "2.1.2", "true", coursierMirrors},
		{"sbt", "", "", noMirrors},
	} {
		got := settingsMirrorMode(tc.tool, tc.version, func(string) string { return tc.env })
		if got != tc.want {
			t.Errorf("%s %s %q: got %d, want %d", tc.tool, tc.version, tc.env, got, tc.want)
		}
	}
}

// coursierMirrorOf follows coursier's MavenSettingsMirror.
func TestCoursierMirrorOf(t *testing.T) {
	for _, tc := range []struct {
		mirrorOf, root string
		want           bool
	}{
		{"*", "https://repo.example.com/m2", true},
		{"central", "https://repo1.maven.org/maven2/", true},
		{"central", "https://repo.maven.apache.org/maven2", true},
		{"central", "https://repo.example.com/m2", false},
		{"https://repo.example.com/m2/", "https://repo.example.com/m2", true},
		{"corp", "https://repo.example.com/m2", false},
		{"*,!https://repo.example.com/m2", "https://repo.example.com/m2", false},
		{"!central,*", "https://repo1.maven.org/maven2", false},
		{"external:*", "https://repo.example.com/m2", true},
		{"external:*", "http://localhost:8081/m2", false},
		{"external:*", "file:///home/me/m2", false},
		{"external:http:*", "http://repo.example.com/m2", true},
		{"external:http:*", "https://repo.example.com/m2", false},
		{"external:http:*", "http://127.0.0.1/m2", false},
		{"other, https://repo.example.com/m2", "https://repo.example.com/m2", true},
		{"", "https://repo.example.com/m2", false},
	} {
		if got := coursierMirrorOf(tc.mirrorOf, tc.root); got != tc.want {
			t.Errorf("%q %s: got %v", tc.mirrorOf, tc.root, got)
		}
	}
	for _, tc := range []struct {
		m    mirror
		want bool
	}{
		{mirror{}, true},
		{mirror{Blocked: " true "}, false},
		{mirror{MirrorOfLayouts: "default,legacy"}, true},
		{mirror{MirrorOfLayouts: "*,!default"}, false},
		{mirror{MirrorOfLayouts: "*"}, true},
		{mirror{MirrorOfLayouts: "legacy"}, false},
	} {
		if got := tc.m.usedByCoursier(); got != tc.want {
			t.Errorf("%+v: got %v", tc.m, got)
		}
	}
}

func TestCoursierSettingsFile(t *testing.T) {
	home := t.TempDir()
	csHome, mavenHome := filepath.Join(home, "cs"), filepath.Join(home, "maven")
	user := filepath.Join(home, ".m2", "settings.xml")
	for _, tc := range []struct {
		name  string
		env   map[string]string
		files []string
		want  string
	}{
		{"default", nil, nil, user},
		{"disabled", map[string]string{"COURSIER_MAVEN_SETTINGS": " Off "}, nil, ""},
		{"named", map[string]string{"COURSIER_MAVEN_SETTINGS": "/etc/s.xml"}, nil, "/etc/s.xml"},
		{"true keeps the lookup", map[string]string{"COURSIER_MAVEN_SETTINGS": "true", "MAVEN_HOME": mavenHome}, []string{"maven/settings.xml"}, filepath.Join(mavenHome, "settings.xml")},
		{"CS_MAVEN_HOME first", map[string]string{"CS_MAVEN_HOME": csHome, "MAVEN_HOME": mavenHome}, []string{"cs/settings.xml", "maven/settings.xml"}, filepath.Join(csHome, "settings.xml")},
		{"a home without the file is skipped", map[string]string{"CS_MAVEN_HOME": csHome, "MAVEN_HOME": mavenHome}, nil, user},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			home := dir
			files := map[string]string{}
			for _, f := range tc.files {
				files[f] = "<settings/>"
			}
			writeFiles(t, dir, files)
			want := strings.ReplaceAll(tc.want, filepath.Dir(csHome), dir)
			env := map[string]string{}
			for k, v := range tc.env {
				env[k] = strings.ReplaceAll(v, filepath.Dir(csHome), dir)
			}
			if got := coursierSettingsFile(home, func(k string) string { return env[k] }); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// For sbt 1.13.2 and scala-cli, settings.xml mirrors match by root URL or
// "central", from the file coursier reads; for Gradle they are not used,
// and an error says so.
func TestSettingsMirrorsPerTool(t *testing.T) {
	isolateMaven(t)
	for _, k := range []string{"COURSIER_MAVEN_SETTINGS", "CS_MAVEN_HOME", "COURSIER_MIRRORS", "COURSIER_EXTRA_MIRRORS", "COURSIER_CONFIG_DIR", "SCALA_CLI_CONFIG"} {
		unsetenv(t, k)
	}
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><mirrors>
<mirror><id>by-id</id><url>https://id.example.com/m2</url><mirrorOf>corp</mirrorOf></mirror>
<mirror><id>blocked</id><url>https://blocked.example.com/m2</url><mirrorOf>*</mirrorOf><blocked>true</blocked></mirror>
<mirror><id>by-url</id><url>https://url.example.com/m2</url><mirrorOf>https://corp.example.com/m2</mirrorOf></mirror>
<mirror><id>central-mirror</id><url>https://central.example.com/m2</url><mirrorOf>central</mirrorOf></mirror>
</mirrors></settings>`})
	corp := model.Repository{ID: "corp", URL: "https://corp.example.com/m2/"}
	central := model.Repository{ID: "maven-central", URL: "https://repo1.maven.org/maven2/"}
	for _, tc := range []struct {
		tool, version string
		corp, central string
	}{
		{"maven", "3.10.3", "https://id.example.com/m2", "settings.xml mirror blocked blocks this repository"},
		{"maven", "3.6.3", "https://id.example.com/m2", "https://blocked.example.com/m2"},
		{"clojure", "", "https://id.example.com/m2", "settings.xml mirror blocked blocks this repository"},
		{"ant", "", "https://id.example.com/m2", "https://blocked.example.com/m2"},
		{"sbt", "1.13.2", "https://url.example.com/m2", "https://central.example.com/m2"},
		{"scala-cli", "", "https://url.example.com/m2", "https://central.example.com/m2"},
		{"sbt", "1.13.1", corp.URL, central.URL},
		{"gradle", "9.9.4", corp.URL, central.URL},
	} {
		s, err := readSettings(Options{HomeDir: home, Tool: tc.tool, ToolVersion: tc.version, ProjectDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range []struct {
			repo model.Repository
			want string
		}{{corp, tc.corp}, {central, tc.central}} {
			got, err := s.effective(r.repo)
			if err != nil {
				got.URL = err.Error()
			}
			if got.URL != r.want {
				t.Errorf("%s %s %s: got %s, %v; want %s", tc.tool, tc.version, r.repo.ID, got.URL, err, r.want)
			}
		}
	}
	t.Run("COURSIER_MAVEN_SETTINGS", func(t *testing.T) {
		writeFiles(t, home, map[string]string{"other.xml": `<settings><mirrors><mirror><id>o</id><url>https://other.example.com/m2</url><mirrorOf>*</mirrorOf></mirror></mirrors></settings>`})
		for _, tc := range []struct{ env, version, want string }{
			{filepath.Join(home, "other.xml"), "2.1.2", "https://other.example.com/m2"},
			{"false", "1.13.2", corp.URL},
			{filepath.Join(home, "missing.xml"), "1.13.2", corp.URL},
		} {
			t.Setenv("COURSIER_MAVEN_SETTINGS", tc.env)
			s, err := readSettings(Options{HomeDir: home, Tool: "sbt", ToolVersion: tc.version})
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := s.effective(corp); got.URL != tc.want {
				t.Errorf("%s: got %s", tc.env, got.URL)
			}
		}
		t.Setenv("COURSIER_MAVEN_SETTINGS", filepath.Join(home, "unreadable"))
		writeFiles(t, home, map[string]string{"unreadable/x": ""})
		s, _ := readSettings(Options{HomeDir: home, Tool: "sbt", ToolVersion: "1.13.2"})
		if len(s.warnings) != 1 || !strings.Contains(s.warnings[0], "cannot be read") {
			t.Errorf("warnings %q", s.warnings)
		}
	})
	t.Run("a Gradle error names the unused mirror", func(t *testing.T) {
		unsetenv(t, "COURSIER_MAVEN_SETTINGS")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
		defer srv.Close()
		writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><mirrors><mirror><id>corp-mirror</id><url>https://mirror.example.com/m2</url><mirrorOf>*</mirrorOf></mirror></mirrors></settings>`})
		c := NewClient(Options{HomeDir: home, Tool: "gradle"})
		_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL}, "g", "a")
		if err == nil || !strings.HasSuffix(err.Error(), "(settings.xml mirror corp-mirror not used: Gradle does not read settings.xml mirrors)") {
			t.Errorf("err %v", err)
		}
		c = NewClient(Options{HomeDir: home, Tool: "maven"})
		if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL}, "g", "a"); err == nil || strings.Contains(err.Error(), "not used") {
			t.Errorf("maven err %v", err)
		}
	})
}

func TestCoursierEnvProperties(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mill-jvm-opts": "-Dcoursier.mirrors=/mill.properties\n",
		".jvmopts":       "-Dcoursier.mirrors=/plain.properties\n-Dlmcoursier.internal.shaded.coursier.mirrors.extra=/shaded.properties\n",
		".scala-jvmopts": "-Dscala-cli.config=/cfg.json\n",
	})
	for _, tc := range []struct {
		tool, name string
		env        map[string]string
		want       string
	}{
		{"mill", "COURSIER_MIRRORS", nil, "/mill.properties"},
		{"mill", "COURSIER_MIRRORS", map[string]string{"COURSIER_MIRRORS": "/env.properties"}, "/env.properties"},
		{"mill", "COURSIER_EXTRA_MIRRORS", map[string]string{"JAVA_OPTS": "-Dcoursier.mirrors.extra=/opts.properties"}, "/opts.properties"},
		{"sbt", "COURSIER_MIRRORS", nil, ""},
		{"sbt", "COURSIER_EXTRA_MIRRORS", nil, "/shaded.properties"},
		{"sbt", "SCALA_CLI_CONFIG", map[string]string{"SBT_OPTS": "-Dscala-cli.config=/x.json"}, ""},
		{"scala-cli", "SCALA_CLI_CONFIG", nil, "/cfg.json"},
		// JDK_JAVA_OPTIONS after JAVA_OPTS (scala-cli 1.19.0, through a
		// logging proxy).
		{"scala-cli", "COURSIER_MIRRORS", map[string]string{"JAVA_OPTS": "-Dcoursier.mirrors=/a.properties", "JDK_JAVA_OPTIONS": "-Dcoursier.mirrors=/b.properties"}, "/b.properties"},
		{"bleep", "COURSIER_MIRRORS", map[string]string{"JAVA_OPTS": "-Dcoursier.mirrors=/a.properties"}, ""},
		{"mill", "OTHER", nil, ""},
		// Without ./mill, Mill's JVM launcher passes its JDK_JAVA_OPTIONS
		// properties after .mill-jvm-opts.
		{"mill", "COURSIER_MIRRORS", map[string]string{"JDK_JAVA_OPTIONS": "-Dcoursier.mirrors=/jdk.properties"}, "/jdk.properties"},
		// rules_jvm_external's coursier.jar.
		{"bazel", "SCALA_CLI_CONFIG", map[string]string{"COURSIER_OPTS": "-Dscala-cli.config=/opts.json", "JDK_JAVA_OPTIONS": "-Dscala-cli.config=/jdk.json"}, "/opts.json"},
		{"bazel", "SCALA_CLI_CONFIG", map[string]string{"JAVA_TOOL_OPTIONS": "-Dscala-cli.config=/tool.json"}, "/tool.json"},
	} {
		getenv := func(k string) string { return tc.env[k] }
		if got := coursierEnv(tc.tool, dir, dir, getenv)(tc.name); got != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.tool, tc.name, got, tc.want)
		}
	}
}

func TestScalaCliConfigFile(t *testing.T) {
	home := filepath.FromSlash("/home/me")
	for _, tc := range []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"linux", nil, filepath.Join(home, ".local", "share", "scalacli", "secrets", "config.json")},
		{"linux", map[string]string{"XDG_DATA_HOME": "/data"}, filepath.Join("/data", "scalacli", "secrets", "config.json")},
		{"darwin", nil, filepath.Join(home, "Library", "Application Support", "ScalaCli", "secrets", "config.json")},
		{"windows", map[string]string{"LOCALAPPDATA": `C:\Users\me\AppData\Local`}, filepath.Join(`C:\Users\me\AppData\Local`, "ScalaCli", "data", "secrets", "config.json")},
		{"windows", nil, ""},
		{"linux", map[string]string{"SCALA_CLI_CONFIG": "/cfg.json"}, "/cfg.json"},
	} {
		if got := scalaCliConfigFile(tc.goos, home, func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%s %v: got %q, want %q", tc.goos, tc.env, got, tc.want)
		}
	}
}

func TestReadScalaCliMirrors(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	writeFiles(t, dir, map[string]string{
		"config.json": `{"repositories":{"mirrors":[
"https://nexus.example.com/maven/=https://repo1.maven.org/maven2;https://repo.example.com/m2/",
"tree:https://tree.example.com/root=https://repo.example.org",
"maven:https://all.example.com/m2=*",
"no-separator",
"https://user:pw@creds.example.com=https://x.example.com",
"ftp://ftp.example.com=https://x.example.com"]},"other":{"key":1}}`,
		"bad.json":   `{"repositories":`,
		"empty.json": `{}`,
	})
	got, warnings := readScalaCliMirrors(cfg)
	want := []coursierMirror{
		{name: "repositories.mirrors entry 1", from: []string{"https://repo1.maven.org/maven2", "https://repo.example.com/m2"}, to: "https://nexus.example.com/maven", file: cfg},
		{name: "repositories.mirrors entry 2", from: []string{"https://repo.example.org"}, to: "https://tree.example.com/root", tree: true, file: cfg},
		{name: "repositories.mirrors entry 3", from: []string{"*"}, to: "https://all.example.com/m2", file: cfg},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if len(warnings) != 3 || !strings.Contains(warnings[0], "entry 4") || strings.Contains(strings.Join(warnings, " "), "pw") {
		t.Errorf("warnings %q", warnings)
	}
	for _, f := range []string{"", filepath.Join(dir, "missing.json"), filepath.Join(dir, "empty.json")} {
		if m, w := readScalaCliMirrors(f); m != nil || w != nil {
			t.Errorf("%s: %v %v", f, m, w)
		}
	}
	if _, w := readScalaCliMirrors(filepath.Join(dir, "bad.json")); len(w) != 1 || !strings.Contains(w[0], "not valid JSON") {
		t.Errorf("bad: %v", w)
	}
	if _, w := readScalaCliMirrors(dir); len(w) != 1 || !strings.Contains(w[0], "cannot be read") {
		t.Errorf("dir: %v", w)
	}
}

// scala-cli's repositories.mirrors apply to every tool that resolves with
// coursier, after coursier's mirror files and before settings.xml mirrors.
func TestScalaCliMirrorsInClient(t *testing.T) {
	isolateMaven(t)
	for _, k := range []string{"COURSIER_MAVEN_SETTINGS", "CS_MAVEN_HOME", "COURSIER_MIRRORS", "COURSIER_EXTRA_MIRRORS", "COURSIER_CONFIG_DIR", "JAVA_OPTS", "JDK_JAVA_OPTIONS", "JAVA_TOOL_OPTIONS"} {
		unsetenv(t, k)
	}
	home := t.TempDir()
	writeFiles(t, home, map[string]string{
		"cfg.json":           `{"repositories":{"mirrors":["https://cli-mirror.example.com/m2=https://repo1.maven.org/maven2"]}}`,
		".m2/settings.xml":   `<settings><mirrors><mirror><id>m2</id><url>https://m2.example.com/</url><mirrorOf>*</mirrorOf></mirror></mirrors></settings>`,
		"mirrors.properties": "c.from=https://repo.example.com/m2\nc.to=https://props.example.com/m2\nc.type=maven\n",
	})
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(home, "cfg.json"))
	central := model.Repository{ID: "central", URL: "https://repo1.maven.org/maven2/"}
	other := model.Repository{ID: "corp", URL: "https://repo.example.com/m2"}
	for _, tc := range []struct{ tool, version, central, other string }{
		{"scala-cli", "", "https://cli-mirror.example.com/m2", "https://m2.example.com/"},
		{"mill", "1.4.1", "https://cli-mirror.example.com/m2", other.URL},
		{"sbt", "1.9.9", "https://cli-mirror.example.com/m2", other.URL},
		{"gradle", "9.9.4", central.URL, other.URL},
	} {
		dir := t.TempDir()
		// Mill reads coursier.mirrors from .mill-jvm-opts.
		writeFiles(t, dir, map[string]string{".mill-jvm-opts": "-Dcoursier.mirrors=" + filepath.Join(home, "mirrors.properties")})
		c := NewClient(Options{HomeDir: home, Tool: tc.tool, ToolVersion: tc.version, ProjectDir: dir})
		if w := c.Warnings(); len(w) != 0 {
			t.Errorf("%s: warnings %v", tc.tool, w)
		}
		wantOther := tc.other
		if tc.tool == "mill" {
			wantOther = "https://props.example.com/m2"
		}
		for _, r := range []struct {
			repo model.Repository
			want string
		}{{central, tc.central}, {other, wantOther}} {
			if got, err := c.settings.effective(r.repo); err != nil || got.URL != r.want {
				t.Errorf("%s %s: got %s, %v; want %s", tc.tool, r.repo.ID, got.URL, err, r.want)
			}
		}
	}
}

// The Gradle wrapper check is jvmup's own lookup: a settings.xml mirror
// still stands in for repo.gradle.org in a Gradle build.
func TestWrapperCheckMirror(t *testing.T) {
	isolateMaven(t)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><mirrors><mirror><id>gr</id><url>https://gr.example.com/m2</url><mirrorOf>gradle-releases</mirrorOf></mirror></mirrors></settings>`})
	s, err := readSettings(Options{HomeDir: home, Tool: "gradle"})
	if err != nil {
		t.Fatal(err)
	}
	wrapper := model.Repository{ID: "gradle-releases", URL: "https://repo.gradle.org/gradle/libs-releases/", Layout: "maven"}
	if got, _ := s.effective(wrapper); got.URL != "https://gr.example.com/m2" || s.unusedMirror(wrapper) != "" {
		t.Errorf("wrapper: %s", got.URL)
	}
	other := model.Repository{ID: "gradle-releases", URL: "https://other.example.com/m2"}
	if got, _ := s.effective(other); got.URL != other.URL || s.unusedMirror(other) == "" {
		t.Errorf("other: %s", got.URL)
	}
}

// Pants runs coursier with an empty environment: COURSIER_MIRRORS,
// COURSIER_CREDENTIALS and SCALA_CLI_CONFIG do not reach it, while the
// properties of [coursier].jvm_options do (Pants 2.34 sources): the
// scala-cli configuration's proxy and repositories.credentials come from
// -Dscala-cli.config there, never from SCALA_CLI_CONFIG (#135).
func TestPantsCoursierEnvironment(t *testing.T) {
	clearProxyEnv(t)
	home, dir := t.TempDir(), t.TempDir()
	envMirrors := filepath.Join(dir, "env-mirror.properties")
	propMirrors := filepath.Join(dir, "prop-mirror.properties")
	writeFiles(t, dir, map[string]string{
		"env-mirror.properties":  "a.from=https://repo1.maven.org/maven2\na.to=https://env-mirror.example.com/m2\n",
		"prop-mirror.properties": "a.from=https://repo1.maven.org/maven2\na.to=https://prop-mirror.example.com/m2\n",
		"cli.json": `{"httpProxy": {"address": "http://cli-proxy.example.com:3128"},
  "repositories": {"credentials": [{"host": "cli.example.com", "user": "value:u", "password": "value:cli-secret"}]}}`,
	})
	t.Setenv("COURSIER_MIRRORS", envMirrors)
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(dir, "cli.json"))
	t.Setenv("COURSIER_CREDENTIALS", "env.example.com user:pw-secret")
	mirrorOf := func(s settings) string {
		var to []string
		for _, m := range s.coursierMirrors {
			to = append(to, m.to)
		}
		return strings.Join(to, ",")
	}
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	read := func(tool string, props model.JVMProperties) settings {
		t.Helper()
		var build *model.BuildConfig
		if props != nil {
			build = &model.BuildConfig{ProxyProperties: props}
		}
		s, err := readSettings(Options{HomeDir: home, Tool: tool, ProjectDir: dir, Build: build})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// Mill sees the environment.
	s := read("mill", nil)
	if got := mirrorOf(s); got != "https://env-mirror.example.com/m2" {
		t.Errorf("mill mirrors %q", got)
	}
	if len(s.coursier) == 0 {
		t.Error("mill: COURSIER_CREDENTIALS not read")
	}
	s = read("pants", nil)
	if got := mirrorOf(s); got != "" {
		t.Errorf("pants mirrors from the environment: %q", got)
	}
	if len(s.coursier) != 0 {
		t.Errorf("pants: COURSIER_CREDENTIALS read: %v", len(s.coursier))
	}
	if r, _ := s.route(central, ""); r.http != nil {
		t.Errorf("pants: SCALA_CLI_CONFIG proxy used: %v", r.http.proxy)
	}
	s = read("pants", model.JVMProperties{"coursier.mirrors": propMirrors, "scala-cli.config": filepath.Join(dir, "cli.json")})
	if got := mirrorOf(s); got != "https://prop-mirror.example.com/m2" {
		t.Errorf("pants mirrors from jvm_options: %q", got)
	}
	if r, _ := s.route(central, ""); r.http == nil || r.http.proxy.Host != "cli-proxy.example.com:3128" {
		t.Errorf("pants: -Dscala-cli.config proxy not used: %+v", r)
	}
	if len(s.coursier) != 1 || s.coursier[0].source != scalaCliSource {
		t.Errorf("pants: -Dscala-cli.config repositories.credentials not read: %+v", s.coursier)
	}
	// rules_jvm_external: -Dscala-cli.config in COURSIER_OPTS.
	t.Setenv("SCALA_CLI_CONFIG", "")
	t.Setenv("COURSIER_OPTS", "-Dscala-cli.config="+filepath.Join(dir, "cli.json"))
	s = read("bazel", nil)
	if r, _ := s.route(central, ""); r.http == nil || r.http.proxy.Host != "cli-proxy.example.com:3128" {
		t.Errorf("bazel: -Dscala-cli.config in COURSIER_OPTS not used: %+v", r)
	}
}

// A coursier mirror whose from is a repository URL with a token in its
// query still stands in for that repository once extract.MoveUserinfo has
// taken the token out of the model's URL, and the token does not go to the
// mirror (#46).
func TestCoursierMirrorOfURLWithQueryCredential(t *testing.T) {
	for _, tree := range []bool{false, true} {
		m := coursierMirror{from: []string{"https://repo.example/m2?token=SECRETTOK&x=1"}, to: "https://mirror.example/m2", tree: tree}
		p := model.Project{Modules: []model.Module{{Repositories: []model.Repository{{ID: "corp", URL: "https://repo.example/m2?token=SECRETTOK&x=1"}}}}}
		extract.MoveUserinfo(&p)
		s := settings{coursierMirrors: []coursierMirror{m}, build: p.Build.Credentials}
		got, err := s.mirrored(p.Modules[0].Repositories[0])
		if err != nil || got.URL != "https://mirror.example/m2" {
			t.Errorf("tree %v: got %+v, %v; want the mirror", tree, got, err)
		}
	}
}

// A mirror of the bare URL does not mirror a declaration that adds
// credential parameters to it: coursier compares the URL as written (#46).
// The same holds for the settings.xml mirrors coursier reads.
func TestCoursierMirrorOfBareURLLeavesQueryDeclaration(t *testing.T) {
	p := model.Project{Modules: []model.Module{{Repositories: []model.Repository{{ID: "corp", URL: "https://repo.example/m2?token=SECRETTOK"}}}}}
	extract.MoveUserinfo(&p)
	r := p.Modules[0].Repositories[0]
	for _, s := range []settings{
		{coursierMirrors: []coursierMirror{{from: []string{"https://repo.example/m2"}, to: "https://mirror.example/m2"}}, build: p.Build.Credentials},
		{coursierMirrors: []coursierMirror{{from: []string{"https://repo.example/m2"}, to: "https://mirror.example/m2", tree: true}}, build: p.Build.Credentials},
		{mirrorMode: coursierMirrors, Mirrors: []mirror{{ID: "m", URL: "https://mirror.example/m2", MirrorOf: "https://repo.example/m2"}}, build: p.Build.Credentials},
	} {
		if got, err := s.mirrored(r); err != nil || got.URL != r.URL {
			t.Errorf("%+v: got %+v, %v; want the repository itself", s.coursierMirrors, got, err)
		}
	}
	// The settings.xml mirror of the URL as written replaces it.
	s := settings{mirrorMode: coursierMirrors, Mirrors: []mirror{{ID: "m", URL: "https://mirror.example/m2", MirrorOf: "https://repo.example/m2?token=SECRETTOK"}}, build: p.Build.Credentials}
	if got, err := s.mirrored(r); err != nil || got.URL != "https://mirror.example/m2" {
		t.Errorf("settings.xml mirror of the written URL: got %+v, %v", got, err)
	}
	// A declaration without a query is mirrored as before.
	bare := model.Repository{ID: "corp", URL: "https://repo.example/m2"}
	s = settings{coursierMirrors: []coursierMirror{{from: []string{"https://repo.example/m2"}, to: "https://mirror.example/m2"}}, build: p.Build.Credentials}
	if got, _ := s.mirrored(bare); got.URL != "https://mirror.example/m2" {
		t.Errorf("bare declaration: %+v", got)
	}
}
