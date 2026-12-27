// Package scalacli reads scala-cli `//> using` directives from the sources
// of a directory. scala-cli itself is never run.
package scalacli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

type Extractor struct{}

func (Extractor) Name() string { return "scala-cli" }

func source(name string) bool {
	return strings.HasSuffix(name, ".scala") || strings.HasSuffix(name, ".sc") || strings.HasSuffix(name, ".java")
}

func (Extractor) Detect(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "project.scala")); err == nil {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Type().IsRegular() && source(e.Name()) {
			if data, err := readfile.Head(filepath.Join(dir, e.Name())); err == nil && len(directives(data)) > 0 {
				return true
			}
		}
	}
	return false
}

// skipDir reports build output and tool directories scala-cli ignores.
func skipDir(name string) bool {
	switch name {
	case ".scala-build", ".bsp", "target", "out", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".")
}

// directive is one `//> using key values...` line.
type directive struct {
	file   string
	line   int
	key    string
	values []string
	test   bool // declared in a test source
}

// directives reads the directives of a source file: lines of their own
// before the first code. scala-cli ignores one after code, with a warning,
// and one in a block comment or a string, or behind a comment on its line
// (observed with 1.20.0) (#287).
func directives(data []byte) []directive {
	var out []directive
	for i, line := range headLines(string(data)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "//>")
		if !ok {
			continue
		}
		rest, ok = strings.CutPrefix(strings.TrimSpace(rest), "using")
		if !ok || rest != "" && rest[0] != ' ' && rest[0] != '\t' {
			continue
		}
		words := split(rest)
		if len(words) == 0 {
			continue
		}
		out = append(out, directive{line: i + 1, key: words[0], values: words[1:]})
	}
	return out
}

// headLines are the lines of a source file up to its first code, without
// what a block comment takes of them, by index; a line a block comment ends
// in, or that a script's #! header holds, is empty.
func headLines(text string) []string {
	var out []string
	lines := strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n")
	if strings.HasPrefix(lines[0], "#!") {
		end := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "!#") })
		for range max(end, 0) + 1 {
			out = append(out, "")
		}
	}
	depth := 0 // of block comments, which nest
	for _, line := range lines[len(out):] {
		rest := strings.TrimSpace(line)
		if depth == 0 && strings.HasPrefix(rest, "//") {
			out = append(out, line)
			continue
		}
		for rest != "" {
			if depth == 0 {
				if rest = strings.TrimSpace(rest); rest == "" || strings.HasPrefix(rest, "//") {
					break
				}
				if !strings.HasPrefix(rest, "/*") {
					return out
				}
			}
			switch {
			case strings.HasPrefix(rest, "/*"):
				depth, rest = depth+1, rest[2:]
			case strings.HasPrefix(rest, "*/"):
				depth, rest = depth-1, rest[2:]
			default:
				rest = rest[1:]
			}
		}
		out = append(out, "")
	}
	return out
}

// split breaks directive values on whitespace; double-quoted values may
// contain spaces and backslash escapes.
func split(s string) []string {
	var out []string
	var b strings.Builder
	inWord, quoted := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quoted && c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == '"':
			quoted = !quoted
			inWord = true
		case !quoted && (c == ' ' || c == '\t'):
			if inWord {
				out = append(out, b.String())
				b.Reset()
				inWord = false
			}
		default:
			b.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, b.String())
	}
	for i, w := range out {
		// "a, b" is the deprecated comma-separated form.
		out[i] = strings.TrimSuffix(w, ",")
	}
	return out
}

// testSource follows scala-cli: *.test.scala files and anything below a
// directory named test belong to the test scope.
func testSource(rel string) bool {
	base := filepath.Base(rel)
	for _, suffix := range []string{".test.scala", ".test.sc", ".test.java"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/") {
		if part == "test" {
			return true
		}
	}
	return false
}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var all []directive
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !source(d.Name()) {
			return nil
		}
		data, err := readfile.Head(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		ds := directives(data)
		if len(ds) > 0 {
			files++
		}
		for _, d := range ds {
			d.file, d.test = path, testSource(rel)
			all = append(all, d)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if files == 0 {
		return nil, fmt.Errorf("no scala-cli using directives found in %s", root)
	}
	// project.scala first, so its settings win, then path order.
	sort.SliceStable(all, func(i, j int) bool {
		pi, pj := filepath.Base(all[i].file) == "project.scala", filepath.Base(all[j].file) == "project.scala"
		if pi != pj {
			return pi
		}
		return all[i].file < all[j].file
	})
	b := newBuild()
	for _, d := range all {
		b.settings(d)
	}
	for _, d := range all {
		if err := b.directive(d); err != nil {
			return nil, err
		}
	}
	m := model.Module{
		Name:               filepath.Base(root),
		ScalaVersion:       b.scala,
		ScalaBinaryVersion: b.binary(),
		Dependencies:       b.deps,
		Repositories:       b.repositories(),
	}
	if m.Dependencies == nil {
		m.Dependencies = []model.Dependency{}
	}
	bin := opts.Command
	if bin == "" {
		bin = "scala-cli"
	}
	// The version of the scala-cli that runs: how its coursier sends
	// credentials and retries requests depends on it.
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), ToolVersion: launcherVersion(bin, root), Root: root, Modules: []model.Module{m}, Warnings: b.warnings}
	if !opts.SkipBuildConfig {
		extract.AddCredentials(p, b.credentials...)
	}
	extract.AddScalafmt(p, root, m.Name, m.Repositories)
	return p, nil
}

// launcherVersion is the version of the scala-cli that bin (run in root)
// starts, "" when its files do not tell. Tests replace it.
var launcherVersion = staticVersion

// scalaCliVersionLine is the line of scala-cli's launcher script
// (scala-cli.sh) that names the version it downloads and runs.
var scalaCliVersionLine = regexp.MustCompile(`(?m)^SCALA_CLI_VERSION="?([0-9][^"\s]*)"?\s*$`)

// scalaCliBatchVersionLine is the line of the Windows launcher
// (scala-cli.bat: set "SCALA_CLI_VERSION=1.20.0") that names its version;
// cmd takes the name case-insensitively.
var scalaCliBatchVersionLine = regexp.MustCompile(`(?mi)^[ \t]*@?set[ \t]+"?SCALA_CLI_VERSION=([0-9][^"\s]*)"?[ \t]*\r?$`)

// homebrewCellar is the path of a scala-cli Homebrew installed: its
// version, then an optional revision.
var homebrewCellar = regexp.MustCompile(`/Cellar/scala-cli/([0-9][^/_]*)(?:_[0-9]+)?/`)

// staticVersion reads the version of the scala-cli that bin starts from
// its files, without running it, as for every file-based build: the
// launcher script's SCALA_CLI_VERSION (scala-cli.sh, or scala-cli.bat on
// Windows), or the Homebrew Cellar folder the
// command resolves to. "" otherwise (a native binary elsewhere), which the
// lookups take as the latest scala-cli.
func staticVersion(bin, root string) string {
	path := bin
	switch {
	case filepath.IsAbs(path):
	case strings.ContainsAny(path, `/\`):
		path = filepath.Join(root, path)
	default:
		var err error
		if path, err = exec.LookPath(bin); err != nil {
			return ""
		}
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if m := homebrewCellar.FindStringSubmatch(filepath.ToSlash(path)); m != nil {
		return m[1]
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 16<<10)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	re := scalaCliVersionLine
	switch ext := strings.ToLower(filepath.Ext(path)); {
	case bytes.HasPrefix(head, []byte("#!")):
	case ext == ".bat" || ext == ".cmd":
		// The Windows launcher, read as cmd runs it, not run.
		re = scalaCliBatchVersionLine
	default:
		return ""
	}
	if m := re.FindSubmatch(head); m != nil {
		return string(m[1])
	}
	return ""
}
