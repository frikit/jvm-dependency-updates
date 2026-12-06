# Comparison with other tools

`jvmup` builds on ideas from a long line of update checkers. This page lists
them, shows what happened when we ran them next to `jvmup` on the same
builds, and records what they cover that `jvmup` does not yet.

Two kinds of evidence are kept apart:

* **Ran**: the tool was run on 2026-12-06 on the builds in
  [`testdata/`](../testdata) and on a set of awkward real artifacts, with the
  version and command given below.
* **Docs**: taken from the tool's documentation, changelog or source, not
  run here.

## The tools

| Tool | Build tools | What it is | Latest release |
|---|---|---|---|
| [sbt-updates](https://github.com/rtimush/sbt-updates) | sbt 1.x, 2.x | sbt plugin, `dependencyUpdates` task | 0.7.1, 2026-10 |
| [Mill `showUpdates`](https://mill-build.org/) | Mill | built into Mill, ported from sbt-updates | Mill 1.4.1, 2026-12 |
| [Scala Steward](https://github.com/scala-steward-org/scala-steward) | sbt, Mill, Maven, scala-cli, Gradle version catalogs | bot that opens pull requests | 0.40.0, 2026-11 |
| [scala-cli `dependency-update`](https://scala-cli.virtuslab.org/) | `//> using dep` directives | built into scala-cli | 1.19.0, 2026-11 |
| [gradle-versions-plugin](https://github.com/ben-manes/gradle-versions-plugin) (ben-manes) | Gradle | Gradle plugin, `dependencyUpdates` task | 0.67.0, 2026-10 |
| [version-catalog-update-plugin](https://github.com/littlerobots/version-catalog-update-plugin) | Gradle version catalogs | Gradle plugin that rewrites `libs.versions.toml` | 1.1.2, 2026-10 |
| [refreshVersions](https://github.com/Splitties/refreshVersions) | Gradle | settings plugin, updates written as comments | 0.60.6, 2025-08 |
| [Caupain](https://github.com/deezer/caupain) | Gradle version catalogs | native CLI, also a Gradle plugin and GitHub Action | 1.11.2, 2026-12 |
| [versions-maven-plugin](https://www.mojohaus.org/versions/versions-maven-plugin/) | Maven | Maven plugin, `display-*-updates` and `use-latest-*` goals | 2.26.0, 2026-12 |
| [Maveniverse Toolbox](https://github.com/maveniverse/toolbox) | Maven | Maven plugin and CLI with version goals | 0.16.2, 2026-11 |
| [Renovate](https://docs.renovatebot.com/) | Maven, Gradle (catalogs, wrapper), sbt, scalafmt, Kotlin scripts, Leiningen, deps.edn, Bazel | bot that opens pull requests; parses files without running the build | 45.16.2, 2026-12 |
| [Dependabot](https://docs.github.com/en/code-security/dependabot) | Maven (and wrapper), Gradle (and wrapper, catalogs), sbt (since 2026-05), Bazel | GitHub's pull request bot | dependabot-core 0.407.0, 2026-11 |
| [antq](https://github.com/clj-commons/antq) | deps.edn, Leiningen, pom.xml, GitHub Actions | Clojure CLI | 2.11.1276, 2025-03 |
| [rules_jvm_external](https://github.com/bazel-contrib/rules_jvm_external) | Bazel | `bazel run @maven//:outdated` | 7.2, 2026-10 |

Related but not update checkers: sbt-version-policy (binary compatibility),
dependency-analysis-gradle-plugin (unused dependencies), OWASP
dependency-check, Snyk and OSV (security advisories).

## Head to head on the test builds (ran)

Commands, each in a copy of the build:

| Tool | Command |
|---|---|
| jvmup (v0.2.0) | `jvmup --show-current` |
| sbt-updates 0.7.1 | `addSbtPlugin` in `project/plugins.sbt`, then `sbt dependencyUpdates` |
| Mill 1.4.1 | `mill mill.scalalib.Dependency/showUpdates` (and `--meta-level 1` for build plugins) |
| versions-maven-plugin 2.26.0 | `mvn versions:display-dependency-updates display-plugin-updates display-parent-updates display-property-updates` |
| gradle-versions-plugin 0.67.0 | applied by an init script, `gradle dependencyUpdates -Drevision=release` |
| Renovate 45.16.2 | `renovate --platform=local --dry-run=lookup` |

What each one found:

| Build | jvmup | Others |
|---|---|---|
| `sbt1-basic` | 6 libraries, sbt itself (1.9.9 → 1.13.1, 2.1.2) and the sbt-scalafmt plugin; scala-library stays on 2.13 | **sbt-updates** found the same libraries but offered scala-library 2.13.12 → 3.10.1, and checks plugins only when it is also added to `project/project` (it then offered the meta-build's scala-library 2.12.18 → 3.10.1). **Renovate** found the same libraries, also offered Scala 3.10.1, and needed a GitHub token to check the sbt version. |
| `sbt2-basic` | 4 libraries, sbt 2.1.1 → 2.1.2, sbt-scalafmt | **sbt-updates** found the same 4 libraries. |
| `mill-basic`, `mill-java` | libraries, the BOM, the Mill version and the `mill-scalafix` build plugin | **Mill** found the libraries but listed every newer version instead of the latest per kind, mixed Guava `-jre` and `-android` versions in one list, needed `--meta-level 1` for the build plugin and did not check the Mill version. **Renovate** has no Mill support and found nothing. |
| `maven-multi` | 3 libraries, the jackson BOM once, 2 build plugins, the Maven wrapper version | **versions-maven-plugin** expanded the jackson BOM into 63 managed entries in every module (`processDependencyManagementTransitive=false` reports it once), grouped plugin updates by the Maven version they need, and did not check the wrapper. **Renovate** found the same updates, including the wrapper (3.8.8 → 3.10.2). |
| `maven-boot` | the Spring Boot parent (3.1.0 → 3.1.12, 3.5.16, 4.2.0); the starter shown as managed by it | **versions-maven-plugin** listed about 1,200 entries managed by the Boot BOM, including `graphql-java 20.2 → 230521-nf-execution` and `jcc 11.5.8.0 → 12.1.5.0_special_89304`. |
| `gradle-groovy`, `gradle-kotlin` | libraries, the BOM, plugins from the `plugins {}` block and the buildscript classpath | **gradle-versions-plugin** found the same declared libraries, plus tool dependencies that plugins add (Kotlin compiler, ABI tools), and checked the Gradle version. **Renovate** matched jvmup on the version catalog and build files. |

## Awkward versions (ran)

The same dependencies, declared in a Maven POM, a Gradle build and an sbt
build, plus a `jvmup check --model` file:

| Dependency, current | jvmup | versions-maven-plugin | gradle-versions-plugin | sbt-updates | Renovate |
|---|---|---|---|---|---|
| `commons-collections` 3.2.2 (old date-numbered releases in metadata) | **→ 20040616** | → 20040616 | → 20040616 | → 20040616 | no update |
| `graphql-java` 20.2 (date-tagged builds such as `230521-nf-execution`) | 20.9, 26.2 | → 230521-nf-execution | 20.9 → 230521-nf-execution | 20.9, 26.2 | 20.9, 26.2 |
| `com.ibm.db2:jcc` 11.5.8.0 (`12.1.5.0_special_89304`) | 11.5.9.0, 12.1.5.0 | → 12.1.5.0_special_89304 | 11.5.9.0, 12.1.5.0 | 11.5.9.0, 12.1.5.0 | 11.5.9.0, 12.1.5.0_special_89304 |
| `org.hibernate:hibernate-core` 5.6.15.Final (7.x is a relocation to `org.hibernate.orm`) | **→ 7.4.17.Final** | → 7.4.17.Final | not resolved (test setup) | → 7.4.17.Final | → 7.4.17.Final, with the replacement `org.hibernate.orm:hibernate-core` |
| `androidx.compose.ui:ui` 1.5.0-alpha01 | 1.5.4, 1.14.0-alpha02 | → 1.13.1 | 1.5.4 → 1.14.0-alpha02 | 1.5.4, 1.14.0-alpha02 | → 1.13.1 |
| `jackson-annotations` 2.15.0 (2.x line ends at `2.23`, not `2.23.0`) | 2.15.4, 2.23 | → 2.23 | 2.15.4 → 2.23 → 3.0-rc5 (pre-release shown as a separate step) | 2.15.4, 2.23 | → 2.23 |
| `jetty-server` 9.4.50.v20221201 | 9.4.58.v20250814, 12.1.16 | → 12.1.16 | 9.4.58.v20250814 → 12.1.16 | 9.4.58.v20250814 → 12.1.16 | 9.4.58.v20250814, 12.1.16 |

`jvmup` alone was also checked on `asm:asm` 3.1 (offered
`20041228.180559`, the same date-version problem), `mssql-jdbc`
`11.2.0.jre11` and `.jre8` (each stays on its suffix), `guava`
`31.0-android` (stays `-android`) and `javafx-base` 17.0.2 (no `-ea`
builds offered). scala-cli 1.19.0 offered neither `20040616` nor
`230521-nf-execution`.

## Feature coverage

✓ supported, ✗ not supported, ~ partly or with extra setup, ? not known,
– not applicable. Columns marked † are from documentation only; the others
were run.

| | jvmup | sbt-updates | Mill | Scala Steward † | gradle-versions | versions-maven | Renovate | Dependabot † | Caupain † |
|---|---|---|---|---|---|---|---|---|---|
| sbt / Mill / Maven / Gradle | ✓ ✓ ✓ ✓ | sbt | Mill | ✓ ✓ ✓ ~ (catalogs) | Gradle | Maven | ✓ ✗ ✓ ✓ | ✓ ✗ ✓ ✓ | Gradle catalogs |
| No change to the build needed | ✓ | ✗ | ✓ | ✓ | ~ (init script) | ✓ | ✓ | ✓ | ✓ |
| Build plugins | ✓ | ~ (`project/project`) | ~ (`--meta-level 1`) | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Build tool version | sbt, Mill, Maven wrapper; **not Gradle** | ✗ | ✗ | sbt, scalafmt | Gradle | ✗ | Maven and Gradle wrappers, sbt | Maven and Gradle wrappers | Gradle wrapper |
| Latest patch / minor / major | ✓ | ✓ | ✗ (all versions) | ~ (one series at a time) | ✓ | ✗ (newest only) | ✓ | ? | ? |
| Pre-releases hidden for stable versions | ✓ | ✓ | ✓ | ✓ | ~ (shown as a separate step) | ✓ | ✓ | ✓ | ✓ |
| `-jre` stays `-jre` | ✓ | ✓ | ✗ | ~ (manual pin) | ✓ | ✓ | ✓ | ? | ✓ |
| Scala 2 stays on Scala 2 | ✓ | ✗ | – | ✓ | – | – | ✗ | ? | – |
| Date-numbered releases ignored | ✗ | ✗ | ? | ? | ✗ | ✗ | ✓ | ? | ? |
| Relocations reported | ✗ | ✗ | ? | ~ (migration list) | ? | ✗ | ✓ | ? | ? |
| BOM reported once, members managed | ✓ | – | ✓ | ? | ✓ | ~ (option) | ✓ | ? | – |
| Ignore rules by version (regex, "stay on 2.x") | ✗ | ✓ | ✗ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Minimum release age | ✗ | ✗ | ✗ | ✓ | ✗ | ✓ | ✓ | ✓ | ? |
| Apply updates / open pull requests | ✗ | ✗ | ✗ | ✓ | ✗ | ✓ | ✓ | ✓ | ✓ |
| CI gate (exit code) | ✓ | ✓ | ✗ | – | ~ | ~ (enforcer rule) | – | – | ? |
| JSON or Markdown output | ✓ | ~ (CSV) | ✗ | – | ✓ | ~ (text file) | – | – | ✓ |
| Native binary | ✓ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ |

The "ran" cells for sbt-updates, Mill, gradle-versions-plugin,
versions-maven-plugin and Renovate cover what was exercised above; options
such as ignore rules and release age come from their documentation.

## What jvmup is missing

In rough priority order.

**Wrong results (reproduced above)**

1. **Date-numbered versions.** `commons-collections` 3.2.2 → `20040616`
   and `asm` 3.1 → `20041228.180559`. Renovate and scala-cli did not offer
   them. A fix: skip candidates whose first segment looks like a date
   (eight digits or more) when the current version does not.
2. **Relocations.** `org.hibernate:hibernate-core` 7.x is only a pointer to
   `org.hibernate.orm`. Renovate reads `<relocation>` from the candidate's
   POM and suggests the new coordinates.

**Coverage**

3. **Gradle wrapper version.** The Maven wrapper is checked;
   `gradle/wrapper/gradle-wrapper.properties` is not (gradle-versions-plugin,
   Renovate, Dependabot and Caupain check it).
4. **`crossScalaVersions`.** Only the current `scalaVersion` is checked, so
   an update missing for another Scala version goes unnoticed. Scala Steward
   checks every Scala version; sbt-updates shows only updates available for
   all of them.
5. **More Maven inputs:** plugin `<dependencies>`, `annotationProcessorPaths`
   and `.mvn/extensions.xml` (versions-maven-plugin, Dependabot and Renovate
   read some of these).
6. **scalafmt version** in `.scalafmt.conf` (Scala Steward, Renovate).
7. **Maven requirement of plugin updates.** versions-maven-plugin groups
   plugin updates by the Maven version they need.

**Policy**

8. **Ignore rules by version** (exact, regex, "stay on 2.x") and caps on
   update kind (patch or minor only). `--exclude` works on coordinates only.
9. **Minimum release age.** `maven-metadata.xml` has no per-version dates;
   Renovate takes them from the candidate POM's `Last-Modified` header.
10. **Ignore markers in build files**, such as `// scala-steward:off` or
    `# @pin`.
11. **Pre-release current versions.** From `1.5.0-alpha01` jvmup offers the
    newest pre-release (`1.14.0-alpha02`); versions-maven-plugin and Renovate
    offer the newest stable (`1.13.1`). Showing both may be more useful.
12. **Check that the candidate exists.** Renovate fetches the candidate's
    POM and drops versions that return 404, which guards against stale
    proxy metadata.

**Deliberately out of scope:** rewriting versions, opening pull requests,
transitive dependencies, security advisories.

## Not run here

* Scala Steward and Dependabot need a hosted repository.
* Caupain: its macOS binary could not be started in the environment used
  for this comparison.
* refreshVersions and version-catalog-update-plugin: they need changes to
  the build; their behaviour is taken from their documentation.
* antq, rules_jvm_external, Maveniverse Toolbox: no matching build or not
  run.
