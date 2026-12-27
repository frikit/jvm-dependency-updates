package mill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

func TestIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-basic")
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	got := map[string]string{}
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			got[d.Group+":"+d.Artifact] = d.Kind
		}
	}
	for coord, kind := range map[string]string{
		"org.typelevel:cats-core_2.13":      "library",
		"org.scalameta:munit_2.13":          "library",
		"com.fasterxml.jackson:jackson-bom": "bom",
		"com.goyeau:mill-scalafix_mill1_3":  "plugin",
		"com.lihaoyi:mill-dist":             "build",
	} {
		if got[coord] != kind {
			t.Errorf("%s: got kind %q, want %q", coord, got[coord], kind)
		}
	}
}

func TestIntegrationJavaOnly(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-java")
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	app := p.Modules[0]
	scopes := map[string]string{}
	for _, d := range app.Dependencies {
		scopes[d.Artifact] = d.Scope
	}
	for artifact, scope := range map[string]string{"slf4j-api": "compile", "lombok": "provided", "logback-classic": "runtime", "jackson-bom": "import"} {
		if scopes[artifact] != scope {
			t.Errorf("%s: scope %q, want %q", artifact, scopes[artifact], scope)
		}
	}
	if len(app.Repositories) != 2 || len(p.Warnings) != 0 {
		t.Errorf("repositories %v, warnings %v", app.Repositories, p.Warnings)
	}
}

// A daemon the user already runs in the project is neither stopped nor
// replaced by an export (#81): the same daemon answers the next command.
func TestIntegrationKeepsRunningDaemon(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-java")
	// The daemon must outlive the export, which takes minutes on a Windows
	// runner: the tests' own minute without a client (testcache) is too
	// short. The test's cleanup stops it.
	t.Setenv("MILL_SERVER_TIMEOUT_MILLIS", "1800000")
	runWithDaemon(t, dir)
	before := daemonProcess(t, dir)
	if before == "" {
		t.Fatal("mill started no daemon")
	}
	if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := daemonProcess(t, dir); got != before {
		t.Fatalf("daemon process %q after the export, want %q", got, before)
	}
	runWithDaemon(t, dir)
	if got := daemonProcess(t, dir); got != before {
		t.Errorf("the next command started daemon %q, so %q stopped", got, before)
	}
}

// noDaemonStarted fails the test when a Mill daemon was started in dir. It
// must run before the test's cleanup, which stops the daemon (#55).
func noDaemonStarted(t *testing.T, dir string) {
	t.Helper()
	if id := daemonProcess(t, dir); id != "" {
		t.Errorf("the export left Mill daemon %s running in %s (#81)", id, dir)
	}
}

// daemonProcess is the process ID that out/mill-daemon/processId in dir
// holds (Mill 1.0.0 writes "pid" in front), or "" when no daemon was
// started there. A running daemon exits when the file is removed.
func daemonProcess(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "out", "mill-daemon", "processId"))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(strings.TrimSpace(string(data)), "pid")
}

// fixtureFor is fixture for a test that runs Mill with bin.
func fixtureFor(t *testing.T, name, bin string) string {
	t.Helper()
	dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", name))
	extracttest.RealMill(t, dir, bin)
	return dir
}

// The export of a Mill 1.0 build starts no daemon either (#81, #83). On
// Windows Mill 1.0.5 is the first that runs without a daemon (see
// taskArgs).
func TestIntegrationMill10WithoutDaemon(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	bin := versionedMill(t, "1.0.6")
	dir := fixtureFor(t, "mill-java", bin)
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	if p.ToolVersion != "1.0.6" {
		t.Fatalf("%s ran Mill %s, not 1.0.6", bin, p.ToolVersion)
	}
	if len(p.Warnings) != 0 || len(p.Modules) == 0 || len(p.Modules[0].Dependencies) != 4 {
		t.Errorf("warnings %v, modules %+v", p.Warnings, p.Modules)
	}
}

// The drop-in command runs the real jvmup, whose Mill runs on the same
// build while the outer one holds its lock (#263), and fails with jvmup's
// exit code (#275): without a daemon, and with one that runs it twice.
func TestIntegrationDropIn(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	jvmup := extracttest.BuildJvmup(t)
	dropIn, err := os.ReadFile(filepath.Join("..", "..", "..", "plugins", "mill", "drop-in", "jvmup.mill"))
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1.0.6", launcherVersion} {
		t.Run(version, func(t *testing.T) {
			launcher := versionedMill(t, version)
			// jvmup runs the project's launcher.
			dir, bin := t.TempDir(), "./mill"
			name := "mill"
			if runtime.GOOS == "windows" {
				name, bin = "mill.bat", filepath.Join(dir, "mill.bat")
			}
			data, err := os.ReadFile(launcher)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o755); err != nil {
				t.Fatal(err)
			}
			extracttest.RealMill(t, dir, bin)
			writeFiles(t, dir, map[string]string{"build.mill": `package build
import mill.*, javalib.*

object app extends JavaModule {
  def mvnDeps = Seq(mvn"org.slf4j:slf4j-api:1.7.36")
}

` + string(dropIn)})
			t.Setenv("JVMUP_BIN", jvmup)
			for _, tc := range []struct {
				args []string
				fail string
			}{
				{[]string{"--no-daemon", "jvmupUpdates"}, ""},
				{[]string{"jvmupUpdates", "--fail-on-updates"}, "jvmup: updates available"},
				{[]string{"jvmupUpdates", "--no-such-flag"}, "jvmup failed (exit 2)"},
				{[]string{"jvmupUpdates"}, ""},
			} {
				// Without --no-build-lock the two wait for each other for ever.
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
				defer cancel()
				cmd := extract.Command(ctx, dir, bin, tc.args...)
				cmd.WaitDelay = 10 * time.Second
				out, err := cmd.CombinedOutput()
				if ctx.Err() != nil {
					t.Fatalf("mill %q did not end:\n%s", tc.args, out)
				}
				if (err != nil) != (tc.fail != "") || !strings.Contains(string(out), tc.fail) {
					t.Errorf("mill %q: %v, want failure %q\n%s", tc.args, err, tc.fail, out)
				}
				if tc.fail != "jvmup failed (exit 2)" && !strings.Contains(string(out), "org.slf4j:slf4j-api") {
					t.Errorf("mill %q shows no report:\n%s", tc.args, out)
				}
			}
		})
	}
}

// What Mill prints for the forms of a dependency and for the tasks that not
// every module or Mill version has: objects (#264), a missing version
// (#265), compiler plugins, processors and depManagement (#266), and
// kotlinVersion, BOM modules and the BOMs of module types (#295), and the
// libraries of test frameworks and Groovy (#297).
func TestIntegrationDependencyForms(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, version := range []string{"1.0.6", launcherVersion} {
		t.Run(version, func(t *testing.T) {
			bin := versionedMill(t, version)
			dir := t.TempDir()
			extracttest.RealMill(t, dir, bin)
			build := `//| mill-version: ` + version + `
package build
import mill.*, scalalib.*, kotlinlib.*
object app extends JavaModule {
  def mvnDeps = Seq(mvn"org.slf4j:slf4j-api:2.0.9", mvn"commons-io:commons-io:2.15.0".optional(),
    mvn"org.a:conf:1".withConfiguration("runtime"), mvn"org.a:cls:1", mvn"org.a:cls:1;classifier=tests",
    mvn"org.a:managed", mvn"org.a:bom-managed")
  def bomMvnDeps = Seq(mvn"org.a:bom:1")
  def depManagement = Seq(mvn"org.a:managed:2", mvn"org.a:none;exclude=x:y")
  PROCESSORS
  object test extends JavaTests with TestModule.Junit4 { def junit4Version = "4.13.1" }
}
object sc extends ScalaModule {
  def scalaVersion = "3.3.3"
  def mvnDeps = Seq(mvn"org.a::compat:1".withDottyCompat(scalaVersion()), mvn"org.a::opt:1".optional())
  def scalacPluginMvnDeps = Seq(mvn"org.a:::plugin:1")
  object test extends ScalaTests with TestModule.Munit { def munitVersion = "1.0.0" }
}
object ks extends KotlinModule with kotlinlib.ksp.KspModule {
  def kotlinVersion = "2.0.0"; def kspVersion = "2.0.0-1.0.21"; def kspJvmTarget = "17"
  def kotlincPluginMvnDeps = Seq(mvn"org.a:kotlinc:1")
  def kotlinSymbolProcessors = Seq(mvn"org.a:ksp:1")
  object test extends KotlinTests with TestModule.Junit4
}
object platform extends JavaModule with BomModule { def bomMvnDeps = Seq(mvn"org.a:bom:1") }
object user extends JavaModule {
  def bomModuleDeps = Seq(platform)
  def mvnDeps = Seq(mvn"org.a:bom-managed")
}
FRAMEWORKS
`
			want := map[string][]string{
				"app": {"slf4j-api:2.0.9 compile ", "commons-io:2.15.0 compile ", "conf:1 compile ", "cls:1 compile ", "managed:2 compile dependencyManagement",
					"bom-managed: compile bom org.a:bom", "bom:1 import ", "managed:2 dependencyManagement "},
				"app.test": {"junit:4.13.1 test ", "bom:1 import "},
				"sc":       {"scala3-library_3:3.3.3 compile ", "compat_2.13:1 compile ", "opt_3:1 compile ", "plugin_3.3.3:1 compiler-plugin "},
				"ks":       {"kotlin-stdlib:2.0.0 compile ", "kotlinc:1 compiler-plugin ", "ksp:1 ksp "},
				"sc.test":  {"munit_3:1.0.0 test "},
				"platform": {"bom:1 import "},
				"user":     {"bom-managed: compile bom module platform"},
			}
			processors, frameworks := "", "" // no such tasks in Mill 1.0.6
			if version != "1.0.6" {
				processors = `def annotationProcessorsMvnDeps = Seq(mvn"org.a:ap:1")`
				want["app"] = append(want["app"], "ap:1 annotationProcessor ")
				frameworks = `object boot extends mill.javalib.spring.boot.SpringBootModule {
  def springBootPlatformVersion = "3.5.0"
  def mvnDeps = Seq(mvn"org.springframework.boot:spring-boot-starter")
  object test extends JavaTests with TestModule.Junit4
}
object quark extends mill.javalib.quarkus.QuarkusModule {
  def quarkusPlatformVersion = "3.31.2"; def artifactGroupId = "g"; def artifactVersion = "1"
}
object groovy extends mill.groovylib.GroovyModule {
  def groovyVersion = "4.0.24"
  object test extends GroovyTests with TestModule.Junit5 { def jupiterVersion = "5.11.0" }
}
object groovyBom extends mill.groovylib.GroovyModule { def groovyVersion = "4.0.26" }
`
				want["boot"] = []string{"spring-boot-starter: compile bom org.springframework.boot:spring-boot-dependencies", "spring-boot-dependencies:3.5.0 import "}
				want["quark"] = []string{"quarkus-bom:3.31.2 import "}
				want["groovy"] = []string{"groovy:4.0.24 compile "}
				want["groovy.test"] = []string{"junit-jupiter-api:5.11.0 test "}
				want["groovyBom"] = []string{"groovy:4.0.26 compile ", "groovy-bom:4.0.26 import "}
			}
			writeFiles(t, dir, map[string]string{"build.mill": strings.NewReplacer("PROCESSORS", processors, "FRAMEWORKS", frameworks).Replace(build)})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, m := range p.Modules {
				for _, d := range m.Dependencies {
					if m.Name != "mill" {
						got[m.Name] = append(got[m.Name], d.Artifact+":"+d.Version+" "+d.Scope+" "+d.ManagedBy)
					}
				}
			}
			if !reflect.DeepEqual(got, want) || len(p.Warnings) != 0 {
				t.Errorf("got  %q\nwant %q\nwarnings %q", got, want, p.Warnings)
			}
		})
	}
}

// The paths of a build with many modules are too long for one selector
// (maxSelector): Mill reads {__.mvnDeps,__.scalaVersion,...} instead (#266).
func TestIntegrationManyModules(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	const modules, name = 12, "moduleOfABuildWithManyModules"
	// scalaVersion and at least nine of depTasks for each module and test.
	if 2*modules*10*len(name) <= maxSelector {
		t.Fatal("too few modules for the long selector")
	}
	for _, version := range []string{"1.0.6", launcherVersion} {
		t.Run(version, func(t *testing.T) {
			bin := versionedMill(t, version)
			dir := t.TempDir()
			extracttest.RealMill(t, dir, bin)
			build := "//| mill-version: " + version + "\npackage build\nimport mill.*, scalalib.*\n"
			for i := range modules {
				build += fmt.Sprintf(`object %s%d extends ScalaModule {
  def scalaVersion = "3.3.3"
  def mvnDeps = Seq(mvn"org.a::lib:%d")
  object test extends ScalaTests with TestModule.Munit { def munitVersion = "1.0.0" }
}
`, name, i, i+1)
			}
			writeFiles(t, dir, map[string]string{"build.mill": build})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, m := range p.Modules {
				got[m.Name] = rows(m)
			}
			for i := range modules {
				module := fmt.Sprintf("%s%d", name, i)
				want := []string{"scala3-library_3:3.3.3:compile", fmt.Sprintf("lib_3:%d:compile", i+1)}
				if !reflect.DeepEqual(got[module], want) || !reflect.DeepEqual(got[module+".test"], []string{"munit_3:1.0.0:test"}) {
					t.Errorf("%s: %q, and test %q", module, got[module], got[module+".test"])
				}
			}
			if len(p.Warnings) != 0 {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

// Mill 1.0.x names a cross module of two axes cr[a,x], whose comma would
// split the path inside the {a,b} selector of showNamed (#128). Every task
// is exported, and the repositories jvmup's plugin reports join the
// modules.
func TestIntegrationMill10TwoAxisCross(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	bin := versionedMill(t, "1.0.6")
	// Mill's default repositories, which the expected ones below hold.
	t.Setenv("COURSIER_REPOSITORIES", "")
	os.Unsetenv("COURSIER_REPOSITORIES")
	dir := t.TempDir()
	extracttest.RealMill(t, dir, bin)
	writeFiles(t, dir, map[string]string{"build.mill": `//| mill-version: 1.0.6
package build
import mill.*, javalib.*

object cr extends Cross[M](Seq(("a", "x"), ("b", "y")))
trait M extends JavaModule with Cross.Module2[String, String] {
  def repositories = Seq("https://repo.example.com/maven/")
  def runMvnDeps = Seq(mvn"ch.qos.logback:logback-classic:1.4.0")
  def mvnDeps = Seq(mvn"org.slf4j:slf4j-api:1.7.36")
  object test extends JavaTests with TestModule.Junit4
}
object app extends JavaModule {
  def mvnDeps = Seq(mvn"org.slf4j:slf4j-api:1.7.36")
}
`})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	if p.ToolVersion != "1.0.6" {
		t.Fatalf("%s ran Mill %s, not 1.0.6", bin, p.ToolVersion)
	}
	if len(p.Warnings) != 0 {
		t.Errorf("warnings %v", p.Warnings)
	}
	got := map[string]string{}
	for _, m := range p.Modules {
		var deps, repos []string
		for _, d := range m.Dependencies {
			deps = append(deps, d.Artifact+":"+d.Scope)
		}
		for _, r := range m.Repositories {
			repos = append(repos, r.URL)
		}
		got[m.Name] = strings.Join(deps, " ") + " | " + strings.Join(repos, " ")
	}
	for name, want := range map[string]string{
		"app":     "slf4j-api:compile | https://repo1.maven.org/maven2/",
		"cr[a,x]": "slf4j-api:compile logback-classic:runtime | https://repo.example.com/maven https://repo1.maven.org/maven2/",
		"cr[b,y]": "slf4j-api:compile logback-classic:runtime | https://repo.example.com/maven https://repo1.maven.org/maven2/",
	} {
		if got[name] != want {
			t.Errorf("module %s: %q, want %q", name, got[name], want)
		}
	}
}

// Mill 0.12 is refused without leaving its server behind (#81, #83): the
// version probe runs it with -i, which it reads as --no-server. Its server
// would keep its state in out/mill-server.
func TestIntegrationRefusesMill012WithoutServer(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	bin := versionedMill(t, "0.12.17")
	dir := fixtureFor(t, "mill-java", bin)
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err == nil {
		t.Fatalf("%s ran Mill %s, not 0.12.17", bin, p.ToolVersion)
	}
	if !strings.Contains(err.Error(), "Mill 0.12.17 is not supported") {
		t.Fatal(err)
	}
	noServerStarted(t, dir)
}

// A build of unknown Mill version whose mill-opts hold --no-daemon starts
// no server of Mill 0.12 either (#99). Mill 0.12.17 puts its mill-opts in
// front of the command line, so its probe fails and the version stays
// unknown; it starts its server unless the command line's first flag is
// -i, --interactive or --no-server.
func TestIntegrationUnknownVersionNoDaemonInMillOpts(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	bin := versionedMill(t, "0.12.17")
	dir := fixtureFor(t, "mill-java", bin)
	build, err := os.ReadFile(filepath.Join(dir, "build.mill"))
	if err != nil {
		t.Fatal(err)
	}
	unpinned := strings.Replace(string(build), "//| mill-version: 1.4.1\n", "", 1)
	if unpinned == string(build) {
		t.Fatal("the fixture pins no Mill version in build.mill")
	}
	writeFiles(t, dir, map[string]string{"build.mill": unpinned, ".mill-opts": "--no-daemon\n"})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err == nil {
		t.Fatalf("Mill 0.12.17 exported the build: %+v", p)
	}
	noServerStarted(t, dir)
	// Mill 0.12 ran, without its server.
	if _, err := os.Stat(filepath.Join(dir, "out", "mill-no-server")); err != nil {
		t.Errorf("Mill 0.12.17 did not run without its server: %v", err)
	}
}

// The build's pin does not choose the flag when the probe of a given command
// failed (#112): with MILL_VERSION=0.12.17, which the launcher takes over
// the pin of 1.4.1, and mill-opts --no-daemon, the probe fails, and
// --no-daemon first would start Mill 0.12's server.
func TestIntegrationPinWithFailedProbe(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	bin := versionedMill(t, "0.12.17")
	dir := fixtureFor(t, "mill-java", bin)
	writeFiles(t, dir, map[string]string{".mill-opts": "--no-daemon\n"})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err == nil {
		t.Fatalf("Mill 0.12.17 exported the build: %+v", p)
	}
	noServerStarted(t, dir)
	if _, err := os.Stat(filepath.Join(dir, "out", "mill-no-server")); err != nil {
		t.Errorf("Mill 0.12.17 did not run without its server: %v", err)
	}
}

// A Mill 1.x of unknown version whose mill-opts hold --no-daemon refuses -i
// once; the export's later runs get --no-daemon at once (#112). The command
// fails --version, so that the version is not known. On Windows it is a
// batch file that runs the real mill.bat, which reads the arguments again
// when a flag comes first: the showNamed runs hold no comma there, one per
// task name, __.mvnDeps for the two modules' mvnDeps (#128).
func TestIntegrationOneRefusedLaunch(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	launcher := versionedMill(t, launcherVersion)
	bin := filepath.Join(t.TempDir(), "mill-without-version")
	script := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = --version ] && exit 1; done\nexec '" + launcher + "' \"$@\"\n"
	if runtime.GOOS == "windows" {
		// Each argument is only compared; mill.bat gets them as they came.
		bin += ".bat"
		script = "@echo off\r\n" +
			"for %%a in (%*) do if \"%%~a\"==\"--version\" exit /b 1\r\n" +
			"call \"" + launcher + "\" %*\r\n" +
			"exit /b %ERRORLEVEL%\r\n"
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := fixtureFor(t, "mill-java", bin)
	build, err := os.ReadFile(filepath.Join(dir, "build.mill"))
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{
		".mill-opts": "--no-daemon\n",
		"build.mill": string(build) + "object lib extends JavaModule {\n  def mvnDeps = Seq(mvn\"org.slf4j:slf4j-api:1.7.36\")\n}\n",
	})
	var log strings.Builder
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	if n := strings.Count(log.String(), flagRefused); n != 1 {
		t.Errorf("Mill refused -i %d times, want once:\n%s", n, log.String())
	}
	if len(p.Warnings) != 0 || len(p.Modules) < 2 || p.Modules[0].Name != "app" || len(p.Modules[0].Dependencies) != 4 ||
		p.Modules[1].Name != "lib" || len(p.Modules[1].Dependencies) != 1 {
		t.Errorf("warnings %v, modules %+v", p.Warnings, p.Modules)
	}
}

// noServerStarted fails the test when a Mill 0.x server or Mill 1.x daemon
// was started in dir.
func noServerStarted(t *testing.T, dir string) {
	t.Helper()
	for _, f := range []string{"mill-server", filepath.Join("mill-daemon", "processId")} {
		if _, err := os.Stat(filepath.Join(dir, "out", f)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("out/%s after the export: %v", filepath.ToSlash(f), err)
		}
	}
}

// runWithDaemon runs a Mill command in dir as a user does, with its daemon.
func runWithDaemon(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := extract.Command(ctx, dir, millCommand(dir, "", runtime.GOOS), "--ticker", "false", "resolve", "__")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := run(ctx, cmd); err != nil {
		t.Fatalf("mill resolve __: %v\n%s", err, out.String())
	}
}

// A build whose .mill-opts already runs Mill without a daemon is exported
// with that flag: Mill stops when it is given two different ones (#81).
func TestIntegrationMillOptsWithoutDaemon(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-java")
	if err := os.WriteFile(filepath.Join(dir, ".mill-opts"), []byte("-i\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	if len(p.Warnings) != 0 || len(p.Modules) == 0 || len(p.Modules[0].Dependencies) != 4 {
		t.Errorf("warnings %v, modules %+v", p.Warnings, p.Modules)
	}
}
