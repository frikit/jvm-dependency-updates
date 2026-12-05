# jvm-dependency-updates design

`jvmup` reports available updates for the dependencies and build plugins of JVM
builds (sbt, Mill, Maven, Gradle; Java, Scala, Kotlin) with **one native Go
binary** and **thin per-tool exporters**.

```
build tool ──(exporter: init script / injected AutoPlugin / mill show / effective-pom)──▶ model JSON
model JSON ──(core: maven-metadata.xml lookups, version policy)──▶ report (text | json | markdown), exit code
```

## Rules

* Exporters only say *what is declared*. They never decide what is an update.
* The core never runs a build tool. It reads `internal/model` and queries
  Maven-layout repositories.
* Lookups go only to the repositories the build declares (exporters add the
  tool's implicit defaults, e.g. Central for sbt/Maven/Mill). Never send
  private coordinates to public repositories the build does not use.
* Exporters write their JSON to a temp file; build logs are never parsed for
  data.
* No permanent change to the user's project. Generated files go to a temp dir.
* Anything that cannot be looked up is reported as **unchecked** with a reason,
  never silently dropped.
* Go standard library only (no third-party modules) unless unavoidable.

## Layout

| Package | Owner | Purpose |
|---|---|---|
| `internal/model` | shared | JSON contract (`schemaVersion` 1) |
| `internal/extract` | shared | `Extractor` interface |
| `internal/version` | core | Maven `ComparableVersion` ordering, pre-release detection, patch/minor/major classification |
| `internal/metadata` | core | concurrent, cached `maven-metadata.xml` fetcher; credentials from `~/.m2/settings.xml` servers, `~/.sbt/.credentials`, env |
| `internal/check` | core | model → results (current / outdated / unchecked) |
| `internal/report` | core | text, JSON, markdown output |
| `internal/extract/{sbt,mill,maven,gradle}` | exporters | one `Extractor` each, adapter assets embedded with `go:embed` |
| `cmd/jvmup` | CLI | `jvmup [check] [dir] [--model f] [--export] [--format] [--fail-on-updates]` |
| `plugins/{sbt,gradle,mill,maven}` | plugins | optional build-tool tasks that run the `jvmup` binary |

## Exit codes

`0` ok · `1` updates found (only with `--fail-on-updates`) · `2` error, or an
incomplete check (an unchecked dependency, a failed repository) with
`--strict`. `2` wins over `1`.

## Version policy

* Ordering follows Maven `ComparableVersion`.
* Compare only versions of the same physical artifact.
* Keep a flavour qualifier stable: `32.0.0-jre` only updates to `*-jre`,
  `-android` to `*-android`.
* A stable current version never updates to a pre-release (alpha, beta, milestone,
  `M1`, RC, `cr`, snapshot, preview, `-dev`, `ea`). A pre-release current
  version may update to a later pre-release or stable.
* `org.scala-lang:scala-library`/`scala-reflect`/`scala-compiler` stay on
  their binary line (2.12 never "updates" to 2.13 or 3.x).
* A version owned by a parent POM, imported BOM, Gradle platform or
  dependency-management plugin (`managedBy`) is "managed": not looked up,
  the owner carries the update.
* Report newest patch, newest minor and newest major separately.
* Dynamic selectors (`[1,2)`, `1.+`, `latest.release`, `LATEST`) are reported as
  unchecked unless the exporter resolved them.
