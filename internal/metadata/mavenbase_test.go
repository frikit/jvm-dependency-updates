package metadata

import (
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Maven 3.9.2 and later expand ${...} in -s and -gs with the session's
// folders, the -D options of .mvn/maven.config and the command line (the
// command line winning), the JVM's system properties and env.*; .mvn
// comes from the nearest folder at or above the build that has one
// (observed with Maven 3.9.9, run in the build and in a module below it)
// (#97).
func TestMavenSettingsInterpolation(t *testing.T) {
	noMvn := func(string) (string, error) { return "", errors.New("not found") }
	for _, tc := range []struct {
		name    string
		version string
		goos    string
		module  bool // run in mod/, below the folder with the files
		files   map[string]string
		env     map[string]string
		want    string // the user settings, below the root or absolute
	}{
		{name: "env", env: map[string]string{"SDIR": "@s", "MAVEN_ARGS": "-s ${env.SDIR}/s.xml"}, want: "s/s.xml"},
		{name: "env on Windows is upper-case", goos: "windows",
			env: map[string]string{"SDIR": "@s", "MAVEN_ARGS": "-s ${env.SDIR}/s.xml --global-settings=${env.Sdir}/g.xml"}, want: "s/s.xml"},
		{name: "-D in MAVEN_ARGS", env: map[string]string{"MAVEN_ARGS": "-Dsd=@s -s ${sd}/s.xml"}, want: "s/s.xml"},
		{name: "-D in maven.config", files: map[string]string{".mvn/maven.config": "-Dsd=@c\n"},
			env: map[string]string{"MAVEN_ARGS": "-s ${sd}/s.xml"}, want: "c/s.xml"},
		{name: "MAVEN_ARGS wins over maven.config", files: map[string]string{".mvn/maven.config": "-Dsd=@c\n"},
			env: map[string]string{"MAVEN_ARGS": "-Dsd=@a -s ${sd}/s.xml"}, want: "a/s.xml"},
		{name: "-D over MAVEN_OPTS", env: map[string]string{"MAVEN_OPTS": "-Dsd=@o", "MAVEN_ARGS": "-Dsd=@a -s ${sd}/s.xml"}, want: "a/s.xml"},
		{name: "MAVEN_OPTS", env: map[string]string{"MAVEN_OPTS": "-Dsd=@o", "MAVEN_ARGS": "-s ${sd}/s.xml"}, want: "o/s.xml"},
		{name: "-D expanded", env: map[string]string{"SDIR": "@s", "MAVEN_ARGS": "-Dsd=${env.SDIR}/x -s ${sd}/s.xml"}, want: "s/x/s.xml"},
		{name: "unknown stays", env: map[string]string{"MAVEN_ARGS": "-s ${nope}/s.xml"}, want: "${nope}/s.xml"},
		{name: "jvm.config of the parent", module: true, files: map[string]string{".mvn/jvm.config": "-Dsd=@j\n"},
			env: map[string]string{"MAVEN_ARGS": "-s ${sd}/s.xml"}, want: "j/s.xml"},
		{name: "maven.config of the parent", module: true, files: map[string]string{".mvn/maven.config": "-s\n${maven.multiModuleProjectDirectory}/p.xml\n"},
			want: "p.xml"},
		{name: "topDirectory is the module", module: true, files: map[string]string{".mvn/x": ""},
			env: map[string]string{"MAVEN_ARGS": "-s ${session.topDirectory}/t.xml"}, want: "mod/t.xml"},
		{name: "rootDirectory is the parent", module: true, files: map[string]string{".mvn/x": ""},
			env: map[string]string{"MAVEN_ARGS": "-s ${session.rootDirectory}/r.xml"}, want: "r.xml"},
		{name: "no rootDirectory without .mvn", module: true,
			env: map[string]string{"MAVEN_ARGS": "-s ${session.rootDirectory}/r.xml"}, want: "mod/${session.rootDirectory}/r.xml"},
		{name: "MAVEN_BASEDIR", module: true, files: map[string]string{"b/.mvn/jvm.config": "-Dsd=@b\n", ".mvn/jvm.config": "-Dsd=@p\n"},
			env: map[string]string{"MAVEN_BASEDIR": "@b", "MAVEN_ARGS": "-s ${sd}/s.xml"}, want: "b/s.xml"},
		{name: "user.home from MAVEN_OPTS", env: map[string]string{"MAVEN_OPTS": "-Duser.home=@h", "MAVEN_ARGS": "-s ${user.home}/s.xml"}, want: "h/s.xml"},
		{name: "a cycle stays", env: map[string]string{"MAVEN_ARGS": "-Da=x${b} -Db=${a} -s ${a}/s.xml"}, want: "x${a}/s.xml"},
		// The first -f or --file of the command line, as an argument of its
		// own, moves session.topDirectory, and session.rootDirectory is
		// searched from there; user.dir, maven.config and relative paths
		// stay (observed with Maven 3.9.9 and 3.10.3) (#115).
		{name: "-f moves topDirectory", files: map[string]string{"sub/pom.xml": ""},
			env: map[string]string{"MAVEN_ARGS": "-f sub -s ${session.topDirectory}/t.xml"}, want: "sub/t.xml"},
		{name: "-f a file", files: map[string]string{"sub/inner/pom.xml": ""},
			env: map[string]string{"MAVEN_ARGS": `--file "sub/inner/pom.xml" -s ${session.topDirectory}/t.xml`}, want: "sub/inner/t.xml"},
		{name: "the first -f", files: map[string]string{"sub/inner/pom.xml": ""},
			env: map[string]string{"MAVEN_ARGS": "-f sub -f sub/inner -s ${session.topDirectory}/t.xml"}, want: "sub/t.xml"},
		{name: "rootDirectory from the -f folder", files: map[string]string{".mvn/x": "", "sub/.mvn/x": ""},
			env: map[string]string{"MAVEN_ARGS": "-f sub -s ${session.rootDirectory}/r.xml"}, want: "sub/r.xml"},
		{name: "--file= does not move it", files: map[string]string{"sub/pom.xml": ""},
			env: map[string]string{"MAVEN_ARGS": "--file=sub -s ${session.topDirectory}/t.xml"}, want: "t.xml"},
		{name: "-f naming nothing", env: map[string]string{"MAVEN_ARGS": "-f nope -s ${session.topDirectory}/t.xml"}, want: "t.xml"},
		{name: "-f in maven.config does not move it", files: map[string]string{"sub/pom.xml": "", ".mvn/maven.config": "-f\nsub\n"},
			env: map[string]string{"MAVEN_ARGS": "-s ${session.topDirectory}/t.xml"}, want: "t.xml"},
		{name: "-f: user.dir stays", files: map[string]string{"sub/pom.xml": ""},
			env: map[string]string{"MAVEN_ARGS": "-f sub -s ${user.dir}/u.xml"}, want: "u.xml"},
		{name: "-f: a relative path stays", files: map[string]string{"sub/pom.xml": ""},
			env: map[string]string{"MAVEN_ARGS": "-f sub -s rel.xml"}, want: "rel.xml"},
		// Ten names, each named ten times by the one before: expanded once
		// each, and cut at 64 KiB.
		{name: "many references", env: map[string]string{"MAVEN_ARGS": "-Dp0=${p1}${p1}${p1}${p1}${p1}${p1}${p1}${p1}${p1}${p1} -Dp1=${p2}${p2}${p2}${p2}${p2}${p2}${p2}${p2}${p2}${p2} -Dp2=${p3}${p3}${p3}${p3}${p3}${p3}${p3}${p3}${p3}${p3} -Dp3=${p4}${p4}${p4}${p4}${p4}${p4}${p4}${p4}${p4}${p4} -Dp4=${p5}${p5}${p5}${p5}${p5}${p5}${p5}${p5}${p5}${p5} -Dp5=${p6}${p6}${p6}${p6}${p6}${p6}${p6}${p6}${p6}${p6} -Dp6=${p7}${p7}${p7}${p7}${p7}${p7}${p7}${p7}${p7}${p7} -Dp7=${p8}${p8}${p8}${p8}${p8}${p8}${p8}${p8}${p8}${p8} -Dp8=${p9}${p9}${p9}${p9}${p9}${p9}${p9}${p9}${p9}${p9} -Dp9=${p10}${p10}${p10}${p10}${p10}${p10}${p10}${p10}${p10}${p10} -Dp10=${p11}${p11}${p11}${p11}${p11}${p11}${p11}${p11}${p11}${p11} -Dp11=${p12}${p12}${p12}${p12}${p12}${p12}${p12}${p12}${p12}${p12} -Dp12=y -s ${p0}/s.xml"}, want: "*"},
		{name: "3.9.1 expands nothing", version: "3.9.1", env: map[string]string{"SDIR": "@s", "MAVEN_ARGS": "-s ${env.SDIR}/s.xml"}, want: "${env.SDIR}/s.xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.module && len(tc.files) == 0 {
				// The case needs no .mvn folder above: the one of
				// testcache.MavenBase (TestMain) holds the temporary
				// folder, and this folder goes outside it.
				t.Setenv("GOTMPDIR", filepath.Dir(filepath.Dir(os.TempDir())))
			}
			root, home := t.TempDir(), t.TempDir()
			at := func(v string) string { return strings.ReplaceAll(v, "@", root+string(filepath.Separator)) }
			files := map[string]string{}
			for name, content := range tc.files {
				files[name] = at(content)
			}
			writeFiles(t, root, files)
			dir := root
			if tc.module {
				dir = filepath.Join(root, "mod")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			version := tc.version
			if version == "" {
				version = "3.9.9"
			}
			env := mavenEnv{getenv: func(k string) string { return at(tc.env[k]) }, lookPath: noMvn, version: version, goos: tc.goos}
			if tc.want == "*" {
				if got := mavenSettingsFiles(true, dir, home, env).user; len(got) > 70<<10 || !strings.Contains(got, "yyyyyyyyyy") {
					t.Errorf("user settings of %d bytes: %.80q", len(got), got)
				}
				return
			}
			want := filepath.Join(root, filepath.FromSlash(tc.want))
			if got := mavenSettingsFiles(true, dir, home, env); got.user != want {
				t.Errorf("user settings %q, want %q", got.user, want)
			}
		})
	}
}

// Maven expands every -D option of .mvn/maven.config and the command line
// and stops on a property cycle, also one nothing uses, and on one a path
// names among its JVM's properties (observed with Maven 3.9.9, 3.10.3 and
// 4.0.0-rc-7): jvmup warns (#115).
func TestMavenPropertyCycle(t *testing.T) {
	noMvn := func(string) (string, error) { return "", errors.New("not found") }
	for _, tc := range []struct {
		name, version, config string
		env                   map[string]string
		want                  string
	}{
		{name: "none", env: map[string]string{"MAVEN_ARGS": "-Da=${b} -Db=1 -s ${a}/s.xml"}},
		{name: "unused", env: map[string]string{"MAVEN_ARGS": "-Da=${a} -s /z/s.xml"}, want: `"a"`},
		{name: "through others", env: map[string]string{"MAVEN_ARGS": "-Da=${b} -Db=x${c} -Dc=${b}"}, want: `"b"`},
		{name: "maven.config", config: "-Da=${a}\n", want: `"a"`},
		{name: "MAVEN_OPTS unused", env: map[string]string{"MAVEN_OPTS": "-Da=${a}", "MAVEN_ARGS": "-s /z/s.xml"}},
		{name: "MAVEN_OPTS in a path", env: map[string]string{"MAVEN_OPTS": "-Da=${a}", "MAVEN_ARGS": "-s ${a}/s.xml"}, want: `"a"`},
		{name: "3.9.1 expands nothing", version: "3.9.1", env: map[string]string{"MAVEN_ARGS": "-Da=${a}"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.config != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.config})
			}
			version := tc.version
			if version == "" {
				version = "3.9.9"
			}
			env := mavenEnv{getenv: func(k string) string { return tc.env[k] }, lookPath: noMvn, version: version, goos: "linux"}
			got := mavenSettingsFiles(true, dir, t.TempDir(), env).warnings
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("warnings %q", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], "property cycle through "+tc.want) || !strings.Contains(got[0], "Maven stops") {
				t.Errorf("warnings %q, want one about %s", got, tc.want)
			}
		})
	}
}

// A JAR-based wrapper's Unix mvnw finds the base folder from its own
// folder: run from a module, the wrapper's .mvn/jvm.config counts, not the
// module's (maven-wrapper 3.3.2; observed with Maven 3.9.9 under it) (#97).
func TestJARWrapperBaseDir(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{
		"mvnw":             "#!/bin/sh\nexec java " + wrapperMainClass + " \"$@\"\n",
		".mvn/jvm.config":  "-Dsd=" + filepath.Join(root, "w") + "\n",
		"mod/.mvn/x":       "",
		"mod/sub/pom.xml":  "<project/>",
		"other/.mvn/x.txt": "",
	})
	dir := filepath.Join(root, "mod", "sub")
	base := mavenEnv{getenv: func(k string) string {
		return map[string]string{"MAVEN_CONFIG": "-s ${sd}/s.xml"}[k]
	}, lookPath: func(string) (string, error) { return "", errors.New("none") }, goos: "linux", version: "3.9.9"}
	env := base.forBuild(dir, MavenLauncher{Command: "../../mvnw"})
	if !env.config || env.script != filepath.Join(root, "mvnw") {
		t.Fatalf("config %v, script %q", env.config, env.script)
	}
	if got := env.baseDir(dir); got != root {
		t.Errorf("base %q, want %q", got, root)
	}
	if got := mavenSettingsFiles(true, dir, home, env); got.user != filepath.Join(root, "w", "s.xml") {
		t.Errorf("user settings %q", got.user)
	}
	// mvnw.cmd and Maven's own mvn search from the folder Maven runs in.
	env.goos = "windows"
	if got := env.baseDir(dir); got != filepath.Join(root, "mod") {
		t.Errorf("Windows base %q", got)
	}
	plain := base
	if got := plain.baseDir(dir); got != filepath.Join(root, "mod") {
		t.Errorf("mvn base %q", got)
	}
	if got := plain.baseDir(filepath.Join(root, "none")); got != root {
		t.Errorf("base without .mvn below %q", got)
	}
}

// The Unix mvn script of Maven 3.9.x and 3.10.0 and the wrapper's mvnw
// leave the variable unquoted, so the shell expands file name patterns in
// it; 3.10.1's own parser does not (observed with Maven 3.9.9 and 3.10.3,
// and under maven-wrapper 3.3.2) (#97).
func TestMavenArgsGlob(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     mavenEnv
		value   string
		want    string
		rest    string
		matches []string
	}{
		{name: "3.9.9", env: mavenEnv{version: "3.9.9"}, value: "-s s*.xml -B", want: "s.xml", rest: "-B"},
		{name: "absolute", env: mavenEnv{version: "3.9.9"}, value: "-s @/s.x?l", want: "s.xml"},
		{name: "no match stays", env: mavenEnv{version: "3.9.9"}, value: "-s n*.xml", want: "n*.xml"},
		{name: "3.10.3 does not", env: mavenEnv{version: "3.10.3"}, value: "-s s*.xml", want: "s*.xml"},
		{name: "the wrapper does", env: mavenEnv{version: "3.10.3", config: true}, value: "-s s*.xml", want: "s.xml"},
		{name: "not on Windows", env: mavenEnv{version: "3.9.9", goos: "windows"}, value: "-s s*.xml", want: "s*.xml"},
		// sh leaves out names that start with a dot.
		{name: "hidden", env: mavenEnv{version: "3.9.9"}, value: "-s *.xml", want: "s.xml", matches: []string{".a.xml", "s.xml"}},
		// The second name is an argument of its own for Maven.
		{name: "two names", env: mavenEnv{version: "3.9.9"}, value: "-s *.xml -B", want: "s.xml", rest: "t.xml -B", matches: []string{"s.xml", "t.xml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			files := map[string]string{"s.xml": "<settings/>"}
			for _, m := range tc.matches {
				files[m] = "<settings/>"
			}
			writeFiles(t, dir, files)
			name := "MAVEN_ARGS"
			if tc.env.config {
				name = "MAVEN_CONFIG"
			}
			env := tc.env
			env.lookPath = func(string) (string, error) { return "", errors.New("none") }
			env.getenv = func(k string) string {
				if k == name {
					return strings.ReplaceAll(tc.value, "@", dir)
				}
				return ""
			}
			got := mavenSettingsFiles(true, dir, home, env)
			if got.user != filepath.Join(dir, tc.want) || got.rest != tc.rest {
				t.Errorf("user %q rest %q, want %q %q", got.user, got.rest, filepath.Join(dir, tc.want), tc.rest)
			}
		})
	}
}

// CleanArgument (Maven 3.9.9) joins a word that starts with a double quote
// and the words after it, up to one that starts with a double quote; the
// joined argument keeps what each word was as written.
func TestCleanTokens(t *testing.T) {
	in := []argToken{{"-s", "-s"}, {`"a`, `"a`}, {`b"`, `b"`}, {"-B", "-B"}, {`"c"`, `"c"`}, {`"d`, `'"d'`}}
	got := cleanTokens(in)
	var values, raws []string
	for _, a := range got {
		values, raws = append(values, a.value), append(raws, a.raw)
	}
	if want := []string{"-s", `a b" -B`, "c", "d"}; !slices.Equal(values, want) {
		t.Errorf("values %q, want %q", values, want)
	}
	if want := []string{"-s", `"a b" -B`, `"c"`, `'"d'`}; !slices.Equal(raws, want) {
		t.Errorf("raws %q, want %q", raws, want)
	}
	// Each value is what cleanArgs gives.
	var plain []string
	for _, a := range in {
		plain = append(plain, a.value)
	}
	if want := cleanArgs(plain); !slices.Equal(values, want) {
		t.Errorf("values %q, cleanArgs %q", values, want)
	}
}

// A module run alone reads the .mvn folder Maven reads, MAVEN_PROJECTBASEDIR:
// its parent's when the module has none (checked with Maven 3.10.3, run from
// the module: the parent's .mvn/maven.config -s and -gs and its
// .mvn/jvm.config -Dsettings.security apply). The placeholders are that
// folder, a relative path is from the module. The settings, settings-security,
// proxy and resolver readers all read it (#179).
func TestMavenReadersUseTheBaseDir(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	module := filepath.Join(root, "app")
	writeFiles(t, root, map[string]string{
		".mvn/maven.config": "-s\nrel.xml\n-gs\n${maven.multiModuleProjectDirectory}/g.xml\n-Dhttps.proxyHost=config.example\n-Daether.connector.http.useSystemProperties=true\n",
		".mvn/jvm.config":   "-Dsettings.security=${MAVEN_PROJECTBASEDIR}/sec.xml -Dhttp.proxyHost=jvm.example",
		"app/pom.xml":       "<project/>",
	})
	env := mavenEnv{goos: "linux", getenv: func(string) string { return "" }, lookPath: func(string) (string, error) { return "", os.ErrNotExist }}
	f := mavenSettingsFiles(true, module, home, env)
	if f.user != filepath.Join(module, "rel.xml") || f.userFrom != fromConfig || f.global != filepath.Join(root, "g.xml") || f.globalFrom != fromConfig {
		t.Errorf("settings files %+v", f)
	}
	if got, want := mavenSecurityFile(true, module, home, env), root+"/sec.xml"; got != want {
		t.Errorf("settings-security %q, want %q", got, want)
	}
	props := mavenJVMProperties(module, env)
	if props["https.proxyHost"].value != "config.example" || props["http.proxyHost"].value != "jvm.example" {
		t.Errorf("JVM properties %+v", props)
	}
	if got := mavenResolverProperties(module, env)["aether.connector.http.useSystemProperties"]; got != "true" {
		t.Errorf("resolver property %q", got)
	}
	inv := readMavenInvocation(module, env)
	if !slices.Contains(inv.Config, "-Dhttps.proxyHost=config.example") || inv.JVMProperties["settings.security"] != root+"/sec.xml" {
		t.Errorf("invocation %+v", inv)
	}

	// A module with a .mvn of its own: bin/mvn reads that one.
	writeFiles(t, module, map[string]string{".mvn/jvm.config": ""})
	if f := mavenSettingsFiles(true, module, home, env); f.user != filepath.Join(home, ".m2", "settings.xml") || f.userFrom != "" {
		t.Errorf("module's own .mvn: %+v", f)
	}
	// MAVEN_BASEDIR wins in every launcher.
	based := env
	based.getenv = func(k string) string { return map[string]string{"MAVEN_BASEDIR": root}[k] }
	if f := mavenSettingsFiles(true, module, home, based); f.user != filepath.Join(module, "rel.xml") {
		t.Errorf("MAVEN_BASEDIR: %+v", f)
	}
	// A JAR-based wrapper's mvnw finds it from its own folder (checked with
	// maven-wrapper 3.3.2: ../mvnw run from the module read the parent's
	// .mvn/maven.config); its mvnw.cmd from the folder it runs in.
	jar := env
	jar.config, jar.script = true, filepath.Join(root, "mvnw")
	if f := mavenSettingsFiles(true, module, home, jar); f.user != filepath.Join(module, "rel.xml") {
		t.Errorf("JAR-based mvnw: %+v", f)
	}
	jar.goos, jar.script = "windows", filepath.Join(root, "mvnw.cmd")
	if f := mavenSettingsFiles(true, module, home, jar); f.userFrom != "" {
		t.Errorf("JAR-based mvnw.cmd: %+v", f)
	}
}

// Only the mvn and mvn.cmd of Maven 3.10 and later put the .mvn folder in
// for ${MAVEN_PROJECTBASEDIR} in jvm.config; Maven 3.9.11 took
// -Dsettings.security=${MAVEN_PROJECTBASEDIR}/sec.xml as written, and so do
// the JAR-based wrapper's scripts (#179).
func TestJVMConfigBaseDirVariable(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".mvn/jvm.config": "-Da=${MAVEN_PROJECTBASEDIR}/x -Db=$MAVEN_PROJECTBASEDIR/y"})
	for _, tc := range []struct {
		version string
		config  bool
		a, b    string
	}{
		{"", false, root + "/x", root + "/y"},
		{"3.10.0", false, root + "/x", root + "/y"},
		{"3.9.11", false, "${MAVEN_PROJECTBASEDIR}/x", "$MAVEN_PROJECTBASEDIR/y"},
		{"3.10.3", true, "${MAVEN_PROJECTBASEDIR}/x", "$MAVEN_PROJECTBASEDIR/y"},
	} {
		env := mavenEnv{goos: "linux", getenv: func(string) string { return "" }, version: tc.version, config: tc.config, script: filepath.Join(root, "mvnw")}
		if got := readMavenInvocation(root, env).JVMProperties; got["a"] != tc.a || got["b"] != tc.b {
			t.Errorf("Maven %q, JAR-based %v: %q", tc.version, tc.config, got)
		}
	}
}

// forBuild keeps the wrapper script the build runs: a JAR-based one decides
// the .mvn folder (#179).
func TestForBuildBaseDirOfJARWrapper(t *testing.T) {
	root := t.TempDir()
	module := filepath.Join(root, "app")
	writeFiles(t, root, map[string]string{
		"mvnw": "#!/bin/sh\nexec java -cp x " + wrapperMainClass + "\n", ".mvn/maven.config": "-s\nx.xml\n",
		"app/.mvn/jvm.config": "", "app/pom.xml": "<project/>",
	})
	env := mavenEnv{goos: "linux", getenv: func(string) string { return "" }, lookPath: func(string) (string, error) { return "", os.ErrNotExist }}
	got := env.forBuild(module, MavenLauncher{Command: filepath.Join("..", "mvnw")})
	if !got.config || got.baseDir(module) != root {
		t.Errorf("JAR-based ../mvnw: config %v, base %q", got.config, got.baseDir(module))
	}
	if b := env.forBuild(module, MavenLauncher{Command: "mvn"}).baseDir(module); b != module {
		t.Errorf("mvn: base %q", b)
	}
}

// Maven stops on a .mvn/maven.config it cannot read, also a parent's read
// from a module, before it reads any settings (checked with Maven 3.8.8 and
// 3.10.3). jvmup reads no settings file either: it sends none of
// ~/.m2/settings.xml's credentials, and the warning says so. Before, it went
// on with ~/.m2/settings.xml (#179).
func TestUnreadableMavenConfigReadsNoSettings(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file the user cannot read")
	}
	isolateMaven(t)
	root, home := t.TempDir(), t.TempDir()
	module := filepath.Join(root, "app")
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>u</username><password>p</password></server></servers></settings>`})
	writeFiles(t, root, map[string]string{".mvn/maven.config": "", "app/pom.xml": "<project/>"})
	config := filepath.Join(root, ".mvn", "maven.config")
	// Maven 3.10 sends a server's username and password after a 401 (#175).
	s := newHeaderServer(t, func(h http.Header) bool { return h.Get("Authorization") != "" })
	opts := Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: module}
	send := func() string {
		t.Helper()
		before := len(s.requests())
		_, err := NewClient(opts).Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/m2"}, "g", "a")
		r := s.requests()
		if len(r) == before {
			t.Fatalf("no request: %v", err)
		}
		sent := r[len(r)-1].Get("Authorization")
		if sent != "" && err != nil {
			t.Fatal(err)
		}
		return sent
	}
	if got := send(); got != "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p")) {
		t.Fatalf("readable: Authorization %q", got)
	}
	if err := os.Chmod(config, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(config, 0o644) })
	if got := send(); got != "" {
		t.Errorf("unreadable: Authorization %q", got)
	}
	st, err := readSettings(opts)
	if err != nil || len(st.Servers) != 0 || !slices.ContainsFunc(st.warnings, func(w string) bool {
		return strings.HasPrefix(w, config+" cannot be read: Maven stops on it; jvmup reads no Maven settings file")
	}) {
		t.Errorf("settings %+v, %v, warnings %q", st.Servers, err, st.warnings)
	}
	// Maven's effective settings, from a run that read the file, still
	// count.
	eff := opts
	eff.Build = &model.BuildConfig{MavenSettings: []byte(`<settings><servers><server><id>corp</id><username>eff</username><password>q</password></server></servers></settings>`)}
	if st, err := readSettings(eff); err != nil || len(st.Servers) != 1 || st.Servers[0].Username != "eff" {
		t.Errorf("effective settings: %+v, %v", st.Servers, err)
	}
	// Maven 3.2.5 reads no .mvn folder, and goes on, without a warning.
	opts.ToolVersion = "3.2.5"
	if got := send(); got == "" {
		t.Error("Maven 3.2.5: no credentials")
	}
	if st, err := readSettings(opts); err != nil || slices.ContainsFunc(st.warnings, func(w string) bool { return strings.HasPrefix(w, config) }) {
		t.Errorf("Maven 3.2.5: %v, warnings %q", err, st.warnings)
	}
}

// The JAR-based wrapper names the distribution folder by java.net.URI's
// hashCode (values from Java 21's URI; 86516310 is where a real run of
// maven-wrapper 3.3.2 unpacked 3.9.11) (#179).
func TestURIHash(t *testing.T) {
	for in, want := range map[string]string{
		"https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.11/apache-maven-3.9.11-bin.zip": "86516310",
		"https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip":   "33b4b2b4",
		"HTTPS://User:p%41@Repo.Example:8443/a%2fb/apache-maven-3.9.9-bin.zip?x=%7e#Frag":                       "cf910752",
		"https://[::1]/m/apache-maven-3.9.9-bin.zip":                                                            "7a1b36cf",
		"https://repo.example/a/apache-maven-3.9.9-bin.zip?":                                                    "145ca6ea",
		"file:///tmp/apache-maven-3.9.9-bin.zip":                                                                "7cd73c20",
		"https://repo.example/é/apache-maven-3.9.9-bin.zip":                                                     "522109b0",
		// Registry-based authorities, which Java hashes whole and as
		// written, and server-based edge cases (#179).
		"https://nexus_repo:8081/m/apache-maven-3.9.9-bin.zip": "4abc1d5e",
		"https://my_host/m/apache-maven-3.9.9-bin.zip":         "2888cf00",
		"https://My_Host/m/apache-maven-3.9.9-bin.zip":         "8bb2db00",
		"https://-repo.example/m/a-bin.zip":                    "dbc12a69",
		"https://repo-.example/m/a-bin.zip":                    "f8f22445",
		"https://repo.123/m/a-bin.zip":                         "24661484",
		"https://repo..example/m/a-bin.zip":                    "8d369346",
		"https://répo.example/m/a-bin.zip":                     "b4a53140",
		"https://Repo.Example:99999999999/m/a-bin.zip":         "a7a694db",
		"https://u@Repo.Example:8443/m/a-bin.zip":              "6ae50a0",
		"https://1.2.3.4:81/m/a-bin.zip":                       "c4e4f7bb",
		"https://1.2.3.256/m/a-bin.zip":                        "efe4436d",
		"https://REPO.EXAMPLE./m/a-bin.zip":                    "4778e71",
		"https://a%41b.example/m/a-bin.zip":                    "d89d0e6b",
		"https://u@my_host:1/m/a-bin.zip":                      "f0a7bd95",
		"not a url":                                            "",
	} {
		if got := uriHash(in); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

// The script-only mvnw puts MVNW_REPOURL in front of distributionUrl from
// /org/apache/maven/ on, or of all of it, before it hashes it (checked with
// maven-wrapper 3.3.2: 4e00d127 and 50b777fb are the folders it ran) (#179).
func TestWrapperGlobalSettingsMVNWRepoURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip": "https://mirror.example/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip",
		"https\\://repo.example/x/apache-maven-3.9.9-bin.zip":                                                 "https://mirror.example/maven2/org/apache/maven/https\\://repo.example/x/apache-maven-3.9.9-bin.zip",
		"https://repo.example/maven/mvnd/1.0.2/maven-mvnd-1.0.2-bin.zip":                                      "https://mirror.example/maven2/maven/mvnd/1.0.2/maven-mvnd-1.0.2-bin.zip",
	} {
		if got := mvnwRepoURL(url, "https://mirror.example/maven2"); got != want {
			t.Errorf("%s: got %q, want %q", url, got, want)
		}
		if got := mvnwRepoURL(url, ""); got != url {
			t.Errorf("%s without MVNW_REPOURL: got %q", url, got)
		}
	}
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{"mvnw": "", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https\\://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip\n"})
	writeFiles(t, home, map[string]string{
		".m2/wrapper/dists/apache-maven-3.9.9/e2b92a57/conf/settings.xml": "<settings/>",
		".m2/wrapper/dists/apache-maven-3.9.9/4e00d127/conf/settings.xml": "<settings/>",
	})
	repo := func(k string) string { return map[string]string{"MVNW_REPOURL": "https://mirror.example/maven2"}[k] }
	env := mavenEnv{getenv: func(string) string { return "" }, base: repo, goos: "linux"}
	if got, want := wrapperGlobalSettings(dir, "", home, env), filepath.Join(home, ".m2", "wrapper", "dists", "apache-maven-3.9.9", "4e00d127", "conf", "settings.xml"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// ${session.rootDirectory} is the nearest folder with a .mvn from the one
// Maven runs in, also when MAVEN_BASEDIR or a JAR-based wrapper's ../mvnw
// makes Maven read another .mvn/maven.config (checked with Maven 3.10.3
// and maven-wrapper 3.3.2, run from a module with a .mvn of its own) (#179).
func TestSessionRootDirectoryIsFromTheRunFolder(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	module := filepath.Join(root, "app")
	writeFiles(t, root, map[string]string{
		".mvn/maven.config":   "-s\n${session.rootDirectory}/s.xml\n-gs\n${maven.multiModuleProjectDirectory}/g.xml\n",
		"app/.mvn/jvm.config": "", "app/pom.xml": "<project/>",
	})
	notFound := func(string) (string, error) { return "", os.ErrNotExist }
	jar := mavenEnv{goos: "linux", getenv: func(string) string { return "" }, lookPath: notFound, config: true, script: filepath.Join(root, "mvnw")}
	based := mavenEnv{goos: "linux", getenv: func(k string) string { return map[string]string{"MAVEN_BASEDIR": root}[k] }, lookPath: notFound}
	for name, env := range map[string]mavenEnv{"JAR-based ../mvnw": jar, "MAVEN_BASEDIR": based} {
		f := mavenSettingsFiles(true, module, home, env)
		if f.user != filepath.Join(module, "s.xml") || f.global != filepath.Join(root, "g.xml") {
			t.Errorf("%s: user %q, global %q", name, f.user, f.global)
		}
	}
}

// Maven reads .mvn/maven.config and .mvn/jvm.config only when they are
// files, and skips a folder of that name (checked with Maven 3.8.8 and
// 3.10.3): it is neither unreadable nor warned about (#179).
func TestMvnFolderNamedLikeAFile(t *testing.T) {
	isolateMaven(t)
	root, home := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>u</username><password>p</password></server></servers></settings>`})
	writeFiles(t, root, map[string]string{".mvn/maven.config/x": "", ".mvn/jvm.config/x": "", "pom.xml": "<project/>"})
	st, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: root})
	if err != nil || len(st.Servers) != 1 || slices.ContainsFunc(st.warnings, func(w string) bool { return strings.Contains(w, ".mvn") }) {
		t.Errorf("servers %+v, %v, warnings %q", st.Servers, err, st.warnings)
	}
}
