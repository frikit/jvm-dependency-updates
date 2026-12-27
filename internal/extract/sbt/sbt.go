// Package sbt exports an sbt build (1.x and 2.x) without installing anything
// in it: a temporary AutoPlugin is compiled into the meta-build through sbt's
// --addPluginSbtFile, and a source generator in the same injected file bakes
// the meta-build's own dependencies (the sbt plugins) into that AutoPlugin, so
// one sbt run exports both the build and its plugins.
package sbt

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

//go:embed assets/JvmupExportPlugin.scala
var pluginSource []byte

//go:embed assets/inject.sbt
var injectTemplate string

// Extractor implements extract.Extractor for sbt.
type Extractor struct{}

func (Extractor) Name() string { return "sbt" }

func (Extractor) Detect(dir string) bool {
	if exists(filepath.Join(dir, "build.sbt")) {
		return true
	}
	return readSbtVersion(dir) != ""
}

// raw* mirror the JSON written by the injected plugin.
type rawDep struct {
	Group        string            `json:"group"`
	Name         string            `json:"name"`
	Artifact     string            `json:"artifact"`
	Version      string            `json:"version"`
	CrossVersion string            `json:"crossVersion"`
	Scope        string            `json:"scope"`
	Attributes   map[string]string `json:"attributes"`
}

type rawRepo struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Layout string `json:"layout"`
}

// rawUnsearched is a resolver jvmup does not search. Ivy marks one that
// only Ivy asks: sbt's coursier ignores it.
type rawUnsearched struct {
	Name string `json:"name"`
	Ivy  bool   `json:"ivy"`
}

type rawModule struct {
	Name               string   `json:"name"`
	ScalaVersion       string   `json:"scalaVersion"`
	ScalaBinaryVersion string   `json:"scalaBinaryVersion"`
	Dependencies       []rawDep `json:"dependencies"`
	// Overrides are the dependencyOverrides.
	Overrides    []rawDep  `json:"overrides"`
	Repositories []rawRepo `json:"repositories"`
	// Unsearched are the resolvers Repositories leaves out.
	Unsearched  []rawUnsearched `json:"unsearched"`
	CrossBuilds []rawCross      `json:"crossBuilds"`
	// UseCoursier is the project's useCoursier; nil where sbt has none
	// (sbt 2).
	UseCoursier *bool `json:"useCoursier"`
	// Root marks the build's root project.
	Root bool `json:"root"`
	// Build is the URI of the project's build.
	Build string `json:"build"`
	// Base is the project's base directory, whose .sbt files sbt loads.
	Base string `json:"base"`
	// PlayPlugins are the project's AutoPlugins of Play and Twirl
	// ("play.sbt.PlayScala", "play.twirl.sbt.SbtTwirl").
	PlayPlugins []string `json:"playPlugins"`
	// TwirlVersion is sbt-twirl's twirlVersion, the version of the
	// twirl-api it adds; empty without sbt-twirl.
	TwirlVersion string `json:"twirlVersion"`
}

// rawCross is a module evaluated at another crossScalaVersions entry.
type rawCross struct {
	ScalaVersion       string   `json:"scalaVersion"`
	ScalaBinaryVersion string   `json:"scalaBinaryVersion"`
	Dependencies       []rawDep `json:"dependencies"`
	Overrides          []rawDep `json:"overrides"`
}

type rawMeta struct {
	// UseCoursier is the meta-build's own useCoursier, which the build's
	// does not set; nil where sbt has none.
	UseCoursier        *bool    `json:"useCoursier"`
	ScalaVersion       string   `json:"scalaVersion"`
	ScalaBinaryVersion string   `json:"scalaBinaryVersion"`
	SbtBinaryVersion   string   `json:"sbtBinaryVersion"`
	Dependencies       []rawDep `json:"dependencies"`
	// Overrides are the dependencyOverrides.
	Overrides    []rawDep  `json:"overrides"`
	Repositories []rawRepo `json:"repositories"`
	// Unsearched are the resolvers Repositories leaves out.
	Unsearched []rawUnsearched `json:"unsearched"`
	// PlayVersion holds the constants of play.core.PlayVersion on the
	// meta-build's classpath, by name; none without Play.
	PlayVersion map[string]string `json:"playVersion"`
	// PlayComponents are the modules of play.sbt.PlayImport's components
	// (guice, ws, ...), "group:name".
	PlayComponents []string `json:"playComponents"`
	// TwirlVersion is the twirl-api version sbt-twirl on the meta-build's
	// classpath sets by default (its twirl.version.properties).
	TwirlVersion string `json:"twirlVersion"`
}

// rawBuild is a build other than the root one, which a ProjectRef brings.
type rawBuild struct {
	URI string `json:"uri"`
	// Base is the build's folder, as sbt has it (a staging folder for a
	// build from git).
	Base string  `json:"base"`
	Meta rawMeta `json:"meta"`
}

type rawExport struct {
	SbtVersion string      `json:"sbtVersion"`
	Warnings   []string    `json:"warnings"`
	Modules    []rawModule `json:"modules"`
	Meta       rawMeta     `json:"meta"`
	// MetaMissing is set when the root build's meta-build could not be
	// read: Meta is then empty.
	MetaMissing bool `json:"metaMissing"`
	// Builds are the other builds of the run.
	Builds []rawBuild `json:"builds"`
}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// sbt would wait for a pipe without end.
	if err := readfile.CheckIn(dir, "build.sbt", filepath.Join("project", "build.properties")); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "jvmup-sbt-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(src, "JvmupExportPlugin.scala"), pluginSource, 0o644); err != nil {
		return nil, err
	}
	metaTarget, removeMetaTarget, err := metaTargetDir(dir, tmp, readSbtVersion(dir))
	if err != nil {
		return nil, err
	}
	defer removeMetaTarget()
	inject := strings.NewReplacer(
		"@SRC@", scalaPath(src),
		"@TARGET@", scalaPath(metaTarget),
	).Replace(injectTemplate)
	injectFile := filepath.Join(tmp, "jvmup-inject.sbt")
	if err := os.WriteFile(injectFile, []byte(inject), 0o644); err != nil {
		return nil, err
	}
	out := filepath.Join(tmp, "model.json")
	// Created here, so the credentials the plugin writes are only ever in a
	// file that only the user can read. The plugin writes none without it.
	// They are asked for with jvmup export too, which keeps none: they are
	// masked in sbt's output.
	creds := filepath.Join(tmp, credentialsFile)
	if os.WriteFile(creds, nil, 0o600) != nil {
		creds = ""
	}
	projectCreds := filepath.Join(tmp, projectCredentialsFile)
	if creds == "" || os.WriteFile(projectCreds, nil, 0o600) != nil {
		projectCreds = ""
	}
	// The same for the proxy properties of sbt's JVM, which may hold a
	// proxy password.
	proxy := filepath.Join(tmp, extract.ProxyFile)
	if os.WriteFile(proxy, nil, 0o600) != nil {
		proxy = ""
	}

	bin := opts.Command
	if bin == "" {
		bin = "sbt"
	}
	if err := extract.OnPath(ctx, dir, bin); err != nil {
		return nil, fmt.Errorf("sbt export failed: %w", err)
	}
	// Server autostart is off so we never collide with an IDE's sbt.
	// forcestart lets the export load a build that another sbt has open,
	// such as the one that runs jvmup's plugin: without it sbt ends on
	// Windows, where the second one gets no boot socket.
	props := []string{"-Dsbt.server.autostart=false", "-Dsbt.server.forcestart=true", "-Dsbt.supershell=false", "-Dsbt.color=false"}
	commands := []string{
		"--addPluginSbtFile=" + pluginFileArg(injectFile),
		// jvmupExport takes the rest of the command as the path, spaces included.
		"jvmupExport " + out,
	}
	args, env := invocation(props, commands, runtime.GOOS, os.Getenv("JAVA_TOOL_OPTIONS"))
	var logBuf tailBuffer
	cmd := extract.Command(ctx, dir, bin, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdin = nil
	// sbt's output is held until the credentials sbt resolved are known,
	// then redacted, for the log and the tail an error quotes: the build may
	// print one that jvmup does not read itself (sys.env in build.sbt).
	held, err := extract.HoldLog(tmp)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	// What the build definition reads before the plugin can run: the
	// credentials files sbt loads are masked from the start.
	reads := readBuild(dir)
	registerCredentialsFiles(dir, reads.credentials)
	cmd.Stdout, cmd.Stderr = held, held
	err = run(ctx, cmd)
	if err != nil && ctx.Err() != nil {
		// Stopped: the context says why, not the signal that ended sbt.
		err = ctx.Err()
	}
	registerSecrets(creds, projectCreds, proxy)
	// sbt failed, or was stopped, before the plugin wrote the credentials it
	// resolved: as when the build fails to load (a setting that throws). The
	// build may have printed a secret it read from the environment or a
	// system property.
	unreported := err != nil && !written(creds)
	if unreported {
		extract.MaskReadValues(reads.env, reads.props, reads.sysProps)
	}
	var sinks io.Writer = &logBuf
	if opts.Log != nil {
		sinks = io.MultiWriter(opts.Log, &logBuf)
	}
	if err := held.Replay(sinks, err != nil); err != nil {
		return nil, fmt.Errorf("pass on sbt's output: %w", err)
	}
	if unreported {
		io.WriteString(sinks, extract.UnreportedNote("sbt", ctx.Err() != nil))
	}
	if err != nil {
		return nil, fmt.Errorf("sbt export failed: %w\n%s%s", err, logBuf.Tail(40), hint(logBuf.String()))
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("sbt export wrote no model: %v\n%s%s", err, logBuf.Tail(40), hint(logBuf.String()))
	}
	var raw rawExport
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("sbt export: bad JSON: %w", err)
	}
	p := toModel(dir, &raw)
	markPlay(p, dir, &raw)
	// Not asked for, or the file could not be created: none.
	if creds != "" && !opts.SkipBuildConfig {
		if c, ok := readCredentials(creds); !ok {
			p.Warnings = append(p.Warnings, "sbt's repository credentials could not be read; jvmup uses the credential files it reads itself")
		} else if len(c) > 0 {
			p.Build = &model.BuildConfig{Credentials: c}
		}
	}
	if props, ok := extract.ReadProxyProperties(proxy); proxy != "" && ok {
		p.Warnings = append(p.Warnings, extract.OldJavaWarning("sbt", extract.JavaVersion(props["java.home"]))...)
		if !opts.SkipBuildConfig {
			if p.Build == nil {
				p.Build = &model.BuildConfig{}
			}
			p.Build.ProxyProperties = props
		}
	}
	var own map[string][]sbtCredential
	if projectCreds != "" && !opts.SkipBuildConfig {
		own = readProjectCredentials(projectCreds)
	}
	addScalafmt(p, dir, &raw, own)
	return p, nil
}

// addScalafmt adds the scalafmt of dir's .scalafmt.conf to p, in modules
// of its own. sbt-scalafmt downloads it with coursier whatever useCoursier
// says (lmcoursier.CoursierDependencyResolution in sbt-scalafmt 2.6), from
// the resolvers and credentials of the project it formats, not the
// meta-build's: a resolver only in build.sbt was asked for scalafmt-core,
// one only in project/plugins.sbt was not, and one only in a subproject
// was asked when sbt formatted that subproject (observed with sbt 1.12.15
// and sbt-scalafmt 2.6.2). So there is one lookup per set of repositories
// among the projects: the root project's first, in scalafmtModule, and
// each other set in a module named after its first project. An export
// without projects uses the meta-build's repositories.
//
// sbt-scalafmt before 2.6 hands scalafmt-dynamic only the Maven resolvers
// of fullResolvers (FormatSession in sbt-scalafmt 2.5.6), and
// scalafmt-dynamic's coursier asks them after its own default repositories:
// Maven Central, or those COURSIER_REPOSITORIES lists, which jvmup does not
// read (observed with sbt 1.11.7 and sbt-scalafmt 2.5.6).
func addScalafmt(p *model.Project, dir string, raw *rawExport, own map[string][]sbtCredential) {
	d, warning := extract.Scalafmt(dir)
	if warning != "" {
		p.Warnings = append(p.Warnings, warning)
	}
	if d == nil {
		return
	}
	if raw.MetaMissing {
		// Which sbt-scalafmt, so which artifact and repositories, is not
		// known.
		d.UncheckedReason = "the meta-build of the root build could not be read, so the sbt-scalafmt that fetches scalafmt, and the artifact and repositories it uses, are not known"
		p.Modules = append(p.Modules, model.Module{Name: scalafmtModule, Dependencies: []model.Dependency{*d}})
		return
	}
	d.Group, d.Artifact = scalafmtArtifact(raw, d.Version)
	plugin := scalafmtPlugin(raw)
	dynamic := plugin != "" && version.Compare(plugin, "2.6.0") < 0
	incomplete := ""
	_, coursierRepos := os.LookupEnv("COURSIER_REPOSITORIES")
	if dynamic && coursierRepos {
		incomplete = "sbt-scalafmt " + plugin + " also asks the repositories COURSIER_REPOSITORIES lists, which jvmup does not read"
	}
	// creds[i] is what sbt-scalafmt before 2.6 sends to repos[i]: the
	// first of the project's own credentials whose host is the
	// repository's, compared as written (scalafmt-dynamic's
	// CoursierDependencyDownloader in 3.10.0), on the first request; nil
	// for none. Observed with sbt 1.12.15 and sbt-scalafmt 2.5.6: a
	// subproject does not send the root project's; with sbt 1.11.7 and
	// sbt-scalafmt 2.5.6, credentials for LOCALHOST and then localhost sent
	// the second. Only the repositories sbt-scalafmt passes from
	// fullResolvers get them, not the Central coursier asks by default.
	type set struct {
		project string
		repos   []model.Repository
		creds   []*sbtCredential
		// incomplete names the resolvers coursier also asks that repos
		// leaves out.
		incomplete string
	}
	var sets []set
	add := func(project string, rs []rawRepo, left []rawUnsearched, cs []sbtCredential) {
		r := repos(rs, false)
		why := incomplete
		if !dynamic {
			why = incompleteReason(left, false)
		}
		defaults := 0
		if dynamic {
			r = slices.DeleteFunc(r, func(r model.Repository) bool { return r.Ivy() })
			if !coursierRepos {
				// coursier's own Central, which it asks first, answers
				// for the same URL from fullResolvers.
				central := strings.TrimRight(model.MavenCentral.URL, "/")
				r = slices.DeleteFunc(r, func(r model.Repository) bool { return strings.TrimRight(r.URL, "/") == central })
				r = append([]model.Repository{model.MavenCentral}, r...)
				defaults = 1
			}
		}
		creds := make([]*sbtCredential, len(r))
		for i := defaults; i < len(r); i++ {
			u, err := url.Parse(r[i].URL)
			if !dynamic || err != nil {
				continue
			}
			for j := range cs {
				if cs[j].Host == u.Hostname() {
					creds[i] = &cs[j]
					break
				}
			}
		}
		for _, s := range sets {
			if slices.Equal(s.repos, r) && s.incomplete == why && slices.EqualFunc(s.creds, creds, func(a, b *sbtCredential) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }) {
				return
			}
		}
		sets = append(sets, set{project, r, creds, why})
	}
	// Only the projects of the root build: another build's (a ProjectRef)
	// are formatted with that build's plugins and .scalafmt.conf.
	root := rootBuild(dir, raw)
	for _, m := range raw.Modules {
		if m.Root {
			add(m.Name, m.Repositories, m.Unsearched, own[projectKey(m.Build, m.Name)])
		}
	}
	for _, m := range raw.Modules {
		if m.Build == "" || m.Build == root {
			add(m.Name, m.Repositories, m.Unsearched, own[projectKey(m.Build, m.Name)])
		}
	}
	if len(sets) == 0 {
		add("", raw.Meta.Repositories, raw.Meta.Unsearched, nil)
	}
	withCreds := slices.ContainsFunc(sets, func(s set) bool { return slices.ContainsFunc(s.creds, func(c *sbtCredential) bool { return c != nil }) })
	for i, s := range sets {
		name := scalafmtModule
		if i > 0 {
			name = strings.TrimSuffix(scalafmtModule, ")") + ", " + s.project + ")"
		}
		rs := s.repos
		if dynamic {
			// scalafmt-dynamic's own coursier reads them; the credentials
			// of a set go to its repositories alone, so a repository of
			// another set has another scope.
			rs = slices.Clone(rs)
			for j := range rs {
				rs[j].Client = model.ClientScalafmtDynamic
				if i > 0 && withCreds {
					rs[j].Scope = s.project
				}
				c := s.creds[j]
				if c == nil || c.Username == "" {
					continue
				}
				u, _ := url.Parse(rs[j].URL)
				if p.Build == nil {
					p.Build = &model.BuildConfig{}
				}
				p.Build.Credentials = append(p.Build.Credentials, model.Credential{RepositoryID: rs[j].ID, RepositoryScope: rs[j].Scope, RepositoryURL: rs[j].URL, Host: strings.ToLower(u.Host),
					Username: c.Username, Password: c.Password, Client: model.ClientScalafmtDynamic, CoursierRedirects: true,
					Source: "sbt-scalafmt's credentials for host " + c.Host + " of project " + cmp.Or(s.project, "root")})
			}
		}
		p.Modules = append(p.Modules, model.Module{Name: name, Dependencies: []model.Dependency{*d}, Repositories: rs, RepositoriesIncomplete: s.incomplete})
	}
}

// rootBuild returns the URI of the build jvmup runs in: the root project's
// build, else dir's.
func rootBuild(dir string, raw *rawExport) string {
	for _, m := range raw.Modules {
		if m.Root && m.Build != "" {
			return m.Build
		}
	}
	return fileURI(dir)
}

// fileURI is the URI sbt gives the build in folder dir: file:/C:/x/ on
// Windows.
func fileURI(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file:" + strings.TrimSuffix(p, "/") + "/"
}

// moduleNames returns the module name of each project: its name, and for a
// project of another build (a ProjectRef) whose name another project has,
// also its build (buildLabel): "core in ../other". sbt 1 allows such
// projects; sbt 2 only where their output folders differ. Distinct builds
// with the same label are numbered in the order of their URIs: "core in
// ../other (2)".
func moduleNames(dir string, raw *rawExport) []string {
	count := map[string]int{}
	for _, m := range raw.Modules {
		count[m.Name]++
	}
	root := rootBuild(dir, raw)
	// sbt gives canonical paths.
	base := dir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		base = real
	}
	names := make([]string, len(raw.Modules))
	for i, m := range raw.Modules {
		names[i] = m.Name
		if count[m.Name] < 2 || m.Build == "" || m.Build == root {
			continue
		}
		names[i] = m.Name + " in " + buildLabel(base, m.Build)
	}
	// Builds whose labels match are numbered in the order of their URIs,
	// the first keeping the label; a number skips every name already
	// given, so that no two modules share one.
	used := map[string]bool{}
	builds := map[string][]string{}
	for i, m := range raw.Modules {
		used[names[i]] = true
		if names[i] != m.Name && !slices.Contains(builds[names[i]], m.Build) {
			builds[names[i]] = append(builds[names[i]], m.Build)
		}
	}
	type labelled struct{ label, build string }
	renamed := map[labelled]string{}
	for _, label := range slices.Sorted(maps.Keys(builds)) {
		bs := builds[label]
		slices.Sort(bs)
		n := 2
		for _, b := range bs[1:] {
			for used[fmt.Sprintf("%s (%d)", label, n)] {
				n++
			}
			name := fmt.Sprintf("%s (%d)", label, n)
			used[name] = true
			renamed[labelled{label, b}] = name
		}
	}
	for i, m := range raw.Modules {
		if name, ok := renamed[labelled{names[i], m.Build}]; ok {
			names[i] = name
		}
	}
	return names
}

// buildLabel is how a module name shows the build at URI build: a folder
// relative to base, else the URI without user information, query and
// fragment, which may hold a token (a git build's URL).
func buildLabel(base, build string) string {
	if u, err := url.Parse(build); err == nil && u.Scheme == "file" {
		p := u.Path
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:] // file:/C:/x on Windows
		}
		label := filepath.FromSlash(p)
		if rel, err := filepath.Rel(base, label); err == nil {
			label = rel
		}
		return filepath.ToSlash(label)
	}
	if label, ok := cleanURI(build, 0); ok {
		return label
	}
	return "another build"
}

// cleanURI returns the URI raw, parsed, without user information, query
// and fragment, also in the URL it wraps (git:https://...); false when it
// does not parse.
func cleanURI(raw string, depth int) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || depth > 2 {
		return "", false
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	if u.Opaque != "" {
		inner, ok := cleanURI(u.Opaque, depth+1)
		if !ok {
			return "", false
		}
		u.Opaque = inner
	}
	return u.String(), true
}

// scalafmtPlugin returns the version of sbt-scalafmt in the meta-build, or
// "".
func scalafmtPlugin(raw *rawExport) string {
	plugin := ""
	for _, d := range raw.Meta.Dependencies {
		if d.Group == "org.scalameta" && d.Name == "sbt-scalafmt" {
			plugin = d.Version
		}
	}
	return plugin
}

// scalafmtArtifact returns the scalafmt-core that sbt-scalafmt fetches for
// scalafmt version v: the one its scalafmt-dynamic picks (Dependency in
// scalafmt-dynamic 3.5.9, 3.10.0 and 3.11.4), which is built for Scala 2.12
// in sbt-scalafmt for sbt 1, for 2.13 in sbt-scalafmt 2.5 for sbt 2, and for
// Scala 3 from sbt-scalafmt 2.6 for sbt 2, where scalafmt before 3.11.1 is
// fetched for 2.13 (observed with sbt 1.11.7 and sbt-scalafmt 2.5.6, sbt
// 1.12.15 and 2.6.2, sbt 2.1.2 and 2.5.6 and 2.6.2).
func scalafmtArtifact(raw *rawExport, v string) (group, artifact string) {
	group = "org.scalameta"
	known := v != "" && !strings.Contains(v, "${")
	before := func(o string) bool { return known && version.Compare(v, o) < 0 }
	if before("2.0.0-RC2") {
		group = "com.geirsson"
	}
	scala := "2.12"
	switch {
	case before("0.7.0"):
		scala = "2.11"
	case before("2.1.2"):
	case strings.HasPrefix(raw.SbtVersion, "2."):
		plugin := scalafmtPlugin(raw)
		switch {
		case plugin != "" && version.Compare(plugin, "2.6.0") < 0, before("3.11.1"):
			scala = "2.13"
		default:
			scala = "3"
		}
	}
	return group, "scalafmt-core_" + scala
}

// written reports whether the plugin wrote file, which jvmup created empty
// ("" for none).
func written(file string) bool {
	if file == "" {
		return false
	}
	info, err := os.Stat(file)
	return err == nil && info.Size() > 0
}

// registerSecrets takes the credentials sbt resolved (also each
// project's own) and the proxy passwords of its JVM, which the plugin wrote
// to the files creds, projectCreds and proxy ("" for none), as values to
// mask in all output (redact.Secret).
func registerSecrets(creds, projectCreds, proxy string) {
	if creds != "" {
		list, _ := readCredentials(creds)
		for _, c := range list {
			redact.Credentials(c.Username, c.Password)
		}
	}
	if projectCreds != "" {
		for _, list := range readProjectCredentials(projectCreds) {
			for _, c := range list {
				redact.Credentials(c.Username, c.Password)
			}
		}
	}
	if props, ok := extract.ReadProxyProperties(proxy); proxy != "" && ok {
		for k, v := range props {
			redact.Property(k, v)
		}
	}
}

// ivy reports whether a project resolves with Ivy (useCoursier := false),
// which sends credentials as ISO-8859-1, or UTF-8 when the challenge asks for
// it, where coursier sends UTF-8. The meta-build has its own useCoursier: it
// resolves the plugins with coursier when only the build sets it to false
// (observed with sbt 1.11.7).
func ivy(useCoursier *bool) bool { return useCoursier != nil && !*useCoursier }

// metaModule names the module of sbt itself and its plugins.
const metaModule = "project (sbt build)"

// scalafmtModule names the module of scalafmt (addScalafmt); another set of
// repositories adds ", <project>" inside the parentheses. No sbt project
// can have these names.
const scalafmtModule = "scalafmt (sbt-scalafmt)"

func toModel(dir string, raw *rawExport) *model.Project {
	p := &model.Project{
		SchemaVersion: model.SchemaVersion,
		Tool:          "sbt",
		ToolVersion:   raw.SbtVersion,
		Root:          dir,
		Warnings:      raw.Warnings,
	}
	// Local project coordinates are not looked up.
	names := moduleNames(dir, raw)
	for i, m := range raw.Modules {
		mod := model.Module{
			Name:               names[i],
			ScalaVersion:       m.ScalaVersion,
			ScalaBinaryVersion: m.ScalaBinaryVersion,
			Repositories:       repos(m.Repositories, ivy(m.UseCoursier)),

			RepositoriesIncomplete: incompleteReason(m.Unsearched, ivy(m.UseCoursier)),
		}
		for _, d := range m.Dependencies {
			mod.Dependencies = append(mod.Dependencies, dep(d, model.KindLibrary))
		}
		mod.Dependencies = addOverrides(mod.Dependencies, m.Overrides, model.KindLibrary)
		for _, c := range m.CrossBuilds {
			if c.ScalaVersion == "" || c.ScalaVersion == m.ScalaVersion {
				continue
			}
			cb := model.CrossBuild{ScalaVersion: c.ScalaVersion, ScalaBinaryVersion: c.ScalaBinaryVersion, Dependencies: []model.Dependency{}}
			for _, d := range c.Dependencies {
				cb.Dependencies = append(cb.Dependencies, dep(d, model.KindLibrary))
			}
			cb.Dependencies = addOverrides(cb.Dependencies, c.Overrides, model.KindLibrary)
			mod.CrossBuilds = append(mod.CrossBuilds, cb)
		}
		p.Modules = append(p.Modules, mod)
	}

	// The meta-build: sbt itself, sbt plugins and other build dependencies.
	meta := model.Module{
		Name:               metaModule,
		ScalaVersion:       raw.Meta.ScalaVersion,
		ScalaBinaryVersion: raw.Meta.ScalaBinaryVersion,
		Repositories:       repos(raw.Meta.Repositories, ivy(raw.Meta.UseCoursier)),

		RepositoriesIncomplete: incompleteReason(raw.Meta.Unsearched, ivy(raw.Meta.UseCoursier)),
	}
	if raw.SbtVersion != "" {
		meta.Dependencies = append(meta.Dependencies, model.Dependency{
			Group: "org.scala-sbt", Artifact: "sbt", Name: "sbt", Version: raw.SbtVersion,
			Kind: model.KindBuildDep, Source: &model.Source{File: filepath.Join(dir, "project", "build.properties")},
		})
	}
	first := len(meta.Dependencies)
	for _, d := range raw.Meta.Dependencies {
		if isScalaLibrary(d.Group, d.Name) {
			continue // chosen by sbt itself, follows the sbt version
		}
		kind := model.KindBuildDep
		if isPlugin(d) {
			kind = model.KindPlugin
		}
		meta.Dependencies = append(meta.Dependencies, dep(d, kind))
	}
	meta.Dependencies = addOverrides(meta.Dependencies, raw.Meta.Overrides, model.KindBuildDep)
	for i := range meta.Dependencies[first:] {
		meta.Dependencies[first+i].Source = &model.Source{File: filepath.Join(dir, "project")}
	}
	if len(meta.Dependencies) > 0 {
		p.Modules = append(p.Modules, meta)
	}
	return p
}

// addOverrides adds the dependencyOverrides to deps, each with the scope
// override. One that is also in deps at that version stays one row, whose
// scope names both ("compile,override"). A meta-build's own Scala is left
// out, as in its libraryDependencies.
func addOverrides(deps []model.Dependency, overrides []rawDep, kind string) []model.Dependency {
	const scope = "override"
	for _, o := range overrides {
		if kind == model.KindBuildDep && isScalaLibrary(o.Group, o.Name) {
			continue
		}
		d := dep(o, kind)
		if kind == model.KindBuildDep && isPlugin(o) {
			d.Kind = model.KindPlugin
		}
		d.Scope = scope
		found := false
		for i := range deps {
			e := &deps[i]
			if e.Group == d.Group && e.Artifact == d.Artifact && e.Version == d.Version {
				found = true
				if e.Scope != scope && !strings.HasSuffix(e.Scope, ","+scope) {
					e.Scope = strings.TrimPrefix(e.Scope+","+scope, ",")
				}
			}
		}
		if !found {
			deps = append(deps, d)
		}
	}
	return deps
}

func dep(d rawDep, kind string) model.Dependency {
	artifact := d.Artifact
	if artifact == "" {
		artifact = d.Name
	}
	if isScalaLibrary(d.Group, d.Name) {
		kind = model.KindScala
	}
	md := model.Dependency{
		Group:        d.Group,
		Artifact:     artifact,
		Name:         d.Name,
		Version:      d.Version,
		Kind:         kind,
		Scope:        scope(d.Scope),
		CrossVersion: crossVersion(d.CrossVersion),
	}
	// sbt 1.x plugins carry their cross version as extra attributes; the
	// Maven-style published name is name_<scala>_<sbt>. This also applies to
	// addSbtPlugin in an sbt plugin project's own build.sbt.
	sbtV, scalaV := attr(d.Attributes, "sbtVersion"), attr(d.Attributes, "scalaVersion")
	if sbtV != "" && scalaV != "" && md.Artifact == d.Name {
		md.Artifact = fmt.Sprintf("%s_%s_%s", d.Name, scalaV, sbtV)
		// Ivy-style sbt plugin repositories nest the cross versions as directories.
		md.IvyModule = fmt.Sprintf("%s/scala_%s/sbt_%s", d.Name, scalaV, sbtV)
		md.Kind = model.KindPlugin
	}
	if strings.HasPrefix(d.Version, "$") || d.Version == "" {
		md.UncheckedReason = "no version"
	}
	return md
}

func isScalaLibrary(group, name string) bool {
	return group == "org.scala-lang" && (name == "scala-library" || name == "scala3-library")
}

func isPlugin(d rawDep) bool {
	if attr(d.Attributes, "sbtVersion") != "" {
		return true
	}
	return strings.Contains(d.Artifact, "_sbt2_") || strings.HasSuffix(d.Artifact, "_2.12_1.0")
}

func attr(m map[string]string, k string) string {
	if v, ok := m["e:"+k]; ok {
		return v
	}
	return m[k]
}

// scope maps sbt configuration strings ("test", "provided", "scala-tool",
// "plugin->default(compile)", "compile->compile;test->test", "it,test") to the
// first configuration named, without its mapping. Names can contain '-'.
func scope(c string) string {
	if c == "" {
		return "compile"
	}
	if strings.HasPrefix(c, "plugin->") {
		return "compiler-plugin"
	}
	if i := strings.IndexAny(c, ";,"); i > 0 {
		c = c[:i]
	}
	if i := strings.Index(c, "->"); i > 0 {
		c = c[:i]
	}
	return c
}

func crossVersion(c string) string {
	switch c {
	case "disabled", "":
		return "none"
	case "binary", "full", "constant", "patch":
		return c
	default:
		return c
	}
}

// repos returns the repositories of a project; ivy marks them as read
// through Ivy (model.Repository's Client).
func repos(rs []rawRepo, ivy bool) []model.Repository {
	client := ""
	if ivy {
		client = model.ClientIvy
	}
	var out []model.Repository
	seen := map[string]bool{}
	for _, r := range rs {
		u := r.URL
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		if r.ID == "public" && strings.Contains(u, "repo1.maven.org") {
			r.ID = "central"
		}
		out = append(out, model.Repository{ID: r.ID, URL: u, Layout: r.Layout, Client: client})
	}
	return out
}

// incompleteReason says why the repositories of a project may lack one it
// resolves from (model.Module's RepositoriesIncomplete): it names the
// resolvers of unsearched that sbt asks, with Ivy or with coursier; "" for
// none.
func incompleteReason(unsearched []rawUnsearched, ivy bool) string {
	var names []string
	for _, r := range unsearched {
		if (ivy || !r.Ivy) && !slices.Contains(names, r.Name) {
			names = append(names, r.Name)
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "sbt also resolves from resolver " + names[0] + ", which jvmup does not search"
	}
	return "sbt also resolves from resolvers " + strings.Join(names, ", ") + ", which jvmup does not search"
}

// readSbtVersion returns sbt.version from project/build.properties, read as
// java.util.Properties does, as the sbt launcher reads it: the last
// occurrence wins and ':' or whitespace may separate key and value.
func readSbtVersion(dir string) string {
	data, err := readfile.Read(filepath.Join(dir, "project", "build.properties"))
	if err != nil {
		return ""
	}
	v, _, _ := extract.Property([]byte(javaprops.Latin1(data)), "sbt.version")
	return strings.TrimSpace(v)
}

func scalaPath(p string) string { return filepath.ToSlash(p) }

// pluginFileArg returns the value of --addPluginSbtFile. sbt parses it twice
// (as an early command, then as addPluginSbtFile) and stops at a space unless
// the path is quoted, so a path with spaces is quoted twice. Inside quotes a
// backslash is an escape, so the path uses forward slashes there.
func pluginFileArg(path string) string {
	if !strings.ContainsAny(path, " \t\r\n\"") {
		return path
	}
	return sbtQuote(sbtQuote(scalaPath(path)))
}

// sbtQuote quotes a string for sbt's command parser.
func sbtQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// tailBuffer keeps the build log for error messages.
type tailBuffer struct{ bytes.Buffer }

func (t *tailBuffer) Tail(n int) string {
	lines := strings.Split(strings.TrimRight(t.String(), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// hint is a line explaining a known cause of a failed run, or "".
func hint(output string) string {
	if h := extract.JDKHint("sbt", output); h != "" {
		return "\n" + h
	}
	return ""
}
