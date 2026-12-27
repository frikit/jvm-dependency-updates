# Architecture

`jvmup` reports available updates for the dependencies and build plugins of
JVM builds (sbt, Mill, Maven, Gradle and the file-based tools listed in
[supported builds](supported-builds.md); Java, Scala, Kotlin, Groovy,
Clojure). It is **one native Go binary** with **thin per-tool exporters**.

```
            ┌──────────── exporter (per build tool) ────────────┐
build dir ─▶│ detect → run the build tool once → read temp JSON │─▶ model.Project (JSON)
            └───────────────────────────────────────────────────┘
                                                                     │
            ┌──────────────────────── core ─────────────────────────▼──────┐
            │ check: for each dependency, ask its declared repositories    │
            │        (metadata client: maven-metadata.xml / listings)      │
            │        and apply the version policy                          │
            │ report: text | json | markdown, plus an exit code            │
            └──────────────────────────────────────────────────────────────┘
```

## Pipeline

1. **Detect** (`cmd/jvmup`). Each extractor's `Detect(dir)` is tried in the
   order of `extractors` in `cmd/jvmup/main.go` (sbt, Mill, Gradle, Maven,
   then the file-based tools); `--tool` skips detection.
2. **Export** (`internal/extract/<tool>`). For sbt, Mill, Maven and Gradle
   the extractor runs the build tool once, has it write a JSON file to a
   temp dir, and converts that into `model.Project`. The other extractors
   read the build files directly and never run the build tool (only the
   Leiningen reader runs gpg, to decrypt `credentials.clj.gpg` when a
   repository's credentials come from it); their parsers for
   EDN, Starlark and a YAML subset live in `internal/edn`,
   `internal/starlark` and `internal/yamlite`. `--model FILE` skips steps 1–2.
   Every model, exported or read with `--model`, then goes through
   `extract.MoveUserinfo`, which takes the userinfo out of its repository
   URLs and keeps it in `Project.Build` (never encoded) for the lookups
   ([userinfo](repositories-and-credentials.md#userinfo-in-repository-urls)).
3. **Look up** (`internal/metadata`). For every distinct
   (repository, group, artifact) the client fetches `maven-metadata.xml`
   from the repositories the module declares, concurrently and once per run.
4. **Decide** (`internal/version`, `internal/check`). Each dependency becomes
   a result: `outdated`, `current`, `managed`, `missing` or `unchecked`, with
   the newest patch, minor and major versions.
5. **Report** (`internal/report`) and set the exit code.

## Rules

These are invariants. Changes that break one need a design discussion first.

* Exporters only say *what is declared*. They never decide what is an update.
* The core never runs a build tool. It reads `internal/model` and queries
  repositories.
* Lookups go only to the repositories the build declares (exporters add the
  tool's implicit defaults, e.g. Central for sbt, Maven and Mill). Never send
  private coordinates to public repositories the build does not use.
* Exporters write their JSON to a temp file. Build logs are never parsed for
  data.
* No permanent change to the user's project. Generated files go to a temp
  dir (the build tools still write their usual caches, e.g. `project/target`).
* Anything that cannot be looked up is reported as **unchecked** or
  **missing** with a reason, never silently dropped or shown as current.
* Exporters never resolve dependencies. Resolution is slow, can fail on
  locked or offline builds, and reports the resolved graph instead of what
  the user wrote.
* Go standard library only (no third-party modules) unless unavoidable.

## Packages

| Package | Purpose |
|---|---|
| `cmd/jvmup` | CLI: flags, detection, export, check, report, exit codes |
| `internal/model` | the JSON contract (`schemaVersion` 1), shared by exporters, core and third-party adapters |
| `internal/extract` | the `Extractor` interface: `Name()`, `Detect(dir)`, `Extract(ctx, dir, opts)` |
| `internal/extract/sbt` | sbt 1.x and 2.x exporter; assets embedded with `go:embed` |
| `internal/extract/mill` | Mill exporter (Mill 1.0 or later; tested with 1.0.6 and 1.4.2) |
| `internal/extract/maven` | Maven exporter (effective POM matched to raw POMs) |
| `internal/extract/gradle` | Gradle exporter (init script, version catalogs) |
| `internal/extract/{bazel,pants,please,buck2}` | static readers of Starlark build files; shared helpers in `internal/extract/buildfiles` |
| `internal/extract/{amper,bleep}` | static readers of the Kotlin Toolchain's and bleep's YAML files |
| `internal/extract/{leiningen,clojure}` | static readers of `project.clj` and `deps.edn` |
| `internal/extract/{jeka,bld,ant,scalacli,scripts}` | static readers of JeKa, bld, Ant with Ivy or Maven Resolver, scala-cli, and JBang, Kotlin and Groovy scripts |
| `internal/extract/extracttest` | helpers for the exporters' integration tests |
| `internal/edn`, `internal/starlark`, `internal/yamlite` | parsers for EDN and Clojure source, a Starlark subset and a YAML subset; none evaluates code |
| `internal/javaprops` | reader of the `java.util.Properties` format of settings and credentials files |
| `internal/readfile` | reads a build's files: refuses pipes, devices and very large files |
| `internal/netrc` | `.netrc` reader, the two ways Bazel's Maven rules read one |
| `internal/testcache` | test support: a coursier cache of the tests' own, no daemons left behind, cleanup at exit |
| `internal/metadata` | concurrent, cached repository client; credentials, mirrors, Ivy layout, directory listings |
| `internal/version` | Maven `ComparableVersion` ordering, pre-releases, flavours, patch/minor/major classification, dynamic selectors |
| `internal/check` | model → results; repository routing and content filters, coordinate filters, error grouping, cross-built Scala modules |
| `internal/report` | text, JSON and Markdown output |
| `internal/redact` | removes user information from URLs and from text that quotes them; parses repository URLs for lookups, refusing those whose host a password may have moved |
| `plugins/<tool>` | optional build-tool plugins that run the binary (independent builds) |

## Exporters

Every exporter is "zero-install": nothing is added to the user's build files.

| Tool | How it reads the build |
|---|---|
| sbt | One `sbt --server --batch` run with an injected plugin writes the build and its meta-build as JSON, without resolving or compiling ([details](#sbt-exporter)). |
| Mill | `mill resolve __` and `mill showNamed` print the build as JSON, and a jvmup plugin reads the repositories ([details](#mill-exporter)). |
| Maven | One `help:effective-pom` for the reactor, matched against the raw POMs so only declared coordinates are reported ([details](#maven-exporter)). |
| Gradle | One Groovy init script reads the declared dependencies, plugins and repositories, and never resolves a configuration ([details](#gradle-exporter)). |

The physical artifact name is computed by the exporter: `cats-core_2.13`,
`sbt-scalafmt_2.12_1.0` (sbt 1 plugin), `mill-scalafix_mill1_3` (Mill 1.x
plugin), `cats-core_sjs1_2.13` (Scala.js). The core never guesses suffixes.

The build tool executable is the project wrapper when there is one
(`./gradlew`, `./mvnw`, `./mill`; `gradlew.bat`, `mvnw.cmd`, `mill.bat` on
Windows), else the tool on `PATH`; `--command` overrides both. For Gradle
and Maven the wrapper may sit in a parent directory: jvmup uses the nearest
one between the build directory and the repository root (the first parent
with `.git`), runs it by absolute path in the build directory, and reads
the wrapper version from the properties next to it. Outside a repository
only the build directory counts, since a wrapper higher up need not belong
to the build. A Gradle build that runs the `gradle` on `PATH` gets a
warning naming it and its version. On Windows a
`.bat` or `.cmd` launcher runs through `cmd.exe /d /s /c` with every
argument quoted (`extract.Command`), because `cmd.exe` would otherwise
break a quoted launcher path with spaces and split arguments at `=`.

### sbt exporter

`sbt --server --batch -Dsbt.server.autostart=false
-Dsbt.server.forcestart=true --addPluginSbtFile=<tmp>/jvmup-inject.sbt "jvmupExport <out>"`. The
injected file adds an AutoPlugin source directory to the meta-build and a
source generator that bakes the meta-build's own plugins and resolvers
(base64 JSON) into it, so one run exports both the build and its plugins.
The meta-build `target` is redirected to the temp dir, one folder per build
(named by the SHA-256 of the build's canonical path): a `ProjectRef` to
another build loads that build's meta-build too, each with the injected
plugin, so each build keeps its own JSON in a `jvmupMeta` build setting and
the command reads the root build's. `--server` is required for sbt 2
runners.

A project whose `crossScalaVersions` lists other Scala versions is also
exported at each of them (`crossBuilds`): like `++`, the command
re-evaluates the settings once per other Scala version with `scalaVersion`
set for the projects that list it, and reads `libraryDependencies` and
`dependencyOverrides` again.
Nothing is resolved or compiled. If that evaluation fails, each project is
tried alone; a project that still fails keeps only its current Scala
version, with a warning.

The command also runs `allCredentials` for each project and writes the
host, realm, user and password of each entry to `credentials.json`, which
jvmup creates empty with mode 0600 next to the model; jvmup puts them in
the project's `Build` (never encoded), matched by host. Each project's own
`credentials`, in order, go the same way to `project-credentials.json`, for
the scalafmt lookups of sbt-scalafmt before 2.6. The JVM's proxy system
properties go the same way to `proxy.json`; see
[proxies](repositories-and-credentials.md#proxies). All three are asked for
with `jvmup export` too, which keeps none of them, so that they are masked
in sbt's output: it is held in jvmup's temp dir until they are read. A run
that ends with `credentials.json` still empty (the build failed to load, or
sbt was stopped) reported nothing: jvmup then masks what the build
definition reads by name; see [secrets jvmup
knows](repositories-and-credentials.md#secrets-jvmup-knows).

The model JSON also carries the meta-build's `play.core.PlayVersion`
constants and the modules of `play.sbt.PlayImport`'s components, which the
plugin reads by reflection, and the twirl-api version that sbt-twirl on the
meta-build sets by default; each project's base folder, its Play and Twirl
AutoPlugins and sbt-twirl's `twirlVersion`; and each other build's folder
and meta-build JSON. jvmup reads each build's sources for the version of
each dependency and marks those that follow Play's or Twirl's plugin as
managed by it ([Play](supported-builds.md#versions-from-plays-sbt-plugin)).

### Mill exporter

`mill resolve __` lists existing tasks, then `mill showNamed <exact task
paths>` prints `mvnDeps`, `compileMvnDeps`, `runMvnDeps`,
`mandatoryMvnDeps`, `bomMvnDeps`, `mandatoryBomMvnDeps`, `depManagement`,
`scalacPluginMvnDeps`, `scalaDocPluginMvnDeps`, `kotlincPluginMvnDeps`,
`annotationProcessorsMvnDeps`, `kotlinSymbolProcessors`, `scalaVersion`,
`kotlinVersion`, `repositories` and `platformSuffix`, those each module has,
as JSON, in one `{a,b}` selector. There a cross segment that holds a comma,
as Mill 1.0.x names a cross module of two axes (`cr[a,x].mvnDeps`), becomes
`[__]`, every value of that cross module, since Mill splits the path at that
comma, and paths too long for a command line become
`{__.mvnDeps,__.scalaVersion}` and so on. On Windows, for a Mill whose
version is not known, each task name gets its own run, see below. Mill
prints a dependency as a string (`org::name:1.0`), or as an object when it
has no string form, for example with `.optional()`,
`.withConfiguration(...)` or `.withDottyCompat(...)`; jvmup reads both, and
warns of an entry in any other form.

Build plugins and the meta-build's `repositories` come from `mill
--meta-level 1 showNamed {mvnDeps,repositories}`; Mill 1.0.x cannot show
values set in the build header there, so when the Mill that runs is 1.0.x,
or may be (its version is not known), the `//|` header of `build.mill` is
read instead, with `$MILL_VERSION` that Mill's version (when it is not
known, a pin of 1.0.x; with a later pin, or none, a header that uses
`$MILL_VERSION` is not read).

Each module's `repositoriesTask` is an anonymous task that `mill show`
cannot read, so a third run, `mill --no-daemon --import
mvn:jvmup:jvmup-mill:<hash> jvmup.MillRepositories/write`, loads jvmup's
plugin (`internal/extract/mill/assets/jvmup-mill.jar`, built from
`MillRepositories.scala` next to it by `scripts/build-mill-plugin.sh`) from
a temporary Maven repository put in front of `COURSIER_REPOSITORIES` for
that run. The plugin evaluates `repositoriesTask` per module (and, for the
meta-build, its `repositories` followed by the defaults a module of its own
reads), takes the temporary repository out, puts back the coursier defaults
it hid, and writes the repositories and their coursier `Authentication`,
and the names of each module's `bomModuleDeps` (no task either), to a 0600
file in jvmup's temp dir; the credentials go to the project's
`Build` (never encoded); `jvmup export` asks for them too and keeps none,
so that they are masked in Mill's output, which is held in jvmup's temp
dir, one file a run, until the plugin has reported them. A Mill run that
fails or is stopped before the plugin reports reported nothing: jvmup then
masks what the build files read by name, with the system properties of
`mill-jvm-opts` and `mill-opts` after the launcher's `${VAR}`
interpolation; see [secrets jvmup
knows](repositories-and-credentials.md#secrets-jvmup-knows). If the plugin
fails, the `repositories` tasks are used, with a warning, and the modules
get `repositoriesIncomplete`, so what those lack is unchecked rather than
missing; see [credentials Mill
resolves](repositories-and-credentials.md#credentials-mill-resolves).

The plugin also writes Mill's default repositories alone, which Mill
resolves its own jars and scalafmt from: Mill itself, checked as
`com.lihaoyi:mill-dist`, and scalafmt go to a module `mill` with those
(`(mill)`, and `(mill-build)` for the meta-build, when the build has a
module of that name). With the credentials it also writes the proxy system
properties of the JVM it runs in, `java.home` included, which jvmup uses as
for Gradle and sbt.

Mill below 1.0 is refused before anything runs, by the version of the Mill
that runs: with the project's `./mill` or `mill.bat`, `MILL_VERSION`, else
the version pinned in `.mill-version`, `.config/mill-version` or the `//|
mill-version:` header (the launcher's order), else `./mill --version`; with
a `mill` on `PATH` or `--command`, what its `--version` reports, as
Homebrew's launcher ignores the pin, else the pin (which then does not
choose the flag below: that command may run another Mill, as with
`MILL_VERSION=0.12.17` and the build's `mill-opts` `--no-daemon`, where
Mill 0.12 fails the probe and the pin's `--no-daemon` would start its
server). The project's `ToolVersion`, which the lookups' credentials and
retries follow, is that version too; the `mill-dist` row keeps the pinned
version. A `build.mill.scala` or `build.sc` build is refused unless that
version is 1.0.x, since later versions read only `build.mill`.

Every Mill command runs without a daemon: `--no-daemon` comes first (the
launchers keep only a first flag in front, and Mill 1.0 reads it only
there), or `-i`, `--interactive` or `--no-server` when the build's
`mill-opts` (`.mill-opts`, `.config/mill-opts`, the build header) already
has it, since Mill stops when given two different ones (on Windows the flag
follows `--ticker false` instead: when a flag comes first, `mill.bat` reads
the other arguments again with `for /f`, where cmd.exe turns the commas of
a `{a,b}` selector into spaces; Mill 1.0.5 and later read it there, and
Mill 1.0.0 to 1.0.4, which do not, run with their daemon), and the version
probe is `mill -i --version`, since `-i` means the same in Mill 0.11 to 1.x
while Mill 0.x does not know `--no-daemon` (it would start its server to
run it as a task); a Mill whose version is not known (the probe failed and
nothing pins it, or the probe of a `mill` on `PATH` or `--command` failed)
gets `-i` for every command for the same reason, or the build's own
`--interactive` or `--no-server`, which Mill 0.x reads too, but never the
build's `--no-daemon`: Mill 0.12 puts its `mill-opts` in front of the
command line and starts its server unless the first flag on the command
line is `-i`, `--interactive` or `--no-server`. Mill 1.x refuses `-i` next
to a `--no-daemon` of `mill-opts` ("Only one of -i/--interactive,
--no-daemon or ...") before it runs anything, and the command then runs
again with `--no-daemon`, as do the export's later commands, without a
refused launch each.

On Windows the flag stays first for such a Mill, and the `showNamed` runs
hold no comma: one per task name, `__.mvnDeps` and so on, or the task's
path when it is the only one of its name (space-separated selectors do not
do: Mill 1.4.1 takes the second for an argument of the first, Mill 1.0
shows only the first).

When a task of the build runs jvmup, its Mill holds the lock on `out` until
jvmup ends, and a second Mill would wait for that lock for ever. jvmup's
Mill plugin and drop-in name the build in `JVMUP_MILL_BUILD`; when that is
the build jvmup reads, every Mill task it runs gets `--no-build-lock`,
which every Mill 1.x knows. Any other run keeps the lock.

So jvmup leaves no Mill process behind (a plain `--version` starts one
too), and a daemon the user runs in the project is neither used nor
stopped. A cancelled export (Ctrl-C, SIGTERM or a hangup) stops every
process of the Mill command, the JVM the launcher starts included, which
would otherwise run on and hold the lock on `out` until its task ended:
Mill runs in a session, and so a process group, of its own (on Windows, in
a Job Object of its own: the launcher starts suspended and runs once it is
in the job, so that every process it starts is in the job too, and ending
the job ends them; when the job cannot be made or the launcher put in it,
`taskkill /T` ends its process tree), and the export fails rather than going
on to a fallback. sbt, Maven and Gradle run the same way (`extract.Run`).
In a session the tool has no terminal; in a process group alone, a build
that asks something on `/dev/tty` would be stopped by the terminal, and
jvmup would wait for ever.
That holds too for a cancel during the version probe, and for one that
comes after the launcher has exited while a process it started still holds
its output (on Windows only with the Job Object: `taskkill /T` no longer
finds the tree of a launcher that has exited). Closing the job ends
nothing, so a daemon that Mill 1.0.0 to 1.0.4 start on Windows stays, as on
Unix.

### Maven exporter

One `help:effective-pom` for the reactor (maven-help-plugin 3.6.0 on Maven
3.9 and later and when the version is not known; 3.5.2 on Maven 3.6.3 to
3.8; 3.3.0, the last release for older Maven, on Maven 3.2.5 to 3.6.2; the
version is the wrapper's when `mvnw` runs, else (also with `--command`)
what `mvn -v` says, a short start that reads no POM and whose output the
POM reader reuses; Maven before 3.2.5 goes straight to the POM reader with
an error saying so), matched against the raw POMs so only declared
coordinates are reported.

Properties, imported BOMs, external parents and the Maven wrapper are
understood. Plugin `<dependencies>` are reported with kind `build` and the
plugin's artifactId as scope; maven-compiler-plugin
`annotationProcessorPaths` (plugin and execution configuration) as
libraries in scope `annotationProcessor`, a path without a version taking
it from dependency management. Build extensions in `.mvn/extensions.xml`
(nearest `.mvn` at or above the project, as Maven finds it) are read
directly and added to the first module as `build` rows, unless the Maven
that runs is older than 3.3.1, which ignores the file (a warning says so).
`toolVersion` is the wrapper's Maven version when `mvnw` runs the build,
else the version `mvn -v` gave, else the one the super POM's origin
comments in the verbose effective POM name
(`org.apache.maven:maven-model-builder:3.9.11:super-pom`; Maven 3.6.0 and
older write none).

Declarations in profiles are reported when the profile is active in that
run: the verbose effective POM names the POM and line each merged entry was
declared at, which must be the entry's own `<artifactId>` line in the
profile (a profile with only BOM imports counts as active when an imported
entry names the BOM).

`-s`/`-gs` found in `MAVEN_ARGS` are passed on the command line and taken
out of Maven's `MAVEN_ARGS` (Maven before 3.9 ignores it), so Maven and
jvmup read the same settings files. After the effective POM, a second Maven
start (`-N -o help:effective-settings -DshowPasswords=true`, output to a
0600 file in the temporary folder, never logged) gives Maven's effective
settings; they travel in `Project.Build` (never encoded) and replace the
settings files for the lookups. If that run fails, the files are read as
before, the global one from the Maven home `mvn -v` named
(`Project.Build.MavenHome`, also set when the model comes from the POM
reader), so that `--command` decides it.

When the effective POM fails, the error leads with Maven's `[FATAL]` or
first specific `[ERROR]` line and, for a download failure, names the
settings files Maven was given. The exporter then reads the POM files
itself (`static.go`: modules, parents through `relativePath` or from the
local repository, imported BOMs from the build or the local repository,
properties, management, profiles; never a download). `session.go` gathers
what Maven would run with: `-D` and `-P` from `.mvn/maven.config` and
`MAVEN_ARGS`, `-D` from `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
`.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` and `_JAVA_OPTIONS`,
the environment, `settings.xml` (local repository, profiles) and, from `mvn
-v`, the Maven and Java versions and the OS (when Maven cannot start,
`$JAVA_HOME/release` and the platform). `activation.go` ports Maven
3.10.3's profile selection and activators (JDK, OS, property, file), per
POM. The exporter returns that model with Maven's error as an
`extract.PartialError`; the CLI keeps the error in the model's `errors`
field (so `jvmup export` writes it and `check --model` reads it), checks
the model, puts the error in the report's `errors` and exits 2
([details](supported-builds.md#when-maven-cannot-build-the-model)).

### Gradle exporter

One Groovy init script (works for Groovy and Kotlin DSL) run as `gradle -q
--no-configuration-cache -I <tmp>/jvmup.init.gradle :help`. It reads
declared dependencies, constraints, platforms, the buildscript classpath,
`plugins {}` requests (as `<id>:<id>.gradle.plugin` markers) and
repositories, and never resolves a configuration.

A project's buildscript classpath is looked up in its
`buildscript.repositories`. Where those are not the plugin repositories (URL
and content filters), its dependencies are in a module of their own, named
`:app (buildscript)`, with those repositories as its `pluginRepositories`.
Once a `plugins {}` block applied a plugin, Gradle adds the repositories of
`pluginManagement` to that list, each in an internal wrapper that is not a
Maven repository. The script takes the name (which credentials are matched
by), the URL and the releases or snapshots limit from the repository in it,
and the content filters from the wrapper, which are the ones Gradle applies:
an `exclusiveContent {}` of the buildscript excludes its groups from the
wrapper alone. If it cannot read a wrapper, it leaves the dependencies of that
classpath unchecked.

Version catalogs give source lines. Dependencies that plugins add to tool
configurations of their own (binary-compatibility-validator's asm, Dokka's
own plugins, Kover's agent) are left out: a dependency is dropped only when
no build script, version catalog or nested build's source names its
artifact or any of its configurations, and none of them belongs to a Java
or Kotlin source set. Any mention keeps it. The `kotlin-dsl` plugin at the
version Gradle expects, and the Kotlin it adds to `embeddedKotlin` and
`compilePluginsBlocksPluginClasspath`, belong to Gradle and are left out
too.

Included builds (also those in `pluginManagement`) and `buildSrc` run the
same script and write their own files, which jvmup adds after the main
build's modules. Their modules are named by their path in the build tree,
as Gradle names them in task paths (`:build-logic`, `:libs:core`,
`:buildSrc`, `:libs:buildSrc`), carry the nested build in `build`, and keep
that build's own repositories. jvmup makes `:help` depend on the `:help` of
each included build that Gradle has not configured by then, because Gradle
configures an included build with explicit `dependencySubstitution` only
when one of its tasks runs; if that fails, the export is kept and a warning
says so. An included build that writes nothing is named in a warning.

A declared dependency whose `group:name` is a project of an included build
is reported as unchecked ("Built by included build :libs"); a build
included only in `pluginManagement` (which Gradle does not use for
substitution) is treated the same way. Substitution rules are actions, so
the script runs each resolvable configuration's rules
(`resolutionStrategy.dependencySubstitution`, an included build's
`dependencySubstitution`, the modules included builds provide) against a
stand-in for the details Gradle passes them, for each declared module;
nothing is resolved. A dependency that every configuration using it
replaces with a project is unchecked ("Built by included build :legacy",
"Replaced by project :lib through dependencySubstitution"); one replaced
with another module is unchecked ("Replaced by
jakarta.inject:jakarta.inject-api:2.0.1 ...") and the target, whose version
the rule names, is reported as its own row. A rule that only changes the
version, like a force, keeps the declaration.

JVM test suites (`testing.suites`) add their dependencies lazily; their
configurations are read in full, and the framework that
`useJUnitJupiter(v)`, `useKotlinTest(v)`, `useSpock(v)`, `useJUnit(v)` or
`useTestNG(v)` adds is reported when the build sets its version (Gradle's
default version and the versionless `junit-platform-launcher` are
Gradle's).

Repository content filters are read from a copy of each repository's
descriptor, so that the build's own is not locked, and exported as `content`;
see [repositories](repositories-and-credentials.md#which-repositories-are-queried).
`releasesOnly()` and `snapshotsOnly()` are read from the descriptor itself,
through `mavenContent {}`, which does not lock it: the copy that Gradle 8.5
and 8.7 make leaves them out.
The wrapper version in `gradle/wrapper/gradle-wrapper.properties` is read
in Go and checked as `org.gradle:gradle-tooling-api` on `repo.gradle.org`,
which is released with every Gradle version.

Each build also writes the username and password configured for each of its
Maven repositories (project, settings, plugin and buildscript repositories)
to its own `credentials*.json`, created with mode 0600 where the file
system has POSIX permissions; jvmup matches them to the merged model's
repositories by name, or by name and URL where names collide (never by host
alone), and puts them in the project's `Build` (never encoded); a
repository Gradle fails every request to before sending anything (user
information in its URL with an `HttpHeaderAuthentication`,
`HttpHeaderCredentials` without a name), or sends a header jvmup cannot
send (an empty name), is written as failing, and its lookups fail with the
reason; for a repository projects resolve their dependencies through, each
project's export names the failing repositories of its own list, and only
those projects' lookups fail, so another project's repository of the same
name and URL keeps its own credentials.

A username and password come with the schemes of the repository's
`authentication { }`, which say whether Gradle sends them with the first
request, after a 401 that asks for Basic authentication, or only as Digest
authentication; for each project, the export names the first repository,
Maven or Ivy, of the list it resolves its dependencies through whose
`authentication { }` Gradle refuses (no credentials, credentials of another
kind, two schemes of one kind), with the reason, and jvmup marks that
project's library dependencies unchecked, in `jvmup export`'s model too;
such a repository gives no credentials, so another project's repository of
the same name and URL keeps its own. See [credentials Gradle and sbt
resolved](repositories-and-credentials.md#credentials-gradle-and-sbt-resolved).

A repository whose credentials the script cannot read on this Gradle
version is written, by name and class name only, to `problems*.json` and
becomes a warning. A build that fails while Gradle configures it never
reaches `projectsEvaluated`; `buildFinished` then writes the credentials of
the repositories configured by then (each project's are kept as Gradle
evaluates it) to `secrets*.json` (0600), which jvmup reads only to mask
them in Gradle's output.

The values of the repositories' HTTP header and AWS credentials and of Ivy
repositories' passwords go, on both ways, to `masked*.json` (0600), only to
mask them. The main build writes the JVM's proxy system properties to
`proxy.json` (0600) on both ways too; see
[proxies](repositories-and-credentials.md#proxies). A run that fails
without it, or is stopped, reported nothing: jvmup then masks what the
build files read by name; see [secrets jvmup
knows](repositories-and-credentials.md#secrets-jvmup-knows). Each included
build and `buildSrc` writes `started-<hash>.json` with its directory when
Gradle starts to configure it; when Gradle fails after the main build wrote
`proxy.json`, those that wrote no export had not reported, and jvmup masks
what their build files read by name.

## Metadata client

* Fetches `<repo>/<group path>/<artifact>/maven-metadata.xml`. A 404 means
  "not in this repository"; other HTTP errors, timeouts and network failures
  are errors that are reported per repository. One exception: for a Bazel
  build that jvmup reads from its files (not a model given with `--model`),
  whose rules_jvm_external is known to be 7.1
  or later and uses its maven resolver, a 403, a 429, the last 3xx of a
  redirect chain and most other statuses also count as "not in this
  repository", with a warning, as they do for that resolver. A 500, 502,
  503, 504 or 407 stays an error, and so do most 401s, one without a
  challenge too. Only two count as "not in this repository": one that offers
  challenges, none of them Basic, and one that asks for Basic when no
  credentials were sent, `~/.netrc` has no entry for the host and jvmup held
  none back
  ([retries](repositories-and-credentials.md#retries)). For a build that resolves
  with coursier (sbt, Mill, scala-cli, bleep, Pants, Bazel), an HTTP error
  or a network failure is asked again as the coursier of that tool's
  version does, for Maven as its transport does (`mavenretry.go`), and
  for Gradle and the other maven-resolver tools as they do
  (`toolretry.go`), within jvmup's own bounds (`retry.go`,
  [retries](repositories-and-credentials.md#retries)).
* Falls back to the directory listing when metadata is missing (only direct
  child directories that start with a digit count).
* Ivy layout (`layout: "ivy"`) for sbt plugin repositories:
  `org/module/scala_2.12/sbt_1.0/<version>/`.
  `layout: "ivy-orgpath"` (a Mill Ivy repository with `[orgPath]`) lists
  `org/path/module/<version>/`; neither reads `maven-metadata.xml` or
  POMs.
* `file:` repositories (e.g. `mavenLocal`) are read from disk.
* At most `--concurrency` requests at once; identical requests share one
  in-flight call and a per-run cache keyed by repository ID, URL, group and
  artifact.
* POMs are read only for offered versions: the newest version's, for
  [relocations](version-rules.md#relocations); in a Maven build, each
  offered plugin version's and its parents', for
  [the Maven version a plugin needs](version-rules.md#maven-version-of-plugin-updates);
  and, for a Scala library in a module with a Scala version, each offered
  version's (parents only for a `${property}`), for
  [the Scala version it was built with](version-rules.md#scala-version-of-library-updates).
  Each POM is read once per run and shared by all three checks.
* Credentials and mirrors: see
  [repositories and credentials](repositories-and-credentials.md). URLs are
  removed from error text so credentials never reach a report.

## Version policy

See [version rules](version-rules.md). Implemented in `internal/version`
(pure functions) and applied in `internal/check`.

## Exit codes

`0` ok · `1` updates found (only with `--fail-on-updates`) · `2` error ·
`3` an incomplete check (an unchecked or missing dependency, a failed
repository) with `--strict`. `2` wins over `3`, `3` over `1`.

## Plugins

The plugins in `plugins/` contain no checking logic. Each one runs
`jvmup check <build root> <args>` and maps its exit code to the build tool's
success or failure. This keeps one implementation of the rules, and the
binary stays the single thing to update.

## Trade-offs

* **Native core, JVM exporters.** Starting the build tool costs seconds, but
  only the build tool can evaluate its own build correctly (plugins,
  cross-versions, properties, catalogs).
* **Declared, not resolved.** Transitive dependencies are not reported;
  updating what you declare is what you can act on.
* **No `--apply` yet.** Exporters record source files and lines where they
  can, which is the basis for rewriting versions later.
