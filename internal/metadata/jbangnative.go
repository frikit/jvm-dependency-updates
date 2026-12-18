package metadata

import (
	"os"
	"path/filepath"
	"strings"
)

// jbangNative reports whether the jbang on PATH runs JBang's native binary
// rather than jbang.jar on a JVM; tests replace it.
var jbangNative = readJBangNative

// readJBangNative follows the jbang script (0.145.0; jbang.cmd on
// Windows): with JBANG_USE_NATIVE=true, exactly, it runs the native binary
// beside the script (symbolic links followed), jbang.bin-<os>-<arch>, else
// jbang.bin (.exe on Windows; on Unix only when executable), and without
// one jbang.jar on a JVM (observed: a distribution without the binary
// warns and runs the JVM). With neither the binary nor jbang.jar beside it,
// the script runs $JBANG_DIR/bin/jbang (~/.jbang/bin), which downloads the
// native bundle first when that folder lacks JBang. Without a jbang on PATH
// jvmup takes the JVM, which is all a JBang installation without a native
// binary can run. jbang.ps1 ignores the case of "true"; jvmup follows
// jbang.cmd, which does not.
func readJBangNative(getenv func(string) string, home, goos, goarch string) bool {
	if getenv("JBANG_USE_NATIVE") != "true" {
		return false
	}
	p, err := lookPath("jbang")
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	dir := filepath.Dir(p)
	if native, jar := jbangBeside(dir, goos, goarch); native || jar {
		return native
	}
	jbdir := getenv("JBANG_DIR")
	if jbdir == "" {
		if home == "" {
			return false
		}
		jbdir = filepath.Join(home, ".jbang")
	}
	bin := filepath.Join(jbdir, "bin")
	if native, jar := jbangBeside(bin, goos, goarch); native || jar {
		return native
	}
	// The script downloads JBang's native bundle for this platform into
	// that folder, then runs it.
	return true
}

// jbangBeside says whether dir, the folder of a jbang script, holds the
// native binary the script runs, or else jbang.jar (or .jbang/jbang.jar).
func jbangBeside(dir, goos, goarch string) (native, jar bool) {
	if goos == "windows" {
		names := []string{"jbang.bin-windows-" + jbangWindowsArch(goarch) + ".exe", "jbang.bin.exe"}
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
				return true, false
			}
		}
	} else {
		for _, n := range []string{"jbang.bin-" + jbangOS(goos) + "-" + jbangArch(goos, goarch), "jbang.bin"} {
			if info, err := os.Stat(filepath.Join(dir, n)); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
				return true, false
			}
		}
	}
	for _, n := range []string{"jbang.jar", filepath.Join(".jbang", "jbang.jar")} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return false, true
		}
	}
	return false, false
}

// jbangOS is the jbang script's name for the operating system (uname -s).
func jbangOS(goos string) string {
	switch goos {
	case "darwin":
		return "mac"
	case "linux":
		if _, err := os.Stat("/etc/alpine-release"); err == nil {
			return "alpine-linux"
		}
		return "linux"
	case "aix":
		return "aix"
	}
	return ""
}

// jbangArch is the jbang script's name for the machine (uname -m).
func jbangArch(goos, goarch string) string {
	switch goarch {
	case "386":
		return "x32"
	case "amd64":
		return "x64"
	case "arm64":
		return "aarch64"
	case "arm":
		return "arm"
	case "ppc64le", "s390x", "riscv64":
		return goarch
	case "ppc64":
		if goos == "aix" {
			return "ppc64"
		}
	}
	return ""
}

// jbangWindowsArch is jbang.cmd's: aarch64 on ARM64, else x64.
func jbangWindowsArch(goarch string) string {
	if goarch == "arm64" {
		return "aarch64"
	}
	return "x64"
}

// jbangNativeOptions are the words of JBANG_JAVA_OPTIONS that JBang's
// native binary (0.140.0 and later) sets as system properties itself, as
// Main.applyJavaOptionsFromEnv does: the value split at Java's \s (space,
// \t, \n, \v, \f and \r), quotes kept, each word that starts with -D.
func jbangNativeOptions(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r'
	})
}
