package metadata

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// scalaCliConfig is the scala-cli configuration (scalaCliConfigFile) the
// lookups of tool read. One that only a file of the scanned project names
// is not read, with a warning: the file may hold logins, also as the name
// of a variable or of a file, and proxies, so reading it would let the
// project choose what is sent where, also in a build whose tool jvmup does
// not run (#292). The user's own environment, home folder and system files
// may name any. Mill, which jvmup runs, reads its .mill-jvm-opts itself;
// Pants' jvm_options are decided by its reader (pants.projectScalaCliConfig).
func (s *settings) scalaCliConfig(tool, projectDir, home string, getenv func(string) string) string {
	file := scalaCliConfigFile(runtime.GOOS, home, coursierEnv(tool, projectDir, home, getenv))
	var own func(string) string
	var named, set string
	switch {
	case tool == "scala-cli":
		own, named, set = coursierEnv(tool, "", home, getenv), ".scala-jvmopts", "set SCALA_CLI_CONFIG to it"
	case tool == "bazel" && s.bazel != nil && s.bazel.ownEnv != nil:
		own, named, set = coursierEnv(tool, projectDir, home, s.bazel.ownGetenv), "the project's .bazelrc", "set SCALA_CLI_CONFIG to it with --repo_env in ~/.bazelrc"
	default:
		return file
	}
	user := scalaCliConfigFile(runtime.GOOS, home, own)
	// The user's default file is the user's too, whoever names it.
	unnamed := scalaCliConfigFile(runtime.GOOS, home, func(name string) string {
		if name == "SCALA_CLI_CONFIG" {
			return ""
		}
		return own(name)
	})
	if file == user || file == unnamed {
		return file
	}
	w := "the scala-cli configuration that " + named + " names is not read: only your own environment or home folder may name one, as it may hold logins and proxies; to use it, " + set
	if !slices.Contains(s.warnings, w) {
		s.warnings = append(s.warnings, w)
	}
	return user
}

// scalaCliConfigNames are the variables that name the scala-cli
// configuration of rules_jvm_external's coursier: itself, through
// -Dscala-cli.config, or through its data folder.
var scalaCliConfigNames = []string{"SCALA_CLI_CONFIG", "XDG_DATA_HOME", "LOCALAPPDATA",
	"COURSIER_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"}

// withoutProjectConfig is rc without the values the project's rc files
// give to scalaCliConfigNames.
func (rc *bazelrc) withoutProjectConfig() *bazelrc {
	out := &bazelrc{version: rc.version, platform: rc.platform, lines: slices.Clone(rc.lines)}
	names := func(v string) bool {
		name, _, set := strings.Cut(v, "=")
		return set && slices.Contains(scalaCliConfigNames, name)
	}
	for i := range out.lines {
		l := &out.lines[i]
		if !l.project {
			continue
		}
		var args []string
		for j := 0; j < len(l.args); j++ {
			a := l.args[j]
			flag, v, joined := strings.Cut(a, "=")
			switch {
			case flag != "--repo_env" && flag != "--action_env":
			case joined && names(v):
				continue
			case !joined && j+1 < len(l.args) && names(l.args[j+1]):
				j++
				continue
			}
			args = append(args, a)
		}
		l.args = args
	}
	return out
}

// ownGetenv is coursierGetenv without what the project's rc files set
// (ownEnv).
func (b *bazelSetup) ownGetenv(name string) string {
	own := *b
	own.lookupEnv = b.ownEnv
	return own.coursierGetenv(name)
}

// inFolder reports whether file is in dir or below it.
func inFolder(dir, file string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, file)
	return err == nil && filepath.IsLocal(rel)
}
