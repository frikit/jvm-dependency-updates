package jeka

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// The JDK the jeka launcher runs JeKa on, whose conf/net.properties its
// HttpClient reads (observed with JeKa 0.11.79: JEKA_JDK_HOME, JAVA_HOME
// without jeka.java.version, jeka.jdk.21 and the cache's temurin-21 each
// gave the limit of their net.properties) (#181).
func TestJavaHome(t *testing.T) {
	for _, tc := range []struct {
		name string
		// files are under the scratch root: "app/" is the build, "home/"
		// the user's home; {root} stands for the scratch root.
		files   map[string]string
		environ []string
		goos    string
		want    string
	}{
		{name: "the cache's temurin-21 by default", want: "home/.jeka/cache/jdks/temurin-21"},
		{name: "JEKA_JDK_HOME first", environ: []string{"JEKA_JDK_HOME={root}/jjh", "JAVA_HOME={root}/jh"},
			files: map[string]string{"app/jeka.properties": "jeka.java.version=17\n"}, want: "jjh"},
		{name: "JAVA_HOME without jeka.java.version", environ: []string{"JAVA_HOME={root}/jh"}, want: "jh"},
		{name: "jeka.java.version over JAVA_HOME: the cache", environ: []string{"JAVA_HOME={root}/jh"},
			files: map[string]string{"app/jeka.properties": "jeka.java.version= 2 5\njeka.java.distrib=zulu\n"}, want: "home/.jeka/cache/jdks/zulu-25"},
		{name: "jeka.jdk.<version> of a parent", environ: []string{"JAVA_HOME={root}/jh"},
			files: map[string]string{"app/jeka.properties": "jeka.java.version=17\njeka.jdk.17=\n", "jeka.properties": "jeka.jdk.17={root}/parent17\n"}, want: "parent17"},
		{name: "global.properties when the parent has no jeka.properties",
			files: map[string]string{"app/jeka.properties": "x=1\n", "home/.jeka/global.properties": "jeka.jdk.21={root}/global21\n"}, want: "global21"},
		{name: "an environment variable of the property's name", environ: []string{"jeka.java.version=11", "JEKA_JAVA_VERSION=8"}, want: "home/.jeka/cache/jdks/temurin-11"},
		{name: "JEKA_CACHE_DIR", environ: []string{"JEKA_CACHE_DIR={root}/cache"}, want: "cache/jdks/temurin-21"},
		{name: "JEKA_USER_HOME", environ: []string{"JEKA_USER_HOME={root}/juh"}, want: "juh/cache/jdks/temurin-21"},
		{name: "a line with spaces around = is not read", files: map[string]string{"app/jeka.properties": "jeka.java.version = 17\n"}, want: "home/.jeka/cache/jdks/temurin-21"},
		{name: "Windows: not followed", environ: []string{"JEKA_JDK_HOME={root}/jjh"}, goos: "windows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			slash := filepath.ToSlash(root)
			files := map[string]string{"app/jeka.properties": ""}
			for k, v := range tc.files {
				files[k] = v
			}
			for name, content := range files {
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.ReplaceAll(content, "{root}", slash)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var environ []string
			for _, kv := range tc.environ {
				environ = append(environ, strings.ReplaceAll(kv, "{root}", slash))
			}
			goos := tc.goos
			if goos == "" {
				goos = "linux"
			}
			p, err := Extractor{os: goos}.extract(filepath.Join(root, "app"), extract.Options{}, filepath.Join(root, "home"), environ)
			if err != nil {
				t.Fatal(err)
			}
			got, want := "", ""
			if p.Build != nil {
				got = filepath.ToSlash(p.Build.JavaHome)
			}
			if tc.want != "" {
				want = slash + "/" + tc.want
			}
			if got != want {
				t.Errorf("JavaHome %q, want %q", got, want)
			}
		})
	}
}

// A build whose jeka launcher picks a JDK before 17 gets one project
// warning, by that JDK's release file, with jvmup export too, which keeps
// no build config (#222).
func TestOldJavaWarning(t *testing.T) {
	for version, want := range map[string]int{"11.0.33.1": 1, "17.0.17": 0, "": 0} {
		dir, jdk := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "jeka.properties"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if version != "" {
			if err := os.WriteFile(filepath.Join(jdk, "release"), []byte("JAVA_VERSION=\""+version+"\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, export := range []bool{false, true} {
			p, err := Extractor{os: "linux"}.extract(dir, extract.Options{SkipBuildConfig: export}, t.TempDir(), []string{"JEKA_JDK_HOME=" + jdk})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Warnings) != want || want == 1 && !strings.HasPrefix(p.Warnings[0], "JeKa runs on Java 11.0.33.1; ") || (p.Build == nil) != export {
				t.Errorf("Java %q, export %v: build config %v, warnings %q", version, export, p.Build, p.Warnings)
			}
		}
	}
}
