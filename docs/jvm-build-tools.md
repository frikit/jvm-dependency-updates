# JVM build tools

This page lists the build and dependency tools of the JVM ecosystem, active
or dead, and records for each one how it declares dependencies, whether
`jvmup` supports it, and how hard support would be. Other *update checkers*
are covered in [the comparison](comparison.md).

`jvmup` can check a tool when its dependencies are Maven coordinates
(`group:artifact:version`) looked up in Maven-layout repositories (or
sbt-style Ivy repositories). Tools that fit can be checked today by writing
the [JSON model](integration/model.md) and running
`jvmup check --model FILE`; a built-in exporter is the next step.

How the facts were gathered, on 2026-12-06:

* Versions and dates come from GitHub releases or tags (`gh api`), from
  `maven-metadata.xml` and directory listings on Maven Central and Clojars,
  or from the registry named. Pre-release dates come from the repository
  directory listing, not from `lastUpdated`.
* Declaration syntax comes from each tool's documentation or source,
  linked in [Sources](#sources).
* Stars are GitHub stars on 2026-12-06, as a rough adoption signal only.
* Nothing was installed or built. Anything not checked is marked
  **unverified**.

## How jvmup fit is judged

| Fit | Meaning |
|---|---|
| **Supported** | a built-in exporter exists |
| **Candidate (easy / medium / hard)** | Maven coordinates in Maven-layout repositories; a built-in exporter is worth considering. The effort reflects `jvmup`'s rules: Go standard library only (XML and JSON parse easily; YAML, TOML, EDN and Starlark do not), exporters report *declared* dependencies and never the resolved graph |
| **`--model`** | the dependencies fit the model, but the tool is too small or too varied for a built-in exporter; a script can write the model |
| **No** | dead, no dependency model, or not Maven coordinates |

Model limits that apply to every tool: repository `layout` is `maven` or
sbt-style `ivy` only, so custom Ivy patterns cannot be expressed; git and
local-path dependencies must be reported as `unchecked`.

## Summary

| Tool | Ecosystem | Status, latest release | Declared in | jvmup fit |
|---|---|---|---|---|
| [Maven](#maven) | Java, Kotlin, Scala | active; 3.10.2, 2026-11-22; 4.0.0-rc-7, 2026-09-21 | `pom.xml` | **Supported** |
| [Maven Daemon (mvnd)](#maven-daemon-mvnd) | as Maven | active; 1.0.6, 2026-05-30 | `pom.xml` | **Supported** through `pom.xml`; mvnd as the runner not tested |
| [Gradle](#gradle) (incl. Android Gradle Plugin) | Java, Kotlin, Groovy, Scala, Android | active; 9.9.3, 2026-11-27 | `build.gradle(.kts)`, `libs.versions.toml` | **Supported** |
| [sbt](#sbt) | Scala, Java | active; 2.1.2, 2026-11-30; 1.13.1, 2026-10-28 | `build.sbt`, `project/*.sbt` | **Supported** |
| [Mill](#mill) | Scala, Java, Kotlin | active; 1.4.1, 2026-12-02 | `build.mill` | **Supported** |
| [scala-cli](#scala-cli) | Scala, Java | active; 1.19.0, 2026-11-11 | `//> using dep` in sources, `project.scala` | **Candidate (easy)** |
| [Bleep](#bleep) | Scala | active, milestones; 1.0.0-M16, 2026-11-16 | `bleep.yaml` | `--model` |
| [Fury](#fury) | Scala | rewrite, cannot build yet; 0.11.0, 2026-11-23 | `build.tel` (per README) | **No** |
| [CBT](#cbt) | Scala | dead; no release, last commit 2018-03-04 | `build/build.scala` | **No** |
| [Ant + Ivy](#ant-ivy-and-maven-resolver-ant-tasks) | Java | maintenance; Ant 1.10.18, 2026-09-03; Ivy 2.6.0, 2026-07-12; Resolver Ant Tasks 2.0.0, 2026-08-06 | `build.xml`, `ivy.xml`, `ivysettings.xml` | **Candidate (medium)** |
| [Bazel + rules_jvm_external](#bazel-and-rules_jvm_external) | many, incl. Java, Kotlin, Scala | active; Bazel 9.3.3, 2026-11-19; rules_jvm_external 7.2, 2026-10-12 | `MODULE.bazel` (`maven.install`) | **Candidate (medium to hard)** |
| [Buck2](#buck-and-buck2) (Buck archived) | many, incl. Java, Kotlin | active, date-tagged pre-releases; 2026-12-01 | `BUCK` (`remote_file` with `mvn:` URLs) | `--model` |
| [Pants](#pants) | many, incl. Java, Scala, Kotlin | active; 2.33.2, 2026-11-01 | `BUILD` (`jvm_artifact`) | `--model` |
| [Please](#please) | many, incl. Java | active; 17.37.0, 2026-12-04 | `BUILD` (`maven_jar`) | `--model` |
| [Kotlin Toolchain (formerly Amper)](#kotlin-toolchain-formerly-amper) | Kotlin, Java, Android, multiplatform | active, pre-1.0; 0.14.1, 2026-11-19 | `module.yaml`, `libs.versions.toml` | Candidate (medium), later |
| [bld](#bld) | Java | active; 3.0.1, 2026-09-13 | `src/bld/java/.../*Build.java` | `--model` |
| [JeKa](#jeka) | Java, Kotlin | active; 0.11.76, 2026-12-06 | `jeka.project.deps`, `jeka.properties` | Candidate (easy) |
| [Bach](#bach) | Java (modules) | experimental; tag 2024.05.23, last commit 2026-03-16 | Java code in `.bach/` | **No** |
| [Buildr](#buildr) | Java, Scala, Groovy | retired to the Apache Attic, 2022; 1.5.8, 2019-07-14 | `buildfile` (Ruby) | **No** |
| [Kobalt](#kobalt) | Kotlin, Java | dead; 1.0.129, 2020-01-13 | `kobalt/src/Build.kt` | **No** |
| [JBang](#jbang) | Java, Kotlin, Groovy scripts | active; 0.144.0, 2026-11-30 | `//DEPS` comments | Candidate (easy) as part of a script reader |
| [Groovy Grape](#groovy-grape) | Groovy scripts | active (part of Groovy 6.0.1, 2026-11-27) | `@Grab` annotations | Candidate (easy) as part of a script reader |
| [Kotlin scripting](#kotlin-scripting) | Kotlin scripts | active (part of Kotlin 2.5.0, 2026-12-02) | `@file:DependsOn` in `*.main.kts` | Candidate (easy) as part of a script reader |
| [Ammonite](#ammonite) | Scala scripts | deprecated; 3.0.9, 2026-03-27 | `import $ivy` | **No** (use scala-cli) |
| [Leiningen](#leiningen) | Clojure | active, moved to Codeberg; 2.13.1, 2026-11-11 | `project.clj` | **Candidate (medium)** |
| [Clojure CLI / tools.deps](#clojure-cli-and-toolsdeps) | Clojure | active; CLI 1.12.8.1686, 2026-12-03 | `deps.edn` | **Candidate (medium)** |
| [Boot](#boot) | Clojure | dead; 2.8.3, 2019-04-13 | `build.boot` | **No** |
| [Coursier](#coursier) | Scala and JVM (resolver) | active; 2.1.27, 2026-11-18 | none (library and CLI) | **No** (not a build tool) |

That is 28 rows. Ten smaller or niche tools are in [Others](#others).

## Mainstream tools (supported)

### Maven

* **Ecosystem:** Java, Kotlin, Scala.
* **Status:** active. Latest stable 3.10.2 (2026-11-22, GitHub release).
  Maven 4 is at 4.0.0-rc-7 (Central directory dated 2026-09-21).
* **Declared in:** `pom.xml`, XML.
  `<dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId><version>33.0.0-jre</version></dependency>`
* **Repositories:** Maven layout; Central is implicit; `settings.xml`
  mirrors and credentials.
* **Reading:** static parsing must follow parents, properties, profiles and
  imported BOMs; the reliable path is `mvn help:effective-pom`, which is
  what `jvmup` runs.
* **Checkers:** versions-maven-plugin, Maveniverse Toolbox, Renovate
  (`maven`, `maven-wrapper`), Dependabot.
* **jvmup:** supported.
* **Stars:** 5,395 (apache/maven).

**Maven 4 notes** (from "What's new in Maven 4"): build POMs may use model
version 4.1.0 while the published consumer POM stays 4.0.0; `<subprojects>`
replaces `<modules>` and subprojects can be discovered from directories;
a new `bom` packaging; `<parent/>` with only a relative path, with group,
artifact and version inferred; any property can be a version
(`${revision}`) if defined at build time; `mvnup` migrates POMs. Because
`jvmup` asks Maven for the effective POM, most of this is handled by Maven
itself; whether the raw-POM matching copes with inferred parents and
4.1.0 POMs is **unverified** (the comparison ran Maven 3.9.15 and 3.10.2
only).

**Polyglot Maven** (takari/polyglot-maven 0.8.2, 2026-07-01; 919 stars)
lets a project write its POM in YAML, Groovy, Kotlin, Ruby, Scala,
Clojure, Atom or Java, enabled by `.mvn/extensions.xml`. The `jvmup`
Maven exporter detects a build by `pom.xml` (`internal/extract/maven`,
`Detect`) and matches the effective POM against raw `pom.xml` files, so a
build with only `pom.yaml` or `pom.kts` is not detected. Polyglot's
`translate` goal can produce a `pom.xml` first.

### Maven Daemon (mvnd)

* **Ecosystem:** Maven builds; a long-lived daemon in front of Maven.
* **Status:** active; 1.0.6 (2026-05-30). 2.0.0 has pre-releases only, the last 2.0.0-rc-3 on 2025-03-14.
* **Declared in:** `pom.xml`, as Maven.
* **jvmup:** the build is read as a normal Maven build. Using `mvnd` as
  the executable through `--command` has not been tested; **unverified**.
* **Stars:** 3,455.

### Gradle

* **Ecosystem:** Java, Kotlin, Groovy, Scala; Android through the Android
  Gradle Plugin (AGP), which is a Gradle plugin, so Android builds are
  Gradle builds.
* **Status:** active; 9.9.3 (2026-11-27).
* **Declared in:** `build.gradle` (Groovy) or `build.gradle.kts` (Kotlin),
  `settings.gradle(.kts)`, and version catalogs
  `gradle/libs.versions.toml` (TOML).
  `implementation("com.google.guava:guava:33.0.0-jre")`
* **Repositories:** Maven layout (also Ivy repositories with custom
  patterns); declared in `repositories {}` or `dependencyResolutionManagement`.
* **Reading:** build scripts are code; only catalogs are reliably static.
  `jvmup` runs an init script that reads declared dependencies without
  resolving.
* **Checkers:** gradle-versions-plugin, version-catalog-update-plugin,
  refreshVersions, Caupain, Renovate (`gradle`, `gradle-wrapper`),
  Dependabot.
* **jvmup:** supported.
* **Stars:** 18,972.

### sbt

* **Ecosystem:** Scala, Java.
* **Status:** active; 2.1.2 (2026-11-30) and 1.13.1 (2026-10-28).
* **Declared in:** `build.sbt`, `project/*.sbt`, `project/*.scala`.
  `libraryDependencies += "org.typelevel" %% "cats-core" % "2.13.0"`
* **Repositories:** Maven layout, plus Ivy patterns for sbt 1 plugins.
* **Reading:** build files are Scala code; only sbt can evaluate them.
  `jvmup` injects an AutoPlugin.
* **Checkers:** sbt-updates, Scala Steward, Renovate (`sbt`), Dependabot.
* **jvmup:** supported.
* **Stars:** 4,960.

### Mill

* **Ecosystem:** Scala, Java, Kotlin.
* **Status:** active; 1.4.1 (2026-12-02). 2.0.0-M2 is a milestone
  (Central directory dated 2026-09-23).
* **Declared in:** `build.mill` (Scala), or YAML headers.
  `def mvnDeps = Seq(mvn"com.lihaoyi::os-lib:0.11.4")`
* **Repositories:** Maven layout (Coursier).
* **Reading:** `mill showNamed` on the dependency tasks, which is what
  `jvmup` runs.
* **Checkers:** Mill's built-in `showUpdates`, Scala Steward.
* **jvmup:** supported.
* **Stars:** 2,810.

## Scala

### scala-cli

* **Ecosystem:** Scala (and Java) scripts and small projects.
* **Status:** active; 1.19.0 (2026-11-11).
* **Declared in:** `using` directives in source files or `project.scala`.
  `//> using dep com.lihaoyi::os-lib:0.11.4`, `//> using repository jitpack`
* **Repositories:** Coursier; Maven layout and Ivy.
* **Reading:** directives are line-oriented and can be read statically.
  The tool prints a JSON export:
  `scala-cli --power export --json`, with dependencies (group, name,
  `fullName` with the Scala suffix, version) and `resolvers` per scope.
* **Checkers:** `scala-cli dependency-update`, Scala Steward.
* **jvmup:** **candidate (easy).** The JSON export already reports declared
  dependencies with physical artifact names and repositories, and the
  stdlib parses it.
* **Stars:** 646.

### Bleep

* **Ecosystem:** Scala; the project calls itself a JVM build tool. Which
  other languages it builds is **unverified**.
* **Status:** active, milestone releases; 1.0.0-M16 (2026-11-16).
* **Declared in:** `bleep.yaml` (from bleep's own build file).
  `- com.github.plokhotnyuk.jsoniter-scala::jsoniter-scala-core:2.41.2`
* **Repositories:** how repositories are declared is **unverified**.
* **Reading:** static YAML; `::` coordinates as in Mill and scala-cli.
* **Checkers:** `bleep build update-deps` (with a `--steward` mode).
* **jvmup:** `--model`. A built-in exporter would need a hand-written
  YAML reader, and bleep already updates its own dependencies.
* **Stars:** 183.

### Fury

* **Ecosystem:** Scala (language-agnostic by design).
* **Status:** propensive/fury was recreated on 2026-10-04 and releases
  0.9.0 to 0.11.0 came in November 2026. Its README says it "can check a
  build file" but "cannot yet build". The history of the earlier Fury
  (2018 onwards) and where its repository went are **unverified**.
* **Declared in:** `build.tel` (from the README's `fury check`).
* **jvmup:** no; there is no dependency model to read yet.

### CBT

* **Ecosystem:** Scala.
* **Status:** dead. No releases; last commit 2018-03-04.
* **Declared in:** `build/build.scala`, Scala code, with
  `ScalaDependency(...)` and `MavenDependency(...)`.
* **jvmup:** no.
* **Stars:** 489.

## General-purpose and Java-first tools

### Ant, Ivy and Maven Resolver Ant Tasks

* **Ecosystem:** Java.
* **Status:** maintenance. Ant 1.10.18 (2026-09-03), Ivy 2.6.0
  (2026-07-12), Maven Resolver Ant Tasks 2.0.0 (2026-08-06), all from
  Central directory listings or GitHub releases.
* **Declared in:** Ant has no dependency management. Two add-ons:
  * Ivy: `ivy.xml`,
    `<dependency org="com.google.guava" name="guava" rev="33.0.0-jre"/>`;
    resolvers in `ivysettings.xml`.
  * Maven Resolver Ant Tasks (successor of maven-ant-tasks) in `build.xml`:
    `<dependency coords="com.google.guava:guava:33.0.0-jre"/>`.
* **Repositories:** Ivy resolvers can use Maven layout (`ibiblio`
  resolver with `m2compatible`) or arbitrary Ivy patterns; Resolver Ant
  Tasks use Maven repositories.
* **Reading:** static XML. Ant properties (`${guava.version}`) and
  `<import>` must be followed.
* **Checkers:** Renovate's `ant` manager reads `build.xml` with
  maven-resolver-ant-tasks or maven-ant-tasks, including properties and
  imports. No Renovate manager for `ivy.xml` was found in its manager list.
* **jvmup:** **candidate (medium).** XML parses with the stdlib; Ivy
  resolvers with custom patterns would be `unchecked`.
* **Stars:** 478 (apache/ant), 80 (apache/ant-ivy).

### Bazel and rules_jvm_external

* **Ecosystem:** many languages; JVM through rules_java, rules_kotlin,
  rules_scala.
* **Status:** active. Bazel 9.3.3 (2026-11-19; 10.0.0 at rc4),
  rules_jvm_external 7.2 (2026-10-12).
* **Declared in:** `MODULE.bazel` (Starlark), with Bzlmod:

  ```
  maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
  maven.install(artifacts = ["com.google.guava:guava:33.0.0-jre"],
                repositories = ["https://repo1.maven.org/maven2"])
  ```

  An optional lock file `maven_install.json` (`lock_file = ...`) holds
  the pinned, resolved graph.
* **Repositories:** Maven layout, listed in `maven.install`.
* **Reading:** artifacts are usually string literals and can be read
  statically for simple files, but Starlark allows variables and macros.
  The lock file is resolved, not declared.
* **Checkers:** `bazel run @maven//:outdated` (rules_jvm_external),
  Renovate `bazel-module` (handles `maven.install` and `maven.artifact`)
  and `bazel`. Dependabot has a Bazel ecosystem (MODULE.bazel and
  WORKSPACE); its parser shows no handling of Maven artifacts, so
  coverage of `maven.install` is **unverified**.
* **jvmup:** **candidate (medium to hard).** A Starlark subset reader for
  `maven.install` and `maven.artifact` covers the common case; anything
  computed becomes `unchecked`. Bazel has the most stars of any tool
  here, and both Renovate and Dependabot have Bazel support.
* **Stars:** 26,166 (Bazel), 375 (rules_jvm_external).

### Buck and Buck2

* **Ecosystem:** many languages, incl. Java and Kotlin; Meta.
* **Status:** Buck (meta/buck) is archived; last release v2022.05.05.01
  (2022-08-08). Buck2 is active with date-tagged pre-releases (latest
  `2026-12-01`); no stable release.
* **Declared in:** `BUCK` files (Starlark). No resolver: third-party jars
  are fetched one by one, e.g. `remote_file` with a `mvn:` URL
  (`mvn:group:artifact:jar:version`, parsed in `prelude/remote_file.bzl`)
  and wrapped in `prebuilt_jar`. The repository ships
  `tools/maven_to_buck/maven_to_buck.py`.
* **Repositories:** Maven layout (Central by default for `mvn:` URLs).
* **Checkers:** none found.
* **jvmup:** `--model`. A script can collect `mvn:` URLs; there is no
  central declaration to read.
* **Stars:** 8,532 (Buck), 4,552 (Buck2).

### Pants

* **Ecosystem:** Python first; also Java, Scala, Kotlin, Go, Shell.
* **Status:** active; newest stable 2.33.2 (2026-11-01; GitHub marks
  2.32.2, published the same day, as "latest"); 2.34.0 in release
  candidates.
* **Declared in:** `BUILD` files.
  `jvm_artifact(group="com.google.guava", artifact="guava", version="33.0.0-jre")`;
  `jvm_artifacts()` can generate targets from a `pom.xml`. Lock file
  `3rdparty/jvm/default.lock`.
* **Repositories:** Coursier, `[coursier].repos` in `pants.toml`
  (Maven Central by default).
* **Reading:** static for literal arguments; `pants generate-lockfiles`
  re-resolves.
* **Checkers:** none JVM-specific found.
* **jvmup:** `--model`. `BUILD` files are Starlark-like, and no JVM update
  checker for Pants was found.
* **Stars:** 3,866.

### Please

* **Ecosystem:** many languages, incl. Java.
* **Status:** active; 17.37.0 (2026-12-04).
* **Declared in:** `BUILD` files, Java plugin rules.
  `maven_jar(name = "junit", id = "junit:junit:4.13.2")`
* **Repositories:** Maven layout; `MavenRepo` in the `[Plugin "java"]`
  section of `.plzconfig` (defaults to Maven Central), or a per-rule
  `repository`.
* **Checkers:** none found.
* **jvmup:** `--model`.
* **Stars:** 2,633.

### Kotlin Toolchain (formerly Amper)

* **Ecosystem:** Kotlin, Java, Android, Kotlin Multiplatform; JetBrains.
* **Status:** active, pre-1.0. The JetBrains/amper repository is archived
  (last release v0.10.0, 2026-03-31) and its README says Amper "is now
  part of Kotlin Toolchain"; JetBrains/kotlin-toolchain is at 0.14.1
  (2026-11-19). The CLI is `kotlin`.
* **Declared in:** `module.yaml` per module, `project.yaml` for the module
  list. `- io.ktor:ktor-client-core:2.2.0`. A project catalog
  `libs.versions.toml` (or `gradle/libs.versions.toml`, `[versions]` and
  `[libraries]` only) is referenced as `$libs.<key>`.
* **Repositories:** Maven layout; Maven Central and Google by default,
  more in a `repositories` list.
* **Reading:** static YAML and TOML. `kotlin show dependencies` prints
  the dependency graph (resolved, so not the right input for an
  exporter).
* **Checkers:** none found; Renovate's Gradle catalog support may read the
  catalog file (**unverified**).
* **jvmup:** candidate (medium) once the format settles; YAML and TOML
  need hand-written readers.
* **Stars:** 551 (kotlin-toolchain), 1,729 (archived amper).

### bld

* **Ecosystem:** Java; rife2.
* **Status:** active; 3.0.1 (2026-09-13).
* **Declared in:** a Java build class under `src/bld/java/`:
  `scope(compile).include(dependency("com.uwyn.rife2", "rife2", version(1,10,1)));`
  and `repositories = List.of(MAVEN_CENTRAL, RIFE2_RELEASES);`.
* **Repositories:** Maven layout.
* **Reading:** Java code; static reading is fragile.
* **Checkers:** built-in `./bld updates`, which also checks BOMs.
* **jvmup:** `--model`; bld already checks its own updates.
* **Stars:** 324.

### JeKa

* **Ecosystem:** Java, Kotlin.
* **Status:** active; 0.11.76 (2026-12-06). 0.11.75 removed the
  deprecated `dependencies.txt` name; `jeka.project.deps` replaces it and
  already existed in 0.11.74.
* **Declared in:** `jeka.project.deps`, an INI-like text file with
  sections such as `[version]` (versions and BOMs), `[compile]`,
  `[runtime]`, `[test]`:

  ```
  [version]
  io.micronaut.platform:micronaut-platform:5.2.9@pom
  [compile]
  io.micronaut.serde:micronaut-serde-jackson
  ```

  Build-class dependencies go in `jeka.classpath` in `jeka.properties`,
  or `@JkDep` in `jeka-src` code.
* **Repositories:** Maven layout; `jeka.repos.download` in
  `jeka.properties`, Maven Central when unset.
* **Checkers:** none found.
* **jvmup:** candidate (easy): a line-based file the stdlib can read;
  176 stars and no Renovate or Dependabot support.
* **Stars:** 176.

### Bach

* **Ecosystem:** modular Java (JPMS); orchestrates JDK tools.
* **Status:** experimental; no GitHub releases, latest tag 2024.05.23,
  last commit 2026-03-16. Requires JDK 25.
* **Declared in:** Java code under `.bach/`. How external modules are
  declared in the current version is **unverified**.
* **jvmup:** no.
* **Stars:** 237.

### Buildr

* **Ecosystem:** Java, Scala, Groovy; Ruby build files.
* **Status:** retired: the Apache Attic says it retired in July 2022.
  Last gem 1.5.8 (2019-07-14).
* **Declared in:** `buildfile` (Ruby).
  `compile.with "org.apache.axis2:axis2:jar:#{AXIS_VERSION}"`;
  `repositories.remote << "https://repo1.maven.org/maven2"`.
* **jvmup:** no.
* **Stars:** 140 (archived mirror).

### Kobalt

* **Ecosystem:** Kotlin, Java.
* **Status:** dead; 1.0.129 (2020-01-13), last commit 2022-01-22.
* **Declared in:** `kobalt/src/Build.kt` (Kotlin DSL),
  `dependencies { compile("group:artifact:version") }`.
* **Checkers:** built-in `--checkVersions` (source:
  `CheckVersions.kt`).
* **jvmup:** no.
* **Stars:** 436.

## Scripts

All four declare Maven coordinates inline in a source file, one per line or
annotation. A single static reader for these patterns (plus scala-cli
directives) would be cheap in Go; whether it is worth it depends on demand,
since scripts have few dependencies.

### JBang

* **Ecosystem:** Java, Kotlin, Groovy scripts and small apps.
* **Status:** active; 0.144.0 (2026-11-30).
* **Declared in:** comment lines at the start of a line.
  `//DEPS ch.qos.reload4j:reload4j:1.2.19`;
  `//REPOS mavencentral,acme=https://maven.acme.local/maven`. Any
  `//REPOS` line drops the Maven Central default unless listed.
* **Repositories:** Maven layout.
* **Checkers:** `jbang deps@jbangdev <script>`. JBang's docs say Renovate
  can update JBang dependencies, but Renovate's manager list has no
  `jbang` manager; how (custom regex manager?) is **unverified**.
* **jvmup:** candidate (easy) as part of a script reader; `--model` today.
* **Stars:** 1,889.

### Groovy Grape

* **Ecosystem:** Groovy scripts.
* **Status:** active, part of Groovy (6.0.1, 2026-11-27).
* **Declared in:** annotations.
  `@Grab('org.springframework:spring-orm:5.2.8.RELEASE')` or
  `@Grab(group='...', module='...', version='...')`;
  `@GrabResolver(name='restlet', root='http://maven.restlet.org/')`.
* **Repositories:** Ivy underneath (`defaultGrapeConfig.xml`, overridable
  in `~/.groovy/grapeConfig.xml`). The default config chains, among
  others, the local `~/.m2/repository` and an `ibiblio` resolver with
  `m2compatible="true"` (Maven Central). A custom grape config can use
  patterns `jvmup` cannot express.
* **Checkers:** none found.
* **jvmup:** candidate (easy) as part of a script reader; `--model` today.
* **Stars:** 5,500 (apache/groovy).

### Kotlin scripting

* **Ecosystem:** Kotlin scripts (`*.main.kts`).
* **Status:** active, part of Kotlin (2.5.0, 2026-12-02;
  `kotlin-main-kts` 2.5.0 on Central).
* **Declared in:** `@file:DependsOn("org.jetbrains.lets-plot:lets-plot-kotlin-jvm:3.0.2")`,
  `@file:Repository("https://jitpack.io")`.
* **Repositories:** Maven layout; the default repository is
  **unverified**.
* **Checkers:** Renovate `kotlin-script` (only `*.main.kts` by default).
* **jvmup:** candidate (easy) as part of a script reader.

### Ammonite

* **Ecosystem:** Scala scripts and REPL.
* **Status:** deprecated: the Ammonite site says "Ammonite is now
  deprecated" and points to Mill and the Scala 3 REPL. Last release
  3.0.9 (2026-03-27).
* **Declared in:** ``import $ivy.`com.lihaoyi::scalatags:0.7.0` ``;
  ``import $repo.`https://jitpack.io` ``.
* **jvmup:** no; scala-cli covers the same scripts.
* **Stars:** 2,628.

## Clojure

All three use Maven coordinates in Maven-layout repositories, with Maven
Central and Clojars as the defaults. The files are EDN or Clojure, which
the Go standard library cannot parse; an exporter needs a small EDN reader
or a JVM helper.

### Leiningen

* **Status:** active; 2.13.1 (2026-11-11, Clojars and GitHub mirror). The
  repository moved to Codeberg; GitHub is a mirror.
* **Declared in:** `project.clj`.
  `:dependencies [[org.clojure/clojure "1.11.4"]]`, `:repositories`,
  `:plugins`, profiles.
* **Repositories:** Maven layout; defaults `central`
  (`https://repo1.maven.org/maven2/`) and `clojars`
  (`https://repo.clojars.org/`) in `leiningen-core`.
* **Reading:** `project.clj` is a `defproject` form and is mostly data,
  but it is code and may compute values. `lein deps :tree` prints the
  resolved tree.
* **Checkers:** antq, lein-ancient (GitHub repository archived at 0.7.0,
  but 1.0.0 was published to Clojars on 2026-05-16; development moved to
  Codeberg), Renovate `leiningen`.
* **jvmup:** **candidate (medium).**
* **Stars:** 7,289 (GitHub mirror).

### Clojure CLI and tools.deps

* **Status:** active; Clojure CLI 1.12.8.1686 and tools.deps 0.33.1655,
  both 2026-12-03.
* **Declared in:** `deps.edn` (also `bb.edn` for Babashka).
  `{:deps {org.clojure/tools.reader {:mvn/version "1.1.1"}}}`; aliases
  add more. Git deps (`:git/sha`, `:git/tag`) and local deps
  (`:local/root`) are common.
* **Repositories:** `:mvn/repos`; `central` and `clojars` always present.
* **Reading:** static EDN data. `clj -X:deps tree` and `clj -X:deps list`
  print the resolved graph; `clj -X:deps find-versions :lib ...` lists
  versions.
* **Checkers:** antq, Renovate `deps-edn` (also `bb.edn`).
* **jvmup:** **candidate (medium).** Git and local deps would be
  `unchecked`.
* **Stars:** 55 (clojure/tools.deps); not a useful signal.

### Boot

* **Status:** dead; 2.8.3 (2019-04-13), last commit 2021-04-22.
* **Declared in:** `build.boot`,
  `(set-env! :dependencies '[[me.raynes/conch "0.8.0"]])`.
* **Checkers:** antq reads `build.boot`.
* **jvmup:** no.
* **Stars:** 1,748.

## Resolver only

### Coursier

* **What it is:** a dependency resolver library and CLI (`cs`), used by
  sbt, Mill, scala-cli, Bleep, Pants and Ammonite. Not a build tool: it
  has no project file.
* **Status:** active; 2.1.27 (2026-11-18).
* **Repositories:** Maven layout and Ivy (`ivy:` URLs with patterns);
  CLI defaults are `~/.ivy2/local` and Maven Central.
* **Commands:** `cs resolve` (transitive graph from POMs),
  `cs complete-dep group:artifact:` (lists versions).
* **jvmup:** no; it has nothing declared to check. It matters as the
  resolver behind several tools above.
* **Stars:** 2,144.

## Others

Smaller, niche or dead tools, checked more briefly.

| Tool | What | Status, latest | Declares | jvmup fit |
|---|---|---|---|---|
| [Seed](https://github.com/tindzk/seed) | Scala build tool | dead; 0.1.7, 2020-05-01; last commit 2020-12-11 | `build.toml`, `scalaDeps` / `javaDeps` | No |
| [Saker.build](https://github.com/sakerbuild/saker.build) | incremental build system | dormant; tag v0.8.20, last commit 2025-01-01 | own build scripts; dependency model **unverified** | No |
| [Savant](https://github.com/savant-build/savant-core) | Java build tool | low activity; 2.2.0, 2026-03-12; 13 stars | build file and repository layout **unverified** | No |
| [jpm](https://github.com/codejive/java-jpm) | npm-like dependency fetcher for plain Java | active; 0.6.7, 2026-03-31 | `app.yml`, `com.github.lalyos:jfiglet: 0.0.9` | `--model` |
| [jgo](https://github.com/apposed/jgo) | Python launcher for Maven artifacts | active; 3.3.3 (PyPI), 2026-11-19 | command line `g:a:v`, `jgo.toml` | `--model` |
| [bnd workspace](https://github.com/bndtools/bnd) | OSGi builds (also Maven and Gradle plugins) | active; 7.5.0, 2026-11-12 | `MavenBndRepository` index file (`cnf/*.mvn`), one GAV per line, e.g. `org.osgi:osgi.core:6.0.0` | `--model`; the index file is trivial to read |
| [Eclipse Tycho](https://github.com/eclipse-tycho/tycho) | Maven extension for Eclipse/OSGi | active; 5.0.4, 2026-08-16 | OSGi metadata; resolves from update sites and p2 repositories | No (p2, not Maven layout); whether the Maven exporter handles Tycho builds is **unverified** |
| [shadow-cljs](https://github.com/thheller/shadow-cljs) | ClojureScript compiler and build tool | active; 3.5.15 (Clojars), 2026-11-30 | `shadow-cljs.edn` | with the Clojure candidates; antq reads it |
| [Babashka](https://github.com/babashka/babashka) | Clojure scripting | active; 1.13.230, 2026-11-19 | `bb.edn` (`deps.edn` format) | with the Clojure candidates; Renovate and antq read it |
| [Elide](https://github.com/elide-dev/elide) | polyglot runtime with `elide install` and `elide build` for JVM projects | active; 1.7.0+20261205, 2026-12-05 | manifest format **unverified** | not assessed |

Not researched: historical tools such as Gant, Raven and Quokka, and
OSGi-specific Renovate support (`osgi` manager, Sling feature files).

## Candidates for jvmup

Ranked by audience, how well the tool fits the model, and effort.

1. **Clojure CLI (`deps.edn`) and Leiningen** — all Maven coordinates on
   Central and Clojars, with Renovate managers for both and two dedicated
   checkers (antq, lein-ancient); one EDN reader would serve `deps.edn`,
   `bb.edn` and `shadow-cljs.edn`.
2. **scala-cli** — `scala-cli --power export --json` already gives
   declared dependencies with physical names and resolvers, so the
   exporter is small, and it reaches the same Scala users as the sbt
   support.
3. **Bazel with rules_jvm_external** — the most-starred tool on this page,
   with Maven coordinates in `maven.install` and a Renovate manager for
   them, but Starlark needs a careful subset reader.
4. **Ant with Ivy or Maven Resolver Ant Tasks** — XML parses with the
   stdlib and Renovate added an `ant` manager, but custom Ivy resolvers
   will often be `unchecked`.
5. **Script directives (JBang `//DEPS`, Kotlin `@file:DependsOn`, Groovy
   `@Grab`)** — one cheap line-based reader; scripts are small, so value
   per user is low.
6. **Kotlin Toolchain (formerly Amper)** — clean Maven coordinates in
   `module.yaml`, but pre-1.0, recently renamed, and YAML needs a
   hand-written reader; wait for 1.0.
7. **JeKa** — trivial file format, but 176 stars and no bot support.
8. **Pants, Please, Buck2, bld, Bleep, bnd** — better served by a
   `--model` script than a built-in exporter.

Not worth it: CBT, Kobalt, Boot, Buildr, Seed (dead); Fury (no dependency
model yet); Ammonite (deprecated); Bach (no stable dependency model);
Tycho (p2); Coursier (not a build tool).

## Sources

Releases, tags, stars and archive status: GitHub API (`gh api
repos/<owner>/<repo>`, `/releases`, `/tags`) on 2026-12-06 for every
repository linked below. Maven Central and Clojars: `maven-metadata.xml` and
directory listings under `https://repo1.maven.org/maven2/` and
`https://repo.clojars.org/`.

* Maven: <https://github.com/apache/maven/releases>,
  <https://repo1.maven.org/maven2/org/apache/maven/apache-maven/>,
  <https://maven.apache.org/whatsnewinmaven4.html>
* Polyglot Maven: <https://github.com/takari/polyglot-maven>
* mvnd: <https://github.com/apache/maven-mvnd/releases>
* Gradle: <https://github.com/gradle/gradle/releases>
* sbt: <https://github.com/sbt/sbt/releases>
* Mill: <https://github.com/com-lihaoyi/mill/releases>,
  <https://repo1.maven.org/maven2/com/lihaoyi/mill-dist/>
* scala-cli: <https://github.com/VirtusLab/scala-cli/releases>,
  <https://scala-cli.virtuslab.org/docs/commands/export>,
  <https://scala-cli.virtuslab.org/docs/reference/directives>
* Bleep: <https://github.com/oyvindberg/bleep>,
  `docs/reference/cli/build/update-deps.mdx` in that repository
* Fury: <https://github.com/propensive/fury>
* CBT: <https://github.com/cvogt/cbt>
* Ant and Ivy: <https://repo1.maven.org/maven2/org/apache/ant/ant/>,
  <https://repo1.maven.org/maven2/org/apache/ivy/ivy/>,
  <https://ant.apache.org/ivy/history/latest-milestone/resolver/ibiblio.html>,
  <https://github.com/apache/maven-resolver-ant-tasks/releases>
* Bazel: <https://github.com/bazelbuild/bazel/releases>,
  <https://github.com/bazel-contrib/rules_jvm_external/releases>,
  <https://github.com/bazel-contrib/rules_jvm_external> (README)
* Buck, Buck2: <https://github.com/meta/buck>,
  <https://github.com/meta/buck2> (`prelude/remote_file.bzl`,
  `tools/maven_to_buck/`), <https://buck2.build/docs/>
* Pants: <https://github.com/pantsbuild/pants/releases>,
  <https://www.pantsbuild.org/stable/docs/jvm/java-and-scala>,
  <https://www.pantsbuild.org/stable/reference/subsystems/coursier>
* Please: <https://github.com/thought-machine/please/releases>,
  <https://please.build/plugins.html>
* Kotlin Toolchain / Amper: <https://github.com/JetBrains/amper>,
  <https://github.com/JetBrains/kotlin-toolchain> (`docs/src/user-guide/dependencies.md`,
  `ShowDependenciesCommand.kt`), <https://kotlin-toolchain.org/dev>
* bld: <https://github.com/rife2/bld>,
  <https://github.com/rife2/bld/wiki/Dependencies>
* JeKa: <https://github.com/jeka-dev/jeka> (`release-notes.md`),
  <https://jeka-dev.github.io/jeka/reference/properties/>,
  <https://github.com/djeang/micronaut-jeka-template/blob/master/jeka.project.deps>
* Bach: <https://github.com/sormuras/bach>
* Buildr: <https://attic.apache.org/projects/buildr.html>,
  <https://rubygems.org/gems/buildr>, <https://github.com/apache/buildr>
* Kobalt: <https://github.com/cbeust/kobalt>
* JBang: <https://github.com/jbangdev/jbang/releases>,
  <https://www.jbang.dev/documentation/jbang/latest/dependencies.html>
* Groovy Grape: <https://groovy-lang.org/grape.html>,
  `subprojects/groovy-grape-ivy/src/main/resources/groovy/grape/ivy/defaultGrapeConfig.xml`
  in <https://github.com/apache/groovy>,
  <https://repo1.maven.org/maven2/org/apache/groovy/groovy/>
* Kotlin scripting: <https://github.com/JetBrains/kotlin/releases>,
  <https://repo1.maven.org/maven2/org/jetbrains/kotlin/kotlin-main-kts/>
* Ammonite: <https://ammonite.io/>,
  <https://github.com/com-lihaoyi/Ammonite/releases>
* Leiningen: <https://codeberg.org/leiningen/leiningen>,
  <https://github.com/technomancy/leiningen> (mirror; `sample.project.clj`,
  `leiningen-core/src/leiningen/core/project.clj`),
  <https://repo.clojars.org/leiningen/leiningen/>
* Clojure CLI: <https://clojure.org/reference/deps_edn>,
  <https://clojure.org/reference/clojure_cli>,
  <https://github.com/clojure/brew-install/releases>,
  <https://repo1.maven.org/maven2/org/clojure/tools.deps/>
* Boot: <https://github.com/boot-clj/boot>
* Coursier: <https://github.com/coursier/coursier/releases>,
  `doc/docs/other-repositories.md` and `doc/docs/cli-complete.md` in that
  repository, <https://get-coursier.io/docs/cli-overview>
* antq: <https://github.com/clj-commons/antq> (`README.adoc`)
* lein-ancient: <https://github.com/xsc/lein-ancient>,
  <https://repo.clojars.org/lein-ancient/lein-ancient/>
* Renovate managers: <https://github.com/renovatebot/renovate/tree/main/lib/modules/manager>
  (`ant`, `bazel-module`, `bazel`, `kotlin-script`, `deps-edn`,
  `leiningen`, `osgi`)
* Dependabot: <https://github.com/dependabot/dependabot-core> (top-level
  ecosystem directories; `bazel/README.md`,
  `bazel/lib/dependabot/bazel/file_parser.rb`)
* bnd: <https://bnd.bndtools.org/plugins/maven.html>
* Others: the repositories linked in the [Others](#others) table;
  jgo version from <https://pypi.org/pypi/jgo/json>
