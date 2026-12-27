# Contributing

Thanks for helping. This guide covers the setup, the layout, how to test,
and the conventions a change needs to follow. Read
[docs/architecture.md](docs/architecture.md) first: its **Rules** section
lists the invariants every change must keep.

## Setup

| Tool | Needed for |
|---|---|
| Go 1.27 (see `go.mod`) | everything |
| JDK 21 | integration tests, plugins |
| sbt launcher, Mill 1.4.2, Maven and Gradle (the [README](README.md) lists the versions CI tests) | integration tests and plugin builds of that tool |

```sh
git clone https://github.com/frikit/jvm-dependency-updates.git
cd jvm-dependency-updates
go build -o jvmup ./cmd/jvmup
./jvmup testdata/maven-multi
```

macOS, Linux and Windows are supported.

## Layout

```
cmd/jvmup/                 CLI entry point and end-to-end tests
internal/model/            the JSON model (adapter contract)
internal/extract/          Extractor interface
internal/extract/<tool>/   one exporter per build tool, with embedded assets
internal/metadata/         repository client (metadata, listings, credentials, mirrors)
internal/version/          version ordering and classification
internal/check/            model -> results
internal/report/           text, JSON, Markdown output (golden files in testdata/)
internal/redact/           removes credentials from URLs and text
internal/edn/, internal/starlark/, internal/yamlite/   parsers for the file-based exporters
internal/javaprops/, internal/netrc/                   readers of .properties and .netrc files
internal/testcache/        test support: caches, daemons and cleanup of the integration tests
scripts/                   helpers for CI, docs and releases
plugins/<tool>/            build-tool plugins (separate builds) and drop-ins
testdata/<tool>-<case>/    small real builds used by integration tests
docs/                      user and design documentation
.github/workflows/         CI and release
```

## Tests

```sh
gofmt -l .                     # must print nothing
go vet ./...
go test -count=1 ./...         # unit tests: no network, no build tools
JVMUP_INTEGRATION=1 go test -count=1 ./internal/extract/... ./internal/metadata/... ./cmd/jvmup/...   # starts real sbt, Mill, Maven and Gradle on testdata/
```

* Unit tests use local `httptest` servers for repositories; never call the
  real internet from a unit test.
* Your own Bazel and Bazelisk settings stay out of the Bazel tests: the
  `TestMain` of `internal/metadata` and `internal/extract/bazel` clears
  `USE_BAZEL_VERSION`, `USE_BAZEL_FALLBACK_VERSION`, `BAZELRC` and
  `NETRC` and gives the tests an empty home folder, and
  `testcache.TempRoot` moves the temp folder (also `GOTMPDIR`) into a new
  one holding an empty `.bazelversion` and `.bazeliskrc`, so a test
  workspace in `t.TempDir()` never finds one of yours in a folder above it.
* Integration tests are skipped unless `JVMUP_INTEGRATION=1`. They need the
  build tools on `PATH` and download dependencies on first run. The variable
  is for this repository's tests only; the binary does not read it.
* Integration tests never write to your dependency caches. sbt, Mill and
  scala-cli would cache the local test servers' responses in coursier's
  cache (the JVM takes `user.home` from the system user, not `$HOME`), so
  the packages that run them call `testcache.Run` in their `TestMain`. It
  sets `COURSIER_CACHE` and `COURSIER_ARCHIVE_CACHE`, and
  `-Dsbt.coursier.home`, `-Dcoursier.cache`, sbt's Maven local repository
  (`-Dmaven.repo.local`) and its boot, Ivy and global folders
  (`-Dsbt.boot.directory`, `-Dsbt.ivy.home`, `-Dsbt.global.base`, so that
  sbt takes no lock in `~/.sbt` or `~/.ivy2`) last in `SBT_OPTS` (which win
  over an sbtopts file), to `jvmup-integration-tests/coursier` in your user
  cache folder (`~/Library/Caches` on macOS, `~/.cache` on Linux), and
  leaves those properties out of your `JAVA_TOOL_OPTIONS`,
  `JDK_JAVA_OPTIONS`, `_JAVA_OPTIONS` and `JAVA_OPTS` for the run; an
  argument file (`@file`) in `JDK_JAVA_OPTIONS` stops the tests. Public
  dependencies are downloaded into that folder once, so the first run is
  slow (give `go test` a `-timeout` of 60m); delete the folder to reclaim
  the space. The test servers' entries there are pruned when no other test
  process is using the folder (a file lock; not on Windows). If the folder
  is reached through a link or junction, is not a folder, has a space in
  its path or cannot be locked, each test process uses a private cache in
  the temp folder instead, removed at the end; if that cannot be made
  either (a temp folder with a space: set `TMPDIR`), the integration tests
  stop rather than use your cache. A `COURSIER_CACHE` you set is replaced
  for the run.

  Maven gets a user home of each test process's own in the temp folder,
  removed at the end: `-Duser.home` and `-Dmaven.repo.local` last in
  `MAVEN_OPTS` (yours are left out) and `MAVEN_USER_HOME` for `./mvnw`, so
  Maven reads no `~/.m2/settings.xml` of yours and downloads its plugins
  afresh each run, as on CI, without touching `~/.m2`. Tests that run Maven
  against a test repository give it a local repository of their own (a
  `mvnw` in the build passes it to your Maven on its command line).

* The tests that run Mill (jvmup itself starts no Mill daemon; tests that
  run Mill directly, as a user does, do) keep its daemon in the build's own
  `out` folder and stop it when they end, if one was started there.
  A daemon left some other way stops itself after a minute without a client
  (`MILL_SERVER_TIMEOUT_MILLIS=60000`).

  Gradle runs without a daemon (`-Dorg.gradle.daemon=false` in
  `GRADLE_OPTS`; the Gradle exporter's tests also pass `--no-daemon`, since
  a Gradle wrapper takes `systemProp.org.gradle.daemon=true` from your
  `gradle.properties` over `GRADLE_OPTS`; one test checks this with the
  real wrapper and a temporary Gradle user home, into which it copies a
  Gradle distribution already on your machine, and is skipped when there is
  none). CI runs the same way. Even so Gradle may run the build in a daemon
  that ends with it, a moment after the `gradle` command: give a test that
  needs a Gradle user home of its own `extracttest.GradleHome`, not
  `t.TempDir`, whose cleanup fails the test while that daemon still writes
  there.

* A `go test -timeout` panic or a signal skips the tests' cleanups, so a
  child process of each test process waits for it to end and then stops
  those Mill daemons and removes the private cache and the tests' copies of
  the fixtures (`testcache.RemoveAtExit`). On Windows that child runs from
  a copy of the test binary, so `go test` can still remove its work folder.

  Three terms are used below. The *record* of a test process is the list of
  paths it registered. A process *claims* a record by holding it, and a
  record that no process holds is *unheld*. To *hand a record over* is to
  give up the claim and leave the record, listing only what was kept, to a
  later cleanup.

  Each test process also lists what it registered in a record folder under
  `jvmup-at-exit-<uid>` (`jvmup-at-exit` on Windows) in your user cache
  folder (`~/Library/Caches` on macOS, `~/.cache` on Linux,
  `%LocalAppData%` on Windows; the temp folder without one), the same for
  every test process whatever its temp folder, which it and its child hold
  while they run; when both are killed (say `kill -9` on the process
  group), the child of a later test process removes what the unheld records
  list.

  Neither that removal nor the child's own at the end removes a path that a
  running test process's record also lists (a fixed path two test processes
  use: register one before using it). The child that keeps such a path
  checks it again for two seconds (when the other test process ends
  meanwhile, its child removes the path, and the first child its record),
  then hands its record over, listing only what it kept: the next child to
  end that finds no running test process listing the path any more removes
  it and that record. The later removal of a killed test process's paths
  hands its record over the same way when it keeps some of them. A path
  whose removal fails (on Windows, a file another process still holds open)
  is kept the same way, so a later cleanup tries it again.

  This has two costs. When a removal fails after the tests have run, the
  child tries it again for those two seconds, and the test process waits
  for its child before it exits. A path that can never be removed (say a
  folder made read-only) leaves one handed-over record for each test
  process that registered it, with no age limit, and every cleanup that
  ends claims each of them and tries the path again: delete such a path by
  hand, and the next cleanup removes the records.

  A registration waits for a removal of a path it may overlap that is under
  way (up to two minutes, once each: a suspended run's removal is then
  reported as an error), and for no other. In one folder, two patterns
  overlap unless they cannot match the same name: `a` and `b` do not, but
  any two parts with wildcards count as overlapping (`*.jar` and `*.pom`
  do). That folder must be the user's own (on Windows: inside the user
  profile, where `%LocalAppData%` is by default); else no record is kept,
  and only that later removal is lost.

  Records that older versions of these tests kept in `jvmup-at-exit-<uid>`
  in the temp folder are moved into the user cache folder's, once their
  test processes have ended, and removed the same way; that folder itself
  stays, and is made (empty) when it is not there. Every removal also takes
  the lock file (`.lock`) of that old folder, which those older test
  processes take while they register a path, so one registering a path
  being removed waits for it; the very first versions take no lock and are
  not protected, nor are older ones started with another temp folder.
* Report output is compared with `internal/report/testdata/*.golden`. When
  you change the output on purpose, update the golden files in the same
  change and check the diff by eye.

Plugin builds have their own tests:

```sh
(cd plugins/sbt && sbt +scripted)
gradle --no-daemon -p plugins/gradle build
mvn -f plugins/maven/pom.xml verify
(cd plugins/mill && ./test.sh)
plugins/run-jvmup.sh sbt          # jvmup itself, run by sbt; also gradle, maven, mill
```

CI runs all of the above on pushes to `main` and on pull requests. On Linux
it runs the unit tests through `scripts/coverage.sh`, which fails when a
package's statement coverage drops below its floor, and for the Mill plugin
`scripts/build-mill-plugin.sh --check`, which fails when the embedded
plugin jar does not match its source.

## Making a change

* **Bug fixes**: add a failing test first (a unit test, or a fixture under
  `testdata/` when the bug needs a real build), then fix it.
* **Version rules**: add cases to `internal/version/version_test.go` and,
  if the rule is applied per dependency, to `internal/check/check_test.go`.
  Update [docs/version-rules.md](docs/version-rules.md).
* **New flags or output**: update `cmd/jvmup/main.go` usage text,
  [docs/usage.md](docs/usage.md) and the golden files.
* **Model changes**: only add optional fields within `schemaVersion` 1.
  Update `internal/model/model.go` comments and
  [docs/integration/model.md](docs/integration/model.md).
* Keep the core free of build-tool knowledge and the exporters free of
  update decisions.
* No third-party Go modules unless there is no reasonable alternative;
  discuss first in an issue.

### Adding a build tool

1. Create `internal/extract/<tool>/` implementing `extract.Extractor`:
   `Name()`, `Detect(dir)`, `Extract(ctx, dir, opts)`.
2. Prefer reading the build files when dependencies are declared there as
   literal Maven coordinates (the Bazel, Clojure, Ant, scala-cli and script
   readers do this, with the shared parsers in `internal/edn`,
   `internal/starlark` and `internal/yamlite`). Otherwise run the tool once
   and have it write JSON to a temp file (never parse logs); put any script
   or plugin source the tool needs under the package and embed it with
   `go:embed`.
3. Produce declared dependencies with physical artifact names, the tool's
   implicit repositories, `kind` for plugins/BOMs/build dependencies,
   `managedBy` and `uncheckedReason` where needed (see
   [the model](docs/integration/model.md)).
4. Register it in `extractors` and `buildFiles` in `cmd/jvmup/main.go`
   (order matters for detection; a test keeps the two lists in step).
5. Add unit tests for the conversion. A tool that runs a build also needs a
   fixture in `testdata/<tool>-basic/` and an integration test gated by
   `JVMUP_INTEGRATION`, with `testcache` in the package's `TestMain`.
6. Add an example to
   [jvm-dependency-updates-examples](https://github.com/frikit/jvm-dependency-updates-examples),
   and the tool to the README, `docs/usage.md#detection` and
   `docs/supported-builds.md`.

### Adding or changing a plugin

Plugins only run the binary and map its exit code; keep checking logic out
of them. The sbt, Gradle and Mill plugins keep a drop-in variant in
`plugins/<tool>/drop-in/`; Maven has an exec-maven-plugin recipe in its
README instead. Each plugin has a test that uses a stub binary to cover
exit codes 0, 1, 2 and 3, the arguments and the working directory.

## Style

* Go: `gofmt`, `go vet`, standard library, small packages, errors wrapped
  with context, no panics on user input.
* Errors and reports never contain credentials: redact URLs and use
  credential-free repository IDs.
* Docs: short sentences, the same term for the same thing, examples that
  were actually run. After editing docs run `scripts/gen-llms-full.sh` and
  `python3 scripts/check-doc-links.py`; CI checks both.

## Commits and pull requests

* One logical change per pull request; the description says what changed
  and how it was verified (commands and their result).
* Commit messages: imperative summary line, e.g. "Mill: read platformSuffix
  for Scala.js modules".
* CI must be green before merge.

## Releasing

1. Rename the `## Unreleased` section of [CHANGELOG.md](CHANGELOG.md) to
   `## X.Y.Z — YYYY-MM-DD` and start a new empty `## Unreleased`. Update the
   version in the install examples (`getting-started.md`, `integration/ci.md`)
   and regenerate `llms-full.txt`.
2. Push to `main` and wait for CI to be green.
3. Tag and push: `git tag -a vX.Y.Z -m vX.Y.Z && git push origin vX.Y.Z`.
4. The [release workflow](.github/workflows/release.yml) then runs six
   jobs:
   * **build**: takes the release notes from the CHANGELOG section with
     `scripts/changelog-section.sh` (it fails if there is none), runs the
     tests, builds binaries for macOS,
     Linux and Windows (amd64, arm64) with the version from the tag, checks
     one of them, and publishes the GitHub release with the archives and
     `checksums.txt`;
   * **windows**: unpacks the windows/amd64 archive on Windows and checks
     that `jvmup.exe version` prints the version;
   * **homebrew**: regenerates `Formula/jvmup.rb` and the Scoop manifest
     `bucket/jvmup.json` in
     [frikit/homebrew-tap](https://github.com/frikit/homebrew-tap) with
     `scripts/gen-formula.sh` and `scripts/gen-scoop.sh` and pushes them,
     using the `TAP_DEPLOY_KEY` secret (a deploy key with write access to
     the tap);
   * **verify**: runs `brew install frikit/tap/jvmup` on macOS and Linux and
     checks that `jvmup version` prints the tagged version, or a later one
     when the next release was out before the job got a runner;
   * **verify-scoop**: runs `scoop install frikit/jvmup` on Windows and
     checks the version the same way;
   * **verify-attestation**: checks the build attestation of every archive
     with `gh attestation verify`.
5. If a job fails, fix the cause and re-run that job from the Actions page;
   each job is safe to re-run. Do not move a published tag.

A tag with a hyphen (`v0.3.0-rc.1`) is published as a GitHub pre-release
and does not touch the Homebrew formula.

Plugins are not published to Maven Central or the Gradle Plugin Portal yet.

## License

By contributing you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE).
