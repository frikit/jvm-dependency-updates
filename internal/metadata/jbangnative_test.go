package metadata

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// With JBANG_USE_NATIVE=true the jbang script runs the native binary
// beside it, and without one jbang.jar (observed with JBang 0.145.0: the
// distribution without the binary warned and ran the JVM); with neither
// beside it, the script runs $JBANG_DIR/bin/jbang, downloading the native
// bundle when that folder lacks JBang (from the 0.145.0 scripts) (#183).
func TestReadJBangNative(t *testing.T) {
	saved := lookPath
	t.Cleanup(func() { lookPath = saved })
	binary := "jbang.bin-" + jbangOS(runtime.GOOS) + "-" + jbangArch(runtime.GOOS, runtime.GOARCH)
	generic := "jbang.bin"
	if runtime.GOOS == "windows" {
		binary = "jbang.bin-windows-" + jbangWindowsArch(runtime.GOARCH) + ".exe"
		generic = "jbang.bin.exe"
	}
	write := func(t *testing.T, dir, name string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		value  string
		beside map[string]os.FileMode
		jbdir  map[string]os.FileMode
		want   bool
	}{
		{name: "unset", beside: map[string]os.FileMode{binary: 0o755, "jbang.jar": 0o644}},
		{name: "not true", value: "TRUE", beside: map[string]os.FileMode{binary: 0o755, "jbang.jar": 0o644}},
		{name: "binary", value: "true", beside: map[string]os.FileMode{binary: 0o755, "jbang.jar": 0o644}, want: true},
		{name: "generic binary", value: "true", beside: map[string]os.FileMode{generic: 0o755}, want: true},
		{name: "jar only", value: "true", beside: map[string]os.FileMode{"jbang.jar": 0o644}},
		{name: "jar in .jbang", value: "true", beside: map[string]os.FileMode{filepath.Join(".jbang", "jbang.jar"): 0o644}, jbdir: map[string]os.FileMode{binary: 0o755}},
		{name: "JBANG_DIR binary", value: "true", jbdir: map[string]os.FileMode{binary: 0o755}, want: true},
		{name: "JBANG_DIR jar", value: "true", jbdir: map[string]os.FileMode{"jbang.jar": 0o644}},
		// The script downloads the native bundle into an empty one.
		{name: "JBANG_DIR empty", value: "true", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, jbdir := t.TempDir(), t.TempDir()
			write(t, dir, "jbang", 0o755)
			for n, m := range tc.beside {
				write(t, dir, n, m)
			}
			for n, m := range tc.jbdir {
				write(t, filepath.Join(jbdir, "bin"), n, m)
			}
			lookPath = func(string) (string, error) { return filepath.Join(dir, "jbang"), nil }
			env := map[string]string{"JBANG_USE_NATIVE": tc.value, "JBANG_DIR": jbdir}
			if got := readJBangNative(func(n string) string { return env[n] }, "", runtime.GOOS, runtime.GOARCH); got != tc.want {
				t.Errorf("native %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("~/.jbang", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		write(t, dir, "jbang", 0o755)
		write(t, filepath.Join(home, ".jbang", "bin"), "jbang.jar", 0o644)
		lookPath = func(string) (string, error) { return filepath.Join(dir, "jbang"), nil }
		getenv := func(n string) string { return map[string]string{"JBANG_USE_NATIVE": "true"}[n] }
		if readJBangNative(getenv, home, runtime.GOOS, runtime.GOARCH) {
			t.Error("native, want jbang.jar of ~/.jbang/bin")
		}
	})
	t.Run("no jbang on PATH", func(t *testing.T) {
		lookPath = func(string) (string, error) { return "", errors.New("not found") }
		if readJBangNative(func(string) string { return "true" }, t.TempDir(), runtime.GOOS, runtime.GOARCH) {
			t.Error("native, want the JVM")
		}
	})
	if runtime.GOOS == "windows" {
		return
	}
	t.Run("binary not executable", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "jbang", 0o755)
		write(t, dir, binary, 0o644)
		write(t, dir, "jbang.jar", 0o644)
		lookPath = func(string) (string, error) { return filepath.Join(dir, "jbang"), nil }
		if readJBangNative(func(string) string { return "true" }, "", runtime.GOOS, runtime.GOARCH) {
			t.Error("native, want jbang.jar")
		}
	})
	t.Run("symbolic link", func(t *testing.T) {
		dist, link := t.TempDir(), t.TempDir()
		write(t, dist, "jbang", 0o755)
		write(t, dist, binary, 0o755)
		if err := os.Symlink(filepath.Join(dist, "jbang"), filepath.Join(link, "jbang")); err != nil {
			t.Skip(err)
		}
		write(t, link, "jbang.jar", 0o644)
		lookPath = func(string) (string, error) { return filepath.Join(link, "jbang"), nil }
		if !readJBangNative(func(string) string { return "true" }, "", runtime.GOOS, runtime.GOARCH) {
			t.Error("the JVM, want the binary beside the script the link names")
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
	saved := jbangNative
	t.Cleanup(func() { jbangNative = saved })
	jbangNative = func(func(string) string, string, string, string) bool { return true }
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
}

// A scripts build's JBang repositories go direct when only
// JAVA_TOOL_OPTIONS names a SOCKS proxy and JBang runs natively, and
// through the SOCKS proxy of JBANG_JAVA_OPTIONS (#183).
func TestJBangNativeSocksProxy(t *testing.T) {
	saved := jbangNative
	t.Cleanup(func() { jbangNative = saved })
	jbangNative = func(func(string) string, string, string, string) bool { return true }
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
