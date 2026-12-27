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
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// pomDoc holds the parts of a POM that the checks use.
type pomDoc struct {
	parent       struct{ group, artifact, version string }
	packaging    string      // <packaging>, trimmed, as declared; "" when absent
	relocation   *Relocation // as declared; empty fields are kept
	prerequisite string      // <prerequisites><maven>, as declared
	// scalaLibraries are the Scala standard libraries the POM depends on
	// outside test scope, versions as declared: scala-library and
	// scala3-library_3 (or its Scala.js variant) of org.scala-lang.
	scalaLibraries []struct{ artifact, version string }
	properties     map[string]string
	profiles       []pomProfile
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
		f, err := readfile.Open(filepath.Join(root, filepath.Join(parts...)))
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
		if c.notFoundStatus(resp.StatusCode) == http.StatusNotFound || resp.StatusCode != http.StatusOK && c.rjeNotFound(repo, resp, hint) {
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

// xmlCharset is a CharsetReader for documents whose names, coordinates and
// versions are ASCII. encoding/xml refuses what is not UTF-8, so a document
// that declares another charset is read as ISO-8859-1: right for that one,
// and for the ASCII part of the others (ISO-8859-15) (#281).
func xmlCharset(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "utf-8", "utf8":
		return input, nil
	case "windows-1252", "cp1252":
		return &latin1Reader{r: input, windows: true}, nil
	}
	return &latin1Reader{r: input}, nil
}

// knownCharset is xmlCharset for documents of which every character counts:
// it refuses the charsets xmlCharset does not know.
func knownCharset(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "us-ascii", "ascii", "iso-8859-1", "latin1", "windows-1252", "cp1252", "utf8", "utf-8":
		return xmlCharset(charset, input)
	}
	return nil, fmt.Errorf("unsupported charset %q", charset)
}

// windows1252 are its characters 0x80 to 0x9f, where it differs from
// ISO-8859-1; the five it does not define stay control characters.
var windows1252 = []rune("€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—˜™š›œ\u009džŸ")

// latin1Reader gives the UTF-8 of an ISO-8859-1 or windows-1252 text.
type latin1Reader struct {
	r       io.Reader
	windows bool
	in      [2048]byte
	out     []byte // not read yet
	err     error
}

func (l *latin1Reader) Read(p []byte) (int, error) {
	for len(l.out) == 0 {
		if l.err != nil {
			return 0, l.err
		}
		var n int
		n, l.err = l.r.Read(l.in[:])
		l.out = l.out[:0]
		for _, b := range l.in[:n] {
			c := rune(b)
			if l.windows && 0x80 <= b && b < 0xa0 {
				c = windows1252[b-0x80]
			}
			l.out = utf8.AppendRune(l.out, c)
		}
	}
	n := copy(p, l.out)
	l.out = l.out[n:]
	return n, nil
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
		Packaging    string   `xml:"packaging"`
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
		Profiles []xmlProfile `xml:"profiles>profile"`
	}
	dec := xml.NewDecoder(r)
	dec.CharsetReader = xmlCharset
	// POMs may use entities such as &nbsp; in descriptions.
	dec.Strict = false
	if err := dec.Decode(&doc); err != nil {
		return nil, errors.New("invalid POM XML")
	}
	p := &pomDoc{
		packaging:    strings.TrimSpace(doc.Packaging),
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
	for _, x := range doc.Profiles {
		p.profiles = append(p.profiles, x.profile())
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
// not inherited) or the value cannot be resolved or is not a version, and
// in a Maven build when Maven refuses the POM for its parent's packaging
// (mavenRejects); an error only when a POM could not be read.
func (c *Client) MavenPrerequisite(ctx context.Context, repo model.Repository, group, artifact, version string, parentRepos ...model.Repository) (string, error) {
	if repo.Ivy() {
		return "", nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, version)
	if doc == nil || err != nil || doc.prerequisite == "" {
		return "", err
	}
	if c.opts.Tool == "maven" && c.mavenRejects(ctx, pomAt{repo, parentRepos, group, artifact, version}, doc) {
		return "", nil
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
// version. In a Maven build both are "" when Maven refuses the POM for its
// parent's packaging (mavenRejects): Maven then uses the library without
// its dependencies ("The POM ... is invalid, transitive dependencies (if
// any) will not be available", checked with Maven 3.9.16, 3.10.3 and
// 4.0.0-rc-7, #155). An error only when a POM could not be read.
func (c *Client) ScalaLibrary(ctx context.Context, repo model.Repository, group, artifact, ver string, parentRepos ...model.Repository) (ScalaLibraries, error) {
	var found ScalaLibraries
	if repo.Ivy() {
		return found, nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, ver)
	if doc == nil || err != nil || len(doc.scalaLibraries) == 0 {
		return found, err
	}
	if c.opts.Tool == "maven" && c.mavenRejects(ctx, pomAt{repo, parentRepos, group, artifact, ver}, doc) {
		return found, nil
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

// mavenRejects reports whether Maven refuses doc, the POM at at, for a
// parent POM whose packaging is not pom ("Invalid packaging for parent
// POM"; none declared is jar, and a ${...} is not resolved): the
// dependency then has no relocation. Maven 3 checks every parent up the
// chain, Maven 4 only the POM's own (checked with Maven 3.8.8, 3.9.16,
// 3.10.3 and 4.0.0-rc-7; coursier and Gradle accept such parents). A parent
// that cannot be read or is in no repository jvmup knows, perhaps one only
// the POM's <repositories> declares, leaves it unknown: false.
func (c *Client) mavenRejects(ctx context.Context, at pomAt, doc *pomDoc) bool {
	levels := maxParents
	if major, _, _ := strings.Cut(c.opts.ToolVersion, "."); version.Compare(major, "4") >= 0 {
		levels = 1
	}
	seen := map[[3]string]bool{{at.group, at.artifact, at.version}: true}
	p := doc.parent
	for range levels {
		id := [3]string{p.group, p.artifact, p.version}
		if p.artifact == "" || seen[id] {
			return false
		}
		seen[id] = true
		parent, err := c.parentPOM(ctx, at, p.group, p.artifact, p.version)
		if parent == nil || err != nil {
			return false
		}
		if parent.packaging != "pom" {
			return true
		}
		p = parent.parent
	}
	return false
}

// pomRules is how a build tool fills the placeholders of a dependency's
// POM.
type pomRules int

const (
	// mavenPOMRules are Maven's, which jvmup also applies for the tools
	// whose rules it has not checked.
	mavenPOMRules pomRules = iota
	// coursierPOMRules are coursier's (sbt, Mill, scala-cli, bleep, Pants,
	// Bazel's coursier resolver), checked with coursier 2.1.24 and read in
	// its source from 2.0.16 to 2.1.27.
	coursierPOMRules
	// gradlePOMRules are Gradle's, checked with Gradle 9.9.4.
	gradlePOMRules
	// ivyPOMRules are those of sbt's Ivy (useCoursier := false), checked
	// with sbt 1.9.9.
	ivyPOMRules
)

// pomRules returns the rules of the tool that reads POMs from repo: an
// sbt repository read by Ivy (useCoursier := false) has Ivy's; a Bazel
// repository of the gradle resolver Gradle's, as rules_jvm_external runs
// Gradle (8.13 in 6.9) for it; one of the maven resolver keeps Maven's, as
// that resolver reads POMs with Maven's model builder (3.9.10 in
// rules_jvm_external 6.9, read in its source; the system properties are
// those of the resolver's JVM, which jvmup does not know), and so does
// another repository read by Ivy (Ant's).
func (c *Client) pomRules(repo model.Repository) pomRules {
	switch {
	case c.opts.Tool == "gradle":
		return gradlePOMRules
	case c.opts.Tool == "sbt" && repo.ReadByIvy():
		return ivyPOMRules
	case !coursierTools[c.opts.Tool] || repo.ReadByIvy():
		return mavenPOMRules
	case c.opts.Tool == "bazel":
		switch c.bazelResolver(repo) {
		case "gradle":
			return gradlePOMRules
		case "coursier":
		default:
			return mavenPOMRules
		}
	}
	return coursierPOMRules
}

// bazelResolver is the rules_jvm_external resolver that reads repo in a
// Bazel build: that of the installs that declare it, else the build's
// (coursier when not known).
func (c *Client) bazelResolver(repo model.Repository) string {
	resolver := ""
	if c.opts.Build != nil {
		resolver = c.opts.Build.BazelResolvers[repo.ID]
	}
	if resolver == "" && c.settings.bazel != nil {
		resolver = c.settings.bazel.resolver
	}
	return resolver
}

// bazelMavenProfiles reports whether repo is read by Bazel's maven
// resolver in a rules_jvm_external version whose profile activation jvmup
// knows: from 6.1, which added it, it builds a dependency's POM with
// Maven's model builder (3.9.6 in 6.1, 3.9.10 in 6.9 to 7.3), the system
// properties of the pin's JVM and no user property but the requested POM's
// packaging (read in the sources of 6.1, 6.9, 7.2 and 7.3 and of the
// DefaultArtifactDescriptorReader, DefaultModelBuilder and profile
// activation of Maven 3.9.6 and 3.9.10; not run, #168).
func (c *Client) bazelMavenProfiles(repo model.Repository) bool {
	return c.opts.Tool == "bazel" && !repo.ReadByIvy() && c.bazelResolver(repo) == "maven" && c.settings.bazel != nil && !c.settings.bazel.before("6.1")
}

// resolve replaces the ${property} references in value, a value of doc,
// the POM at at, as the build tool fills a dependency's POM (pomRules).
//
// Maven fills them in this order:
//
//   - project.groupId, project.artifactId, project.version,
//     project.packaging and project.parent.groupId, .artifactId and
//     .version (also with pom.): the requested POM's. In a build with
//     Maven 4.0.0-rc-5 or later they come after the properties, which
//     Maven 4 then lets win;
//   - in a build with Maven 3.8.5 or 3.8.6, the -D options of
//     .mvn/maven.config (user properties, MNG-7563);
//   - in a build with Maven 3.9 and in Bazel's maven resolver
//     (bazelMavenProfiles), packaging: the requested POM's, which its
//     model builder makes a user property, over a property of that name
//     (checked with Maven 3.8.8, 3.9.10, 3.9.16, 3.10.2, 3.10.3 and
//     4.0.0-rc-7: only 3.9 does, #178). With the Maven version not known,
//     a property packaging that differs from it leaves ${packaging}
//     unresolved;
//   - the properties of the POM and its parents, a child's winning. In a
//     build with Maven before 3.9.0, a -D revision, changelist or sha1
//     wins over the POM's (Maven's CI-friendly versions);
//   - in a Maven build, the system properties of Maven's JVM that jvmup
//     knows, as far as Maven 3.10 and 4 use them in a dependency's POM
//     (mavenPOMProperties); in Bazel's maven resolver, those of the -D
//     options of the pin's JVM (pinPOMProperties);
//   - in a build with Maven before 3.10, the environment variables
//     (mavenPOMEnv);
//   - the unprefixed groupId, artifactId, version, packaging and
//     parent.groupId, .artifactId and .version.
//
// A -D option whose value jvmup does not take (safePOMProperty), or an
// environment variable, leaves the reference unresolved where Maven would
// take it: in Maven 3.8.5 and 3.8.6 before the properties, in Maven before
// 3.10 and in Bazel's maven resolver before the unprefixed names (there
// -Dversion=... or -Denv.version=... in the pin's JVM options wins over
// ${version}, as MAVEN_OPTS does in Maven 3.9.10 and 3.9.16, #178).
//
// coursier and Gradle fill the requested POM's own coordinates first, over
// any property of the same name: groupId, artifactId and version, also
// with project. and pom., and parent.groupId, .artifactId and .version,
// also with project.; coursier also project.packaging. Then come the
// properties; never a system property. coursier fills the parent's names
// only when the POM has a parent; Gradle fills them with the POM's own
// coordinates when it has none.
//
// sbt's Ivy fills parent.groupId and parent.version, also with project.,
// first (the POM's own coordinates when it has no parent), then the
// properties of the POM and its parents, then groupId, artifactId and
// version, also with project. and pom.; no other name, no profile and
// never a system property or an environment variable (checked with sbt
// 1.9.9, useCoursier := false, #155).
//
// Parents are read however many levels up, from the first repository
// that has them (parentPOM). It returns "" when a reference
// cannot be resolved or the value grows past maxResolved, with the error
// of a parent POM that could not be read and was found nowhere else.
func (c *Client) resolve(ctx context.Context, at pomAt, doc *pomDoc, value string) (string, error) {
	return c.resolveIn(ctx, at, doc, value, false)
}

// resolveIn is resolve; ownOnly limits it to the POM itself, without its
// parents.
func (c *Client) resolveIn(ctx context.Context, at pomAt, doc *pomDoc, value string, ownOnly bool) (string, error) {
	rules := c.pomRules(at.repo)
	bazelMaven := rules == mavenPOMRules && c.bazelMavenProfiles(at.repo)
	// chain holds the POM and the parents read so far, ids their
	// coordinates; ended is set once there are no more.
	chain := []*pomDoc{doc}
	ids := [][3]string{{at.group, at.artifact, at.version}}
	seen := map[[3]string]bool{ids[0]: true}
	var readErr error
	ended := ownOnly
	// overlays are the properties the active profiles of chain[i] set, and
	// those its undecided profiles may set (profileProperties).
	type overlay struct {
		values  map[string]string
		unknown map[string]bool
	}
	var overlays []*overlay
	// property returns the value of the property name of the POM or its
	// parents, a child's winning, with ok; blocked when a profile jvmup
	// cannot decide may set it, which leaves the reference unresolved.
	property := func(name string) (v string, ok, blocked bool) {
		for i := 0; ; i++ {
			if i == len(chain) {
				if ended {
					return "", false, false
				}
				p := chain[i-1].parent
				switch rules {
				case gradlePOMRules:
					p = c.gradleParent(ctx, pomAt{repo: at.repo, group: ids[i-1][0], artifact: ids[i-1][1], version: ids[i-1][2]}, chain[i-1], chain[:i-1])
				case ivyPOMRules:
					p = ivyParent(chain[i-1])
				}
				id := [3]string{p.group, p.artifact, p.version}
				if i > maxParents || p.artifact == "" || seen[id] {
					ended = true
					return "", false, false
				}
				seen[id] = true
				parent, err := c.parentPOM(ctx, at, p.group, p.artifact, p.version)
				if parent == nil || err != nil {
					readErr, ended = err, true
					return "", false, false
				}
				chain, ids = append(chain, parent), append(ids, id)
			}
			for len(overlays) <= i {
				values, unknown := c.profileProperties(chain[len(overlays)], doc, ids[len(overlays)], rules, bazelMaven)
				overlays = append(overlays, &overlay{values, unknown})
			}
			if overlays[i].unknown[name] {
				return "", false, true
			}
			if v, ok := overlays[i].values[name]; ok {
				return v, true, false
			}
			if v, ok := chain[i].properties[name]; ok {
				return v, true, false
			}
		}
	}
	packaging := doc.packaging
	if packaging == "" {
		packaging = "jar"
	}
	// field is a value of the requested POM by its unprefixed name.
	field := func(name string) string {
		parent := doc.parent
		if rules == gradlePOMRules && parent.artifact == "" {
			parent.group, parent.artifact, parent.version = at.group, at.artifact, at.version
		}
		switch name {
		case "groupId":
			return at.group
		case "artifactId":
			return at.artifact
		case "version":
			return at.version
		case "parent.groupId":
			return parent.group
		case "parent.artifactId":
			return parent.artifact
		case "parent.version":
			return parent.version
		case "packaging":
			if rules == mavenPOMRules {
				return packaging
			}
		}
		return ""
	}
	prefixed := func(name string) string {
		if rest, ok := strings.CutPrefix(name, "project."); ok {
			if rest == "packaging" && rules != gradlePOMRules {
				return packaging
			}
			return field(rest)
		}
		if rest, ok := strings.CutPrefix(name, "pom."); ok {
			switch {
			case rules == mavenPOMRules:
				return field(rest)
			case rest == "groupId" || rest == "artifactId" || rest == "version":
				return field(rest)
			}
		}
		return ""
	}
	if rules == ivyPOMRules {
		// The parent's coordinates as Ivy reads the parent (ivyParent);
		// none when it cannot fill them.
		parent := ivyParent(doc)
		if doc.parent.artifact == "" {
			parent.group, parent.version = at.group, at.version
		}
		first := map[string]string{"parent.groupId": parent.group, "project.parent.groupId": parent.group,
			"parent.version": parent.version, "project.parent.version": parent.version}
		last := map[string]string{"groupId": at.group, "project.groupId": at.group, "pom.groupId": at.group,
			"artifactId": at.artifact, "project.artifactId": at.artifact, "pom.artifactId": at.artifact,
			"version": at.version, "project.version": at.version, "pom.version": at.version}
		return c.substitute(value, func(name string) (string, bool) {
			if v := first[name]; v != "" {
				return v, true
			}
			if v, ok, _ := property(name); ok {
				return v, true
			}
			v := last[name]
			return v, v != ""
		}, &readErr)
	}
	if rules != mavenPOMRules {
		// The tool's own values first; no system property.
		builtin := func(name string) string {
			if v := prefixed(name); v != "" {
				return v
			}
			return field(name)
		}
		return c.substitute(value, func(name string) (string, bool) {
			if v := builtin(name); v != "" {
				return v, true
			}
			v, ok, _ := property(name)
			return v, ok
		}, &readErr)
	}
	// The version rules below are Maven's: the version of another tool
	// whose builds keep Maven's rules (Bazel, sbt's Ivy) says nothing.
	maven := c.opts.Tool == "maven"
	tool := ""
	if maven {
		tool = c.opts.ToolVersion
	}
	propertiesFirst := maven && version.Compare(tool, "4.0.0-rc-5") >= 0
	ciFriendly := maven && tool != "" && version.Compare(tool, "3.9.0") < 0
	// MNG-7563: Maven 3.8.5 and 3.8.6 put the user properties first.
	userFirst := version.Compare(tool, "3.8.5") >= 0 && version.Compare(tool, "3.8.7") < 0
	// Maven before 3.10 takes every system property (and -D option) there.
	shadowsFields := tool == "" || version.Compare(tool, "3.10.0") < 0
	// Maven 3.9 (also in Bazel's maven resolver) makes the requested POM's
	// packaging its only user property there, which comes before the
	// properties; with the Maven version not known, a packaging property
	// of the POM that differs from it is not decided.
	packagingFirst := bazelMaven || maven && tool != "" && version.Compare(tool, "3.9.0") >= 0 && version.Compare(tool, "3.10.0") < 0
	packagingUndecided := maven && tool == ""
	system, defines := c.settings.pomProperties, c.settings.pomDefines
	if bazelMaven {
		system, defines = c.settings.pinPOMProperties, c.settings.pinPOMDefines
	}
	return c.substitute(value, func(name string) (string, bool) {
		if v := prefixed(name); v != "" && !propertiesFirst {
			return v, true
		}
		if name == "packaging" {
			if packagingFirst {
				return packaging, true
			}
			if v, ok, _ := property(name); packagingUndecided && ok && v != packaging {
				return "", false
			}
		}
		if userFirst && c.settings.pomUserDefines[name] {
			v, ok := system[name]
			return v, ok
		}
		if ciFriendly && (name == "revision" || name == "changelist" || name == "sha1") {
			if v, ok := system[name]; ok {
				return v, true
			}
		}
		if v, ok, blocked := property(name); ok || blocked || readErr != nil {
			return v, ok
		}
		if v := prefixed(name); v != "" {
			return v, true
		}
		if v, ok := system[name]; ok {
			return v, true
		}
		// Maven before 3.10 also looks up env.<name> among the system
		// properties, which a -Denv.version=... option sets.
		if shadowsFields && (defines[name] || defines["env."+name] || c.settings.pomEnv[name]) {
			return "", false
		}
		if v := field(name); v != "" {
			return v, true
		}
		return "", false
	}, &readErr)
}

// substitute replaces the ${name} references in value with what lookup
// gives, again in what it gave, at most ten rounds. It returns "" when one
// stays unresolved or the value grows past maxResolved, with *readErr.
func (c *Client) substitute(value string, lookup func(name string) (string, bool), readErr *error) (string, error) {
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
				return "", *readErr
			}
		}
		b.WriteString(value[last:])
		if value = b.String(); len(value) > maxResolved {
			return "", *readErr
		}
	}
	if strings.Contains(value, "${") {
		return "", *readErr
	}
	return value, nil
}

// gradleParent is the parent of doc, the POM at at, as Gradle reads it:
// placeholders in its coordinates are filled from the POM itself, its own
// coordinates and properties, as Gradle fills the POM's (Maven and coursier
// ask for the parent as written; checked with Maven 3.8.8 to 4.0.0-rc-7,
// coursier 2.1.24 and Gradle 9.9.4, #155). A coordinate that cannot be
// filled leaves no parent: Gradle then fails on the POM.
//
// below are the POMs whose parent chain led to doc, the requested one
// first: Gradle reads a parent with the <properties> of those below it,
// which win over its own, the nearest one winning
// (GradlePomModuleDescriptorParser and PomReader of Gradle 8.13 and 9.0).
func (c *Client) gradleParent(ctx context.Context, at pomAt, doc *pomDoc, below []*pomDoc) (parent struct{ group, artifact, version string }) {
	if len(below) > 0 {
		props := maps.Clone(doc.properties)
		if props == nil {
			props = map[string]string{}
		}
		for _, d := range below {
			maps.Copy(props, d.properties)
		}
		merged := *doc
		merged.properties = props
		doc = &merged
	}
	fill := func(v string) (string, bool) {
		if !strings.Contains(v, "${") {
			return v, true
		}
		r, _ := c.resolveIn(ctx, at, doc, v, true)
		return r, r != ""
	}
	g, okG := fill(doc.parent.group)
	a, okA := fill(doc.parent.artifact)
	v, okV := fill(doc.parent.version)
	if !okG || !okA || !okV {
		return parent
	}
	parent.group, parent.artifact, parent.version = g, a, v
	return parent
}

// ivyParent is the parent of doc as sbt's Ivy reads it: placeholders in its
// coordinates are filled from the POM's own properties, none of its
// coordinates (checked with sbt 1.9.9, #155). A coordinate that cannot be
// filled leaves no parent: Ivy then fails on the POM.
func ivyParent(doc *pomDoc) (parent struct{ group, artifact, version string }) {
	var unresolved error
	fill := func(v string) (string, bool) {
		if !strings.Contains(v, "${") {
			return v, true
		}
		r, _ := (&Client{}).substitute(v, func(name string) (string, bool) {
			v, ok := doc.properties[name]
			return v, ok
		}, &unresolved)
		return r, r != ""
	}
	g, okG := fill(doc.parent.group)
	a, okA := fill(doc.parent.artifact)
	v, okV := fill(doc.parent.version)
	if !okG || !okA || !okV {
		return parent
	}
	parent.group, parent.artifact, parent.version = g, a, v
	return parent
}

// parentPOM reads the parent POM group:artifact:version of the POM at at
// from the first repository that has it, in at.parentRepos' order (the
// build's, as Maven searches them), with at.repo first when the list lacks
// it. Ivy repositories are skipped, and so is a repository whose content
// filter does not admit the parent's coordinates or version (Gradle's,
// checked with 9.9.4), cannot be evaluated, or depends on what the model
// does not express (a version rule of the parent, configurations). When none has it, the error
// is that of the first repository that could not be read.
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
		if ok, err := repo.Content.Admits(group, artifact); err != nil || !ok || !repo.Content.ServesVersion(version) {
			continue
		}
		if undecided, err := repo.Content.Undecided(group, artifact); err != nil || undecided {
			continue
		}
		repo.Content = nil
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
	if jvmKeeps(name) {
		return true
	}
	switch name {
	case "java.home", "os.name", "os.version", "os.arch", "maven.version", "maven.home",
		"file.separator", "path.separator", "line.separator", "revision", "changelist", "sha1":
		return true
	}
	return false
}

// jvmKeeps reports whether the JVM keeps its own value of a system property
// jvmup knows over a -D option it starts with (checked with JDK 21 and 25).
// java.vendor.version is kept only by a JDK that has one; jvmup takes no -D
// value for it either way.
func jvmKeeps(name string) bool {
	switch name {
	case "java.version", "java.vendor", "java.specification.version", "java.vm.specification.version", "java.class.version",
		"java.runtime.version", "java.vm.version", "java.vendor.version":
		return true
	}
	return false
}

// mavenPOMProperties are the system properties a Maven build's JVM has,
// as far as jvmup knows them, that Maven fills a dependency POM's
// placeholders from (safePOMProperty): those of the JVM that ran (opts.Build,
// from mvn -v), then the -D options the JVM starts with (mavenStartProperties),
// then those of .mvn/maven.config and MAVEN_ARGS, which Maven makes system
// properties too (a later one winning). The JVM keeps its own java.version,
// java.vendor and the specification and class versions over a -D option it
// starts with (jvmKeeps). nil when the build is not a Maven build.
func mavenPOMProperties(opts Options, env mavenEnv) map[string]string {
	if opts.Tool != "maven" {
		return nil
	}
	props := map[string]string{}
	if opts.Build != nil {
		maps.Copy(props, opts.Build.MavenSystemProperties)
	}
	for k, p := range mavenStartProperties(opts.ProjectDir, env) {
		if !jvmKeeps(k) {
			props[k] = p.value
		}
	}
	maps.Copy(props, defines(mavenProfileArgs(opts.ProjectDir, env)))
	maps.DeleteFunc(props, func(k, _ string) bool { return !safePOMProperty(k) })
	return props
}

// mavenPOMDefines returns the names of the -D options of a Maven build:
// defined those its JVM starts with (mavenStartProperties), .mvn/maven.config
// and MAVEN_ARGS, user those of the last two, which Maven keeps as user
// properties. Maven 3.8.5 and 3.8.6 let a user property win over a
// dependency POM's property of that name (MNG-7563), and Maven before 3.10
// lets any -D option win over the unprefixed ${version} and its like
// (checked with 3.8.5, 3.8.6, 3.8.7, 3.9.16, 3.10.3 and 4.0.0-rc-7). Only
// the names are kept: resolve leaves such a reference unresolved when jvmup
// does not take the value. nil when the build is not a Maven build.
func mavenPOMDefines(opts Options, env mavenEnv) (defined, user map[string]bool) {
	if opts.Tool != "maven" {
		return nil, nil
	}
	defined, user = map[string]bool{}, map[string]bool{}
	for k := range mavenStartProperties(opts.ProjectDir, env) {
		defined[k] = true
	}
	for k := range defines(mavenProfileArgs(opts.ProjectDir, env)) {
		defined[k], user[k] = true, true
	}
	return defined, user
}

// pinPOMProperties are mavenPOMProperties and mavenPOMDefines for Bazel's
// maven resolver, whose model builder (Maven 3.9.6 and 3.9.10) takes the
// system properties of the pin's JVM (rules_jvm_external 6.1 and 7.3 pass
// System.getProperties() to the session; the DefaultArtifactDescriptorReader
// of Maven 3.9.6 and 3.9.10 makes them the system properties of a
// dependency's POM, read in the sources, #178):
// the values of the -D options of its JVM (pinProperties) that jvmup takes
// (safePOMProperty) but those the JVM keeps its own of, and the names of
// all of them. Its environment variables are not among them.
func (b *bazelSetup) pinPOMProperties() (values map[string]string, defined map[string]bool) {
	values, defined = map[string]string{}, map[string]bool{}
	for k, p := range b.pinProperties() {
		defined[k] = true
		if safePOMProperty(k) && !jvmKeeps(k) {
			values[k] = p.value
		}
	}
	return values, defined
}

// pomFields are the unprefixed names Maven fills from the requested POM
// itself, after the properties and system properties.
var pomFields = []string{"groupId", "artifactId", "version", "packaging", "parent.groupId", "parent.artifactId", "parent.version"}

// mavenPOMEnv returns the names of pomFields that are environment variables
// of a Maven build. Maven before 3.10 fills an unprefixed placeholder from
// the environment variable of that name after the system properties, so
// such a variable wins over the POM's own ${version} (checked with Maven
// 3.8.8 and 3.9.16; 3.10.3 and 4.0.0-rc-7 take no environment variable,
// #155). One exported empty wins too, with its empty value (version= gave
// Maven 3.8.8 and 3.9.16 an empty ${version}, #168); a shell rc file's
// export counts, and so does a variable an rc file may change in a way
// jvmup cannot tell (jvmEnv). Only the names are kept, never the values. On
// Windows Maven keeps the names in upper case, which none of these is:
// nil, as when the build is not a Maven build.
func mavenPOMEnv(opts Options, env mavenEnv) map[string]bool {
	if opts.Tool != "maven" || env.goos == "windows" {
		return nil
	}
	names := map[string]bool{}
	for _, name := range pomFields {
		if _, set := env.jvmEnv(name); set != no {
			names[name] = true
		}
	}
	return names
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
