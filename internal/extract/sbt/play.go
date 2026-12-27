package sbt

import (
	"cmp"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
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

// The modes of scalaSource; comments are always left out (// and /* */,
// nested as in Scala).
const (
	// keepLiterals keeps every literal.
	keepLiterals = iota
	// blankLiterals blanks the text of every literal, its quotes kept: the
	// result has the offsets of keepLiterals'.
	blankLiterals
	// blankPlain blanks the text of every literal, but keeps the code of
	// an interpolated string (s"...", f"..."): its $name and ${...};
	// offsets as keepLiterals'.
	blankPlain
)

// blank returns the literal lit with the text between its first and last
// byte replaced by spaces.
func blank(lit string) string {
	if len(lit) < 2 {
		return lit
	}
	return lit[:1] + strings.Repeat(" ", len(lit)-2) + lit[len(lit)-1:]
}

// interpolatedAt reports whether the string literal whose quote is src[i]
// is interpolated: an identifier (s, f, raw, ...) is right before it.
func interpolatedAt(src string, i int) bool {
	return i > 0 && (src[i-1] == '_' || unicode.IsLetter(rune(src[i-1])) || unicode.IsDigit(rune(src[i-1])))
}

// charLiteralAt reports whether src[i] starts a character literal, such as
// '"' or an escape; a symbol ('a) has no closing quote.
func charLiteralAt(src string, i int) bool {
	return src[i] == '\'' && i+2 < len(src) && (src[i+2] == '\'' || src[i+1] == '\\')
}

// charLiteralEnd returns the end of the character literal at src[i].
func charLiteralEnd(src string, i int) int {
	j := i + 2
	if src[i+1] == '\\' {
		j = i + 3
		for j < len(src) && src[j] != '\'' && src[j] != '\n' {
			j++
		}
	}
	return min(j+1, len(src))
}

// stringLiteral reads the string literal whose quotes start at src[i]:
// "..." or """...""", interpolated or not; one that is not closed ends at
// its line ("...") or at the end of src ("""..."""). It returns the
// literal's end and the literal as blankPlain has it: blanked as blank
// does, but for the code of an interpolated string, its $name and the
// inside of its ${...}, whose own literals are blanked in turn. A $$ is a
// dollar sign, text.
func stringLiteral(src string, i int) (int, string) {
	interpolated := interpolatedAt(src, i)
	triple := strings.HasPrefix(src[i:], `"""`)
	type part struct {
		at   int
		code string
	}
	var parts []part
	end := len(src)
	j := i + 1
	if triple {
		j = i + 3
	}
scan:
	for j < len(src) {
		switch c := src[j]; {
		case triple && strings.HasPrefix(src[j:], `"""`):
			// A closing """ may be followed by more quotes, which belong
			// to the string.
			end = j + 3
			for end < len(src) && src[end] == '"' {
				end++
			}
			break scan
		case !triple && (c == '"' || c == '\n'):
			end = j + 1
			break scan
		case !triple && c == '\\':
			j += 2
		case interpolated && c == '$' && j+1 < len(src) && src[j+1] == '$':
			j += 2
		case interpolated && c == '$' && j+1 < len(src) && src[j+1] == '{':
			k, code := interpolationCode(src, j+2)
			parts = append(parts, part{j + 2, code})
			j = k + 1
		case interpolated && c == '$':
			name, k := ident(src, j+1)
			if name != "" {
				parts = append(parts, part{j + 1, name})
				j = k
			} else {
				j++
			}
		default:
			j++
		}
	}
	end = min(end, len(src))
	out := []byte(blank(src[i:end]))
	for _, p := range parts {
		if p.at < end {
			copy(out[p.at-i:], p.code[:min(len(p.code), end-p.at)])
		}
	}
	return end, string(out)
}

// interpolationCode reads the code of an interpolation's ${...}, which
// starts at src[i]. It returns the offset of the '}' that closes it
// (len(src) when none does) and the code as blankPlain has it, at the same
// offsets: its literals blanked (an interpolated string's code kept) and
// its comments blanked whole. Each string inside is read once.
func interpolationCode(src string, i int) (int, string) {
	var b strings.Builder
	spaces := func(n int) { b.WriteString(strings.Repeat(" ", n)) }
	depth := 1
	for i < len(src) {
		switch {
		case src[i] == '"':
			end, code := stringLiteral(src, i)
			if interpolatedAt(src, i) {
				b.WriteString(code)
			} else {
				b.WriteString(blank(src[i:end]))
			}
			i = end
			continue
		case charLiteralAt(src, i):
			end := charLiteralEnd(src, i)
			b.WriteString(blank(src[i:end]))
			i = end
			continue
		case strings.HasPrefix(src[i:], "//"):
			end := strings.IndexByte(src[i:], '\n')
			if end < 0 {
				end = len(src) - i
			}
			spaces(end)
			i += end
			continue
		case strings.HasPrefix(src[i:], "/*"):
			d, j := 1, i+2
			for j < len(src) && d > 0 {
				switch {
				case strings.HasPrefix(src[j:], "/*"):
					d++
					j += 2
				case strings.HasPrefix(src[j:], "*/"):
					d--
					j += 2
				default:
					j++
				}
			}
			spaces(j - i)
			i = j
			continue
		case src[i] == '{':
			depth++
		case src[i] == '}':
			if depth--; depth == 0 {
				return i, b.String()
			}
		}
		b.WriteByte(src[i])
		i++
	}
	return len(src), b.String()
}

// scalaSource returns src without its comments, its literals as mode
// says.
func scalaSource(src string, mode int) string {
	var b strings.Builder
	for i := 0; i < len(src); {
		switch {
		case src[i] == '"':
			end, code := stringLiteral(src, i)
			switch {
			case mode == keepLiterals:
				b.WriteString(src[i:end])
			case mode == blankPlain && interpolatedAt(src, i):
				b.WriteString(code)
			default:
				b.WriteString(blank(src[i:end]))
			}
			i = end
		case charLiteralAt(src, i):
			j := charLiteralEnd(src, i)
			if mode == keepLiterals {
				b.WriteString(src[i:j])
			} else {
				b.WriteString(blank(src[i:j]))
			}
			i = j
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

// playSource is one file of a build definition.
type playSource struct {
	text string
	// folder is the folder of a .sbt file that sbt loads for the projects
	// based there; "" for the files of project/.
	folder string
	// scala marks a .scala file of project/.
	scala bool
}

// metaFolders are the folders under project/src/main whose .scala files,
// in subfolders too, the meta-build compiles with sbt 1 (Scala 2.12) and
// with sbt 2 (Scala 3): Compile / unmanagedSourceDirectories of sbt 1.11.7
// and 2.1.1 (src/main/java has no Scala).
var metaFolders = map[bool][]string{
	false: {"scala", "scala-2.12", "scala-2", "scala-sbt-1.0"},
	true:  {"scala", "scala-3", "scala-sbt-2"},
}

// playSources returns the build definition sbt compiles for the build in
// dir: its .sbt files, the .scala files of the meta-build (project/*.scala
// and those of the folders of metaFolders under project/src/main, as
// scala3 says) and the .sbt files in the base folders of its projects
// (bases). sbt compiles no other file of project/ into the build: not
// project/foo/X.scala, project/src/test or project/project (another
// build's), and the vals of project/*.sbt are the meta-build's own
// (observed with sbt 1.11.7 and 2.1.1). sbt writes the folders as it has
// them (canonical, or with 8.3 names expanded on Windows), so a file is
// read once whatever path names it.
func playSources(dir string, bases []string, scala3 bool) []playSource {
	var files []playSource
	type read struct {
		info   os.FileInfo
		folder string
	}
	var seen []read
	add := func(path string, src playSource) {
		info, err := os.Stat(path)
		// A file linked into two project folders is each one's.
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile ||
			slices.ContainsFunc(seen, func(r read) bool {
				return os.SameFile(r.info, info) && (r.folder == src.folder || sameFolder(r.folder, src.folder))
			}) {
			return
		}
		seen = append(seen, read{info, src.folder})
		if data, err := readfile.Read(path); err == nil {
			src.text = string(data)
			files = append(files, src)
		}
	}
	sbtFiles := func(folder string) {
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".sbt" {
				add(filepath.Join(folder, e.Name()), playSource{folder: folder})
			}
		}
	}
	sbtFiles(dir)
	project := filepath.Join(dir, "project")
	// sbt leaves out hidden files (excludeFilter), not the files of a
	// hidden folder (sbt 1.11.7 and 2.1.1).
	scala := func(d fs.DirEntry) bool {
		return !d.IsDir() && filepath.Ext(d.Name()) == ".scala" && !strings.HasPrefix(d.Name(), ".")
	}
	entries, _ := os.ReadDir(project)
	for _, e := range entries {
		if scala(e) {
			add(filepath.Join(project, e.Name()), playSource{scala: true})
		}
	}
	for _, folder := range metaFolders[scala3] {
		root := filepath.Join(project, "src", "main", folder)
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && scala(d) {
				add(path, playSource{scala: true})
			}
			return nil
		})
	}
	for _, b := range bases {
		if b != "" {
			sbtFiles(b)
		}
	}
	return files
}

// sameFolder reports whether the folders a and b are one, whatever paths
// name them: /var and /private/var on macOS, a short (8.3) name or another
// case on Windows. "" is no folder.
func sameFolder(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	return err == nil && os.SameFile(ia, ib)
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
			markPlayManaged(p, raw, b, modules, playSources(b.base, bases, isScala3(b.meta, raw.SbtVersion)))
		}
	}
}

// playFile is one source file of the build definition, read as far as
// Scala scopes its names and sbt its settings.
type playFile struct {
	playSource
	// lits is the file without comments; mask is lits with the text of
	// its literals blanked, at the same offsets; code is mask with its
	// interpolated strings kept.
	lits, mask, code string
	// pkg is the package of a .scala file; pkgs the package each of its
	// package clauses opens (package a.b, then package c: a.b and a.b.c).
	pkg  []string
	pkgs [][]string
	// blocks are the bodies in braces (and Scala 3's indented bodies), in
	// the order of their starts.
	blocks  []playBlock
	imports []playImportClause
	// stmts are the top-level statements of a .sbt file sbt loads for a
	// folder.
	stmts []playStmt
	// scala3 is set for a build definition in Scala 3 (sbt 2), where a
	// deeper-indented line may open a body.
	scala3 bool
	// named are the object blocks by name.
	named map[string][]int
}

// playBlock is a body: of an object (kind 'o'), a class or trait ('t') or
// another block ('b'). parent is the block it is in, -1 for none. An
// object, class or trait without a body (object Deps extends Base) is a
// block that holds nothing: its start is its end.
type playBlock struct {
	start, end, parent int
	name               string
	kind               byte
	// head is a template's head: object P extends AutoPlugin; at is where
	// it starts (its keyword, or the new of an anonymous class).
	head string
	at   int
	// parents are the paths of the classes and traits it extends (Base,
	// sbt.AutoPlugin); unread is set when one is not a path jvmup reads.
	parents [][]string
	unread  bool
}

// playImportClause is one import: from the path qual, the names it gives
// (name given to name imported) or, for a wildcard, all.
type playImportClause struct {
	at, block int
	qual      []string
	names     map[string]string
	wildcard  bool
	// selected are the names a selector imports, renames or hides
	// ({a => b, c => _, _}): the wildcard does not bring them.
	selected map[string]bool
}

// playStmt is a top-level statement of a .sbt file and the projects
// (indexes of raw's modules) whose settings it gives; nil for any project.
type playStmt struct {
	start, end int
	projects   []int
}

// packageClause matches a package clause (not a package object).
var packageClause = regexp.MustCompile(`(?m)^[ \t]*package[ \t]+([A-Za-z_][A-Za-z0-9_]*(?:[ \t]*\.[ \t]*[A-Za-z_][A-Za-z0-9_]*)*)[ \t]*;?[ \t]*\r?$`)

var importKeyword = regexp.MustCompile(`\bimport\b`)

func newPlayFile(src playSource, scala3 bool) playFile {
	f := playFile{playSource: src, lits: scalaSource(src.text, keepLiterals), mask: scalaSource(src.text, blankLiterals),
		code: scalaSource(src.text, blankPlain), scala3: scala3, named: map[string][]int{}}
	if src.scala {
		for _, m := range packageClause.FindAllStringSubmatch(f.mask, -1) {
			f.pkg = append(f.pkg, splitPath(m[1])...)
			f.pkgs = append(f.pkgs, slices.Clone(f.pkg))
		}
	}
	f.blocks = playBlocks(f.mask, scala3)
	for b, k := range f.blocks {
		if k.kind == 'o' {
			f.named[k.name] = append(f.named[k.name], b)
		}
	}
	for _, m := range importKeyword.FindAllStringIndex(f.mask, -1) {
		for _, c := range parseImport(f.mask, m[1]) {
			c.at, c.block = m[0], f.blockAt(m[0])
			f.imports = append(f.imports, c)
		}
	}
	return f
}

func splitPath(s string) []string {
	parts := strings.Split(s, ".")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func identByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// ident returns the identifier at s[i:] and its end; "" for none.
func ident(s string, i int) (string, int) {
	j := i
	for j < len(s) && identByte(s[j]) {
		j++
	}
	if j == i || s[i] >= '0' && s[i] <= '9' {
		return "", i
	}
	return s[i:j], j
}

// skipBlank skips spaces and tabs, and with lines also line breaks.
func skipBlank(s string, i int, lines bool) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || lines && s[i] == '\n') {
		i++
	}
	return i
}

var importAs = regexp.MustCompile(`^[ \t]+as[ \t]+([A-Za-z_][A-Za-z0-9_]*)`)

// parseImport reads the import clauses after the keyword import at s[i:]:
// a.b.c, a.b.c as d, a.b._, a.b.*, a.b.{c => d, e as f, _}, separated by
// commas.
func parseImport(s string, i int) []playImportClause {
	var out []playImportClause
	for {
		c := playImportClause{names: map[string]string{}, selected: map[string]bool{}}
		var path []string
		i = skipBlank(s, i, true)
	selectors:
		for i < len(s) {
			switch {
			case s[i] == '{':
				end := strings.IndexByte(s[i:], '}')
				if end < 0 {
					return out
				}
				for _, part := range strings.Split(s[i+1:i+end], ",") {
					from, to := renamed(part)
					if from == "_" || from == "*" {
						c.wildcard = true
						continue
					}
					c.selected[from] = true
					if to != "_" && from != "given" && validIdent(from) && validIdent(to) {
						c.names[to] = from
					}
				}
				i += end + 1
				break selectors
			case s[i] == '*' || s[i] == '_' && (i+1 == len(s) || !identByte(s[i+1])):
				c.wildcard = true
				i++
				break selectors
			}
			name, j := ident(s, i)
			if name == "" {
				break
			}
			path = append(path, name)
			i = j
			if k := skipBlank(s, i, false); k < len(s) && s[k] == '.' {
				i = skipBlank(s, k+1, true)
				continue
			}
			// The last name, perhaps renamed (Scala 3).
			path = path[:len(path)-1]
			to := name
			if m := importAs.FindStringSubmatch(s[i:]); m != nil {
				to = m[1]
				i += len(m[0])
			}
			c.names[to] = name
			break
		}
		c.qual = path
		if len(c.qual) > 0 && (c.wildcard || len(c.names) > 0) {
			out = append(out, c)
		}
		if k := skipBlank(s, i, false); k < len(s) && s[k] == ',' {
			i = k + 1
			continue
		}
		return out
	}
}

func validIdent(s string) bool {
	name, end := ident(s, 0)
	return name != "" && end == len(s)
}

// templateHead matches the head of an object, class or trait before its
// '{': object Versions extends AutoPlugin.
var templateHead = regexp.MustCompile(`\b(object|class|trait|enum)\s+([A-Za-z_][A-Za-z0-9_]*)\b[^=\n]*(?:\n[ \t]*(?:extends|with|derives)\b[^=\n]*)*$`)

// indentedTemplate matches the head of a Scala 3 object, class or trait
// with an indented body: object Versions:
var indentedTemplate = regexp.MustCompile(`(?m)^([ \t]*)(?:[a-z]+[ \t]+)*(object|class|trait|enum)[ \t]+([A-Za-z_][A-Za-z0-9_]*)\b[^\n={]*:[ \t]*\r?$`)

// indentedBody matches a line that ends in a definition's '=', not in an
// operator (:=, +=, ==), whose body may be the lines indented deeper
// (Scala 3): def pinned: String =, or ") =" after parameters on lines.
var indentedBody = regexp.MustCompile(`(?m)^([ \t]*)(?:[^ \t\r\n][^\n]*?)?[^=!<>:+\-*/%&|^~ \t\r\n][ \t]*=[ \t]*\r?$`)

// indentedEnd returns the end of the indented body that starts at s[start:],
// the end of a line whose indentation is indent: the lines after, while
// blank or indented deeper. The body ends early at a bracket it does not
// open, and goes on to close one it opens.
func indentedEnd(s string, start, indent int) int {
	end := start
	for end < len(s) {
		next := strings.IndexByte(s[end+1:], '\n')
		if next < 0 {
			next = len(s)
		} else {
			next += end + 1
		}
		line := s[end+1 : next]
		if strings.TrimSpace(line) != "" && len(line)-len(strings.TrimLeft(line, " \t")) <= indent {
			break
		}
		end = next
	}
	depth := 0
	for i := start; i < len(s) && (i < end || depth > 0); i++ {
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return i
			}
			if depth--; depth == 0 && i >= end {
				return i + 1
			}
		}
	}
	if depth > 0 {
		return len(s)
	}
	return end
}

// anonymousHead matches the head of an anonymous class before its '{':
// new Base with Other.
var anonymousHead = regexp.MustCompile(`(?s)^.*(\bnew\s+[A-Za-z_][^;{}]*)$`)

// anonymousColon matches the head of a Scala 3 anonymous class with an
// indented body: new Base:
var anonymousColon = regexp.MustCompile(`(?m)\bnew\s+[A-Za-z_][^\n;{}]*:[ \t]*\r?$`)

// extendsWord and derivesWord match the keywords that start and end the
// parents of a template.
var (
	extendsWord = regexp.MustCompile(`\bextends\b`)
	derivesWord = regexp.MustCompile(`\bderives\b`)
	withWord    = regexp.MustCompile(`\bwith\b`)
)

// dotSpaces matches the dot of a path and the spaces around it; selection
// a member selected after arguments: new File(...).listFiles.
var (
	dotSpaces = regexp.MustCompile(`\s*\.\s*`)
	selection = regexp.MustCompile(`[)\]]\s*\.`)
)

// parentsOf returns the paths of the parents that a template's head names
// after extends (or new, from): extends K(1) with B[Int], Scala 3's
// extends A, B. ok is false when one is no path jvmup reads.
func parentsOf(head string, from int) (parents [][]string, ok bool) {
	rest := head[from:]
	if m := derivesWord.FindStringIndex(rest); m != nil {
		rest = rest[:m[0]]
	}
	rest = strings.TrimSuffix(strings.TrimSpace(rest), ":")
	// The text at depth 0: no arguments, no type arguments.
	var b strings.Builder
	depth := 0
	for i := 0; i < len(rest); i++ {
		switch c := rest[i]; c {
		case '(', '[':
			depth++
		case ')', ']':
			if depth--; depth < 0 {
				return nil, false
			}
		default:
			if depth == 0 {
				b.WriteByte(c)
			}
		}
	}
	if depth != 0 {
		return nil, false
	}
	ok = true
	for _, part := range strings.Split(withWord.ReplaceAllString(b.String(), ","), ",") {
		// A path, its dots perhaps spaced: not new A(1).map or new A map.
		part = dotSpaces.ReplaceAllString(strings.TrimSpace(part), ".")
		path := splitPath(part)
		if !strings.ContainsAny(part, " \t\r\n") && !slices.ContainsFunc(path, func(n string) bool { return !validIdent(n) }) {
			parents = append(parents, path)
		} else {
			ok = false
		}
	}
	return parents, ok
}

// setParents sets the parents of template b from its head.
func (b *playBlock) setParents() {
	if m := extendsWord.FindStringIndex(b.head); m != nil {
		var ok bool
		b.parents, ok = parentsOf(b.head, m[1])
		b.unread = !ok
	}
}

// depth0 returns s without what its brackets hold.
func depth0(s string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		default:
			if depth == 0 {
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}

// anonymous returns the block of an anonymous class whose head head (new A
// with B) starts at offset at and whose body starts at start; ok is false
// for a head that is no such class (Seq(new A(1), x.map {).
func anonymous(head string, at, start int) (playBlock, bool) {
	parents, ok := parentsOf(head, len("new"))
	if !ok || strings.Contains(depth0(head), ",") || selection.MatchString(head) {
		return playBlock{}, false
	}
	return playBlock{start: start, end: start, kind: 'b', head: head, at: at, parents: parents}, true
}

// playBlocks returns the bodies of s, a source without the text of its
// literals, with their parents; with scala3 also Scala 3's indented
// bodies.
func playBlocks(s string, scala3 bool) []playBlock {
	var blocks []playBlock
	var open []int // the blocks open, -1 for a '(' or '['
	from := 0      // where the text before the next '{' starts
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			b := playBlock{start: i, end: len(s), kind: 'b'}
			if m := templateHead.FindStringSubmatchIndex(s[from:i]); m != nil {
				b.name, b.kind, b.head, b.at = s[from+m[4]:from+m[5]], 't', s[from+m[0]:i], from+m[0]
				if s[from+m[2]:from+m[3]] == "object" {
					b.kind = 'o'
				}
				b.head = strings.TrimRight(b.head, " \t\r\n")
				b.setParents()
			} else if m := anonymousHead.FindStringSubmatchIndex(s[from:i]); m != nil {
				if a, ok := anonymous(strings.TrimSpace(s[from+m[2]:i]), from+m[2], i); ok {
					b.head, b.at, b.parents = a.head, a.at, a.parents
				}
			}
			open = append(open, len(blocks))
			blocks = append(blocks, b)
			from = i + 1
		case '(', '[':
			open = append(open, -1)
		case '}', ')', ']':
			if n := len(open); n > 0 {
				if open[n-1] >= 0 {
					blocks[open[n-1]].end = i + 1
				}
				open = open[:n-1]
			}
			if s[i] == '}' {
				from = i + 1
			}
		case ';':
			from = i + 1
		}
	}
	if !scala3 {
		// Scala 2 has no indented bodies: a deeper-indented line after a
		// definition's '=' is a statement of its own.
		return parented(append(blocks, bodiless(s, blocks, false)...))
	}
	for _, m := range anonymousColon.FindAllStringIndex(s, -1) {
		if a, ok := anonymous(strings.TrimSpace(s[m[0]:m[1]]), m[0], m[1]); ok {
			a.end = indentedEnd(s, m[1], lineIndent(s, m[0]))
			blocks = append(blocks, a)
		}
	}
	for _, m := range indentedTemplate.FindAllStringSubmatchIndex(s, -1) {
		b := playBlock{start: m[1], end: indentedEnd(s, m[1], m[3]-m[2]), name: s[m[6]:m[7]], kind: 't', head: strings.TrimSpace(s[m[4]:m[1]]), at: m[4]}
		if s[m[4]:m[5]] == "object" {
			b.kind = 'o'
		}
		b.setParents()
		blocks = append(blocks, b)
	}
	// The indented body of a def or val (Scala 3) is a block: its vals are
	// not the object's.
	for _, m := range indentedBody.FindAllStringSubmatchIndex(s, -1) {
		if end := indentedEnd(s, m[1], m[3]-m[2]); end > m[1] {
			blocks = append(blocks, playBlock{start: m[1], end: end, kind: 'b'})
		}
	}
	return parented(append(blocks, bodiless(s, blocks, true)...))
}

// templateWord matches the keyword and the name of an object, class or
// trait.
var templateWord = regexp.MustCompile(`\b(object|class|trait)\s+([A-Za-z_][A-Za-z0-9_]*)`)

// headGoesOn matches a line that goes on with a template's head (extends,
// with, or the rest of a path: .pins.Base), and headOpen a line whose head
// goes on in the next.
var (
	headGoesOn = regexp.MustCompile(`^(?:(?:extends|with|derives)\b|\.)`)
	headOpen   = regexp.MustCompile(`(?:\b(?:extends|with)|[,.])\s*$`)
)

// headEnd returns the end of the head of a template whose name ends at
// s[i]: the end of its line, or of the lines that go on with extends or
// with; a '{', ';' or a bracket it does not open ends it too.
func headEnd(s string, i int) int {
	depth := 0
	for ; i < len(s); i++ {
		switch s[i] {
		case '(', '[':
			depth++
		case ')', ']':
			if depth == 0 {
				return i
			}
			depth--
		case '{', '}', ';':
			if depth == 0 {
				return i
			}
		case '\n':
			if depth == 0 && !headOpen.MatchString(s[strings.LastIndexByte(s[:i], '\n')+1:i]) && !headGoesOn.MatchString(s[skipBlank(s, i, true):]) {
				return i
			}
		}
	}
	return len(s)
}

// bodiless returns the objects, classes and traits of s that have no body
// (object Deps extends Base, case class C(a: Int)), which none of blocks
// is: each a block that holds nothing, at its keyword. It sets the head of
// a body in braces that templateHead does not read (one with '=':
// extends Base(flag = true)) in blocks; with scala3 also a Scala 3
// indented body whose head indentedTemplate does not read (with '=', or on
// two lines: object Deps, then extends Base:).
func bodiless(s string, blocks []playBlock, scala3 bool) []playBlock {
	var out []playBlock
	for _, m := range templateWord.FindAllStringSubmatchIndex(s, -1) {
		if slices.ContainsFunc(blocks, func(b playBlock) bool { return b.head != "" && b.at == m[0] }) {
			continue
		}
		end := headEnd(s, m[1])
		head := strings.TrimSpace(s[m[0]:end])
		b := playBlock{start: m[0], end: m[0], name: s[m[4]:m[5]], kind: 't', head: head, at: m[0]}
		if s[m[2]:m[3]] == "object" {
			b.kind = 'o'
		}
		if j := skipBlank(s, end, true); j < len(s) && s[j] == '{' {
			if k := slices.IndexFunc(blocks, func(k playBlock) bool { return k.start == j && k.head == "" }); k >= 0 {
				b.start, b.end = blocks[k].start, blocks[k].end
				b.setParents()
				blocks[k] = b
			}
			continue
		}
		if strings.HasSuffix(head, ":") {
			if scala3 {
				b.start, b.end = end, indentedEnd(s, end, lineIndent(s, m[0]))
				b.setParents()
				out = append(out, b)
			}
			continue
		}
		b.setParents()
		out = append(out, b)
	}
	return out
}

// parented returns blocks in the order of their starts, each with its
// parent set.
func parented(blocks []playBlock) []playBlock {
	slices.SortStableFunc(blocks, func(a, b playBlock) int { return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end)) })
	var stack []int
	for i := range blocks {
		for len(stack) > 0 && blocks[stack[len(stack)-1]].end <= blocks[i].start {
			stack = stack[:len(stack)-1]
		}
		blocks[i].parent = -1
		if len(stack) > 0 {
			blocks[i].parent = stack[len(stack)-1]
		}
		stack = append(stack, i)
	}
	return blocks
}

// blockAt returns the innermost block at offset o, -1 for none.
func (f *playFile) blockAt(o int) int {
	b := -1
	for i, k := range f.blocks {
		if k.start > o {
			break
		}
		if o < k.end {
			b = i
		}
	}
	return b
}

// within reports whether block b is outer or inside it; every block is
// inside the file (-1).
func (f *playFile) within(b, outer int) bool {
	for ; b >= 0; b = f.blocks[b].parent {
		if b == outer {
			return true
		}
	}
	return outer < 0
}

// owner returns the path that names the members of block b (package and
// objects) and whether it is one: not for a block or a class's body, or in
// one.
func (f *playFile) owner(b int) ([]string, bool) {
	var names []string
	for ; b >= 0; b = f.blocks[b].parent {
		if f.blocks[b].kind != 'o' {
			return nil, false
		}
		names = append(names, f.blocks[b].name)
	}
	slices.Reverse(names)
	return append(slices.Clone(f.pkg), names...), true
}

// visible returns the indexes of the import clauses in effect at offset o,
// among the first n: those of the blocks around it, before it. sbt hoists
// the top-level imports of a .sbt file, so they hold in all of it.
func (f *playFile) visible(o, n int) []int {
	var out []int
	at := f.blockAt(o)
	for k, c := range f.imports[:n] {
		if f.within(at, c.block) && (c.at < o || c.block < 0 && !f.scala) {
			out = append(out, k)
		}
	}
	return out
}

// gives reports whether the statement at offset o may give the settings of
// the project with index mod.
func (f *playFile) gives(o, mod int) bool {
	for _, s := range f.stmts {
		if s.start <= o && o < s.end {
			return s.projects == nil || slices.Contains(s.projects, mod)
		}
	}
	return true
}

// lineIndent returns the indentation of the line of s that has offset i.
func lineIndent(s string, i int) int {
	k := strings.LastIndexByte(s[:i], '\n') + 1
	return skipBlank(s, k, false) - k
}

// sbtStatements returns the top-level statements of s, a .sbt file without
// the text of its literals: a line at depth 0 starts one unless it or the
// line before continues an expression, or, with scala3 (sbt 2), it is in
// the indented body of a definition (def deps =, then the lines indented
// deeper). sbt 1 (Scala 2) reads such a line as a statement of its own,
// once the line after the '=' has given the value.
func sbtStatements(s string, scala3 bool) [][2]int {
	var out [][2]int
	depth, start := 0, skipBlank(s, 0, true)
	// last and prev are the last two bytes that are not blank.
	var last, prev byte
	// body is set once a line of the statement ends in a definition's '='
	// or a template's ':'.
	body := false
	// The line breaks before the first statement, comments that are blanked
	// too, end none.
	for i := start; i < len(s); i++ {
		switch c := s[i]; c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth = max(depth-1, 0)
		case '\n':
			if depth > 0 {
				continue
			}
			j := skipBlank(s, i, true)
			// A line that ends in .* is a Scala 3 wildcard import.
			wildcard := last == '*' && prev == '.'
			body = body || scala3 && (last == ':' || last == '=' && strings.IndexByte("=!<>:+-*/%&|^~", prev) < 0)
			if j == len(s) || strings.IndexByte(".%+-*/|&=<>:,", s[j]) >= 0 || !wildcard && last != 0 && strings.IndexByte("=,(.%+-*/|&<>:[{", last) >= 0 ||
				body && lineIndent(s, j) > lineIndent(s, start) || controlGoesOn(s[strings.LastIndexByte(s[:i], '\n')+1:i], s[j:]) {
				continue
			}
			if strings.TrimSpace(s[start:i]) != "" {
				out = append(out, [2]int{start, i})
			}
			start, i, body = j, j-1, false
			continue
		}
		if c := s[i]; c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			prev, last = last, c
		}
	}
	if strings.TrimSpace(s[start:]) != "" {
		out = append(out, [2]int{start, len(s)})
	}
	return out
}

// continuation matches a line that goes on with the expression before it:
// else, catch, ...
var continuation = regexp.MustCompile(`^(?:else|catch|finally|match|yield|with|extends|do|then)\b`)

// openControl matches a line that ends in a keyword after which the
// expression goes on: else, try, ...
var openControl = regexp.MustCompile(`\b(?:else|try|do|yield|finally|then)\s*$`)

// controlHead matches the start of a condition or loop: if (, while (,
// for ( or for {, also after else or a '}'.
var controlHead = regexp.MustCompile(`^\s*(?:\}\s*)?(?:else\s+)?(?:if|while|for)\s*[({]`)

// controlGoesOn reports whether the expression of line goes on in the
// lines after it, rest, as Scala reads them (2 and 3): rest starts with
// else, catch, ...; or line ends in else, try, ... or is a condition or
// loop head whose body is on the next line (if (enabled)).
func controlGoesOn(line, rest string) bool {
	if continuation.MatchString(rest) || openControl.MatchString(line) {
		return true
	}
	m := controlHead.FindStringIndex(line)
	if m == nil {
		return false
	}
	// The head ends where its bracket closes: nothing may follow it.
	depth := 0
	for k := m[1] - 1; k < len(line); k++ {
		switch line[k] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth--; depth == 0 {
				return strings.TrimSpace(line[k+1:]) == ""
			}
		}
	}
	return false
}

// projectDef matches a statement that defines a project: lazy val core =
// project, (project in file("x")), Project("id", file("x")).
var projectDef = regexp.MustCompile(`^(?:lazy\s+)?val\s+([A-Za-z_][A-Za-z0-9_]*|` + "`[^`\n]+`" + `)\s*(?::\s*Project\s*)?=\s*(?:\(\s*)*(?:(project)\b|Project\s*(?:\.\s*apply\s*)?\(\s*(?:id\s*=\s*)?)`)

// projectID matches the id of Project("id", ...).
var projectID = regexp.MustCompile(`^"([^"\\]*)"\s*,`)

// definitionStmt matches a statement that defines something.
var definitionStmt = regexp.MustCompile(`^(?:@|(?:lazy|val|var|def|object|class|trait|case|implicit|private|protected|final|abstract|sealed|given|type|enum|extension|import|package)\b)`)

// buildScope matches what gives a setting to other projects than the
// statement's: the build, a project named by reference, or projects jvmup
// does not tell apart.
var buildScope = regexp.MustCompile(`\b(?:ThisBuild|Global|Zero|inThisBuild|inScope|ProjectRef|LocalProject|LocalRootProject|RootProject|BuildRef|withId|crossProject|projectMatrix)\b`)

// scopeAxis matches a scope axis that may be a project: core / key, key in
// core (sbt 1).
var scopeAxis = regexp.MustCompile(`(?:\b([A-Za-z_][A-Za-z0-9_]*)|` + "(`[^`\n]+`)" + `)\s*/|\bin\s+([A-Za-z_][A-Za-z0-9_]*|` + "`[^`\n]+`" + `)`)

// definedName matches a lazy val, its name and the type it declares:
// lazy val core: Project = ...
var definedName = regexp.MustCompile(`^lazy\s+val\s+([A-Za-z_][A-Za-z0-9_]*|` + "`[^`\n]+`" + `)\s*(?::([^=]*))?=`)

// projectWord matches the word project or Project in a value.
var projectWord = regexp.MustCompile(`\b[Pp]roject\b`)

// mayDefine reports whether the lazy val that text (a statement of file f
// at offset at) defines, named as the project id, may be made by code jvmup
// does not read: its declared type is Project, or its value names project
// or Project, or is a call whose first argument is the id (lazy val core =
// module("core")). Any other (lazy val core = Seq(...)) is not a project:
// sbt takes only the vals of type Project.
func mayDefine(f *playFile, at int, text, id string) bool {
	m := definedName.FindStringSubmatchIndex(text)
	if m[4] >= 0 {
		typ := strings.TrimSpace(text[m[4]:m[5]])
		return typ == "Project" || strings.HasSuffix(typ, ".Project")
	}
	if projectWord.MatchString(text[m[1]:]) {
		return true
	}
	call := regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*(?:\s*\.\s*[A-Za-z_][A-Za-z0-9_]*)*)\s*\(\s*"` + regexp.QuoteMeta(id) + `"`)
	c := call.FindStringSubmatch(f.lits[at+m[1]:])
	return c != nil && !slices.Contains(notProjects, spaces.ReplaceAllString(c[1], ""))
}

// notProjects are calls that make no project, though their first argument
// is a project's id: collections, files, keys.
var notProjects = []string{
	"Seq", "List", "Vector", "Set", "Map", "Array", "Option", "Some", "Iterator",
	"file", "url", "uri", "settingKey", "taskKey", "inputKey", "SettingKey", "TaskKey", "InputKey",
	"scala.collection.immutable.Seq", "scala.Seq", "LocalProject", "ProjectRef", "RootProject",
}

// projectDefID returns the id of the project that text, a statement of
// file f at offset at, defines with projectDef; "" for an id that is not a
// literal, and false for no project definition.
func projectDefID(f *playFile, at int, text string) (string, bool) {
	m := projectDef.FindStringSubmatchIndex(text)
	if m == nil {
		return "", false
	}
	if m[4] >= 0 {
		return strings.Trim(text[m[2]:m[3]], "`"), true
	}
	// Project("id", ...): the id is a literal.
	if lit := projectID.FindStringSubmatch(f.lits[at+m[1]:]); lit != nil {
		return lit[1], true
	}
	return "", true
}

// attribute splits each .sbt file that sbt loads for a folder into its
// statements and sets the projects (modules, indexes of raw's) each gives
// settings to, as sbt does (observed with sbt 1.11.7 and 2.1.1):
//   - a project definition (lazy val core = project) its own project's;
//   - any other statement the projects based in the folder; with sbt 2, a
//     statement of the build's own folder any project's (sbt 2 gives them
//     to every project);
//   - a val, def or import, which holds in its file only, the projects
//     the file's statements give settings to: the folder's and those the
//     file defines (also a lazy val named as a project that has no other
//     definition, made by code jvmup does not read: mayDefine). It is any
//     project's when the file has a statement
//     jvmup cannot place or one (a val too) that names the build or
//     another project's scope, or a project of the build has no
//     definition jvmup can find (one made by code of project/, say).
//
// A statement that names the build or another project's scope and
// anything jvmup cannot place give settings to any project.
func attribute(files []playFile, raw *rawExport, modules []int, base string) {
	byName := map[string]int{}
	for _, i := range modules {
		byName[raw.Modules[i].Name] = i
	}
	projects := map[string]bool{}
	for n := range byName {
		projects[n] = true
	}
	// recognized are the projects with a definition jvmup reads.
	recognized := map[int]bool{}
	for k := range files {
		f := &files[k]
		if f.folder == "" {
			continue
		}
		for _, se := range sbtStatements(f.mask, f.scala3) {
			f.stmts = append(f.stmts, playStmt{start: se[0], end: se[1]})
			text := f.mask[se[0]:se[1]]
			if m := projectDef.FindStringSubmatch(text); m != nil {
				projects[strings.Trim(m[1], "`")] = true
				id, _ := projectDefID(f, se[0], text)
				if i, ok := byName[id]; ok {
					recognized[i] = true
				}
			}
		}
	}
	sbt2 := strings.HasPrefix(raw.SbtVersion, "2.")
	// defined are the projects whose definition jvmup found; plain the
	// vals and defs of each file and users the projects its other
	// statements give settings to, nil when one gives them to any.
	defined := map[int]bool{}
	plain := make([][]int, len(files))
	users := make([][]int, len(files))
	for k := range files {
		f := &files[k]
		var based []int
		for _, i := range modules {
			if sameFolder(raw.Modules[i].Base, f.folder) {
				based = append(based, i)
			}
		}
		bare := based
		if sbt2 && sameFolder(f.folder, base) {
			bare = nil
		}
		users[k] = append([]int{}, based...)
		use := func(p []int) {
			if p == nil {
				users[k] = nil
			} else if users[k] != nil {
				users[k] = append(users[k], p...)
			}
		}
		for j := range f.stmts {
			s := &f.stmts[j]
			text := f.mask[s.start:s.end]
			def := definitionStmt.MatchString(text)
			if buildScope.MatchString(text) || slices.ContainsFunc(scopeAxis.FindAllStringSubmatch(text, -1), func(m []string) bool {
				// A quoted name is a project's, or one jvmup cannot tell.
				return projects[m[1]] || m[2] != "" || projects[strings.Trim(m[3], "`")] || strings.HasPrefix(m[3], "`")
			}) {
				// A val may carry such a setting to the file's statements.
				use(nil)
				continue
			}
			if id, ok := projectDefID(f, s.start, text); ok {
				if i, ok := byName[id]; ok {
					s.projects = []int{i}
					defined[i] = true
				}
				use(s.projects)
				continue
			}
			switch {
			case !def:
				s.projects = bare
				if len(bare) == 0 {
					s.projects = nil
				}
				use(s.projects)
			case strings.HasPrefix(text, "import"):
				// An import holds in its file only.
				plain[k] = append(plain[k], j)
			default:
				// A lazy val named as a project that has no other definition
				// may be its definition, by code jvmup does not read (lazy
				// val core = module("core")): the file gives that project
				// settings, and the statement may give them to any.
				if m := definedName.FindStringSubmatch(text); m != nil {
					id := strings.Trim(m[1], "`")
					if i, ok := byName[id]; ok && !recognized[i] && mayDefine(f, s.start, text, id) {
						defined[i] = true
						use([]int{i})
						continue
					}
				}
				plain[k] = append(plain[k], j)
			}
		}
	}
	for _, i := range modules {
		// sbt makes the root project itself when the build defines none.
		if !defined[i] && !raw.Modules[i].Root {
			return
		}
	}
	for k := range files {
		if len(users[k]) == 0 {
			continue
		}
		slices.Sort(users[k])
		p := slices.Compact(users[k])
		for _, j := range plain[k] {
			files[k].stmts[j].projects = p
		}
	}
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
	// playNames are the names of all members of PlayVersion, constants
	// or not.
	playNames map[string]bool
	// scala3 is set for a build definition in Scala 3 (isScala3).
	scala3 bool
	// defs are the vals and defs of the sources, indexed once; byName
	// their indexes by name.
	defs   []playDef
	byName map[string][]int
	// memo holds the constant each def resolves to ("" for none); one
	// being resolved is in it as "\x00".
	memo map[int]string
	// packages are the paths of the packages of the sources, objects the
	// files that define each path of an object; clauses the paths of the
	// sources each import clause names (clausePaths) and quals its path
	// (clauseQual).
	packages map[string]bool
	objects  map[string][]int
	clauses  map[[2]int][][]string
	quals    map[[2]int][]string
	// types are the classes and traits of each path, objectBlocks the
	// bodies of each path of an object; declared the names each block
	// declares (val, var, def; abstract or with parameters too); bases
	// what each template inherits (ancestors).
	types        map[string][]playTpl
	objectBlocks map[string][]playTpl
	declared     map[playTpl]map[string]bool
	bases        map[playTpl]*playBases
	// params are the parameters of each class that are no members (class
	// K(v: String)): they bind in its body only. pending are the templates
	// whose ancestors were asked for while being read (ancestors).
	params  map[playTpl]map[string]bool
	pending map[playTpl]bool
	// hidden are the names of each template's members that are private
	// (private or private[this]): the templates that extend it do not
	// inherit them, unless a member of the name that is not private (an
	// overload) is in shown. hiddenTypes are its private classes, traits
	// and types, aliases the types it declares (type T = ...), which jvmup
	// does not follow.
	hidden      map[playTpl]map[string]bool
	shown       map[playTpl]map[string]bool
	hiddenTypes map[playTpl]map[string]bool
	aliases     map[playTpl]map[string]bool
	// refs are where the sources name a constant (references).
	refs []playRef
}

// playTpl is a block of the sources: block b of file f.
type playTpl struct{ f, b int }

// playBases is what a template inherits: the classes and traits of the
// sources it extends, also through others (tpls); autoPlugin is set when
// it extends sbt's AutoPlugin, open when a parent jvmup cannot read may
// add members (a library's).
type playBases struct {
	tpls             []playTpl
	autoPlugin, open bool
	// steps are where a class or trait it extends is one that a template
	// around inherits (parentAt), whose members it may override.
	steps []playStep
}

// playStep is where a class, trait or object nested in template holder is
// reached through template by, which extends holder: its defs read the
// members of holder as by has them, by's overrides included (trait Base {
// def v = ...; object Versions { val pekko = v } } and object Deps extends
// Base { override def v = ... }: Deps.Versions.pekko is Deps's v).
type playStep struct{ by, holder playTpl }

// autoPluginMembers are the members of sbt's AutoPlugin and its parents
// (sbt 1.11.7 and 2.1.1, javap): a template that extends it inherits them.
var autoPluginMembers = []string{
	"allRequirements", "buildSettings", "derivedProjects", "empty", "extraProjects", "globalSettings",
	"isAlwaysEnabled", "isRoot", "label", "noTrigger", "projectConfigurations", "projectSettings",
	"requires", "toString", "trigger",
}

// param matches a parameter of a class: its modifiers, val or var, and its
// name.
var param = regexp.MustCompile(`^\s*(?:@[A-Za-z_][A-Za-z0-9_.]*\s+)*((?:(?:override|private|protected|final|implicit|using|erased|inline|lazy)(?:\[[^\]]*\])?\s+)*)(?:(val|var)\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*:`)

// modifierBefore matches the last modifier of a definition before its
// keyword (val, def, object, ...), with its qualifier: private[this].
var modifierBefore = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(private|protected|override|final|lazy|implicit|sealed|abstract|case|inline|transparent|open|opaque|infix|erased)\s*(\[[^\]]*\])?\s*$`)

// privateBefore reports whether the definition whose keyword is at s[at]
// is private: private or private[this], not private[p], which the
// templates that extend its own inherit (scalac 2.12.20 and 3.9.0).
func privateBefore(s string, at int) bool {
	rest := s[max(0, at-256):at]
	for {
		m := modifierBefore.FindStringSubmatchIndex(rest)
		if m == nil {
			return false
		}
		switch rest[m[2]:m[3]] {
		case "private":
			q := ""
			if m[4] >= 0 {
				q = strings.TrimSpace(rest[m[4]+1 : m[5]-1])
			}
			return q == "" || q == "this"
		case "protected":
			return false
		}
		rest = rest[:m[2]]
	}
}

// headParams returns the parameters of the template whose head is head
// (class K(val a: Int, b: Int) extends ...): those that are members (val
// or var, and those of a case class's first list), the members that are
// private (hidden) and the others.
func headParams(head string, caseClass bool) (members, hidden, plain []string) {
	if m := extendsWord.FindStringIndex(head); m != nil {
		head = head[:m[0]]
	}
	list, depth, start := 0, 0, 0
	for i := 0; i < len(head); i++ {
		switch head[i] {
		case '[':
			depth++
		case ']':
			depth--
		case '(':
			if depth++; depth == 1 {
				start = i + 1
			}
		case ')':
			if depth--; depth != 0 {
				continue
			}
			var parts []string
			d, from := 0, start
			for j := start; j <= i; j++ {
				switch head[j] {
				case '(', '[':
					d++
				case ']':
					d--
				case ')':
					if d--; d < 0 {
						parts = append(parts, head[from:j])
					}
				case ',':
					if d == 0 {
						parts = append(parts, head[from:j])
						from = j + 1
					}
				}
			}
			for _, p := range parts {
				m := param.FindStringSubmatch(p)
				if m == nil {
					continue
				}
				given := strings.Contains(m[1], "implicit") || strings.Contains(m[1], "using")
				if m[2] != "" || caseClass && list == 0 && !given {
					members = append(members, m[3])
					if privateBefore(m[1], len(m[1])) {
						hidden = append(hidden, m[3])
					}
				} else {
					plain = append(plain, m[3])
				}
			}
			list++
		}
	}
	return members, hidden, plain
}

// typeAlias matches a type member and its name: type T = ..., or an
// abstract one.
var typeAlias = regexp.MustCompile(`(?:^|[^.A-Za-z0-9_])type\s+([A-Za-z_][A-Za-z0-9_]*)`)

// declaration matches a val, var or def and its name, with or without a
// value or parameters.
var declaration = regexp.MustCompile(`\b(?:val|var|def)\s+([A-Za-z_][A-Za-z0-9_]*)`)

// playDef is a val or def of the sources: its file, block and the offset
// and version expression it is set to. path names it when member is set:
// a member of objects (or at the top level of a .scala file).
type playDef struct {
	file, block, at int
	expr            string
	path            []string
	member          bool
}

// definition matches a val, var or def with no parameters and its '='.
var definition = regexp.MustCompile(`\b(?:val|var|def)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[A-Za-z_][A-Za-z0-9_.]*\s*)?=([^=>]|$)`)

// index records the vals and defs of the sources.
func (s *playSrc) index() {
	s.defs, s.byName, s.memo = nil, map[string][]int{}, map[int]string{}
	s.packages, s.objects, s.refs = map[string]bool{}, map[string][]int{}, nil
	s.clauses, s.quals = map[[2]int][][]string{}, map[[2]int][]string{}
	s.types, s.objectBlocks, s.declared, s.bases = map[string][]playTpl{}, map[string][]playTpl{}, map[playTpl]map[string]bool{}, map[playTpl]*playBases{}
	s.params, s.pending = map[playTpl]map[string]bool{}, map[playTpl]bool{}
	s.hidden, s.shown, s.hiddenTypes, s.aliases = map[playTpl]map[string]bool{}, map[playTpl]map[string]bool{}, map[playTpl]map[string]bool{}, map[playTpl]map[string]bool{}
	mark := func(m map[playTpl]map[string]bool, t playTpl, name string) {
		if m[t] == nil {
			m[t] = map[string]bool{}
		}
		m[t][name] = true
	}
	for i := range s.files {
		f := &s.files[i]
		for b, k := range f.blocks {
			if path, ok := f.owner(b); ok && k.kind == 'o' {
				p := strings.Join(path, ".")
				if !slices.Contains(s.objects[p], i) {
					s.objects[p] = append(s.objects[p], i)
				}
				s.objectBlocks[p] = append(s.objectBlocks[p], playTpl{i, b})
			}
			if k.parent >= 0 && k.name != "" && k.kind != 'b' {
				switch {
				case !privateBefore(f.mask, k.at):
					mark(s.shown, playTpl{i, k.parent}, k.name)
				case k.kind == 'o':
					mark(s.hidden, playTpl{i, k.parent}, k.name)
				default:
					mark(s.hiddenTypes, playTpl{i, k.parent}, k.name)
				}
			}
			if k.kind != 't' {
				continue
			}
			if path, ok := f.owner(k.parent); ok {
				p := strings.Join(append(path, k.name), ".")
				s.types[p] = append(s.types[p], playTpl{i, b})
			}
		}
		// A template's parameters: a val or var one (and those of a case
		// class) a member, others names of its body.
		var heads [][2]int
		for b, k := range f.blocks {
			if k.head == "" || k.kind == 'b' {
				continue
			}
			heads = append(heads, [2]int{k.at, k.at + len(k.head)})
			caseClass := strings.HasSuffix(strings.TrimRight(f.mask[:k.at], " \t\r\n"), "case")
			members, hidden, plain := headParams(k.head, caseClass)
			for _, n := range members {
				mark(s.declared, playTpl{i, b}, n)
				if slices.Contains(hidden, n) {
					mark(s.hidden, playTpl{i, b}, n)
				} else {
					mark(s.shown, playTpl{i, b}, n)
				}
			}
			for _, n := range plain {
				mark(s.params, playTpl{i, b}, n)
			}
		}
		for _, m := range declaration.FindAllStringSubmatchIndex(f.mask, -1) {
			// Not a parameter: class K(private val x: Int).
			if slices.ContainsFunc(heads, func(h [2]int) bool { return h[0] <= m[0] && m[0] < h[1] }) {
				continue
			}
			if j := strings.TrimRight(f.mask[:m[0]], " \t\r\n"); strings.HasSuffix(j, "(") || strings.HasSuffix(j, ",") {
				continue
			}
			t := playTpl{i, f.blockAt(m[0])}
			mark(s.declared, t, f.mask[m[2]:m[3]])
			if privateBefore(f.mask, m[0]) {
				mark(s.hidden, t, f.mask[m[2]:m[3]])
			} else {
				mark(s.shown, t, f.mask[m[2]:m[3]])
			}
		}
		for _, m := range typeAlias.FindAllStringSubmatchIndex(f.mask, -1) {
			t := playTpl{i, f.blockAt(m[2])}
			mark(s.aliases, t, f.mask[m[2]:m[3]])
			if privateBefore(f.mask, m[0]+strings.Index(f.mask[m[0]:m[1]], "type")) {
				mark(s.hiddenTypes, t, f.mask[m[2]:m[3]])
			}
		}
		for n := range f.pkg {
			s.packages[strings.Join(f.pkg[:n+1], ".")] = true
		}
		for _, m := range definition.FindAllStringSubmatchIndex(f.mask, -1) {
			d := playDef{file: i, block: f.blockAt(m[0]), at: m[4], expr: expression(f.lits[m[4]:])}
			d.path, d.member = f.owner(d.block)
			name := f.mask[m[2]:m[3]]
			s.byName[name] = append(s.byName[name], len(s.defs))
			s.defs = append(s.defs, d)
		}
	}
}

// playDecl is a declaration of a module: its file, and the offset and
// version expression after its '%'.
type playDecl struct {
	file, at int
	expr     string
}

// declarations returns the declarations that the sources give the module
// name ("pekko-stream" % <expression>) and that may be the settings of
// the project with index mod.
func (s *playSrc) declarations(name string, mod int) []playDecl {
	re := regexp.MustCompile(`"` + regexp.QuoteMeta(name) + `"\s*%`)
	var out []playDecl
	for i, f := range s.files {
		for _, m := range re.FindAllStringIndex(f.lits, -1) {
			if rest := f.lits[m[1]:]; !strings.HasPrefix(rest, "%") && f.gives(m[0], mod) {
				out = append(out, playDecl{i, m[1], expression(rest)})
			}
		}
	}
	return out
}

// quoted reports whether the sources write name as a string literal where
// it may be in the settings of the project with index mod.
func (s *playSrc) quoted(name string, mod int) bool {
	lit := `"` + name + `"`
	for _, f := range s.files {
		for o := 0; ; {
			i := strings.Index(f.lits[o:], lit)
			if i < 0 {
				break
			}
			if f.gives(o+i, mod) {
				return true
			}
			o += i + len(lit)
		}
	}
	return false
}

// playCand is what a name may stand for: a PlayVersion constant, or a def
// of the sources (def >= 0).
type playCand struct {
	constant string
	def      int
}

// agree returns the constant that all of cands stand for; none when they
// differ, one does not hold a constant or there are none.
func (s *playSrc) agree(cands []playCand) (string, bool) {
	n := ""
	for i, c := range cands {
		v, ok := c.constant, false
		if c.def >= 0 {
			v, ok = s.resolveDef(c.def)
		} else {
			_, ok = s.constants[v]
		}
		if !ok || i > 0 && v != n {
			return "", false
		}
		n = v
	}
	return n, len(cands) > 0
}

// resolveDef returns the constant the def with index i holds; a cycle
// holds none.
func (s *playSrc) resolveDef(i int) (string, bool) {
	if v, seen := s.memo[i]; seen {
		return v, v != "" && v != "\x00"
	}
	s.memo[i] = "\x00"
	d := s.defs[i]
	v, ok := s.resolve(d.file, d.at, d.expr)
	if !ok {
		v = ""
	}
	s.memo[i] = v
	return v, ok
}

// playVersionPath is the path of Play's object of constants.
var playVersionPath = []string{"play", "core", "PlayVersion"}

// rooted returns path without a leading _root_.
func rooted(path []string) []string {
	if len(path) > 0 && path[0] == "_root_" {
		return path[1:]
	}
	return path
}

// playBinding is what a name stands for where the sources use it (lookup).
type playBinding struct {
	// objects are the paths of the objects and packages of the sources it
	// names, cands the vals, defs and PlayVersion constants.
	objects [][]string
	cands   []playCand
	// paths are the paths that an import gives it, unaliased
	// (play.core.PlayVersion after import play.core.{PlayVersion => PV}),
	// and Play's PlayVersion that import play.core._ brings.
	paths [][]string
	// bound is set when something binds the name that jvmup cannot follow:
	// a member of PlayVersion that is no version constant.
	bound bool
}

func (b *playBinding) found() bool {
	return b.bound || len(b.objects) > 0 || len(b.cands) > 0 || len(b.paths) > 0
}

// playAt reports whether the path qual, at offset at of file f, names
// Play's play.core.PlayVersion: in full, or through what its first name
// binds to (lookup), an import of Play's object (also renamed) or of
// play.core (import play.core._). A bare PlayVersion that nothing jvmup
// reads binds is not Play's: Play's sbt plugin does not import it (sbt
// 1.11.7 and 2.1.1 find no PlayVersion without an import), so a library or
// another plugin brings it. Only the first n import clauses of f count.
func (s *playSrc) playAt(f, at int, qual []string, n int) bool {
	if qual[0] == "_root_" {
		return slices.Equal(qual[1:], playVersionPath)
	}
	b, ok := s.lookup(f, at, qual[0], n)
	if !ok || !b.found() {
		// Nothing jvmup reads binds it: play is the top-level package.
		return slices.Equal(qual, playVersionPath)
	}
	paths := slices.Concat(b.paths, b.objects)
	return len(b.cands) == 0 && len(paths) > 0 && !slices.ContainsFunc(paths, func(p []string) bool {
		return !slices.Equal(slices.Concat(rooted(p), qual[1:]), playVersionPath)
	})
}

// sbtImports are the wildcard imports sbt adds to every .sbt file (sbt
// 1.11.7 and 2.1.1, sbt.internal.BuildUtil): what they bring is not taken
// for a library's that may hide a name of the sources, as it would in
// every .sbt file.
var sbtImports = [][]string{{"sbt"}, {"sbt", "Keys"}, {"Keys"}, {"sbt", "nio", "Keys"}, {"sbt", "BareBuildSyntax"}}

// known reports whether path names a package of the sources or an object
// that file f sees: one of a .scala file, or of f itself, also one that an
// object of the path before inherits (inheritedObjects).
func (s *playSrc) known(f int, path []string) bool {
	p := strings.Join(path, ".")
	return s.packages[p] || slices.ContainsFunc(s.objects[p], func(g int) bool { return g == f || s.files[g].scala }) ||
		slices.ContainsFunc(s.inheritedObjects(path), func(o playObj) bool { return s.sees(f, o) })
}

// isAutoPlugin reports whether path names sbt's AutoPlugin, as sbt's
// imports (import sbt._, of each .sbt file) or a path in full bring it.
func isAutoPlugin(path []string) bool {
	return slices.Equal(rooted(path), []string{"sbt", "AutoPlugin"})
}

// parentAt returns the classes and traits of the sources that path, a
// parent named at offset at of file f, names, as Scala binds a name (the
// first scope around that binds it, as lookup), and whether it names sbt's
// AutoPlugin. steps are where one is a class or trait that a template
// around, or the object a path names, inherits. It is not ok when jvmup
// cannot tell: a class or trait of a library, a type member (type T =
// ...), or a library's wildcard or parent that may bind it first.
//
// A type binds as a term does (scalac 2.12.20 and 3.9.0): a class or trait
// that a template around inherits before a definition around it (Scala 3
// refuses that as ambiguous, but for a top-level one of a .scala file),
// an import and a member of the package in another file. A member of the
// empty package is no member of _root_.
func (s *playSrc) parentAt(f, at int, path []string) (tpls []playTpl, steps []playStep, autoPlugin, ok bool) {
	// of returns the classes and traits named name of the objects and
	// packages owners name: their own, else those an object inherits.
	of := func(owners [][]string, name string) ([]playTpl, []playStep, bool) {
		var out []playTpl
		var steps []playStep
		for _, p := range owners {
			t := s.types[strings.Join(append(slices.Clone(p), name), ".")]
			if len(t) == 0 {
				for _, o := range s.objectBlocks[strings.Join(p, ".")] {
					if s.aliases[o][name] {
						return nil, nil, false
					}
					it, st, _, _ := s.inheritedTypes(o, name)
					t = append(t, it...)
					steps = addSteps(steps, st...)
				}
			}
			if len(t) == 0 {
				return nil, nil, false
			}
			out = append(out, t...)
		}
		return out, steps, len(out) > 0
	}
	// aliased reports whether an object owners name has a type member
	// named name, its own or inherited: it binds the name, and jvmup does
	// not follow it.
	aliased := func(owners [][]string, name string) bool {
		return slices.ContainsFunc(owners, func(p []string) bool {
			return slices.ContainsFunc(s.objectBlocks[strings.Join(p, ".")], func(o playTpl) bool {
				it, _, bound, _ := s.inheritedTypes(o, name)
				return s.aliases[o][name] || bound && len(it) == 0
			})
		})
	}
	file := &s.files[f]
	n := len(file.imports)
	name := path[len(path)-1]
	if path[0] == "_root_" {
		// No class: extends _root_ {, or _root_.Base of the empty package.
		if len(path) > 2 && s.packages[path[1]] {
			if tpls, steps, ok = of([][]string{path[1 : len(path)-1]}, name); ok {
				return tpls, steps, false, true
			}
		}
		return nil, nil, isAutoPlugin(path), isAutoPlugin(path)
	}
	if len(path) > 1 {
		if tpls, steps, ok = of(s.objectPaths(f, at, path[:len(path)-1], n), name); ok {
			return tpls, steps, false, true
		}
		// sbt.AutoPlugin, when the sources do not bind sbt (as playAt
		// reads play).
		b, bound := s.lookup(f, at, path[0], n)
		auto := isAutoPlugin(path) && (!bound || !b.found())
		return nil, nil, auto, auto
	}
	visible := file.visible(at, n)
	// lib is set once a scope inside has a library's wildcard import, inh
	// once a template inside extends a class or trait jvmup cannot read.
	lib, inh := false, false
	for blk := file.blockAt(at); ; blk = file.blocks[blk].parent {
		var found []playTpl
		for k, kb := range file.blocks {
			if kb.kind == 't' && kb.name == name && kb.parent == blk {
				found = append(found, playTpl{f, k})
			}
		}
		if len(found) > 0 || s.aliases[playTpl{f, blk}][name] {
			return found, nil, false, len(found) > 0 && !(inh && (!s.scala3 || blk < 0 && file.scala))
		}
		if blk >= 0 && (len(file.blocks[blk].parents) > 0 || file.blocks[blk].unread) {
			t, st, bound, open := s.inheritedTypes(playTpl{f, blk}, name)
			if bound {
				return t, st, false, len(t) > 0 && !inh
			}
			inh = inh || open
		}
		if blk < 0 && !s.scala3 {
			if t, ok := s.packageType(f, name); ok {
				return t, nil, false, !lib && !inh
			}
		}
		named, auto := false, false
		for _, k := range visible {
			c := &file.imports[k]
			if from, ok := c.names[name]; ok && c.block == blk {
				named = true
				if isAutoPlugin(append(s.clauseQual(f, k), from)) {
					auto = true
				} else if t, st, ok := of(s.clausePaths(f, k), from); ok {
					found = append(found, t...)
					steps = addSteps(steps, st...)
				} else {
					return nil, nil, false, false
				}
			}
		}
		if named {
			return found, steps, auto, !lib && !inh
		}
		here := false
		for _, k := range visible {
			if c := &file.imports[k]; c.block == blk && c.wildcard && !c.selected[name] {
				if isAutoPlugin(append(s.clauseQual(f, k), name)) {
					auto = true
				} else if t, st, ok := of(s.clausePaths(f, k), name); ok {
					found = append(found, t...)
					steps = addSteps(steps, st...)
				} else if aliased(s.clausePaths(f, k), name) {
					// A type member it brings binds the name.
					return nil, nil, false, false
				}
				here = here || s.library(f, k)
			}
		}
		if blk < 0 && !file.scala && name == "AutoPlugin" {
			// sbt imports sbt._ into every .sbt file.
			auto = true
		}
		if len(found) > 0 || auto {
			return found, steps, auto, !lib && !inh
		}
		lib = lib || here
		if blk < 0 {
			break
		}
	}
	if s.scala3 {
		if t, ok := s.packageType(f, name); ok {
			return t, nil, false, !lib && !inh
		}
	}
	return nil, nil, false, false
}

// inheritedTypes returns the classes and traits named name that template
// t inherits: nested in the classes and traits of the sources it extends,
// not private ones (scalac 2.12.20 and 3.9.0), with their steps: t's own,
// by which it reached what it extends, and t's to each. bound
// is set when one of them, or a type member, binds the name; open when a
// parent jvmup cannot read may.
func (s *playSrc) inheritedTypes(t playTpl, name string) (tpls []playTpl, steps []playStep, bound, open bool) {
	a := s.ancestors(t.f, t.b)
	for _, u := range a.tpls {
		if s.hiddenTypes[u][name] {
			continue
		}
		bound = bound || s.aliases[u][name]
		for k, kb := range s.files[u.f].blocks {
			if kb.parent == u.b && kb.kind == 't' && kb.name == name {
				tpls = append(tpls, playTpl{u.f, k})
				steps = addSteps(steps, append(slices.Clone(a.steps), playStep{t, u})...)
			}
		}
	}
	return tpls, steps, bound || len(tpls) > 0, a.open
}

// packageType returns the classes and traits named name that another file
// defines in a package around file f, as packageMember finds objects.
func (s *playSrc) packageType(f int, name string) ([]playTpl, bool) {
	file := &s.files[f]
	scopes := slices.Clone(file.pkgs)
	slices.Reverse(scopes)
	if len(file.pkgs) == 0 {
		scopes = append(scopes, nil)
	}
	for _, p := range scopes {
		var out []playTpl
		for _, t := range s.types[strings.Join(append(slices.Clone(p), name), ".")] {
			if t.f != f && s.files[t.f].scala {
				out = append(out, t)
			}
		}
		if len(out) > 0 {
			return out, true
		}
	}
	return nil, false
}

// ancestors returns what template block b of file f inherits: its parents,
// as parentAt binds their names where its head is, and theirs.
func (s *playSrc) ancestors(f, b int) playBases {
	key := playTpl{f, b}
	if a, ok := s.bases[key]; ok {
		if a == nil {
			// Being read: binding a parent's name asked for it (import
			// Versions._ before object Versions extends BaseVersions, whose
			// members do not bind that name), or a cycle, which Scala
			// refuses. What is read on the way is not kept.
			s.pending[key] = true
			return playBases{}
		}
		return *a
	}
	outer := s.pending
	s.pending = map[playTpl]bool{}
	defer func() {
		delete(s.pending, key)
		if len(s.pending) > 0 {
			delete(s.bases, key)
		}
		maps.Copy(outer, s.pending)
		s.pending = outer
	}()
	s.bases[key] = nil
	k := s.files[f].blocks[b]
	out := playBases{open: k.unread}
	for _, p := range k.parents {
		tpls, steps, auto, ok := s.parentAt(f, k.at, p)
		if !ok {
			out.open = true
			continue
		}
		out.autoPlugin = out.autoPlugin || auto
		out.steps = addSteps(out.steps, steps...)
		for _, t := range tpls {
			a := s.ancestors(t.f, t.b)
			for _, u := range append([]playTpl{t}, a.tpls...) {
				if !slices.Contains(out.tpls, u) {
					out.tpls = append(out.tpls, u)
				}
			}
			out.steps = addSteps(out.steps, a.steps...)
			out.autoPlugin = out.autoPlugin || a.autoPlugin
			out.open = out.open || a.open
		}
	}
	s.bases[key] = &out
	return out
}

// declares reports whether block t binds name itself: a val, var or def
// (abstract too), or an object, class or trait in it.
func (s *playSrc) declares(t playTpl, name string) bool {
	if s.declared[t][name] {
		return true
	}
	return slices.ContainsFunc(s.files[t.f].blocks, func(k playBlock) bool {
		return k.parent == t.b && k.name == name && k.kind != 'b'
	})
}

// inherits reports whether block t binds name as a member that the
// templates extending it inherit: not a private one (private or
// private[this]), which scalac 2.12.20 and 3.9.0 skip, binding the name
// in a scope around; but an overload that is not private is inherited.
func (s *playSrc) inherits(t playTpl, name string) bool {
	return s.declares(t, name) && (!s.hidden[t][name] || s.shown[t][name])
}

// inherited returns what the members that template block b of file f
// inherits bind name to: the vals and defs of the classes and traits of
// the sources it extends (cands); bound is set when another member binds
// it (abstract, an object, a member of sbt's AutoPlugin), open when a
// parent jvmup cannot read may. A def whose value reads a member that the
// template, or another class it extends, may override is bound, not
// followed: Scala calls the override. So is one of a class or trait
// nested in a template whose members a template around overrides
// (rebound).
func (s *playSrc) inherited(f, b int, name string) (cands []playCand, bound, open bool) {
	a := s.ancestors(f, b)
	// others are the templates that declare the name without a val or def
	// jvmup follows (a val parameter, an abstract member).
	var others []playTpl
	for _, t := range a.tpls {
		if !s.inherits(t, name) {
			continue
		}
		bound = true
		found := false
		for _, i := range s.byName[name] {
			if d := s.defs[i]; d.file == t.f && d.block == t.b {
				found = true
				if s.overridden(f, b, t, d.expr) {
					return nil, true, a.open
				}
				cands = append(cands, playCand{def: i})
			}
		}
		if !found {
			others = append(others, t)
		}
	}
	// One of a class that extends the def's overrides it:
	// class Pinned(override val pekko: String) extends Base.
	for _, c := range cands {
		d := s.defs[c.def]
		if slices.ContainsFunc(others, func(u playTpl) bool {
			return slices.Contains(s.ancestors(u.f, u.b).tpls, playTpl{d.file, d.block})
		}) {
			return nil, true, a.open
		}
	}
	if slices.ContainsFunc(cands, func(c playCand) bool { return s.rebound(a.steps, c.def) }) {
		return nil, true, a.open
	}
	if a.autoPlugin && slices.Contains(autoPluginMembers, name) {
		bound = true
	}
	return cands, bound, a.open
}

// overridden reports whether the value expr of a def of template t, which
// template block b of file f inherits, reads a member of t (also through
// other defs of t) that b or another template it extends declares too. A
// private member is not overridden.
func (s *playSrc) overridden(f, b int, t playTpl, expr string) bool {
	lineage := append([]playTpl{t}, s.ancestors(t.f, t.b).tpls...)
	others := []playTpl{{f, b}}
	for _, u := range s.ancestors(f, b).tpls {
		if !slices.Contains(lineage, u) {
			others = append(others, u)
		}
	}
	seen := map[string]bool{}
	var walk func(expr string) bool
	walk = func(expr string) bool {
		if expr == "" || expr[0] == '"' {
			return false
		}
		n := splitPath(expr)[0]
		if seen[n] || !slices.ContainsFunc(lineage, func(u playTpl) bool { return s.declares(u, n) }) {
			return false
		}
		seen[n] = true
		if slices.ContainsFunc(lineage, func(u playTpl) bool { return s.inherits(u, n) }) &&
			slices.ContainsFunc(others, func(u playTpl) bool { return s.inherits(u, n) }) {
			return true
		}
		for _, i := range s.byName[n] {
			if d := s.defs[i]; slices.Contains(lineage, playTpl{d.file, d.block}) && walk(d.expr) {
				return true
			}
		}
		return false
	}
	return walk(expr)
}

// rebound reports whether the value of def i reads, also through other
// defs, a member of the holder of one of steps (or of a class or trait it
// extends) that the step's template, or another it extends, overrides:
// a def nested in the holder reads its members as that template has them
// (scalac 2.12.20 and 3.9.0). A name that a scope inside the holder binds
// first (the nested object's own val) is not the holder's.
func (s *playSrc) rebound(steps []playStep, i int) bool {
	d := s.defs[i]
	return s.reboundExpr(steps, d.file, d.block, d.expr, i)
}

// reboundExpr reports whether the value expr in block b of file f reads,
// as rebound has it, a member that a step's template overrides; def is
// the def expr is the value of, -1 for none.
func (s *playSrc) reboundExpr(steps []playStep, f, b int, expr string, def int) bool {
	for _, st := range steps {
		lineage := append([]playTpl{st.holder}, s.ancestors(st.holder.f, st.holder.b).tpls...)
		others := []playTpl{st.by}
		for _, u := range s.ancestors(st.by.f, st.by.b).tpls {
			if !slices.Contains(lineage, u) {
				others = append(others, u)
			}
		}
		seen := map[int]bool{}
		var walk func(i int) bool
		// defs walks the defs named n of the templates of scope.
		defs := func(scope []playTpl, n string) bool {
			for _, j := range s.byName[n] {
				if d := s.defs[j]; slices.Contains(scope, playTpl{d.file, d.block}) && walk(j) {
					return true
				}
			}
			return false
		}
		// walkAt walks the value expr in block b of file f.
		walkAt := func(f, b int, expr string) bool {
			if expr == "" || expr[0] == '"' {
				return false
			}
			n := splitPath(expr)[0]
			file := &s.files[f]
			for blk := b; blk >= 0; blk = file.blocks[blk].parent {
				t := playTpl{f, blk}
				if slices.Contains(lineage, t) {
					if slices.ContainsFunc(lineage, func(u playTpl) bool { return s.inherits(u, n) }) &&
						slices.ContainsFunc(others, func(u playTpl) bool { return s.inherits(u, n) }) {
						return true
					}
					return defs(lineage, n)
				}
				if s.declares(t, n) {
					return defs([]playTpl{t}, n)
				}
				if k := file.blocks[blk]; len(k.parents) > 0 || k.unread {
					var scope []playTpl
					for _, u := range s.ancestors(f, blk).tpls {
						if s.inherits(u, n) {
							scope = append(scope, u)
						}
					}
					if len(scope) > 0 {
						return defs(scope, n)
					}
				}
			}
			// Outside the holder: not its member.
			return false
		}
		walk = func(i int) bool {
			if seen[i] {
				return false
			}
			seen[i] = true
			d := s.defs[i]
			return walkAt(d.file, d.block, d.expr)
		}
		if def >= 0 && walk(def) || def < 0 && walkAt(f, b, expr) {
			return true
		}
	}
	return false
}

// overriddenAt reports whether the version expression expr of a
// declaration at offset at of file f, in the body of a class or trait
// (also nested in one), reads a member of that class or trait that a
// template of the sources extending it overrides: that template's own
// declaration has another version (trait Base { def v = ...; val deps =
// Seq(... % v) } and object Deps extends Base { override def v = ... }).
func (s *playSrc) overriddenAt(f, at int, expr string) bool {
	file := &s.files[f]
	var steps []playStep
	for blk := file.blockAt(at); blk >= 0; blk = file.blocks[blk].parent {
		if file.blocks[blk].kind != 't' {
			continue
		}
		holder := playTpl{f, blk}
		for g := range s.files {
			for k, kb := range s.files[g].blocks {
				if (len(kb.parents) > 0 || kb.unread) && slices.Contains(s.ancestors(g, k).tpls, holder) {
					steps = addSteps(steps, playStep{playTpl{g, k}, holder})
				}
			}
		}
	}
	return len(steps) > 0 && s.reboundExpr(steps, f, file.blockAt(at), expr, -1)
}

// playObj is the body of an object that a path names through the classes
// and traits its objects extend (inheritedObjects): block t, the body of
// the object the path starts with (root), and the steps on the way.
type playObj struct {
	t, root playTpl
	steps   []playStep
}

// inheritedObjects returns the bodies of the objects that path names
// through the classes and traits an object of the path before extends:
// Deps.Versions for object Deps extends Base and trait Base { object
// Versions }, and objects nested in those. A private object is not
// inherited, and no template overrides an object (scalac 2.12.20 and 3.9.0
// refuse it). It returns none for a path of objectBlocks.
func (s *playSrc) inheritedObjects(path []string) []playObj {
	if len(path) < 2 || len(s.objectBlocks[strings.Join(path, ".")]) > 0 {
		return nil
	}
	prefix, name := path[:len(path)-1], path[len(path)-1]
	var outer []playObj
	for _, t := range s.objectBlocks[strings.Join(prefix, ".")] {
		outer = append(outer, playObj{t: t, root: t})
	}
	outer = append(outer, s.inheritedObjects(prefix)...)
	var out []playObj
	nested := func(t, root playTpl, steps []playStep) bool {
		found := false
		for k, kb := range s.files[t.f].blocks {
			if kb.parent == t.b && kb.kind == 'o' && kb.name == name {
				out = append(out, playObj{playTpl{t.f, k}, root, steps})
				found = true
			}
		}
		return found
	}
	for _, o := range outer {
		// The steps by which the object reached what it extends (object
		// Deps extends Base in object O extends Outer, with trait Outer {
		// trait Base }) count for what is nested in it too.
		a := s.ancestors(o.t.f, o.t.b)
		steps := addSteps(slices.Clone(o.steps), a.steps...)
		// Its own, which has no path when it is reached through a parent.
		if len(o.steps) > 0 && nested(o.t, o.root, steps) || s.declares(o.t, name) {
			continue
		}
		for _, u := range a.tpls {
			if s.inherits(u, name) {
				nested(u, o.root, addSteps(slices.Clone(steps), playStep{o.t, u}))
			}
		}
	}
	return out
}

// sees reports whether file f sees the object body o: the object its path
// starts with is one of a .scala file, or of f.
func (s *playSrc) sees(f int, o playObj) bool {
	return o.root.f == f || s.files[o.root.f].scala
}

// addSteps returns steps with those of more it does not have: each
// diamond of parents would double them.
func addSteps(steps []playStep, more ...playStep) []playStep {
	for _, st := range more {
		if !slices.Contains(steps, st) {
			steps = append(steps, st)
		}
	}
	return steps
}

// lookup returns what name stands for at offset at of file f, as Scala
// binds it (observed with sbt 1.11.7 and 2.1.1): the first scope around
// it, from the innermost, that binds the name gives it. In a scope a
// definition binds first (a val, def or object of the block, or a member
// of the object whose body it is), then an import by name, then a
// wildcard import; a .sbt file also has sbt's imports of AutoPlugins of a
// package by name and of their autoImport objects. A member of the file's
// packages (each package clause's; the empty package's only from a file
// in it) or a top-level package, defined elsewhere, binds last, after
// every import; Scala 2.12 (sbt 1) binds it before the imports of the file
// itself, but after those of a block. Only the first n import clauses of
// f count.
//
// A class or trait binds the members it inherits as its own definitions:
// before an import of its body and anything around it, a member of the
// package in another file too (observed with sbt 1.11.7 and 2.1.1; Scala
// refuses a definition of a scope around it in the file as ambiguous,
// but for a top-level one of a .scala file in Scala 3).
//
// It is not ok when nothing binds the name, or when a wildcard import of a
// library (library), which may bring names jvmup does not see, may bind
// it first: one of a scope inside the binding's hides a wildcard import
// and a package member of another file. A definition or an import by name
// of a scope around it is not hidden: Scala refuses that build as
// ambiguous, as it does two wildcard imports of one scope that bring the
// name. A class or trait that extends one jvmup cannot read (a library's)
// may inherit the name: it hides what an import or a package member
// around it binds.
func (s *playSrc) lookup(f, at int, name string, n int) (playBinding, bool) {
	file := &s.files[f]
	visible := file.visible(at, n)
	result := func(b playBinding, hidden bool) (playBinding, bool) {
		if hidden {
			return playBinding{}, false
		}
		return b, true
	}
	// lib is set once a scope inside has a library's wildcard import, inh
	// once a template inside extends a class or trait jvmup cannot read.
	lib, inh := false, false
	for blk := file.blockAt(at); ; blk = file.blocks[blk].parent {
		var b playBinding
		defined := false
		for _, i := range s.byName[name] {
			if d := s.defs[i]; d.file == f && d.block == blk {
				b.cands = append(b.cands, playCand{def: i})
				defined = true
			}
		}
		for _, k := range file.named[name] {
			if file.blocks[k].parent == blk {
				defined = true
				if path, ok := file.owner(k); ok {
					b.objects = append(b.objects, path)
				}
			}
		}
		if !defined && (s.declared[playTpl{f, blk}][name] || s.params[playTpl{f, blk}][name]) {
			// Abstract, with parameters, or a parameter of the class.
			b.bound, defined = true, true
		}
		if defined {
			// Scala 3 refuses an inherited member and a definition around
			// it in the file as ambiguous, but for a top-level one of a
			// .scala file; Scala 2 takes the inherited member (2.12.20
			// refuses it too, observed with sbt 1.11.7).
			return result(b, inh && (!s.scala3 || blk < 0 && file.scala))
		}
		if blk >= 0 && (len(file.blocks[blk].parents) > 0 || file.blocks[blk].unread) {
			cands, bound, open := s.inherited(f, blk, name)
			if bound {
				b.cands, b.bound = cands, len(cands) == 0
				// An object it inherits: Versions in object Deps extends Base.
				if path, ok := file.owner(blk); ok && len(cands) == 0 {
					if p := append(path, name); len(s.inheritedObjects(p)) > 0 {
						b.objects = append(b.objects, p)
					}
				}
				return result(b, inh)
			}
			inh = inh || open
		}
		if blk < 0 && !s.scala3 {
			// sbt 1.11.7 warns: "This wildcard import imports X, which is
			// shadowed by Y. This is not according to the language
			// specification".
			if pb, ok := s.packageMember(f, name); ok {
				return result(pb, lib || inh)
			}
		}
		named := false
		for _, k := range visible {
			if from, ok := file.imports[k].names[name]; ok && file.imports[k].block == blk {
				named = true
				s.imported(&b, f, k, from)
			}
		}
		if blk < 0 && !file.scala && s.pluginByName(&b, name) {
			named = true
		}
		if named {
			return result(b, inh)
		}
		here := false
		for _, k := range visible {
			if c := &file.imports[k]; c.block == blk && c.wildcard && !c.selected[name] {
				s.brought(&b, f, k, name)
				here = here || s.library(f, k)
			}
		}
		if blk < 0 && !file.scala && s.autoImported(&b, f, name) {
			here = true
		}
		if b.found() {
			return result(b, lib || inh)
		}
		lib = lib || here
		if blk < 0 {
			break
		}
	}
	if s.scala3 {
		if pb, ok := s.packageMember(f, name); ok {
			return result(pb, lib || inh)
		}
	}
	return playBinding{}, false
}

// pluginByName adds to b the AutoPlugin object of a package named name,
// which sbt imports into .sbt files by name (import _root_.a.Plugin;
// sbt.internal.DetectedPlugins, sbt 1.11.7 and 2.x), and reports whether
// there is one. An AutoPlugin of the empty package is not imported: it is
// a member of the empty package (packageMember).
func (s *playSrc) pluginByName(b *playBinding, name string) bool {
	found := false
	for g := range s.files {
		other := &s.files[g]
		if !other.scala {
			continue
		}
		for _, k := range other.named[name] {
			if path, ok := other.owner(k); ok && other.blocks[k].parent < 0 && len(path) > 1 && s.plugin(g, k) {
				found = true
				b.objects = append(b.objects, path)
				b.paths = append(b.paths, path)
			}
		}
	}
	return found
}

// autoImported adds to b the members named name of the autoImport objects
// of AutoPlugins, which sbt imports into the .sbt file f with wildcards
// (import a.Plugin.autoImport._), and reports whether one extends a class
// or trait jvmup cannot read, which may bring names it does not see.
func (s *playSrc) autoImported(b *playBinding, f int, name string) (open bool) {
	for g := range s.files {
		other := &s.files[g]
		if !other.scala {
			continue
		}
		for k := range other.blocks {
			path, ok := other.owner(k)
			if !ok || !s.autoImport(g, k) {
				continue
			}
			c, bound := s.members(f, [][]string{path}, name)
			b.cands = append(b.cands, c...)
			b.bound = b.bound || bound
			if p := slices.Concat(path, []string{name}); s.known(f, p) {
				b.objects = append(b.objects, p)
			}
			open = open || s.ancestors(g, k).open
		}
	}
	return open
}

// packageMember returns what name stands for as a member of a package
// around file f that another file defines: of each package of its package
// clauses, the innermost first, then of the empty package (from a file in
// it) or a top-level package.
func (s *playSrc) packageMember(f int, name string) (playBinding, bool) {
	file := &s.files[f]
	scopes := slices.Clone(file.pkgs)
	slices.Reverse(scopes)
	scopes = append(scopes, nil)
	for _, p := range scopes {
		var b playBinding
		path := append(slices.Clone(p), name)
		key := strings.Join(path, ".")
		// sbt 1.11.7 and 2.1.1 do not find an object of the empty package
		// from a file of another package.
		visible := len(p) > 0 || len(file.pkgs) == 0
		if s.packages[key] || visible && slices.ContainsFunc(s.objects[key], func(g int) bool { return g != f && s.files[g].scala }) {
			b.objects = append(b.objects, path)
		}
		for _, i := range s.byName[name] {
			if d := s.defs[i]; visible && d.file != f && d.block < 0 && d.member && s.files[d.file].scala && slices.Equal(d.path, p) {
				b.cands = append(b.cands, playCand{def: i})
			}
		}
		if slices.Equal(path, playVersionPath) {
			// Play's, from its sbt plugin.
			b.paths = append(b.paths, path)
		}
		if b.found() {
			return b, true
		}
	}
	return playBinding{}, false
}

// imported adds to b what import clause k of file f gives the name it
// imports as from.
func (s *playSrc) imported(b *playBinding, f, k int, from string) {
	q := s.clauseQual(f, k)
	b.bound = true
	b.paths = append(b.paths, slices.Concat(q, []string{from}))
	if slices.Equal(q, playVersionPath) {
		b.cands = append(b.cands, playCand{constant: from, def: -1})
		return
	}
	paths := s.clausePaths(f, k)
	for _, p := range paths {
		if path := slices.Concat(p, []string{from}); s.known(f, path) {
			b.objects = append(b.objects, path)
		}
	}
	c, _ := s.members(f, paths, from)
	b.cands = append(b.cands, c...)
}

// brought adds to b what wildcard import clause k of file f brings named
// name: a member of PlayVersion, Play's PlayVersion from play.core, or a
// member of the objects and packages of the sources its path names.
func (s *playSrc) brought(b *playBinding, f, k int, name string) {
	q := s.clauseQual(f, k)
	switch {
	case slices.Equal(q, playVersionPath):
		if _, ok := s.constants[name]; ok {
			b.cands = append(b.cands, playCand{constant: name, def: -1})
		} else if s.playNames[name] {
			b.bound = true
		}
	case slices.Equal(q, playVersionPath[:2]) && name == "PlayVersion":
		b.paths = append(b.paths, playVersionPath)
	default:
		paths := s.clausePaths(f, k)
		for _, p := range paths {
			if path := slices.Concat(p, []string{name}); s.known(f, path) {
				b.objects = append(b.objects, path)
			}
		}
		c, bound := s.members(f, paths, name)
		b.cands = append(b.cands, c...)
		b.bound = b.bound || bound
	}
}

// library reports whether wildcard import clause k of file f may bring
// names jvmup does not see: its path names no object of the sources (a
// library may add members to a package of theirs; observed with sbt 1.11.7
// and 2.1.1), nor Play's PlayVersion, nor what sbt imports itself
// (sbtImports); or it names an object that extends a class or trait jvmup
// cannot read.
func (s *playSrc) library(f, k int) bool {
	q := s.clauseQual(f, k)
	if slices.Equal(q, playVersionPath) || slices.ContainsFunc(sbtImports, func(p []string) bool { return slices.Equal(p, q) }) {
		return false
	}
	paths := s.clausePaths(f, k)
	return len(paths) == 0 || slices.ContainsFunc(paths, func(p []string) bool {
		key := strings.Join(p, ".")
		return s.packages[key] || slices.ContainsFunc(s.objectBlocks[key], func(t playTpl) bool { return s.ancestors(t.f, t.b).open }) ||
			slices.ContainsFunc(s.inheritedObjects(p), func(o playObj) bool { return s.ancestors(o.t.f, o.t.b).open })
	})
}

// objectPaths returns the paths of the objects and packages of the sources
// that the path qual, at offset at of file f, may name: its first name as
// lookup binds it, through the first n import clauses of f. A path that
// names nothing of the sources is left out, and none is returned when
// lookup finds no binding it can follow.
func (s *playSrc) objectPaths(f, at int, qual []string, n int) [][]string {
	var out [][]string
	add := func(p []string) {
		if s.known(f, p) && !slices.ContainsFunc(out, func(o []string) bool { return slices.Equal(o, p) }) {
			out = append(out, p)
		}
	}
	if qual[0] == "_root_" {
		// A member of the empty package is no member of _root_ (scalac
		// 2.12.20 and 3.9.0 refuse _root_.Deps).
		if len(qual) > 1 && s.packages[qual[1]] {
			add(qual[1:])
		}
		return out
	}
	b, ok := s.lookup(f, at, qual[0], n)
	if !ok {
		return nil
	}
	for _, p := range b.objects {
		add(slices.Concat(p, qual[1:]))
	}
	return out
}

// clausePaths returns the paths of the sources that the path of import
// clause k of file f may name, as the clauses before it bind it.
func (s *playSrc) clausePaths(f, k int) [][]string {
	key := [2]int{f, k}
	if p, ok := s.clauses[key]; ok {
		return p
	}
	c := s.files[f].imports[k]
	p := s.objectPaths(f, c.at, c.qual, k)
	s.clauses[key] = p
	return p
}

// clauseQual returns the path of import clause k of file f without
// _root_, its first name replaced by the path that an import of it gives
// (lookup): play.core.PlayVersion for PV in import PV._ after import
// play.core.{PlayVersion => PV}.
func (s *playSrc) clauseQual(f, k int) []string {
	key := [2]int{f, k}
	if q, ok := s.quals[key]; ok {
		return q
	}
	c := s.files[f].imports[k]
	q := rooted(c.qual)
	if c.qual[0] != "_root_" {
		// An import repeated gives the same path twice.
		if b, ok := s.lookup(f, c.at, c.qual[0], k); ok && len(b.paths) > 0 && !slices.ContainsFunc(b.paths, func(p []string) bool { return !slices.Equal(p, b.paths[0]) }) {
			q = slices.Concat(rooted(b.paths[0]), c.qual[1:])
		}
	}
	s.quals[key] = q
	return q
}

// plugin reports whether block b of file f is an AutoPlugin object: one
// that extends sbt's AutoPlugin, also through classes and traits of the
// sources (sbt 1.11.7 and 2.1.1 find it so).
func (s *playSrc) plugin(f, b int) bool {
	k := s.files[f].blocks[b]
	return k.kind == 'o' && (strings.Contains(k.head, "AutoPlugin") || s.ancestors(f, b).autoPlugin)
}

// autoImport reports whether block b of file f is the autoImport object of
// an AutoPlugin, whose members sbt imports into .sbt files.
func (s *playSrc) autoImport(f, b int) bool {
	k := s.files[f].blocks[b]
	return k.name == "autoImport" && k.kind == 'o' && k.parent >= 0 && s.plugin(f, k.parent)
}

// members returns the defs named name in the objects or packages that
// paths name, as seen from file f (a .sbt file's own are only its own): an
// object's own, else those it inherits (inherited); of an object a path
// names through inheritance (inheritedObjects) too, but for a def that
// reads a member the object on the way overrides (rebound). bound is set
// when a member jvmup does not follow binds the name: abstract, with
// parameters, an object, or one of sbt's AutoPlugin.
func (s *playSrc) members(f int, paths [][]string, name string) (out []playCand, bound bool) {
	seen := func(g int) bool { return g == f || s.files[g].scala }
	for _, p := range paths {
		own := false
		for _, i := range s.byName[name] {
			if d := s.defs[i]; d.member && len(d.path) > 0 && seen(d.file) && slices.Equal(d.path, p) {
				out = append(out, playCand{def: i})
				own = true
			}
		}
		if own {
			continue
		}
		for _, t := range s.objectBlocks[strings.Join(p, ".")] {
			if !seen(t.f) {
				continue
			}
			if s.declares(t, name) {
				bound = true
				continue
			}
			c, b, _ := s.inherited(t.f, t.b, name)
			out = append(out, c...)
			bound = bound || b && len(c) == 0
		}
		for _, o := range s.inheritedObjects(p) {
			if !s.sees(f, o) {
				continue
			}
			var c []playCand
			b := false
			if s.declares(o.t, name) {
				for _, i := range s.byName[name] {
					if d := s.defs[i]; d.file == o.t.f && d.block == o.t.b {
						c = append(c, playCand{def: i})
					}
				}
				b = len(c) == 0
			} else {
				var inh bool
				c, inh, _ = s.inherited(o.t.f, o.t.b, name)
				b = inh && len(c) == 0
			}
			if slices.ContainsFunc(c, func(c playCand) bool { return s.rebound(o.steps, c.def) }) {
				c, b = nil, true
			}
			out = append(out, c...)
			bound = bound || b
		}
	}
	return out, bound
}

// resolve returns the PlayVersion constant that the expression expr at
// offset at of file f stands for, as Scala binds its names (lookup):
//   - PlayVersion.x, also through a renamed or imported object;
//   - a path to a val or def of an object of the sources (Versions.pekko);
//   - a name: a val or def, also imported, or a constant imported from
//     PlayVersion.
//
// A name or path with several definitions resolves only when all of them
// hold the same constant; a cycle resolves to none, and so does a name
// that a library's wildcard import may bind instead.
func (s *playSrc) resolve(f, at int, expr string) (string, bool) {
	if expr == "" || expr[0] == '"' {
		return "", false
	}
	segs := strings.Split(expr, ".")
	name := segs[len(segs)-1]
	all := len(s.files[f].imports)
	if len(segs) > 1 {
		qual := segs[:len(segs)-1]
		// Play's object, also imported or renamed.
		if s.playAt(f, at, qual, all) {
			_, ok := s.constants[name]
			return name, ok
		}
		c, _ := s.members(f, s.objectPaths(f, at, qual, all), name)
		return s.agree(c)
	}
	b, ok := s.lookup(f, at, name, all)
	if !ok {
		return "", false
	}
	return s.agree(b.cands)
}

// isScala3 reports whether a build definition is Scala 3: its meta-build's
// Scala version, else sbt's (sbt 2 builds on Scala 3). Without either it is
// read as Scala 3.
func isScala3(meta *rawMeta, sbtVersion string) bool {
	if v := meta.ScalaVersion; v != "" {
		return !strings.HasPrefix(v, "2.")
	}
	return !strings.HasPrefix(sbtVersion, "0.") && !strings.HasPrefix(sbtVersion, "1.")
}

// newPlaySrc reads sources, the definition of the build based in base whose
// projects are modules (indexes of raw's) and whose meta-build is meta, for
// Play's constants.
func newPlaySrc(constants map[string]string, sources []playSource, raw *rawExport, meta *rawMeta, modules []int, base string) *playSrc {
	src := &playSrc{constants: constants, playNames: map[string]bool{}, scala3: isScala3(meta, raw.SbtVersion)}
	for n := range meta.PlayVersion {
		src.playNames[n] = true
	}
	for _, s := range sources {
		src.files = append(src.files, newPlayFile(s, src.scala3))
	}
	attribute(src.files, raw, modules, base)
	src.index()
	return src
}

// playRef is where the sources name a PlayVersion constant: the file, the
// offset and the constant.
type playRef struct {
	file, at int
	constant string
}

// pathExpr matches a name or a path: Versions.pekko, PlayVersion . current.
var pathExpr = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*(?:\s*\.\s*[A-Za-z_][A-Za-z0-9_]*)*`)

// references returns where the sources name a PlayVersion constant: a
// name or path, outside comments and literals (in an interpolated string
// too), that resolve binds to one (PlayVersion.x, a name imported from it,
// a val or def that holds one).
func (s *playSrc) references() []playRef {
	if s.refs != nil {
		return s.refs
	}
	s.refs = []playRef{}
	// The names that may stand for a constant: the constants', the vals'
	// and defs', and those imports give.
	names := map[string]bool{}
	for n := range s.constants {
		names[n] = true
	}
	for n := range s.byName {
		names[n] = true
	}
	for _, f := range s.files {
		for _, c := range f.imports {
			for n := range c.names {
				names[n] = true
			}
		}
	}
	for i := range s.files {
		code := s.files[i].code
		for _, m := range pathExpr.FindAllStringIndex(code, -1) {
			if m[0] > 0 && (identByte(code[m[0]-1]) || code[m[0]-1] == '.') {
				continue
			}
			// The path, else its start: PlayVersion.current.trim.
			segs := splitPath(code[m[0]:m[1]])
			for n := len(segs); n > 0; n-- {
				if !names[segs[n-1]] {
					continue
				}
				if c, ok := s.resolve(i, m[0], strings.Join(segs[:n], ".")); ok {
					s.refs = append(s.refs, playRef{i, m[0], c})
					break
				}
			}
		}
	}
	return s.refs
}

// referenced reports whether the sources name the constant where it may be
// in the settings of the project with index mod.
func (s *playSrc) referenced(constant string, mod int) bool {
	return slices.ContainsFunc(s.references(), func(r playRef) bool {
		return r.constant == constant && s.files[r.file].gives(r.at, mod)
	})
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
// a literal of it or an expression jvmup cannot follow, where it may be
// the project's, keeps it checked. Otherwise, for one the sources name
// without a declaration jvmup can follow (a helper), a constant that
// sources name where it may be the project's (references) marks the
// modules of its family (playGoverns) at its value.
func markPlayManaged(p *model.Project, raw *rawExport, b playBuild, modules []int, sources []playSource) {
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
	src := newPlaySrc(constants, sources, raw, b.meta, modules, b.base)
	plugin := playPlugin(b.meta)
	owner := func(n string) string {
		if plugin != "" {
			return "plugin " + plugin + " (play.core.PlayVersion." + n + ")"
		}
		return "plugin play.core.PlayVersion." + n
	}
	twirlOwner := "plugin " + twirlPlugin(b.meta) + " (twirlVersion)"
	ownerOf := func(d *model.Dependency, mod int) string {
		m := &raw.Modules[mod]
		name := cmp.Or(d.Name, d.Artifact)
		twirl := m.TwirlVersion != "" && d.Version == m.TwirlVersion && m.TwirlVersion == b.meta.TwirlVersion && name == "twirl-api" &&
			(d.Group == "org.playframework.twirl" || d.Group == "com.typesafe.play")
		decls := src.declarations(name, mod)
		found := ""
		for _, dc := range decls {
			var o string
			e := dc.expr
			n, ok := src.resolve(dc.file, dc.at, e)
			if ok && src.overriddenAt(dc.file, dc.at, e) {
				// The value of an object that extends the trait it is in.
				ok = false
			}
			switch {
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
		if found != "" || len(decls) > 0 {
			return found
		}
		if !src.quoted(name, mod) {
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
			if d.Version == constants[n] && playGoverns(n, d.Group, name) && src.referenced(n, mod) {
				return owner(n)
			}
		}
		return ""
	}
	mark := func(d *model.Dependency, mod int) {
		if d.ManagedBy == "" && d.Kind == model.KindLibrary {
			d.ManagedBy = ownerOf(d, mod)
		}
	}
	for _, i := range modules {
		if i >= len(p.Modules) || i >= len(raw.Modules) {
			continue
		}
		m := &p.Modules[i]
		for j := range m.Dependencies {
			mark(&m.Dependencies[j], i)
		}
		for c := range m.CrossBuilds {
			for j := range m.CrossBuilds[c].Dependencies {
				mark(&m.CrossBuilds[c].Dependencies[j], i)
			}
		}
	}
}
