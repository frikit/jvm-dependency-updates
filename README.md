# jvm-dependency-updates

`jvmup` is one native binary that reports available updates for the
dependencies, BOMs and build plugins of JVM builds (**sbt, Mill, Maven,
Gradle, Bazel, Pants, Please, Buck2, Kotlin Toolchain (Amper), Bleep, JeKa, bld,
Leiningen, Clojure CLI, Ant/Ivy, scala-cli** and **JBang, Kotlin and Groovy
scripts**) for Java, Scala, Kotlin, Groovy and Clojure, without installing
anything into the build.

```
$ jvmup
core
  Dependency                         Current     Patch          Minor          Major
  com.google.guava:guava [compile]   32.0.0-jre  -> 32.0.1-jre  -> 32.1.3-jre  -> 33.8.0-jre
  org.typelevel:cats-core [compile]  2.9.0       -              -> 2.13.0      -

project (sbt build)
  Plugins
  Dependency                            Current  Patch     Minor      Major
  org.scala-sbt:sbt                     1.9.9    -         -> 1.13.2  -> 2.1.4
  org.scalameta:sbt-scalafmt [compile]  2.5.0    -> 2.5.6  -> 2.6.2   -

4 outdated, 0 current, 0 unchecked, 0 missing
```

* **Every mainstream JVM build tool**: sbt 1.x and 2.x, Mill, Maven, Gradle
  (Groovy and Kotlin DSL, version catalogs) are exported by running the tool.
  CI tests sbt 1.9.9, 1.13.2 and 2.1.4, Mill 1.0.6 and 1.4.2, Gradle 8.5 and
  9.9.4, and the Maven of GitHub's runners. Versions tested before: sbt 1.11.7,
  1.13.0 and 2.1.1, Mill 1.4.1, Maven 3.2.5 (the oldest Maven jvmup runs),
  3.5.4, 3.6.0, 3.6.2, 3.6.3, 3.8.8, 3.9.15, 3.10.2 and 3.10.3, and Gradle
  8.10.1, 8.14.4, 9.0.0 and 9.9.3.
* **Every other file-based build**: Bazel (`rules_jvm_external`), Pants,
  Please, Buck2, Kotlin Toolchain (Amper), Bleep, JeKa, bld, Leiningen,
  Clojure CLI, Ant with Ivy or Maven Resolver, scala-cli, JBang, Kotlin and
  Groovy scripts are read from their files without running anything (still, do
  not check a build you do not trust: [security](SECURITY.md)). See
  [supported builds](docs/supported-builds.md) and the
  [examples repository](https://github.com/frikit/jvm-dependency-updates-examples).
* **What you declared**, including build plugins and the build tool itself,
  not the transitive graph.
* **Only your repositories**: versions are looked up in the repositories the
  build declares, with credentials and mirrors from your usual config.
* **Sensible rules**: no pre-releases for stable versions, `-jre` stays
  `-jre`, Scala 2.12 stays 2.12, BOM-managed versions point at the BOM, and
  sbt versions that Play's or Twirl's sbt plugin sets point at that plugin.
* **CI-ready**: text, Markdown and JSON output; `--fail-on-updates` and
  `--strict` exit codes.
* **Extensible**: any tool that writes the JSON model gets the same checks
  (`jvmup check --model`).

## Quick start

```sh
brew install frikit/tap/jvmup   # macOS and Linux
scoop bucket add frikit https://github.com/frikit/homebrew-tap; scoop install frikit/jvmup   # Windows

cd path/to/your/build
jvmup                        # report
jvmup --format markdown      # for a pull request or job summary
jvmup --fail-on-updates      # CI gate: exit 1 when something is outdated
```

Prebuilt binaries are on [GitHub releases](https://github.com/frikit/jvm-dependency-updates/releases)
(macOS, Linux and Windows, amd64 and arm64); the Homebrew formula and the
Scoop manifest live in
[frikit/homebrew-tap](https://github.com/frikit/homebrew-tap). Other ways to
install are in [getting started](docs/getting-started.md).

## How it works

```
build ──(exporter: runs the build tool once)──▶ JSON model ──(native core)──▶ report + exit code
```

Exporters ask the build tool what is declared (an injected sbt AutoPlugin,
`mill showNamed` and a Mill plugin loaded with `--import`, Maven's effective POM,
a Gradle init script) and never resolve
dependencies. The Go core fetches `maven-metadata.xml` concurrently from the
declared repositories and applies the version rules. See
[architecture](docs/architecture.md).

Prefer a task inside your build tool? Plugins, and drop-in files for all but Maven, for
`sbt jvmupUpdates`, `gradle jvmupUpdates`, Maven and Mill are in
[`plugins/`](plugins/) — see [build-tool plugins](docs/integration/build-tool-plugins.md).

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | install, first run, reading the report |
| [Usage](docs/usage.md) | commands, flags, output formats, exit codes |
| [Supported builds](docs/supported-builds.md) | what jvmup reads for each build tool, defaults and limits |
| [Version rules](docs/version-rules.md) | what counts as an update; statuses |
| [Repositories and credentials](docs/repositories-and-credentials.md) | private repositories, mirrors, failures |
| [Build-tool plugins](docs/integration/build-tool-plugins.md) | sbt, Gradle, Maven, Mill |
| [CI](docs/integration/ci.md) | GitHub Actions, GitLab CI |
| [The dependency model](docs/integration/model.md) | JSON contract for other tools |
| [Troubleshooting](docs/troubleshooting.md) | common errors |
| [Compatibility](docs/compatibility.md) | what stays stable across 1.x releases |
| [Architecture](docs/architecture.md) | design, invariants, packages |
| [Comparison](docs/comparison.md) | other update checkers, side-by-side runs, gaps |
| [JVM build tools](docs/jvm-build-tools.md) | every JVM build tool, how it declares dependencies, which jvmup could support next |
| [Contributing](CONTRIBUTING.md) | setup, tests, releasing |
| [AGENTS.md](AGENTS.md), [llms.txt](llms.txt), [llms-full.txt](llms-full.txt) | for coding agents and language models |

## Repository layout

| Path | What |
|---|---|
| `cmd/jvmup`, `internal/` | the Go core: CLI, model, exporters, repository client, version rules, reports |
| `plugins/{sbt,gradle,maven,mill}` | build-tool plugins (separate builds) and drop-in files |
| `testdata/` | small real builds per tool, used by the integration tests |
| `docs/` | documentation |
| `.github/workflows` | CI and release |

## Known gaps

* Run on real projects: sbt 1.9–1.13 and 2.1 (including scala-xml with
  Scala.js and Native), Gradle 8.7–9.9 (Exposed, detekt), Maven
  (spring-petclinic, jhipster, maven-resolver, a Quarkus app) and Mill 1.0.6
  and 1.4.1 (fansi). Mill below 1.0 is refused with exit 2, as are
  `build.sc` and `build.mill.scala` builds on Mill 1.1 or later.
* Credentials, mirrors and proxies are tested against local HTTP
  repositories and proxies, through exports of real sbt 1.9 and 2.1, Maven,
  Gradle and Mill builds. coursier is the dependency resolver that sbt, Mill
  and scala-cli use. Covered:
  * `settings.xml` servers, mirrors and proxies, `JVMUP_REPO_*`, `~/.sbt`
    and coursier credentials and mirrors, and Gradle properties;
  * JVM proxy options, SOCKS4 and SOCKS5 included, and coursier's own proxy
    setup in Mill, scala-cli, Pants and Bazel;
  * the credentials Maven, Gradle and sbt resolve themselves, and those Mill
    resolves (repository URLs and coursier `Authentication`, realm and
    optional included, in `repositoriesTask` and the meta-build);
  * those in Leiningen, Ivy, Bazel, Amper, JeKa, bld and bleep
    configuration.
* Some credentials are not used. For these, use `JVMUP_REPO_<ID>_*` or
  `HTTPS_PROXY` (`http_proxy` for Leiningen):
  * those from `-I` init scripts or `-P` on your own Gradle command line;
  * `-D` options on the `jeka` or `./bld` command line;
  * the tokens bleep gets from `gh`, `gcloud` or `glab` for its `github://`,
    `artifactregistry://` and `gitlab://` resolvers;
  * Gradle AWS credentials, credentials of sbt before 1.3, passwords in
    Maven 4's encryption format and scala-cli `config.json` credentials
    whose user or password is a `command:`;
  * with `--model`, anything but the files and variables jvmup reads.
* Maven: only profiles active in the export run are reported (activated by
  JDK, OS, property, file, `.mvn/maven.config` or `settings.xml`, as Maven
  decides); declarations in inactive profiles are not.
* Maven: when Maven cannot build the model, jvmup reads the POM files
  itself and exits `2`; parents and imported BOMs that are neither in the
  build nor in the local repository, and plugin versions from Maven's
  defaults, are left out, and a profile whose activation needs the Java or
  OS facts jvmup could not learn (Maven did not start) is taken as
  inactive ([details](docs/supported-builds.md#when-maven-cannot-build-the-model)).
* Maven: the Maven version a plugin update needs is read from its POM's
  `<prerequisites>`; plugins that state it only in the jar's `plugin.xml`
  (quarkus-maven-plugin, openapi-generator-maven-plugin) are not labelled.
* Gradle: content-filter rules on versions (`includeVersion`),
  configurations (`onlyForConfigurations`) or attributes leave the
  dependencies they may affect unchecked. A substitution that only changes
  a dependency's version, like a force, keeps the declared version.
* sbt: each other `crossScalaVersions` entry reuses the project's
  resolvers; a project sbt cannot evaluate at that Scala version is warned
  about and checked only at its current one. `--exclude` on one Scala
  version's artifact (`cats-core_3`) does not remove a row shared with
  other Scala versions.
* Publishing the build-tool plugins to Maven Central or the Gradle Plugin
  Portal is out of scope for now: the `jvmup` command does the same work.
  Use a [drop-in file](docs/integration/build-tool-plugins.md) or build a
  plugin locally.
* Windows: jvmup refuses to pass an argument containing `%` (such as a
  path with `%` in it) to a `.bat` or `.cmd` launcher, because `cmd.exe`
  would expand it.

## Related projects

`jvmup` borrows ideas from these tools; the
[comparison](docs/comparison.md) shows what they do differently.

* [sbt-updates](https://github.com/rtimush/sbt-updates): the patch / minor /
  major report for sbt that this project started from. Mill's built-in
  `showUpdates` is a port of it.
* [Scala Steward](https://github.com/scala-steward-org/scala-steward):
  update pull requests for Scala builds, with Scala-aware version rules.
* [gradle-versions-plugin](https://github.com/ben-manes/gradle-versions-plugin),
  [version-catalog-update-plugin](https://github.com/littlerobots/version-catalog-update-plugin),
  [refreshVersions](https://github.com/Splitties/refreshVersions) and
  [Caupain](https://github.com/deezer/caupain) for Gradle.
* [versions-maven-plugin](https://www.mojohaus.org/versions/versions-maven-plugin/)
  and [Maveniverse Toolbox](https://github.com/maveniverse/toolbox) for Maven.
* [Renovate](https://docs.renovatebot.com/) and
  [Dependabot](https://docs.github.com/en/code-security/dependabot):
  pull request bots for many ecosystems.
* [antq](https://github.com/clj-commons/antq) for Clojure and
  [rules_jvm_external](https://github.com/bazel-contrib/rules_jvm_external)
  for Bazel.

## License

Apache License 2.0, see [LICENSE](LICENSE). Contributions are welcome — see
[CONTRIBUTING.md](CONTRIBUTING.md).
