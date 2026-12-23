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

// playSources returns the build definition sbt compiles for the build in
// dir: its .sbt files, project/ (.sbt and .scala, as readBuild walks it)
// and the .sbt files in the base folders of its projects (bases). sbt
// writes the folders as it has them (canonical, or with 8.3 names expanded
// on Windows), so a file is read once whatever path names it.
func playSources(dir string, bases []string) []playSource {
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
		if data, err := os.ReadFile(path); err == nil {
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
			add(path, playSource{scala: ext == ".scala"})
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
			markPlayManaged(p, raw, b, modules, playSources(b.base, bases))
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
// another block ('b'). parent is the block it is in, -1 for none.
type playBlock struct {
	start, end, parent int
	name               string
	kind               byte
	// head is a template's head: object P extends AutoPlugin.
	head string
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
			if m := templateHead.FindStringSubmatch(s[from:i]); m != nil {
				b.name, b.kind, b.head = m[2], 't', m[0]
				if m[1] == "object" {
					b.kind = 'o'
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
		return parented(blocks)
	}
	for _, m := range indentedTemplate.FindAllStringSubmatchIndex(s, -1) {
		b := playBlock{start: m[1], end: indentedEnd(s, m[1], m[3]-m[2]), name: s[m[6]:m[7]], kind: 't', head: s[m[0]:m[1]]}
		if s[m[4]:m[5]] == "object" {
			b.kind = 'o'
		}
		blocks = append(blocks, b)
	}
	// The indented body of a def or val (Scala 3) is a block: its vals are
	// not the object's.
	for _, m := range indentedBody.FindAllStringSubmatchIndex(s, -1) {
		if end := indentedEnd(s, m[1], m[3]-m[2]); end > m[1] {
			blocks = append(blocks, playBlock{start: m[1], end: end, kind: 'b'})
		}
	}
	return parented(blocks)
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
	for i := 0; i < len(s); i++ {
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
	// refs are where the sources name a constant (references).
	refs []playRef
}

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
	for i := range s.files {
		f := &s.files[i]
		for b, k := range f.blocks {
			if path, ok := f.owner(b); ok && k.kind == 'o' {
				p := strings.Join(path, ".")
				if !slices.Contains(s.objects[p], i) {
					s.objects[p] = append(s.objects[p], i)
				}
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
// that file f sees: one of a .scala file, or of f itself.
func (s *playSrc) known(f int, path []string) bool {
	p := strings.Join(path, ".")
	return s.packages[p] || slices.ContainsFunc(s.objects[p], func(g int) bool { return g == f || s.files[g].scala })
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
// It is not ok when nothing binds the name, or when a wildcard import of a
// library (library), which may bring names jvmup does not see, may bind
// it first: one of a scope inside the binding's hides a wildcard import
// and a package member of another file. A definition or an import by name
// of a scope around it is not hidden: Scala refuses that build as
// ambiguous, as it does two wildcard imports of one scope that bring the
// name.
func (s *playSrc) lookup(f, at int, name string, n int) (playBinding, bool) {
	file := &s.files[f]
	visible := file.visible(at, n)
	result := func(b playBinding, hidden bool) (playBinding, bool) {
		if hidden {
			return playBinding{}, false
		}
		return b, true
	}
	// lib is set once a scope inside has a library's wildcard import.
	lib := false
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
		if defined {
			return b, true
		}
		if blk < 0 && !s.scala3 {
			// sbt 1.11.7 warns: "This wildcard import imports X, which is
			// shadowed by Y. This is not according to the language
			// specification".
			if pb, ok := s.packageMember(f, name); ok {
				return result(pb, lib)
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
			return b, true
		}
		here := false
		for _, k := range visible {
			if c := &file.imports[k]; c.block == blk && c.wildcard && !c.selected[name] {
				s.brought(&b, f, k, name)
				here = here || s.library(f, k)
			}
		}
		if blk < 0 && !file.scala {
			s.autoImported(&b, f, name)
		}
		if b.found() {
			return result(b, lib)
		}
		lib = lib || here
		if blk < 0 {
			break
		}
	}
	if s.scala3 {
		if pb, ok := s.packageMember(f, name); ok {
			return result(pb, lib)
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
			if path, ok := other.owner(k); ok && other.blocks[k].parent < 0 && len(path) > 1 && strings.Contains(other.blocks[k].head, "AutoPlugin") {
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
// (import a.Plugin.autoImport._).
func (s *playSrc) autoImported(b *playBinding, f int, name string) {
	for g := range s.files {
		other := &s.files[g]
		if !other.scala {
			continue
		}
		for k := range other.blocks {
			path, ok := other.owner(k)
			if !ok || !other.autoImport(k) {
				continue
			}
			if p := slices.Concat(path, []string{name}); s.known(f, p) {
				b.objects = append(b.objects, p)
			}
			for _, i := range s.byName[name] {
				if d := s.defs[i]; d.file == g && d.block == k {
					b.cands = append(b.cands, playCand{def: i})
				}
			}
		}
	}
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
	b.cands = append(b.cands, s.members(f, paths, from)...)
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
		b.cands = append(b.cands, s.members(f, paths, name)...)
	}
}

// library reports whether wildcard import clause k of file f may bring
// names jvmup does not see: its path names no object of the sources (a
// library may add members to a package of theirs; observed with sbt 1.11.7
// and 2.1.1), nor Play's PlayVersion, nor what sbt imports itself
// (sbtImports).
func (s *playSrc) library(f, k int) bool {
	q := s.clauseQual(f, k)
	if slices.Equal(q, playVersionPath) || slices.ContainsFunc(sbtImports, func(p []string) bool { return slices.Equal(p, q) }) {
		return false
	}
	paths := s.clausePaths(f, k)
	return len(paths) == 0 || slices.ContainsFunc(paths, func(p []string) bool { return s.packages[strings.Join(p, ".")] })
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
		if len(qual) > 1 {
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

// autoImport reports whether block b is the autoImport object of an
// AutoPlugin, whose members sbt imports into .sbt files.
func (f *playFile) autoImport(b int) bool {
	k := f.blocks[b]
	return k.name == "autoImport" && k.kind == 'o' && k.parent >= 0 && f.blocks[k.parent].kind == 'o' && strings.Contains(f.blocks[k.parent].head, "AutoPlugin")
}

// members returns the defs named name in the objects or packages that
// paths name, as seen from file f: a .sbt file's own are only its own.
func (s *playSrc) members(f int, paths [][]string, name string) []playCand {
	var out []playCand
	for _, i := range s.byName[name] {
		d := s.defs[i]
		if d.member && len(d.path) > 0 && (d.file == f || s.files[d.file].scala) && slices.ContainsFunc(paths, func(p []string) bool { return slices.Equal(d.path, p) }) {
			out = append(out, playCand{def: i})
		}
	}
	return out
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
		return s.agree(s.members(f, s.objectPaths(f, at, qual, all), name))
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
			switch n, ok := src.resolve(dc.file, dc.at, e); {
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
