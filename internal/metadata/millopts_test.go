package metadata

import (
	"path/filepath"
	"runtime"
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
	opts, _ := millJVMOptions(t.TempDir(), func(string) string { return "" })
	if opts != nil {
		t.Errorf("no files: %q", opts)
	}
	if opts, source := millJVMOptions("", func(string) string { return "" }); opts != nil || source != "" {
		t.Errorf("no directory: %q %q", opts, source)
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"build.mill": "//| mill-jvm-opts: [\n"})
	if opts, source := millJVMOptions(dir, func(string) string { return "" }); opts != nil || source != "" {
		t.Errorf("a header Mill cannot read: %q %q", opts, source)
	}
	writeFiles(t, dir, map[string]string{".mill-jvm-opts": "-Dwhere=$PWD|$PWD_URI|$WORKSPACE|$$|${$}\n"})
	abs, _ := filepath.Abs(dir)
	opts, _ = millJVMOptions(dir, func(string) string { return "" })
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
	// The real probe: a version line on glibc, "" elsewhere.
	if v := old(); v != "" && !lddVersion.MatchString(v) && runtime.GOOS != "linux" {
		t.Errorf("ldd --version on %s: %q", runtime.GOOS, v)
	}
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
