package scalacli

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

type build struct {
	scala, platform, nativeVersion string
	scalaLine                      *model.Source
	deps                           []model.Dependency
	repos                          []model.Repository
	warnings                       []string
	// credentials are the users and passwords of repository URLs, which
	// scala-cli sends as written (observed with scala-cli 1.19.0).
	credentials []model.Credential
}

func newBuild() *build { return &build{} }

// settings records the values every dependency's name depends on. The
// first declaration wins.
func (b *build) settings(d directive) {
	if len(d.values) == 0 {
		return
	}
	switch d.key {
	case "scala":
		if b.scala == "" {
			b.scala = d.values[0]
			b.scalaLine = &model.Source{File: d.file, Line: d.line}
		}
	case "platform", "platforms":
		if b.platform == "" {
			b.platform = d.values[0]
		}
	case "native-version", "nativeVersion":
		if b.nativeVersion == "" {
			b.nativeVersion = d.values[0]
		}
	}
}

// binary is the Scala binary version. scala-cli defaults to Scala 3, and
// tags such as lts, 3.nightly or 2.nightly name the newest of a series.
func (b *build) binary() string {
	parts := strings.Split(b.scala, ".")
	switch {
	case b.scala == "" || !digits(parts[0]) || parts[0] == "3":
		return "3"
	case parts[0] == "2" && (len(parts) == 1 || !digits(parts[1])):
		return "2.13"
	}
	return extract.ScalaBinary(b.scala)
}

var fullVersion = regexp.MustCompile(`^\d+\.\d+\.\d+([-+][\w.-]*)?$`)

// fullScala reports whether the declared Scala version is a full one.
func (b *build) fullScala() bool { return fullVersion.MatchString(b.scala) }

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// platformSuffix is the artifact suffix of the default platform: sjs1 for
// Scala.js 1.x, native0.5 for the Scala Native version scala-cli uses.
func (b *build) platformSuffix() string {
	switch b.platform {
	case "scala-js", "js":
		return "sjs1"
	case "scala-native", "native":
		if parts := strings.SplitN(b.nativeVersion, ".", 3); len(parts) >= 2 {
			return "native" + parts[0] + "." + parts[1]
		}
		return "native0.5"
	}
	return ""
}

func (b *build) directive(d directive) error {
	src := &model.Source{File: d.file, Line: d.line}
	prefix, key, scoped := strings.Cut(d.key, ".")
	if !scoped {
		prefix, key = "", d.key
	}
	switch key {
	case "dep", "deps", "dependency", "dependencies":
		scope := ""
		switch prefix {
		case "":
			if d.test {
				scope = "test"
			}
		case "test", "compileOnly", "scalafix":
			scope = prefix
		default:
			return nil
		}
		for _, v := range d.values {
			if err := b.dependency(v, scope, src); err != nil {
				return fmt.Errorf("%s:%d: %v", d.file, d.line, err)
			}
		}
	case "toolkit":
		if len(d.values) > 0 && (prefix == "" || prefix == "test") {
			b.toolkit(d.values[0], prefix == "test" || d.test, src)
		}
	case "repository", "repositories", "repo", "repos":
		if prefix == "" {
			for _, v := range d.values {
				b.repository(v, src)
			}
		}
	case "scala":
		if prefix == "" && b.scalaLine != nil && *src == *b.scalaLine {
			b.language(src)
		}
	}
	return nil
}

// dependency parses Coursier-style coordinates: org:name:v, org::name:v
// (binary), org:::name:v (full) and a trailing ::v for the platform suffix.
// Parameters after a comma (exclude=..., url=...) are dropped.
func (b *build) dependency(coord, scope string, src *model.Source) error {
	s, _, _ := strings.Cut(coord, ",")
	parts := strings.Split(s, ":")
	i, colons := 1, 0
	for i < len(parts) && parts[i] == "" {
		colons++
		i++
	}
	if parts[0] == "" || colons > 2 || i >= len(parts) || parts[i] == "" {
		return fmt.Errorf("invalid dependency %q", coord)
	}
	name := parts[i]
	i++
	platform := false
	if i < len(parts) && parts[i] == "" {
		platform = true
		i++
	}
	if i != len(parts)-1 || parts[i] == "" {
		return fmt.Errorf("invalid dependency %q: expected org::name:version", coord)
	}
	cross := []string{"", "binary", "full"}[colons]
	b.add(parts[0], name, parts[i], cross, platform, scope, src)
	return nil
}

func (b *build) add(group, name, v, cross string, platform bool, scope string, src *model.Source) {
	suffix := ""
	if platform {
		suffix = b.platformSuffix()
	}
	scalaVersion := b.binary()
	if cross == "full" && b.fullScala() {
		scalaVersion = b.scala
	}
	d := model.Dependency{Group: group, Artifact: extract.ScalaArtifact(name, scalaVersion, cross, suffix),
		Version: v, Scope: scope, Source: src}
	if d.Artifact != name {
		d.Name = name
	}
	switch {
	case cross == "binary" && platform:
		d.CrossVersion = "platform"
	case cross != "":
		d.CrossVersion = cross
	}
	switch {
	case cross == "full" && !b.fullScala():
		d.UncheckedReason = "full Scala version not declared"
	case scope == "scalafix" && cross != "":
		d.UncheckedReason = "scalafix rule: the Scala suffix depends on scalafix"
	case strings.HasPrefix(v, "latest.") && !version.IsDynamic(v):
		d.UncheckedReason = "dynamic version"
	}
	b.deps = append(b.deps, d)
}

// toolkit expands `using toolkit [org:]version` to org::toolkit::version
// and org::toolkit-test::version, as scala-cli does.
func (b *build) toolkit(value string, test bool, src *model.Source) {
	flavor, v, found := strings.Cut(value, ":")
	if !found {
		flavor, v = "", value
		switch value {
		case "scala", "typelevel", "org.scala-lang", "org.typelevel":
			flavor, v = value, "default"
		}
	}
	org := flavor
	switch flavor {
	case "", "scala", "toolkit":
		org = "org.scala-lang"
	case "typelevel":
		org = "org.typelevel"
	}
	if v == "latest" {
		v = "latest.release"
	}
	add := func(name, scope string) {
		b.add(org, name, v, "binary", true, scope, src)
		if v == "default" {
			b.deps[len(b.deps)-1].UncheckedReason = "toolkit version 'default' is fixed by the scala-cli release"
		}
	}
	if !test {
		add("toolkit", "")
	}
	add("toolkit-test", "test")
}

// language reports the Scala library for a full JVM Scala version.
func (b *build) language(src *model.Source) {
	if !b.fullScala() || b.platformSuffix() != "" {
		return
	}
	d := model.Dependency{Group: "org.scala-lang", Artifact: "scala-library", Version: b.scala, Kind: model.KindScala, Source: src}
	if b.binary() == "3" {
		d.Artifact, d.Name, d.CrossVersion = "scala3-library_3", "scala3-library", "binary"
	}
	b.deps = append(b.deps, d)
}

// Coursier repository shorthands that resolve to one Maven repository.
var shorthands = map[string]string{
	"jitpack":           "https://jitpack.io/",
	"jcenter":           "https://jcenter.bintray.com/",
	"gcs":               "https://maven-central.storage-download.googleapis.com/maven2/",
	"gcs-eu":            "https://maven-central-eu.storage-download.googleapis.com/maven2/",
	"gcs-asia":          "https://maven-central-asia.storage-download.googleapis.com/maven2/",
	"scala-integration": "https://scala-ci.typesafe.com/artifactory/scala-integration/",
	"scala-nightlies":   "https://scala-ci.typesafe.com/artifactory/scala-integration/",
}

// Shorthands with a name after the colon, e.g. sonatype:snapshots.
var prefixed = map[string]string{
	"central:":      "https://central.sonatype.com/repository/",
	"sonatype:":     "https://oss.sonatype.org/content/repositories/",
	"sonatype-s01:": "https://s01.oss.sonatype.org/content/repositories/",
	"bintray:":      "https://dl.bintray.com/",
	"typesafe:":     "https://repo.typesafe.com/typesafe/",
	"sbt-maven:":    "https://repo.scala-sbt.org/scalasbt/maven-",
	"apache:":       "https://repository.apache.org/content/repositories/",
}

func (b *build) repository(v string, src *model.Source) {
	where := fmt.Sprintf("%s:%d", src.File, src.Line)
	switch v {
	case "central":
		b.addRepo(model.MavenCentral)
		return
	case "clojars":
		b.addRepo(model.Clojars)
		return
	case "google":
		b.addRepo(model.GoogleMaven)
		return
	case "snapshots":
		// scala-cli expands this to the Central Portal snapshots and the
		// Scala 3 nightlies.
		b.addRepo(model.Repository{ID: "central-snapshots", URL: "https://central.sonatype.com/repository/maven-snapshots/"})
		b.addRepo(model.Repository{ID: "scala3-nightlies", URL: "https://repo.scala-lang.org/artifactory/maven-nightlies/"})
		return
	case "ivy2Local", "ivy2local", "m2Local", "m2local":
		return // local repositories cannot be looked up
	}
	if u, ok := shorthands[v]; ok {
		b.addRepo(model.Repository{ID: v, URL: u})
		return
	}
	for _, p := range []string{"ivy:", "bintray-ivy:", "typesafe:ivy-", "sbt-plugin:"} {
		if strings.HasPrefix(v, p) {
			b.warnings = append(b.warnings, fmt.Sprintf("%s: Ivy repository %s is not supported; dependencies only available there are reported as not found", where, redact.URL(v)))
			return
		}
	}
	for p, base := range prefixed {
		if name, ok := strings.CutPrefix(v, p); ok && name != "" {
			if p == "bintray:" && !strings.Contains(name, "/") {
				name += "/maven"
			}
			b.addRepo(model.Repository{ID: v, URL: base + name + "/"})
			return
		}
	}
	u, err := redact.Repository(v)
	switch {
	case redact.Refused(err):
		b.warnings = append(b.warnings, fmt.Sprintf("%s: %v", where, err))
	case err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
		b.addRepo(model.Repository{ID: extract.HostID(u), URL: redact.RepositoryURL(v, u)})
		if user, password, _, ok := buildfiles.RawUserinfo(v); ok {
			b.credentials = append(b.credentials, model.Credential{RepositoryID: extract.HostID(u), Host: strings.ToLower(u.Host),
				Username: user, Password: password, Source: "the repository URL at " + where})
		}
	case err == nil && u.Scheme == "file":
		// a local repository
	default:
		b.warnings = append(b.warnings, fmt.Sprintf("%s: unrecognised repository %s", where, redact.URL(v)))
	}
}

func (b *build) addRepo(r model.Repository) {
	for _, have := range b.repos {
		if strings.TrimSuffix(have.URL, "/") == strings.TrimSuffix(r.URL, "/") {
			return
		}
	}
	b.repos = append(b.repos, r)
}

// repositories puts Coursier's default, Maven Central, before the declared
// ones; scala-cli adds declared repositories to the defaults.
func (b *build) repositories() []model.Repository {
	out := []model.Repository{model.MavenCentral}
	for _, r := range b.repos {
		if r != model.MavenCentral {
			out = append(out, r)
		}
	}
	return out
}
