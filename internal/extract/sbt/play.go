package sbt

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Play's sbt plugin provides its version constants in play.core.PlayVersion
// (current, pekkoVersion, pekkoHttpVersion; akkaVersion and akkaHttpVersion
// before Play 3; jettyAlpnAgentVersion in Play 2.6 and 2.7). A build that
// sets a version from one follows the plugin: Play is built on that Pekko
// or Akka, which refuses to start with mixed module versions, so the
// update is the plugin's. sbt only shows the value, so a dependency is
// managed by the plugin when both hold:
//
//   - its version equals the value of a constant that names its family
//     (playGoverns), as jvmup's plugin read it from the meta-build;
//   - the build's sources name that constant (playReferences), so a version
//     written as a literal that happens to be the same stays checked.

// pekkoCore and akkaCore are the modules released with Pekko and Akka
// themselves, at one version: Pekko HTTP, Management, Connectors, gRPC,
// Projection and the persistence plugins have versions of their own.
var pekkoCore = []string{
	"actor", "actor-testkit-typed", "actor-typed", "bom", "cluster", "cluster-metrics",
	"cluster-sharding", "cluster-sharding-typed", "cluster-tools", "cluster-typed", "coordination",
	"discovery", "distributed-data", "multi-node-testkit", "osgi", "persistence", "persistence-query",
	"persistence-tck", "persistence-testkit", "persistence-typed", "pki", "protobuf", "protobuf-v3",
	"remote", "serialization-jackson", "serialization-jackson3", "slf4j", "stream", "stream-testkit",
	"stream-typed", "testkit",
}

var akkaCore = append(slices.Clone(pekkoCore), "agent", "camel", "contrib", "typed")

// playSeparate are artifacts of Play's groups with versions of their own
// (play-json, the standalone WS client, play-slick, ...): a name that is
// one of these or starts with one and a '-'.
var playSeparate = []string{
	"play-ahc-ws-standalone", "play-doc", "play-ebean", "play-file-watch", "play-functional",
	"play-grpc", "play-iteratees", "play-json", "play-mailer", "play-slick", "play-socket-io",
	"play-ws-standalone",
}

// family reports whether name is prefix or starts with prefix and a '-'.
func family(name, prefix string) bool {
	return name == prefix || strings.HasPrefix(name, prefix+"-")
}

// playGoverns reports whether the PlayVersion constant named constant is
// the version of the module group:name.
func playGoverns(constant, group, name string) bool {
	switch constant {
	case "current":
		if group != "org.playframework" && group != "com.typesafe.play" {
			return false
		}
		if slices.ContainsFunc(playSeparate, func(p string) bool { return family(name, p) }) {
			return false
		}
		return family(name, "play") || name == "filters-helpers"
	case "pekkoVersion":
		return group == "org.apache.pekko" && slices.Contains(pekkoCore, strings.TrimPrefix(name, "pekko-")) && strings.HasPrefix(name, "pekko-")
	case "pekkoHttpVersion":
		// pekko-http, pekko-http-core, pekko-http2-support, ...
		return group == "org.apache.pekko" && (strings.HasPrefix(name, "pekko-http") || name == "pekko-parsing")
	case "akkaVersion":
		return group == "com.typesafe.akka" && slices.Contains(akkaCore, strings.TrimPrefix(name, "akka-")) && strings.HasPrefix(name, "akka-")
	case "akkaHttpVersion":
		return group == "com.typesafe.akka" && (strings.HasPrefix(name, "akka-http") || name == "akka-parsing")
	case "jettyAlpnAgentVersion":
		return group == "org.mortbay.jetty.alpn" && name == "jetty-alpn-agent"
	}
	// scalaVersion and sbtVersion are Play's own; the build picks its own.
	return false
}

// playImport matches an import of PlayVersion's members:
// play.core.PlayVersion._ or .* (Scala 3), .{a, b => c} or .name.
var playImport = regexp.MustCompile(`\bimport\s+(?:_root_\s*\.\s*)?play\s*\.\s*core\s*\.\s*PlayVersion\s*\.\s*(_|\*|\{[^}]*\}|[A-Za-z_][A-Za-z0-9_]*)`)

// playMember matches a member of PlayVersion named through the object.
var playMember = regexp.MustCompile(`\bPlayVersion\s*\.\s*([A-Za-z_][A-Za-z0-9_]*)`)

// playAlias matches an import that renames the object:
// play.core.{PlayVersion => PV} or play.core.PlayVersion as PV (Scala 3).
var playAlias = regexp.MustCompile(`\bimport\s+(?:_root_\s*\.\s*)?play\s*\.\s*core\s*\.\s*(?:\{([^}]*)\}|PlayVersion\s+as\s+([A-Za-z_][A-Za-z0-9_]*))`)

// renamed splits a selector of an import ("a => b", "a as b", "a") into
// the name it imports and the name it gives.
func renamed(part string) (from, to string) {
	part = strings.TrimSpace(part)
	if a, b, ok := strings.Cut(part, "=>"); ok {
		return strings.TrimSpace(a), strings.TrimSpace(b)
	}
	if f := strings.Fields(part); len(f) == 3 && f[1] == "as" {
		return f[0], f[2]
	}
	return part, part
}

var scalaIdent = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// playReferences returns the PlayVersion constants among names that the
// Scala source src names outside comments and literals: PlayVersion.name
// (also fully qualified), an import of the name, or the name after a
// wildcard import.
func playReferences(src string, names []string) map[string]bool {
	code := scalaCode(src)
	refs := map[string]bool{}
	for _, m := range playMember.FindAllStringSubmatch(code, -1) {
		refs[m[1]] = true
	}
	for _, m := range playAlias.FindAllStringSubmatch(code, -1) {
		var aliases []string
		if m[2] != "" {
			aliases = append(aliases, m[2])
		}
		for _, part := range strings.Split(m[1], ",") {
			if from, to := renamed(part); from == "PlayVersion" && to != "PlayVersion" && to != "_" {
				aliases = append(aliases, to)
			}
		}
		for _, a := range aliases {
			member := regexp.MustCompile(`\b` + regexp.QuoteMeta(a) + `\s*\.\s*([A-Za-z_][A-Za-z0-9_]*)`)
			for _, mm := range member.FindAllStringSubmatch(code, -1) {
				refs[mm[1]] = true
			}
		}
	}
	words := map[string]bool{}
	wildcard := false
	for _, m := range playImport.FindAllStringSubmatch(code, -1) {
		switch sel := m[1]; {
		case sel == "_" || sel == "*":
			wildcard = true
		case strings.HasPrefix(sel, "{"):
			// The names imported: {pekkoVersion => pv, current as c}.
			for _, part := range strings.Split(strings.Trim(sel, "{}"), ",") {
				if name, _ := renamed(part); name == "_" || name == "*" {
					wildcard = true
				} else {
					refs[name] = true
				}
			}
		default:
			refs[sel] = true
		}
	}
	if wildcard {
		for _, w := range scalaIdent.FindAllString(code, -1) {
			words[w] = true
		}
	}
	out := map[string]bool{}
	for _, n := range names {
		if refs[n] || words[n] {
			out[n] = true
		}
	}
	return out
}

// scalaCode returns src without its comments (// and /* */, nested as in
// Scala) and the text of its literals: a string becomes "" and a
// character ' '. An interpolated string (s"...", f"...") is kept whole, as
// ${...} in it is code.
func scalaCode(src string) string { return scalaSource(src, false) }

// scalaSource is scalaCode, or with keepLiterals src without its comments
// only.
func scalaSource(src string, keepLiterals bool) string {
	var b strings.Builder
	// literal writes src[i:end], a string literal, or "" for it.
	literal := func(i, end int) {
		if keepLiterals || i > 0 && (src[i-1] == '_' || unicode.IsLetter(rune(src[i-1])) || unicode.IsDigit(rune(src[i-1]))) {
			b.WriteString(src[i:end])
		} else {
			b.WriteString(`""`)
		}
	}
	for i := 0; i < len(src); {
		switch {
		case strings.HasPrefix(src[i:], `"""`):
			end := strings.Index(src[i+3:], `"""`)
			if end < 0 {
				literal(i, len(src))
				return b.String()
			}
			end += i + 6
			// A closing """ may be followed by more quotes, which belong
			// to the string.
			for end < len(src) && src[end] == '"' {
				end++
			}
			literal(i, end)
			i = end
		case src[i] == '"':
			j := i + 1
			for j < len(src) && src[j] != '"' && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j+1, len(src))
			literal(i, j)
			i = j
		case src[i] == '\'' && i+2 < len(src) && (src[i+2] == '\'' || src[i+1] == '\\'):
			// A character literal such as '"' or '\''; a symbol ('a) has
			// no closing quote.
			j := i + 2
			if src[i+1] == '\\' {
				j = i + 3
				for j < len(src) && src[j] != '\'' && src[j] != '\n' {
					j++
				}
			}
			if keepLiterals {
				b.WriteString(src[i:min(j+1, len(src))])
			} else {
				b.WriteString("' '")
			}
			i = min(j+1, len(src))
		case strings.HasPrefix(src[i:], "//"):
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				return b.String()
			}
			b.WriteByte(' ')
			i += j
		case strings.HasPrefix(src[i:], "/*"):
			depth, j := 1, i+2
			for j < len(src) && depth > 0 {
				switch {
				case strings.HasPrefix(src[j:], "/*"):
					depth++
					j += 2
				case strings.HasPrefix(src[j:], "*/"):
					depth--
					j += 2
				default:
					j++
				}
			}
			b.WriteByte(' ')
			i = j
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	return b.String()
}

// playSources returns the build definition sbt compiles for the build in
// dir: its .sbt files, project/ (.sbt and .scala, as readBuild walks it)
// and the .sbt files in the base folders of its projects (bases).
func playSources(dir string, bases []string) []string {
	var files []string
	seen := map[string]bool{}
	add := func(path string) {
		if seen[path] {
			return
		}
		seen[path] = true
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return
		}
		if data, err := os.ReadFile(path); err == nil {
			files = append(files, string(data))
		}
	}
	sbtFiles := func(folder string) {
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".sbt" {
				add(filepath.Join(folder, e.Name()))
			}
		}
	}
	sbtFiles(dir)
	project := filepath.Join(dir, "project")
	filepath.WalkDir(project, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != project && (d.Name() == "target" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if ext := filepath.Ext(path); ext == ".sbt" || ext == ".scala" {
			add(path)
		}
		return nil
	})
	for _, b := range bases {
		if b != "" {
			sbtFiles(b)
		}
	}
	return files
}

// playPlugin names the meta-build's Play sbt plugin ("org.playframework:
// sbt-plugin"), or "" when the build does not declare it.
func playPlugin(raw *rawExport) string {
	for _, d := range raw.Meta.Dependencies {
		if (d.Group == "org.playframework" || d.Group == "com.typesafe.play") && d.Name == "sbt-plugin" {
			return d.Group + ":" + d.Name
		}
	}
	return ""
}

// markPlayManaged sets managedBy on the dependencies of the root build's
// projects (p's first modules, in raw's order) whose version follows a
// PlayVersion constant; sources are the build's definition files. A module
// that the sources also pin to the same version with a literal
// ("pekko-testkit" % "1.0.3") is left alone: that version is the build's.
func markPlayManaged(p *model.Project, dir string, raw *rawExport, sources []string) {
	constants := raw.Meta.PlayVersion
	if len(constants) == 0 {
		return
	}
	names := make([]string, 0, len(constants))
	for n, v := range constants {
		if strings.TrimSpace(v) != "" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	referenced := map[string]bool{}
	for _, src := range sources {
		for n := range playReferences(src, names) {
			referenced[n] = true
		}
	}
	if len(referenced) == 0 {
		return
	}
	var withLiterals []string
	for _, src := range sources {
		withLiterals = append(withLiterals, scalaSource(src, true))
	}
	pinned := func(name, v string) bool {
		pin := regexp.MustCompile(`"` + regexp.QuoteMeta(name) + `"\s*%\s*"` + regexp.QuoteMeta(v) + `"`)
		return slices.ContainsFunc(withLiterals, pin.MatchString)
	}
	plugin := playPlugin(raw)
	root := rootBuild(dir, raw)
	mark := func(d *model.Dependency) {
		if d.ManagedBy != "" || d.Kind != model.KindLibrary {
			return
		}
		name := cmp.Or(d.Name, d.Artifact)
		for _, n := range names {
			if referenced[n] && d.Version == constants[n] && playGoverns(n, d.Group, name) && !pinned(name, d.Version) {
				if plugin != "" {
					d.ManagedBy = "plugin " + plugin + " (play.core.PlayVersion." + n + ")"
				} else {
					d.ManagedBy = "plugin play.core.PlayVersion." + n
				}
				return
			}
		}
	}
	for i := range raw.Modules {
		if i >= len(p.Modules) || raw.Modules[i].Build != "" && raw.Modules[i].Build != root {
			continue
		}
		m := &p.Modules[i]
		for j := range m.Dependencies {
			mark(&m.Dependencies[j])
		}
		for c := range m.CrossBuilds {
			for j := range m.CrossBuilds[c].Dependencies {
				mark(&m.CrossBuilds[c].Dependencies[j])
			}
		}
	}
}
