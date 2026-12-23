package metadata

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The folder names each Maven wrapper hashes a distribution URL to,
// checked against the folders the wrappers made: mvnw (script-only) and
// mvnw with maven-wrapper.jar of Maven Wrapper 3.3.4, run against a local
// server, also with MVNW_REPOURL; the three folders of one 3.9.9 URL in a
// wrapper cache (mvnw, the 3.x JAR, the io.takari JAR); java.net.URI's
// hashCode of JDK 21 for URLs with a port, userinfo, a query, a fragment
// and percent escapes; mvnw.cmd's MD5 (3.3.2) and SHA-256 (3.3.4) from
// its source (#153).
func TestWrapperFolders(t *testing.T) {
	const local = "http://127.0.0.1:18156/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip"
	const central = "https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip"
	for _, tc := range []struct {
		name, url, repoURL string
		script, jar        []string
	}{
		{"local server", local, "",
			[]string{"d7882b97", "48a776e82d6c3d387169af221237fa0e", "2948fc8f1488b4743092839b1fef352baa5ad27ab6499a1b047e96b8c832b5a4"},
			[]string{"ab1b838e", "28ktregbbc7ks72qdf4893fuge"}},
		{"MVNW_REPOURL", local, "http://localhost:18156",
			[]string{"ecc84741", "1701569237d5f3fca4612543666fed3d", "071ae153748b288d3302ab2d3d38b78029525d93086213373e98eafc9bbb4d3f"},
			[]string{"98af5a4", "ab1b838e", "28ktregbbc7ks72qdf4893fuge"}},
		{"Maven Central", central, "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte("distributionUrl=" + tc.url + "\n")
			script, jar := wrapperFolders(data, map[string]string{"distributionUrl": tc.url}, func(k string) string {
				if k == "MVNW_REPOURL" {
					return tc.repoURL
				}
				return ""
			}, nil)
			if tc.script == nil {
				// The folders of a wrapper cache.
				if script[0] != "3477a4f1" || jar[0] != "33b4b2b4" || jar[1] != "4nf9hui3q3djbarqar9g711ggc" {
					t.Errorf("script %q, jar %q", script, jar)
				}
				return
			}
			if !slices.Equal(script, tc.script) || !slices.Equal(jar, tc.jar) {
				t.Errorf("script %q, jar %q; want %q, %q", script, jar, tc.script, tc.jar)
			}
		})
	}
	for raw, want := range map[string]string{
		"HTTPS://Repo.Example:8443/a%2fb/c?q=%7e#F": "f4027470",
		"http://u:p@h.example/x%41y":                "faf0a174",
		central:                                     "33b4b2b4",
	} {
		if h := uriHash(raw); h != want {
			t.Errorf("URI.hashCode of %s: %s, want %s", raw, h, want)
		}
	}
	// mvnw takes the text after = without its white space, of the last line.
	if got := shellDistributionURL([]byte("distributionUrl=a\r\ndistributionUrl = b\ndistributionUrl= c d \r\n")); got != "cd" {
		t.Errorf("mvnw's URL %q, want cd", got)
	}
}

// With two cached distributions of one version, the folder is the one the
// wrapper that runs unpacks to: the hash of the URL for its kind, the
// script-only wrapper's or the JAR's layout first as mvnw says, before any
// other folder in name order; with none of them, the first folder (#153).
func TestWrapperInstallationByHash(t *testing.T) {
	const url = "http://127.0.0.1:18156/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip"
	script := "#!/bin/sh\n# only-script\n"
	jarScript := "#!/bin/sh\nexec java org.apache.maven.wrapper.MavenWrapperMain \"$@\"\n"
	sha256Cmd := "$MAVEN_HOME_NAME = ([System.Security.Cryptography.SHA256]::Create().ComputeHash([byte[]][char[]]$distributionUrl)\n"
	md5Cmd := "$MAVEN_HOME_NAME = ([System.Security.Cryptography.MD5]::Create().ComputeHash([byte[]][char[]]$distributionUrl)\n"
	for _, tc := range []struct {
		name, goos, mvnw string
		folders          []string
		env              map[string]string
		want             string
	}{
		{"script-only", "linux", script,
			[]string{"apache-maven-3.9.9/0000aaaa", "apache-maven-3.9.9/d7882b97", "apache-maven-3.9.9-bin/ab1b838e/apache-maven-3.9.9"},
			nil, "apache-maven-3.9.9/d7882b97"},
		{"script-only with MVNW_REPOURL", "linux", script,
			[]string{"apache-maven-3.9.9/d7882b97", "apache-maven-3.9.9/ecc84741"},
			map[string]string{"MVNW_REPOURL": "http://localhost:18156"}, "apache-maven-3.9.9/ecc84741"},
		{"the JAR", "linux", jarScript,
			[]string{"apache-maven-3.9.9/d7882b97", "apache-maven-3.9.9-bin/0000aaaa/apache-maven-3.9.9", "apache-maven-3.9.9-bin/ab1b838e/apache-maven-3.9.9"},
			nil, "apache-maven-3.9.9-bin/ab1b838e/apache-maven-3.9.9"},
		{"the io.takari JAR", "linux", jarScript,
			[]string{"apache-maven-3.9.9-bin/0000aaaa/apache-maven-3.9.9", "apache-maven-3.9.9-bin/28ktregbbc7ks72qdf4893fuge/apache-maven-3.9.9"},
			nil, "apache-maven-3.9.9-bin/28ktregbbc7ks72qdf4893fuge/apache-maven-3.9.9"},
		{"mvnw.cmd on Windows", "windows", script,
			[]string{"apache-maven-3.9.9/0000aaaa", "apache-maven-3.9.9/2948fc8f1488b4743092839b1fef352baa5ad27ab6499a1b047e96b8c832b5a4"},
			nil, "apache-maven-3.9.9/2948fc8f1488b4743092839b1fef352baa5ad27ab6499a1b047e96b8c832b5a4"},
		// mvnw.cmd's own hash first: SHA-256 for 3.3.4, MD5 for 3.3.2.
		{"mvnw.cmd 3.3.4 over an MD5 folder", "windows", sha256Cmd,
			[]string{"apache-maven-3.9.9/48a776e82d6c3d387169af221237fa0e", "apache-maven-3.9.9/2948fc8f1488b4743092839b1fef352baa5ad27ab6499a1b047e96b8c832b5a4"},
			nil, "apache-maven-3.9.9/2948fc8f1488b4743092839b1fef352baa5ad27ab6499a1b047e96b8c832b5a4"},
		{"mvnw.cmd 3.3.2 over a SHA-256 folder", "windows", md5Cmd,
			[]string{"apache-maven-3.9.9/48a776e82d6c3d387169af221237fa0e", "apache-maven-3.9.9/2948fc8f1488b4743092839b1fef352baa5ad27ab6499a1b047e96b8c832b5a4"},
			nil, "apache-maven-3.9.9/48a776e82d6c3d387169af221237fa0e"},
		{"none by its hash", "linux", script,
			[]string{"apache-maven-3.9.9/0000bbbb", "apache-maven-3.9.9/0000aaaa"},
			nil, "apache-maven-3.9.9/0000aaaa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cache := t.TempDir(), t.TempDir()
			launcher := "mvnw"
			if tc.goos == "windows" {
				launcher = "mvnw.cmd"
			}
			files := map[string]string{".mvn/wrapper/maven-wrapper.properties": "distributionUrl=" + url + "\n", launcher: tc.mvnw}
			writeFiles(t, dir, files)
			dists := map[string]string{}
			for _, f := range tc.folders {
				dists["wrapper/dists/"+f+"/conf/settings.xml"] = "<settings/>"
			}
			writeFiles(t, cache, dists)
			env := mavenEnv{goos: tc.goos, getenv: func(k string) string {
				if k == "MAVEN_USER_HOME" {
					return cache
				}
				return tc.env[k]
			}}
			if got, want := wrapperInstallation(dir, "", t.TempDir(), env), filepath.Join(cache, "wrapper", "dists", filepath.FromSlash(tc.want)); got != want {
				t.Errorf("installation %q, want %q", got, want)
			}
		})
	}
}

// The folder of a distribution URL with a query is named by the file name
// of its path, as maven-wrapper.jar names it (PathAssembler.getBaseName),
// while the hash covers the whole URI (#153).
func TestWrapperInstallationURLWithQuery(t *testing.T) {
	const url = "http://127.0.0.1:18156/org/apache/maven/apache-maven/3.9.9/apache-maven-3.9.9-bin.zip?token=t"
	h := uriHash(url)
	if h == "" {
		t.Fatal("no hash")
	}
	dir, cache := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/wrapper/maven-wrapper.properties": "distributionUrl=" + url + "\n",
		"mvnw": "#!/bin/sh\nexec java org.apache.maven.wrapper.MavenWrapperMain \"$@\"\n"})
	folder := "wrapper/dists/apache-maven-3.9.9-bin/" + h + "/apache-maven-3.9.9"
	writeFiles(t, cache, map[string]string{folder + "/conf/settings.xml": "<settings/>", "wrapper/dists/apache-maven-3.9.9-bin/0000aaaa/apache-maven-3.9.9/conf/settings.xml": "<settings/>"})
	env := mavenEnv{goos: "linux", getenv: func(k string) string {
		if k == "MAVEN_USER_HOME" {
			return cache
		}
		return ""
	}}
	if got, want := wrapperInstallation(dir, "", t.TempDir(), env), filepath.Join(cache, filepath.FromSlash(folder)); got != want {
		t.Errorf("installation %q, want %q", got, want)
	}
}

// Each wrapper names the folder of a distribution its own way (observed
// by running Maven Wrapper 3.3.4: mvnw of the script-only wrapper with a
// .tar.gz URL, and maven-wrapper.jar with distributionBase=PROJECT and a
// distributionPath) (#167).
func TestWrapperInstallationFolders(t *testing.T) {
	const jarLauncher = "#!/bin/sh\nexec java org.apache.maven.wrapper.MavenWrapperMain \"$@\"\n"
	const scriptLauncher = "#!/bin/sh\n# script-only\n"
	for _, tc := range []struct {
		name, launcher, props string
		// folders holds conf/settings.xml files, under the cache ("~/")
		// or the project ("project/").
		folders []string
		want    string
	}{
		{name: "script-only, .tar.gz", launcher: scriptLauncher,
			props:   "distributionUrl=https://repo.example/apache-maven-3.9.9-bin.tar.gz\n",
			folders: []string{"~/wrapper/dists/apache-maven-3.9.9/622b776", "~/wrapper/dists/apache-maven-3.9.9-bin.tar/622b776"},
			want:    "~/wrapper/dists/apache-maven-3.9.9-bin.tar/622b776"},
		{name: "the JAR, .tar.gz", launcher: jarLauncher,
			props:   "distributionUrl=https://repo.example/apache-maven-3.9.9-bin.tar.gz\n",
			folders: []string{"~/wrapper/dists/apache-maven-3.9.9-bin/" + uriHash("https://repo.example/apache-maven-3.9.9-bin.tar.gz") + "/apache-maven-3.9.9", "~/wrapper/dists/apache-maven-3.9.9-bin.tar/" + uriHash("https://repo.example/apache-maven-3.9.9-bin.tar.gz") + "/apache-maven-3.9.9"},
			want:    "~/wrapper/dists/apache-maven-3.9.9-bin.tar/" + uriHash("https://repo.example/apache-maven-3.9.9-bin.tar.gz") + "/apache-maven-3.9.9"},
		{name: "the JAR, PROJECT and a distributionPath", launcher: jarLauncher,
			props:   "distributionUrl=http://127.0.0.1:1/apache-maven-3.9.9-bin.zip\ndistributionBase=PROJECT\ndistributionPath=custom/dists\n",
			folders: []string{"~/wrapper/dists/apache-maven-3.9.9-bin/a4cd49fe/apache-maven-3.9.9", "project/custom/dists/apache-maven-3.9.9-bin/a4cd49fe/anyname"},
			want:    "project/custom/dists/apache-maven-3.9.9-bin/a4cd49fe/anyname"},
		{name: "the JAR, a distributionPath", launcher: jarLauncher,
			props:   "distributionUrl=http://127.0.0.1:1/apache-maven-3.9.9-bin.zip\ndistributionPath=custom/dists\n",
			folders: []string{"~/wrapper/dists/apache-maven-3.9.9-bin/a4cd49fe/apache-maven-3.9.9", "~/custom/dists/apache-maven-3.9.9-bin/a4cd49fe/m"},
			want:    "~/custom/dists/apache-maven-3.9.9-bin/a4cd49fe/m"},
		// An unknown base stops the JAR; the script's folder is still read.
		{name: "the JAR, an unknown base", launcher: jarLauncher,
			props:   "distributionUrl=http://127.0.0.1:1/apache-maven-3.9.9-bin.zip\ndistributionBase=OTHER\n",
			folders: []string{"~/wrapper/dists/apache-maven-3.9.9-bin/a4cd49fe/apache-maven-3.9.9"},
			want:    ""},
		// The script-only wrapper ignores distributionBase.
		{name: "script-only, PROJECT", launcher: scriptLauncher,
			props:   "distributionUrl=http://127.0.0.1:1/apache-maven-3.9.9-bin.zip\ndistributionBase=PROJECT\n",
			folders: []string{"project/wrapper/dists/apache-maven-3.9.9-bin/a4cd49fe/apache-maven-3.9.9", "~/wrapper/dists/apache-maven-3.9.9/" + byteHash("http://127.0.0.1:1/apache-maven-3.9.9-bin.zip")},
			want:    "~/wrapper/dists/apache-maven-3.9.9/" + byteHash("http://127.0.0.1:1/apache-maven-3.9.9-bin.zip")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, cache := t.TempDir(), t.TempDir()
			writeFiles(t, dir, map[string]string{".mvn/wrapper/maven-wrapper.properties": tc.props, "mvnw": tc.launcher})
			where := func(f string) string {
				if rest, ok := strings.CutPrefix(f, "project/"); ok {
					return filepath.Join(dir, filepath.FromSlash(rest))
				}
				return filepath.Join(cache, filepath.FromSlash(strings.TrimPrefix(f, "~/")))
			}
			for _, f := range tc.folders {
				if err := os.MkdirAll(filepath.Join(where(f), "conf"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(where(f), "conf", "settings.xml"), []byte("<settings/>"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			env := mavenEnv{goos: "linux", getenv: func(k string) string {
				if k == "MAVEN_USER_HOME" {
					return cache
				}
				return ""
			}}
			want := ""
			if tc.want != "" {
				want = where(tc.want)
			}
			if got := wrapperInstallation(dir, "", t.TempDir(), env); got != want {
				t.Errorf("installation %q, want %q", got, want)
			}
		})
	}
}

// maven-wrapper.jar takes the Maven user home from maven.user.home, then
// MAVEN_USER_HOME, set even to nothing, then user.home's .m2, a relative
// one from the folder Maven runs in, as distributionBase=PROJECT is; an
// absolute distributionPath is taken as it is (observed with Maven Wrapper
// 3.3.4 run with ../mvnw from a module folder against a local server)
// (#181).
func TestWrapperJarUserHome(t *testing.T) {
	const jarLauncher = "#!/bin/sh\nexec java org.apache.maven.wrapper.MavenWrapperMain \"$@\"\n"
	const url = "http://127.0.0.1:1/apache-maven-3.9.9-bin.zip"
	h := uriHash(url)
	for _, tc := range []struct {
		name, props string
		// env holds the variables, set or not; files holds files under
		// the scratch root, "wrapper/" the wrapper's folder.
		env   map[string]string
		files map[string]string
		// want is the folder that holds wrapper/dists (or the
		// distributionPath), under the scratch root.
		want string
	}{
		{name: "HOME", want: "home/.m2"},
		{name: "MAVEN_USER_HOME", env: map[string]string{"MAVEN_USER_HOME": "{root}/muh"}, want: "muh"},
		{name: "an empty MAVEN_USER_HOME", env: map[string]string{"MAVEN_USER_HOME": ""}, want: "wrapper/mod"},
		{name: "a relative MAVEN_USER_HOME", env: map[string]string{"MAVEN_USER_HOME": "rel"}, want: "wrapper/mod/rel"},
		{name: "user.home in JAVA_TOOL_OPTIONS", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Duser.home={root}/jto"}, want: "jto/.m2"},
		{name: "maven.user.home in MAVEN_OPTS over MAVEN_USER_HOME", env: map[string]string{"MAVEN_USER_HOME": "{root}/muh", "MAVEN_OPTS": "-Dmaven.user.home={root}/opts"}, want: "opts"},
		{name: "maven.user.home in .mvn/jvm.config", files: map[string]string{"wrapper/.mvn/jvm.config": "-Dmaven.user.home={root}/jvmconfig\n"}, want: "jvmconfig"},
		{name: "maven.user.home in MAVEN_CONFIG over MAVEN_OPTS", env: map[string]string{"MAVEN_OPTS": "-Dmaven.user.home={root}/opts", "MAVEN_CONFIG": "-Dmaven.user.home={root}/config"}, want: "config"},
		{name: "maven.properties of the user home", env: map[string]string{"MAVEN_USER_HOME": "{root}/muh"},
			files: map[string]string{"muh/maven.properties": "systemProp.maven.user.home={root}/userprops\n"}, want: "userprops"},
		{name: "maven.properties of the project last", env: map[string]string{"MAVEN_USER_HOME": "{root}/muh"},
			files: map[string]string{"muh/maven.properties": "systemProp.maven.user.home={root}/userprops\n", "wrapper/maven.properties": "systemProp.maven.user.home={root}/projectprops\n"}, want: "projectprops"},
		{name: "PROJECT is the folder Maven runs in", props: "distributionBase=PROJECT\n", env: map[string]string{"MAVEN_USER_HOME": "{root}/muh"}, want: "wrapper/mod"},
		{name: "an absolute distributionPath", props: "distributionPath={root}/abs/dists\n", want: "abs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.ToSlash(t.TempDir())
			expand := func(s string) string { return strings.ReplaceAll(s, "{root}", root) }
			dir := filepath.Join(root, "wrapper")
			files := map[string]string{"wrapper/.mvn/wrapper/maven-wrapper.properties": "distributionUrl=" + url + "\n" + expand(tc.props), "wrapper/mvnw": jarLauncher}
			for k, v := range tc.files {
				files[k] = expand(v)
			}
			writeFiles(t, root, files)
			sub := "wrapper/dists"
			if strings.Contains(tc.props, "distributionPath") {
				sub = "dists"
			}
			want := filepath.Join(root, filepath.FromSlash(tc.want), filepath.FromSlash(sub), "apache-maven-3.9.9-bin", h, "apache-maven-3.9.9")
			writeFiles(t, want, map[string]string{"conf/settings.xml": "<settings/>"})
			env := mavenEnv{goos: "linux", getenv: func(k string) string { return expand(tc.env[k]) }, lookup: func(k string) (string, tri) {
				v, ok := tc.env[k]
				return expand(v), triOf(ok)
			}}
			if got := wrapperInstallation(dir, filepath.Join(dir, "mod"), filepath.Join(root, "home"), env); got != want {
				t.Errorf("installation %q, want %q", got, want)
			}
		})
	}
}
