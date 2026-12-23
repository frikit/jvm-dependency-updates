// Package model defines the build-tool-neutral dependency model that every
// exporter produces and the core consumes. It is also the JSON contract for
// third-party adapters: any tool that writes this JSON can be checked with
// `jvmup check --model file.json`.
package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// SchemaVersion is the version of the JSON contract written by exporters.
const SchemaVersion = 1

// Dependency kinds.
const (
	KindLibrary  = "library"  // an ordinary library dependency
	KindPlugin   = "plugin"   // a build plugin (sbt plugin, Gradle plugin, Maven plugin, Mill plugin)
	KindBOM      = "bom"      // an imported BOM / Gradle platform
	KindBuildDep = "build"    // a dependency of the build itself (meta-build, buildscript classpath)
	KindScala    = "language" // the language library itself (scala-library, scala3-library, kotlin-stdlib)
)

// Project is the whole exported build.
type Project struct {
	SchemaVersion int      `json:"schemaVersion"`
	Tool          string   `json:"tool"`                  // sbt | mill | maven | gradle | <adapter name>
	ToolVersion   string   `json:"toolVersion,omitempty"` // e.g. 1.9.9
	Root          string   `json:"root,omitempty"`        // absolute project directory
	Modules       []Module `json:"modules"`
	// BazelResolver is the resolver of a Bazel build's maven.install tags
	// (coursier, maven or gradle), "" when not known (a model written
	// before it was recorded): it decides how the lookups send coursier's
	// credentials, and their proxies and mirrors.
	BazelResolver string `json:"bazelResolver,omitempty"`
	// RulesJVMExternal is the rules_jvm_external version of a Bazel build
	// (BuildConfig.RulesJVMExternal), "" when not known: it decides which
	// JDK's net.properties and which proxy rules the lookups follow, so
	// jvmup check --model takes it as jvmup check does. Not a secret.
	RulesJVMExternal string `json:"rulesJvmExternal,omitempty"`
	// CoursierVersion is the coursier a Pants build runs ([coursier].version
	// without its "v", else the default of its Pants version), "" when not
	// known: it decides how the lookups retry and send coursier's
	// credentials. Neither holds a secret.
	CoursierVersion string `json:"coursierVersion,omitempty"`
	// JekaEngine is the dependency engine a JeKa build resolves with:
	// "ivy" (Apache Ivy, the default of JeKa 0.11.73 and 0.11.74) or
	// "native" (the default from 0.11.75, the only one from 0.11.78), as
	// jeka.dep.engine and ToolVersion choose it; "" when not known (taken
	// as native). It decides how the lookups retry. It holds no secret.
	JekaEngine string `json:"jekaEngine,omitempty"`
	// Stop says why the build tool stops before it resolves anything, for
	// a reason the exporter found in the build's files; "" when there is
	// none. For Bazel: a MODULE.bazel.lock it refuses, cannot parse or
	// crashes at, Bzlmod and WORKSPACE both turned off, or a .bazelrc
	// option it does not know. Bazelisk's own stop is not kept here: jvmup
	// check --model reads it again. Every lookup then fails with it, and
	// every dependency is unchecked, as in the check that exported the
	// model. Not a secret.
	Stop     string   `json:"stop,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Errors say the model is partial: the exporter could not read the
	// whole build (Maven failed, and the POM files were read instead). A
	// check reports them with its own errors and exits 2, so a model saved
	// by jvmup export and checked later is never taken for a full one.
	Errors []string `json:"errors,omitempty"`
	// Build is what the build tool resolved for jvmup's own lookups, such
	// as repository credentials. It is never part of a model or a report:
	// jvmup export and check --model do not carry it.
	Build *BuildConfig `json:"-"`
}

// BuildConfig is configuration the build tool itself resolved while it was
// exported. It holds secrets: it is never encoded, and its String hides them.
type BuildConfig struct {
	// Credentials are the repository credentials the build tool would send.
	Credentials []Credential
	// MavenSettings is Maven's effective settings.xml (help:effective-settings,
	// with passwords), as Maven merged it from every settings source it read.
	MavenSettings []byte
	// ProxyProperties are the proxy system properties (https.proxyHost,
	// socksProxyHost and the like) of the JVM the build tool ran in, read
	// inside it, so they cover every place the tool takes JVM options from.
	// Nil when the exporter did not report them. May hold a proxy password.
	ProxyProperties JVMProperties
	// AppendedProperties are the Java system properties the build tool
	// sets itself once its JVM started, over those it started with: the
	// -D options of JeKa's jeka.cmd._append properties. Nil when there are
	// none or the exporter did not read them. May hold a proxy password.
	AppendedProperties JVMProperties
	// JavaHome is the JDK the build tool runs on, when the exporter can
	// tell without running it: JeKa's, as its launcher picks it. jvmup
	// reads that JDK's conf/net.properties, as the tool's JVM does. Empty
	// when not known.
	JavaHome string
	// MavenHome is the installation of the Maven that ran the build (its
	// "Maven home"), whose conf/settings.xml is the global settings file
	// unless -gs names another. Empty when not known: the settings file of
	// the wrapper's distribution or of mvn on PATH is then read.
	MavenHome string
	// MavenCommand is the command that ran the Maven build (./mvnw, mvn,
	// or --command's), "" when not known. With MavenHome it names the
	// Maven whose rc files set MAVEN_OPTS, MAVEN_ARGS and JAVA_HOME.
	MavenCommand string
	// MavenJavaVersion is the version of the Java the Maven build ran on,
	// as mvn -v said it (java.version: "21.0.5"), or, when the wrapper
	// named the Maven version and mvn -v did not run, as JAVA_HOME's
	// release file does; "" when not known.
	MavenJavaVersion string
	// MavenSystemProperties are system properties of the JVM the Maven
	// build ran in, as far as mvn -v shows them exactly (java.version,
	// java.vendor, java.home, maven.version, maven.home, os.name,
	// os.version, os.arch), the specification and class versions that
	// follow from java.version, and the separators of the system it ran
	// on; when the wrapper named
	// the version and mvn -v did not run, that version and what JAVA_HOME
	// tells. Nil when not known. Placeholders in a dependency's POM are
	// filled from them.
	MavenSystemProperties JVMProperties
	// RulesJVMExternal is the rules_jvm_external version a Bazel build
	// names in MODULE.bazel or WORKSPACE, "" when it is not known. It
	// decides the proxies and mirrors of the lookups. BazelResolvers names,
	// by repository ID, the resolver of the installs that list it, when
	// they agree: its lookups then use that resolver's proxies, mirrors and
	// credentials (Project.BazelResolver is the build's). BazelMixedResolvers
	// marks one whose installs use different resolvers: it is looked up
	// with the build resolver's proxies and mirrors, and no resolver's own
	// credentials.
	RulesJVMExternal string
	BazelResolvers   map[string]string
	// BazelNetrcModules names the modules (installs) whose coursier reads
	// ~/.netrc (use_credentials_from_home_netrc_file = True): a ~/.netrc
	// that stops it leaves their dependencies unchecked.
	BazelNetrcModules []string
	// BazelNetrc names, by repository ID, the repositories of a Bazel build
	// whose lookups read ~/.netrc, and how: "coursier" for those of the
	// installs that run coursier with use_credentials_from_home_netrc_file
	// = True, "resolver" for those of the maven and gradle resolvers, which
	// always read it. Other repositories get nothing from ~/.netrc.
	BazelNetrc map[string]string
	// Stop says why the build tool stops before it resolves anything, ""
	// when it does not: every lookup then fails with that reason.
	Stop string
}

// BazelMixedResolvers is the BazelResolvers value of a repository whose
// installs use different resolvers.
const BazelMixedResolvers = "mixed"

// JVMProperties are JVM system properties by name. They may hold a
// password, so String and GoString name the keys only.
type JVMProperties map[string]string

func (j JVMProperties) String() string {
	keys := make([]string, 0, len(j))
	for k := range j {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return "JVMProperties" + fmt.Sprint(keys)
}

func (j JVMProperties) GoString() string { return j.String() }

func (b *BuildConfig) String() string { return "BuildConfig{...}" }

func (b *BuildConfig) GoString() string { return b.String() }

// Credential is a username and password the build tool sends to a
// repository, matched by repository ID or, when RepositoryID is empty, by
// host.
type Credential struct {
	RepositoryID string
	Host         string // host or host:port, compared case-insensitively
	Username     string
	Password     string
	// Headers are HTTP headers sent with every request to the repository,
	// such as a token (bleep's header authentication). Their values are
	// secrets. An Authorization header replaces the username and password.
	Headers map[string]string
	// ExtraAuthorization is a second Authorization header, sent after Basic
	// authentication (or an Authorization in Headers) instead of being
	// replaced by it: JeKa sends a named repository both, and a URL
	// repository its Basic authentication twice. A secret.
	ExtraAuthorization string
	// Realm and Optional hold the username, password and headers back from
	// the first request, as coursier does with an Authentication (bleep's
	// realm and optional). Optional ones are sent once the repository
	// answers with a 4xx other than 408 and 429; with a Realm, only once
	// that answer is a Basic challenge for exactly this realm.
	Realm    string
	Optional bool
	// Ivy marks Apache Ivy's <credentials> (Ant's ivysettings.xml, Groovy's
	// grapeConfig.xml): they go only to repositories the tool reads through
	// Ivy (Repository.Client), and only after a 401 whose Basic challenge
	// names exactly Realm, as Ivy's CredentialsStore looks up realm@host;
	// an empty or blank Realm answers a challenge that names none or a
	// blank one. A host may have one entry per realm.
	Ivy bool
	// Client, when set, gives the entry only to repositories read with
	// that client (Repository.Client, ClientScalafmtDynamic).
	Client string
	// RepositoryScope, with RepositoryID, gives the entry only to the
	// repository of that ID and Repository.Scope.
	RepositoryScope string
	// RepositoryURL, when set with RepositoryID, gives the entry only to the
	// repository at that URL, as scalafmt-dynamic attaches it to one
	// repository object, not to another of the same ID, host and scope
	// (the Maven Central its coursier asks by default).
	RepositoryURL string
	// RepositoryURLCredentials, with RepositoryURL, says that the URL as the
	// build declared it had user information or credential parameters,
	// which extract.MoveUserinfo took out of RepositoryURL as out of the
	// model's: the entry goes only to a declaration whose URL had them
	// (Repository.URLUserinfo, QueryCredentials).
	RepositoryURLCredentials bool
	// CoursierRedirects follows a coursier Authentication on a redirect: the
	// credentials are dropped on every redirect, to the same host too, unless
	// PassOnRedirect is set and the new location is https://, or http://
	// with HTTPSOnly false. Without it they stay with the same host, port
	// and scheme. PassOnRedirect and HTTPSOnly are the Authentication's
	// options of those names.
	CoursierRedirects bool
	PassOnRedirect    bool
	HTTPSOnly         bool
	// FromURL, when set, is the URL of the repository with ID RepositoryID,
	// without user information, that Username and Password were written
	// into (https://user:password@host/m2): they are kept as written,
	// percent escapes included, and go only to that repository, as the
	// build tool sends a URL's user information: percent-decoded, as
	// written or not at all, and before or after its other credentials
	// (internal/metadata decides by tool). extract.MoveUserinfo puts them
	// here, so that the model never carries them.
	FromURL string
	// Query, with FromURL, is the query of that repository's URL as
	// written, credential parameters included (?access_token=...), which
	// extract.MoveUserinfo takes out of the model's URL: the lookups send it
	// in place of the URL's query, where the build tool puts it.
	Query string
	// Source says where the build tool took them from, for messages,
	// e.g. "Gradle's credentials for repository corp".
	Source string
	// Unsent marks credentials the build tool holds for the repository but
	// never sends: Gradle's HTTP header credentials without an
	// HttpHeaderAuthentication. Nothing goes, and no other source takes
	// their place, but Gradle keeps a proxy's answer for the repository as
	// it does for one with credentials it sends.
	Unsent bool
	// DigestOnly, with Unsent, says why nothing goes: the build tool
	// answers only a Digest challenge with them (Gradle with a
	// DigestAuthentication and no BasicAuthentication), which jvmup cannot
	// send.
	DigestOnly bool
	// AfterBasic holds the username and password back from the first
	// request until the repository answers with a 401 that asks for Basic
	// authentication, as the tool reads challenges; they then go to the URL
	// that asked, on the repository's scheme, host and port only: Gradle's
	// for a repository whose authentication { } has no BasicAuthentication.
	AfterBasic bool
	// Fails, when set, says why every request of the build tool to the
	// repository fails, or goes in a form jvmup cannot send: Gradle with an
	// HttpHeaderAuthentication and user information in the repository URL
	// fails before it sends anything, and sends HTTP header credentials with
	// an empty name as a header line HTTP does not allow. Nothing goes, and
	// no other source takes their place: the lookup fails with this reason.
	// Never a secret.
	Fails string
}

// Equal reports whether two credentials are the same, headers included.
func (c Credential) Equal(o Credential) bool {
	return c.RepositoryID == o.RepositoryID && c.Host == o.Host && c.Username == o.Username &&
		c.Password == o.Password && c.Source == o.Source && maps.Equal(c.Headers, o.Headers) &&
		c.ExtraAuthorization == o.ExtraAuthorization && c.Realm == o.Realm && c.Optional == o.Optional &&
		c.Ivy == o.Ivy && c.Client == o.Client && c.RepositoryScope == o.RepositoryScope && c.RepositoryURL == o.RepositoryURL && c.RepositoryURLCredentials == o.RepositoryURLCredentials &&
		c.CoursierRedirects == o.CoursierRedirects && c.PassOnRedirect == o.PassOnRedirect && c.HTTPSOnly == o.HTTPSOnly &&
		c.FromURL == o.FromURL && c.Query == o.Query && c.Unsent == o.Unsent && c.DigestOnly == o.DigestOnly &&
		c.AfterBasic == o.AfterBasic && c.Fails == o.Fails
}

// Empty reports whether nothing would be sent: no username and no header.
func (c Credential) Empty() bool { return c.Username == "" && len(c.Headers) == 0 }

func (c Credential) String() string {
	return "Credential{" + c.RepositoryID + " " + c.Host + " " + c.Source + "}"
}

func (c Credential) GoString() string { return c.String() }

// Module is one sub-project / module / Gradle project.
type Module struct {
	Name string `json:"name"`
	// Build names the nested build the module belongs to, such as a Gradle
	// included build (":build-logic") or ":buildSrc". Empty for the main build.
	Build              string       `json:"build,omitempty"`
	ScalaVersion       string       `json:"scalaVersion,omitempty"`
	ScalaBinaryVersion string       `json:"scalaBinaryVersion,omitempty"`
	CrossBuilds        []CrossBuild `json:"crossBuilds,omitempty"` // the other crossScalaVersions entries
	Dependencies       []Dependency `json:"dependencies"`
	// Repositories used for library lookups. Empty means "none declared"; the
	// exporter is responsible for adding the build tool's implicit defaults
	// (for example Maven Central for sbt, Maven and Mill).
	Repositories []Repository `json:"repositories,omitempty"`
	// PluginRepositories used for dependencies of kind plugin / build. If
	// empty, Repositories is used.
	PluginRepositories []Repository `json:"pluginRepositories,omitempty"`
	// RepositoriesIncomplete, when non-empty, says why the module may also
	// resolve from repositories the lists above leave out (a Mill
	// repositoriesTask jvmup could not read). A dependency none of the
	// listed repositories has is then unchecked with this reason, not
	// missing: it may well be in one of the others.
	RepositoriesIncomplete string `json:"repositoriesIncomplete,omitempty"`
	// PluginRepositoriesIncomplete, when non-empty, says why the module's
	// plugins and build dependencies may also resolve from plugin
	// repositories that PluginRepositories leaves out: the build declared
	// them, but jvmup does not search them (a URL whose host a password may
	// have given). One that none of the listed plugin repositories has is
	// then unchecked with this reason, not missing; with PluginRepositories
	// empty, all of them are unchecked with it, and are never looked up in
	// Repositories, which the build does not use for them.
	PluginRepositoriesIncomplete string `json:"pluginRepositoriesIncomplete,omitempty"`
	// RepositoriesIncompleteLibrariesOnly says that RepositoriesIncomplete
	// is about the library repositories alone, and PluginRepositoriesIncomplete
	// speaks for the plugin repositories. jvmup 0.10.10 to 0.12.1 wrote the
	// reason of a refused plugin repository into RepositoriesIncomplete;
	// without this, a check reads RepositoriesIncomplete as covering the
	// plugin repositories too.
	RepositoriesIncompleteLibrariesOnly bool `json:"repositoriesIncompleteLibrariesOnly,omitempty"`
}

// CrossBuild is the module evaluated at another crossScalaVersions entry.
// Dependencies is the full list declared for that Scala version, including
// the ones identical to the module's own list.
type CrossBuild struct {
	ScalaVersion       string       `json:"scalaVersion"`
	ScalaBinaryVersion string       `json:"scalaBinaryVersion,omitempty"`
	Dependencies       []Dependency `json:"dependencies"`
}

// Dependency is one declared dependency.
type Dependency struct {
	// Group and Artifact are the PHYSICAL coordinate to look up in a Maven
	// layout repository, i.e. Artifact already carries any cross-version
	// suffix such as cats-core_2.13 or sbt-scalafmt_2.12_1.0.
	Group    string `json:"group"`
	Artifact string `json:"artifact"`
	// Name is the declared artifact name before cross-versioning (cats-core).
	// Optional; defaults to Artifact in reports.
	Name string `json:"name,omitempty"`
	// Version is the declared version or selector (1.2.3, [1.0,2.0), latest.release, 1.+).
	Version string `json:"version"`
	Kind    string `json:"kind,omitempty"`  // see Kind* constants, default library
	Scope   string `json:"scope,omitempty"` // compile, test, provided, runtime, implementation, testImplementation...
	// CrossVersion is informational: none | binary | full | platform | for3use2_13 ...
	CrossVersion string `json:"crossVersion,omitempty"`
	// ManagedBy names the BOM/platform/plugin/property that owns the version, when known.
	ManagedBy string  `json:"managedBy,omitempty"`
	Source    *Source `json:"source,omitempty"`
	// IvyModule is the path below the organisation directory in an Ivy-layout
	// repository, e.g. "sbt-auto-build/scala_2.12/sbt_1.0" for an sbt 1 plugin.
	// Defaults to Artifact. Only used with Repository.Layout "ivy".
	IvyModule string `json:"ivyModule,omitempty"`
	// UncheckedReason, when non-empty, tells the core not to look this
	// dependency up and to report it as unchecked with this reason (local
	// project, file dep, dynamic version the exporter could not resolve, ...).
	// jvmup 0.6 and earlier called it "unchecked"; that name is refused.
	UncheckedReason string `json:"uncheckedReason,omitempty"`
}

// UnmarshalJSON refuses the field name of jvmup 0.6 and earlier,
// "unchecked", which 0.7.0 renamed "uncheckedReason". Ignoring it, as
// unknown fields are, would look the dependency up after all.
func (d *Dependency) UnmarshalJSON(data []byte) error {
	type plain Dependency
	var v struct {
		plain
		Unchecked json.RawMessage `json:"unchecked"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v.Unchecked != nil {
		return renamed("unchecked", "uncheckedReason")
	}
	*d = Dependency(v.plain)
	return nil
}

func renamed(old, now string) error {
	return fmt.Errorf("the model field %q was renamed %q in jvmup 0.7.0: export the model again, or rename the field", old, now)
}

// Source points at the declaration, when the exporter knows it.
type Source struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
}

// Repository layouts (Repository.Layout). "" and "maven" are the Maven
// layout.
const (
	// LayoutIvy is sbt's ivyStylePatterns:
	// [organisation]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)[revision]/...
	LayoutIvy = "ivy"
	// LayoutIvyOrgPath is an Ivy repository whose revisions are folders
	// [orgPath]/[module]/[revision]/ (the group's dots as slashes, as in the
	// Maven layout), with no maven-metadata.xml and no POMs.
	LayoutIvyOrgPath = "ivy-orgpath"
)

// Repository is a Maven-layout repository, or an Ivy one (see the Layout*
// constants).
type Repository struct {
	ID     string `json:"id,omitempty"`
	URL    string `json:"url"`
	Layout string `json:"layout,omitempty"` // "" or "maven" (default) | "ivy" | "ivy-orgpath"
	// Content limits the modules the build looks up in this repository, as
	// Gradle's content filters (content { }, mavenContent { },
	// exclusiveContent { }) do. Nil means every module.
	Content *RepositoryContent `json:"content,omitempty"`
	// Client names the HTTP client the build tool reads this repository
	// with when it is not the tool's usual one (the Client* constants):
	// Apache Ivy's, in Groovy Grape, Ant's Ivy and an sbt project with
	// useCoursier := false. It decides how credentials are sent. Empty for
	// the tool's usual client, which a value jvmup does not know stands
	// for.
	Client string `json:"client,omitempty"`
	// QueryCredentials names, comma-separated, the credential parameters
	// the build wrote into the query of URL (?access_token=...), which the
	// model leaves out; their values stay in Project.Build, which is never
	// encoded. A model read back without them searches the repository
	// without them, and says so.
	QueryCredentials string `json:"queryCredentials,omitempty"`
	// URLUserinfo says that the build wrote user information into URL,
	// which Project.Build holds: a declaration of the same repository
	// without it is another lookup, which gets none.
	URLUserinfo bool `json:"-"`
	// Scope tells apart lookups of one repository ID and URL that send
	// different credentials (Credential.RepositoryScope): sbt-scalafmt
	// before 2.6 sends each project's own. It is not part of the model's
	// JSON, which carries no credentials.
	Scope string `json:"-"`
}

// Repository clients (Repository.Client).
const (
	// ClientIvy is Apache Ivy over the JDK's HTTP client: the username and
	// password, from any source, go as ISO-8859-1, or as UTF-8 when the
	// repository's challenge asks for charset="UTF-8"; a URL's userinfo is
	// not sent.
	ClientIvy = "ivy"
	// ClientIvyHTTPClient is Apache Ivy 2.5 or later over Apache
	// HttpClient 4, which it uses when HttpClient is on its class path: the
	// username and password go as US-ASCII, whatever the challenge asks
	// for; a URL's userinfo is not sent.
	ClientIvyHTTPClient = "ivy-httpclient"
	// ClientScalafmtDynamic is the coursier that sbt-scalafmt before 2.6
	// downloads scalafmt with (scalafmt-dynamic): a repository gets only
	// the credentials keyed to it with this client (Credential.Client),
	// on the first request, and coursier's own; not the build's others.
	ClientScalafmtDynamic = "scalafmt-dynamic"
	// ClientJBang and ClientKotlinScript mark, in a scripts build, the
	// repositories that JBang and Kotlin's script runner read. Both read
	// them as the tool's usual client does (maven-resolver over Apache
	// HttpClient), but in JVMs of their own, which their launchers start
	// with options of their own (JBANG_JAVA_OPTIONS, kotlinc's
	// JAVA_OPTS) that may name a SOCKS proxy. JBang's maven-resolver 2
	// (through MIMA) does not follow a redirect from https to http, which
	// Kotlin's maven-resolver 1.9 follows.
	ClientJBang        = "jbang"
	ClientKotlinScript = "kotlin-script"
)

// ReadByIvy reports whether the build tool reads the repository through
// Apache Ivy (Client).
func (r Repository) ReadByIvy() bool { return r.Client == ClientIvy || r.Client == ClientIvyHTTPClient }

// Ivy reports whether the repository has an Ivy layout: it lists revisions
// as folders and has no maven-metadata.xml or POMs.
func (r Repository) Ivy() bool { return r.Layout == LayoutIvy || r.Layout == LayoutIvyOrgPath }

// RepositoryContent is a repository's content filter. A module is looked up
// in the repository only when it matches at least one Include rule (or there
// are none) and no Exclude rule.
type RepositoryContent struct {
	Include []ContentRule `json:"include,omitempty"`
	Exclude []ContentRule `json:"exclude,omitempty"`
	// ReleasesOnly takes only versions not ending in -SNAPSHOT from the
	// repository; SnapshotsOnly only versions ending in -SNAPSHOT.
	ReleasesOnly  bool `json:"releasesOnly,omitempty"`
	SnapshotsOnly bool `json:"snapshotsOnly,omitempty"`
	// Versioned are the modules for which a rule of the build also names
	// a version (Gradle's includeVersion, excludeVersion and their like),
	// which the model does not express. Their declarations are unchecked;
	// a parent POM of theirs is not asked for here (Undecided).
	Versioned []ContentRule `json:"versioned,omitempty"`
	// Limits name what else the build's filter depends on
	// ("configurations", "attributes"): no parent POM is asked for here.
	Limits []string `json:"limits,omitempty"`
}

// ContentRule matches modules by group and, optionally, artifact (Gradle's
// module name).
type ContentRule struct {
	Group    string `json:"group"`
	Artifact string `json:"artifact,omitempty"` // empty matches every artifact
	// Match is how Group and Artifact are compared: "" for equality,
	// "subgroups" for Group or a group below it (com.android matches
	// com.android.tools), "regex" for regular expressions that must match
	// the whole value.
	Match string `json:"match,omitempty"`
}

// UnmarshalJSON refuses the field name of jvmup 0.6 and earlier, "module",
// which 0.7.0 renamed "artifact".
func (r *ContentRule) UnmarshalJSON(data []byte) error {
	type plain ContentRule
	var v struct {
		plain
		Module json.RawMessage `json:"module"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v.Module != nil {
		return renamed("module", "artifact")
	}
	*r = ContentRule(v.plain)
	return nil
}

// Content match kinds.
const (
	MatchSubgroups = "subgroups"
	MatchRegex     = "regex"
)

// Well-known repositories exporters may use as implicit defaults.
var (
	MavenCentral       = Repository{ID: "central", URL: "https://repo1.maven.org/maven2/"}
	GoogleMaven        = Repository{ID: "google", URL: "https://dl.google.com/dl/android/maven2/"}
	GradlePluginPortal = Repository{ID: "gradlePluginPortal", URL: "https://plugins.gradle.org/m2/"}
	Clojars            = Repository{ID: "clojars", URL: "https://repo.clojars.org/"}
)
