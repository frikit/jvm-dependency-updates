package metadata

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Mill's launcher reads mill-jvm-opts from the first of .mill-jvm-opts,
// .config/mill-jvm-opts (Mill 1.1.7 and later) and the build header, one
// option a line or item (checked with Mill 1.0.6 and 1.4.1 through logging
// proxies, with and without the daemon).
func TestMillJVMOptionFiles(t *testing.T) {
	const host = "-Dhttps.proxyHost="
	for _, tc := range []struct {
		name   string
		files  map[string]string
		env    map[string]string
		want   string // https.proxyHost, "" for none
		source string
	}{
		{"file", map[string]string{".mill-version": "1.4.1", ".mill-jvm-opts": "# proxy\n" + host + "file.example\r\n"}, nil,
			"file.example", ".mill-jvm-opts"},
		{".config", map[string]string{".mill-version": "1.4.1", ".config/mill-jvm-opts": host + "config.example\n"}, nil,
			"config.example", ".config/mill-jvm-opts"},
		{".config from 1.1.7", map[string]string{".mill-version": "1.1.7-jvm", ".config/mill-jvm-opts": host + "config.example\n"}, nil,
			"config.example", ".config/mill-jvm-opts"},
		{".config not before 1.1.7", map[string]string{".mill-version": "1.1.6", ".config/mill-jvm-opts": host + "config.example\n"}, nil,
			"", ""},
		{".config, unknown version", map[string]string{".config/mill-jvm-opts": host + "config.example\n"}, nil,
			"config.example", ".config/mill-jvm-opts"},
		{"an empty file hides the rest", map[string]string{".mill-version": "1.4.1", ".mill-jvm-opts": "\n",
			".config/mill-jvm-opts": host + "config.example\n", "build.mill": "//| mill-jvm-opts: " + host + "header.example\n"}, nil,
			"", ""},
		{"file over header", map[string]string{"build.mill": "//| mill-version: 1.4.1\n//| mill-jvm-opts: [\"" + host + "header.example\"]\npackage build\n",
			".mill-jvm-opts": host + "file.example\n"}, nil,
			"file.example", ".mill-jvm-opts"},
		{"header list", map[string]string{"build.mill": "//| mill-version: 1.4.1\n//| mill-jvm-opts:\n//| - " + host + "$PROXY_HOST\n//| - -Dhttps.proxyPort=${PROXY_PORT}\npackage build\n"},
			map[string]string{"PROXY_HOST": "header.example", "PROXY_PORT": "3128"},
			"header.example", "mill-jvm-opts in the header of build.mill"},
		{"header string", map[string]string{"build.mill": "//| mill-version: 1.0.6\n//| mill-jvm-opts: " + host + "one.example\npackage build\n"}, nil,
			"one.example", "mill-jvm-opts in the header of build.mill"},
		{"header with an unset variable", map[string]string{"build.mill": "//| mill-version: 1.4.1\n//| mill-jvm-opts: [\"" + host + "$UNSET_HOST\"]\n"}, nil,
			"", ""},
		{"build.mill.yaml", map[string]string{"build.mill.yaml": "mill-version: 1.4.1\nmill-jvm-opts: [\"" + host + "yaml.example\"]\n",
			"build.mill": "//| mill-jvm-opts: " + host + "header.example\n"}, nil,
			"yaml.example", "mill-jvm-opts in build.mill.yaml"},
		{"build.sc before 1.1", map[string]string{".mill-version": "1.0.6", "build.sc": "//| mill-jvm-opts: " + host + "sc.example\n"}, nil,
			"sc.example", "mill-jvm-opts in the header of build.sc"},
		{"build.sc not read by 1.1", map[string]string{".mill-version": "1.1.0", "build.sc": "//| mill-jvm-opts: " + host + "sc.example\n"}, nil,
			"", ""},
		{"build.mill.yaml not read before 1.1", map[string]string{".mill-version": "1.0.6", "build.mill.yaml": "mill-jvm-opts: " + host + "yaml.example\n"}, nil,
			"", ""},
		// Mill passes a line as one option: the JVM sees one property.
		{"one option a line", map[string]string{".mill-version": "1.4.1", ".mill-jvm-opts": host + "a.example -Dhttps.proxyPort=1\n"}, nil,
			"a.example -Dhttps.proxyPort=1", ".mill-jvm-opts"},
		{"Mill's variables", map[string]string{".mill-version": "1.4.1", ".mill-jvm-opts": host + "v$MILL_VERSION.example\n"}, map[string]string{"MILL_VERSION": "1.4.1-jvm"},
			"v1.4.1.example", ".mill-jvm-opts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			getenv := func(k string) string { return tc.env[k] }
			p, ok := jvmProxyProperties("mill", dir, t.TempDir(), getenv)["https.proxyHost"]
			if p.value != tc.want || ok != (tc.want != "") || p.source != tc.source {
				t.Errorf("%v (set %v), want %q from %q", p, ok, tc.want, tc.source)
			}
		})
	}
	opts, _, _ := millJVMOptions(t.TempDir(), func(string) string { return "" })
	if opts != nil {
		t.Errorf("no files: %q", opts)
	}
	if opts, source, _ := millJVMOptions("", func(string) string { return "" }); opts != nil || source != "" {
		t.Errorf("no directory: %q %q", opts, source)
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"build.mill": "//| mill-jvm-opts: [\n"})
	if opts, source, _ := millJVMOptions(dir, func(string) string { return "" }); opts != nil || source != "" {
		t.Errorf("a header Mill cannot read: %q %q", opts, source)
	}
	writeFiles(t, dir, map[string]string{".mill-jvm-opts": "-Dwhere=$PWD|$PWD_URI|$WORKSPACE|$$|${$}\n"})
	abs, _ := filepath.Abs(dir)
	opts, _, _ = millJVMOptions(dir, func(string) string { return "" })
	uri := "file://" + filepath.ToSlash(abs) + "/"
	if runtime.GOOS == "windows" {
		uri = "file:///" + filepath.ToSlash(abs) + "/"
	}
	if want := "-Dwhere=" + abs + "|" + uri + "|" + abs + "|$|$"; len(opts) != 1 || opts[0] != want {
		t.Errorf("variables: %q\nwant %q", opts, want)
	}
	if got := millHeader("#!/usr/bin/env mill\n//| a: 1\n//|\n//| b: 2\npackage build\n//| c: 3\n"); got != "a: 1\n\nb: 2" {
		t.Errorf("header %q", strings.ReplaceAll(got, "\n", `\n`))
	}
}

// A mill-jvm-opts or mill-opts file, or root build file, that exists but
// cannot be read stops Mill's launcher (checked with Mill 1.4.1:
// AccessDeniedException, "Mill launcher failed"): jvmup takes no options
// from it nor from a later source, and warns (#169). Before, it went on to
// the next source without a word. A .config folder that cannot be searched
// hides its file, as Mill's Files.exists finds none there (checked with
// Mill 1.4.1: it goes on to the build header).
func TestMillUnreadableOptionFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file the user cannot read")
	}
	// readSettings reads the environment's MILL_VERSION.
	t.Setenv("MILL_VERSION", "")
	const host = "-Dhttps.proxyHost="
	getenv := func(string) string { return "" }
	for _, tc := range []struct {
		name   string
		files  map[string]string
		chmod  string
		unread string // the file named, "" for none
		want   string // https.proxyHost, "" for none
	}{
		{"file", map[string]string{".mill-version": "1.4.1", ".mill-jvm-opts": host + "file.example\n", ".config/mill-jvm-opts": host + "config.example\n",
			"build.mill": "//| mill-jvm-opts: " + host + "header.example\n"}, ".mill-jvm-opts", ".mill-jvm-opts", ""},
		{".config file", map[string]string{".mill-version": "1.4.1", ".config/mill-jvm-opts": host + "config.example\n",
			"build.mill": "//| mill-jvm-opts: " + host + "header.example\n"}, ".config/mill-jvm-opts", ".config/mill-jvm-opts", ""},
		{"header", map[string]string{".mill-version": "1.4.1", "build.mill.yaml": "mill-jvm-opts: " + host + "yaml.example\n",
			"build.mill": "//| mill-jvm-opts: " + host + "header.example\n"}, "build.mill.yaml", "build.mill.yaml", ""},
		{".config folder", map[string]string{".mill-version": "1.4.1", ".config/mill-jvm-opts": host + "config.example\n",
			"build.mill": "//| mill-jvm-opts: " + host + "header.example\n"}, ".config", "", "header.example"},
		{"not reached", map[string]string{".mill-version": "1.4.1", ".mill-jvm-opts": host + "file.example\n", ".config/mill-jvm-opts": host + "config.example\n"},
			".config/mill-jvm-opts", "", "file.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			path := filepath.Join(dir, filepath.FromSlash(tc.chmod))
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(path, 0o755) })
			_, _, unread := millJVMOptions(dir, getenv)
			p := jvmProxyProperties("mill", dir, t.TempDir(), getenv)["https.proxyHost"]
			if unread != tc.unread || p.value != tc.want {
				t.Errorf("unread %q, proxy %v; want %q, %q", unread, p, tc.unread, tc.want)
			}
			s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "mill", ProjectDir: dir})
			warned := slices.ContainsFunc(s.warnings, func(w string) bool {
				return strings.Contains(w, filepath.Join(dir, tc.chmod)+" cannot be read: Mill's launcher stops on it")
			})
			if err != nil || warned != (tc.unread != "") {
				t.Errorf("warnings %q, %v", s.warnings, err)
			}
		})
	}
	// mill-opts is looked for the same way.
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1", ".config/mill-opts": "--no-daemon\n"})
	path := filepath.Join(dir, ".config", "mill-opts")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })
	if _, _, unread := millConfig(dir, "mill-opts", getenv); unread != ".config/mill-opts" {
		t.Errorf("mill-opts: unread %q", unread)
	}
	if w := optionFileWarnings("mill", dir, getenv, mavenEnv{}); len(w) != 1 || !strings.HasPrefix(w[0], path+" cannot be read: Mill's launcher stops on it;") {
		t.Errorf("mill-opts: %q", w)
	}
	// Mill 1.0's launcher takes an option file it cannot read as empty
	// (its readOptsFileLines catches FileNotFoundException; read from the
	// class files of 1.0.6), and does not go on to the build header either;
	// with an unknown version, both are said.
	dir = t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-jvm-opts": host + "file.example\n", "build.sc": "//| mill-jvm-opts: " + host + "header.example\n"})
	path = filepath.Join(dir, ".mill-jvm-opts")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })
	for v, says := range map[string]string{"1.0.6": "Mill 1.0's launcher takes it as empty;", "": "Mill's launcher stops on it (Mill 1.0's takes it as empty);", "1.1.0-jvm": "Mill's launcher stops on it;"} {
		env := func(k string) string {
			if k == "MILL_VERSION" {
				return v
			}
			return ""
		}
		if w := optionFileWarnings("mill", dir, env, mavenEnv{}); len(w) != 1 || !strings.HasPrefix(w[0], path+" cannot be read: "+says) {
			t.Errorf("%q: %q", v, w)
		}
		if opts, _, unread := millJVMOptions(dir, env); opts != nil || unread != ".mill-jvm-opts" {
			t.Errorf("%q: %q, unread %q", v, opts, unread)
		}
	}
	// Mill 1.0 reads no .config/mill-jvm-opts, so with an unknown version
	// only the stop is said for one.
	dir = t.TempDir()
	writeFiles(t, dir, map[string]string{".config/mill-jvm-opts": host + "config.example\n"})
	path = filepath.Join(dir, ".config", "mill-jvm-opts")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })
	if w := optionFileWarnings("mill", dir, getenv, mavenEnv{}); len(w) != 1 || !strings.HasPrefix(w[0], path+" cannot be read: Mill's launcher stops on it; jvmup") {
		t.Errorf(".config, unknown version: %q", w)
	}
}

// The JVM and tool option files of a Maven or sbt build that exist but
// cannot be read are named in a warning (#169): Maven 3.10.3 stops on
// .mvn/maven.config ("AccessDeniedException") and its launcher goes on
// without .mvn/jvm.config; sbt 2.1.3's launcher goes on without .jvmopts
// and .sbtopts ("Permission denied"). jvmup used none of their options and
// masked none of their values without a word. The files of another tool,
// and a file that is not there, give none.
func TestUnreadableOptionFilesWarn(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file the user cannot read")
	}
	// readSettings reads the environment's MILL_VERSION.
	t.Setenv("MILL_VERSION", "")
	dir := t.TempDir()
	files := []string{".mvn/jvm.config", ".mvn/maven.config", ".jvmopts", ".sbtopts", ".mill-jvm-opts"}
	for _, f := range files {
		writeFiles(t, dir, map[string]string{f: "-Dcorp.password=Opt-Secret-169\n"})
		path := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(path, 0o644) })
	}
	getenv := func(string) string { return "" }
	named := func(ws []string, f, says string) bool {
		return slices.ContainsFunc(ws, func(w string) bool {
			return strings.HasPrefix(w, filepath.Join(dir, filepath.FromSlash(f))+" cannot be read: "+says)
		})
	}
	maven := optionFileWarnings("maven", dir, getenv, mavenEnv{})
	if len(maven) != 2 || !named(maven, ".mvn/maven.config", "Maven stops on it") || !named(maven, ".mvn/jvm.config", "Maven's launcher goes on without it") {
		t.Errorf("maven: %q", maven)
	}
	sbt := optionFileWarnings("sbt", dir, getenv, mavenEnv{})
	if len(sbt) != 2 || !named(sbt, ".jvmopts", "sbt's launcher goes on") || !named(sbt, ".sbtopts", "sbt's launcher goes on") {
		t.Errorf("sbt: %q", sbt)
	}
	for _, tool := range []string{"gradle", "scala-cli", ""} {
		if w := optionFileWarnings(tool, dir, getenv, mavenEnv{}); len(w) != 0 {
			t.Errorf("%q: %q", tool, w)
		}
	}
	if w := optionFileWarnings("sbt", t.TempDir(), getenv, mavenEnv{}); len(w) != 0 {
		t.Errorf("no files: %q", w)
	}
	if w := optionFileWarnings("maven", "", getenv, mavenEnv{}); len(w) != 0 {
		t.Errorf("no folder: %q", w)
	}
	// A module run alone reads the .mvn folder of the nearest parent that
	// has one, as Maven 3.10.3's bin/mvn finds it (checked: its
	// .mvn/jvm.config and .mvn/maven.config apply to the module's run).
	module := filepath.Join(dir, "module")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if w := optionFileWarnings("maven", module, getenv, mavenEnv{}); len(w) != 2 || !named(w, ".mvn/maven.config", "Maven stops on it") {
		t.Errorf("module: %q", w)
	}
	s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "sbt", ProjectDir: dir})
	if err != nil || !named(s.warnings, ".sbtopts", "sbt's launcher goes on") {
		t.Errorf("readSettings: %q, %v", s.warnings, err)
	}
}

// On Linux the ./mill scripts of Mill 1.1 and later run the native launcher
// only on a glibc at least as new as the one they name, as the first line
// of "ldd --version" gives it (bootstrap scripts of Mill 1.0.0 to 1.4.1).
func TestMillNativeLauncherGlibc(t *testing.T) {
	check := func(required string) string {
		return "#!/usr/bin/env sh\ncheck_glibc_version() {\n  required_version=\"" + required + "\"\n" +
			"  glibc_version=$(ldd --version 2>/dev/null | head -n 1 | grep -oE '[0-9]+\\.[0-9]+$' || echo \"\")\n}\n"
	}
	old := glibcVersion
	t.Cleanup(func() { glibcVersion = old })
	// The real probe runs whatever ldd the host has, if any; its output is
	// not checked here.
	t.Logf("ldd --version on %s: %q", runtime.GOOS, old())
	for _, tc := range []struct {
		script, ldd, goos string
		want              bool
	}{
		{check("2.43"), "ldd (GNU libc) 2.43", "linux", true},
		{check("2.43"), "ldd (Ubuntu GLIBC 2.39-0ubuntu8.4) 2.39", "linux", false},
		{check("2.43"), "ldd (GNU libc) 2.44", "linux", true},
		{check("2.43"), "ldd (GNU libc) 3.1", "linux", true},
		{check("2.39"), "ldd (Ubuntu GLIBC 2.39-0ubuntu8.4) 2.39", "linux", true},
		{check("2.39"), "ldd (GNU libc) 2.38", "linux", false},
		// musl's ldd writes its version to standard error.
		{check("2.39"), "", "linux", false},
		// The script's grep needs the version at the very end of the line.
		{check("2.39"), "ldd (GNU libc) 2.40 ", "linux", false},
		// The scripts of Mill 1.0.x check nothing.
		{"#!/usr/bin/env sh\nset_artifact_suffix(){\n", "", "linux", true},
		{check("2.43"), "", "darwin", true},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"mill": tc.script, ".mill-version": "1.4.1\n"})
		glibcVersion = func() string { return tc.ldd }
		if got := millNativeLauncher(dir, tc.goos, func(string) string { return "" }); got != tc.want {
			t.Errorf("%s, ldd %q, script %.60q: native %v, want %v", tc.goos, tc.ldd, tc.script, got, tc.want)
		}
	}
	if _, _, ok := millNeedsGlibc([]byte("check_glibc_version() {\n")); ok {
		t.Error("a check without a version")
	}
}
