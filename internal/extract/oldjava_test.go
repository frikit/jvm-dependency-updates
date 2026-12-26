package extract

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOldJavaWarning(t *testing.T) {
	const want = "sbt runs on Java 11.0.25; jvmup supports Java 17 and later, and looks versions up with the rules of Java 17"
	if w := OldJavaWarning("sbt", "11.0.25"); len(w) != 1 || w[0] != want {
		t.Errorf("got %q, want %q", w, want)
	}
	for v, old := range map[string]bool{"1.8.0_514": true, "11": true, "16-ea": true, "17": false, "17-ea": false, "21.0.13.1": false,
		"25+36": false, "": false, "x": false, "011": false, ".11": false} {
		if w := OldJavaWarning("sbt", v); (len(w) == 1) != old || len(w) > 1 {
			t.Errorf("Java %q: %q", v, w)
		}
	}
}

// The release file of the Java home has the version; a JDK 8's java.home is
// the jre folder in it. A home that is unknown or has no such file has none.
func TestJavaVersion(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"jdk11/release":       "IMPLEMENTOR=\"Example\"\nJAVA_VERSION_DATE=\"2026-11-17\"\nJAVA_VERSION=\"11.0.33.1\"\n",
		"crlf/release":        "JAVA_VERSION=\"1.8.0_514\"\r\n",
		"jdk8/release":        "JAVA_VERSION=\"1.8.0_514\"\n",
		"jdk8/jre/lib/rt.jar": "",
		"jdk8/other/x":        "",
		"jre/release":         "JAVA_VERSION=\"16.0.2\"\n",
		"none/release":        "IMPLEMENTOR=\"Example\"\n",
		"folder/release/x":    "",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for home, want := range map[string]string{"jdk11": "11.0.33.1", "crlf": "1.8.0_514", "jdk8": "1.8.0_514", "jdk8/jre": "1.8.0_514",
		"jdk8/other": "", "jre": "16.0.2", "none": "", "folder": "", "missing": "", "missing/jre": ""} {
		if got := JavaVersion(filepath.Join(root, filepath.FromSlash(home))); got != want {
			t.Errorf("%s: %q, want %q", home, got, want)
		}
	}
	if got := JavaVersion(filepath.Join(root, "jdk8", "jre") + string(filepath.Separator)); got != "1.8.0_514" {
		t.Errorf("jre with a separator at the end: %q", got)
	}
	if got := JavaVersion(""); got != "" {
		t.Errorf("no Java home: %q", got)
	}
}
