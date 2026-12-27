# AGENTS.md

Instructions for coding agents working in this repository. Humans: see
[CONTRIBUTING.md](CONTRIBUTING.md); the same rules apply.

## What this is

`jvmup` (Go, standard library only) reports dependency and plugin updates
for JVM builds. The sbt, Mill, Maven and Gradle exporters run the build tool
once; the other exporters (Bazel, Pants, Please, Buck2, Amper, Bleep, JeKa,
bld, Leiningen, Clojure CLI, Ant, scala-cli, scripts) read build files and
never run the build tool (the one exception: Leiningen runs gpg to decrypt
`credentials.clj.gpg` when a repository asks for it). All produce a JSON model (`internal/model`); the core looks versions up in
the repositories the build declares and applies the version rules.
Architecture: [docs/architecture.md](docs/architecture.md).

## Commands

```sh
go build -o jvmup ./cmd/jvmup
gofmt -l .                     # must print nothing
go vet ./...
go test -count=1 ./...         # fast, offline
JVMUP_INTEGRATION=1 go test -count=1 ./internal/extract/... ./internal/metadata/... ./cmd/jvmup/...   # needs sbt, mill, mvn, gradle, JDK 21; slow
./jvmup testdata/<fixture>     # manual check; jvmup export shows the model
```

Plugin builds (only when touching `plugins/<tool>/`):
`(cd plugins/sbt && sbt +scripted)`, `gradle --no-daemon -p plugins/gradle build`,
`mvn -f plugins/maven/pom.xml verify`, `(cd plugins/mill && ./test.sh)`.

Run the narrowest test first, then `go test -count=1 ./...` before finishing.

## Invariants (do not break)

* Exporters report what is **declared**; they never resolve dependencies and
  never decide what is an update.
* The core never runs a build tool.
* Look up versions only in repositories the build declares (plus the tool's
  implicit defaults added by the exporter). Never add public repositories.
* Exporters write JSON to a temp file; never parse build logs for data.
  Never leave files in the user's project. The one temporary write inside
  it: sbt 2 on Windows with the project and `%TEMP%` on different drives
  compiles the injected plugin in `project/target/jvmup-meta-*`, removed
  after the run.
* Nothing is silently dropped or shown as current when it could not be
  checked: use `unchecked`/`missing` with a reason.
* Credentials never appear in output: redact URLs, keep repository IDs free
  of userinfo.
* No third-party Go modules.
* The model is a public contract: only add optional fields within
  `schemaVersion` 1.

## Where to change what

| Change | Files | Also update |
|---|---|---|
| version rule | `internal/version/policy.go`, `compare.go`; applied in `internal/check/check.go` | `version_test.go`, `check_test.go`, `docs/version-rules.md` |
| repository behaviour, credentials | `internal/metadata/` | `client_test.go`, `docs/repositories-and-credentials.md` |
| output | `internal/report/report.go` | golden files in `internal/report/testdata/`, `docs/usage.md` |
| CLI flag | `cmd/jvmup/main.go` | `main_test.go`, `docs/usage.md` |
| sbt export | `internal/extract/sbt/` + embedded `assets/` (Scala 2.12 and 3 compatible) | `sbt_test.go`, fixture `testdata/sbt*-basic` |
| Gradle export | `internal/extract/gradle/jvmup.init.gradle` (Groovy, Gradle 8.5+, must not resolve) | `gradle_test.go` |
| Maven / Mill export | `internal/extract/maven/`, `internal/extract/mill/` | their tests and fixtures |
| file-based reader (Bazel, Pants, Please, Buck2, Amper, Bleep, JeKa, bld, Leiningen, Clojure CLI, Ant, scala-cli, scripts) | `internal/extract/<tool>/`; parsers in `internal/edn`, `internal/starlark`, `internal/yamlite` | its tests, `docs/supported-builds.md`, the examples repository |
| new build tool | `extractors` and `buildFiles` in `cmd/jvmup/main.go` | `docs/usage.md#detection`, README |
| plugin | `plugins/<tool>/` (separate build; only runs the binary) | its README, `docs/integration/build-tool-plugins.md` |

## Gotchas

* `--include`/`--exclude` and the cache work on the **physical** artifact
  (`cats-core_2.13`), which the exporter computes; the core never adds
  suffixes.
* sbt: the export runs with `--server -Dsbt.server.autostart=false`;
  `--server` is required for sbt 2.
* Mill: a `showNamed` selector fails entirely if one task is missing, so
  tasks are listed with `resolve __` first.
* Gradle: a daemon started in a sandbox breaks later runs; use
  `--no-daemon` or run `gradle --stop` afterwards.
* Tests must not touch the network except integration tests; use
  `httptest` servers.
* Do not modify `testdata/` builds to make a test pass; copy them to a temp
  dir when a test needs changes.
* Windows is supported: run build tools through `extract.Command`, and
  integration tests run on windows-latest.

## Docs

User docs live in `docs/` (index: [docs/README.md](docs/README.md)). When
behaviour changes, update the matching page in the same change, run
`scripts/gen-llms-full.sh` to regenerate `llms-full.txt`, and run
`scripts/check-doc-links.py` (CI checks both).

## Releases

Releases are cut by pushing a `vX.Y.Z` tag; see "Releasing" in
[CONTRIBUTING.md](CONTRIBUTING.md). Never push tags or create releases
unless asked. `scripts/changelog-section.sh` extracts the release notes and
`scripts/gen-formula.sh` writes the Homebrew formula for
[frikit/homebrew-tap](https://github.com/frikit/homebrew-tap).
