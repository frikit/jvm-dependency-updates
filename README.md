# jvm-dependency-updates

`jvmup`: one native binary that reports available updates for the dependencies and
build plugins of **sbt, Mill, Maven and Gradle** builds — Java, Scala and
Kotlin alike — without installing anything into the build. (Prototype.)

```
$ jvmup
core
  Dependency                         Current     Patch          Minor          Major
  com.google.guava:guava [compile]   32.0.0-jre  -> 32.0.1-jre  -> 32.1.3-jre  -> 33.8.0-jre
  org.typelevel:cats-core [compile]  2.9.0       -              -> 2.13.0      -

project (sbt build)
  Plugins
  Dependency                            Current  Patch     Minor      Major
  org.scala-sbt:sbt                     1.9.9    -         -> 1.13.1  -> 2.1.2
  org.scalameta:sbt-scalafmt [compile]  2.5.0    -> 2.5.6  -> 2.6.2   -

4 outdated, 0 current, 0 unchecked
```

## How it works

```
build ──(thin exporter)──▶ dependency model (JSON) ──(native core)──▶ report + exit code
```

* **Exporters** ask the build tool what is *declared* (not the resolved
  graph): libraries, BOMs/platforms, build plugins, the build tool itself and
  the repositories the build uses. Each one uses the tool's own machinery;
  nothing is added to your sources or build files (the tools still write
  their usual caches, e.g. sbt's `project/target`):

  | Tool | How | Verified with |
  |---|---|---|
  | sbt | a temporary AutoPlugin injected with `--addPluginSbtFile`; a source generator in the same injected file bakes the meta-build's plugins into it, so one sbt run exports both | sbt 1.9.9, 1.11.7, 1.13.0, 2.1.1 |
  | Mill | `mill resolve __`, then `mill showNamed` (JSON on stdout) for the dependency tasks that exist, and `--meta-level 1` for build plugins | Mill 1.4.1 |
  | Maven | one `help:effective-pom` run for the reactor, matched against the raw POMs so only what you declared is reported; properties, imported BOMs, external parents and the Maven wrapper are understood | Maven 3.10.2 |
  | Gradle | one Groovy init script (works for Groovy and Kotlin DSL) that reads declared dependencies, constraints, platforms, buildscript classpath, `plugins {}` requests and repositories; it never resolves anything | Gradle 8.5, 9.8.1, 9.9.3 |

* The **core** (Go, standard library only) fetches `maven-metadata.xml` from
  exactly the repositories the build declares — concurrently, cached,
  with credentials from `~/.m2/settings.xml`, `~/.sbt/.credentials` or
  `JVMUP_REPO_<ID>_USERNAME/_PASSWORD`. Mirrors from `~/.m2/settings.xml`
  apply to every Maven-layout lookup, whichever build tool declared the
  repository. It falls back to directory listings for repositories without
  metadata and supports sbt's Ivy-style plugin repositories. (Credentials
  and mirrors are covered by unit tests only so far.)

## Repository layout

| Path | What |
|---|---|
| `cmd/jvmup`, `internal/` | the Go core: CLI, model, metadata lookups, version policy, reports |
| `internal/extract/{sbt,mill,maven,gradle}` | the built-in exporters (their sbt/Gradle assets are embedded in the binary) |
| `plugins/{sbt,gradle,mill,maven}` | optional build-tool tasks that call the binary |
| `testdata/` | small builds per tool, used by the integration tests |
| `docs/` | development notes |

## Install

From a clone (Go 1.27, see `go.mod`; no third-party modules):

```sh
go build -o jvmup ./cmd/jvmup
```

Tagged releases (`v*`) attach binaries for macOS and Linux (amd64 and arm64)
to the GitHub release. Windows is not supported yet (see Known gaps).
While the repository is private, `go install …@latest` needs
`GOPRIVATE=github.com/frikit/*` and git access to it.

## Use

```sh
jvmup                          # check the build in the current directory
jvmup path/to/build            # ... or elsewhere
jvmup --format markdown        # for a pull request comment; also: json
jvmup --fail-on-updates        # CI: exit 1 when something is outdated
jvmup --strict                 # CI: exit 2 when something could not be checked
jvmup --include 'org.typelevel:*' --exclude 'com.google.guava:*'
jvmup --pre-release            # also offer RCs/milestones for stable versions
jvmup --show-current           # also list up-to-date and BOM-managed dependencies
jvmup export > model.json      # the exported model
jvmup check --model model.json # check a model written by any adapter
jvmup -v                       # show the build tool's output
```

Exit codes: `0` ok · `1` updates found (with `--fail-on-updates`) · `2` error,
or an incomplete check (with `--strict`).

### Version rules

* Maven `ComparableVersion` ordering; newest patch, minor and major are shown
  separately.
* Stable versions are never offered pre-releases (alpha, beta, `M1`, RC,
  snapshots, `-dev`, git-describe builds…) unless you pass `--pre-release`; a
  pre-release is offered later pre-releases and its release.
* Flavours stay put: `32.0.0-jre` only moves to `*-jre`.
* `scala-library` & co. stay on their binary line (2.12 never becomes 2.13).
* Versions owned by a parent POM, an imported BOM, a Gradle platform or a
  dependency-management plugin are reported as **managed**: update the owner.
* Anything that cannot be checked (dynamic versions, unreachable repositories,
  coordinates no declared repository has) is listed as **unchecked** with the
  reason — never silently dropped.

## Build-tool tasks (optional)

Each build tool has a real plugin (build it locally; nothing is published
yet) and a zero-install drop-in. Both call the installed `jvmup` binary from
the build root (`JVMUP_BIN` or a plugin setting overrides `jvmup` on PATH):

| Tool | Plugin | Drop-in | Then run |
|---|---|---|---|
| sbt 1 / 2 | [`sbt-jvmup`](plugins/sbt/) | copy `plugins/sbt/drop-in/JvmupPlugin.scala` to `~/.sbt/1.0/plugins/` (sbt 1), `~/.config/sbt/2/plugins/` (sbt 2) or `project/` | `sbt jvmupUpdates` |
| Gradle 8.5+ | [`io.github.frikit.jvmup`](plugins/gradle/) | copy `plugins/gradle/drop-in/jvmup.gradle` to `~/.gradle/init.d/` | `gradle jvmupUpdates -PjvmupArgs="--fail-on-updates"` |
| Mill 1.x | [`mill-jvmup`](plugins/mill/) | paste `plugins/mill/drop-in/jvmup.mill` into `build.mill` | `./mill io.github.frikit.mill.jvmup.Jvmup/updates` (plugin) or `./mill jvmupUpdates` |
| Maven | [`jvmup-maven-plugin`](plugins/maven/) | exec-maven-plugin recipe in [plugins/maven](plugins/maven/README.md) | `mvn io.github.frikit:jvmup-maven-plugin:0.1.0-SNAPSHOT:updates` |

## Other build tools

The JSON model (`internal/model/model.go`, `schemaVersion` 1) is the plugin
contract. Anything that can write it — a Bazel aspect, a Leiningen task, a
script over your own build — gets the same checks:

```json
{
  "schemaVersion": 1,
  "tool": "mytool",
  "modules": [{
    "name": "app",
    "repositories": [{"id": "central", "url": "https://repo1.maven.org/maven2/"}],
    "dependencies": [
      {"group": "org.typelevel", "artifact": "cats-core_2.13", "name": "cats-core", "version": "2.9.0", "scope": "compile"},
      {"group": "org.scalameta", "artifact": "sbt-scalafmt_2.12_1.0", "version": "2.5.0", "kind": "plugin"}
    ]
  }]
}
```

`artifact` is the physical name in the repository (cross-version suffix
included). `kind` is `library` (default), `plugin`, `bom`, `build` or
`language`; set `managedBy` when a BOM/parent owns the version and `unchecked`
with a reason to skip a lookup.

## Known gaps (prototype)

* Verified on real projects for sbt (1.11, 1.13) and Gradle (9.8); Maven and
  Mill only on the fixtures in `testdata/`. Mill 0.11/0.12 have not been run.
* Credentials, mirrors, Mill root-module tasks and Scala.js/Native naming are
  covered by unit tests only.
* Maven profiles, Gradle included builds and `buildSrc` are not exported.
* A failing repository does not turn a dependency "unchecked" when another
  repository answered; the failure is reported and `--strict` exits 2.
* sbt 2 logs harmless "Cannot cache task" errors under `-v` (the meta-build
  output is redirected to a temp dir).
* No `--apply` (rewriting versions in place) yet.
* Windows: not supported yet. The unit tests fail there: `file:` repository
  URLs (`mavenLocal`) are rejected, tests rely on shell scripts and LF line
  endings, and one Gradle test hangs.

## Development

CI (`.github/workflows/ci.yml`) runs vet and unit tests on Linux and macOS, and the integration tests with real sbt, Mill, Maven and Gradle on
Linux.

```sh
go test ./...                                   # unit tests, no network
JVMUP_INTEGRATION=1 go test ./internal/extract/... # runs sbt, Mill, Maven and Gradle on testdata/
```

See [DESIGN.md](DESIGN.md) for the architecture and rules.

## License

Apache License 2.0, see [LICENSE](LICENSE).
