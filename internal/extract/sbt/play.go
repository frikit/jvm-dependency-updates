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
// update is the plugin's. sbt only shows the value, so jvmup follows each
// declaration of a dependency in the build's sources to its version, and
// otherwise tells the plugin's own rows from the build's (markPlayManaged).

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
// play.core.PlayVersion._ or .* (Scala 3), .{a, b => c}, .name or .name as
// n (Scala 3).
var playImport = regexp.MustCompile(`\bimport\s+(?:_root_\s*\.\s*)?play\s*\.\s*core\s*\.\s*PlayVersion\s*\.\s*(_|\*|\{[^}]*\}|[A-Za-z_][A-Za-z0-9_]*)(?:[ \t]+as[ \t]+([A-Za-z_][A-Za-z0-9_]*))?`)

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
func playPlugin(meta *rawMeta) string {
	for _, d := range meta.Dependencies {
		if (d.Group == "org.playframework" || d.Group == "com.typesafe.play") && d.Name == "sbt-plugin" {
			return d.Group + ":" + d.Name
		}
	}
	return ""
}

// twirlPlugin names the plugin that brings sbt-twirl: sbt-twirl itself
// when the meta-build declares it, else Play's sbt plugin, else Twirl's
// AutoPlugin.
func twirlPlugin(meta *rawMeta) string {
	for _, d := range meta.Dependencies {
		if d.Name == "sbt-twirl" {
			return d.Group + ":" + d.Name
		}
	}
	return cmp.Or(playPlugin(meta), "play.twirl.sbt.SbtTwirl")
}

// playBuild is one build of the run, with its own meta-build and sources.
type playBuild struct {
	uri, base string
	meta      *rawMeta
}

// markPlay marks the dependencies whose version follows Play's or Twirl's
// sbt plugin, in the root build and in each other build (ProjectRef), with
// that build's meta-build and sources.
func markPlay(p *model.Project, dir string, raw *rawExport) {
	builds := []playBuild{{rootBuild(dir, raw), dir, &raw.Meta}}
	for i := range raw.Builds {
		if b := &raw.Builds[i]; b.URI != "" && b.Base != "" && b.URI != builds[0].uri {
			builds = append(builds, playBuild{b.URI, b.Base, &b.Meta})
		}
	}
	for k, b := range builds {
		var modules []int
		var bases []string
		twirl := false
		for i, m := range raw.Modules {
			if m.Build == b.uri || m.Build == "" && k == 0 {
				modules = append(modules, i)
				bases = append(bases, m.Base)
				twirl = twirl || m.TwirlVersion != ""
			}
		}
		if len(modules) > 0 && (len(b.meta.PlayVersion) > 0 || twirl) {
			markPlayManaged(p, raw, b, modules, playSources(b.base, bases))
		}
	}
}

// playFile is one source file of the build definition.
type playFile struct {
	// lits is the file without comments, code without the text of
	// literals as well.
	lits, code string
	// objects are the names of the PlayVersion object: itself and its
	// renames.
	objects map[string]bool
	// imported are the constants imported by name, by the name they have.
	imported map[string]string
	// wildcard is set by an import of all of PlayVersion's members.
	wildcard bool
}

func newPlayFile(src string) playFile {
	f := playFile{lits: scalaSource(src, true), code: scalaCode(src), objects: map[string]bool{"PlayVersion": true}, imported: map[string]string{}}
	for _, m := range playAlias.FindAllStringSubmatch(f.code, -1) {
		if m[2] != "" {
			f.objects[m[2]] = true
		}
		for _, part := range strings.Split(m[1], ",") {
			if from, to := renamed(part); from == "PlayVersion" && to != "_" {
				f.objects[to] = true
			}
		}
	}
	for _, m := range playImport.FindAllStringSubmatch(f.code, -1) {
		switch sel := m[1]; {
		case sel == "_" || sel == "*":
			f.wildcard = true
		case strings.HasPrefix(sel, "{"):
			for _, part := range strings.Split(strings.Trim(sel, "{}"), ",") {
				switch from, to := renamed(part); {
				case from == "_" || from == "*":
					f.wildcard = true
				case to != "_" && from != "":
					f.imported[to] = from
				}
			}
		default:
			f.imported[cmp.Or(m[2], sel)] = sel
		}
	}
	return f
}

// versionExpr matches what follows a '%': a string literal, or a name or a
// path (Versions.pekko, PlayVersion.current).
var versionExpr = regexp.MustCompile(`^\s*(?:("(?:[^"\\\n]|\\.)*")|([A-Za-z_][A-Za-z0-9_]*(?:\s*\.\s*[A-Za-z_][A-Za-z0-9_]*)*))`)

var spaces = regexp.MustCompile(`\s+`)

// expression returns the version expression at the start of s: a string
// literal with its quotes, or a path without spaces ("PlayVersion.current").
// It is "" for anything else, a call or an operation included.
func expression(s string) string {
	m := versionExpr.FindStringSubmatchIndex(s)
	if m == nil {
		return ""
	}
	if m[2] >= 0 {
		return s[m[2]:m[3]]
	}
	if rest := strings.TrimLeft(s[m[1]:], " \t\r"); rest != "" && strings.ContainsRune(`("+-*/[{`, rune(rest[0])) {
		return ""
	}
	return spaces.ReplaceAllString(s[m[4]:m[5]], "")
}

// playSrc is the build definition, read for the versions of its
// dependencies.
type playSrc struct {
	files     []playFile
	constants map[string]string
	// defs are the vals and defs of the sources by name, indexed once.
	defs map[string][]playDef
	// memo holds the constant each name defined in the sources resolves
	// to ("" for none); a name being resolved is in it as "\x00".
	memo map[string]string
}

// playDef is a val or def of the sources: its file and the version
// expression it is set to.
type playDef struct {
	file int
	expr string
}

// definition matches a val, var or def with no parameters and its '='.
var definition = regexp.MustCompile(`\b(?:val|var|def)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[A-Za-z_][A-Za-z0-9_.]*\s*)?=([^=>]|$)`)

// index records the vals and defs of the sources.
func (s *playSrc) index() {
	s.defs, s.memo = map[string][]playDef{}, map[string]string{}
	for i, f := range s.files {
		for _, m := range definition.FindAllStringSubmatchIndex(f.lits, -1) {
			name := f.lits[m[2]:m[3]]
			s.defs[name] = append(s.defs[name], playDef{i, expression(f.lits[m[4]:])})
		}
	}
}

// declarations returns the version expressions that the sources give the
// module name ("pekko-stream" % <expression>), with their files.
func (s *playSrc) declarations(name string) (files []int, exprs []string) {
	re := regexp.MustCompile(`"` + regexp.QuoteMeta(name) + `"\s*%`)
	for i, f := range s.files {
		for _, m := range re.FindAllStringIndex(f.lits, -1) {
			if rest := f.lits[m[1]:]; !strings.HasPrefix(rest, "%") {
				files = append(files, i)
				exprs = append(exprs, expression(rest))
			}
		}
	}
	return files, exprs
}

// quoted reports whether the sources write name as a string literal.
func (s *playSrc) quoted(name string) bool {
	return slices.ContainsFunc(s.files, func(f playFile) bool { return strings.Contains(f.lits, `"`+name+`"`) })
}

// resolve returns the PlayVersion constant that the expression expr of
// file f stands for: PlayVersion.x (or through a renamed object), a name
// imported from it, or a val or def of the sources that holds one. A name
// with several definitions (Versions.pekko and Other.pekko) resolves only
// when all of them hold the same constant; a cycle resolves to none.
func (s *playSrc) resolve(f int, expr string) (string, bool) {
	if expr == "" || expr[0] == '"' {
		return "", false
	}
	segs := strings.Split(expr, ".")
	last := segs[len(segs)-1]
	if len(segs) > 1 && s.files[f].objects[segs[len(segs)-2]] {
		_, ok := s.constants[last]
		return last, ok
	}
	if defs := s.defs[last]; len(defs) > 0 {
		n, seen := s.memo[last]
		if !seen {
			s.memo[last] = "\x00"
			n = ""
			for i, d := range defs {
				c, ok := s.resolve(d.file, d.expr)
				if !ok || i > 0 && c != n {
					n = ""
					break
				}
				n = c
			}
			s.memo[last] = n
		}
		return n, n != "" && n != "\x00"
	}
	if len(segs) > 1 {
		return "", false
	}
	if n, ok := s.files[f].imported[last]; ok {
		_, known := s.constants[n]
		return n, known
	}
	_, ok := s.constants[last]
	return last, ok && s.files[f].wildcard
}

// twirlKey matches sbt-twirl's setting as a version: twirlVersion.value.
var twirlKey = regexp.MustCompile(`^(?:TwirlKeys\.)?twirlVersion\.value$`)

// markPlayManaged sets managedBy on the dependencies of build b's projects
// (p's modules, in raw's order) whose version follows Play's or Twirl's
// sbt plugin; sources are the build's definition files.
//
// A dependency the sources declare ("pekko-stream" % <version>) is
// managed when the version is a PlayVersion constant or a val that holds
// one, and that is its value; one declared with a literal of its version
// keeps it, wherever else the constant is used. A dependency the sources
// do not name comes from a plugin: one of Play's modules at
// PlayVersion.current, in a project with Play's AutoPlugins or as one of
// PlayImport's components (guice, ws), and twirl-api at sbt-twirl's
// twirlVersion are the plugin's, when that is the version sbt-twirl
// sets itself (not one the build set). A module is managed only when every
// declaration that may give it its version holds a constant of that value:
// a literal of it or an expression jvmup cannot follow, in any project,
// keeps it checked. Otherwise, for one the sources name
// without a declaration jvmup can follow (a helper), a constant the
// sources name marks the modules of its family (playGoverns) at its value.
func markPlayManaged(p *model.Project, raw *rawExport, b playBuild, modules []int, sources []string) {
	constants := map[string]string{}
	var names []string
	for n, v := range b.meta.PlayVersion {
		// scalaVersion and sbtVersion are Play's own; the build picks its own.
		if strings.TrimSpace(v) != "" && n != "scalaVersion" && n != "sbtVersion" {
			constants[n] = v
			names = append(names, n)
		}
	}
	slices.Sort(names)
	src := &playSrc{constants: constants}
	referenced := map[string]bool{}
	for _, s := range sources {
		src.files = append(src.files, newPlayFile(s))
		for n := range playReferences(s, names) {
			referenced[n] = true
		}
	}
	src.index()
	plugin := playPlugin(b.meta)
	owner := func(n string) string {
		if plugin != "" {
			return "plugin " + plugin + " (play.core.PlayVersion." + n + ")"
		}
		return "plugin play.core.PlayVersion." + n
	}
	twirlOwner := "plugin " + twirlPlugin(b.meta) + " (twirlVersion)"
	ownerOf := func(d *model.Dependency, m *rawModule) string {
		name := cmp.Or(d.Name, d.Artifact)
		twirl := m.TwirlVersion != "" && d.Version == m.TwirlVersion && m.TwirlVersion == b.meta.TwirlVersion && name == "twirl-api" &&
			(d.Group == "org.playframework.twirl" || d.Group == "com.typesafe.play")
		files, exprs := src.declarations(name)
		found := ""
		for i, e := range exprs {
			var o string
			switch n, ok := src.resolve(files[i], e); {
			case twirlKey.MatchString(e):
				if !twirl {
					return ""
				}
				o = twirlOwner
			case ok && constants[n] == d.Version:
				o = owner(n)
			case ok || strings.HasPrefix(e, `"`) && e != `"`+d.Version+`"`:
				// Another constant's or another version: not this row's.
				continue
			default:
				// The version itself, or one jvmup cannot follow.
				return ""
			}
			if found != "" && found != o {
				return ""
			}
			found = o
		}
		if found != "" || len(exprs) > 0 {
			return found
		}
		if !src.quoted(name) {
			if twirl {
				return twirlOwner
			}
			play := slices.ContainsFunc(m.PlayPlugins, func(l string) bool { return strings.HasPrefix(l, "play.sbt.") }) ||
				slices.Contains(b.meta.PlayComponents, d.Group+":"+name)
			if play && d.Version == constants["current"] && playGoverns("current", d.Group, name) {
				return owner("current")
			}
		}
		for _, n := range names {
			if referenced[n] && d.Version == constants[n] && playGoverns(n, d.Group, name) {
				return owner(n)
			}
		}
		return ""
	}
	mark := func(d *model.Dependency, m *rawModule) {
		if d.ManagedBy == "" && d.Kind == model.KindLibrary {
			d.ManagedBy = ownerOf(d, m)
		}
	}
	for _, i := range modules {
		if i >= len(p.Modules) || i >= len(raw.Modules) {
			continue
		}
		m := &p.Modules[i]
		for j := range m.Dependencies {
			mark(&m.Dependencies[j], &raw.Modules[i])
		}
		for c := range m.CrossBuilds {
			for j := range m.CrossBuilds[c].Dependencies {
				mark(&m.CrossBuilds[c].Dependencies[j], &raw.Modules[i])
			}
		}
	}
}
