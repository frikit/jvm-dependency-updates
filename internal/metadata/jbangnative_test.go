package metadata

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// With JBANG_USE_NATIVE=true the jbang script runs the native binary
// beside it, and without one jbang.jar (observed with JBang 0.145.0: the
// distribution without the binary warned and ran the JVM). With neither
// beside the jbang on PATH (a shim), or no jbang on PATH, jvmup cannot
// tell. The version comes from version.txt or jbang.jar's manifest (#183).
func TestReadJBangRuntime(t *testing.T) {
	saved := lookPath
	t.Cleanup(func() { lookPath = saved })
	binary := "jbang.bin-" + jbangOS(runtime.GOOS) + "-" + jbangArch(runtime.GOOS, runtime.GOARCH)
	generic := "jbang.bin"
	if runtime.GOOS == "windows" {
		binary = "jbang.bin-windows-" + jbangWindowsArch(runtime.GOARCH) + ".exe"
		generic = "jbang.bin.exe"
	}
	write := func(t *testing.T, dir, name string, mode os.FileMode, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, mode); err != nil {
			t.Fatal(err)
		}
	}
	jar := func(manifest string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, _ := z.Create("META-INF/MANIFEST.MF")
		w.Write([]byte(manifest))
		z.Close()
		return b.Bytes()
	}
	for _, tc := range []struct {
		name    string
		value   string
		beside  map[string][]byte
		above   string // version.txt above bin
		want    jbangRun
		version string
	}{
		{name: "unset", beside: map[string][]byte{binary: nil, "jbang.jar": nil}},
		{name: "not true", value: "TRUE", beside: map[string][]byte{binary: nil}},
		{name: "binary", value: "true", beside: map[string][]byte{binary: nil, "jbang.jar": nil}, want: jbangNative},
		{name: "generic binary", value: "true", beside: map[string][]byte{generic: nil}, want: jbangNative},
		{name: "version.txt", value: "true", beside: map[string][]byte{binary: nil}, above: "0.145.0\n", want: jbangNative, version: "0.145.0"},
		{name: "manifest", value: "true", beside: map[string][]byte{binary: nil, "jbang.jar": jar("Manifest-Version: 1.0\r\nJBang-Version: 0.139.0\r\n")}, want: jbangNative, version: "0.139.0"},
		// Scripts before 0.133.0 do not read JBANG_USE_NATIVE.
		{name: "old script", value: "true", beside: map[string][]byte{binary: nil}, above: "0.132.0", want: jbangJVM},
		{name: "jar only", value: "true", beside: map[string][]byte{"jbang.jar": nil}, want: jbangJVM},
		{name: "jar in .jbang", value: "true", beside: map[string][]byte{filepath.Join(".jbang", "jbang.jar"): nil}, want: jbangJVM},
		{name: "shim", value: "true", want: jbangUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dist := t.TempDir()
			dir := filepath.Join(dist, "bin")
			write(t, dir, "jbang", 0o755, nil)
			for n, data := range tc.beside {
				write(t, dir, n, 0o755, data)
			}
			if tc.above != "" {
				write(t, dist, "version.txt", 0o644, []byte(tc.above))
			}
			lookPath = func(string) (string, error) { return filepath.Join(dir, "jbang"), nil }
			env := map[string]string{"JBANG_USE_NATIVE": tc.value}
			run, v := readJBangRuntime(func(n string) string { return env[n] }, runtime.GOOS, runtime.GOARCH)
			if run != tc.want || v != tc.version {
				t.Errorf("run %v %q, want %v %q", run, v, tc.want, tc.version)
			}
		})
	}
	t.Run("no jbang on PATH", func(t *testing.T) {
		lookPath = func(string) (string, error) { return "", errors.New("not found") }
		if run, _ := readJBangRuntime(func(string) string { return "true" }, runtime.GOOS, runtime.GOARCH); run != jbangUnknown {
			t.Errorf("run %v, want unknown", run)
		}
	})
	if runtime.GOOS == "windows" {
		return
	}
	t.Run("binary not executable", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "jbang", 0o755, nil)
		write(t, dir, binary, 0o644, nil)
		write(t, dir, "jbang.jar", 0o644, nil)
		lookPath = func(string) (string, error) { return filepath.Join(dir, "jbang"), nil }
		if run, _ := readJBangRuntime(func(string) string { return "true" }, runtime.GOOS, runtime.GOARCH); run != jbangJVM {
			t.Errorf("run %v, want jbang.jar", run)
		}
	})
	t.Run("symbolic link", func(t *testing.T) {
		dist, link := t.TempDir(), t.TempDir()
		write(t, dist, "jbang", 0o755, nil)
		write(t, dist, binary, 0o755, nil)
		if err := os.Symlink(filepath.Join(dist, "jbang"), filepath.Join(link, "jbang")); err != nil {
			t.Skip(err)
		}
		write(t, link, "jbang.jar", 0o644, nil)
		lookPath = func(string) (string, error) { return filepath.Join(link, "jbang"), nil }
		if run, _ := readJBangRuntime(func(string) string { return "true" }, runtime.GOOS, runtime.GOARCH); run != jbangNative {
			t.Errorf("run %v, want the binary beside the script the link names", run)
		}
	})
}

func TestJBangPlatformNames(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, os, arch string }{
		{"darwin", "arm64", "mac", "aarch64"},
		{"darwin", "amd64", "mac", "x64"},
		{"linux", "386", "", "x32"},
		{"linux", "s390x", "", "s390x"},
		{"aix", "ppc64", "aix", "ppc64"},
		{"linux", "ppc64", "", ""},
		{"freebsd", "amd64", "", "x64"},
	} {
		if tc.os != "" {
			if got := jbangOS(tc.goos); got != tc.os {
				t.Errorf("%s: os %q, want %q", tc.goos, got, tc.os)
			}
		}
		if got := jbangArch(tc.goos, tc.goarch); got != tc.arch {
			t.Errorf("%s/%s: arch %q, want %q", tc.goos, tc.goarch, got, tc.arch)
		}
	}
	if jbangWindowsArch("arm64") != "aarch64" || jbangWindowsArch("amd64") != "x64" {
		t.Error("Windows arch")
	}
}

// JBang's native binary reads only JBANG_JAVA_OPTIONS, itself: split at
// Java's \s, a word in quotes skipped, and no SOCKS user from -Duser.name;
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and _JAVA_OPTIONS are not read
// (observed with JBang 0.145.0's macOS binary through logging SOCKS
// proxies). Kotlin scripts keep their JVM (#183).
func TestJBangNativeJVMProperties(t *testing.T) {
	clearProxyEnv(t)
	saved := jbangRuntime
	t.Cleanup(func() { jbangRuntime = saved })
	run, ver := jbangNative, ""
	jbangRuntime = func(func(string) string, string, string) (jbangRun, string) { return run, ver }
	t.Setenv("JAVA_TOOL_OPTIONS", "-DsocksProxyHost=tool -Da=tool")
	t.Setenv("JDK_JAVA_OPTIONS", "-DsocksProxyHost=jdk -Db=jdk")
	t.Setenv("_JAVA_OPTIONS", "-DsocksProxyHost=last -Dd=last")
	t.Setenv("JAVA_OPTS", "-DsocksProxyHost=kotlin")
	t.Setenv("JBANG_JAVA_OPTIONS", "\v-DsocksProxyHost=jbang\v-DsocksProxyPort=1081\f\"-DsocksProxyPort=1\" -Duser.name=someone -Dflag")
	props := jvmProxyProperties("jbang", "", "", os.Getenv)
	want := map[string]string{"socksProxyHost": "jbang", "socksProxyPort": "1081", "flag": ""}
	if len(props) != len(want) {
		t.Errorf("properties %+v, want %v", props, want)
	}
	for k, v := range want {
		if p, ok := props[k]; !ok || p.value != v || p.source != "JBANG_JAVA_OPTIONS" {
			t.Errorf("%s: %+v, want %q from JBANG_JAVA_OPTIONS", k, p, v)
		}
	}
	if got := jvmProxyProperties("kotlin", "", "", os.Getenv)["socksProxyHost"]; got.value != "last" {
		t.Errorf("kotlin: %+v, want _JAVA_OPTIONS", got)
	}
	// A binary from before 0.140.0 reads none.
	ver = "0.139.0"
	if props := jvmProxyProperties("jbang", "", "", os.Getenv); len(props) != 0 {
		t.Errorf("0.139.0: %+v, want none", props)
	}
	// Unknown: the JVM's sources, JBANG_JAVA_OPTIONS among them.
	run, ver = jbangUnknown, ""
	// On Windows only space and tab end a word of java's command line
	// (windowsArgs): the words between \v and \f are one, which is no option.
	port := "1081"
	if runtime.GOOS == "windows" {
		port = ""
	}
	props = jvmProxyProperties("jbang", "", "", os.Getenv)
	if props["socksProxyHost"].value != "last" || props["a"].value != "tool" || props["socksProxyPort"].value != port || props["user.name"].value != "someone" {
		t.Errorf("unknown: %+v, want socksProxyPort %q", props, port)
	}
	t.Setenv("JBANG_JAVA_OPTIONS", "-DsocksProxyHost=jbang -DsocksProxyPort=1082")
	props = jvmProxyProperties("jbang", "", "", os.Getenv)
	if props["socksProxyHost"].value != "last" || props["socksProxyPort"].value != "1082" {
		t.Errorf("unknown, words at spaces: %+v", props)
	}
}

// A scripts build's JBang repositories go direct when only
// JAVA_TOOL_OPTIONS names a SOCKS proxy and JBang runs natively, and
// through the SOCKS proxy of JBANG_JAVA_OPTIONS (#183).
func TestJBangNativeSocksProxy(t *testing.T) {
	saved := jbangRuntime
	t.Cleanup(func() { jbangRuntime = saved })
	jbangRuntime = func(func(string) string, string, string) (jbangRun, string) { return jbangNative, "" }
	for _, tc := range []struct {
		variable string
		through  bool
	}{
		{"JAVA_TOOL_OPTIONS", false},
		{"JBANG_JAVA_OPTIONS", true},
	} {
		t.Run(tc.variable, func(t *testing.T) {
			clearProxyEnv(t)
			for _, k := range []string{"JAVA_TOOL_OPTIONS", "JBANG_JAVA_OPTIONS"} {
				t.Setenv(k, "")
			}
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, fixture) }))
			t.Cleanup(origin.Close)
			o, _ := url.Parse(origin.URL)
			socks, seen := socksServer(t, o.Host, "")
			sh, sp, _ := net.SplitHostPort(socks)
			t.Setenv(tc.variable, "-DsocksProxyHost="+sh+" -DsocksProxyPort="+sp+" -DsocksNonProxyHosts=")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scripts"})
			repo := model.Repository{ID: "r", URL: origin.URL + "/m2/", Client: model.ClientJBang}
			if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
				t.Fatal(err)
			}
			if got := len(seen()) > 0; got != tc.through {
				t.Errorf("through SOCKS %v, want %v", got, tc.through)
			}
		})
	}
}

// When jvmup cannot tell whether JBang runs natively, a warning says so
// (#183).
func TestJBangUnknownWarning(t *testing.T) {
	clearProxyEnv(t)
	saved := jbangRuntime
	t.Cleanup(func() { jbangRuntime = saved })
	for _, run := range []jbangRun{jbangJVM, jbangNative, jbangUnknown} {
		jbangRuntime = func(func(string) string, string, string) (jbangRun, string) { return run, "" }
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scripts"})
		got := strings.Contains(strings.Join(c.Warnings(), "\n"), "cannot tell whether JBang runs its native binary")
		if got != (run == jbangUnknown) {
			t.Errorf("run %v: warning %v", run, got)
		}
	}
}
