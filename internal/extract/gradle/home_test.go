package gradle

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// developerGradleHome is the developer's Gradle user home, read before the
// integration tests point GRADLE_USER_HOME at their own; it is only read,
// for a wrapper distribution to copy (gradleDistribution).
var developerGradleHome string

// homeProperties choose a user home or a Gradle user home, the
// developer's, which the integration tests must not write to.
var homeProperties = []string{"-Duser.home=", "-Dgradle.user.home=", "-Dorg.gradle.daemon.registry.base="}

// isolateHome gives every Gradle run of the integration tests a temporary
// Gradle user home and user home, so none writes into the developer's
// ~/.gradle (the single-use daemons of --no-daemon leave their
// daemon-<pid>.out.log there, and plugins are cached there) (#140): it
// sets GRADLE_USER_HOME, HOME and USERPROFILE, and, since the JVM takes
// user.home from the user database and not from HOME, -Duser.home in
// JAVA_TOOL_OPTIONS, which every JVM Gradle starts reads, and in
// GRADLE_OPTS. The developer's JVM option variables lose the properties
// that would choose another home. A test may still set a Gradle user home
// of its own. done removes the folder; should the test process end early
// (a go test -timeout panic), a child process removes it
// (testcache.RemoveAtExit). It does nothing without JVMUP_INTEGRATION=1.
func isolateHome() (done func(), err error) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		return func() {}, nil
	}
	developerGradleHome = os.Getenv("GRADLE_USER_HOME")
	if developerGradleHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			developerGradleHome = filepath.Join(home, ".gradle")
		}
	}
	root, err := os.MkdirTemp("", "jvmup-gradle-tests-")
	if err != nil {
		return nil, err
	}
	done = func() { os.RemoveAll(root) }
	if strings.ContainsAny(root, " \t") {
		done()
		return nil, fmt.Errorf("temporary folder %q has a space, at which the JVM option variables would split", root)
	}
	if err := testcache.RemoveAtExit(root, "."); err != nil {
		fmt.Fprintf(os.Stderr, "%s is left if the test process ends early: %v\n", root, err)
	}
	home, gradleHome := filepath.Join(root, "home"), filepath.Join(root, "gradle")
	for _, dir := range []string{home, gradleHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			done()
			return nil, err
		}
	}
	env := testcache.EnvWithoutProperties(homeProperties...)
	opt := "-Duser.home=" + home
	jto, ok := env["JAVA_TOOL_OPTIONS"]
	if !ok {
		jto = os.Getenv("JAVA_TOOL_OPTIONS")
	}
	env["JAVA_TOOL_OPTIONS"] = strings.TrimSpace(jto + " " + opt)
	env["GRADLE_OPTS"] = strings.TrimSpace(withoutHomes(os.Getenv("GRADLE_OPTS")) + " " + opt)
	env["GRADLE_USER_HOME"] = gradleHome
	env["HOME"] = home
	env["USERPROFILE"] = home
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			done()
			return nil, err
		}
	}
	return done, nil
}

// withoutHomes drops homeProperties from JVM options opts.
func withoutHomes(opts string) string {
	var kept []string
	for _, arg := range strings.Fields(opts) {
		a := strings.Trim(arg, `"'`)
		if !strings.HasPrefix(a, homeProperties[0]) && !strings.HasPrefix(a, homeProperties[1]) && !strings.HasPrefix(a, homeProperties[2]) {
			kept = append(kept, arg)
		}
	}
	return strings.Join(kept, " ")
}

// seedWrapper lets the wrapper of the project in dir run in Gradle user
// home userHome without a download: its distribution, one already on
// this machine (gradleDistribution), is copied there, and its
// distributionUrl points at a host that does not resolve, so the wrapper
// fails at once should the copy not be found. The test is skipped when
// there is none to copy.
func seedWrapper(t *testing.T, dir, userHome string) {
	t.Helper()
	props := filepath.Join(dir, "gradle", "wrapper", "gradle-wrapper.properties")
	data, err := os.ReadFile(props)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^distributionUrl=.*/gradle-([^/]+)-(?:bin|all)\.zip\s*$`).FindSubmatch(data)
	if m == nil {
		t.Fatalf("no distributionUrl in %s:\n%s", props, data)
	}
	version := string(m[1])
	src := gradleDistribution(developerGradleHome, version)
	if src == "" {
		t.Skipf("no Gradle %s distribution to copy (in %s or behind the gradle on PATH); this test downloads none", version, filepath.Join(developerGradleHome, "wrapper", "dists"))
	}
	url := "https://gradle.invalid/distributions/gradle-" + version + "-bin.zip"
	data = regexp.MustCompile(`(?m)^distributionUrl=.*$`).ReplaceAllLiteral(data, []byte("distributionUrl="+strings.ReplaceAll(url, ":", `\:`)))
	data = regexp.MustCompile(`(?m)^distributionSha256Sum=.*\n?`).ReplaceAllLiteral(data, nil)
	if err := os.WriteFile(props, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dist := filepath.Join(userHome, "wrapper", "dists", "gradle-"+version+"-bin", distributionHash(url))
	copyDistribution(t, src, filepath.Join(dist, "gradle-"+version))
	writeFiles(t, dist, map[string]string{"gradle-" + version + "-bin.zip.ok": ""})
}

func TestWithoutHomes(t *testing.T) {
	got := withoutHomes(`-Xmx1g "-Duser.home=/h" -Dgradle.user.home=/g '-Dorg.gradle.daemon.registry.base=/r' -Duser.homely=x -Dfoo=1`)
	if want := "-Xmx1g -Duser.homely=x -Dfoo=1"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestIsolateHomeOnlyForIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") == "1" {
		// TestMain has isolated the home: the tests' Gradle runs see it.
		home := os.Getenv("GRADLE_USER_HOME")
		if home == "" || home == developerGradleHome || !strings.Contains(os.Getenv("JAVA_TOOL_OPTIONS"), "-Duser.home="+os.Getenv("HOME")) {
			t.Errorf("GRADLE_USER_HOME %q (developer's %q), HOME %q, JAVA_TOOL_OPTIONS %q", home, developerGradleHome, os.Getenv("HOME"), os.Getenv("JAVA_TOOL_OPTIONS"))
		}
		return
	}
	t.Setenv("GRADLE_USER_HOME", "/unchanged")
	done, err := isolateHome()
	if err != nil {
		t.Fatal(err)
	}
	done()
	if got := os.Getenv("GRADLE_USER_HOME"); got != "/unchanged" {
		t.Errorf("GRADLE_USER_HOME %q", got)
	}
}
