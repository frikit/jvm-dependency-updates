package mill

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// maxBuildFile skips generated or vendored files that cannot be build
// code.
const maxBuildFile = 1 << 20

// maskBuildReads takes as secrets the values that the build code of the
// Mill build in dir reads by name (extract.ReadNames): every *.mill file
// (build.mill and the package.mill files of its folders), build.mill.scala
// and build.sc, and the .scala and .mill files under mill-build/ (the
// meta-build); out/, hidden folders, node_modules and target are skipped.
// It is for a Mill run that failed or was stopped before jvmup's plugin
// reported the credentials Mill resolved. Values come from the environment
// and from the -D options of Mill's JVM: JAVA_TOOL_OPTIONS,
// JDK_JAVA_OPTIONS, JAVA_OPTS, and mill-jvm-opts (.mill-jvm-opts,
// .config/mill-jvm-opts or the build header: Mill 1.4.1 takes the first
// that exists; the values of each are masked here, so that one Mill does
// not use cannot hide one it does), and of Mill's own options in mill-opts
// (read the same way), which set system properties for the build too, with
// the variables in them replaced as Mill's launcher does
// (launcherInterpolation), millVersion being the version of the Mill that
// runs. When it is unknown (""), the value is masked with any version in
// its place, and the text on each side of $MILL_VERSION on its own too
// (extract.MaskAroundVersion).
//
// It returns the folders it could not list and the build and option files
// it could not read, relative to dir (a folder ends with /): what their
// build code reads, or their -D options set, is not masked, but for the
// package.mill (and, in dir, the root build file) of a folder that could
// not be listed, which is read by name.
func maskBuildReads(dir, millVersion string) (unread []string) {
	var env, props []string
	readFile := func(path string) bool {
		data, err := readfile.Read(path)
		if err != nil {
			return false
		}
		e, p := extract.ReadNames(data)
		env, props = append(env, e...), append(props, p...)
		return true
	}
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// dir itself, or a folder that could not be listed (WalkDir
			// goes on with the entries it did list).
			if d == nil || d.IsDir() {
				unread = append(unread, relPath(dir, path)+"/")
				names := []string{"package.mill"}
				if path == dir {
					names = buildFiles
				}
				for _, name := range names {
					if info, err := os.Stat(filepath.Join(path, name)); err == nil && info.Mode().IsRegular() && info.Size() <= maxBuildFile {
						readFile(filepath.Join(path, name))
					}
				}
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != dir && (strings.HasPrefix(name, ".") || name == "out" || name == "node_modules" || name == "target") {
				return filepath.SkipDir
			}
			return nil
		}
		rel := relPath(dir, path)
		meta := strings.HasPrefix(rel, "mill-build/") && strings.HasSuffix(name, ".scala")
		if !strings.HasSuffix(name, ".mill") && rel != "build.mill.scala" && rel != "build.sc" && !meta {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			unread = append(unread, rel)
			return nil
		}
		if !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return nil
		}
		if !readFile(path) {
			unread = append(unread, rel)
		}
		return nil
	})
	sysProps, _ := extract.LauncherProperties(os.LookupEnv)
	extract.SystemProperties(sysProps, extract.JVMOptions(os.Getenv("JAVA_OPTS")))
	extract.MaskReadValues(env, props, sysProps)
	// -D in mill-opts sets a system property for the build too. An option
	// file that exists but cannot be read is named (#159): Mill's launcher
	// fails on it, and the values it sets are not masked.
	jvmOpts, unreadJVM := readLauncherOptions(dir, "mill-jvm-opts")
	millOpts, unreadMill := readLauncherOptions(dir, "mill-opts")
	for _, f := range append(unreadJVM, unreadMill...) {
		if !slices.Contains(unread, f) {
			unread = append(unread, f)
		}
	}
	for _, opt := range append(jvmOpts, millOpts...) {
		for _, o := range launcherInterpolation(opt, dir, millVersion) {
			one := map[string]string{}
			extract.SystemProperties(one, []string{o})
			for k, v := range one {
				if slices.Contains(props, k) {
					extract.MaskAroundVersion(strings.Split(v, unknownVersion)...)
				}
			}
		}
	}
	return unread
}

// unreadNote is the line jvmup adds, before UnreportedNote, when
// maskBuildReads could not read the build files or folders unread. The
// line is not redacted with the output: each path is masked with the
// secrets known by now, and a control character in it (a newline that
// would start a line of its own) is shown as ?.
func unreadNote(unread []string) string {
	const most = 5
	shown := make([]string, 0, most)
	for _, p := range unread[:min(len(unread), most)] {
		shown = append(shown, strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '?'
			}
			return r
		}, redact.Values(p)))
	}
	list := strings.Join(shown, ", ")
	if n := len(unread) - most; n > 0 {
		list += fmt.Sprintf(" and %d more", n)
	}
	return "jvmup: could not read these Mill build files or folders: " + list + "; what they read by name or set is not masked"
}

// launcherInterpolation returns opt, a line of mill-jvm-opts or an item of
// the build header's, as Mill's launcher passes it to Mill's JVM, with
// each variable (envVar) replaced by its value as interpolate does: the
// environment's, with Mill's own over it (PWD and WORKSPACE are dir,
// PWD_URI its file: URI; mill.internal.Util.envForInterpolation, Mill
// 1.4.1). Mill puts a value in with Java's Matcher.appendReplacement,
// which takes \x for x and $1 for a group of the match (javaReplacement):
// opt is returned that way, and also with the values as they are, which
// differ when a value holds \ or $. A variable that is not set gives
// nothing here; Mill fails on it. MILL_VERSION gives unknownVersion when
// millVersion is "".
func launcherInterpolation(opt, dir, millVersion string) []string {
	if !strings.Contains(opt, "$") {
		return []string{opt}
	}
	// MILL_VERSION without the -jvm or -native the launcher takes off.
	running := strings.TrimSuffix(strings.TrimSuffix(millVersion, "-native"), "-jvm")
	if running == "" {
		running = unknownVersion
	}
	vars := map[string]string{"PWD": dir, "PWD_URI": fileURL(dir, runtime.GOOS) + "/", "WORKSPACE": dir,
		"MILL_VERSION": running, "MILL_BIN_PLATFORM": "1"}
	var plain, java strings.Builder
	javaOK, last := true, 0
	for _, loc := range envVar.FindAllStringSubmatchIndex(opt, -1) {
		groups := make([]string, 3)
		for g := range groups {
			if loc[2*g] >= 0 {
				groups[g] = opt[loc[2*g]:loc[2*g+1]]
			}
		}
		plain.WriteString(opt[last:loc[0]])
		java.WriteString(opt[last:loc[0]])
		last = loc[1]
		name := groups[1] + groups[2]
		if name == "$" {
			// Mill appends "\\$": a $.
			plain.WriteString("$")
			java.WriteString("$")
			continue
		}
		v, set := vars[name]
		if !set {
			v = os.Getenv(name)
		}
		plain.WriteString(v)
		if r, ok := javaReplacement(v, groups); ok {
			java.WriteString(r)
		} else {
			javaOK = false
		}
	}
	plain.WriteString(opt[last:])
	java.WriteString(opt[last:])
	if !javaOK || java.String() == plain.String() {
		return []string{plain.String()}
	}
	return []string{java.String(), plain.String()}
}

// unknownVersion stands for $MILL_VERSION in launcherInterpolation when
// the version of the Mill that runs is unknown: no option holds it.
const unknownVersion = "\x00"

// javaReplacement returns what Java's Matcher.appendReplacement appends for
// the replacement r of a match whose groups are groups (the match, then
// each group, "" when it did not take part): \x appends x, and $ with
// digits appends that group, as many digits as name a group. A $ not
// followed by a group's number, or a \ at the end, makes Java throw: ok is
// then false.
func javaReplacement(r string, groups []string) (_ string, ok bool) {
	var b strings.Builder
	for i := 0; i < len(r); i++ {
		switch r[i] {
		case '\\':
			i++
			if i == len(r) {
				return "", false
			}
			b.WriteByte(r[i])
		case '$':
			i++
			if i == len(r) || r[i] < '0' || r[i] > '9' || int(r[i]-'0') >= len(groups) {
				return "", false
			}
			ref := int(r[i] - '0')
			for i+1 < len(r) && '0' <= r[i+1] && r[i+1] <= '9' && ref*10+int(r[i+1]-'0') < len(groups) {
				i++
				ref = ref*10 + int(r[i]-'0')
			}
			b.WriteString(groups[ref])
		default:
			b.WriteByte(r[i])
		}
	}
	return b.String(), true
}
