package sbt

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// maxBuildFile skips generated or vendored files that cannot be build
// definition.
const maxBuildFile = 1 << 20

// buildReads is what the definition of an sbt build reads before sbt can
// run jvmup's plugin: the environment variables and system properties its
// code reads by name, and the credentials files it names.
type buildReads struct {
	env, props []string
	// sysProps are the system properties of sbt's JVM that jvmup can see.
	sysProps map[string]string
	// credentials are the files of Credentials(file) in the build.
	credentials []string
}

// credentialsFileRead matches Credentials(<file>) with a file sbt reads at
// load time: Path.userHome, file("…") or new File("…"), with "…" parts
// after a /.
var credentialsFileRead = regexp.MustCompile(`\bCredentials\s*\(\s*((?:Path\s*\.\s*userHome|file\s*\(\s*"[^"\n]*"\s*\)|new\s+(?:java\s*\.\s*io\s*\.\s*)?File\s*\(\s*"[^"\n]*"\s*\))(?:\s*/\s*"[^"\n]*")*)\s*\)`)

var quoted = regexp.MustCompile(`"([^"\n]*)"`)

// readBuild reads the definition of the sbt build in dir: the .sbt files
// of its projects (subprojects), project/ (the meta-build, its own project/ included) and the global
// settings and plugins (globalBases).
func readBuild(dir string) buildReads {
	r := buildReads{sysProps: sbtSystemProperties(dir)}
	read := func(path string) {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return
		}
		data, err := readfile.Read(path)
		if err != nil {
			return
		}
		env, props := extract.ReadNames(data)
		r.env, r.props = append(r.env, env...), append(r.props, props...)
		for _, m := range credentialsFileRead.FindAllStringSubmatch(string(data), -1) {
			if f := credentialsPath(m[1], dir); f != "" {
				r.credentials = append(r.credentials, f)
			}
		}
	}
	sources := func(root string, recurse bool) {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != root && (!recurse || d.Name() == "target" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			// .scala files are build definition in project/ only.
			if ext := filepath.Ext(path); ext == ".sbt" || ext == ".scala" && recurse {
				read(path)
			}
			return nil
		})
	}
	subprojects(dir, read)
	sources(filepath.Join(dir, "project"), true)
	home, _ := os.UserHomeDir()
	for _, g := range globalBases(r.sysProps["sbt.global.base"], home, runtime.GOOS, os.Getenv) {
		if !filepath.IsAbs(g) {
			g = filepath.Join(dir, g)
		}
		sources(g, false)
		sources(filepath.Join(g, "plugins"), true)
	}
	return r
}

// globalBases returns the folders sbt may read its global settings from,
// and its global plugins in their plugins folder: base (sbt.global.base) if
// set, else ~/.sbt/1.0 for sbt 1 and for sbt 2 the folder 2 of
// SBT_CONFIG_HOME, of sbt in XDG_CONFIG_HOME (in LOCALAPPDATA on Windows)
// or of ~/.config/sbt, the first that is set
// (sbt.internal.SysProp.defaultGlobalBaseDirectory; seen with 2.0.0 and
// 2.1.4). The first release candidates of sbt 2 (RC9, say) read ~/.sbt/2.
func globalBases(base, home, goos string, getenv func(string) string) []string {
	if base = strings.TrimSpace(base); base != "" {
		return []string{base}
	}
	var out []string
	if home != "" {
		out = append(out, filepath.Join(home, ".sbt", "1.0"), filepath.Join(home, ".sbt", "2"))
	}
	config := "XDG_CONFIG_HOME"
	if goos == "windows" {
		config = "LOCALAPPDATA"
	}
	if d := strings.TrimSpace(getenv("SBT_CONFIG_HOME")); d != "" {
		out = append(out, filepath.Join(d, "2"))
	} else if d := strings.TrimSpace(getenv(config)); d != "" {
		out = append(out, filepath.Join(d, "sbt", "2"))
	} else if home != "" {
		out = append(out, filepath.Join(home, ".config", "sbt", "2"))
	}
	return out
}

// subprojects calls read with each .sbt file of the build in dir: those of
// the root project and of every folder below it, where a subproject's
// .sbt files are (core/build.sbt for project.in(file("core"))), which
// sbt loads with the build. project/ (the meta-build, read on its own),
// target/, node_modules/, hidden folders and the project/ folders of
// subprojects, which sbt does not load, are skipped.
func subprojects(dir string, read func(string)) {
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if n := d.Name(); path != dir && (n == "project" || n == "target" || n == "node_modules" || strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) == ".sbt" {
			read(path)
		}
		return nil
	})
}

// credentialsPath is the file that expression e of Credentials(e) names,
// with relative paths in the build in dir, or "".
func credentialsPath(e, dir string) string {
	parts := quoted.FindAllStringSubmatch(e, -1)
	var path string
	if strings.HasPrefix(e, "Path") {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		path = home
	} else {
		if len(parts) == 0 {
			return ""
		}
		path = filepath.FromSlash(parts[0][1])
		parts = parts[1:]
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
	}
	for _, p := range parts {
		path = filepath.Join(path, filepath.FromSlash(p[1]))
	}
	return path
}

// sbtSystemProperties returns the system properties of the JVM sbt runs
// in that jvmup can see, in the order sbt's runner and the JVM apply them:
// the same as for sbt's proxies (metadata.SbtSystemProperties), so that a
// value the build reads is masked as the JVM holds it: JAVA_TOOL_OPTIONS
// and JDK_JAVA_OPTIONS win over SBT_OPTS with the runners that put them
// last (#158).
func sbtSystemProperties(dir string) map[string]string {
	home, _ := os.UserHomeDir()
	return metadata.SbtSystemProperties(dir, home)
}

// registerCredentialsFiles takes the passwords of the credentials files
// sbt loads before jvmup's plugin can report them, as redact.Secret
// values: the file SBT_CREDENTIALS names, which sbt adds to every
// project's credentials (sbt.internal.SysProp.sbtCredentialsEnv, sbt 1.10
// and 2.1; a relative path from the build directory dir, where sbt runs),
// and the files of Credentials(file) in the build (files). jvmup reads the
// credentials files in ~/.sbt itself. Only regular files of at most
// maxBuildFile bytes are read; sbt trims each value, as here.
func registerCredentialsFiles(dir string, files []string) {
	if env := os.Getenv("SBT_CREDENTIALS"); env != "" {
		if !filepath.IsAbs(env) {
			env = filepath.Join(dir, env)
		}
		files = append([]string{env}, files...)
	}
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			continue
		}
		data, err := readfile.Read(f)
		if err != nil {
			continue
		}
		// The keys sbt's Credentials.loadCredentials reads (lm-ivy 1.12).
		var users, passwords []string
		for _, e := range javaprops.Parse(javaprops.Latin1(data)) {
			switch e.Key {
			case "user", "user.name", "username":
				users = append(users, javaTrim(e.Value))
			case "password", "pwd", "pass", "passwd":
				passwords = append(passwords, javaTrim(e.Value))
			}
		}
		if len(users) == 0 {
			users = []string{""}
		}
		for _, p := range passwords {
			for _, u := range users {
				redact.Credentials(u, p)
			}
		}
	}
}

// javaTrim is Java's String.trim: it drops the characters up to U+0020 at
// both ends.
func javaTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
}
