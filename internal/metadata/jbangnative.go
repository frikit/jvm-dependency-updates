package metadata

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// jbangRun says how the jbang on PATH runs: jbang.jar on a JVM, its native
// binary, or either, when jvmup cannot tell.
type jbangRun int

const (
	jbangJVM jbangRun = iota
	jbangNative
	jbangUnknown
)

// jbangRuntime says how the jbang on PATH runs, with the version of its
// native binary when it runs that and jvmup can read it ("" otherwise);
// tests replace it.
var jbangRuntime = readJBangRuntime

// readJBangRuntime follows the jbang script (0.145.0; jbang.cmd on
// Windows): with JBANG_USE_NATIVE=true, exactly, it runs the native binary
// beside the script (symbolic links followed), jbang.bin-<os>-<arch>, else
// jbang.bin (.exe on Windows; on Unix only when executable), and without
// one jbang.jar on a JVM (observed: a distribution without the binary
// warns and runs the JVM). jbang.ps1 ignores the case of "true"; jvmup
// follows jbang.cmd, which does not. Scripts before 0.133.0 do not read
// the variable. When the jbang on PATH has neither the binary nor
// jbang.jar beside it (a shim of a version manager, or a script that
// runs $JBANG_DIR/bin/jbang), or there is none, jvmup cannot tell which
// runs (#183).
func readJBangRuntime(getenv func(string) string, goos, goarch string) (run jbangRun, ver string) {
	if getenv("JBANG_USE_NATIVE") != "true" {
		return jbangJVM, ""
	}
	p, err := lookPath("jbang")
	if err != nil {
		return jbangUnknown, ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	dir := filepath.Dir(p)
	native, jar := jbangBeside(dir, goos, goarch)
	switch {
	case native:
		v := jbangVersion(dir)
		if v != "" && version.Compare(v, "0.133.0") < 0 {
			return jbangJVM, ""
		}
		return jbangNative, v
	case jar:
		return jbangJVM, ""
	}
	return jbangUnknown, ""
}

// jbangVersion is the version of the JBang distribution whose bin folder
// is dir: its version.txt (above bin in the release archives), else the
// JBang-Version of jbang.jar's manifest; "" when neither says.
func jbangVersion(dir string) string {
	for _, f := range []string{filepath.Join(filepath.Dir(dir), "version.txt"), filepath.Join(dir, "version.txt")} {
		if data, err := os.ReadFile(f); err == nil {
			if v := strings.TrimSpace(string(data)); jbangVersionText.MatchString(v) {
				return v
			}
		}
	}
	z, err := zip.OpenReader(filepath.Join(dir, "jbang.jar"))
	if err != nil {
		return ""
	}
	defer z.Close()
	f, err := z.Open("META-INF/MANIFEST.MF")
	if err != nil {
		return ""
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 1<<16))
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "JBang-Version: "); ok && jbangVersionText.MatchString(v) {
			return v
		}
	}
	return ""
}

// jbangVersionText is a JBang release version.
var jbangVersionText = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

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
// native binary (0.140.0 and later; earlier ones read none) sets as system
// properties itself, as Main.applyJavaOptionsFromEnv does: the value split at Java's \s (space,
// \t, \n, \v, \f and \r), quotes kept, each word that starts with -D.
func jbangNativeOptions(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r'
	})
}
