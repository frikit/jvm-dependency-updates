package maven

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// The mvn script of Maven 4.0.0-rc-4 and rc-5 runs MAVEN_ARGS through eval:
// a password-like -D option whose value a command substitution makes
// reaches Maven with a value jvmup cannot mask. Every outcome of the
// export carries the warning: the model, the partial model of a Maven that
// failed, and an error without a model (#164).
func TestUnmaskedSecretWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the eval is the Unix script's")
	}
	const want = "runs MAVEN_ARGS through eval, which gives -Drepo.password a value jvmup cannot evaluate"
	for _, tc := range []struct {
		name, version, fail string
		brokenPOM, warned   bool
	}{
		{name: "model", version: "4.0.0-rc-5", warned: true},
		{name: "partial model", version: "4.0.0-rc-4", fail: "[ERROR] failed\n", warned: true},
		{name: "error", version: "4.0.0-rc-5", fail: "[ERROR] failed\n", brokenPOM: true, warned: true},
		{name: "no eval", version: "4.0.0-rc-7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, _ := fakeMavenBuild(t, nil)
			t.Setenv("JVMUP_FAKE_VERSION", tc.version)
			t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
			t.Setenv("JVMUP_FAKE_FAIL", tc.fail)
			t.Setenv("MAVEN_ARGS", "-Drepo.password=$(printf dummy-164) -B")
			t.Setenv("MAVEN_OPTS", "")
			t.Setenv("MAVEN_DEBUG_OPTS", "")
			if tc.brokenPOM {
				writeFile(t, filepath.Join(root, "pom.xml"), "<project", 0600)
			}
			p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
			var partial *extract.PartialError
			if errors.As(err, &partial) {
				p, err = partial.Project, nil
			}
			var text string
			switch {
			case tc.brokenPOM && err != nil:
				text = err.Error()
			case err != nil:
				t.Fatal(err)
			default:
				text = strings.Join(p.Warnings, "\n")
			}
			if strings.Contains(text, want) != tc.warned || strings.Contains(text, "dummy-164") {
				t.Errorf("%s", text)
			}
			if tc.brokenPOM && !strings.Contains(text, "\nwarning: the mvn script") {
				t.Errorf("error %s", text)
			}
		})
	}
}

// When mvn -v names no version, the effective POM's tells whether the
// script evals, and an error after Maven ran carries the warning too (#164).
func TestUnmaskedSecretWarningVersionFromEffectivePOM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the eval is the Unix script's")
	}
	const want = "runs MAVEN_ARGS through eval, which gives -Drepo.password a value jvmup cannot evaluate"
	const origin = `<!--org.apache.maven:maven-api-impl:4.0.0-rc-5:super-pom-4.1.0, line 3-->`
	for _, tc := range []struct{ name, content string }{
		{"model", `<project>` + origin + `<groupId>demo</groupId><artifactId>app</artifactId><version>1</version></project>`},
		{"unreadable effective POM", origin + `<project`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, _ := fakeMavenBuild(t, nil)
			t.Setenv("JVMUP_FAKE_VERSION", "fail")
			t.Setenv("JVMUP_FAKE_CONTENT", tc.content)
			t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
			t.Setenv("MAVEN_ARGS", "-Drepo.password=$(printf dummy-164) -B")
			t.Setenv("MAVEN_OPTS", "")
			t.Setenv("MAVEN_DEBUG_OPTS", "")
			p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
			text := ""
			if err != nil {
				text = err.Error()
			} else {
				text = strings.Join(p.Warnings, "\n")
			}
			if !strings.Contains(text, want) || (err != nil) != (tc.name != "model") {
				t.Errorf("err %v: %s", err, text)
			}
		})
	}
}

// With -v (opts.Log), the warnings come before Maven's output on stderr,
// not after it with the report (#177).
func TestUnmaskedSecretWarningBeforeMavenOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the eval is the Unix script's")
	}
	root, command, _ := fakeMavenBuild(t, nil)
	t.Setenv("JVMUP_FAKE_VERSION", "4.0.0-rc-5")
	t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
	t.Setenv("JVMUP_FAKE_FAIL", "[ERROR] maven output\n")
	t.Setenv("MAVEN_ARGS", "-Drepo.password=$(printf dummy-177) -B")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_DEBUG_OPTS", "")
	var log strings.Builder
	var warned []string
	_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, Log: &log, Warned: func(w string) { warned = append(warned, w) }})
	var partial *extract.PartialError
	if !errors.As(err, &partial) || !slices.Contains(partial.Project.Warnings, firstWarning(log.String())) || !slices.Equal(warned, []string{firstWarning(log.String())}) {
		t.Fatalf("err %v, warned %q, log %s", err, warned, log.String())
	}
	warning, output := strings.Index(log.String(), "jvmup: warning: the mvn script of Maven 4.0.0-rc-5 runs MAVEN_ARGS through eval"), strings.Index(log.String(), "[ERROR] maven output")
	if warning < 0 || output < 0 || warning > output || strings.Contains(log.String(), "dummy-177") {
		t.Errorf("%s", log.String())
	}
}

// firstWarning is the text of the first "jvmup: warning:" line of log.
func firstWarning(log string) string {
	for _, line := range strings.Split(log, "\n") {
		if w, ok := strings.CutPrefix(line, "jvmup: warning: "); ok {
			return w
		}
	}
	return ""
}
