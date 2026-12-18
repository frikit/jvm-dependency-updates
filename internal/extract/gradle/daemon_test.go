package gradle

import (
	"cmp"
	"context"
	"crypto/md5"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// The real wrapper, with a Gradle user home whose gradle.properties asks for
// a daemon, leaves none (#60): the wrapper takes
// systemProp.org.gradle.daemon=true there over the -Dorg.gradle.daemon=false
// the tests put in GRADLE_OPTS, and only the --no-daemon of the integration
// tests (noDaemon) wins over it (#55). The Gradle user home is a temporary
// one, never the developer's, and gets the wrapper's distribution copied
// from one already on this machine: the test downloads none, and is skipped
// when there is none to copy.
func TestIntegrationWrapperWithUserDaemon(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	// Read before GRADLE_USER_HOME points at the temporary one.
	developerHome := os.Getenv("GRADLE_USER_HOME")
	if developerHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			developerHome = filepath.Join(home, ".gradle")
		}
	}
	root, err := os.MkdirTemp("", "jvmup-gradle-daemon-")
	if err != nil {
		t.Fatal(err)
	}
	// Best effort: on Windows a daemon that did not stop holds its files.
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := testcache.RemoveAtExit(root, "."); err != nil {
		t.Logf("%s is left if the test process ends early: %v", root, err)
	}
	userHome, dir := filepath.Join(root, "home"), filepath.Join(root, "project")
	t.Setenv("GRADLE_USER_HOME", userHome)
	// JVM options of the developer's that would point Gradle at another
	// Gradle user home or daemon registry, the developer's own.
	for _, name := range []string{"GRADLE_OPTS", "JAVA_OPTS", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS"} {
		if opts := os.Getenv(name); withoutGradleHomes(name, opts, runtime.GOOS) != opts {
			t.Setenv(name, withoutGradleHomes(name, opts, runtime.GOOS))
		}
	}
	// A daemon that is left anyway stops itself after a minute.
	writeFiles(t, userHome, map[string]string{
		"gradle.properties": "systemProp.org.gradle.daemon=true\norg.gradle.daemon=true\norg.gradle.daemon.idletimeout=60000\n",
	})
	writeFiles(t, dir, map[string]string{
		"settings.gradle": "rootProject.name = 'daemon-check'\n",
		"build.gradle":    "plugins { id 'java-library' }\nrepositories { mavenCentral() }\ndependencies { api 'com.example:lib:1.0' }\n",
	})
	gen := exec.Command("gradle", "--no-daemon", "-q", "wrapper")
	gen.Dir = dir
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gradle wrapper: %v\n%s", err, out)
	}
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
	src := gradleDistribution(developerHome, version)
	if src == "" {
		t.Skipf("no Gradle %s distribution to copy (in %s or behind the gradle on PATH); this test downloads none", version, filepath.Join(developerHome, "wrapper", "dists"))
	}
	// A host that does not resolve: should the copy not be found, the
	// wrapper fails at once rather than downloading.
	url := "https://gradle.invalid/distributions/gradle-" + version + "-bin.zip"
	props2 := regexp.MustCompile(`(?m)^distributionUrl=.*$`).ReplaceAllLiteral(data, []byte("distributionUrl="+strings.ReplaceAll(url, ":", `\:`)))
	props2 = regexp.MustCompile(`(?m)^distributionSha256Sum=.*\n?`).ReplaceAllLiteral(props2, nil)
	if err := os.WriteFile(props, props2, 0o644); err != nil {
		t.Fatal(err)
	}
	dist := filepath.Join(userHome, "wrapper", "dists", "gradle-"+version+"-bin", distributionHash(url))
	copyDistribution(t, src, filepath.Join(dist, "gradle-"+version))
	writeFiles(t, dist, map[string]string{"gradle-" + version + "-bin.zip.ok": ""})

	wrapper, _ := gradleCommand(dir, "", runtime.GOOS)
	gradlew := func(arg string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := extract.Command(ctx, dir, wrapper, arg)
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("gradlew %s: %v\n%s", arg, err, out)
		}
		return string(out)
	}
	// Only daemons of the temporary Gradle user home: the test's own.
	t.Cleanup(func() { gradlew("--stop") })

	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Modules) == 0 {
		t.Fatal("no modules")
	}
	wantDependency(t, p.Modules[0], "com.example", "lib", "1.0", "api", "library")
	// "PID STATUS INFO" rows; a daemon stopped since shows as STOPPED.
	status := gradlew("--status")
	if !regexp.MustCompile(`(?m)^\s*PID\s+STATUS\b|No Gradle daemons are running`).MatchString(status) {
		t.Fatalf("gradlew --status printed no daemon table:\n%s", status)
	}
	for _, row := range regexp.MustCompile(`(?m)^\s*\d+\s+(\S+).*$`).FindAllStringSubmatch(status, -1) {
		if row[1] != "STOPPED" {
			t.Errorf("daemon left in the Gradle user home %s: %q\n%s", userHome, strings.TrimSpace(row[0]), status)
		}
	}
}

// gradleHomeProperties choose a Gradle user home or daemon registry.
var gradleHomeProperties = []string{"-Dgradle.user.home=", "-Dorg.gradle.daemon.registry.base="}

// withoutGradleHomes drops the options that choose a Gradle user home or
// daemon registry from the JVM options in the environment variable name,
// each whole argument, the others kept as written (#72). Gradle's Unix
// start script splits GRADLE_OPTS and JAVA_OPTS as xargs does
// (gradleArgs); gradle.bat leaves them to the JVM, which splits the others
// too (testcache.WithoutProperties).
func withoutGradleHomes(name, opts, goos string) string {
	if goos == "windows" || name != "GRADLE_OPTS" && name != "JAVA_OPTS" {
		return testcache.WithoutProperties(opts, gradleHomeProperties...)
	}
	var kept []string
	dropped := false
	for _, arg := range gradleArgs(opts) {
		if slices.ContainsFunc(gradleHomeProperties, func(p string) bool { return strings.HasPrefix(arg.value, p) }) {
			dropped = true
			continue
		}
		kept = append(kept, arg.raw)
	}
	if !dropped {
		return opts
	}
	return strings.Join(kept, " ")
}

// gradleArg is an argument as written (raw) and as passed to the JVM.
type gradleArg struct{ raw, value string }

// gradleArgs splits options as Gradle's Unix start script does, with
// xargs: at blanks outside quotes; a backslash outside quotes takes the
// next character as it is; inside single or double quotes every character
// is taken as it is.
func gradleArgs(opts string) []gradleArg {
	var args []gradleArg
	var value strings.Builder
	start, quote, escaped := -1, rune(0), false
	for i, r := range opts {
		switch {
		case escaped:
			value.WriteRune(r)
			escaped = false
			continue
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				value.WriteRune(r)
			}
			continue
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if start >= 0 {
				args = append(args, gradleArg{opts[start:i], value.String()})
				start = -1
				value.Reset()
			}
			continue
		}
		if start < 0 {
			start = i
		}
		switch r {
		case '\\':
			escaped = true
		case '"', '\'':
			quote = r
		default:
			value.WriteRune(r)
		}
	}
	if start >= 0 {
		args = append(args, gradleArg{opts[start:], value.String()})
	}
	return args
}

// A quoted option value with several spaces in a row keeps them, a quoted
// or backslash-escaped Gradle user home with a space goes whole, and an
// escaped quote does not hide the daemon registry: Gradle 9.9.4's start
// script passes -Dfoo="a   b" as -Dfoo=a   b, -Dgradle.user.home=/my\ home
// as one argument and -Da=b\"c as -Da=b"c (#72).
func TestWithoutGradleHomes(t *testing.T) {
	for _, tc := range []struct{ name, opts, want string }{
		// gradle.bat: a backslash is a path separator.
		{"GRADLE_OPTS windows", `-Dfoo=C:\a\ -Dgradle.user.home=C:\g`, `-Dfoo=C:\a\`},
		{"GRADLE_OPTS", `-Dfoo="a   b" "-Dgradle.user.home=/x y" -Dorg.gradle.daemon.registry.base=/r -Xmx1g`, `-Dfoo="a   b" -Xmx1g`},
		{"GRADLE_OPTS", `-Dgradle.user.home=/my\ home -Xmx1g`, `-Xmx1g`},
		{"JAVA_OPTS", `-Da=b\"c -Dorg.gradle.daemon.registry.base=/r`, `-Da=b\"c`},
		{"GRADLE_OPTS", `-Dfoo="a   b"`, `-Dfoo="a   b"`},
		{"JAVA_TOOL_OPTIONS", `-Dfoo="a   b"  "-Dgradle.user.home=/x y"`, `-Dfoo="a   b"`},
	} {
		name, goos, _ := strings.Cut(tc.name, " ")
		if got := withoutGradleHomes(name, tc.opts, cmp.Or(goos, "linux")); got != tc.want {
			t.Errorf("%s=%q: got %q, want %q", tc.name, tc.opts, got, tc.want)
		}
	}
}

// gradleDistribution returns an unpacked Gradle distribution of version
// already on this machine: the wrapper's in the developer's Gradle user
// home, else the installation of the gradle on PATH.
func gradleDistribution(developerHome, version string) string {
	isHome := func(dir string) bool {
		return regularFile(filepath.Join(dir, "lib", "gradle-launcher-"+version+".jar"))
	}
	for _, kind := range []string{"bin", "all"} {
		name := "gradle-" + version + "-" + kind
		oks, _ := filepath.Glob(filepath.Join(developerHome, "wrapper", "dists", name, "*", name+".zip.ok"))
		for _, ok := range oks {
			if dir := filepath.Join(filepath.Dir(ok), "gradle-"+version); isHome(dir) {
				return dir
			}
		}
	}
	bin, err := exec.LookPath("gradle")
	if err != nil {
		return ""
	}
	if bin, err = filepath.EvalSymlinks(bin); err != nil {
		return ""
	}
	// Homebrew's bin/gradle runs libexec/bin/gradle.
	home := filepath.Dir(filepath.Dir(bin))
	for _, dir := range []string{home, filepath.Join(home, "libexec")} {
		if isHome(dir) {
			return dir
		}
	}
	return ""
}

// distributionHash is the folder the wrapper unpacks the distribution at
// url to, under wrapper/dists/<name>: the MD5 of the URL in base 36
// (Gradle's PathAssembler).
func distributionHash(url string) string {
	sum := md5.Sum([]byte(url))
	return new(big.Int).SetBytes(sum[:]).Text(36)
}

// copyDistribution copies a Gradle distribution, without the sources,
// documentation and samples of a -all one, which Gradle does not run.
func copyDistribution(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir() && (rel == "src" || rel == "docs" || rel == "samples"):
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		case !d.Type().IsRegular():
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDistributionHash(t *testing.T) {
	// The folder Gradle 9.9.4's wrapper unpacks its distribution to.
	if got := distributionHash("https://services.gradle.org/distributions/gradle-9.9.4-bin.zip"); got != "cz5288b31tb0e8cpplasp7z5l" {
		t.Errorf("hash %s", got)
	}
}
