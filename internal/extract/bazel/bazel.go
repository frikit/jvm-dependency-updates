// Package bazel reads the Maven artifacts that rules_jvm_external declares
// in MODULE.bazel (maven.install and maven.artifact tags) and WORKSPACE
// (maven_install). It parses the files; it never runs Bazel.
package bazel

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
	"github.com/frikit/jvm-dependency-updates/internal/version"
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
	// resolver is the install's resolver (coursier, maven or gradle), and
	// homeNetrc its use_credentials_from_home_netrc_file.
	resolver  string
	homeNetrc bool
	// creds are the credentials the install sends to each of its
	// repositories, by repository ID: those of the URL, else those of the
	// repository spec (rules_jvm_external adds the URL's first).
	creds map[string]installCred
	// stop says why rules_jvm_external stops before it resolves the
	// install, "" when it does not.
	stop string
	// specCreds names a repository given with credentials in its spec,
	// which the pin of the maven and gradle resolvers refuses.
	specCreds string
	// listed is set when a tag names repositories, also ones jvmup does
	// not check (m2Local): the extension then adds no Maven Central.
	listed bool
	// union holds the repositories of every tag of a bzlmod install, as
	// rules_jvm_external before 6.1 merges them (the fields above hold
	// those of the last tag that names some, as 6.1 and later do).
	union *tagRepos
}

// tagRepos are the repository fields of an install.
type tagRepos struct {
	repos        []model.Repository
	unknownRepos string
	defaultRepos bool
	creds        map[string]installCred
	specCreds    string
	listed       bool
}

func (in *install) tagRepos() tagRepos {
	return tagRepos{in.repos, in.unknownRepos, in.defaultRepos, in.creds, in.specCreds, in.listed}
}

func (in *install) setTagRepos(t tagRepos) {
	in.repos, in.unknownRepos, in.defaultRepos, in.creds, in.specCreds, in.listed = t.repos, t.unknownRepos, t.defaultRepos, t.creds, t.specCreds, t.listed
}

// add merges the repositories of one more tag, as rules_jvm_external
// before 6.1 does.
func (t *tagRepos) add(o tagRepos) {
	for _, r := range o.repos {
		if !slices.Contains(t.repos, r) {
			t.repos = append(t.repos, r)
		}
	}
	t.unknownRepos = cmp.Or(t.unknownRepos, o.unknownRepos)
	t.defaultRepos = t.defaultRepos || o.defaultRepos
	t.listed = t.listed || o.listed
	t.specCreds = cmp.Or(t.specCreds, o.specCreds)
	for id, c := range o.creds {
		if _, ok := t.creds[id]; !ok {
			if t.creds == nil {
				t.creds = map[string]installCred{}
			}
			t.creds[id] = c
		}
	}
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
	// known); rjeOverridden is set when a MODULE.bazel override replaces
	// the module or names its version.
	rje           string
	rjeOverridden bool
	// rjeDep is set when MODULE.bazel has a bazel_dep on rules_jvm_external.
	rjeDep bool
	// stop says why Bazel stops before it resolves anything, "" when it
	// does not (model.BuildConfig's Stop).
	stop string
	// localOverrides holds the path of each local_path_override, by
	// module name ("" when jvmup cannot evaluate it).
	localOverrides map[string]string
}

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	r := &reader{root: root, byKey: map[string]*install{}, seen: map[string]bool{}, skipCredentials: opts.SkipBuildConfig}
	// Bazelisk stops before Bazel reads anything when it can pick no Bazel
	// version (USE_BAZEL_FALLBACK_VERSION=error:...) or cannot parse it.
	home, _ := os.UserHomeDir()
	bazel, bazeliskStop := metadata.BazelVersion(root, home)
	// With --noenable_bzlmod, Bazel 7 and 8 do not read MODULE.bazel, and
	// Bazel 6 without --enable_bzlmod.
	skipModule, bzlmodStop, skipWhy := r.bzlmodOff(bazel, bazeliskStop)
	if !skipModule {
		if err := r.moduleFile(filepath.Join(root, "MODULE.bazel"), true); err != nil {
			return nil, err
		}
	}
	// lockStop is the stop of a lock file Bazel refuses, which the model
	// keeps: jvmup check --model reads Bazelisk's own again, but not the
	// lock file. It is checked after a Bazelisk stop too, for a version
	// not known, so that a model checked once that stop is gone stops at
	// the lock file (#106).
	if skipModule {
		// Bazel does not read the lock file then either.
		r.stop = bzlmodStop
	} else {
		r.lockedVersion(filepath.Join(root, "MODULE.bazel.lock"), bazel, bazeliskStop)
	}
	if stop := r.optionStop(bazel, bazeliskStop); stop != "" {
		r.stop = stop
	}
	lockStop := r.stop
	if bazeliskStop != "" {
		r.stop = bazeliskStop
	}
	// rules_jvm_external before 6.1 adds up the repositories of the tags
	// of one name (maven.bzl in 6.0 and 5.3); a version jvmup cannot tell
	// counts as the latest.
	if r.rje != "" && version.Compare(r.rje, "6.1") < 0 {
		for _, in := range r.installs {
			if in.union != nil {
				in.setTagRepos(*in.union)
			}
		}
	}
	// Bazel reads WORKSPACE.bazel and ignores WORKSPACE when both exist;
	// with Bzlmod on, WORKSPACE.bzlmod replaces both (checked with Bazel
	// 6.5.0, 7.0.2, 7.7.3 and 8.9.0; #157).
	// A WORKSPACE.bzlmod or WORKSPACE.bazel that is no file, a directory,
	// counts as missing, while Bazel stops at a WORKSPACE directory (checked
	// with 7.7.3 and 8.9.0).
	names := []string{"WORKSPACE.bazel", "WORKSPACE"}
	if flags, _, _ := currentLockFlags(root, bazel); !skipModule && !flags.noBzlmod() {
		names = append([]string{"WORKSPACE.bzlmod"}, names...)
	}
	readWorkspace, workspaceWhy := r.workspaceRead(bazel, bazeliskStop)
	if bzlmodStop != "" {
		// Bazel stops: the model keeps WORKSPACE's rules, each unchecked
		// with the stop.
		readWorkspace, workspaceWhy = true, ""
	}
	ignored := "" // the WORKSPACE file Bazel does not read, whose rules jvmup skips
	for _, name := range names {
		file := filepath.Join(root, name)
		if fi, err := os.Stat(file); err == nil && fi.IsDir() && name != "WORKSPACE" {
			continue
		}
		data, err := readfile.Read(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil && !readWorkspace {
			// Bazel does not read it.
			break
		}
		if err != nil {
			return nil, err
		}
		if !readWorkspace {
			// Only a file with rules jvmup would read is worth a word.
			other := &reader{root: root, byKey: map[string]*install{}}
			if other.workspace(file, data) == nil && len(other.installs) > 0 {
				ignored = name
				r.warnings = append(r.warnings, fmt.Sprintf("%s: %s, so its maven_install rules are not checked", name, workspaceWhy))
			}
			break
		}
		before := len(r.installs)
		if err := r.workspace(file, data); err != nil {
			return nil, err
		}
		if workspaceWhy != "" && len(r.installs) > before {
			// A Bazel version jvmup cannot tell may not read it.
			r.warnings = append(r.warnings, fmt.Sprintf("%s: %s", name, workspaceWhy))
		}
		break
	}
	if len(r.installs) == 0 && skipModule {
		msg := fmt.Sprintf("no rules_jvm_external maven_install found in %s; %s", root, skipWhy)
		if bzlmodStop != "" {
			msg += ", and " + bzlmodStop
		}
		return nil, errors.New(msg)
	}
	if len(r.installs) == 0 && ignored != "" {
		return nil, fmt.Errorf("no rules_jvm_external maven.install or maven.artifact found in %s; %s, so the maven_install rules in %s are not checked", root, workspaceWhy, ignored)
	}
	if len(r.installs) == 0 {
		return nil, fmt.Errorf("no rules_jvm_external maven.install, maven.artifact or maven_install found in %s; "+
			"bazel_dep modules come from the Bazel Central Registry and are not checked", root)
	}
	for _, in := range r.installs {
		// maven.artifact tags alone: the default resolver.
		in.resolver = cmp.Or(in.resolver, "coursier")
	}
	resolver := r.resolver()
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "bazel", Root: root, BazelResolver: resolver, Stop: lockStop}
	// The model keeps what reads as a version, nothing else.
	if rjeVersion.MatchString(r.rje) {
		p.RulesJVMExternal = r.rje
	}
	for _, in := range r.installs {
		p.Modules = append(p.Modules, in.finish())
	}
	resolvers, netrc := r.agree(p.Modules, resolver)
	p.Warnings = r.warnings
	if !opts.SkipBuildConfig {
		p.Build = &model.BuildConfig{Credentials: r.credentials, RulesJVMExternal: r.rje,
			BazelResolvers: resolvers, BazelNetrc: netrc, Stop: r.stop}
		for _, in := range r.installs {
			if in.resolver == "coursier" && in.homeNetrc && !slices.Contains(p.Build.BazelNetrcModules, in.module) {
				p.Build.BazelNetrcModules = append(p.Build.BazelNetrcModules, in.module)
			}
		}
	}
	return p, nil
}

// agree settles what jvmup's lookups of each repository use when several
// installs list it: each install resolves on its own, with its resolver,
// its use_credentials_from_home_netrc_file and its credentials, while
// jvmup looks a repository up once. Where they differ, jvmup warns and:
//
//   - for the resolver, looks the repository up with buildResolver's
//     proxies and mirrors and sends it no resolver's own credentials
//     (coursier's, ~/.netrc): model.BazelMixedResolvers;
//   - for ~/.netrc (the coursier resolver reads it only with the
//     attribute, the maven and gradle resolvers always), reads none;
//   - for the credentials of the URL or the repository spec, sends none.
//
// It returns the resolver of each repository and how its installs read
// ~/.netrc (model.BuildConfig's BazelResolvers and BazelNetrc), and leaves
// in r.credentials one credential per repository.
func (r *reader) agree(modules []model.Module, buildResolver string) (map[string]string, map[string]string) {
	type uses struct {
		resolvers, netrc []string
		creds            []installCred
	}
	var order []string
	byRepo := map[string]*uses{}
	for i, in := range r.installs {
		netrcMode := "none"
		switch {
		case in.resolver == "maven" || in.resolver == "gradle":
			netrcMode = "resolver"
		case in.homeNetrc:
			netrcMode = "coursier"
		}
		for _, repo := range modules[i].Repositories {
			u := byRepo[repo.ID]
			if u == nil {
				u = &uses{}
				byRepo[repo.ID] = u
				order = append(order, repo.ID)
			}
			u.resolvers = append(u.resolvers, in.resolver)
			u.netrc = append(u.netrc, netrcMode)
			u.creds = append(u.creds, in.creds[repo.ID])
		}
	}
	resolvers, netrc := map[string]string{}, map[string]string{}
	sendCred := map[string]installCred{}
	for _, id := range order {
		u := byRepo[id]
		name := buildfiles.Redact(id)
		agreedResolver := allSame(u.resolvers)
		if agreedResolver {
			resolvers[id] = u.resolvers[0]
		} else {
			// No resolver's own settings (coursier's credentials, ~/.netrc)
			// apply: they differ between the installs.
			resolvers[id] = model.BazelMixedResolvers
			r.warnings = append(r.warnings, fmt.Sprintf("repository %s is resolved by installs with different resolvers (%s); "+
				"jvmup looks it up once, with the proxies and mirrors of the %s resolver, and sends it neither coursier's credentials nor ~/.netrc ones", name, strings.Join(slices.Compact(slices.Sorted(slices.Values(u.resolvers))), ", "), buildResolver))
		}
		switch {
		case !agreedResolver:
		case allSame(u.netrc):
			if u.netrc[0] != "none" {
				netrc[id] = u.netrc[0]
			}
		default:
			r.warnings = append(r.warnings, fmt.Sprintf("repository %s is listed by installs that read ~/.netrc and installs that do not "+
				"(use_credentials_from_home_netrc_file); jvmup looks it up once and sends no ~/.netrc credentials to it", name))
		}
		if r.skipCredentials {
			continue
		}
		if slices.ContainsFunc(u.creds, func(c installCred) bool { return c != u.creds[0] }) {
			r.warnings = append(r.warnings, fmt.Sprintf("repository %s is declared with different credentials in different places; "+
				"jvmup sends none of them: each install sends its own, and jvmup looks a repository up once", name))
			continue
		}
		if c := u.creds[0]; c.user != "" {
			sendCred[id] = c
		}
	}
	// One credential per repository, the one its installs send.
	r.credentials = slices.DeleteFunc(r.credentials, func(c model.Credential) bool {
		want, ok := sendCred[c.RepositoryID]
		if !ok || want.user != c.Username || want.password != c.Password {
			return true
		}
		delete(sendCred, c.RepositoryID)
		return false
	})
	if len(resolvers) == 0 {
		resolvers = nil
	}
	if len(netrc) == 0 {
		netrc = nil
	}
	return resolvers, netrc
}

func allSame(s []string) bool {
	return !slices.ContainsFunc(s, func(v string) bool { return v != s[0] })
}

// installCred is what an install sends to a repository: a user and
// password, nothing, or something jvmup could not evaluate.
type installCred struct {
	user, password string
	unknown        bool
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

// rjeCentral is Maven Central as rules_jvm_external names it: its
// default repository (DEFAULT_REPOSITORIES in private/extensions/maven.bzl
// of 6.1 to 7.3) and the URL a build writes without the trailing slash.
// The maven resolver before 7.1 names each repository by its URL as
// written (ResolutionRequest.addRepository: URI.create(url)), and a retry
// option for one repository ends with that URL (bazelResolverRetrier), so
// the URL keeps the build's spelling; the lookups take both as one.
var rjeCentral = model.Repository{ID: model.MavenCentral.ID, URL: strings.TrimSuffix(model.MavenCentral.URL, "/")}

// isCentral reports whether r is Maven Central, spelt either way.
func isCentral(r model.Repository) bool { return r == model.MavenCentral || r == rjeCentral }

// finish applies the default repository and marks versionless artifacts
// as managed by the install's BOMs.
func (in *install) finish() model.Module {
	if in.specCreds != "" && (in.resolver == "maven" || in.resolver == "gradle") {
		in.stop = "rules_jvm_external's pin stops: repository " + in.specCreds +
			" has credentials, and the maven and gradle resolvers take them from ~/.netrc only"
	}
	// The extension falls back to Maven Central when the merged tags name no
	// repository at all.
	if (in.defaultRepos || in.bzlmod && len(in.repos) == 0 && in.unknownRepos == "" && !in.listed) && !slices.ContainsFunc(in.repos, isCentral) {
		in.repos = append(in.repos, rjeCentral)
	}
	if in.stop != "" {
		for i := range in.deps {
			if in.deps[i].UncheckedReason == "" {
				in.deps[i].UncheckedReason = in.stop
			}
		}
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
	data, err := readfile.Read(file)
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
	// The root module's last tag of a name sets the resolver (maven.bzl
	// in 7.2; observed: a coursier tag, then a maven one, pins with the
	// maven resolver).
	if bzlmod || in.resolver == "" {
		in.resolver = resolver
	}
	// The extension ORs the attribute over the tags of one name.
	if v, ok := c.Arg("use_credentials_from_home_netrc_file", -1); ok {
		if v.Kind == starlark.Bool {
			in.homeNetrc = in.homeNetrc || v.Str == "True"
		} else {
			r.warn(file, c.Line, "use_credentials_from_home_netrc_file could not be evaluated; False is assumed")
		}
	}
	// From rules_jvm_external 6.1 the root module's last tag of a name
	// that names repositories (or leaves the attribute out, which means
	// Maven Central) replaces those of the earlier tags; an empty list
	// keeps them (maven.bzl in 6.1 to 7.2; observed with 7.2: the pin
	// asked only the last tag's repository, and Maven Central when that
	// tag named none). Before 6.1 the tags add up (union); finishTags
	// picks one once the version is known.
	v, ok := c.Arg("repositories", -1)
	tag := in
	if bzlmod {
		tag = &install{module: in.module, resolver: in.resolver}
	}
	if ok {
		r.repositories(file, c, v, tag)
	} else if bzlmod {
		// The install tag's repositories default to Maven Central; WORKSPACE
		// maven_install has no default and resolves with --no-default.
		tag.defaultRepos = true
	}
	if bzlmod {
		if in.union == nil {
			in.union = &tagRepos{}
		}
		in.union.add(tag.tagRepos())
		if !ok || v.Kind != starlark.List && v.Kind != starlark.Tuple || len(v.Items) > 0 {
			in.setTagRepos(tag.tagRepos())
		}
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
	in.listed = in.listed || len(v.Items) > 0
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
		if repo == model.MavenCentral && !strings.HasSuffix(strings.TrimSpace(url), "/") {
			// Maven Central as the build writes it (rjeCentral).
			repo = rjeCentral
		}
		if !slices.Contains(in.repos, repo) {
			in.repos = append(in.repos, repo)
		}
		urlCred := r.credential(file, url, repo)
		has, specCred := r.specCredential(file, spec, repo)
		if has && in.specCreds == "" {
			in.specCreds = repo.ID
		}
		if in.creds == nil {
			in.creds = map[string]installCred{}
		}
		if _, ok := in.creds[repo.ID]; !ok {
			if urlCred.user != "" {
				in.creds[repo.ID] = urlCred
			} else {
				in.creds[repo.ID] = specCred
			}
		}
	}
}

// specCredential records the user and password of a repository given as
// maven.repository(url, user = ..., password = ...) (specs.bzl, before
// rules_jvm_external 7.0) or {"repo_url": url, "credentials": {"user": ...,
// "password": ...}}. rules_jvm_external passes them to coursier for the
// URL's host; credentials in the URL itself win, as they are added first.
// It reports whether the repository carries credentials at all, which the
// pin of the maven and gradle resolvers refuses (from 6.1), and what the
// install sends.
func (r *reader) specCredential(file string, spec starlark.Value, repo model.Repository) (bool, installCred) {
	has, c := r.readSpecCredential(file, spec, repo)
	if has && c.user == "" {
		c.unknown = true
	}
	return has, c
}

func (r *reader) readSpecCredential(file string, spec starlark.Value, repo model.Repository) (bool, installCred) {
	var user, password starlark.Value
	var hasUser, hasPassword bool
	switch {
	case spec.Kind == starlark.CallKind:
		user, hasUser = spec.Call.Arg("user", 1)
		password, hasPassword = spec.Call.Arg("password", 2)
	case spec.Kind == starlark.Dict:
		creds, ok := spec.Get("credentials")
		if !ok || creds.Kind == starlark.None {
			return false, installCred{}
		}
		if creds.Kind != starlark.Dict {
			if !r.skipCredentials {
				r.warn(file, creds.Line, "credentials of repository %s are not a literal dict; none are sent", repo.ID)
			}
			return true, installCred{}
		}
		user, hasUser = creds.Get("user")
		password, hasPassword = creds.Get("password")
	default:
		return false, installCred{}
	}
	if !hasUser && !hasPassword || user.Kind == starlark.None && password.Kind == starlark.None {
		return false, installCred{}
	}
	if r.skipCredentials {
		return true, installCred{}
	}
	// rules_jvm_external needs both: it fails on one alone.
	if !hasUser || !hasPassword || user.Kind == starlark.None || password.Kind == starlark.None {
		r.warn(file, spec.Line, "repository %s has a user without a password or a password without a user; no credentials are sent", repo.ID)
		return true, installCred{}
	}
	u, uUnknown := buildfiles.Text(user)
	pw, pUnknown := buildfiles.Text(password)
	if uUnknown != "" || pUnknown != "" {
		// Never the partly evaluated value: it may hold the secret.
		r.warn(file, spec.Line, "credentials of repository %s could not be evaluated; none are sent", repo.ID)
		return true, installCred{}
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
	return true, installCred{user: u, password: pw}
}

// credential records the user and password of a repository URL such as
// https://user:pass@host/path, which rules_jvm_external's coursier sends to
// that repository as written, percent escapes kept, as UTF-8 (observed
// with rules_jvm_external 6.7 on Bazel 7 and 8). The model keeps the URL
// without them.
func (r *reader) credential(file, raw string, repo model.Repository) installCred {
	user, password, u, ok := buildfiles.RawUserinfo(raw)
	if !ok || r.skipCredentials {
		return installCred{}
	}
	c := model.Credential{RepositoryID: repo.ID, Host: strings.ToLower(u.Host), Username: user, Password: password,
		Source: "the repository URL in " + buildfiles.Rel(r.root, file)}
	if !slices.ContainsFunc(r.credentials, func(have model.Credential) bool {
		return have.RepositoryID == c.RepositoryID && have.Host == c.Host && have.Username == c.Username && have.Password == c.Password
	}) {
		r.credentials = append(r.credentials, c)
	}
	return installCred{user: user, password: password}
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
// resolution may pick a later version that another module asks for, which
// lockedVersion reads. archive_override, git_override and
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
		if arg("name") == "rules_jvm_external" {
			r.rjeDep = true
			if !r.rjeOverridden {
				r.rje = arg("version")
			}
		}
	case "single_version_override":
		if arg("module_name") == "rules_jvm_external" && arg("version") != "" {
			r.rje, r.rjeOverridden = arg("version"), true
		}
	case "archive_override", "git_override", "local_path_override":
		if arg("module_name") == "rules_jvm_external" {
			r.rje, r.rjeOverridden = "", true
		}
		if c.Func == "local_path_override" && arg("module_name") != "" {
			if r.localOverrides == nil {
				r.localOverrides = map[string]string{}
			}
			r.localOverrides[arg("module_name")] = arg("path")
		}
	default:
		return false
	}
	return true
}

var (
	// rjePrefix is the folder a release archive unpacks to.
	rjePrefix = regexp.MustCompile(`^rules_jvm_external-([0-9][0-9A-Za-z.+-]*)$`)
	// rjeVersion is a version the model may carry.
	rjeVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]*$`)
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
		// The path only: a query or userinfo may hold a token, and the
		// version goes into the model.
		if parsed, err := url.Parse(u); err == nil {
			u = parsed.EscapedPath()
		} else {
			u, _, _ = strings.Cut(u, "?")
		}
		if m := rjeURL.FindStringSubmatch(u); m != nil {
			r.rje = m[1] + m[2]
			return
		}
	}
}

// resolver is the resolver jvmup follows for proxies and mirrors: the one
// every install uses, else coursier (the default) with a warning.
func (r *reader) resolver() string {
	var resolvers []string
	for _, in := range r.installs {
		if !slices.Contains(resolvers, in.resolver) {
			resolvers = append(resolvers, in.resolver)
		}
	}
	switch len(resolvers) {
	case 0:
		return "coursier"
	case 1:
		return resolvers[0]
	}
	// Each repository is looked up with the resolver of its installs
	// (agree); coursier stands for those where they differ.
	return "coursier"
}

// lockedSource matches the source.json of a module version in a lock
// file's registryFileHashes: Bazel fetches it only for the version
// resolution selects, while it fetches the MODULE.bazel of every version it
// meets (checked with Bazel 7.7.3, 8.9.0 and 9.3.3).
var lockedSource = regexp.MustCompile(`/modules/rules_jvm_external/([^/]+)/source\.json$`)

// lockedVersion takes the rules_jvm_external version that Bazel's module
// resolution selected from MODULE.bazel.lock, when it has one: the root
// module's dependency in moduleDepGraph (lock files 3 to 6, Bazel 7.0 and
// 7.1), else the version whose source.json registryFileHashes holds (from
// Bazel 7.2). Bazel 7.0 and 7.1 use moduleDepGraph only while
// moduleFileHash, the SHA-256 of MODULE.bazel, and localOverrideHashes, of
// each local_path_override module's MODULE.bazel, still match (else "no
// longer up-to-date", checked with Bazel 7.0.2 and 7.1.2); jvmup leaves an
// out-of-date graph aside, with a warning. Another module may ask for a later version than the root's
// bazel_dep, and Bazel then takes it (bazel mod graph shows it). Only a
// root with that bazel_dep uses the module: other modules pull
// rules_jvm_external in too (an empty MODULE.bazel locks 4.4.2 on Bazel
// 7.7.3 and 6.3 on 8.9.0), while a WORKSPACE build uses its own. An
// override wins; a locked version older than the root's bazel_dep is out
// of date and left aside, with a warning. A 7.2 or later lock's version
// above the root's bazel_dep is kept, with a warning, as that lock has no
// hashes to show it is current. Without a lock file, or with one jvmup
// cannot read, the root's bazel_dep stands. Bazel reads only a lock file of
// its own schema (lockFileVersion): with --lockfile_mode=error it stops at
// another, and at an out-of-date 7.0 or 7.1 graph, whatever overrides
// rules_jvm_external; every lookup then fails. For a Bazel version jvmup
// cannot tell, a lock file without lockFileVersion, or of an older schema
// than a track N.x or the latest release reads, is not used; another
// keeps its version, with a warning when it is above the root's bazel_dep
// (#118).
//
// Bazel takes lockFileVersion from the text, not the JSON: the first match
// of its regex anywhere in the file, -1 without one. It parses the JSON
// only when that is its own schema, and stops at a file it cannot parse
// then, or whose lockFileVersion is beyond Java's int range, in every mode
// in which it reads the file. With --lockfile_mode=off, Bazel 7.0, 7.1 and
// 9.3 or later do not read it, while 7.2 to 9.2 do (#129).
//
// Bazel parses the file with Gson's lenient reader (gsonJSON). With
// --incompatible_use_plus_in_repo_names, Bazel 7.3.1 to 7.7 read the schema
// after their own; 8.8, 8.9 and 9.3 take a file of their schema for another
// when it holds no JSON value or a repository its module extensions
// generate has no repoRuleId (isValidLockfile). With --noenable_bzlmod and
// a Bazel version jvmup cannot tell, --lockfile_mode=error warns instead of
// stopping: Bazel 7 and 8 do not read the file then (#145).
//
// bazel is the version Bazelisk picks; bazeliskStop, when Bazelisk runs
// none, makes it a version jvmup cannot tell.
func (r *reader) lockedVersion(file, bazel, bazeliskStop string) {
	data, err := readfile.Limit(file, 64<<20) // generated
	if err != nil {
		return
	}
	relevant := r.rjeDep && !r.rjeOverridden
	const bazelDep = "the rules_jvm_external version is the root module's bazel_dep"
	var lock struct {
		ModuleDepGraph map[string]struct {
			Version string            `json:"version"`
			Deps    map[string]string `json:"deps"`
		} `json:"moduleDepGraph"`
		RegistryFileHashes  json.RawMessage   `json:"registryFileHashes"`
		ModuleFileHash      string            `json:"moduleFileHash"`
		LocalOverrideHashes map[string]string `json:"localOverrideHashes"`
		Flags               *lockFlags        `json:"flags"`
		LockFileVersion     json.RawMessage   `json:"lockFileVersion"`
		ModuleExtensions    json.RawMessage   `json:"moduleExtensions"`
	}
	// The schema: BazelLockFileFunction reads only its own lockFileVersion;
	// with --lockfile_mode=error it stops at another.
	have, tooLarge := lockFileVersionIn(data)
	flags, mode, maybeError := currentLockFlags(r.root, bazel)
	// Bazelisk takes the fork bazelbuild to be no fork (versions.go
	// isFork).
	selector := strings.TrimPrefix(bazel, "bazelbuild/")
	want, known := lockFileVersion(selector)
	known = known && bazeliskStop == ""
	major6 := known && strings.HasPrefix(selector, "6.")
	if major, _ := bazelMajor(selector); known && want == 0 || bazeliskStop == "" && major >= 0 && major < 6 {
		// Bazel 6.0 and 6.1 have no lock file (#157), nor do Bazel 5 and
		// older (checked with Bazel 5.4.1, which does not read a broken one;
		// #171).
		if relevant {
			r.warnings = append(r.warnings, fmt.Sprintf("Bazel %s has no lock file, so MODULE.bazel.lock is not used; %s", bazel, bazelDep))
		}
		return
	}
	// Bazel 6 reads the file only with --lockfile_mode=update or error:
	// off is its default, but in 6.3.0 (RepositoryOptions from 6.2.0 to
	// 6.5.0; checked with Bazel 6.5.0; #157).
	defaultOff := false
	if !flags.ModeSet && (major6 || bazelTrack.MatchString(selector) && strings.HasPrefix(selector, "6.")) && selector != "6.3.0" {
		mode, maybeError, defaultOff = "off", "", true
	}
	// With --incompatible_use_plus_in_repo_names, Bazel 7.3.1 to 7.7 read
	// the schema after their own (#145).
	plus := flags.UsePlus && plusSchema(selector)
	if plus {
		want++
	}
	// floor is trackSchema's, for that flag too.
	floor := func() (int, bool) {
		f, ok := trackSchema(selector)
		if plus {
			f++
		}
		return f, ok
	}
	// checks is set when the Bazel release reads a lock file of its own
	// schema only when isValidLockfile passes (8.8, 8.9 and 9.3 or later).
	checks, checksKnown := checksLockfile(selector)
	checks = checks && checksKnown && bazeliskStop == ""
	// Bazel parses the file with Gson, which reads more than JSON
	// (gsonJSON); a byte order mark at the start is skipped (checked with
	// Bazel 7.7.3, 8.9.0 and 9.3.3).
	norm, null, jsonErr := gsonJSON(data)
	// Each top-level lockFileVersion Gson reads, in order.
	var versions []json.RawMessage
	var fields map[string]json.RawMessage
	var ordered []lockField
	if jsonErr == nil && !null {
		fields, ordered, versions, jsonErr = topLevel(norm)
		if jsonErr == nil {
			// Gson matches names exactly, encoding/json in any case.
			b, _ := json.Marshal(fields)
			jsonErr = json.Unmarshal(b, &lock)
		}
	}
	// broken says why Bazel cannot read the file once it parses it, "" when
	// it can: Gson fails, or a field jvmup reads is of a type Bazel cannot
	// read. Gson reads the top-level lockFileVersion as a Java int too,
	// which a nested first match leaves unchecked. invalid says why a
	// release that checks the file takes it for another schema (#145).
	broken, invalid := "", ""
	// crash names the exception at which Bazel crashes at what broken
	// names, which BazelLockFileFunction does not catch.
	crash := ""
	var registryFiles []string
	switch {
	case tooLarge != "":
		broken = "its lockFileVersion " + shortDigits(tooLarge) + " is too large for Bazel to read"
		if known && want <= 6 {
			// Integer.parseInt fails, which Bazel 6.4 to 7.1 do not catch
			// (checked with Bazel 6.5.0, 7.0.2 and 7.1.2; 7.2.1 stops; #171).
			crash = "NumberFormatException"
		}
	case errors.Is(jsonErr, errNoObject):
		broken = jsonErr.Error()
	case jsonErr != nil && norm == nil:
		broken = "it is not valid JSON (" + jsonErr.Error() + ")"
	case null && checks:
		invalid = "it holds no JSON value"
	case null:
		// Bazel 7.7.3, 8.7.0 and 9.2.0 crash then (Gson returns null);
		// 8.8.0, 8.9.0 and 9.3.3 take the file for another schema.
		broken = "it holds no JSON value"
	case jsonErr == nil && slices.ContainsFunc(versions, func(v json.RawMessage) bool { return !javaInt(v) }):
		i := slices.IndexFunc(versions, func(v json.RawMessage) bool { return !javaInt(v) })
		if kind := jsonKind(versions[i]); strings.HasPrefix(kind, "a") || kind == "null" {
			broken = "its top-level lockFileVersion is " + kind + ", which Bazel cannot read as an int"
		} else {
			broken = "its top-level lockFileVersion " + kind + " is not an int Bazel can read"
		}
	case jsonErr == nil:
		if have >= registryHashSchema {
			registryFiles, _, _ = registryHashes(lock.RegistryFileHashes)
		}
		// The release that parses the file, from 7.2, is checked (#171).
		shape, shaped := lockShapeFor(selector, have, want, known, plus)
		p := lockFileProblem(ordered, have, shape, shaped && bazeliskStop == "")
		broken, crash, invalid = p.broken, p.crash, p.invalid
		if !checks {
			invalid = ""
		}
	}
	// shown names a Bazel version jvmup cannot tell.
	shown := shownVersion(bazel, bazeliskStop)
	// lockName is how Bazel's messages name the file: "Lock file" in
	// Bazel 6 (checked with Bazel 6.5.0).
	lockName := "MODULE.bazel.lock"
	if major6 {
		lockName = "Lock file"
	}
	off := mode == "off" && maybeError == ""
	// reads says whether Bazel reads the file at all; readsKnown is false
	// when jvmup cannot tell. skipped names the flag with which it does
	// not, and whoReads the releases that read it all the same.
	reads, readsKnown := true, true
	skipped, whoReads := "--lockfile_mode=off", "With --lockfile_mode=off, Bazel 7.2 to 9.2 still read it"
	if off {
		reads, readsKnown = offReads(selector)
	}
	if defaultOff {
		skipped = "--lockfile_mode=off (the default of Bazel " + bazel + ")"
	}
	if flags.noBzlmod() {
		r2, k2 := bzlmodOffReads(selector)
		switch {
		case k2 && !r2:
			reads, readsKnown, skipped = false, true, "--noenable_bzlmod"
		case readsKnown && !reads:
		case !k2:
			readsKnown = false
		}
		whoReads = "With --noenable_bzlmod, Bazel 9.0 and later still read it"
		if off {
			whoReads = "With --lockfile_mode=off and --noenable_bzlmod, Bazel 9.0 to 9.2 still read it"
		}
	}
	if (off || flags.noBzlmod()) && bazeliskStop != "" {
		readsKnown = false
	}
	// The suffix of Bazel's message: from 7.2 it names a merge conflict.
	hint := " Try deleting it and rerun the build."
	if (!known || want > 6) && mergeConflict.Match(data) {
		hint = " This looks like a merge conflict. See https://bazel.build/external/lockfile#merge-conflicts for advice."
	}
	brokenStop := "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: " + broken + "." + hint
	switch {
	case null:
		// Gson returns null for the file, which BazelLockFileFunction
		// returns as its value (checked with Bazel 7.0.2, 7.1.2, 7.7.3, 8.7.0
		// and 9.2.0; #157).
		brokenStop = "Bazel stops: it crashes at a MODULE.bazel.lock that holds no JSON value " +
			"(IllegalStateException: Evaluation of SkyKey failed and no dependencies were requested)"
	case crash != "":
		brokenStop = "Bazel stops: it crashes at a MODULE.bazel.lock whose " + strings.TrimPrefix(broken, "its ") + " (" + crash + ")"
	}
	// mayParse is set when a Bazel version jvmup cannot tell may parse the
	// file: one with a lockFileVersion, of no older schema than the newest
	// release of a track reads.
	mayParse := have != -1
	if floor, ok := floor(); ok && bazeliskStop == "" && have < floor {
		mayParse = false
	}
	// fallback names the version jvmup takes instead, for a root that
	// depends on rules_jvm_external; these warnings are shown for any
	// root, as Bazel may stop.
	fallback := ""
	if relevant {
		fallback = "; " + bazelDep
	}
	notKnown := fmt.Sprintf("the exact Bazel version is not known (%s), so jvmup cannot tell whether Bazel stops: set an exact version in .bazelversion or USE_BAZEL_VERSION", shown)
	// unparsed names, in a stop for a Bazel version jvmup cannot tell, a
	// file Bazel may stop at in its own schema too.
	unparsed := ""
	if broken != "" && mayParse {
		unparsed = ", or one it cannot parse,"
	}
	const update = " Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	// With --noenable_bzlmod and a Bazel version jvmup cannot tell, Bazel 7
	// and 8 do not read the file, while 9.0 and later stop at one of
	// another schema with --lockfile_mode=error: jvmup warns and does not
	// stop (#145).
	noBzlmodUnknown := !readsKnown && flags.noBzlmod() && (mode == "error" || bazeliskStop != "" && maybeError != "")
	if noBzlmodUnknown {
		why := "with --lockfile_mode=error"
		if mode != "error" {
			why = "if run with --lockfile_mode=error (" + maybeError + ")"
		}
		r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock: %s, Bazel 9.0 and later stop at one of another schema%s while with --noenable_bzlmod "+
			"Bazel 7 and 8 do not read it; %s", why, cmp.Or(unparsed, ","), notKnown))
	}
	switch {
	case readsKnown && !reads:
		// This Bazel neither reads nor writes the file.
		if relevant {
			r.warnings = append(r.warnings, skipped+": MODULE.bazel.lock is not used; "+bazelDep)
		}
		return
	case known && want == 1:
		// Bazel 6.2 and 6.3 parse the file whatever its lockFileVersion
		// (BazelLockFileFunction in 6.2.0 and 6.3.0; #157).
		r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock: Bazel %s reads it whatever its schema, which jvmup does not model, so jvmup cannot tell whether Bazel stops at it%s", bazel, fallback))
		return
	case tooLarge != "" && readsKnown:
		// Every Bazel that reads the file stops at it: Integer.parseInt
		// fails, which Bazel 6.4 to 7.1 do not catch, and crash.
		r.stop = brokenStop
		return
	case known && have == want && broken != "":
		r.stop = brokenStop
		return
	case (off || !readsKnown) && broken != "" && !known && (tooLarge != "" || mayParse):
		// A Bazel version jvmup cannot tell may be one that reads the file.
		when := ", and stop"
		if tooLarge == "" {
			when = fmt.Sprintf(", and stop when its schema (lockFileVersion %d) is theirs", have)
		}
		r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock cannot be parsed: %s. %s%s; %s%s",
			broken, whoReads, when, notKnown, fallback))
		return
	case off:
		if !relevant {
			return
		}
		if (known && have == want || !known && mayParse) && invalid == "" && broken == "" {
			// They check registry files against its registryFileHashes, as
			// with update (RegistryFactoryImpl; checked with Bazel 7.7.3 and
			// 8.9.0: a wrong hash stops them, not 9.3.3), but never update
			// it (#145).
			r.warnings = append(r.warnings, "--lockfile_mode=off: Bazel checks registry files against MODULE.bazel.lock but never updates it, "+
				"so jvmup does not take the rules_jvm_external version it records; "+bazelDep)
		} else {
			r.warnings = append(r.warnings, "--lockfile_mode=off: MODULE.bazel.lock is not used; "+bazelDep)
		}
		return
	case !noBzlmodUnknown && bazeliskStop != "" && (mode == "error" || maybeError != ""):
		// Shown only by a model checked once Bazelisk no longer stops
		// (#106).
		why := "with --lockfile_mode=error Bazel stops"
		if mode != "error" {
			why = "Bazel may run with --lockfile_mode=error (" + maybeError + ") and stop"
		}
		r.stop = "jvmup stops: " + why + " at a MODULE.bazel.lock of another schema" + cmp.Or(unparsed, ",") + " and the Bazel version was not known " +
			"when the model was exported (" + bazeliskStop + "); export it again"
		return
	case !noBzlmodUnknown && !known && mode == "error":
		r.stop = fmt.Sprintf("jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema%s and the exact Bazel version is not known (%s); "+
			"set an exact version in .bazelversion or USE_BAZEL_VERSION", cmp.Or(unparsed, ","), shown)
		return
	case known && (have != want || invalid != "") && mode == "error":
		if want <= 6 {
			// BazelLockFileValue.getModuleAndFlagsDiff in 6.4 to 7.1.
			r.stop = "Bazel stops: " + lockName + " is no longer up-to-date because: the version of the lockfile is not compatible with the current Bazel." + update
		} else {
			r.stop = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel." + update
		}
		return
	case known && have != want:
		if relevant {
			r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock is not of the schema Bazel %s reads (lockFileVersion %d, not %d), so Bazel does not use it; "+
				"the rules_jvm_external version is the root module's bazel_dep", bazel, have, want))
		}
		return
	case known && invalid != "":
		// isValidLockfile in Bazel 8.8, 8.9 and 9.3 (checked with 8.8.0,
		// 8.9.0 and 9.3.3; #145).
		if relevant {
			r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock is not one Bazel %s uses (%s), so Bazel does not use it; %s", bazel, invalid, bazelDep))
		}
		return
	case !known && have == -1:
		// No Bazel reads a lock file without its lockFileVersion, which
		// BazelLockFileFunction takes to be -1 (#118).
		if relevant {
			r.warnings = append(r.warnings, "MODULE.bazel.lock has no lockFileVersion, so Bazel does not use it; the rules_jvm_external version is the root module's bazel_dep")
		}
		return
	case !known && bazeliskStop == "":
		// Bazelisk's track N.x (or N.*) runs the newest release of Bazel
		// N, which reads no older schema than the newest that jvmup knows
		// in that track, and latest (or no version) the latest release
		// (#118).
		if floor, ok := floor(); ok && (have < floor || invalid != "") {
			if relevant {
				named := "Bazel " + bazel
				if bazel == "" {
					named = "the latest Bazel, as no version is set,"
				}
				if invalid != "" {
					r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock is not one %s uses (%s), so Bazel does not use it; %s", named, invalid, bazelDep))
				} else {
					r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock is not of the schema %s reads (lockFileVersion %d, not %d or later), so Bazel does not use it; "+
						"the rules_jvm_external version is the root module's bazel_dep", named, have, floor))
				}
			}
			return
		}
	}
	if broken != "" {
		// A Bazel version jvmup cannot tell parses the file when its
		// schema is the one that Bazel reads.
		r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock cannot be parsed: %s. Bazel stops at it when its schema (lockFileVersion %d) is the one Bazel reads; %s%s",
			broken, have, notKnown, fallback))
		return
	}
	if jsonErr != nil {
		if relevant {
			r.warnings = append(r.warnings, "MODULE.bazel.lock cannot be read; "+bazelDep)
		}
		return
	}
	var locked []string
	for _, key := range lock.ModuleDepGraph["<root>"].Deps {
		if v, ok := strings.CutPrefix(key, "rules_jvm_external@"); ok && v != "_" {
			locked = append(locked, v)
		}
	}
	// The graph's freshness first: one from before the root's first
	// rules_jvm_external dependency has no entry for it.
	if _, legacy := lock.ModuleDepGraph["<root>"]; legacy {
		why := r.staleGraph(filepath.Dir(file), lock.ModuleFileHash, lock.LocalOverrideHashes)
		if why == "" && lock.Flags != nil {
			why = lock.Flags.diff(flags)
		}
		if why != "" && mode == "error" && !noBzlmodUnknown {
			// BazelDepGraphFunction in 7.0 and 7.1.
			r.stop = "Bazel stops: " + lockName + " is no longer up-to-date because: " + why +
				". Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
			return
		}
		if why != "" {
			if relevant {
				r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock is out of date (%s); the rules_jvm_external version is the root module's bazel_dep", why))
			}
			return
		}
	}
	if !relevant {
		return
	}
	fromSources := len(locked) == 0
	if fromSources {
		for _, key := range registryFiles {
			if m := lockedSource.FindStringSubmatch(key); m != nil && !slices.Contains(locked, m[1]) {
				locked = append(locked, m[1])
			}
		}
	}
	if len(locked) == 0 {
		return
	}
	// With multiple_version_override several versions are selected; the
	// root's dependency gets the lowest one not below its own.
	slices.SortFunc(locked, version.Compare)
	pick := locked[len(locked)-1]
	for _, v := range locked {
		if version.Compare(v, r.rje) >= 0 {
			pick = v
			break
		}
	}
	if version.Compare(pick, r.rje) < 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("MODULE.bazel.lock selects rules_jvm_external %s, older than the bazel_dep's %s: it is out of date, so jvmup takes %s", pick, r.rje, r.rje))
		return
	}
	if (fromSources || !known) && version.Compare(pick, r.rje) > 0 {
		w := fmt.Sprintf("rules_jvm_external %s comes from MODULE.bazel.lock, above the root module's bazel_dep %s", pick, r.rje)
		if fromSources {
			// A 7.2 or later lock records no module hashes: jvmup cannot
			// tell a raise from another module from a stale selection.
			w += ": another module may ask for it, or the lock may predate a MODULE.bazel change; `bazel mod deps` refreshes the lock file after MODULE.bazel changes"
		}
		if !known {
			// Nor whether Bazel reads the lock file's schema; it keeps
			// the lock file's version (#118).
			w += fmt.Sprintf("; the exact Bazel version is not known (%s), so jvmup cannot tell whether Bazel reads this lock file's schema (lockFileVersion %d): "+
				"set an exact version in .bazelversion or USE_BAZEL_VERSION", shown, have)
		}
		r.warnings = append(r.warnings, w)
	}
	r.rje = pick
}

// lockFileVersions is BazelLockFileValue.LOCK_FILE_VERSION of each Bazel
// release series from 6.0 to 9.3 (the same in every release of a series);
// 0 for 6.0 and 6.1, which have no lock file.
var lockFileVersions = map[string]int{
	"6.0": 0, "6.1": 0, "6.2": 1, "6.3": 1, "6.4": 3, "6.5": 3, "6.6": 3,
	"7.0": 3, "7.1": 6, "7.2": 11, "7.3": 11, "7.4": 11, "7.5": 13, "7.6": 13, "7.7": 13,
	"8.0": 16, "8.1": 18, "8.2": 18, "8.3": 18, "8.4": 18, "8.5": 24, "8.6": 24, "8.7": 24, "8.8": 28, "8.9": 28,
	"9.0": 26, "9.1": 26, "9.2": 28, "9.3": 28,
}

// lockFileVersionPattern is BazelLockFileFunction's LOCKFILE_VERSION_PATTERN
// in 7.0 to 9.3, "lockFileVersion":\s*(\d+), with Java's \s written out
// (it matches \x0B too, Go's does not).
var lockFileVersionPattern = regexp.MustCompile(`"lockFileVersion":[ \t\n\x0B\f\r]*([0-9]+)`)

// lockFileVersionIn is the lockFileVersion Bazel finds in a lock file's
// text: the first match of its pattern anywhere, nested or in a string
// too, -1 without one. tooLarge holds the digits when they are beyond
// Java's int range, at which Integer.parseInt fails.
func lockFileVersionIn(data []byte) (have int, tooLarge string) {
	m := lockFileVersionPattern.FindSubmatch(data)
	if m == nil {
		return -1, ""
	}
	n, err := strconv.ParseInt(string(m[1]), 10, 32)
	if err != nil {
		return -1, string(m[1])
	}
	return int(n), ""
}

// mergeConflict matches the markers of a merge conflict at the start of a
// line (Bazel's POSSIBLE_MERGE_CONFLICT_PATTERN, which it looks for in
// Gson's error).
var mergeConflict = regexp.MustCompile(`(?m)^(<<<<<<<|=======|\|\|\|\|\|\|\||>>>>>>>)`)

// offReads says whether the Bazel version v reads MODULE.bazel.lock with
// --lockfile_mode=off; ok is false when jvmup cannot tell. Bazel 7.0 and
// 7.1 do not (BazelDepGraphFunction), 9.3 and later neither
// (BazelLockFileFunction), while 7.2 to 9.2 read it, and stop at one they
// cannot parse (checked with Bazel 7.0.2, 7.1.2, 7.2.1, 7.7.3, 8.9.0, 9.2.0
// and 9.3.3). A track N.x or N.* is its newest release, latest, and no
// version, the latest release (#129).
func offReads(v string) (reads, ok bool) {
	if v == "" || v == "latest" {
		return false, true
	}
	if m := bazelTrack.FindStringSubmatch(v); m != nil {
		switch atoi(m[1]) {
		case 7, 8:
			return true, true
		case 6, 9:
			return false, true
		}
		return false, false
	}
	m := exactBazelVersion.FindStringSubmatch(v)
	if m == nil {
		return false, false
	}
	if _, known := lockFileVersions[m[1]]; !known {
		return false, false
	}
	major, minor, _ := strings.Cut(m[1], ".")
	switch atoi(major) {
	case 6:
		// BazelDepGraphFunction from 6.2.0 to 6.5.0.
		return false, true
	case 7:
		return atoi(minor) >= 2, true
	case 8:
		return true, true
	}
	return atoi(minor) <= 2, true
}

// bzlmodOff decides whether to skip MODULE.bazel: with --noenable_bzlmod in
// the .bazelrc files Bazel 7 and 8 do not read it, while 9.0 and later
// take the option and read it all the same (checked with Bazel 7.7.3,
// 8.9.0, 9.0.0 and 9.3.3: bazel query with a MODULE.bazel that names a
// module no registry has). Bazel 6 reads it only with --enable_bzlmod (or
// --experimental_enable_bzlmod), off by default (checked with Bazel
// 6.5.0; BuildLanguageOptions from 6.0.0 to 6.6.0; #157), Bazel 5 only
// with --experimental_enable_bzlmod, and Bazel 4 never (checked with
// Bazel 4.2.4 and 5.4.1; an option a version does not know counts for
// nothing, as Bazel stops at it: optionStop; #171). With WORKSPACE turned
// off too (--enable_workspace, true by default in Bazel 7.1 to 7.7 and
// false from 8.0), Bazel 7.1 to 8 stop: stop says so (checked with 7.3.0,
// 7.7.3 and 8.9.0). For a Bazel version jvmup cannot tell, it reads
// MODULE.bazel and warns (#145). why says why it skips MODULE.bazel.
func (r *reader) bzlmodOff(bazel, bazeliskStop string) (skip bool, stop, why string) {
	flags, _, _ := currentLockFlags(r.root, bazel)
	fi, err := os.Stat(filepath.Join(r.root, "MODULE.bazel"))
	hasModule := err == nil && fi.Mode().IsRegular()
	selector := strings.TrimPrefix(bazel, "bazelbuild/")
	major, minor := bazelMajor(selector)
	if !flags.noBzlmod() {
		if major < 0 || major > 6 || bazeliskStop != "" || flags.Bzlmod != nil {
			return false, "", ""
		}
		// Bazel 5 knows only --experimental_enable_bzlmod, and Bazel 4 and
		// older neither (checked with Bazel 4.2.4 and 5.4.1; #171).
		switch {
		case major < 5:
			why = fmt.Sprintf("Bazel %s does not read MODULE.bazel", redact.URL(bazel))
		case major == 5:
			why = fmt.Sprintf("Bazel %s does not read MODULE.bazel without --experimental_enable_bzlmod", redact.URL(bazel))
		default:
			why = fmt.Sprintf("Bazel %s does not read MODULE.bazel without --enable_bzlmod", redact.URL(bazel))
		}
		if hasModule {
			r.warnings = append(r.warnings, why+", so its maven.install and maven.artifact tags are not checked")
		}
		// Bazel 6 and older always read WORKSPACE.
		return true, "", why
	}
	reads, ok := bzlmodOffReads(selector)
	if major >= 0 && major <= 6 {
		// Bzlmod is off by default there, so a version of a series jvmup
		// does not know (6.7.0, 5.4.1) does not read it either.
		reads, ok = false, true
	}
	switch {
	case !ok || bazeliskStop != "":
		if hasModule {
			r.warnings = append(r.warnings, fmt.Sprintf("--noenable_bzlmod: the exact Bazel version is not known (%s), so jvmup cannot tell whether Bazel reads MODULE.bazel "+
				"(Bazel 6 to 8 do not, 9.0 and later do); jvmup reads it: set an exact version in .bazelversion or USE_BAZEL_VERSION", shownVersion(bazel, bazeliskStop)))
		}
		return false, "", ""
	case reads:
		return false, "", ""
	}
	why = fmt.Sprintf("with --noenable_bzlmod Bazel %s does not read MODULE.bazel", redact.URL(bazel))
	if hasModule {
		r.warnings = append(r.warnings, fmt.Sprintf("--noenable_bzlmod: Bazel %s does not read MODULE.bazel, so its maven.install and maven.artifact tags are not checked", redact.URL(bazel)))
	}
	// Bazel 7.0 and older have no --enable_workspace.
	workspace := major <= 7
	if flags.Workspace != nil && major >= 7 && (major != 7 || minor != 0) {
		workspace = *flags.Workspace
	}
	switch {
	case workspace:
		return true, "", why
	case major == 7:
		return true, "Bazel stops: error loading package 'external': Package 'external' contains errors (--enable_bzlmod and --enable_workspace are both off)", why
	}
	return true, "Bazel stops: Error computing the main repository mapping: error loading package 'external': " +
		"Both --enable_bzlmod and --enable_workspace are disabled, but one of them must be enabled to fetch external dependencies.", why
}

// workspaceRead says whether Bazel reads the WORKSPACE files; why says why
// it does not, or, when jvmup cannot tell the Bazel version and reads
// them, why it may not. Bazel 7.0 and older always read them, 7.1 to 7.7
// unless --noenable_workspace, 8 only with --enable_workspace, and 9
// never: it takes the option and ignores it (checked with bazel query and
// a WORKSPACE that fails, Bazel 6.5.0, 7.0.2, 7.1.2, 7.7.3, 8.0.0, 8.9.0,
// 9.0.0 and 9.3.3; #157). A track N.x or N.* is its newest release, latest
// and no version the latest release, and a major version jvmup does not
// know yet is taken as 9.
func (r *reader) workspaceRead(bazel, bazeliskStop string) (read bool, why string) {
	flags, _, _ := currentLockFlags(r.root, bazel)
	selector := strings.TrimPrefix(bazel, "bazelbuild/")
	major, minor := bazelMajor(selector)
	named := "Bazel " + redact.URL(bazel)
	if selector == "" || selector == "latest" {
		major, minor = latestMajor(), -1
		named = "the latest Bazel, as no version is set,"
		if bazel != "" {
			named = "the latest Bazel"
		}
	}
	if bazeliskStop != "" || major < 0 {
		return true, fmt.Sprintf("the exact Bazel version is not known (%s), so jvmup cannot tell whether Bazel reads it "+
			"(Bazel 8 only with --enable_workspace, 9 and later not at all); jvmup reads it: set an exact version in .bazelversion or USE_BAZEL_VERSION", shownVersion(bazel, bazeliskStop))
	}
	switch {
	case major <= 6 || major == 7 && minor == 0:
		return true, ""
	case major >= 9 && (selector == "" || selector == "latest"):
		return false, named + " does not read WORKSPACE files (set an older version in .bazelversion or USE_BAZEL_VERSION for them)"
	case major >= 9:
		return false, named + " does not read WORKSPACE files"
	}
	on := major == 7
	if flags.Workspace != nil {
		on = *flags.Workspace
	}
	switch {
	case on:
		return true, ""
	case major == 7:
		return false, named + " does not read WORKSPACE files with --noenable_workspace"
	}
	return false, named + " reads WORKSPACE files only with --enable_workspace"
}

// optionStop is Bazel's stop at the first option of the .bazelrc files
// that jvmup reads (parseLockFlags) and the Bazel version does not know
// (unknownOption), "" when it does not stop or jvmup cannot tell the
// version.
func (r *reader) optionStop(bazel, bazeliskStop string) string {
	if bazeliskStop != "" {
		return ""
	}
	home, _ := os.UserHomeDir()
	args, _, _ := metadata.BazelOptions(r.root, home)
	for _, a := range args {
		if unknownOption(a, bazel) {
			// Bazel stops whatever the value is, so it may be no URL that
			// redact.URL knows ("https:/user:password@host/", no scheme,
			// "module=https://..." with a space): all before its last @
			// may be user information.
			if name, value, ok := strings.Cut(a, "="); ok {
				if i := strings.LastIndexByte(value, '@'); i >= 0 {
					value = "***" + value[i:]
				}
				a = name + "=" + redact.URL(value)
			} else {
				a = redact.URL(a)
			}
			return "Bazel stops: " + a + " :: Unrecognized option: " + a
		}
	}
	return ""
}

// bazelOptionSince is the first Bazel release that knows each option
// jvmup reads from the .bazelrc files (parseLockFlags); an older one stops
// at it, "Unrecognized option", whatever its value, and later ones keep
// them all, some as options that do nothing (BuildLanguageOptions,
// RepositoryOptions and BazelRulesModule, read at 4.2.4, 5.0.0 to 5.4.1,
// 6.0.0 to 6.5.0, 7.0.0 to 7.4.0, 7.7.3, 8.0.0, 8.9.0, 9.0.0 and 9.3.3;
// checked with Bazel 4.2.4, 5.4.1, 6.0.0, 6.1.2, 6.2.0, 7.0.2, 7.2.1 and
// 7.3.0, each option in a common line, --enable_bzlmod in a build line
// too; #157, #171).
var bazelOptionSince = map[string][2]int{
	"experimental_enable_bzlmod": {5, 0}, "registry": {5, 0}, "check_direct_dependencies": {5, 0}, "ignore_dev_dependency": {5, 0},
	"enable_bzlmod": {6, 0}, "override_module": {6, 0}, "allow_yanked_versions": {6, 0}, "check_bazel_compatibility": {6, 0},
	"lockfile_mode": {6, 2}, "enable_workspace": {7, 1}, "incompatible_use_plus_in_repo_names": {7, 3},
}

// bazelBoolOptions are the options of bazelOptionSince that take --noname.
var bazelBoolOptions = []string{"experimental_enable_bzlmod", "enable_bzlmod", "ignore_dev_dependency", "enable_workspace", "incompatible_use_plus_in_repo_names"}

// unknownOption says whether the Bazel version v does not know the
// option a, one of bazelOptionSince; false when jvmup cannot tell the
// version. A track N.x or N.* is its newest release, which knows them
// all from 6 on.
func unknownOption(a, v string) bool {
	name, ok := strings.CutPrefix(a, "--")
	if !ok {
		return false
	}
	name, _, _ = strings.Cut(name, "=")
	if rest, no := strings.CutPrefix(name, "no"); no && slices.Contains(bazelBoolOptions, rest) {
		name = rest
	}
	since, ok := bazelOptionSince[name]
	if !ok {
		return false
	}
	major, minor := bazelMajor(strings.TrimPrefix(v, "bazelbuild/"))
	switch {
	case major < 0:
		return false
	case minor < 0:
		return major < since[0]
	}
	return major < since[0] || major == since[0] && minor < since[1]
}

// latestMajor is the newest Bazel major version jvmup knows.
func latestMajor() int {
	latest := 0
	for series := range lockFileVersions {
		major, _, _ := strings.Cut(series, ".")
		latest = max(latest, atoi(major))
	}
	return latest
}

// bazelMajor is the major and minor version of an exact Bazel version or
// a track, -1 for what it does not know (a track's minor).
func bazelMajor(v string) (major, minor int) {
	if m := bazelTrack.FindStringSubmatch(v); m != nil {
		return atoi(m[1]), -1
	}
	if m := exactBazelVersion.FindStringSubmatch(v); m != nil {
		a, b, _ := strings.Cut(m[1], ".")
		return atoi(a), atoi(b)
	}
	return -1, -1
}

// shownVersion names, in a message, a Bazel version jvmup cannot tell.
func shownVersion(bazel, bazeliskStop string) string {
	if bazeliskStop != "" {
		return "Bazelisk stops"
	}
	// A selector with user information and no scheme
	// (user:password@fork/8.9.0) keeps none of it.
	v := redact.URL(bazel)
	head, _, _ := strings.Cut(v, "/")
	if at := strings.LastIndex(head, "@"); at >= 0 {
		v = v[at+1:]
	}
	return cmp.Or(v, "none set")
}

// bzlmodOffReads says whether the Bazel version v reads MODULE.bazel.lock
// with --noenable_bzlmod; ok is false when jvmup cannot tell. Bazel 7 and
// 8 do not, while 9.0 and later, which dropped WORKSPACE, do (checked with
// Bazel 7.1.2, 7.7.3, 8.9.0, 9.0.0 and 9.3.3: bazel query with a lock file
// it cannot parse, also with --lockfile_mode=error).
func bzlmodOffReads(v string) (reads, ok bool) {
	if v == "" || v == "latest" {
		return true, true
	}
	major := ""
	if m := bazelTrack.FindStringSubmatch(v); m != nil {
		major = m[1]
	} else if m := exactBazelVersion.FindStringSubmatch(v); m != nil {
		if _, known := lockFileVersions[m[1]]; !known {
			return false, false
		}
		major, _, _ = strings.Cut(m[1], ".")
	}
	switch atoi(major) {
	case 6, 7, 8:
		return false, true
	case 9:
		return true, true
	}
	return false, false
}

// plusSchema says whether the Bazel version v reads the schema after its
// own with --incompatible_use_plus_in_repo_names: 7.3.1 to 7.7, and the
// track 7.x or 7.*, their newest (BazelLockFileFunction, read at 7.3.0,
// 7.3.1, 7.4.0, 7.7.3 and 8.0.0; checked with Bazel 7.3.0, 7.3.1, 7.7.3 and
// 8.9.0; #145).
func plusSchema(v string) bool {
	if m := bazelTrack.FindStringSubmatch(v); m != nil {
		return m[1] == "7"
	}
	m := exactBazelVersion.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	if _, known := lockFileVersions[m[1]]; !known {
		return false
	}
	switch m[1] {
	case "7.3":
		return atoi(m[2]) >= 1
	case "7.4", "7.5", "7.6", "7.7":
		return true
	}
	return false
}

// checksLockfile says whether the Bazel version v reads a lock file of its
// own schema only when BazelLockFileFunction.isValidLockfile passes: every
// repository a module extension generates has a repoRuleId, and Gson read
// a value (8.8, 8.9 and 9.3 or later; not 8.7, 9.0 to 9.2; read at those
// tags, checked with Bazel 8.8.0, 8.9.0, 9.2.0 and 9.3.3; #145). ok is
// false when jvmup cannot tell; a track is its newest release, latest, and
// no version, the latest release.
func checksLockfile(v string) (checks, ok bool) {
	if v == "" || v == "latest" {
		return true, true
	}
	if m := bazelTrack.FindStringSubmatch(v); m != nil {
		switch m[1] {
		case "6", "7":
			return false, true
		case "8", "9":
			return true, true
		}
		return false, false
	}
	m := exactBazelVersion.FindStringSubmatch(v)
	if m == nil {
		return false, false
	}
	if _, known := lockFileVersions[m[1]]; !known {
		return false, false
	}
	switch m[1] {
	case "8.8", "8.9", "9.3":
		return true, true
	}
	return false, true
}

// registryHashSchema is the first lock file schema with registryFileHashes
// (Bazel 7.2); Bazel 7.0 and 7.1 skip the field (checked with Bazel 7.1.2,
// a version 6 lock file holding "aa" and null there; #157).
const registryHashSchema = 11

// sha256Hex is a checksum Bazel takes in registryFileHashes: Checksum.fromString
// with KeyType.SHA256, \p{XDigit}{64}.
var sha256Hex = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// notFound is the value registryFileHashes holds for a file the registry
// does not have (GsonTypeAdapterUtil's NOT_FOUND_MARKER).
const notFound = "not found"

// registryHashes reads registryFileHashes as Bazel does, and returns the
// URLs of the files it found. problem says why Bazel cannot read it, ""
// when it can, Gson reading each entry's value before it checks the URL:
// a value that is no string, such as null, a URL named twice ("duplicate
// key"; checked with Bazel 7.7.3, 8.9.0 and 9.3.3; #145), or a string or
// number that is neither 64 hexadecimal digits, in any case, nor "not
// found", at which Bazel crashes (crash; JsonParseException, which
// BazelLockFileFunction does not catch; checked with Bazel 7.7.3, 8.0.0,
// 8.9.0 and 9.3.3, also with --lockfile_mode=off on 7.7.3; #157). A file
// "not found" is no URL: a source.json the registry lacks stops Bazel
// (IndexRegistry.getRepoSpec), so its version was not selected.
func registryHashes(raw json.RawMessage) (urls []string, problem string, crash bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, "its registryFileHashes is not an object", false
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, "", false
		}
		url, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, "", false
		}
		// Gson's nextString takes a number as its text.
		hash := string(v)
		switch v[0] {
		case 'n', 't', 'f', '{', '[':
			return nil, "its registryFileHashes holds " + jsonKind(v) + " for " + redact.URL(url) + ", not a string", false
		case '"':
			_ = json.Unmarshal(v, &hash)
		}
		if hash != notFound && !sha256Hex.MatchString(hash) {
			return nil, "its registryFileHashes holds a value for " + redact.URL(url) + " that is no SHA-256 checksum", true
		}
		if seen[url] {
			return nil, "its registryFileHashes names " + redact.URL(url) + " twice", false
		}
		seen[url] = true
		if hash != notFound {
			urls = append(urls, url)
		}
	}
	return urls, "", false
}

// topLevel reads the top-level object of the strict JSON norm: its
// fields that jvmup reads, by their exact names (the last of a name wins,
// as in Gson's adapters), the same in the order written (ordered), and
// each lockFileVersion in order, which Gson reads one by one.
func topLevel(norm []byte) (fields map[string]json.RawMessage, ordered []lockField, versions []json.RawMessage, err error) {
	dec := json.NewDecoder(bytes.NewReader(norm))
	if _, err := dec.Token(); err != nil {
		return nil, nil, nil, err
	}
	fields = map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, nil, err
		}
		name, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, nil, err
		}
		switch name {
		case "lockFileVersion":
			versions = append(versions, v)
		case "moduleDepGraph", "registryFileHashes", "moduleFileHash", "localOverrideHashes", "flags", "moduleExtensions",
			"selectedYankedVersions", "facts", "factsVersions":
		default:
			continue
		}
		fields[name] = v
		ordered = append(ordered, lockField{name, v})
	}
	return fields, ordered, versions, nil
}

// jsonKind names a JSON value in a message: a number as it is, other
// values by their kind, which keeps a string's text, which may hold a
// secret, out.
func jsonKind(v json.RawMessage) string {
	switch {
	case len(v) == 0:
		return "no value"
	case v[0] == '"':
		return "a string"
	case v[0] == '{':
		return "an object"
	case v[0] == '[':
		return "an array"
	case v[0] == 't' || v[0] == 'f':
		return "a boolean"
	case v[0] == 'n':
		return "null"
	}
	return shortDigits(string(v))
}

// shortDigits keeps a number from the lock file short in a message.
func shortDigits(s string) string {
	if len(s) > 24 {
		return s[:24] + "..."
	}
	return s
}

var exactBazelVersion = regexp.MustCompile(`^(\d+\.\d+)\.(\d+)$`)

// bazelTrack matches Bazelisk 1.31.0's track selectors, N.x and N.* (its
// versions.go trackPattern): the newest release of Bazel N, N.* also a
// release candidate.
var bazelTrack = regexp.MustCompile(`^(\d+)\.[x*]$`)

// trackSchema is the newest lock file schema jvmup knows in the track
// selector v, which the newest release of the track reads or a later one
// (the schema of each track grows with its releases); ok is false when v
// is no track, or one jvmup knows no release of. latest, and no version,
// are the latest release (Bazelisk 1.31.0), of the newest track jvmup
// knows or a later one, cut from Bazel's main line after it, whose schema
// only grows.
func trackSchema(v string) (floor int, ok bool) {
	var track int
	if v == "" || v == "latest" {
		for series := range lockFileVersions {
			major, _, _ := strings.Cut(series, ".")
			track = max(track, atoi(major))
		}
	} else if m := bazelTrack.FindStringSubmatch(v); m != nil {
		track = atoi(m[1])
	} else {
		return 0, false
	}
	for series, schema := range lockFileVersions {
		if major, _, _ := strings.Cut(series, "."); atoi(major) == track && (!ok || schema > floor) {
			floor, ok = schema, true
		}
	}
	return floor, ok
}

// atoi is the number s, -1 when it is none.
func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// lockFileVersion is the lock file schema the Bazel release v reads; known
// is false for anything but an exact release jvmup has the schema of.
func lockFileVersion(v string) (want int, known bool) {
	m := exactBazelVersion.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	want, known = lockFileVersions[m[1]]
	return want, known
}

// lockFlags are the resolution flags a Bazel 7.0 or 7.1 lock file records
// (BzlmodFlagsAndEnvVars): Bazel resolves again when one differs.
type lockFlags struct {
	CmdRegistries               []string          `json:"cmdRegistries"`
	CmdModuleOverrides          map[string]string `json:"cmdModuleOverrides"`
	AllowedYankedVersions       []string          `json:"allowedYankedVersions"`
	EnvVarAllowedYankedVersions string            `json:"envVarAllowedYankedVersions"`
	IgnoreDevDependency         bool              `json:"ignoreDevDependency"`
	DirectDependenciesMode      string            `json:"directDependenciesMode"`
	CompatibilityMode           string            `json:"compatibilityMode"`
	// Bzlmod is set by --enable_bzlmod, which no lock file records, and
	// Workspace by --enable_workspace (nil when no option sets them);
	// UsePlus by --incompatible_use_plus_in_repo_names. ModeSet says
	// whether an option sets --lockfile_mode.
	Bzlmod    *bool `json:"-"`
	UsePlus   bool  `json:"-"`
	Workspace *bool `json:"-"`
	ModeSet   bool  `json:"-"`
}

// currentLockFlags are the resolution flags of a build of root, from its
// .bazelrc files and BZLMOD_ALLOW_YANKED_VERSIONS (Bazel's defaults
// otherwise; command-line flags are not seen).
//
// mode is the last --lockfile_mode ("update" by default). When Bazelisk
// runs no Bazel, of a version jvmup cannot tell, maybeError says why
// another Bazel may still run with --lockfile_mode=error ("" when none
// may, or mode is error; #106). An option the Bazel version bazel does
// not know, at which it stops (optionStop), counts for nothing (#171).
func currentLockFlags(root, bazel string) (f lockFlags, mode, maybeError string) {
	home, _ := os.UserHomeDir()
	args, latest, uncertain := metadata.BazelOptions(root, home)
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return unknownOption(a, bazel) })
	f, mode = parseLockFlags(args)
	if latest == nil || mode == "error" {
		return f, mode, ""
	}
	if _, m := parseLockFlags(latest); m == "error" {
		return f, mode, "the latest Bazel reads --lockfile_mode=error in the BAZELRC files"
	}
	if uncertain != "" {
		return f, mode, "the .bazelrc files may give it: " + uncertain
	}
	return f, mode, ""
}

// parseLockFlags reads the resolution flags and the last --lockfile_mode
// of the .bazelrc options args (currentLockFlags).
func parseLockFlags(args []string) (f lockFlags, mode string) {
	f = lockFlags{CmdModuleOverrides: map[string]string{}, AllowedYankedVersions: []string{},
		EnvVarAllowedYankedVersions: os.Getenv("BZLMOD_ALLOW_YANKED_VERSIONS"), DirectDependenciesMode: "WARNING", CompatibilityMode: "ERROR"}
	mode = "update"
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		if !strings.HasPrefix(args[i], "--") {
			continue
		}
		// Bazel's BooleanConverter: true, t, yes, y or 1 in any case.
		// experimental_enable_bzlmod is its old name in Bazel 7 and 8.
		if v, ok := metadata.BazelBool(args[i], "enable_bzlmod"); ok {
			f.Bzlmod = &v
			continue
		}
		if v, ok := metadata.BazelBool(args[i], "experimental_enable_bzlmod"); ok {
			f.Bzlmod = &v
			continue
		}
		if v, ok := metadata.BazelBool(args[i], "incompatible_use_plus_in_repo_names"); ok {
			f.UsePlus = v
			continue
		}
		if v, ok := metadata.BazelBool(args[i], "enable_workspace"); ok {
			f.Workspace = &v
			continue
		}
		if v, ok := metadata.BazelBool(args[i], "ignore_dev_dependency"); ok {
			f.IgnoreDevDependency = v
			continue
		}
		switch name {
		case "registry", "override_module", "allow_yanked_versions", "check_direct_dependencies", "check_bazel_compatibility", "lockfile_mode":
		default:
			continue
		}
		if !hasValue && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch name {
		case "registry":
			f.CmdRegistries = append(f.CmdRegistries, value)
		case "override_module":
			k, v, _ := strings.Cut(value, "=")
			f.CmdModuleOverrides[k] = v
		case "allow_yanked_versions":
			f.AllowedYankedVersions = append(f.AllowedYankedVersions, strings.Split(value, ",")...)
		case "check_direct_dependencies":
			f.DirectDependenciesMode = strings.ToUpper(value)
		case "check_bazel_compatibility":
			f.CompatibilityMode = strings.ToUpper(value)
		case "lockfile_mode":
			mode = strings.ToLower(value)
			f.ModeSet = true
		}
	}
	if len(f.CmdRegistries) == 0 {
		f.CmdRegistries = []string{"https://bcr.bazel.build/"}
	}
	return f, mode
}

// noBzlmod says whether the options turn Bzlmod off.
func (l lockFlags) noBzlmod() bool { return l.Bzlmod != nil && !*l.Bzlmod }

// diff names the first flag that differs from now, as Bazel's message
// does, "" when none does.
func (l lockFlags) diff(now lockFlags) string {
	changed := func(flag string) string { return "the value of --" + flag + " flag has been modified" }
	switch {
	case !slices.Equal(l.CmdRegistries, now.CmdRegistries):
		return changed("registry")
	case !maps.Equal(l.CmdModuleOverrides, now.CmdModuleOverrides) && len(l.CmdModuleOverrides)+len(now.CmdModuleOverrides) > 0:
		return changed("override_module")
	case !slices.Equal(l.AllowedYankedVersions, now.AllowedYankedVersions) && len(l.AllowedYankedVersions)+len(now.AllowedYankedVersions) > 0:
		return changed("allow_yanked_versions")
	case l.EnvVarAllowedYankedVersions != now.EnvVarAllowedYankedVersions:
		return "the value of BZLMOD_ALLOW_YANKED_VERSIONS environment variable has been modified"
	case l.IgnoreDevDependency != now.IgnoreDevDependency:
		return changed("ignore_dev_dependency")
	case l.DirectDependenciesMode != "" && l.DirectDependenciesMode != now.DirectDependenciesMode:
		return changed("check_direct_dependencies")
	case l.CompatibilityMode != "" && l.CompatibilityMode != now.CompatibilityMode:
		return changed("check_bazel_compatibility")
	}
	return ""
}

// staleGraph says why a moduleDepGraph lock file no longer matches the
// MODULE.bazel files in root, "" when it does (or jvmup cannot tell).
func (r *reader) staleGraph(root, moduleHash string, overrides map[string]string) string {
	hash := func(file string) string {
		data, err := readfile.Read(file)
		if err != nil {
			return ""
		}
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	if moduleHash != "" && hash(filepath.Join(root, "MODULE.bazel")) != moduleHash {
		return "the root MODULE.bazel has been modified"
	}
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		path, ok := r.localOverrides[name]
		if !ok || path == "" {
			// bazel_tools and other modules jvmup cannot locate.
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if hash(filepath.Join(path, "MODULE.bazel")) != overrides[name] {
			return "The MODULE.bazel file has changed for the overriden module: " + name
		}
	}
	return ""
}
