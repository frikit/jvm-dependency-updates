package metadata

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// pomDoc holds the parts of a POM that the checks use.
type pomDoc struct {
	parent       struct{ group, artifact, version string }
	relocation   *Relocation // as declared; empty fields are kept
	prerequisite string      // <prerequisites><maven>, as declared
	// scalaLibraries are the Scala standard libraries the POM depends on
	// outside test scope, versions as declared: scala-library and
	// scala3-library_3 (or its Scala.js variant) of org.scala-lang.
	scalaLibraries []struct{ artifact, version string }
	properties     map[string]string
}

type pomKey struct {
	repo                     repoID
	group, artifact, version string
}

type pomCall struct {
	done     chan struct{}
	doc      *pomDoc
	err      error
	canceled bool
}

// pom reads the POM of group:artifact:version once per client: later calls
// for the same repository and coordinate, concurrent or not, share the first
// read and its error. It returns nil, nil when the repository has no such POM.
func (c *Client) pom(ctx context.Context, repo model.Repository, group, artifact, version string) (*pomDoc, error) {
	c.once.Do(c.init)
	repo = c.knownClient(repo)
	if sub := c.forRepository(repo); sub != c {
		return sub.pom(ctx, repo, group, artifact, version)
	}
	if c.initErr != nil {
		return nil, c.initErr
	}
	if err := c.settings.stopFor(repo.ID); err != nil {
		return nil, err
	}
	parts := append(strings.Split(group, "."), artifact, version, artifact+"-"+version+".pom")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "/\\%\x00") {
			return nil, errors.New("invalid Maven coordinate")
		}
	}
	k := pomKey{repoKey(repo), group, artifact, version}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.poms == nil {
			c.poms = make(map[pomKey]*pomCall)
		}
		if existing := c.poms[k]; existing != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-existing.done:
				if existing.canceled {
					continue
				}
				return existing.doc, existing.err
			}
		}
		call := &pomCall{done: make(chan struct{})}
		c.poms[k] = call
		c.mu.Unlock()
		call.doc, call.err = c.readPOM(ctx, repo, parts)
		call.canceled = call.err != nil && ctx.Err() != nil
		c.mu.Lock()
		if call.canceled {
			delete(c.poms, k)
		}
		close(call.done)
		c.mu.Unlock()
		return call.doc, call.err
	}
}

func (c *Client) readPOM(ctx context.Context, repo model.Repository, parts []string) (*pomDoc, error) {
	configured := repo
	repo, err := c.settings.effective(repo)
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, scopeKey{}, c.settings.scope(configured.ID))
	var body io.Reader
	var u *url.URL
	if !isFileURL(repo.URL) {
		if u, err = url.Parse(repo.URL); err != nil {
			return nil, errors.New("invalid repository URL")
		}
	}
	switch {
	case u == nil:
		root, err := localPath(repo.URL, runtime.GOOS)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(filepath.Join(root, filepath.Join(parts...)))
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		body = f
	case u.Host != "" && (u.Scheme == "http" || u.Scheme == "https"):
		query := u.RawQuery
		if q, ok := c.settings.urlQuery(repo, repo == configured); ok {
			query = q
		}
		u = c.wire.forRepository(repo).under(u, query, false, parts...)
		select {
		case c.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		resp, hint, err := c.get(ctx, repo, repo == configured, u)
		<-c.slots
		if err != nil {
			return nil, errors.New("POM request failed: " + redactURLs(err.Error()))
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			if why := c.settings.withheldFor(configured.ID); why != "" {
				return nil, errors.New("POM not found, perhaps for want of credentials: " + why)
			}
			return nil, nil
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("POM request returned HTTP %d%s", resp.StatusCode, hint)
		}
		body = resp.Body
	default:
		return nil, errors.New("expected an HTTP(S) or file repository URL")
	}
	return decodePOM(io.LimitReader(body, 4<<20))
}

func decodePOM(r io.Reader) (*pomDoc, error) {
	type gav struct {
		Group    string `xml:"groupId"`
		Artifact string `xml:"artifactId"`
		Version  string `xml:"version"`
	}
	var doc struct {
		XMLName      xml.Name `xml:"project"`
		Parent       gav      `xml:"parent"`
		Relocation   *gav     `xml:"distributionManagement>relocation"`
		Prerequisite string   `xml:"prerequisites>maven"`
		Dependencies []struct {
			gav
			Scope string `xml:"scope"`
		} `xml:"dependencies>dependency"`
		Properties struct {
			Entries []struct {
				XMLName xml.Name
				Value   string `xml:",chardata"`
			} `xml:",any"`
		} `xml:"properties"`
	}
	dec := xml.NewDecoder(r)
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) { return input, nil }
	// POMs may use entities such as &nbsp; in descriptions.
	dec.Strict = false
	if err := dec.Decode(&doc); err != nil {
		return nil, errors.New("invalid POM XML")
	}
	p := &pomDoc{
		prerequisite: strings.TrimSpace(doc.Prerequisite),
		properties:   map[string]string{},
	}
	p.parent.group = strings.TrimSpace(doc.Parent.Group)
	p.parent.artifact = strings.TrimSpace(doc.Parent.Artifact)
	p.parent.version = strings.TrimSpace(doc.Parent.Version)
	if doc.Relocation != nil {
		p.relocation = &Relocation{doc.Relocation.Group, doc.Relocation.Artifact, doc.Relocation.Version}
	}
	for _, e := range doc.Properties.Entries {
		p.properties[e.XMLName.Local] = strings.TrimSpace(e.Value)
	}
	for _, d := range doc.Dependencies {
		artifact := strings.TrimSpace(d.Artifact)
		if strings.TrimSpace(d.Group) == "org.scala-lang" && strings.TrimSpace(d.Scope) != "test" &&
			(artifact == "scala-library" || strings.HasPrefix(artifact, "scala3-library_")) {
			p.scalaLibraries = append(p.scalaLibraries, struct{ artifact, version string }{artifact, strings.TrimSpace(d.Version)})
		}
	}
	return p, nil
}

// maxParents bounds the parent POMs read to resolve one property. Maven
// has no limit; this only ends a chain of distinct parents that never
// stops. A parent that comes round again ends the chain too.
const maxParents = 32

var pomProperty = regexp.MustCompile(`\$\{([^{}]+)\}`)

// MavenPrerequisite returns the lowest Maven version that the POM of
// group:artifact:version requires in <prerequisites><maven>, which
// versions-maven-plugin also reads. Properties are resolved from the POM and
// its parent POMs (resolve), which are looked for in parentRepos, the
// build's repositories in order (repo first when they lack it). It returns
// "" when the POM is absent, declares no prerequisite (prerequisites are
// not inherited) or the value cannot be resolved or is not a version; an
// error only when a POM could not be read.
func (c *Client) MavenPrerequisite(ctx context.Context, repo model.Repository, group, artifact, version string, parentRepos ...model.Repository) (string, error) {
	if repo.Ivy() {
		return "", nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, version)
	if doc == nil || err != nil || doc.prerequisite == "" {
		return "", err
	}
	value, err := c.resolve(ctx, pomAt{repo, parentRepos, group, artifact, version}, doc, doc.prerequisite)
	if value == "" {
		return "", err
	}
	return lowerBound(value), nil
}

// ScalaLibraries are the newest versions of the Scala standard library
// that a POM depends on; "" for one it does not name.
type ScalaLibraries struct {
	// Scala3Library is scala3-library_3 (scala3-library_sjs1_3 for Scala.js).
	Scala3Library string
	// Library is scala-library: 2.x, or 3.x from Scala 3.8.
	Library string
}

// ScalaLibrary returns the newest versions of the Scala standard library
// that the POM of group:artifact:ver depends on: org.scala-lang's
// scala-library and scala3-library_3 (scala3-library_sjs1_3 for Scala.js),
// outside test scope. sbt and Mill write the scalaVersion a library was
// built with there. Properties are resolved as for MavenPrerequisite; a
// range counts as its lower bound. A field is "" when the POM is absent,
// names no such dependency or its version cannot be resolved or is not a
// version; an error only when a POM could not be read.
func (c *Client) ScalaLibrary(ctx context.Context, repo model.Repository, group, artifact, ver string, parentRepos ...model.Repository) (ScalaLibraries, error) {
	var found ScalaLibraries
	if repo.Ivy() {
		return found, nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, ver)
	if doc == nil || err != nil {
		return found, err
	}
	for _, lib := range doc.scalaLibraries {
		value, err := c.resolve(ctx, pomAt{repo, parentRepos, group, artifact, ver}, doc, lib.version)
		if err != nil {
			return ScalaLibraries{}, err
		}
		v := lowerBound(value)
		if v == "" {
			continue
		}
		newest := &found.Library
		if lib.artifact != "scala-library" {
			newest = &found.Scala3Library
		}
		if *newest == "" || version.Compare(v, *newest) > 0 {
			*newest = v
		}
	}
	return found, nil
}

// maxResolved bounds the length of a value while its references are
// replaced, so that properties that repeat each other cannot grow it
// without end. No version or coordinate comes near it.
const maxResolved = 4096

// pomAt is where a POM was read: its repository, the other repositories
// its parents may be in, and its coordinates.
type pomAt struct {
	repo                     model.Repository
	parentRepos              []model.Repository
	group, artifact, version string
}

// resolve replaces the ${property} references in value, a value of doc,
// the POM at at, as Maven fills a dependency's POM, in this order:
//
//   - project.groupId, project.artifactId, project.version and
//     project.parent.groupId, .artifactId and .version (also with pom.):
//     the requested POM's. In a build with Maven 4.0.0-rc-5 or later they
//     come after the properties, which Maven 4 then lets win;
//   - the properties of the POM and its parents, a child's winning. In a
//     build with Maven before 3.9.0, a -D revision, changelist or sha1
//     wins over the POM's (Maven's CI-friendly versions);
//   - in a Maven build, the system properties of Maven's JVM that jvmup
//     knows, as far as Maven 3.10 and 4 use them in a dependency's POM
//     (mavenPOMProperties);
//   - the unprefixed groupId, artifactId, version and parent.groupId,
//     .artifactId and .version.
//
// Parents are read however many levels up, from the first repository
// that has them (parentPOM). It returns "" when a reference
// cannot be resolved or the value grows past maxResolved, with the error
// of a parent POM that could not be read and was found nowhere else.
func (c *Client) resolve(ctx context.Context, at pomAt, doc *pomDoc, value string) (string, error) {
	// chain holds the POM and the parents read so far; ended is set once
	// there are no more.
	chain := []*pomDoc{doc}
	seen := map[[3]string]bool{{at.group, at.artifact, at.version}: true}
	var readErr error
	ended := false
	property := func(name string) (string, bool) {
		for i := 0; ; i++ {
			if i == len(chain) {
				if ended {
					return "", false
				}
				p := chain[i-1].parent
				id := [3]string{p.group, p.artifact, p.version}
				if i > maxParents || p.artifact == "" || seen[id] {
					ended = true
					return "", false
				}
				seen[id] = true
				parent, err := c.parentPOM(ctx, at, p.group, p.artifact, p.version)
				if parent == nil || err != nil {
					readErr, ended = err, true
					return "", false
				}
				chain = append(chain, parent)
			}
			if v, ok := chain[i].properties[name]; ok {
				return v, true
			}
		}
	}
	// field is a value of the requested POM by its unprefixed name.
	field := func(name string) string {
		switch name {
		case "groupId":
			return at.group
		case "artifactId":
			return at.artifact
		case "version":
			return at.version
		case "parent.groupId":
			return doc.parent.group
		case "parent.artifactId":
			return doc.parent.artifact
		case "parent.version":
			return doc.parent.version
		}
		return ""
	}
	prefixed := func(name string) string {
		for _, prefix := range []string{"project.", "pom."} {
			if rest, ok := strings.CutPrefix(name, prefix); ok {
				return field(rest)
			}
		}
		return ""
	}
	maven := c.opts.Tool == "maven"
	propertiesFirst := maven && version.Compare(c.opts.ToolVersion, "4.0.0-rc-5") >= 0
	ciFriendly := maven && c.opts.ToolVersion != "" && version.Compare(c.opts.ToolVersion, "3.9.0") < 0
	system := c.settings.pomProperties
	lookup := func(name string) (string, bool) {
		if v := prefixed(name); v != "" && !propertiesFirst {
			return v, true
		}
		if ciFriendly && (name == "revision" || name == "changelist" || name == "sha1") {
			if v, ok := system[name]; ok {
				return v, true
			}
		}
		if v, ok := property(name); ok || readErr != nil {
			return v, ok
		}
		if v := prefixed(name); v != "" {
			return v, true
		}
		if v, ok := system[name]; ok {
			return v, true
		}
		if v := field(name); v != "" {
			return v, true
		}
		return "", false
	}
	for range 10 {
		if !strings.Contains(value, "${") {
			break
		}
		var b strings.Builder
		last := 0
		for _, m := range pomProperty.FindAllStringSubmatchIndex(value, -1) {
			b.WriteString(value[last:m[0]])
			if v, ok := lookup(value[m[2]:m[3]]); ok {
				b.WriteString(v)
			} else {
				b.WriteString(value[m[0]:m[1]])
			}
			last = m[1]
			if b.Len() > maxResolved {
				return "", readErr
			}
		}
		b.WriteString(value[last:])
		if value = b.String(); len(value) > maxResolved {
			return "", readErr
		}
	}
	if strings.Contains(value, "${") {
		return "", readErr
	}
	return value, nil
}

// parentPOM reads the parent POM group:artifact:version of the POM at at
// from the first repository that has it, in at.parentRepos' order (the
// build's, as Maven searches them), with at.repo first when the list lacks
// it. Ivy repositories are skipped. When none has it, the error is that of
// the first repository that could not be read.
func (c *Client) parentPOM(ctx context.Context, at pomAt, group, artifact, version string) (*pomDoc, error) {
	own := repoKey(at.repo)
	repos := at.parentRepos
	if !slices.ContainsFunc(repos, func(r model.Repository) bool { return repoKey(r) == own }) {
		repos = append([]model.Repository{at.repo}, repos...)
	}
	var firstErr error
	for _, repo := range repos {
		if repo.Ivy() {
			continue
		}
		doc, err := c.pom(ctx, repo, group, artifact, version)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if doc != nil && err == nil {
			return doc, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}

// safePOMProperty reports whether jvmup fills a dependency POM's ${name}
// from a system property of that name in a Maven build. Maven 3.10 and 4
// allow java.*, os.*, maven.*, the separators, and the CI-friendly
// revision, changelist and sha1 there; older Mavens every system property
// and the environment. jvmup takes only the names below, whose values are
// never secrets, so that no password in a -D option or an environment
// variable reaches the report through a POM that names it.
func safePOMProperty(name string) bool {
	switch name {
	case "java.version", "java.home", "os.name", "os.version", "os.arch", "maven.version", "maven.home",
		"file.separator", "path.separator", "line.separator", "revision", "changelist", "sha1":
		return true
	}
	return false
}

// mavenPOMProperties are the system properties a Maven build's JVM has,
// as far as jvmup knows them, that Maven fills a dependency POM's
// placeholders from (safePOMProperty): those of the JVM that ran (opts.Build,
// from mvn -v), then the -D options of JAVA_TOOL_OPTIONS, .mvn/jvm.config
// and MAVEN_OPTS, then those of .mvn/maven.config and MAVEN_ARGS, which
// Maven makes system properties too (a later one winning). The JVM keeps
// its own java.version over a -D option it starts with. nil when the build
// is not a Maven build.
func mavenPOMProperties(opts Options, env mavenEnv) map[string]string {
	if opts.Tool != "maven" {
		return nil
	}
	props := map[string]string{}
	if opts.Build != nil {
		maps.Copy(props, opts.Build.MavenSystemProperties)
	}
	for k, p := range mavenJVMProperties(opts.ProjectDir, env) {
		if k != "java.version" {
			props[k] = p.value
		}
	}
	maps.Copy(props, defines(mavenProfileArgs(opts.ProjectDir, env)))
	maps.DeleteFunc(props, func(k, _ string) bool { return !safePOMProperty(k) })
	return props
}

// versionSyntax is what a Maven or Scala version looks like: 3.9.0,
// 4.0.0-rc-6, 2.13.18, 3.8.0-RC1.
var versionSyntax = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.\-+]*)?$`)

// lowerBound returns the version itself, or the lower bound of a range such
// as [3.9.0,); "" when there is none or it is not a version, such as text
// with a tab, a newline or a table separator in it, which would break the
// label it is printed in.
func lowerBound(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "[") || strings.HasPrefix(v, "(") {
		v = strings.TrimLeft(v, "[(")
		if end := strings.IndexAny(v, ",])"); end >= 0 {
			v = v[:end]
		}
		v = strings.TrimSpace(v)
	}
	if !versionSyntax.MatchString(v) {
		return ""
	}
	return v
}
