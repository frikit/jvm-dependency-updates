// Package buck2 reads the Maven artifacts a Buck2 build downloads through
// mvn: URLs in remote_file, remote_jar and http_file rules (BUCK and TARGETS
// files), with the repository settings from .buckconfig. It parses the
// files; it never runs buck2.
package buck2

import (
	"context"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

type Extractor struct{}

func (Extractor) Name() string { return "buck2" }

func (Extractor) Detect(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, ".buckconfig"))
	return err == nil && fi.Mode().IsRegular()
}

// defaultBuildFiles are the names Buck2 reads when [buildfile] name is not
// set.
var defaultBuildFiles = []string{"BUCK.v2", "BUCK", "TARGETS.v2", "TARGETS"}

var rules = []string{"remote_file", "remote_jar", "http_file"}

// defaultRepo is the prelude's default for [http] maven_repo.
const defaultRepo = "https://repo1.maven.org/maven2"

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cfgFile := filepath.Join(root, ".buckconfig")
	data, err := readfile.Read(cfgFile)
	if err != nil {
		return nil, err
	}
	settings, err := buildfiles.ReadINI(cfgFile, data)
	if err != nil {
		return nil, err
	}
	repo := last(buildfiles.Values(settings, "http", "maven_repo"), defaultRepo)
	override := last(buildfiles.Values(settings, "http", "maven_repo_override"), "")
	names := defaultBuildFiles
	if v := last(buildfiles.Values(settings, "buildfile", "name"), ""); v != "" {
		names = strings.Split(strings.ReplaceAll(v, " ", ""), ",")
	}
	files, err := buildfiles.Find(root, func(n string) bool { return slices.Contains(names, n) }, "buck-out")
	if err != nil {
		return nil, err
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "buck2", Root: root}
	index := map[string]int{}
	for _, file := range files {
		data, err := readfile.Read(file)
		if err != nil {
			return nil, err
		}
		f, err := starlark.Parse(file, data)
		if err != nil {
			return nil, err
		}
		rel := buildfiles.Rel(root, file)
		p.Warnings = append(p.Warnings, buildfiles.SkippedWarnings(rel, f, rules...)...)
		for _, c := range f.Calls {
			if !slices.Contains(rules, c.Func) {
				continue
			}
			for _, u := range urls(c) {
				text, unknown := buildfiles.Text(u)
				if !strings.HasPrefix(text, "mvn:") {
					if unknown != "" {
						p.Warnings = append(p.Warnings, fmt.Sprintf("%s:%d: %s url could not be evaluated: %s", rel, u.Line, c.Func, buildfiles.Redact(unknown)))
					}
					continue
				}
				d, server := parse(text, &model.Source{File: file, Line: u.Line})
				if unknown != "" && d.UncheckedReason == "" {
					d.UncheckedReason = unknown
				}
				switch {
				case override != "":
					server = override
				case server == "":
					server = repo
				}
				key := rel + "\x00" + server
				i, ok := index[key]
				if !ok {
					i = len(p.Modules)
					index[key] = i
					m := model.Module{Name: rel}
					r, err := buildfiles.Repository(server)
					if err != nil {
						// Left out: the module's dependencies are not looked up.
						p.Warnings = append(p.Warnings, fmt.Sprintf("%s:%d: %v", rel, u.Line, err))
						r.ID = redact.URL(server)
					} else {
						r.URL = extract.WithUserinfo(r.URL, server)
						m.Repositories = []model.Repository{r}
					}
					if server != repo {
						m.Name += " (" + r.ID + ")"
					}
					p.Modules = append(p.Modules, m)
				}
				p.Modules[i].Dependencies = append(p.Modules[i].Dependencies, d)
			}
		}
	}
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("no remote_file, remote_jar or http_file with a mvn: URL found in the %s files under %s", strings.Join(names, ", "), root)
	}
	return p, nil
}

func last(values []string, fallback string) string {
	if len(values) == 0 || values[len(values)-1] == "" {
		return fallback
	}
	return values[len(values)-1]
}

// urls returns the url argument and the items of urls.
func urls(c *starlark.Call) []starlark.Value {
	var out []starlark.Value
	if v, ok := c.Arg("url", -1); ok {
		out = append(out, v)
	}
	if v, ok := c.Arg("urls", -1); ok {
		if v.Kind == starlark.List || v.Kind == starlark.Tuple {
			out = append(out, v.Items...)
		} else {
			out = append(out, v)
		}
	}
	return out
}

// parse reads mvn:[server:]group:artifact:type[:classifier]:version. The
// server is a URL such as https://host:8443/path. The Buck2 prelude splits
// on colons and so accepts no port; a port is read here anyway.
func parse(raw string, src *model.Source) (model.Dependency, string) {
	d := model.Dependency{Source: src}
	rest := strings.TrimPrefix(raw, "mvn:")
	server := ""
	if scheme, after, ok := strings.Cut(rest, "://"); ok && !strings.Contains(scheme, ":") {
		userinfo := ""
		if at := strings.IndexByte(after, '@'); at >= 0 && (!strings.Contains(after, "/") || at < strings.IndexByte(after, '/')) {
			userinfo, after = after[:at+1], after[at+1:]
		}
		host, coords, _ := strings.Cut(after, ":")
		server = scheme + "://" + userinfo + host
		if port, tail, ok := cutPort(coords); ok {
			path, more, _ := strings.Cut(tail, ":")
			server += ":" + port + path
			coords = more
		}
		rest = coords
	}
	p := strings.Split(rest, ":")
	switch len(p) {
	case 4:
		d.Group, d.Artifact, d.Version = p[0], p[1], p[3]
	case 5:
		d.Group, d.Artifact, d.Version = p[0], p[1], p[4]
	default:
		d.Artifact = buildfiles.Redact(raw)
		d.UncheckedReason = "cannot parse mvn: URL"
		return d, server
	}
	d.Kind = buildfiles.Kind(d.Group, d.Artifact)
	return d, server
}

// cutPort splits "8443/path:..." into the port and what follows it.
func cutPort(s string) (string, string, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i == len(s) || s[i] != '/' && s[i] != ':' {
		return "", "", false
	}
	return s[:i], s[i:], true
}
