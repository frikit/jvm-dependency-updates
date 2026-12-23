package metadata

import (
	"cmp"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMavenSettingsFiles(t *testing.T) {
	noMvn := func(string) (string, error) { return "", errors.New("not found") }
	type want struct{ global, user string }
	cases := []struct {
		name    string
		maven   bool
		version string            // of the Maven that runs the build
		files   map[string]string // under the build directory
		home    map[string]string // under the home directory
		env     map[string]string
		mvn     string // mvn on PATH, under the home directory
		want    want   // paths: "build:" or "home:" prefixed, slash-separated
	}{
		{name: "not a Maven build ignores maven.config", maven: false,
			files: map[string]string{".mvn/maven.config": "-s other.xml\n"},
			want:  want{user: "home:.m2/settings.xml"}},
		{name: "default", maven: true,
			want: want{user: "home:.m2/settings.xml"}},
		{name: "-s on its own line", maven: true,
			files: map[string]string{".mvn/maven.config": "-B\n-s\n.mvn/settings.xml\n"},
			want:  want{user: "build:.mvn/settings.xml"}},
		{name: "before 3.9: -s and value on one line, -gs", maven: true, version: "3.8.8",
			files: map[string]string{".mvn/maven.config": "-s .mvn/settings.xml -gs conf/global.xml\n"},
			want:  want{user: "build:.mvn/settings.xml", global: "build:conf/global.xml"}},
		// Maven 3.10.3 reads the line as -s with the value
		// " .mvn/settings.xml -gs conf/global.xml", which does not exist.
		{name: "3.9+: -s and value on one line is one argument", maven: true, version: "3.10.3",
			files: map[string]string{".mvn/maven.config": "-s .mvn/settings.xml -gs conf/global.xml\n"},
			want:  want{user: "build: .mvn/settings.xml -gs conf/global.xml"}},
		{name: "unknown version: one argument per line", maven: true,
			files: map[string]string{".mvn/maven.config": "-s ci.xml\n"},
			want:  want{user: "build: ci.xml"}},
		{name: "3.9+: -gs and value on one line is not an option", maven: true, version: "3.9.9",
			files: map[string]string{".mvn/maven.config": "-gs g.xml\n"},
			want:  want{user: "home:.m2/settings.xml"}},
		{name: "attached and = values", maven: true, version: "3.10.3",
			files: map[string]string{".mvn/maven.config": "-sci.xml\n-gs=g.xml\n"},
			want:  want{user: "build:ci.xml", global: "build:g.xml"}},
		{name: "before 3.9: wrapper version", maven: true, version: "3.8.8",
			files: map[string]string{".mvn/maven.config": "-s ci.xml\n"},
			want:  want{user: "build:ci.xml"}},
		{name: "long options with =", maven: true,
			files: map[string]string{".mvn/maven.config": "--settings=${maven.multiModuleProjectDirectory}/ci.xml\n--global-settings=g.xml\n"},
			want:  want{user: "build:ci.xml", global: "build:g.xml"}},
		{name: "MAVEN_ARGS after maven.config wins", maven: true,
			files: map[string]string{".mvn/maven.config": "-s a.xml\n"},
			env:   map[string]string{"MAVEN_ARGS": "-B --settings b.xml"},
			want:  want{user: "build:b.xml"}},
		{name: "user.home in the path", maven: true,
			files: map[string]string{".mvn/maven.config": "-s\n${user.home}/work.xml\n"},
			want:  want{user: "home:work.xml"}},
		// Maven 3.9.2 and later expand ${...} in option values, earlier ones
		// take them as written, relative to the build (checked with Maven
		// 3.8.8, 3.9.0, 3.9.9 and 3.10.3) (#70).
		{name: "3.9.2: user.home expanded", maven: true, version: "3.9.2",
			files: map[string]string{".mvn/maven.config": "-s\n${user.home}/work.xml\n"},
			want:  want{user: "home:work.xml"}},
		{name: "3.9.1: user.home as written", maven: true, version: "3.9.1",
			files: map[string]string{".mvn/maven.config": "-s\n${user.home}/work.xml\n"},
			want:  want{user: "build:${user.home}/work.xml"}},
		{name: "3.9.0: MAVEN_ARGS as written", maven: true, version: "3.9.0",
			env:  map[string]string{"MAVEN_ARGS": "-gs ${maven.multiModuleProjectDirectory}/g.xml --settings=${session.rootDirectory}/s.xml"},
			want: want{user: "build:${session.rootDirectory}/s.xml", global: "build:${maven.multiModuleProjectDirectory}/g.xml"}},
		{name: "3.10.3: MAVEN_ARGS expanded", maven: true, version: "3.10.3",
			files: map[string]string{".mvn/jvm.config": ""},
			env:   map[string]string{"MAVEN_ARGS": "-gs ${maven.multiModuleProjectDirectory}/g.xml --settings=${user.home}/s.xml"},
			want:  want{user: "home:s.xml", global: "build:g.xml"}},
		// The mvn script of Maven 3.10.1 and later parses quotes in
		// MAVEN_ARGS; 3.10.0's keeps them (#70), and Maven 3's
		// CleanArgument then joins a word that starts with a quote and the
		// words after it, up to one that starts with a quote: the closing
		// quote stays, and the command line after MAVEN_ARGS goes on the
		// value too (observed with Maven 3.9.9) (#97).
		{name: "3.10.1: quoted MAVEN_ARGS", maven: true, version: "3.10.1",
			env:  map[string]string{"MAVEN_ARGS": `-s "a b/s.xml" -gs 'c d.xml'`},
			want: want{user: "build:a b/s.xml", global: "build:c d.xml"}},
		{name: "3.10.0: quotes kept", maven: true, version: "3.10.0",
			env:  map[string]string{"MAVEN_ARGS": `-s "a b/s.xml"`},
			want: want{user: `build:a b/s.xml"`}},
		{name: "3.9.9: a quoted word", maven: true, version: "3.9.9",
			env:  map[string]string{"MAVEN_ARGS": `-s "s.xml" -gs "g.xml"`},
			want: want{user: "build:s.xml", global: "build:g.xml"}},
		{name: "4.0.0-rc-7: quotes kept", maven: true, version: "4.0.0-rc-7",
			env:  map[string]string{"MAVEN_ARGS": `-s "a b/s.xml"`},
			want: want{user: `build:"a`}},
		// Maven 4's script expands file name patterns in MAVEN_ARGS, and
		// 4.0.0-rc-4 and rc-5 run it through eval: quotes and $NAME as on a
		// command line (observed with the scripts of rc-3, rc-5 and rc-7)
		// (#115).
		{name: "4.0.0-rc-7: a pattern", maven: true, version: "4.0.0-rc-7",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s conf/c*.xml`},
			want:  want{user: "build:conf/ci.xml"}},
		{name: "4.0.0-rc-3: a pattern", maven: true, version: "4.0.0-rc-3",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s conf/c?.xml`},
			want:  want{user: "build:conf/ci.xml"}},
		{name: "4.0.0-rc-5: eval", maven: true, version: "4.0.0-rc-5",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s "a b/s.xml" -gs $G\x.xml`, "G": "g"},
			want:  want{user: "build:a b/s.xml", global: "build:gx.xml"}},
		{name: "4.0.0-rc-4: eval, a pattern and a variable that splits", maven: true, version: "4.0.0-rc-4",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `$OPTS conf/*.xml`, "OPTS": "-B -s"},
			want:  want{user: "build:conf/ci.xml"}},
		// Under the eval, only unquoted *, ? and [ make a pattern, also in a
		// word with quotes, and an expansion in double quotes is not one
		// (observed with the scripts of rc-4 and rc-5) (#132).
		{name: "4.0.0-rc-5: eval, a pattern after a quoted part", maven: true, version: "4.0.0-rc-5",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s "$D"/c*.xml`, "D": "conf"},
			want:  want{user: "build:conf/ci.xml"}},
		{name: "4.0.0-rc-4: eval, a quoted folder with a bracket", maven: true, version: "4.0.0-rc-4",
			files: map[string]string{"a[1]/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s "a[1]"/*.xml`},
			want:  want{user: "build:a[1]/ci.xml"}},
		{name: "4.0.0-rc-5: eval, a quoted star", maven: true, version: "4.0.0-rc-5",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s conf/"c*".xml`},
			want:  want{user: "build:conf/c*.xml"}},
		{name: "4.0.0-rc-5: eval, a pattern in a quoted variable", maven: true, version: "4.0.0-rc-5",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s "$P"`, "P": "conf/c*.xml"},
			want:  want{user: "build:conf/c*.xml"}},
		{name: "4.0.0-rc-5: eval, a pattern in a variable", maven: true, version: "4.0.0-rc-5",
			files: map[string]string{"conf/ci.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s $P`, "P": "conf/c*.xml"},
			want:  want{user: "build:conf/ci.xml"}},
		// sh negates a class with [!...] (observed with the scripts of
		// 3.9.9, rc-4 and rc-5) (#132).
		{name: "4.0.0-rc-5: eval, a negated class", maven: true, version: "4.0.0-rc-5",
			files: map[string]string{"conf/a.xml": "<settings/>", "conf/b.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s "$D"/[!a]*.xml`, "D": "conf"},
			want:  want{user: "build:conf/b.xml"}},
		{name: "3.9.9: a negated class", maven: true, version: "3.9.9",
			files: map[string]string{"conf/a.xml": "<settings/>", "conf/b.xml": "<settings/>"},
			env:   map[string]string{"MAVEN_ARGS": `-s conf/[!a]*.xml`},
			want:  want{user: "build:conf/b.xml"}},
		{name: "comments and other options", maven: true,
			files: map[string]string{".mvn/maven.config": "# -s nope.xml\n-Drevision=1.0\n-ntp\n"},
			want:  want{user: "home:.m2/settings.xml"}},
		{name: "wrapper 3.3 layout", maven: true,
			files: map[string]string{
				"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip\n"},
			home: map[string]string{".m2/wrapper/dists/apache-maven-3.9.9/abc123/conf/settings.xml": "<settings/>"},
			want: want{user: "home:.m2/settings.xml", global: "home:.m2/wrapper/dists/apache-maven-3.9.9/abc123/conf/settings.xml"}},
		{name: "older wrapper layout", maven: true,
			files: map[string]string{
				"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.8.8/apache-maven-3.8.8-bin.zip\n"},
			home: map[string]string{".m2/wrapper/dists/apache-maven-3.8.8-bin/h1/apache-maven-3.8.8/conf/settings.xml": "<settings/>"},
			want: want{user: "home:.m2/settings.xml", global: "home:.m2/wrapper/dists/apache-maven-3.8.8-bin/h1/apache-maven-3.8.8/conf/settings.xml"}},
		// A cache whose path holds [ was read as a pattern, which failed:
		// no global settings (#149).
		{name: "wrapper 3.3 layout, MAVEN_USER_HOME with [", maven: true,
			files: map[string]string{
				"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip\n"},
			home: map[string]string{"m2[x/wrapper/dists/apache-maven-3.9.9/abc123/conf/settings.xml": "<settings/>"},
			env:  map[string]string{"MAVEN_USER_HOME": "home:m2[x"},
			want: want{user: "home:.m2/settings.xml", global: "home:m2[x/wrapper/dists/apache-maven-3.9.9/abc123/conf/settings.xml"}},
		{name: "older wrapper layout, MAVEN_USER_HOME with [", maven: true,
			files: map[string]string{
				"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.8.8/apache-maven-3.8.8-bin.zip\n"},
			home: map[string]string{"m2[x/wrapper/dists/apache-maven-3.8.8-bin/h1/apache-maven-3.8.8/conf/settings.xml": "<settings/>"},
			env:  map[string]string{"MAVEN_USER_HOME": "home:m2[x"},
			want: want{user: "home:.m2/settings.xml", global: "home:m2[x/wrapper/dists/apache-maven-3.8.8-bin/h1/apache-maven-3.8.8/conf/settings.xml"}},
		{name: "mvn on PATH, Homebrew layout", maven: true,
			home: map[string]string{"maven/bin/mvn": "", "maven/libexec/conf/settings.xml": "<settings/>"},
			mvn:  "maven/bin/mvn",
			want: want{user: "home:.m2/settings.xml", global: "home:maven/libexec/conf/settings.xml"}},
		{name: "mvn on PATH", maven: true,
			home: map[string]string{"maven/bin/mvn": "", "maven/conf/settings.xml": "<settings/>"},
			mvn:  "maven/bin/mvn",
			want: want{user: "home:.m2/settings.xml", global: "home:maven/conf/settings.xml"}},
		{name: "MAVEN_HOME", maven: true,
			home: map[string]string{"m/conf/settings.xml": "<settings/>"},
			env:  map[string]string{"MAVEN_HOME": "home:m"},
			want: want{user: "home:.m2/settings.xml", global: "home:m/conf/settings.xml"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			// mvn on PATH is followed through symlinks (macOS: /var -> /private/var).
			if real, err := filepath.EvalSymlinks(home); err == nil {
				home = real
			}
			writeFiles(t, dir, tc.files)
			writeFiles(t, home, tc.home)
			resolve := func(p string) string {
				switch {
				case p == "":
					return ""
				case len(p) > 5 && p[:5] == "home:":
					return filepath.Join(home, filepath.FromSlash(p[5:]))
				case len(p) > 6 && p[:6] == "build:":
					return filepath.Join(dir, filepath.FromSlash(p[6:]))
				}
				return p
			}
			env := mavenEnv{
				getenv:   func(k string) string { return resolve(tc.env[k]) },
				lookPath: noMvn,
				version:  tc.version,
			}
			if tc.mvn != "" {
				env.lookPath = func(string) (string, error) { return resolve("home:" + tc.mvn), nil }
			}
			got := mavenSettingsFiles(tc.maven, dir, home, env)
			if got.user != resolve(tc.want.user) || got.global != resolve(tc.want.global) {
				t.Errorf("got user %q global %q, want user %q global %q", got.user, got.global, resolve(tc.want.user), resolve(tc.want.global))
			}
			if got.userDefault != (tc.want.user == "home:.m2/settings.xml") {
				t.Errorf("userDefault = %v", got.userDefault)
			}
		})
	}
}

// A JAR-based wrapper's mvnw puts $MAVEN_CONFIG on Maven's command line
// split at white space, quotes kept, whatever the Maven version; Maven 3.9.2
// and later then expand ${user.home} (checked with Maven 3.2.5 and 3.9.9
// under maven-wrapper 3.3.2), and jvmup passes nothing again (#70). Maven
// 3's CleanArgument joins a quoted value (observed with Maven 3.9.9 under
// that wrapper) (#97).
func TestJARWrapperMavenConfig(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	for _, tc := range []struct{ version, value, user string }{
		{"3.10.3", `-s "a b.xml"`, filepath.Join(dir, `a b.xml"`)},
		{"3.9.9", "-s ${user.home}/w.xml", filepath.Join(home, "w.xml")},
		{"3.2.5", "-s ${user.home}/w.xml", filepath.Join(dir, "${user.home}", "w.xml")},
	} {
		env := mavenEnv{config: true, goos: "linux", version: tc.version, lookPath: func(string) (string, error) { return "", errors.New("none") },
			getenv: func(k string) string {
				return map[string]string{"MAVEN_CONFIG": tc.value, "MAVEN_ARGS": "-s other.xml"}[k]
			}}
		f := mavenSettingsFiles(true, dir, home, env)
		if f.user != tc.user || f.userFrom != fromConfigEnv || f.args != nil || f.rest != "" {
			t.Errorf("%s %q: %+v, want user %q", tc.version, tc.value, f, tc.user)
		}
	}
}

// A JAR-based wrapper's mvnw reads .mvn/jvm.config itself for every Maven
// version, and replaces no ${MAVEN_PROJECTBASEDIR} in it; Maven's mvn script
// reads it from Maven 3.3.1, and replaces it from 3.10.0 (checked with Maven
// 3.2.5 and 3.9.9 under maven-wrapper 3.3.2, and Maven 3.3.9, 3.9.9, 3.10.0
// and 3.10.3's mvn) (#70).
func TestJARWrapperJVMConfig(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Dsettings.security=${MAVEN_PROJECTBASEDIR}/sec.xml\n-DsocksProxyHost=socks.example\n-Dbase=$MAVEN_PROJECTBASEDIR/x"})
	none := func(string) string { return "" }
	for _, tc := range []struct {
		version   string
		config    bool
		base, sec string // "" when jvm.config is not read
	}{
		{"3.2.5", true, "$MAVEN_PROJECTBASEDIR/x", "${MAVEN_PROJECTBASEDIR}/sec.xml"},
		{"3.9.9", true, "$MAVEN_PROJECTBASEDIR/x", "${MAVEN_PROJECTBASEDIR}/sec.xml"},
		{"3.2.5", false, "", ""},
		{"3.9.9", false, "$MAVEN_PROJECTBASEDIR/x", "${MAVEN_PROJECTBASEDIR}/sec.xml"},
		{"3.10.0", false, dir + "/x", dir + "/sec.xml"},
		{"", false, dir + "/x", dir + "/sec.xml"},
	} {
		env := mavenEnv{config: tc.config, goos: "linux", version: tc.version, getenv: none}
		inv := readMavenInvocation(dir, env)
		if inv.JVMProperties["base"] != tc.base {
			t.Errorf("%s wrapper %v: invocation %q", tc.version, tc.config, inv.JVMProperties)
		}
		sec := mavenSecurityFile(true, dir, "/home/me", env)
		if want := cmp.Or(tc.sec, filepath.Join("/home/me", ".m2", "settings-security.xml")); sec != want {
			t.Errorf("%s wrapper %v: security file %q, want %q", tc.version, tc.config, sec, want)
		}
		props := mavenJVMProperties(dir, env)
		if got := props["socksProxyHost"]; (got.value != "") != (tc.base != "") || got.value != "" && got.source != ".mvn/jvm.config" {
			t.Errorf("%s wrapper %v: JVM properties %q", tc.version, tc.config, props)
		}
	}
}

// A wrapper distribution folder that cannot be listed is not taken as
// missing: the folder Maven Wrapper 3.3 unpacks to, named by the hash of
// distributionUrl (3477a4f1 for 3.9.9 from Maven Central, as the wrapper
// names it), is looked for by name (#149).
func TestWrapperGlobalSettingsUnlistedFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the user cannot list")
	}
	if got := wrapperHashes("https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip"); !slices.Equal(got, []string{"3477a4f1"}) {
		t.Errorf("hash %v", got)
	}
	if got := wrapperHashes("https://repo.example/é.zip"); len(got) != 2 {
		t.Errorf("not ASCII: %v", got)
	}
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip\n"})
	dists := filepath.Join(home, ".m2", "wrapper", "dists")
	// The JAR-based wrapper unpacks to apache-maven-3.9.9-bin/<hash>/apache-maven-3.9.9,
	// the hash java.net.URI's of the URL as java.util.Properties reads it
	// (33b4b2b4); the only-script mvnw to apache-maven-3.9.9/<hash>, the
	// hash that of the line as written, https\\://… (e2b92a57). Checked with
	// maven-wrapper 3.3.2: each runs the distribution in its own folder
	// only; before, jvmup looked for 3477a4f1, which neither uses (#179).
	for _, tc := range []struct {
		config            bool
		dist, inner, hash string
		others            []string
	}{
		{true, "apache-maven-3.9.9-bin", "apache-maven-3.9.9", "33b4b2b4", []string{"e2b92a57", "3477a4f1"}},
		{false, "apache-maven-3.9.9", "", "e2b92a57", []string{"33b4b2b4", "3477a4f1"}},
	} {
		folder := filepath.Join(dists, tc.dist)
		t.Cleanup(func() { os.Chmod(folder, 0o755) })
		env := mavenEnv{getenv: func(string) string { return "" }, goos: "linux", config: tc.config}
		for _, h := range append([]string{tc.hash}, tc.others...) {
			os.Chmod(folder, 0o755)
			os.RemoveAll(folder)
			conf := filepath.Join(folder, h, tc.inner, "conf", "settings.xml")
			writeFiles(t, "/", map[string]string{strings.TrimPrefix(filepath.ToSlash(conf), "/"): "<settings/>"})
			if err := os.Chmod(folder, 0o100); err != nil {
				t.Fatal(err)
			}
			want := ""
			if h == tc.hash {
				want = conf
			}
			if got := wrapperGlobalSettings(dir, "", home, env); got != want {
				t.Errorf("JAR-based %v, folder %s: got %q, want %q", tc.config, h, got, want)
			}
		}
	}
}

// When the folder can be listed, the folder the wrapper itself unpacks to
// is taken before the others of the same distribution (#179).
func TestWrapperGlobalSettingsOwnFolderFirst(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip\n"})
	writeFiles(t, home, map[string]string{
		".m2/wrapper/dists/apache-maven-3.9.9/3477a4f1/conf/settings.xml":                        "<settings/>",
		".m2/wrapper/dists/apache-maven-3.9.9/e2b92a57/conf/settings.xml":                        "<settings/>",
		".m2/wrapper/dists/apache-maven-3.9.9-bin/00000000/apache-maven-3.9.9/conf/settings.xml": "<settings/>",
		".m2/wrapper/dists/apache-maven-3.9.9-bin/33b4b2b4/apache-maven-3.9.9/conf/settings.xml": "<settings/>",
	})
	dists := filepath.Join(home, ".m2", "wrapper", "dists")
	jar := filepath.Join(dists, "apache-maven-3.9.9-bin", "33b4b2b4", "apache-maven-3.9.9", "conf", "settings.xml")
	script := filepath.Join(dists, "apache-maven-3.9.9", "e2b92a57", "conf", "settings.xml")
	for config, want := range map[bool]string{true: jar, false: script} {
		env := mavenEnv{getenv: func(string) string { return "" }, goos: "linux", config: config}
		if got := wrapperGlobalSettings(dir, "", home, env); got != want {
			t.Errorf("JAR-based %v: got %q, want %q", config, got, want)
		}
	}
	// Without a line feed after it, the script-only mvnw does not read the
	// line, and stops; the JAR-based wrapper reads it.
	writeFiles(t, dir, map[string]string{".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip"})
	for config, want := range map[bool]string{true: jar, false: ""} {
		env := mavenEnv{getenv: func(string) string { return "" }, goos: "linux", config: config}
		if got := wrapperGlobalSettings(dir, "", home, env); got != want {
			t.Errorf("no line feed, JAR-based %v: got %q, want %q", config, got, want)
		}
		// The warning says why none is read.
		if w := wrapperUnlistedWarning(dir, home, env); (w != "") != !config || !config && !strings.Contains(w, "reads no distributionUrl line") {
			t.Errorf("no line feed, JAR-based %v: warning %q", config, w)
		}
	}
}

// The only-script mvnw reads distributionUrl with IFS="=" read -r: the key
// as written, the rest of the line with every white space taken out, no
// escape taken out, the last line winning, and no last line without a line
// feed (checked with maven-wrapper 3.3.2) (#179).
func TestShellDistributionURL(t *testing.T) {
	for in, want := range map[string]string{
		"distributionUrl=https\\://h/a-bin.zip\n":                            "https\\://h/a-bin.zip",
		"distributionUrl= https://h/ a-bin.zip \r\n":                         "https://h/a-bin.zip",
		"distributionUrl=https://h/a=b-bin.zip\n":                            "https://h/a=b-bin.zip",
		"distributionUrl=https://h/1.zip\ndistributionUrl=https://h/2.zip\n": "https://h/2.zip",
		"distributionUrl = https://h/a-bin.zip\n":                            "",
		"distributionUrl:https://h/a-bin.zip\n":                              "",
		"distributionUrl=https://h/a-bin.zip":                                "",
		"distributionUrl=https://h/\\\n  a-bin.zip\n":                        "https://h/\\",
	} {
		if got := shellDistributionURL([]byte(in)); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// A wrapper distribution folder that cannot be listed, of which no folder
// named by the hash of distributionUrl holds conf/settings.xml, gives a
// warning: jvmup reads no global settings, while Maven reads those of the
// distribution it runs (#159). Before, there was none. There is none when
// the folder is found by its hash, when the folders do not exist (the
// wrapper has not downloaded it), when the build names its Maven
// installation, or when Maven's effective settings replace the files.
func TestWrapperUnlistedFolderWarns(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the user cannot list")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MAVEN_USER_HOME", "")
	t.Setenv("MAVEN_ARGS", "")
	const url = "https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip"
	build := func(t *testing.T, cached string) (dir, home, folder string) {
		dir, home = t.TempDir(), t.TempDir()
		writeFiles(t, dir, map[string]string{"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=" + url + "\n"})
		folder = filepath.Join(home, ".m2", "wrapper", "dists", "apache-maven-3.9.9")
		if cached == "" {
			return dir, home, folder
		}
		writeFiles(t, home, map[string]string{".m2/wrapper/dists/apache-maven-3.9.9/" + cached + "/conf/settings.xml": "<settings/>"})
		if err := os.Chmod(folder, 0o100); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(folder, 0o755) })
		return dir, home, folder
	}
	warned := func(s settings, folder string) bool {
		return slices.ContainsFunc(s.warnings, func(w string) bool {
			return strings.Contains(w, folder) && strings.Contains(w, "cannot be listed")
		})
	}
	// A folder other than the hash's, which the wrapper of another URL
	// unpacked to.
	dir, home, folder := build(t, "0other0")
	s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
	if err != nil || !warned(s, folder) {
		t.Errorf("unlisted: %q, %v", s.warnings, err)
	}
	if len(s.warnings) != 1 {
		t.Errorf("warnings %q", s.warnings)
	}
	inst := t.TempDir()
	writeFiles(t, inst, map[string]string{"conf/settings.xml": "<settings/>"})
	for name, opts := range map[string]Options{
		"Maven home": {HomeDir: home, Tool: "maven", ProjectDir: dir, Build: &model.BuildConfig{MavenHome: inst}},
		"effective":  {HomeDir: home, Tool: "maven", ProjectDir: dir, Build: &model.BuildConfig{MavenSettings: []byte("<settings/>")}},
		"gradle":     {HomeDir: home, Tool: "gradle", ProjectDir: dir},
	} {
		if s, err := readSettings(opts); err != nil || warned(s, folder) {
			t.Errorf("%s: %q, %v", name, s.warnings, err)
		}
	}
	dir, home, folder = build(t, "3477a4f1")
	if s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir}); err != nil || warned(s, folder) {
		t.Errorf("by hash: %q, %v", s.warnings, err)
	}
	// A signed URL: the warning names the folder of the path's file name,
	// never the token in the query or the user information.
	dir, home, folder = build(t, "0other0")
	signed := "https\\://ci:Us3r-Pw-159@repo.example/maven/apache-maven-3.9.9-bin.zip?token=Tok3n-Valu3-159#Frag-159"
	writeFiles(t, dir, map[string]string{".mvn/wrapper/maven-wrapper.properties": "distributionUrl=" + signed + "\n"})
	s, err = readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
	if err != nil || !warned(s, folder) || slices.ContainsFunc([]string{"Tok3n", "Us3r", "Frag"}, func(v string) bool { return strings.Contains(strings.Join(s.warnings, " "), v) }) {
		t.Errorf("signed URL: %q, %v", s.warnings, err)
	}
	// The script takes the last dot off the whole last segment: a token
	// with one leaves a part in the folder's name.
	dir, home, _ = build(t, "0other0")
	dists := filepath.Join(home, ".m2", "wrapper", "dists")
	if err := os.Mkdir(filepath.Join(dists, "apache-maven-3.9.9-bin.zip?token=Tok3n"), 0); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.example/maven/apache-maven-3.9.9-bin.zip?token=Tok3n.Valu3\n"})
	s, err = readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
	if err != nil || !warned(s, dists) || strings.Contains(strings.Join(s.warnings, " "), "Tok3n") {
		t.Errorf("signed URL with a dot in its token: %q, %v", s.warnings, err)
	}
	dir, home, folder = build(t, "")
	if s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir}); err != nil || warned(s, folder) || len(s.warnings) != 0 {
		t.Errorf("not downloaded: %q, %v", s.warnings, err)
	}
	// A maven-wrapper.properties that cannot be read hides the
	// distribution as well.
	props := filepath.Join(dir, ".mvn", "wrapper", "maven-wrapper.properties")
	if err := os.Chmod(props, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(props, 0o644) })
	s, err = readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
	if err != nil || !slices.ContainsFunc(s.warnings, func(w string) bool { return strings.Contains(w, props) && strings.Contains(w, "cannot be read") }) {
		t.Errorf("unread properties: %q, %v", s.warnings, err)
	}
}

// A warning that hides the name of the wrapper's distribution folder names
// the folder it is in: the one of distributionPath, and the dists folder
// also when the query holds a backslash, which splits no name here (#187).
func TestWrapperUnlistedFolderHidden(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the user cannot list")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MAVEN_USER_HOME", "")
	t.Setenv("MAVEN_ARGS", "")
	const url = "distributionUrl=https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=a/"
	for _, tc := range []struct{ name, props, in string }{
		{"distributionPath", url + "Zq9secret\ndistributionBase=PROJECT\ndistributionPath=cache/d\n", "{project}/cache/d"},
		{"backslash", url + `Zq9secret\\b.x` + "\n", "{home}/.m2/wrapper/dists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			in := strings.NewReplacer("{project}", dir, "{home}", home).Replace(tc.in)
			writeFiles(t, dir, map[string]string{"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": tc.props})
			if err := os.MkdirAll(in, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(in, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(in, 0o755) })
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
			got := strings.Join(s.warnings, "\n")
			if err != nil || !strings.Contains(got, "distribution folder in "+in+" cannot be listed") || strings.Contains(got, "Zq9") {
				t.Errorf("warnings %q, %v; want the folder %s", got, err, in)
			}
		})
	}
}

// wrapperBuild writes a repository with a Maven wrapper at its root and a
// module without one, the wrapper's distribution (3.9.9, in the folder its
// hash names) in home's wrapper cache, and an installation inst whose
// bin/mvn stands for the mvn on PATH.
func wrapperBuild(t *testing.T) (root, module, home, inst, dist string) {
	t.Helper()
	root, home, inst = t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{
		".git/HEAD": "ref: refs/heads/main\n", "mvnw": "#!/bin/sh\n",
		".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip\n",
		"module/pom.xml":                        "<project/>",
	})
	writeFiles(t, home, map[string]string{".m2/wrapper/dists/apache-maven-3.9.9/3477a4f1/conf/settings.xml": "<settings/>"})
	writeFiles(t, inst, map[string]string{"bin/mvn": "#!/bin/sh\n", "conf/settings.xml": "<settings/>"})
	return root, filepath.Join(root, "module"), home, inst, filepath.Join(home, ".m2", "wrapper", "dists", "apache-maven-3.9.9", "3477a4f1", "conf", "settings.xml")
}

// A module whose Maven wrapper is in a parent folder, up to the repository
// root, reads the global settings of that wrapper's distribution, as
// ../mvnw does (checked with both types of maven-wrapper 3.3.2, run from
// the module: Maven reads conf/settings.xml of the distribution the
// parent's maven-wrapper.properties names), not those of the mvn on PATH
// (#169).
func TestWrapperGlobalSettingsInParentFolder(t *testing.T) {
	root, module, home, inst, dist := wrapperBuild(t)
	env := mavenEnv{getenv: func(string) string { return "" }, lookPath: func(string) (string, error) { return filepath.Join(inst, "bin", "mvn"), nil }}
	for _, dir := range []string{root, module} {
		if got := globalSettings(dir, home, env); got != dist {
			t.Errorf("%s: got %q, want %q", dir, got, dist)
		}
	}
	// Only the script the export runs on the host counts (mavenCommand):
	// mvnw, and mvnw.cmd on Windows. With only the other one, the mvn on
	// PATH runs the build, and its settings are read.
	real, err := filepath.EvalSymlinks(inst)
	if err != nil {
		t.Fatal(err)
	}
	onPath := filepath.Join(real, "conf", "settings.xml")
	if got := globalSettings(module, home, mavenEnv{getenv: env.getenv, lookPath: env.lookPath, goos: "windows"}); got != onPath {
		t.Errorf("windows, mvnw only: got %q, want %q", got, onPath)
	}
	if err := os.Rename(filepath.Join(root, "mvnw"), filepath.Join(root, "mvnw.cmd")); err != nil {
		t.Fatal(err)
	}
	if got := globalSettings(module, home, mavenEnv{getenv: env.getenv, lookPath: env.lookPath, goos: "windows"}); got != dist {
		t.Errorf("windows, mvnw.cmd: got %q, want %q", got, dist)
	}
	for _, goos := range []string{"linux", "darwin"} {
		if got := globalSettings(module, home, mavenEnv{getenv: env.getenv, lookPath: env.lookPath, goos: goos}); got != onPath {
			t.Errorf("%s, mvnw.cmd only: got %q, want %q", goos, got, onPath)
		}
	}
	if err := os.Rename(filepath.Join(root, "mvnw.cmd"), filepath.Join(root, "mvnw")); err != nil {
		t.Fatal(err)
	}
	// Outside a repository the parent folders are not looked at, as the
	// export does not run their wrapper.
	if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	if got, want := globalSettings(module, home, env), onPath; got != want {
		t.Errorf("no repository: got %q, want %q", got, want)
	}
}

// A Maven wrapper whose .mvn/wrapper folder cannot be searched, or whose
// maven-wrapper.properties cannot be read, stops (both types of
// maven-wrapper 3.3.2: "Permission denied", also run as ../mvnw from a
// module): the mvn on PATH does not run the build, so jvmup reads no
// global settings and says why, as for a module of a parent's wrapper
// whose distribution folder cannot be listed (#169). Before, the failed
// look-up was taken as no wrapper, and the settings of the mvn on PATH
// were read without a word.
func TestWrapperUnsearchableFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the user cannot search")
	}
	root, module, home, inst, _ := wrapperBuild(t)
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_USER_HOME", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_SKIP_RC", "1")
	if err := os.Chmod(filepath.Join(inst, "bin", "mvn"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(inst, "bin"))
	folder := filepath.Join(root, ".mvn", "wrapper")
	props := filepath.Join(folder, "maven-wrapper.properties")
	t.Cleanup(func() {
		os.Chmod(folder, 0o755)
		os.Chmod(props, 0o644)
	})
	for _, chmod := range []struct {
		path string
		mode os.FileMode
	}{{folder, 0}, {props, 0}} {
		if err := os.Chmod(chmod.path, chmod.mode); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{root, module} {
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
			if err != nil || !slices.ContainsFunc(s.warnings, func(w string) bool { return strings.Contains(w, props) && strings.Contains(w, "cannot be read") }) {
				t.Errorf("%s with %s at %o: %q, %v", dir, chmod.path, chmod.mode, s.warnings, err)
			}
			if f := mavenSettingsFiles(true, dir, home, defaultMavenEnv.forBuild(dir, MavenLauncher{})); f.global != "" {
				t.Errorf("%s with %s at %o: global %q", dir, chmod.path, chmod.mode, f.global)
			}
		}
		os.Chmod(folder, 0o755)
		os.Chmod(props, 0o644)
	}
	// A module of the parent's wrapper whose distribution folder cannot be
	// listed gets the warning of #159 too.
	dists := filepath.Join(home, ".m2", "wrapper", "dists", "apache-maven-3.9.9")
	if err := os.Rename(filepath.Join(dists, "3477a4f1"), filepath.Join(dists, "0other0")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dists, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dists, 0o755) })
	s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: module})
	if err != nil || !slices.ContainsFunc(s.warnings, func(w string) bool { return strings.Contains(w, dists) && strings.Contains(w, "cannot be listed") }) {
		t.Errorf("module, unlisted folder: %q, %v", s.warnings, err)
	}
}

// The Maven version in the model (Options.ToolVersion) decides how jvmup
// reads .mvn/maven.config, as that Maven reads it (#17): with Maven 3.10.3
// the line "-s ci.xml" names the file " ci.xml", which does not exist, and
// the build and jvmup fail alike; Maven 3.8.8 reads ci.xml.
func TestMavenConfigFollowsToolVersion(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mvn/maven.config": "-s ci.xml\n",
		"ci.xml":            `<settings><servers><server><id>corp</id><username>ci</username><password>p1</password></server></servers></settings>`,
	})
	for _, v := range []string{"3.8.8", "3.8.1"} {
		s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: v, ProjectDir: dir})
		if err != nil || len(s.Servers) != 1 || s.Servers[0].Username != "ci" {
			t.Errorf("%s: got %+v, %v", v, s.Servers, err)
		}
	}
	for _, v := range []string{"", "3.9.0", "3.10.3", "4.0.0"} {
		_, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: v, ProjectDir: dir})
		if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, " ci.xml")) {
			t.Errorf("%q: got %v", v, err)
		}
	}
}

// The user settings win over the global settings, entry by entry, and a
// server from a file named with -s says so in its source.
func TestGlobalAndUserSettings(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	global := filepath.Join(dir, "global.xml")
	writeFiles(t, dir, map[string]string{
		".mvn/maven.config": "-s\nci.xml\n-gs\nglobal.xml\n",
		"ci.xml": `<settings><servers><server><id>corp</id><username>ci</username><password>p1</password></server></servers>
<mirrors><mirror><id>m</id><mirrorOf>central</mirrorOf><url>https://user.example/</url></mirror></mirrors></settings>`,
		"global.xml": `<settings><servers>
<server><id>corp</id><username>global</username><password>p2</password></server>
<server><id>other</id><username>g</username><password>p3</password></server></servers>
<mirrors><mirror><id>m</id><mirrorOf>*</mirrorOf><url>https://global.example/</url></mirror>
<mirror><id>g</id><mirrorOf>gradle</mirrorOf><url>https://g.example/</url></mirror></mirrors></settings>`,
	})
	// Ignored because of -s.
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>home</username><password>x</password></server></servers></settings>`})
	s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]server{}
	for _, v := range s.Servers {
		byID[v.ID] = v
	}
	if byID["corp"].Username != "ci" || byID["other"].Username != "g" || byID["other"].file != global {
		t.Errorf("servers = %+v", s.Servers)
	}
	if len(s.Mirrors) != 2 || s.Mirrors[0].URL != "https://user.example/" || s.Mirrors[1].ID != "g" {
		t.Errorf("mirrors = %+v", s.Mirrors)
	}
	u, err := url.Parse("https://repo.example/")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.credentials("corp", u, true)
	if want := "settings.xml server corp (" + filepath.Join(dir, "ci.xml") + ")"; c.source != want {
		t.Errorf("source = %q, want %q", c.source, want)
	}

	// A Gradle build still reads ~/.m2/settings.xml only.
	s, err = readSettings(Options{HomeDir: home, Tool: "gradle", ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Servers) != 1 || s.Servers[0].Username != "home" {
		t.Errorf("gradle servers = %+v", s.Servers)
	}

	// A file named with -s must exist, as in Maven.
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-s missing.xml\n"})
	if _, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir}); err == nil {
		t.Error("missing -s file: no error")
	}
}

// Maven 3.9 and later read .mvn/maven.config one option per line, the
// line as written; older versions split it at white space. MAVEN_ARGS and
// the JVM options are split as the mvn script splits them.
func TestReadMavenInvocation(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mvn/maven.config": "-Drevision=1.0.0 -Da=x\n# comment\n\n-Pci\r\n-Db=with space\n",
		".mvn/jvm.config":   "-Xmx1g -Dfrom.jvm=1 -Dboth=jvm -Dbase=${MAVEN_PROJECTBASEDIR}/x",
	})
	env := mavenEnv{goos: "linux", getenv: func(k string) string {
		return map[string]string{"MAVEN_ARGS": "-Dsha1=abc -P !slow", "MAVEN_OPTS": "-Dboth=opts -Dq='a b'"}[k]
	}}
	inv := readMavenInvocation(dir, env)
	if !slices.Equal(inv.Config, []string{"-Drevision=1.0.0 -Da=x", "-Pci", "-Db=with space"}) {
		t.Errorf("config %q", inv.Config)
	}
	if !slices.Equal(inv.Args, []string{"-Dsha1=abc", "-P", "!slow"}) {
		t.Errorf("args %q", inv.Args)
	}
	want := map[string]string{"from.jvm": "1", "both": "opts", "base": dir + "/x", "q": "a b"}
	if !maps.Equal(inv.JVMProperties, want) {
		t.Errorf("JVM properties %q", inv.JVMProperties)
	}
	// Maven 3.8.8 splits the whole file, comments too, and ignores MAVEN_ARGS.
	env.version = "3.8.8"
	if inv := readMavenInvocation(dir, env); !slices.Equal(inv.Config, []string{"-Drevision=1.0.0", "-Da=x", "#", "comment", "-Pci", "-Db=with", "space"}) || inv.Args != nil {
		t.Errorf("before 3.9: config %q, args %q", inv.Config, inv.Args)
	}
	// Maven 3.2.5 reads neither file (#23): only MAVEN_OPTS.
	env.version = "3.2.5"
	if inv := readMavenInvocation(dir, env); inv.Config != nil || inv.Args != nil || !maps.Equal(inv.JVMProperties, map[string]string{"both": "opts", "q": "a b"}) {
		t.Errorf("Maven 3.2.5: %+v", inv)
	}
	if inv := readMavenInvocation(t.TempDir(), mavenEnv{getenv: func(string) string { return "" }}); inv.Config != nil || inv.Args != nil || len(inv.JVMProperties) != 0 {
		t.Errorf("empty: %+v", inv)
	}
}

// In a module of a reactor, Maven reads the .mvn of the nearest folder
// above that has one, MAVEN_BASEDIR's in Maven 3 (checked with Maven 3.8.8,
// 3.9.16, 3.10.3 and 4.0.0-rc-7 run in a module, #155).
func TestMavenBaseDir(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	writeFiles(t, root, map[string]string{
		".mvn/maven.config": "-Drevision=root\n-s\n${maven.multiModuleProjectDirectory}/ci.xml\n",
		".mvn/jvm.config":   "-Dbase=${MAVEN_PROJECTBASEDIR}/x -Dsettings.security=${MAVEN_PROJECTBASEDIR}/sec.xml",
		"a/b/pom.xml":       "<project/>",
		"own/.mvn/x":        "",
		"file/.mvn":         "",
	})
	writeFiles(t, other, map[string]string{".mvn/maven.config": "-Drevision=other\n"})
	vars := map[string]string{}
	env := mavenEnv{goos: "linux", version: "3.10.3", getenv: func(k string) string { return vars[k] },
		lookPath: func(string) (string, error) { return "", errors.New("not found") }}
	module := filepath.Join(root, "a", "b")
	// A folder without a .mvn above it: outside the one of
	// testcache.MavenBase (TestMain).
	none := filepath.Join(filepath.Dir(filepath.Dir(os.TempDir())), "jvmup-none")
	for _, tc := range []struct {
		name, dir, goos, version, basedir, want string
	}{
		{"module", module, "linux", "3.10.3", "", root},
		{"root", root, "linux", "3.10.3", "", root},
		{"own .mvn", filepath.Join(root, "own"), "linux", "3.10.3", "", filepath.Join(root, "own")},
		{".mvn file", filepath.Join(root, "file"), "linux", "3.10.3", "", root},
		{".mvn file on Windows", filepath.Join(root, "file"), "windows", "3.10.3", "", filepath.Join(root, "file")},
		{"MAVEN_BASEDIR", module, "linux", "3.10.3", other, other},
		{"MAVEN_BASEDIR, version unknown", module, "linux", "", other, other},
		{"MAVEN_BASEDIR relative", root, "linux", "3.9.16", "own", filepath.Join(root, "own")},
		{"Maven 4 ignores MAVEN_BASEDIR", module, "linux", "4.0.0-rc-7", other, root},
		{"none", none, "linux", "3.10.3", "", none},
	} {
		vars["MAVEN_BASEDIR"] = tc.basedir
		env.goos, env.version = tc.goos, tc.version
		if got := env.baseDir(tc.dir); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if env.baseDir("") != "" || env.mvnFile("", "maven.config") != "" {
		t.Error("no folder")
	}
	vars["MAVEN_BASEDIR"] = ""
	env.goos, env.version = "linux", "3.10.3"
	inv := readMavenInvocation(module, env)
	if !slices.Equal(inv.Config, []string{"-Drevision=root", "-s", "${maven.multiModuleProjectDirectory}/ci.xml"}) ||
		inv.JVMProperties["base"] != root+"/x" {
		t.Errorf("module: %+v", inv)
	}
	if f := mavenSettingsFiles(true, module, t.TempDir(), env); f.user != filepath.Join(root, "ci.xml") || f.userFrom != fromConfig {
		t.Errorf("settings %+v", f)
	}
	if got := mavenSecurityFile(true, module, t.TempDir(), env); got != root+"/sec.xml" {
		t.Errorf("settings-security.xml %q", got)
	}
	if got := mavenResolverProperties(module, mavenEnv{goos: "linux", version: "3.10.3", getenv: func(string) string { return "" }}); len(got) != 0 {
		t.Errorf("resolver properties %v", got)
	}
	opts := Options{Tool: "maven", ProjectDir: module}
	if got := mavenPOMProperties(opts, env); got["revision"] != "root" {
		t.Errorf("POM properties %v", got)
	}
	if defined, user := mavenPOMDefines(opts, env); !defined["revision"] || !user["revision"] || !defined["base"] {
		t.Errorf("defines %v, user %v", defined, user)
	}
}

// The system properties Maven's JVM starts with come from JAVA_TOOL_OPTIONS
// and JDK_JAVA_OPTIONS too, below .mvn/jvm.config and MAVEN_OPTS; Java 8
// ignores JDK_JAVA_OPTIONS (#125).
func TestReadMavenInvocationJVMOptions(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Dboth=jvm"})
	vars := map[string]string{"JAVA_TOOL_OPTIONS": "-Dtool=1 -Dboth=tool -Djdk=tool", "JDK_JAVA_OPTIONS": "-Djdk=jdk -Dopts=jdk", "MAVEN_OPTS": "-Dopts=maven"}
	env := mavenEnv{goos: "linux", getenv: func(k string) string { return vars[k] }}
	want := map[string]string{"tool": "1", "both": "jvm", "jdk": "jdk", "opts": "maven"}
	if got := readMavenInvocation(dir, env).JVMProperties; !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	env.java = "1.8.0_402"
	want["jdk"] = "tool"
	if got := readMavenInvocation(dir, env).JVMProperties; !maps.Equal(got, want) {
		t.Errorf("Java 8: got %q, want %q", got, want)
	}
}

// When Maven's effective settings are not available, the global settings
// are those of the Maven that ran the build (Build.MavenHome, which the
// export takes from mvn -v and which --command decides), not those of the
// wrapper or of mvn on PATH; -gs still wins (#35).
func TestGlobalSettingsOfTheMavenThatRan(t *testing.T) {
	isolateMaven(t)
	server := func(user string) string {
		return `<settings><servers><server><id>corp</id><username>` + user + `</username><password>p</password></server></servers></settings>`
	}
	for _, tc := range []struct {
		name, mavenHome, mavenConfig string
		noConf                       bool
		want                         string // the user sent
	}{
		{name: "the wrapper's without a Maven home", want: "wrapper"},
		{name: "the Maven that ran", mavenHome: "other", want: "other"},
		{name: "-gs wins", mavenHome: "other", mavenConfig: "-gs\n${maven.multiModuleProjectDirectory}/global.xml\n", want: "gs"},
		{name: "a Maven without conf/settings.xml", mavenHome: "other", noConf: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Maven 3.9 sends a server's credentials after a 401 that asks
			// for Basic authentication (#175).
			s := newHeaderServer(t, func(h http.Header) bool { return tc.want == "" || h.Get("Authorization") != "" })
			home, dir, other := t.TempDir(), t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".m2/wrapper/dists/apache-maven-3.9.11/abc/conf/settings.xml": server("wrapper")})
			// Only the script the host runs counts (#169).
			mvnw := "mvnw"
			if runtime.GOOS == "windows" {
				mvnw = "mvnw.cmd"
			}
			writeFiles(t, dir, map[string]string{mvnw: "#!/bin/sh\n", "global.xml": server("gs"),
				".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.example/apache-maven-3.9.11-bin.zip\n"})
			if tc.mavenConfig != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.mavenConfig})
			}
			if !tc.noConf {
				writeFiles(t, other, map[string]string{"conf/settings.xml": server("other")})
			}
			opts := Options{HomeDir: home, Tool: "maven", ToolVersion: "3.9.11", ProjectDir: dir}
			if tc.mavenHome != "" {
				opts.Build = &model.BuildConfig{MavenHome: other}
			}
			if _, err := NewClient(opts).Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/m2"}, "g", "a"); err != nil {
				t.Fatal(err)
			}
			want := ""
			if tc.want != "" {
				want = "Basic " + base64.StdEncoding.EncodeToString([]byte(tc.want+":p"))
			}
			reqs := s.requests()
			if got := reqs[len(reqs)-1].Get("Authorization"); got != want {
				t.Errorf("Authorization %q, want %q (%s)", got, want, tc.want)
			}
		})
	}
}

// The mvnw of a JAR-based Maven wrapper (maven-wrapper 3.3.2, types bin and
// script) starts MavenWrapperMain with $MAVEN_CONFIG and its own
// arguments: Maven never sees MAVEN_ARGS, which only bin/mvn reads, and
// sees MAVEN_CONFIG whatever its version. The script-only mvnw runs the
// distribution's bin/mvn, which reads MAVEN_ARGS and not MAVEN_CONFIG
// (observed with Maven 3.9.11: -X names the user settings read) (#54).
func TestJARWrapperArgs(t *testing.T) {
	const jarMvnw = "#!/bin/sh\nWRAPPER_LAUNCHER=org.apache.maven.wrapper.MavenWrapperMain\nexec \"$JAVACMD\" $MAVEN_OPTS -classpath \"$MAVEN_PROJECTBASEDIR/.mvn/wrapper/maven-wrapper.jar\" ${WRAPPER_LAUNCHER} $MAVEN_CONFIG \"$@\"\n"
	const scriptMvnw = "#!/bin/sh\nexec \"$MAVEN_HOME/bin/$MVN_CMD\" \"$@\"\n"
	for _, tc := range []struct {
		name, mvnw, command, version string
		wantUser, wantFrom           string
		wantArgs                     []string
		wantInv                      []string
	}{
		{"JAR wrapper", jarMvnw, "", "3.9.11", "config.xml", "MAVEN_CONFIG", nil, []string{"-s", "config.xml", "-Dc=1"}},
		{"JAR wrapper, Maven before 3.9", jarMvnw, "", "3.8.8", "config.xml", "MAVEN_CONFIG", nil, []string{"-s", "config.xml", "-Dc=1"}},
		{"JAR wrapper named by --command", jarMvnw, "./mvnw", "3.9.11", "config.xml", "MAVEN_CONFIG", nil, []string{"-s", "config.xml", "-Dc=1"}},
		{"script-only wrapper", scriptMvnw, "", "3.9.11", "args.xml", "MAVEN_ARGS", []string{"-s", "args.xml"}, []string{"-s", "args.xml", "-Da=1"}},
		{"mvn, with a JAR wrapper in the build", jarMvnw, "mvn", "3.9.11", "args.xml", "MAVEN_ARGS", []string{"-s", "args.xml"}, []string{"-s", "args.xml", "-Da=1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			name := "mvnw"
			if runtime.GOOS == "windows" {
				name = "mvnw.cmd"
			}
			writeFiles(t, dir, map[string]string{name: tc.mvnw, ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.example/apache-maven-3.9.11-bin.zip\n"})
			vars := map[string]string{"MAVEN_ARGS": "-s args.xml -Da=1", "MAVEN_CONFIG": "-s config.xml -Dc=1"}
			command := tc.command
			if command == "./mvnw" && runtime.GOOS == "windows" {
				command = filepath.Join(dir, name)
			}
			env := mavenEnv{getenv: func(k string) string { return vars[k] }, lookPath: func(string) (string, error) { return "", errors.New("not found") }, goos: runtime.GOOS, version: tc.version}.
				forBuild(dir, MavenLauncher{Command: command})
			got := mavenSettingsFiles(true, dir, home, env)
			if got.user != filepath.Join(dir, tc.wantUser) || got.userFrom != tc.wantFrom || got.envArgs != tc.wantFrom {
				t.Errorf("user %q from %q (%q), want %q from %q", got.user, got.userFrom, got.envArgs, tc.wantUser, tc.wantFrom)
			}
			var want []string
			for i, a := range tc.wantArgs {
				if i%2 == 1 {
					a = filepath.Join(dir, a)
				}
				want = append(want, a)
			}
			if !slices.Equal(got.args, want) {
				t.Errorf("args passed %q, want %q", got.args, want)
			}
			if inv := readMavenInvocation(dir, env); !slices.Equal(inv.Args, tc.wantInv) {
				t.Errorf("invocation args %q, want %q", inv.Args, tc.wantInv)
			}
		})
	}
}

// With Maven 4.0.0-rc-4 and rc-5, MAVEN_ARGS without its -s and -gs goes
// through the script's eval again: each argument is single-quoted, so eval
// gives back the value jvmup read (observed with the rc-4 script running a
// java that printed its arguments) (#115). Only the Unix script does that,
// and jvmup leaves the options of a path that holds a backslash, as every
// path has on Windows, in MAVEN_ARGS (#144).
func TestEvalMavenArgsRest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mvn.cmd has no eval")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"conf/ci.xml": "<settings/>"})
	env := mavenEnv{getenv: func(k string) string {
		return map[string]string{"MAVEN_ARGS": `$OPTS conf/*.xml "x y" -Dq=it\'s $(cmd)`, "OPTS": "-B -s"}[k]
	}, lookPath: func(string) (string, error) { return "", errors.New("not found") }, version: "4.0.0-rc-4", goos: "linux"}
	got := mavenSettingsFiles(true, dir, t.TempDir(), env)
	want := filepath.Join(dir, "conf", "ci.xml")
	if got.user != want || !slices.Equal(got.args, []string{"-s", want}) {
		t.Errorf("user %q args %q, want %q", got.user, got.args, want)
	}
	if w := `'-B' 'x y' '-Dq=it'\''s' $(cmd)`; got.rest != w {
		t.Errorf("rest %s, want %s", got.rest, w)
	}
}

// The eval splits only an unquoted expansion, keeps a $ that starts none,
// makes a field of empty quotes and none of an empty unquoted expansion
// (observed with the scripts of rc-4 and rc-5) (#132).
func TestEvalArgsFields(t *testing.T) {
	get := func(k string) string { return map[string]string{"A": "a a", "B": "b c", "E": ""}[k] }
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{`-D"$A"$B`, []string{"-Da ab", "c"}},
		{`-Dx=$/y $E ''`, []string{"-Dx=$/y", ""}},
		{`-Dx="$E" "a$"`, []string{"-Dx=", "a$"}},
		{`x\ y "q\"r"`, []string{"x y", `q"r`}},
	} {
		args, bad, _ := evalArgs(tc.in, envVars(get), t.TempDir())
		var got []string
		for _, a := range args {
			got = append(got, a.value)
		}
		if !slices.Equal(got, tc.want) || bad.text != "" {
			t.Errorf("%s: %q (bad %+v), want %q", tc.in, got, bad, tc.want)
		}
	}
}

// The mvn script of rc-4 and rc-5 sources its rc files and runs eval in
// the same shell, so MAVEN_ARGS sees what they set without exporting it,
// and the script's own MAVEN_PROJECTBASEDIR and MAVEN_HOME; a ${...} that
// is no shell expansion, as Maven's ${session.topDirectory}, stops the
// script with "bad substitution" (observed with the scripts of rc-4 and
// rc-5 running a java that printed its arguments) (#132).
func TestEvalMavenArgsShell(t *testing.T) {
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	dir, home, maven := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "", "conf/ci.xml": "<settings/>"})
	writeFiles(t, maven, map[string]string{"bin/mvn": "#!/bin/sh\n"})
	for _, tc := range []struct {
		name, rc, args string
		user           string
		rest           []string
		bad            string
	}{
		{name: "a variable the rc file does not export", rc: "CONF=conf\nMAVEN_ARGS='-s $CONF/ci.xml'\n", user: "conf/ci.xml"},
		{name: "the script's variables", args: `-s conf/ci.xml -Db=$MAVEN_PROJECTBASEDIR -Dh=${MAVEN_HOME}`, user: "conf/ci.xml",
			rest: []string{shellQuote("-Db=" + dir), shellQuote("-Dh=" + maven)}},
		{name: "a bad substitution", args: `-Dx="${session.topDirectory}" -s conf/ci.xml`, user: "conf/ci.xml",
			rest: []string{`-Dx="${session.topDirectory}"`}, bad: `${session.topDirectory}`},
		{name: "an empty one", args: `-Dx=${} -s conf/ci.xml`, user: "conf/ci.xml", rest: []string{`-Dx=${}`}, bad: `${}`},
		// The warning names the substitution alone: the argument may hold a
		// password.
		{name: "in a URL with a password", args: `-Drepo=https://u:s3cret-74@repo.example.com/${session.topDirectory} -s conf/ci.xml`, user: "conf/ci.xml",
			rest: []string{`-Drepo=https://u:s3cret-74@repo.example.com/${session.topDirectory}`}, bad: `${session.topDirectory}`},
		{name: "quoted, escaped or a shell expansion", args: `-Da='${session.topDirectory}' -Db=\${a.b} -Dc=${X:-d} -s conf/ci.xml`, user: "conf/ci.xml",
			rest: []string{shellQuote("-Da=${session.topDirectory}"), shellQuote("-Db=${a.b}"), shellQuote("-Dc=d")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFiles(t, home, map[string]string{".mavenrc": tc.rc})
			base := func(k string) string { return map[string]string{"HOME": home, "MAVEN_ARGS": tc.args}[k] }
			for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
				env := mavenEnv{getenv: base, base: base, goos: "linux", lookPath: func(string) (string, error) { return "", errors.New("not found") }}.
					forBuild(dir, MavenLauncher{Home: maven})
				env.version = version
				f := mavenSettingsFiles(true, dir, home, env)
				if f.user != filepath.Join(dir, filepath.FromSlash(tc.user)) {
					t.Errorf("%s: user %q", version, f.user)
				}
				if want := strings.Join(tc.rest, " "); f.rest != want {
					t.Errorf("%s: rest %s, want %s", version, f.rest, want)
				}
				warned := slices.ContainsFunc(f.warnings, func(w string) bool {
					return strings.Contains(w, `"bad substitution" for `+tc.bad+" in MAVEN_ARGS") && strings.Contains(w, version)
				})
				if warned != (tc.bad != "") || strings.Contains(strings.Join(f.warnings, " "), "s3cret") {
					t.Errorf("%s: warnings %q, want one for %s", version, f.warnings, tc.bad)
				}
			}
		})
	}
}

// Without a known installation, the script's MAVEN_HOME is that of the mvn
// on PATH, its links followed (#132).
func TestEvalMavenHomeOnPath(t *testing.T) {
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	dir, maven := t.TempDir(), t.TempDir()
	// Links followed (macOS: /var -> /private/var).
	if real, err := filepath.EvalSymlinks(maven); err == nil {
		maven = real
	}
	writeFiles(t, maven, map[string]string{"bin/mvn": "#!/bin/sh\n", "conf/ci.xml": "<settings/>"})
	base := func(k string) string { return map[string]string{"MAVEN_ARGS": `-s "$MAVEN_HOME"/conf/ci.xml`}[k] }
	env := mavenEnv{getenv: base, base: base, goos: "linux", lookPath: func(string) (string, error) { return filepath.Join(maven, "bin", "mvn"), nil }}.
		forBuild(dir, MavenLauncher{})
	env.version = "4.0.0-rc-5"
	if f := mavenSettingsFiles(true, dir, t.TempDir(), env); f.user != filepath.Join(maven, "conf", "ci.xml") {
		t.Errorf("user %q", f.user)
	}
}
