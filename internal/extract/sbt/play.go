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
func scalaCode(src string) string { return scalaSource(src, keepCode) }

// The modes of scalaSource.
const (
	// keepCode empties literals, interpolated strings excepted.
	keepCode = iota
	// keepLiterals keeps every literal.
	keepLiterals
	// blankLiterals blanks the text of every literal, its quotes kept: the
	// result has the offsets of keepLiterals'.
	blankLiterals
)

// blank returns the literal lit with the text between its first and last
// byte replaced by spaces.
func blank(lit string) string {
	if len(lit) < 2 {
		return lit
	}
	return lit[:1] + strings.Repeat(" ", len(lit)-2) + lit[len(lit)-1:]
}

// scalaSource returns src without its comments, its literals as mode
// says.
func scalaSource(src string, mode int) string {
	var b strings.Builder
	// literal writes src[i:end], a string literal, or "" for it.
	literal := func(i, end int) {
		switch {
		case mode == blankLiterals:
			b.WriteString(blank(src[i:end]))
		case mode == keepLiterals || i > 0 && (src[i-1] == '_' || unicode.IsLetter(rune(src[i-1])) || unicode.IsDigit(rune(src[i-1]))):
			b.WriteString(src[i:end])
		default:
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
			switch mode {
			case keepLiterals:
				b.WriteString(src[i:min(j+1, len(src))])
			case blankLiterals:
				b.WriteString(blank(src[i:min(j+1, len(src))]))
			default:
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
	// its literals blanked, at the same offsets.
	lits, mask string
	// pkg is the package of a .scala file.
	pkg []string
	// blocks are the bodies in braces (and Scala 3's indented template
	// bodies), in the order of their starts.
	blocks  []playBlock
	imports []playImportClause
	// stmts are the top-level statements of a .sbt file sbt loads for a
	// folder.
	stmts []playStmt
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

func newPlayFile(src playSource) playFile {
	f := playFile{playSource: src, lits: scalaSource(src.text, keepLiterals), mask: scalaSource(src.text, blankLiterals)}
	if src.scala {
		for _, m := range packageClause.FindAllStringSubmatch(f.mask, -1) {
			f.pkg = append(f.pkg, splitPath(m[1])...)
		}
	}
	f.blocks = playBlocks(f.mask)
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

// playBlocks returns the bodies of s, a source without the text of its
// literals, with their parents.
func playBlocks(s string) []playBlock {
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
	for _, m := range indentedTemplate.FindAllStringSubmatchIndex(s, -1) {
		indent, end := m[3]-m[2], m[1]
		// The body: the lines after, while indented deeper.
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
		b := playBlock{start: m[1], end: end, name: s[m[6]:m[7]], kind: 't', head: s[m[0]:m[1]]}
		if s[m[4]:m[5]] == "object" {
			b.kind = 'o'
		}
		blocks = append(blocks, b)
	}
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

// visible returns the import clauses in effect at offset o: those of the
// blocks around it, before it. sbt hoists the top-level imports of a .sbt
// file, so they hold in all of it.
func (f *playFile) visible(o int) []playImportClause {
	var out []playImportClause
	at := f.blockAt(o)
	for _, c := range f.imports {
		if f.within(at, c.block) && (c.at < o || c.block < 0 && !f.scala) {
			out = append(out, c)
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

// sbtStatements returns the top-level statements of s, a .sbt file without
// the text of its literals: a line at depth 0 starts one unless it or the
// line before continues an expression.
func sbtStatements(s string) [][2]int {
	var out [][2]int
	depth, start := 0, skipBlank(s, 0, true)
	// last and prev are the last two bytes that are not blank.
	var last, prev byte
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
			if j == len(s) || strings.IndexByte(".%+-*/|&=<>:,", s[j]) >= 0 || !wildcard && last != 0 && strings.IndexByte("=,(.%+-*/|&<>:[{", last) >= 0 {
				continue
			}
			if strings.TrimSpace(s[start:i]) != "" {
				out = append(out, [2]int{start, i})
			}
			start, i = j, j-1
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

// attribute splits each .sbt file that sbt loads for a folder into its
// statements and sets the projects (modules, indexes of raw's) each gives
// settings to, as sbt does: a project definition (lazy val core = project)
// its own project's, any other statement the projects based in the
// folder (on sbt 2, any project for the root folder's). A statement that names the build or another project's scope, a
// val or def (which other statements of the file may use) and anything
// jvmup cannot place give settings to any project.
func attribute(files []playFile, raw *rawExport, modules []int) {
	byName := map[string]int{}
	for _, i := range modules {
		byName[raw.Modules[i].Name] = i
	}
	projects := map[string]bool{}
	for n := range byName {
		projects[n] = true
	}
	for k := range files {
		f := &files[k]
		if f.folder == "" {
			continue
		}
		for _, se := range sbtStatements(f.mask) {
			f.stmts = append(f.stmts, playStmt{start: se[0], end: se[1]})
			if m := projectDef.FindStringSubmatch(f.mask[se[0]:se[1]]); m != nil {
				projects[strings.Trim(m[1], "`")] = true
			}
		}
	}
	// sbt 2 gives the bare settings of the root folder's .sbt files to every
	// subproject; sbt 1 gives them to the root project only.
	sbt2 := strings.HasPrefix(raw.SbtVersion, "2.")
	for k := range files {
		f := &files[k]
		var based []int
		rootFolder := false
		for _, i := range modules {
			if sameFolder(raw.Modules[i].Base, f.folder) {
				based = append(based, i)
				rootFolder = rootFolder || raw.Modules[i].Root
			}
		}
		for j := range f.stmts {
			s := &f.stmts[j]
			text := f.mask[s.start:s.end]
			if buildScope.MatchString(text) || slices.ContainsFunc(scopeAxis.FindAllStringSubmatch(text, -1), func(m []string) bool {
				// A quoted name is a project's, or one jvmup cannot tell.
				return projects[m[1]] || m[2] != "" || projects[strings.Trim(m[3], "`")] || strings.HasPrefix(m[3], "`")
			}) {
				continue
			}
			if m := projectDef.FindStringSubmatchIndex(text); m != nil {
				id := strings.Trim(text[m[2]:m[3]], "`")
				if m[4] < 0 {
					// Project("id", ...): the id is a literal.
					lit := projectID.FindStringSubmatch(f.lits[s.start+m[1]:])
					if lit == nil {
						continue
					}
					id = lit[1]
				}
				if i, ok := byName[id]; ok {
					s.projects = []int{i}
				}
				continue
			}
			if !definitionStmt.MatchString(text) && len(based) > 0 && !(sbt2 && rootFolder) {
				s.projects = based
			}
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
	// defs are the vals and defs of the sources, indexed once; byName
	// their indexes by name.
	defs   []playDef
	byName map[string][]int
	// memo holds the constant each def resolves to ("" for none); one
	// being resolved is in it as "\x00".
	memo map[int]string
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
	for i := range s.files {
		f := &s.files[i]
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

// isPlay reports whether the path qual names Play's play.core.PlayVersion:
// in full, or as PlayVersion where no object of the sources outside
// play.core has that name.
func (s *playSrc) isPlay(qual []string) bool {
	if len(qual) > 0 && qual[0] == "_root_" {
		qual = qual[1:]
	}
	if slices.Equal(qual, []string{"play", "core", "PlayVersion"}) {
		return true
	}
	if !slices.Equal(qual, []string{"PlayVersion"}) {
		return false
	}
	for _, f := range s.files {
		for b, k := range f.blocks {
			if path, ok := f.owner(b); ok && k.kind == 'o' && k.name == "PlayVersion" && !slices.Equal(path, []string{"play", "core", "PlayVersion"}) {
				return false
			}
		}
	}
	return true
}

// qualified returns the defs that the path qual and name, at offset at of
// file f, names: first those of an object that a visible wildcard import,
// an enclosing object or the top level brings by that path, else any
// object whose path ends with qual.
func (s *playSrc) qualified(f, at int, qual []string, name string) []playCand {
	file := &s.files[f]
	var prefixes [][]string
	for _, c := range file.visible(at) {
		if c.wildcard && !c.selected[qual[0]] {
			prefixes = append(prefixes, c.qual)
		}
	}
	for b := file.blockAt(at); b >= 0; b = file.blocks[b].parent {
		if path, ok := file.owner(b); ok && file.blocks[b].kind == 'o' {
			prefixes = append(prefixes, path)
		}
	}
	prefixes = append(prefixes, file.pkg, nil)
	cands := s.members(f, qual, name)
	var exact []playCand
	for _, c := range cands {
		path := s.defs[c.def].path
		if slices.ContainsFunc(prefixes, func(p []string) bool { return slices.Equal(path, slices.Concat(p, qual)) }) {
			exact = append(exact, c)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return cands
}

// autoImport reports whether block b is the autoImport object of an
// AutoPlugin, whose members sbt imports into .sbt files.
func (f *playFile) autoImport(b int) bool {
	k := f.blocks[b]
	return k.name == "autoImport" && k.kind == 'o' && k.parent >= 0 && f.blocks[k.parent].kind == 'o' && strings.Contains(f.blocks[k.parent].head, "AutoPlugin")
}

// members returns the defs named name in the object that the path qual
// names, as seen from file f: a .sbt file's own are only its own.
func (s *playSrc) members(f int, qual []string, name string) []playCand {
	var out []playCand
	for _, i := range s.byName[name] {
		d := s.defs[i]
		if d.member && d.block >= 0 && (d.file == f || s.files[d.file].scala) && len(d.path) >= len(qual) && slices.Equal(d.path[len(d.path)-len(qual):], qual) {
			out = append(out, playCand{def: i})
		}
	}
	return out
}

// resolve returns the PlayVersion constant that the expression expr at
// offset at of file f stands for, as Scala binds its names:
//   - PlayVersion.x, also through a renamed or imported object;
//   - a path to a val or def of an object of the sources (Versions.pekko);
//   - a name defined in a block around it, which hides imports;
//   - a name imported by name, then one a wildcard import brings (of
//     PlayVersion's members or of an object of the sources);
//   - in a .sbt file, a member of a plugin's autoImport object, or a
//     top-level definition of a .scala file (Scala 3).
//
// A name or path with several definitions resolves only when all of them
// hold the same constant; a cycle resolves to none.
func (s *playSrc) resolve(f, at int, expr string) (string, bool) {
	if expr == "" || expr[0] == '"' {
		return "", false
	}
	file := &s.files[f]
	segs := strings.Split(expr, ".")
	name := segs[len(segs)-1]
	if len(segs) > 1 {
		qual := segs[:len(segs)-1]
		// An imported or renamed object: PV.x after import
		// play.core.{PlayVersion => PV}.
		for _, c := range file.visible(at) {
			if from, ok := c.names[qual[0]]; ok {
				qual = slices.Concat(c.qual, []string{from}, qual[1:])
				break
			}
		}
		if s.isPlay(qual) {
			_, ok := s.constants[name]
			return name, ok
		}
		return s.agree(s.qualified(f, at, qual, name))
	}
	for b := file.blockAt(at); ; b = file.blocks[b].parent {
		var cands []playCand
		for _, i := range s.byName[name] {
			if d := s.defs[i]; d.file == f && d.block == b {
				cands = append(cands, playCand{def: i})
			}
		}
		if len(cands) > 0 {
			return s.agree(cands)
		}
		if b < 0 {
			break
		}
	}
	visible := file.visible(at)
	named := false
	var cands []playCand
	for _, c := range visible {
		if from, ok := c.names[name]; ok {
			named = true
			if s.isPlay(c.qual) {
				cands = append(cands, playCand{constant: from, def: -1})
			} else {
				cands = append(cands, s.members(f, c.qual, from)...)
			}
		}
	}
	if named {
		// An import of the name from elsewhere hides the wildcards.
		return s.agree(cands)
	}
	for _, c := range visible {
		if !c.wildcard || c.selected[name] {
			continue
		}
		if s.isPlay(c.qual) {
			if _, ok := s.constants[name]; ok {
				cands = append(cands, playCand{constant: name, def: -1})
			}
		} else {
			cands = append(cands, s.members(f, c.qual, name)...)
		}
	}
	if len(cands) > 0 {
		return s.agree(cands)
	}
	for _, i := range s.byName[name] {
		d := s.defs[i]
		other := &s.files[d.file]
		if !other.scala || d.file == f || !d.member {
			continue
		}
		if d.block < 0 || !file.scala && other.autoImport(d.block) {
			cands = append(cands, playCand{def: i})
		}
	}
	return s.agree(cands)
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
	src := &playSrc{constants: constants}
	referenced := map[string]bool{}
	for _, s := range sources {
		src.files = append(src.files, newPlayFile(s))
		for n := range playReferences(s.text, names) {
			referenced[n] = true
		}
	}
	attribute(src.files, raw, modules)
	src.index()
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
			if referenced[n] && d.Version == constants[n] && playGoverns(n, d.Group, name) {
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
