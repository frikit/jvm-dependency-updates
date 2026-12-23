package metadata

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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

// maxParents bounds the parent POMs read to resolve one property.
const maxParents = 4

var pomProperty = regexp.MustCompile(`\$\{([^{}]+)\}`)

// MavenPrerequisite returns the lowest Maven version that the POM of
// group:artifact:version requires in <prerequisites><maven>, which
// versions-maven-plugin also reads. Properties are resolved from the POM and
// up to four parent POMs in the same repository. It returns "" when the POM
// is absent, declares no prerequisite (prerequisites are not inherited) or
// the value cannot be resolved or is not a version; an error only when a POM
// could not be read.
func (c *Client) MavenPrerequisite(ctx context.Context, repo model.Repository, group, artifact, version string) (string, error) {
	if repo.Ivy() {
		return "", nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, version)
	if doc == nil || err != nil || doc.prerequisite == "" {
		return "", err
	}
	value, err := c.resolve(ctx, repo, group, artifact, version, doc, doc.prerequisite)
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
func (c *Client) ScalaLibrary(ctx context.Context, repo model.Repository, group, artifact, ver string) (ScalaLibraries, error) {
	var found ScalaLibraries
	if repo.Ivy() {
		return found, nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, ver)
	if doc == nil || err != nil {
		return found, err
	}
	for _, lib := range doc.scalaLibraries {
		value, err := c.resolve(ctx, repo, group, artifact, ver, doc, lib.version)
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

// resolve replaces the ${property} references in value, a value of doc,
// the POM of group:artifact:version, from the POM and up to four parent
// POMs in the same repository, in Maven's order: project.version and the
// other project.* and pom.* values first, then the properties, then the
// unprefixed version, groupId and artifactId. It returns "" when a
// reference cannot be resolved or the value grows past maxResolved, with
// the error of a parent POM that could not be read.
func (c *Client) resolve(ctx context.Context, repo model.Repository, group, artifact, version string, doc *pomDoc, value string) (string, error) {
	// chain holds the POM and the parents read so far.
	chain := []*pomDoc{doc}
	var readErr error
	property := func(name string) (string, bool) {
		for i := 0; ; i++ {
			if i == len(chain) {
				last := chain[i-1]
				if i > maxParents || last.parent.artifact == "" || readErr != nil {
					return "", false
				}
				parent, err := c.pom(ctx, repo, last.parent.group, last.parent.artifact, last.parent.version)
				if parent == nil || err != nil {
					readErr = err
					return "", false
				}
				chain = append(chain, parent)
			}
			if v, ok := chain[i].properties[name]; ok {
				return v, true
			}
		}
	}
	lookup := func(name string) (string, bool) {
		// Built-in values are the requested POM's, also in a parent's properties.
		switch name {
		case "project.version", "pom.version":
			return version, true
		case "project.groupId", "pom.groupId":
			return group, true
		case "project.artifactId", "pom.artifactId":
			return artifact, true
		case "project.parent.version", "pom.parent.version":
			return doc.parent.version, doc.parent.version != ""
		}
		if v, ok := property(name); ok || readErr != nil {
			return v, ok
		}
		switch name {
		case "version":
			return version, true
		case "groupId":
			return group, true
		case "artifactId":
			return artifact, true
		case "parent.version":
			return doc.parent.version, doc.parent.version != ""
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
