package metadata

import (
	"path/filepath"
	"slices"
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
			})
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
			if got, want := wrapperInstallation(dir, t.TempDir(), env), filepath.Join(cache, "wrapper", "dists", filepath.FromSlash(tc.want)); got != want {
				t.Errorf("installation %q, want %q", got, want)
			}
		})
	}
}
