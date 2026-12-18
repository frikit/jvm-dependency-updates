package sbt

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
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

// optComment is a comment in a line of .jvmopts or .sbtopts.
var optComment = regexp.MustCompile(`\s+#.*`)

// readBuild reads the definition of the sbt build in dir: the .sbt files
// of its projects (subprojects), project/ (the meta-build, its own project/ included) and the global
// settings and plugins (sbt.global.base, by default ~/.sbt/1.0 for sbt 1
// and ~/.sbt/2 for sbt 2).
func readBuild(dir string) buildReads {
	r := buildReads{sysProps: sbtSystemProperties(dir)}
	read := func(path string) {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return
		}
		data, err := os.ReadFile(path)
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
	var globals []string
	if base := r.sysProps["sbt.global.base"]; base != "" {
		globals = append(globals, base)
	} else if home, err := os.UserHomeDir(); err == nil {
		globals = append(globals, filepath.Join(home, ".sbt", "1.0"), filepath.Join(home, ".sbt", "2"))
	}
	for _, g := range globals {
		sources(g, false)
		sources(filepath.Join(g, "plugins"), true)
	}
	return r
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
// in that jvmup can see: JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS, then
// JAVA_OPTS, .jvmopts, SBT_OPTS and .sbtopts, as the sbt launcher script
// passes them on (-J-D is a -D there), then _JAVA_OPTIONS, which the JVM
// reads after its command line (#158).
func sbtSystemProperties(dir string) map[string]string {
	props, _ := extract.LauncherProperties(os.LookupEnv)
	// The launcher drops lines that start with # and a # after white
	// space up to the end of the line (sbt 1.12's loadConfigFile and
	// appendSbtoptsFromFile).
	file := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(dir, name))
		var lines []string
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if strings.HasPrefix(line, "#") {
				continue
			}
			if loc := optComment.FindStringIndex(line); loc != nil {
				line = line[:loc[0]]
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}
	for _, s := range []string{os.Getenv("JAVA_OPTS"), file(".jvmopts"), os.Getenv("SBT_OPTS"), file(".sbtopts")} {
		opts := extract.JVMOptions(s)
		for i, o := range opts {
			opts[i] = strings.TrimPrefix(o, "-J")
		}
		extract.SystemProperties(props, opts)
	}
	extract.AddJavaOptions(props, os.LookupEnv)
	return props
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
		data, err := os.ReadFile(f)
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
