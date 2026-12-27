package mill

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// scriptedMill is the fake Mill of JVMUP_FAKE_MILL=script. It answers from
// the files in JVMUP_FAKE_DIR: "version" for -i --version, "resolve" for
// resolve __, "show" for the showNamed of the build, "fallback" for
// showNamed __.mvnDeps and "meta" for the meta-build. A missing file makes
// the call fail, writing "failed: <args>" on stderr; "launchfail-<name>"
// makes it fail as a daemon that did not start; "stderr-<name>" is written
// on stderr first (the plugin's name is "plugin"); "hang-<name>" makes the
// call hang. Every call is appended to the file "calls".
//
// The run of jvmup's plugin (see fakePlugin) writes the file "plugin" to the
// plugin's output file, or every module with Maven Central when there is none
// (and the meta-build, when asked for, with its repositories task first, and
// Mill's defaults).
func scriptedMill(args []string) int {
	dir := os.Getenv("JVMUP_FAKE_DIR")
	if f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	if os.Getenv("JVMUP_FAKE_BAT") == "1" {
		args = millBat(args)
	}
	// The answers are found without it (nestedIn); "calls" shows it.
	if i := slices.Index(args, noBuildLock); i >= 0 {
		args = slices.Delete(args, i, i+1)
	}
	// Mill 1.x stops before it runs anything when the build's mill-opts
	// hold another flag for running without a daemon than the command line.
	// Mill 0.12.17 (a file "mill0") puts them in front of the command line
	// and reads --no-daemon as a task.
	if i := flagIndex(args); i >= 0 {
		_, err := os.Stat(filepath.Join(dir, "mill0"))
		switch opt := optsFlag("."); {
		case err == nil && opt == "--no-daemon":
			fmt.Fprintln(os.Stderr, "Cannot resolve --no-daemon. Try `mill resolve _` to see what's available.")
			return 1
		case err != nil && opt != "" && opt != args[i]:
			fmt.Fprintln(os.Stderr, "Only one of -i/--interactive, --no-daemon or --no-server may be given")
			return 1
		}
	}
	// Mill reads the flag that runs it without a daemon after --ticker
	// false too, an old Mill on Windows gets none (see taskArgs), and a Mill
	// of unknown version gets -i (see noDaemon); the answers are found with
	// --no-daemon in front.
	if len(args) > 2 && slices.Contains(daemonFree, args[0]) && args[1] == "--ticker" {
		args = append([]string{"--no-daemon"}, args[1:]...)
	}
	if len(args) > 2 && args[0] == "--ticker" {
		if slices.Contains(daemonFree, args[2]) {
			args = append([]string{args[2], args[0], args[1]}, args[3:]...)
		} else {
			args = append([]string{"--no-daemon"}, args...)
		}
	}
	// A selector that lost its commas is a parse error, as in Mill.
	if i := slices.Index(args, "showNamed"); i >= 0 && i+1 < len(args) && strings.Contains(args[i+1], " ") {
		fmt.Fprintf(os.Stderr, "[error] showNamed Parsing exception Position 1:1, found %q\n", args[i+1])
		return 1
	}
	name := ""
	rest := strings.Join(args, " ")
	// A selector of one task name (__.mvnDeps) or of one path (mvnDeps)
	// shows only those tasks of the answer, as Mill does.
	only := func(key string) bool { return true }
	switch selector := args[len(args)-1]; {
	case strings.HasPrefix(selector, "__."):
		only = func(key string) bool { return key[strings.LastIndex(key, ".")+1:] == selector[len("__."):] }
	case !strings.HasPrefix(selector, "{"):
		only = func(key string) bool { return key == selector }
	}
	switch {
	case rest == "-i --version":
		name = "version"
	case rest == "--no-daemon --ticker false resolve __":
		name = "resolve"
	case rest == "--no-daemon --ticker false showNamed __.mvnDeps":
		// Also the run of the name mvnDeps where mill.bat would lose the
		// commas (showSelectors): "show" answers it when there is no
		// "fallback".
		name = "fallback"
		_, noFallback := os.Stat(filepath.Join(dir, "fallback"))
		if _, err := os.Stat(filepath.Join(dir, "show")); err == nil && noFallback != nil {
			name = "show"
		}
	case strings.HasPrefix(rest, "--no-daemon --ticker false --meta-level 1 showNamed "):
		name = "meta"
	case strings.HasPrefix(rest, "--no-daemon --ticker false showNamed "):
		name = "show"
	case strings.HasPrefix(rest, "--no-daemon --ticker false --import mvn:jvmup:jvmup-mill:") && strings.HasSuffix(rest, " jvmup.MillRepositories/write"):
		name = "plugin"
	}
	if data, err := os.ReadFile(filepath.Join(dir, "stderr-"+name)); err == nil && name != "" {
		os.Stderr.Write(data)
	}
	if _, err := os.Stat(filepath.Join(dir, "hang-"+name)); err == nil && name != "" {
		time.Sleep(5 * time.Minute)
	}
	if name == "plugin" {
		return fakePlugin(dir)
	}
	// A file "launchfail-<name>" makes that call fail as a daemon that did
	// not start does, once, or every time when it holds "always".
	if flag := filepath.Join(dir, "launchfail-"+name); name != "" {
		if b, err := os.ReadFile(flag); err == nil {
			if string(b) != "always" {
				os.Remove(flag)
			}
			fmt.Fprintln(os.Stderr, "java.lang.Exception: server launch failed (timeout was 10000ms)")
			fmt.Fprintln(os.Stderr, "Mill launcher failed. See out/mill-launcher/log for details.")
			return 1
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if name == "" || err != nil {
		fmt.Fprintln(os.Stderr, "log line")
		fmt.Fprintln(os.Stderr, "failed: "+rest)
		return 1
	}
	var values map[string]json.RawMessage
	if (name == "show" || name == "fallback" || name == "meta") && json.Unmarshal(data, &values) == nil {
		maps.DeleteFunc(values, func(key string, _ json.RawMessage) bool { return !only(key) })
		data, _ = json.Marshal(values)
	}
	fmt.Fprintln(os.Stderr, "[info] compiling")
	os.Stdout.Write(data)
	return 0
}

// millBat passes args on as mill.bat (1.0.0 to 1.4.1) does when the first
// one is a flag for running without a daemon: it reads the others again
// with for /f "tokens=1*" %%a in ("%*"), where cmd.exe makes a space of each
// ',', ';' and '=' in them, since jvmup quotes every argument.
func millBat(args []string) []string {
	if len(args) == 0 || !slices.Contains(daemonFree, args[0]) {
		return args
	}
	out := []string{args[0]}
	for _, a := range args[1:] {
		out = append(out, strings.NewReplacer(",", " ", ";", " ", "=", " ").Replace(a))
	}
	return out
}

// fakePlugin plays jvmup's plugin: it checks that the plugin's repository
// holds the jar, records the environment it was given in "plugin-env", and
// writes "plugin" (with "ERROR" it fails instead) to the output file; with
// a file "plugin-fails-after" it fails after that.
func fakePlugin(dir string) int {
	var env []string
	for _, k := range []string{envCoursierRepo, envOriginal, envRepository, envCredentials, envMeta, envMetaRepos, envProperties} {
		env = append(env, k+"="+os.Getenv(k))
	}
	u, err := url.Parse(os.Getenv(envRepository))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	root := u.Path
	if runtime.GOOS == "windows" {
		root = strings.TrimPrefix(root, "/") // /C:/Users/...
	}
	jar := filepath.Join(filepath.FromSlash(root), "jvmup", "jvmup-mill", pluginVersion(), "jvmup-mill-"+pluginVersion()+".jar")
	if data, err := os.ReadFile(jar); err != nil || !bytes.Equal(data, pluginJar) {
		fmt.Fprintln(os.Stderr, "no plugin jar at", jar)
		return 1
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin-env"), []byte(strings.Join(env, "\n")), 0o600); err != nil {
		return 1
	}
	data, err := os.ReadFile(filepath.Join(dir, "plugin"))
	if err != nil {
		data = defaultPluginOutput(dir)
	}
	if string(data) == "ERROR" {
		fmt.Fprintln(os.Stderr, "[error] Cannot resolve external module jvmup.MillRepositories https://u:hidden-pw@repo.example/")
		return 1
	}
	if err := os.WriteFile(os.Getenv(envOutput), data, 0o600); err != nil {
		return 1
	}
	if _, err := os.Stat(filepath.Join(dir, "plugin-fails-after")); err == nil {
		// Mill fails after the plugin wrote its output.
		return 1
	}
	return 0
}

// defaultPluginOutput is what the plugin reports for the modules of the
// "show" or "fallback" answer: their repositories task after Maven Central,
// with the credentials of a URL moved to its Authentication, as coursier
// does.
func defaultPluginOutput(dir string) []byte {
	repos := map[string][]pluginRepo{}
	for _, f := range []string{"show", "fallback"} {
		var values map[string]json.RawMessage
		if data, err := os.ReadFile(filepath.Join(dir, f)); err == nil && json.Unmarshal(data, &values) == nil {
			for k, raw := range values {
				name, task := "", k
				if i := strings.LastIndex(k, "."); i >= 0 {
					name, task = k[:i], k[i+1:]
				}
				if repos[name] == nil {
					repos[name] = []pluginRepo{{Type: "maven", Root: "https://repo1.maven.org/maven2"}}
				}
				var rs []string
				if task != "repositories" || json.Unmarshal(raw, &rs) != nil {
					continue
				}
				for _, r := range rs {
					pr := pluginRepo{Type: "maven", Root: redact.URL(r)}
					if user, password, _, ok := urlCredentials(r); ok {
						pr.Auth = &pluginAuth{User: user, Password: password}
					}
					repos[name] = append(repos[name], pr)
				}
			}
		}
	}
	out := pluginOutput{}
	for name, rs := range repos {
		out.Modules = append(out.Modules, pluginModule{Name: name, Exact: true, Repositories: rs})
	}
	// Mill's default repositories: Maven Central.
	out.Defaults = &pluginModule{Name: "defaults", Exact: true, Repositories: []pluginRepo{{Type: "maven", Root: "https://repo1.maven.org/maven2"}}}
	// The meta-build: its repositories task, then Maven Central.
	if os.Getenv(envMeta) == "1" {
		out.Meta = &pluginModule{Name: "mill-build", Exact: true}
		for _, r := range strings.Fields(os.Getenv(envMetaRepos)) {
			pr := pluginRepo{Type: "maven", Root: redact.URL(r)}
			if user, password, _, ok := urlCredentials(r); ok {
				pr.Auth = &pluginAuth{User: user, Password: password}
			}
			out.Meta.Repositories = append(out.Meta.Repositories, pr)
		}
		out.Meta.Repositories = append(out.Meta.Repositories, pluginRepo{Type: "maven", Root: "https://repo1.maven.org/maven2"})
	}
	data, _ := json.Marshal(out)
	return data
}

// scripted sets up the fake Mill with the given answers and returns the
// command to pass as extract.Options.Command and the file of calls.
func scripted(t *testing.T, answers map[string]string) (bin, calls string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range answers {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JVMUP_FAKE_MILL", "script")
	t.Setenv("JVMUP_FAKE_DIR", dir)
	return os.Args[0], filepath.Join(dir, "calls")
}

func callsOf(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

const resolved = `mvnDeps
scalaVersion
compile
core.mvnDeps
core.compileMvnDeps
core.runMvnDeps
core.bomMvnDeps
core.scalaVersion
core.repositories
core.platformSuffix
core.test.mvnDeps
core.test.scalaVersion
a line mill printed with spaces
`

const shown = `{
  "mvnDeps": ["com.lihaoyi:mainargs_2.13:0.7.0"],
  "scalaVersion": "2.13.16",
  "core.mvnDeps": ["org.typelevel::cats-core:2.9.0", "com.lihaoyi::upickle::4.0.0"],
  "core.compileMvnDeps": ["org.slf4j:slf4j-api:2.0.9"],
  "core.runMvnDeps": ["ch.qos.logback:logback-classic:1.5.0;classifier=x"],
  "core.bomMvnDeps": ["org.junit:junit-bom:5.12.2"],
  "core.scalaVersion": "3.3.4",
  "core.repositories": ["https://u:p@repo.example/m2/"],
  "core.platformSuffix": "_sjs1",
  "core.test.mvnDeps": ["org.scalameta::munit:1.0.0", "not a dependency"],
  "core.test.scalaVersion": "3.3.4"
}`

// summarize lists a project's modules as "module: artifact:version:scope".
func summarize(p *model.Project) []string {
	var out []string
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			s := fmt.Sprintf("%s: %s:%s:%s:%s", m.Name, d.Group, d.Artifact, d.Version, d.Scope)
			if d.Kind != model.KindLibrary && d.Kind != "" {
				s += " " + d.Kind
			}
			if d.UncheckedReason != "" {
				s += " (" + d.UncheckedReason + ")"
			}
			out = append(out, s)
		}
	}
	return out
}

// The whole export against a fake Mill: tasks are listed first, only those
// that exist are asked for in one showNamed call, and build plugins come
// from the meta-build.
func TestExtractWithFakeMill(t *testing.T) {
	// The calls below are in the Unix order; TestExtractThroughMillBat and
	// TestTaskArgs cover the Windows one.
	saved := hostOS
	hostOS = "linux"
	t.Cleanup(func() { hostOS = saved })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, calls := scripted(t, map[string]string{
		"version": "Mill Build Tool version 1.4.1\n",
		"resolve": resolved,
		"show":    shown,
		"meta":    `{"mvnDeps":["com.goyeau::mill-scalafix::0.5.0","bad"],"repositories":["https://u:meta-pw@plugins.example/m2/"]}`,
	})
	var log strings.Builder
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	if p.Tool != "mill" || p.ToolVersion != "1.4.1" || p.SchemaVersion != model.SchemaVersion || len(p.Warnings) != 0 {
		t.Errorf("project %+v", p)
	}
	root, _ := filepath.Abs(dir)
	if p.Root != root {
		t.Errorf("root %q, want %q", p.Root, root)
	}
	want := []string{
		"(root): org.scala-lang:scala-library:2.13.16:compile language",
		"(root): com.lihaoyi:mainargs_2.13:0.7.0:compile",
		"core: org.scala-lang:scala3-library_3:3.3.4:compile language",
		"core: org.typelevel:cats-core_3:2.9.0:compile",
		"core: com.lihaoyi:upickle_sjs1_3:4.0.0:compile",
		"core: org.slf4j:slf4j-api:2.0.9:provided",
		"core: ch.qos.logback:logback-classic:1.5.0:runtime",
		"core: org.junit:junit-bom:5.12.2:import bom",
		"core.test: org.scalameta:munit_3:1.0.0:test",
		"core.test: :not a dependency:: (unparsed dependency not a dependency)",
		"mill-build: com.goyeau:mill-scalafix_mill1_3:0.5.0:build plugin",
		"mill-build: :bad:: plugin (unparsed dependency bad)",
		"mill: com.lihaoyi:mill-dist:1.4.1: build",
	}
	if got := summarize(p); !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	core := p.Modules[1]
	if len(core.Repositories) != 2 || core.Repositories[1].ID != "repo.example" || core.ScalaBinaryVersion != "3" {
		t.Errorf("core: %+v", core)
	}
	if got := callsOf(t, calls); !reflect.DeepEqual(got, []string{
		// The command may not read the pin: it is asked which Mill it is.
		// No call starts a Mill daemon (#81).
		"-i --version",
		"--no-daemon --ticker false resolve __",
		"--no-daemon --ticker false showNamed {mvnDeps,scalaVersion,core.mvnDeps,core.compileMvnDeps,core.runMvnDeps,core.bomMvnDeps,core.scalaVersion,core.repositories,core.platformSuffix,core.test.mvnDeps,core.test.scalaVersion}",
		"--no-daemon --ticker false --meta-level 1 showNamed {mvnDeps,repositories}",
		"--no-daemon --ticker false --import mvn:jvmup:jvmup-mill:" + pluginVersion() + " jvmup.MillRepositories/write",
	}) {
		t.Errorf("calls %q", got)
	}
	// The meta-build resolves plugins from its repositories task and Mill's
	// defaults, as the plugin read them, with the credentials of the URL.
	meta := p.Modules[len(p.Modules)-2]
	if meta.Name != "mill-build" || !reflect.DeepEqual(meta.Repositories, []model.Repository{{ID: "plugins.example", URL: "https://plugins.example/m2/"}, model.MavenCentral}) ||
		meta.RepositoriesIncomplete != "" {
		t.Errorf("meta-build %+v", meta)
	}
	env := readFile(t, filepath.Join(os.Getenv("JVMUP_FAKE_DIR"), "plugin-env"))
	if !strings.Contains(env, envMeta+"=1\n") || !strings.Contains(env, envMetaRepos+"=https://u:meta-pw@plugins.example/m2/\n") {
		t.Errorf("plugin environment %s", env)
	}
	if p.Build == nil || len(p.Build.Credentials) != 2 || p.Build.Credentials[1].RepositoryID != "plugins.example" || p.Build.Credentials[1].Password != "meta-pw" {
		t.Errorf("credentials %v", p.Build)
	}
	// -v streams the tool's stderr.
	if !strings.Contains(log.String(), "[info] compiling") {
		t.Errorf("log %q", log.String())
	}
}

// When listing the tasks fails, only mvnDeps is exported, with a warning;
// when that fails too, the export fails with the tool's last output.
func TestExtractFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		goos     string // hostOS; "" for the system the test runs on
		answers  map[string]string
		warnings []string
		err      string
		modules  int
		calls    int
	}{
		{
			name:     "listing fails",
			answers:  map[string]string{"version": "Mill Build Tool version 1.4.1\n", "fallback": `{"core.mvnDeps":["org.slf4j:slf4j-api:2.0.9"]}`, "meta": `{}`},
			warnings: []string{"Mill task listing failed, exporting mvnDeps only: mill resolve __: exit status 1"},
			modules:  1, calls: 5,
		},
		// Only a run that may start a daemon is run again when the daemon
		// did not start: on Windows, Mill 1.0.4 runs with its daemon (see
		// taskArgs).
		{
			name:    "daemon fails to start once",
			goos:    "windows",
			answers: map[string]string{"version": "Mill Build Tool version 1.0.4\n", "launchfail-resolve": "", "resolve": "mvnDeps\n", "show": `{"mvnDeps":["org.slf4j:slf4j-api:2.0.9"]}`, "launchfail-show": "", "meta": `{}`},
			modules: 1, calls: 7,
		},
		{
			name:     "daemon never starts for the listing",
			goos:     "windows",
			answers:  map[string]string{"version": "Mill Build Tool version 1.0.4\n", "launchfail-resolve": "always", "fallback": `{"core.mvnDeps":["org.slf4j:slf4j-api:2.0.9"]}`, "meta": `{}`},
			warnings: []string{"Mill task listing failed, exporting mvnDeps only: mill resolve __: exit status 1"},
			modules:  1, calls: 6,
		},
		{
			name:    "daemon never starts",
			goos:    "windows",
			answers: map[string]string{"version": "Mill Build Tool version 1.0.4\n", "launchfail-resolve": "always", "launchfail-fallback": "always"},
			err:     "mill showNamed __.mvnDeps: exit status 1\njava.lang.Exception: server launch failed",
			calls:   5,
		},
		// A run without a daemon starts none, so the message is not a
		// daemon of its own that did not start: it is not run again.
		{
			name:     "no retry without a daemon",
			goos:     "linux",
			answers:  map[string]string{"version": "Mill Build Tool version 1.4.1\n", "launchfail-resolve": "", "fallback": `{"core.mvnDeps":["org.slf4j:slf4j-api:2.0.9"]}`, "meta": `{}`},
			warnings: []string{"Mill task listing failed, exporting mvnDeps only: mill resolve __: exit status 1"},
			modules:  1, calls: 5,
		},
		{
			name:    "listing and fallback fail",
			answers: map[string]string{"version": "Mill Build Tool version 1.4.1\n"},
			err:     "mill showNamed __.mvnDeps: exit status 1\nlog line\nfailed: --no-daemon --ticker false showNamed __.mvnDeps",
			calls:   3,
		},
		{
			name:    "output is not JSON",
			answers: map[string]string{"version": "Mill Build Tool version 1.4.1\n", "resolve": "mvnDeps\n", "show": "[info] not json", "fallback": "[info] not json"},
			err:     "mill showNamed __.mvnDeps: unexpected output: ",
			calls:   4,
		},
		{
			name:     "no dependency task, meta-build fails",
			answers:  map[string]string{"version": "Mill Build Tool version 1.4.1\n", "resolve": "compile\ncore.compile\n"},
			warnings: []string{"could not read Mill build plugins: mill --meta-level 1 showNamed {mvnDeps,repositories}: exit status 1"},
			calls:    3,
		},
		{
			name: "a form jvmup does not know",
			answers: map[string]string{"version": "Mill Build Tool version 1.4.1\n", "resolve": "core.mvnDeps\n",
				"show": `{"core.mvnDeps":["o:n:1",{"module":"o:m"}]}`, "meta": `{"mvnDeps":[{"module":"o:m"}, 1]}`},
			warnings: []string{"could not read 1 dependency of core.mvnDeps: Mill printed a form jvmup does not know",
				"could not read 2 dependencies of the Mill build plugins: Mill printed a form jvmup does not know"},
			modules: 1, calls: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.goos != "" {
				saved := hostOS
				hostOS = tc.goos
				t.Cleanup(func() { hostOS = saved })
			}
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"build.mill": "package build\n"})
			bin, calls := scripted(t, tc.answers)
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if got := len(callsOf(t, calls)); got != tc.calls {
				t.Errorf("%d calls: %q", got, callsOf(t, calls))
			}
			if tc.err != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.err) {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.Warnings, tc.warnings) || len(p.Modules) != tc.modules {
				t.Errorf("warnings %q, modules %+v", p.Warnings, p.Modules)
			}
			// The version was probed, not pinned: no mill-dist row.
			if want := strings.TrimSpace(strings.TrimPrefix(tc.answers["version"], "Mill Build Tool version ")); p.ToolVersion != want {
				t.Errorf("tool version %q, want %q", p.ToolVersion, want)
			}
			for _, m := range p.Modules {
				for _, d := range m.Dependencies {
					if d.Artifact == "mill-dist" {
						t.Errorf("mill-dist row in %s", m.Name)
					}
				}
			}
		})
	}
}

// noStringForm is the object Mill prints for a dependency that has no string
// form (Mill 1.0.6 and 1.4.2; the parts jvmup does not read are cut).
func noStringForm(group, name, version, cross string) string {
	return `{"dep":{"module":{"organization":{"value":"` + group + `"},"name":{"value":"` + name + `"},"attributes":{}},
		"versionConstraint":"` + version + `","variantSelector":{"$type":"ConfigurationBased","configuration":{"value":""}},
		"publication":{"name":"","type":{"value":""},"ext":{"value":""},"classifier":{"value":""}},"optional0":true},
		"cross":` + cross + `,"force":false}`
}

// The BOM modules of bomModuleDeps, which jvmup's plugin reports, own the
// versions a module leaves out, next to its BOMs and after depManagement;
// not those of processors and compiler plugins, nor of a module without
// them. A module whose repositories failed keeps them (#295).
func TestBOMModuleOwners(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{
		"version": "Mill Build Tool version 1.4.1\n",
		"resolve": "mvnDeps\napp.mvnDeps\napp.depManagement\napp.annotationProcessorsMvnDeps\napp.scalacPluginMvnDeps\napp.test.mvnDeps\nboth.compileMvnDeps\nboth.bomMvnDeps\n",
		"show": `{"app.mvnDeps":["o:a:","o:set:1","o:own:"],"app.depManagement":["o:own:2"],"app.annotationProcessorsMvnDeps":["o:ap:"],"app.scalacPluginMvnDeps":["o:cp:"],
			"app.test.mvnDeps":["o:t:"],"both.compileMvnDeps":["o:a:"],"both.bomMvnDeps":["b:bom:1"],"mvnDeps":["o:r:"]}`,
		"meta": `{}`,
		"plugin": `{"modules":[
			{"name":"app","exact":true,"repositories":[],"bomModules":["platform","libs.bom"]},
			{"name":"app.test","exact":true,"repositories":[]},
			{"name":"both","error":"boom","bomModules":["platform"]},
			{"name":"","exact":true,"repositories":[],"bomModules":["platform"]}]}`,
	})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			if m.Name != "mill" {
				got = append(got, m.Name+" "+d.Artifact+":"+d.Version+" "+d.ManagedBy)
			}
		}
	}
	want := []string{
		"(root) r: bom module platform",
		"app a: bom module platform or module libs.bom", "app set:1 ", "app own:2 dependencyManagement", "app own:2 ", "app cp: ", "app ap: ",
		"app.test t: ",
		"both a: bom b:bom or module platform", "both bom:1 ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A dependency with .optional(), .withConfiguration(...) or
// .withDottyCompat(...) is an object next to the strings of the others; each
// is read, and one of another form is counted, not dropped (#264).
func TestReadDeps(t *testing.T) {
	slf4j := millDep{group: "o", name: "s", version: "1", cross: "none"}
	object := func(cross string) string { return noStringForm("o", "n", "2", cross) }
	for _, tc := range []struct {
		raw    string
		want   []millDep
		unread int
	}{
		{`["o:s:1"]`, []millDep{slf4j}, 0},
		{`[]`, nil, 0},
		{`["o:s:1",` + object(`{"$type":"Constant","value":"","platformed":false}`) + `,"o:s:1"]`,
			[]millDep{slf4j, {group: "o", name: "n", version: "2", cross: "none"}, slf4j}, 0},
		{`[` + object(`{"$type":"Binary","platformed":true}`) + `,` + object(`{"$type":"Full","platformed":false}`) + `]`,
			[]millDep{{group: "o", name: "n", version: "2", cross: "binary", platform: true}, {group: "o", name: "n", version: "2", cross: "full"}}, 0},
		{`[` + object(`{"$type":"Constant","value":"_2.13","platformed":true}`) + `]`,
			[]millDep{{group: "o", name: "n", version: "2", cross: "constant", suffix: "_2.13", platform: true}}, 0},
		{`["not a dependency","o:s:1"]`, []millDep{{unparsed: "not a dependency"}, slf4j}, 0},
		{`["o:s:1",1,{"a":1},` + object(`{"$type":"New"}`) + `,null]`, []millDep{slf4j}, 4},
		{`{"a":1}`, nil, 1},
		{`"a:b:1"`, nil, 1},
	} {
		if got, unread := readDeps(json.RawMessage(tc.raw)); !reflect.DeepEqual(got, tc.want) || unread != tc.unread {
			t.Errorf("%s: %+v and %d unread, want %+v and %d", tc.raw, got, unread, tc.want, tc.unread)
		}
	}
}

func TestDetectAndName(t *testing.T) {
	if (Extractor{}).Name() != "mill" {
		t.Error("name")
	}
	for _, tc := range []struct {
		files map[string]string
		want  bool
	}{
		{map[string]string{"build.mill": ""}, true},
		{map[string]string{"build.mill.scala": ""}, true},
		{map[string]string{"build.sc": ""}, true},
		{map[string]string{"build.sbt": "", "mill": ""}, false},
		{nil, false},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, tc.files)
		if got := (Extractor{}).Detect(dir); got != tc.want {
			t.Errorf("%v: %v", tc.files, got)
		}
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := firstLine("one"); got != "one" {
		t.Error(got)
	}
	var tl tail
	tl.WriteString("a\nb\nc\n")
	if got := tl.Tail(2); got != "b\nc" {
		t.Errorf("tail %q", got)
	}
	if got := tl.Tail(5); got != "a\nb\nc" {
		t.Errorf("tail %q", got)
	}
	for v, want := range map[string]string{"": "", "3.3.4": "3", "2.13.16": "2.13", "2": "2"} {
		if got := scalaBinary(v); got != want {
			t.Errorf("scalaBinary(%q) = %q", v, got)
		}
	}
}

// The lookups follow the Mill that runs; the mill-dist row keeps the pinned
// version (#44). The project's ./mill takes MILL_VERSION over the pin, as
// Mill 1.4.1's script and mill.bat do; a mill on PATH or a given command is
// asked, since Homebrew's launcher runs its own version whatever the build
// pins.
func TestMillVersionThatRuns(t *testing.T) {
	answers := map[string]string{"version": "Mill Build Tool version 1.4.1\n", "resolve": resolved, "show": shown, "meta": `{}`}
	for _, tc := range []struct {
		name, env  string
		launcher   bool
		ran, where string
		probes     int
	}{
		{"./mill with MILL_VERSION", "1.4.1", true, "1.4.1", "", 0},
		{"./mill without MILL_VERSION", "", true, "1.0.6", "", 0},
		{"a command that reports another version", "1.3.1", false, "1.4.1", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.launcher && runtime.GOOS == "windows" {
				t.Skip("./mill is a shell script")
			}
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mill-version": "1.0.6\n", "build.mill": "package build\n"})
			bin, calls := scripted(t, answers)
			t.Setenv("MILL_VERSION", tc.env)
			opts := extract.Options{Command: bin}
			if tc.launcher {
				if err := os.WriteFile(filepath.Join(dir, "mill"), []byte("#!/bin/sh\nexec '"+bin+"' \"$@\"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				opts.Command = ""
			}
			p, err := Extractor{}.Extract(context.Background(), dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			if p.ToolVersion != tc.ran {
				t.Errorf("tool version %q, want %q", p.ToolVersion, tc.ran)
			}
			var dist string
			for _, m := range p.Modules {
				for _, d := range m.Dependencies {
					if d.Artifact == "mill-dist" {
						dist = d.Version
					}
				}
			}
			if dist != "1.0.6" {
				t.Errorf("mill-dist row %q, want the pinned 1.0.6", dist)
			}
			if n := slices.Index(callsOf(t, calls), "-i --version"); (n >= 0) != (tc.probes > 0) {
				t.Errorf("calls %q", callsOf(t, calls))
			}
		})
	}
}

// On Windows the flag for running without a daemon comes after --ticker
// false, so that mill.bat does not turn the commas of a selector into
// spaces (#81); Mill 1.0.0 to 1.0.4, which cannot read it there, run with
// their daemon. Elsewhere it stays in front.
func TestExtractThroughMillBat(t *testing.T) {
	t.Setenv("JVMUP_FAKE_BAT", "1")
	for _, tc := range []struct {
		goos, version string
		show          string // the showNamed call
		warning       bool
	}{
		{"windows", "1.4.1", "--ticker false --no-daemon showNamed {", false},
		{"windows", "1.0.5-native", "--ticker false --no-daemon showNamed {", false},
		{"windows", "1.0.4", "--ticker false showNamed {", false},
		{"windows", "1.0.0-jvm", "--ticker false showNamed {", false},
		// The order of the other systems' launchers, which keep the
		// arguments as they are; mill.bat breaks the selector.
		{"linux", "1.4.1", "--no-daemon --ticker false showNamed {", true},
	} {
		t.Run(tc.goos+" "+tc.version, func(t *testing.T) {
			saved := hostOS
			hostOS = tc.goos
			t.Cleanup(func() { hostOS = saved })
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"build.mill": "package build\n"})
			bin, calls := scripted(t, map[string]string{
				"version": "Mill Build Tool version " + tc.version + "\n",
				"resolve": resolved, "show": shown, "fallback": shown, "meta": `{}`,
			})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(p.Warnings) > 0 && strings.HasPrefix(p.Warnings[0], "Mill task listing failed"); got != tc.warning {
				t.Errorf("warnings %q", p.Warnings)
			}
			if !slices.ContainsFunc(callsOf(t, calls), func(c string) bool { return strings.HasPrefix(c, tc.show) }) {
				t.Errorf("no call %q in %q", tc.show, callsOf(t, calls))
			}
		})
	}
}

// An export cancelled in any of its Mill runs fails with that run's error:
// none is turned into a warning or a fallback, and no later run starts
// (#83).
func TestExtractCancelled(t *testing.T) {
	for _, tc := range []struct{ stage, call string }{
		{"version", "-i --version"},
		{"resolve", "resolve __"},
		{"show", "showNamed {"},
		{"meta", "--meta-level 1"},
		{"plugin", "--import"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
			bin, calls := scripted(t, map[string]string{
				"version": "Mill Build Tool version 1.4.1\n", "resolve": resolved, "show": shown, "fallback": shown, "meta": `{}`,
				"hang-" + tc.stage: "",
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := Extractor{}.Extract(ctx, dir, extract.Options{Command: bin})
				done <- err
			}()
			for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				data, _ := os.ReadFile(calls)
				if strings.Contains(string(data), tc.call) {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("no call %q: %q", tc.call, data)
				}
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("a cancelled export succeeded")
				}
				// It names the cancelled run, without Mill's output.
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tc.call) || strings.Contains(err.Error(), "\n") {
					t.Errorf("error %q", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("Extract did not return after the cancel")
			}
			if got := callsOf(t, calls); !strings.Contains(got[len(got)-1], tc.call) {
				t.Errorf("calls after the cancelled one: %q", got)
			}
		})
	}
}

// A Mill of unknown version (the probe fails, nothing pins one) runs every
// command with -i, the plugin's run included: Mill 0.x reads --no-daemon as
// a task and starts its server to run it (#83).
func TestUnknownVersionRunsWithI(t *testing.T) {
	saved := hostOS
	hostOS = "linux"
	t.Cleanup(func() { hostOS = saved })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"build.mill": "package build\n"})
	bin, calls := scripted(t, map[string]string{"resolve": resolved, "show": shown, "meta": `{}`})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	if p.ToolVersion != "" {
		t.Errorf("tool version %q", p.ToolVersion)
	}
	got := callsOf(t, calls)
	if len(got) != 5 || !strings.HasPrefix(got[4], "-i --ticker false --import mvn:jvmup:jvmup-mill:") {
		t.Errorf("calls %q", got)
	}
	for _, c := range got {
		if !strings.HasPrefix(c, "-i ") {
			t.Errorf("call %q without -i first", c)
		}
	}
}

// A task of the same build that runs jvmup holds the lock on Mill's output
// folder until jvmup ends, so every task run then goes without the lock,
// also one that is run again; every other run keeps it (#263).
func TestNestedRunWithoutLock(t *testing.T) {
	saved := hostOS
	t.Cleanup(func() { hostOS = saved })
	// Behind the flags Mill reads in front of a task.
	nested := regexp.MustCompile(`^(--no-daemon |-i )?--ticker false (--no-daemon )?--no-build-lock [^ ]`)
	for _, tc := range []struct {
		name, goos, pin, build, opts string
		want                         bool
	}{
		{"pinned", "linux", "1.4.2", ".", "", true},
		{"windows", "windows", "1.4.2", ".", "", true},
		{"windows, flag not read", "windows", "1.0.4", ".", "", true},
		// Only a task of Mill 1.x sets the variable.
		{"unknown version", "linux", "", ".", "", true},
		{"refused flag", "linux", "", ".", "--no-daemon", true},
		{"not nested", "linux", "1.4.2", "", "", false},
		{"another build", "linux", "1.4.2", "..", "", false},
		{"no such build", "linux", "1.4.2", "gone", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostOS = tc.goos
			dir := t.TempDir()
			files := map[string]string{"build.mill": "package build\n"}
			if tc.opts != "" {
				files[".mill-opts"] = tc.opts + "\n"
			}
			writeFiles(t, dir, files)
			answers := map[string]string{"resolve": resolved, "show": shown, "meta": `{}`}
			if tc.pin != "" {
				answers["version"] = "Mill Build Tool version " + tc.pin + "\n"
			}
			bin, calls := scripted(t, answers)
			t.Setenv(envBuild, "")
			if tc.build != "" {
				t.Setenv(envBuild, filepath.Join(dir, tc.build))
			}
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Modules) < 3 {
				t.Errorf("modules %q", summarize(p))
			}
			got := callsOf(t, calls)
			if len(got) < 5 || got[0] != "-i --version" {
				t.Fatalf("calls %q", got)
			}
			for _, c := range got[1:] {
				if n := strings.Count(c, noBuildLock); tc.want && (n != 1 || !nested.MatchString(c)) || !tc.want && n != 0 {
					t.Errorf("call %q, want %s: %v", c, noBuildLock, tc.want)
				}
			}
		})
	}
}

// A Mill of unknown version whose mill-opts hold --no-daemon runs the first
// command with -i first, which Mill 0.x reads too: with --no-daemon first,
// Mill 0.12.17 starts its server. Mill 1.x refuses -i next to the
// mill-opts' flag before it runs anything, and the command runs again with
// --no-daemon (#99), as do the later ones, without a refused launch each
// (#112). On Windows, where the flag comes first for an unknown version
// and mill.bat turns commas into spaces, each task name is shown in a run
// of its own, without a comma (#112).
func TestUnknownVersionWithNoDaemonInMillOpts(t *testing.T) {
	plugin := "--no-daemon --ticker false --import mvn:jvmup:jvmup-mill:" + pluginVersion() + " jvmup.MillRepositories/write"
	var exported []string
	for _, tc := range []struct {
		goos  string
		shows []string
	}{
		{"linux", []string{
			"showNamed {mvnDeps,scalaVersion,core.mvnDeps,core.compileMvnDeps,core.runMvnDeps,core.bomMvnDeps,core.scalaVersion,core.repositories,core.platformSuffix,core.test.mvnDeps,core.test.scalaVersion}",
			"--meta-level 1 showNamed {mvnDeps,repositories}",
		}},
		{"windows", []string{
			"showNamed __.mvnDeps", "showNamed __.scalaVersion", "showNamed core.compileMvnDeps", "showNamed core.runMvnDeps",
			"showNamed core.bomMvnDeps", "showNamed core.repositories", "showNamed core.platformSuffix",
			"--meta-level 1 showNamed mvnDeps", "--meta-level 1 showNamed repositories",
		}},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			saved := hostOS
			hostOS = tc.goos
			t.Cleanup(func() { hostOS = saved })
			if tc.goos == "windows" {
				t.Setenv("JVMUP_FAKE_BAT", "1")
			}
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"build.mill": "package build\n", ".mill-opts": "--no-daemon\n"})
			bin, calls := scripted(t, map[string]string{"resolve": resolved, "show": shown, "fallback": shown,
				"meta": `{"mvnDeps":["com.goyeau::mill-scalafix::0.5.0"],"repositories":["https://plugins.example/m2/"]}`})
			var log bytes.Buffer
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, Log: &log})
			if err != nil {
				t.Fatal(err)
			}
			if p.ToolVersion != "" || len(p.Warnings) != 0 {
				t.Errorf("tool version %q, warnings %q", p.ToolVersion, p.Warnings)
			}
			want := []string{"-i --version", "-i --ticker false resolve __", "--no-daemon --ticker false resolve __"}
			for _, show := range tc.shows {
				want = append(want, "--no-daemon --ticker false "+show)
			}
			want = append(want, plugin)
			if got := callsOf(t, calls); !reflect.DeepEqual(got, want) {
				t.Errorf("calls:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
			if n := strings.Count(log.String(), "trying again with --no-daemon"); n != 1 {
				t.Errorf("%d retries: log %q", n, log.String())
			}
			// Both ways export the same.
			got := summarize(p)
			if exported == nil {
				exported = got
			} else if !reflect.DeepEqual(got, exported) {
				t.Errorf("got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(exported, "\n  "))
			}
			if !slices.Contains(got, "mill-build: com.goyeau:mill-scalafix_mill1_3:0.5.0:build plugin") {
				t.Errorf("no build plugin: %q", got)
			}
		})
	}
}

// The pin does not choose the flag when the probe of a given command or a
// mill on PATH failed: that command may run another Mill. With
// MILL_VERSION=0.12.17 and the build's mill-opts --no-daemon, Mill 0.12
// fails the probe, and --no-daemon first, the flag for the pinned 1.4.1,
// starts its server (#112). The pin still names the version reported. The
// build header is read when the meta-build cannot be shown, as for Mill
// 1.0.x, since that Mill may be one; not when it uses $MILL_VERSION, which
// is not known: a pin of 1.4.1 does not say which 1.0.x runs, nor does the
// environment's MILL_VERSION.
func TestPinWithFailedProbe(t *testing.T) {
	const plugin = "mill-build: com.example:mill-plugin_mill1_3:0.3.0:build plugin"
	for _, tc := range []struct {
		name, opts string
		mill0      bool
		goos       string
		noMeta     bool
		header     string
		plugins    []string
		warnings   []string
	}{
		{name: "Mill 0.12 with mill-opts --no-daemon", opts: "--no-daemon\n", mill0: true, goos: "linux"},
		{name: "Mill 1.x", goos: "linux"},
		{name: "Mill 1.x on Windows", goos: "windows"},
		{name: "Mill 1.0.x", goos: "linux", noMeta: true, plugins: []string{plugin}},
		{name: "Mill 1.0.x, header with $MILL_VERSION", goos: "linux", noMeta: true, header: "$MILL_VERSION",
			warnings: []string{"could not read Mill build plugins: mill --meta-level 1 showNamed {mvnDeps,repositories}: exit status 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := hostOS
			hostOS = tc.goos
			t.Cleanup(func() { hostOS = saved })
			if tc.goos == "windows" {
				t.Setenv("JVMUP_FAKE_BAT", "1")
			}
			t.Setenv("MILL_VERSION", "1.0.6")
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", ".mill-opts": tc.opts,
				"build.mill": "//| mvnDeps:\n//| - com.example::mill-plugin::" + cmp.Or(tc.header, "0.3.0") + "\npackage build\n"})
			answers := map[string]string{"resolve": resolved, "show": shown, "fallback": shown, "meta": `{}`}
			if tc.mill0 {
				answers["mill0"] = ""
			}
			if tc.noMeta {
				delete(answers, "meta")
			}
			bin, calls := scripted(t, answers)
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			for _, c := range callsOf(t, calls) {
				if !strings.HasPrefix(c, "-i ") {
					t.Errorf("call %q without -i first", c)
				}
			}
			if tc.mill0 {
				if err == nil {
					t.Fatalf("Mill 0.12 exported the build: %+v", p)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.ToolVersion != "1.4.1" || !reflect.DeepEqual(p.Warnings, tc.warnings) || len(p.Modules) < 3 {
				t.Errorf("tool version %q, warnings %q, modules %+v", p.ToolVersion, p.Warnings, p.Modules)
			}
			var plugins []string
			for _, d := range summarize(p) {
				if strings.HasPrefix(d, "mill-build: ") {
					plugins = append(plugins, d)
				}
			}
			if !reflect.DeepEqual(plugins, tc.plugins) {
				t.Errorf("plugins %q, want %q", plugins, tc.plugins)
			}
		})
	}
}

// A Mill 0.x refusal, or any other failure, of a run with -i is not taken
// for Mill 1.x's: the command does not run again with --no-daemon (#99).
func TestNoDaemonRetryOnlyOnRefusal(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-opts": "--no-daemon\n"})
	bin, calls := scripted(t, map[string]string{"mill0": "", "resolve": resolved})
	if _, _, err := runMill(context.Background(), dir, bin, nil, nil, "-i", "--ticker", "false", "resolve", "__"); err == nil {
		t.Fatal("no error")
	}
	if got := callsOf(t, calls); len(got) != 1 {
		t.Errorf("calls %q", got)
	}
}
