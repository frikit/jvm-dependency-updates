// Package bazel reads the Maven artifacts that rules_jvm_external declares
// in MODULE.bazel (maven.install and maven.artifact tags) and WORKSPACE
// (maven_install). It parses the files; it never runs Bazel.
package bazel

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

type Extractor struct{}

func (Extractor) Name() string { return "bazel" }

var markers = []string{"MODULE.bazel", "WORKSPACE.bazel", "WORKSPACE"}

func (Extractor) Detect(dir string) bool {
	for _, m := range markers {
		if fi, err := os.Stat(filepath.Join(dir, m)); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// defaultName is the repository name maven.install and maven_install use
// when none is given.
const defaultName = "maven"

// install collects one Maven repository (@maven by default): the merged
// maven.install and maven.artifact tags of that name, or one maven_install.
type install struct {
	module string
	deps   []model.Dependency
	repos  []model.Repository
	boms   []string // group:artifact of each BOM
	// unknownRepos says why a repositories list could not be evaluated.
	unknownRepos string
	// defaultRepos is set when a tag relies on the default repository list.
	defaultRepos bool
	bzlmod       bool
}

type reader struct {
	root     string
	installs []*install
	byKey    map[string]*install
	warnings []string
	seen     map[string]bool // MODULE.bazel segments already read
	// skipCredentials leaves out the credentials in repository URLs
	// (jvmup export).
	skipCredentials bool
	credentials     []model.Credential
	// rje is the rules_jvm_external version the build names ("" when not
	// known); rjeOverridden is set when a MODULE.bazel override other than
	// single_version_override replaces the module.
	rje           string
	rjeOverridden bool
	// resolvers are the resolvers of the installs, in order, without
	// repeats.
	resolvers []string
}

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	r := &reader{root: root, byKey: map[string]*install{}, seen: map[string]bool{}, skipCredentials: opts.SkipBuildConfig}
	if err := r.moduleFile(filepath.Join(root, "MODULE.bazel"), true); err != nil {
		return nil, err
	}
	for _, name := range []string{"WORKSPACE.bazel", "WORKSPACE"} {
		file := filepath.Join(root, name)
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// Bazel reads WORKSPACE.bazel and ignores WORKSPACE when both exist.
		if err := r.workspace(file, data); err != nil {
			return nil, err
		}
		break
	}
	if len(r.installs) == 0 {
		return nil, fmt.Errorf("no rules_jvm_external maven.install, maven.artifact or maven_install found in %s; "+
			"bazel_dep modules come from the Bazel Central Registry and are not checked", root)
	}
	resolver := r.resolver()
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "bazel", Root: root, Warnings: r.warnings, BazelResolver: resolver}
	if !opts.SkipBuildConfig {
		p.Build = &model.BuildConfig{Credentials: r.credentials, RulesJVMExternal: r.rje}
	}
	for _, in := range r.installs {
		p.Modules = append(p.Modules, in.finish())
	}
	return p, nil
}

func (r *reader) get(key, module string) *install {
	in := r.byKey[key]
	if in == nil {
		in = &install{module: module}
		r.byKey[key] = in
		r.installs = append(r.installs, in)
	}
	return in
}

// finish applies the default repository and marks versionless artifacts
// as managed by the install's BOMs.
func (in *install) finish() model.Module {
	// The extension falls back to Maven Central when the merged tags name no
	// repository at all.
	if (in.defaultRepos || in.bzlmod && len(in.repos) == 0 && in.unknownRepos == "") && !slices.Contains(in.repos, model.MavenCentral) {
		in.repos = append(in.repos, model.MavenCentral)
	}
	for i := range in.deps {
		d := &in.deps[i]
		if d.Kind == model.KindBOM || d.Version != "" || d.UncheckedReason != "" {
			continue
		}
		if len(in.boms) > 0 {
			d.ManagedBy = "bom " + strings.Join(in.boms, ", ")
		}
	}
	if len(in.repos) == 0 && in.unknownRepos != "" {
		for i := range in.deps {
			if in.deps[i].UncheckedReason == "" {
				in.deps[i].UncheckedReason = "repositories could not be evaluated: " + in.unknownRepos
			}
		}
	}
	return model.Module{Name: in.module, Dependencies: in.deps, Repositories: in.repos}
}

// moduleFile reads MODULE.bazel and the segments it includes.
func (r *reader) moduleFile(file string, optional bool) error {
	if r.seen[file] {
		return nil
	}
	r.seen[file] = true
	data, err := os.ReadFile(file)
	if optional && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f, err := starlark.Parse(file, data)
	if err != nil {
		return err
	}
	// One pass in source order: an include is read where it appears, as
	// Bazel does, and a tag can only follow its use_extension.
	exts := map[string]bool{}
	self := false // rules_jvm_external's own MODULE.bazel names it by a relative label
	for _, c := range f.Calls {
		if c.Func == "module" {
			name, _ := c.Arg("name", -1)
			self = name.Kind == starlark.String && name.Str == "rules_jvm_external"
			continue
		}
		if r.moduleVersion(c) {
			continue
		}
		if c.Func == "use_extension" && c.Target != "" {
			bzl, _ := c.Arg("extension_bzl_file", 0)
			name, _ := c.Arg("extension_name", 1)
			exts[c.Target] = bzl.Kind == starlark.String && name.Kind == starlark.String && name.Str == "maven" &&
				isExtension(bzl.Str, self)
			continue
		}
		if c.Func == "include" {
			label, _ := c.Arg("label", 0)
			path, ok := labelPath(r.root, label)
			if !ok {
				r.warn(file, c.Line, "include of %s was not followed", label.Str)
				continue
			}
			if err := r.moduleFile(path, false); err != nil {
				return err
			}
			continue
		}
		ext, tag, ok := strings.Cut(c.Func, ".")
		if !ok || !exts[ext] {
			continue
		}
		switch tag {
		case "install", "artifact":
			name := r.name(file, c)
			in := r.get("module:"+name, name)
			in.bzlmod = true
			if tag == "install" {
				r.readInstall(file, c, in, true)
			} else if d, ok := r.artifactCall(file, c); ok {
				in.deps = append(in.deps, d)
			}
		case "from_toml":
			r.warn(file, c.Line, "maven.from_toml was not read; its Gradle version catalog is not checked")
		}
	}
	var funcs []string
	for v, ok := range exts {
		if ok {
			funcs = append(funcs, v+".install", v+".artifact")
		}
	}
	r.warnings = append(r.warnings, buildfiles.SkippedWarnings(buildfiles.Rel(r.root, file), f, funcs...)...)
	return nil
}

func (r *reader) workspace(file string, data []byte) error {
	f, err := starlark.Parse(file, data)
	if err != nil {
		return err
	}
	for _, c := range f.Calls {
		r.workspaceVersion(c)
	}
	installFuncs := []string{"maven_install"}
	for _, c := range f.Calls {
		if c.Func != "load" || len(c.Args) == 0 || !strings.Contains(c.Args[0].Str, "rules_jvm_external") {
			continue
		}
		for _, a := range c.Kwargs {
			if a.Value.Str == "maven_install" {
				installFuncs = append(installFuncs, a.Name)
			}
		}
	}
	r.warnings = append(r.warnings, buildfiles.SkippedWarnings(buildfiles.Rel(r.root, file), f, installFuncs...)...)
	for _, c := range f.Calls {
		if !slices.Contains(installFuncs, c.Func) {
			continue
		}
		name := r.name(file, c)
		module := name
		if _, clash := r.byKey["module:"+name]; clash {
			module = name + " (WORKSPACE)"
		}
		r.readInstall(file, c, r.get("workspace:"+name, module), false)
	}
	return nil
}

func (r *reader) warn(file string, line int, format string, args ...any) {
	msg := buildfiles.Redact(fmt.Sprintf(format, args...))
	r.warnings = append(r.warnings, fmt.Sprintf("%s:%d: %s", buildfiles.Rel(r.root, file), line, msg))
}

// name returns the install's repository name.
func (r *reader) name(file string, c *starlark.Call) string {
	v, ok := c.Arg("name", -1)
	if !ok {
		return defaultName
	}
	s, unknown := buildfiles.Text(v)
	if unknown != "" {
		r.warn(file, c.Line, "repository name %s could not be evaluated: %s", s, unknown)
	}
	return s
}

func (r *reader) readInstall(file string, c *starlark.Call, in *install, bzlmod bool) {
	resolver := "coursier"
	if v, ok := c.Arg("resolver", -1); ok {
		if s, unknown := buildfiles.Text(v); unknown == "" && s != "" {
			resolver = s
		} else {
			r.warn(file, c.Line, "resolver could not be evaluated; the coursier resolver is assumed")
		}
	}
	if !slices.Contains(r.resolvers, resolver) {
		r.resolvers = append(r.resolvers, resolver)
	}
	if v, ok := c.Arg("repositories", -1); ok {
		r.repositories(file, c, v, in)
	} else if bzlmod {
		// The install tag's repositories default to Maven Central; WORKSPACE
		// maven_install has no default and resolves with --no-default.
		in.defaultRepos = true
	}
	if v, ok := c.Arg("boms", -1); ok {
		for _, d := range r.list(file, c, "boms", v) {
			d.Kind = model.KindBOM
			if d.UncheckedReason == "" {
				in.boms = append(in.boms, d.Group+":"+d.Artifact)
			}
			in.deps = append(in.deps, d)
		}
	}
	if v, ok := c.Arg("artifacts", -1); ok {
		in.deps = append(in.deps, r.list(file, c, "artifacts", v)...)
	}
}

func (r *reader) repositories(file string, c *starlark.Call, v starlark.Value, in *install) {
	if v.Kind != starlark.List && v.Kind != starlark.Tuple {
		in.unknownRepos = v.Unknown + ": " + v.Expr
		r.warn(file, c.Line, "repositories could not be evaluated: %s", in.unknownRepos)
		return
	}
	if v.Unknown != "" {
		in.unknownRepos = v.Unknown
		r.warn(file, c.Line, "repositories partly evaluated: %s", v.Unknown)
	}
	for _, it := range v.Items {
		spec := it
		if it.Kind == starlark.CallKind && strings.HasSuffix(it.Call.Func, ".repository") {
			it, _ = it.Call.Arg("url", 0)
		} else if it.Kind == starlark.Dict {
			it, _ = it.Get("repo_url")
		}
		url, unknown := buildfiles.Text(it)
		if url == "" && unknown == "" {
			unknown = "not a repository URL"
		}
		if unknown != "" {
			in.unknownRepos = unknown
			r.warn(file, it.Line, "repository %s could not be evaluated: %s", url, unknown)
			continue
		}
		if url == "m2Local" {
			r.warn(file, it.Line, "the m2Local repository (the local ~/.m2 cache) is not checked")
			continue
		}
		repo, err := buildfiles.Repository(url)
		if err != nil {
			// Not Maven Central instead: the build named another host.
			in.unknownRepos = "a repository URL was refused"
			r.warn(file, it.Line, "%v", err)
			continue
		}
		if !slices.Contains(in.repos, repo) {
			in.repos = append(in.repos, repo)
		}
		r.credential(file, url, repo)
		r.specCredential(file, spec, repo)
	}
}

// specCredential records the user and password of a repository given as
// maven.repository(url, user = ..., password = ...) (specs.bzl, before
// rules_jvm_external 7.0) or {"repo_url": url, "credentials": {"user": ...,
// "password": ...}}. rules_jvm_external passes them to coursier for the
// URL's host; credentials in the URL itself win, as they are added first.
func (r *reader) specCredential(file string, spec starlark.Value, repo model.Repository) {
	if r.skipCredentials {
		return
	}
	var user, password starlark.Value
	var hasUser, hasPassword bool
	switch {
	case spec.Kind == starlark.CallKind:
		user, hasUser = spec.Call.Arg("user", 1)
		password, hasPassword = spec.Call.Arg("password", 2)
	case spec.Kind == starlark.Dict:
		creds, ok := spec.Get("credentials")
		if !ok {
			return
		}
		if creds.Kind != starlark.Dict {
			r.warn(file, creds.Line, "credentials of repository %s are not a literal dict; none are sent", repo.ID)
			return
		}
		user, hasUser = creds.Get("user")
		password, hasPassword = creds.Get("password")
	default:
		return
	}
	if !hasUser && !hasPassword || user.Kind == starlark.None && password.Kind == starlark.None {
		return
	}
	// rules_jvm_external needs both: it fails on one alone.
	if !hasUser || !hasPassword || user.Kind == starlark.None || password.Kind == starlark.None {
		r.warn(file, spec.Line, "repository %s has a user without a password or a password without a user; no credentials are sent", repo.ID)
		return
	}
	u, uUnknown := buildfiles.Text(user)
	pw, pUnknown := buildfiles.Text(password)
	if uUnknown != "" || pUnknown != "" {
		// Never the partly evaluated value: it may hold the secret.
		r.warn(file, spec.Line, "credentials of repository %s could not be evaluated; none are sent", repo.ID)
		return
	}
	host := ""
	if parsed, err := url.Parse(repo.URL); err == nil {
		host = strings.ToLower(parsed.Host)
	}
	c := model.Credential{RepositoryID: repo.ID, Host: host, Username: u, Password: pw,
		Source: "the repository credentials in " + buildfiles.Rel(r.root, file)}
	if u != "" && !slices.ContainsFunc(r.credentials, c.Equal) {
		r.credentials = append(r.credentials, c)
	}
}

// credential records the user and password of a repository URL such as
// https://user:pass@host/path, which rules_jvm_external's coursier sends to
// that repository as written, percent escapes kept, as UTF-8 (observed
// with rules_jvm_external 6.7 on Bazel 7 and 8). The model keeps the URL
// without them.
func (r *reader) credential(file, raw string, repo model.Repository) {
	user, password, u, ok := buildfiles.RawUserinfo(raw)
	if !ok || r.skipCredentials {
		return
	}
	c := model.Credential{RepositoryID: repo.ID, Host: strings.ToLower(u.Host), Username: user, Password: password,
		Source: "the repository URL in " + buildfiles.Rel(r.root, file)}
	if !slices.ContainsFunc(r.credentials, func(have model.Credential) bool {
		return have.RepositoryID == c.RepositoryID && have.Host == c.Host && have.Username == c.Username && have.Password == c.Password
	}) {
		r.credentials = append(r.credentials, c)
	}
}

// list reads an artifacts or boms list.
func (r *reader) list(file string, c *starlark.Call, attr string, v starlark.Value) []model.Dependency {
	if v.Kind != starlark.List && v.Kind != starlark.Tuple {
		r.warn(file, c.Line, "%s could not be evaluated: %s: %s", attr, v.Unknown, v.Expr)
		return nil
	}
	if v.Unknown != "" {
		r.warn(file, c.Line, "%s partly evaluated: %s", attr, v.Unknown)
	}
	var deps []model.Dependency
	for _, it := range v.Items {
		src := &model.Source{File: file, Line: it.Line}
		switch it.Kind {
		case starlark.String:
			deps = append(deps, coordinate(it, src))
		case starlark.CallKind:
			if d, ok := r.artifactCall(file, it.Call); ok {
				deps = append(deps, d)
			}
		case starlark.Dict:
			deps = append(deps, buildfiles.Fields(func(name string, _ int) (starlark.Value, bool) { return it.Get(name) }, src))
		default:
			r.warn(file, it.Line, "%s entry could not be evaluated: %s: %s", attr, it.Unknown, it.Expr)
		}
	}
	return deps
}

// artifactCall reads maven.artifact(group, artifact, version, ...), both the
// MODULE.bazel tag and the WORKSPACE helper from specs.bzl.
func (r *reader) artifactCall(file string, c *starlark.Call) (model.Dependency, bool) {
	if !strings.HasSuffix(c.Func, ".artifact") {
		r.warn(file, c.Line, "unsupported artifact %s(...)", c.Func)
		return model.Dependency{}, false
	}
	d := buildfiles.Fields(c.Arg, &model.Source{File: file, Line: c.Line})
	if v, ok := c.Arg("testonly", -1); ok && v.Kind == starlark.Bool && v.Str == "True" {
		d.Scope = "test"
	}
	return d, true
}

// packagingTypes is SUPPORTED_PACKAGING_TYPES from rules_jvm_external.
var packagingTypes = []string{"aar", "bundle", "dll", "dylib", "eclipse-plugin", "exe", "hk2-jar", "jar", "json",
	"maven-plugin", "orbit", "pom", "scala-jar", "so", "test-jar"}

// coordinate parses an artifact string the way rules_jvm_external's
// unpack_coordinates does:
//
//	group:artifact[:packaging[:classifier]]:version
//	group:artifact[:version][:classifier][@packaging]
func coordinate(v starlark.Value, src *model.Source) model.Dependency {
	d := model.Dependency{Source: src}
	p := strings.Split(v.Str, ":")
	switch len(p) {
	case 2:
		d.Group, d.Artifact = p[0], p[1]
	case 3:
		d.Group, d.Artifact = p[0], p[1]
		d.Version, _, _ = strings.Cut(p[2], "@")
	case 4:
		d.Group, d.Artifact = p[0], p[1]
		switch {
		case strings.Contains(p[3], "@"), !slices.Contains(packagingTypes, p[2]) && strings.ContainsAny(p[2], "0123456789"):
			d.Version = p[2] // g:a:v:c or g:a:v:c@p
		default:
			d.Version = p[3] // g:a:p:v
		}
	case 5:
		d.Group, d.Artifact, d.Version = p[0], p[1], p[4]
	default:
		d.Artifact = v.Str
		d.UncheckedReason = "cannot parse Maven coordinate"
		return d
	}
	d.Kind = buildfiles.Kind(d.Group, d.Artifact)
	if !v.Resolved(v.Str) {
		d.UncheckedReason = v.Unknown
	}
	return d
}

// isExtension reports whether label names rules_jvm_external's
// extensions.bzl: @rules_jvm_external//:extensions.bzl, a canonical name
// such as @@rules_jvm_external~6.7//..., or, in rules_jvm_external's own
// MODULE.bazel, //:extensions.bzl.
func isExtension(label string, self bool) bool {
	repo, file, ok := strings.Cut(strings.TrimLeft(label, "@"), "//")
	if !ok {
		return self && label == ":extensions.bzl"
	}
	if file != ":extensions.bzl" {
		return false
	}
	if repo == "" {
		return self
	}
	return repo == "rules_jvm_external" || strings.HasPrefix(repo, "rules_jvm_external~") || strings.HasPrefix(repo, "rules_jvm_external+")
}

// labelPath maps a main-repository label such as //bazel:java.MODULE.bazel
// to a file below root.
func labelPath(root string, v starlark.Value) (string, bool) {
	if v.Kind != starlark.String || v.Unknown != "" {
		return "", false
	}
	label := strings.TrimPrefix(strings.TrimPrefix(v.Str, "@@"), "@")
	rest, ok := strings.CutPrefix(label, "//")
	if !ok {
		return "", false
	}
	pkg, name, ok := strings.Cut(rest, ":")
	if !ok || name == "" || strings.Contains(pkg+"/"+name, "..") {
		return "", false
	}
	return filepath.Join(root, filepath.FromSlash(pkg), filepath.FromSlash(name)), true
}

// moduleVersion reads the rules_jvm_external version of a MODULE.bazel
// call: bazel_dep(name = "rules_jvm_external", version = ...), which
// single_version_override(version = ...) replaces. Bazel's version
// resolution may pick a later version that another module asks for; jvmup
// takes the one the build names. archive_override, git_override and
// local_path_override leave the version unknown.
func (r *reader) moduleVersion(c *starlark.Call) bool {
	arg := func(name string) string {
		v, ok := c.Arg(name, -1)
		if !ok || v.Kind != starlark.String || v.Unknown != "" {
			return ""
		}
		return v.Str
	}
	switch c.Func {
	case "bazel_dep":
		if arg("name") == "rules_jvm_external" && !r.rjeOverridden {
			r.rje = arg("version")
		}
	case "single_version_override":
		if arg("module_name") == "rules_jvm_external" && arg("version") != "" {
			r.rje, r.rjeOverridden = arg("version"), true
		}
	case "archive_override", "git_override", "local_path_override":
		if arg("module_name") == "rules_jvm_external" {
			r.rje, r.rjeOverridden = "", true
		}
	default:
		return false
	}
	return true
}

var (
	// rjePrefix is the folder a release archive unpacks to.
	rjePrefix = regexp.MustCompile(`^rules_jvm_external-([0-9][0-9A-Za-z.+-]*)$`)
	// rjeURL matches the GitHub archive and release URLs of a version.
	rjeURL = regexp.MustCompile(`/(?:archive/(?:refs/tags/)?([0-9][0-9A-Za-z.+-]*?)\.(?:zip|tar\.gz)|releases/download/([0-9][^/]*)/)`)
)

// workspaceVersion reads the rules_jvm_external version from the WORKSPACE
// rule that fetches it: an http_archive's strip_prefix or URL, or a
// git_repository's tag.
func (r *reader) workspaceVersion(c *starlark.Call) {
	if c.Func != "http_archive" && c.Func != "git_repository" && c.Func != "local_repository" {
		return
	}
	if name, _ := c.Arg("name", -1); name.Kind != starlark.String || name.Str != "rules_jvm_external" || r.rje != "" {
		return
	}
	text := func(name string) string {
		v, ok := c.Arg(name, -1)
		if !ok {
			return ""
		}
		s, unknown := buildfiles.Text(v)
		if unknown != "" {
			return ""
		}
		return s
	}
	if m := rjePrefix.FindStringSubmatch(text("strip_prefix")); m != nil {
		r.rje = m[1]
		return
	}
	if c.Func == "git_repository" {
		r.rje = strings.TrimPrefix(text("tag"), "v")
		return
	}
	var urls []string
	if u := text("url"); u != "" {
		urls = append(urls, u)
	}
	if v, ok := c.Arg("urls", -1); ok && (v.Kind == starlark.List || v.Kind == starlark.Tuple) {
		for _, it := range v.Items {
			if s, unknown := buildfiles.Text(it); unknown == "" {
				urls = append(urls, s)
			}
		}
	}
	for _, u := range urls {
		if m := rjeURL.FindStringSubmatch(u); m != nil {
			r.rje = m[1] + m[2]
			return
		}
	}
}

// resolver is the resolver jvmup follows for proxies and mirrors: the one
// every install uses, else coursier (the default) with a warning.
func (r *reader) resolver() string {
	switch len(r.resolvers) {
	case 0:
		return "coursier"
	case 1:
		return r.resolvers[0]
	}
	r.warnings = append(r.warnings, fmt.Sprintf("the installs use different resolvers (%s); lookups use the proxies and mirrors of the coursier resolver",
		strings.Join(r.resolvers, ", ")))
	return "coursier"
}
