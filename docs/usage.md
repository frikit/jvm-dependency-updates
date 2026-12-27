# Usage

```
jvmup [check] [flags] [dir]     export the build in dir (default .) and check it
jvmup export [flags] [dir]      print the exported dependency model as JSON
jvmup check --model FILE        check a model written by any adapter (- for stdin)
jvmup version
jvmup help                      print this usage (also -h, --help)
```

Flags may come before or after the directory (`jvmup . --format json`).
A directory that does not exist is an error (`2`), also a mistyped command
(`jvmup update`).
`jvmup export` takes `--tool` (not with `--model`), `--command`, `-v` and
`--model`; it exits 2
on the flags that only change the check or the report (`--format`,
`--include`, `--exclude`, `--fail-on-updates`, `--strict`,
`--show-current`, `--pre-release`, `--concurrency`, `--timeout`,
`--no-color`) rather than ignore them.

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--format text\|json\|markdown` | `text` | output format, see below |
| `--fail-on-updates` | off | exit 1 when anything is outdated |
| `--strict` | off | exit 3 when anything is unchecked or missing, or a repository failed |
| `--pre-release` | off | also offer alpha/beta/RC/milestone/snapshot versions to stable versions |
| `--show-current` | off | also list up-to-date and managed dependencies in text and markdown (JSON always lists them) |
| `--include PATTERN` | all | only check `group:artifact` (or the reported `group:name`) matching the pattern; repeatable or comma-separated |
| `--exclude PATTERN` | none | skip `group:artifact` (or the reported `group:name`) matching the pattern; repeatable or comma-separated |
| `--tool NAME` | detect | skip detection and use this tool: `sbt`, `mill`, `gradle`, `maven`, `bazel`, `pants`, `please`, `buck2`, `amper`, `bleep`, `jeka`, `bld`, `leiningen`, `clojure`, `ant`, `scala-cli` or `scripts` (see [detection](#detection)) |
| `--command PATH` | wrapper, then `PATH` | build tool executable to run, e.g. `./gradlew` or `/opt/sbt/bin/sbt` (sbt, Mill, Maven and Gradle only) |
| `--model FILE` | — | check this model JSON instead of exporting a build; `-` reads stdin; not with a directory or `--tool` |
| `--concurrency N` | `16` | parallel repository requests; `0` or less means the default |
| `--timeout D` | `20s` | timeout per repository request (Go duration with its unit: `5s`, `1m`); `0` or less means the default |
| `-v` | off | stream the build tool's output to stderr, line by line (Gradle's, sbt's and Mill's once the tool exits, when jvmup knows the credentials it resolved), without the userinfo of URLs it quotes and with credential query parameters and the values of password-like `-D` options masked (`Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=***`; a quoted value that goes on across lines holds its lines back until it ends), and every [secret jvmup knows](repositories-and-credentials.md#secrets-jvmup-knows) masked; see [userinfo in repository URLs](repositories-and-credentials.md#userinfo-in-repository-urls) |
| `--no-color` | off | no colours (also off when `NO_COLOR` is set or stdout is not a terminal) |

### Patterns

`--include` and `--exclude` match the whole `group:artifact` with shell-style
globs (`*`, `?`, `[a-z]`), so a pattern without a `:` or a `*` matches nothing.
An `--include` pattern that matches no dependency gives a warning, in the
report and with `--format json` also on stderr; the exit code stays as it is. The artifact is the **physical** name, including any
Scala suffix. The name the report shows matches too (`org.typelevel:cats-core`,
`org.gradle:gradle` for the Gradle wrapper):

```sh
jvmup --include 'org.typelevel:*'            # everything from Typelevel
jvmup --include 'org.typelevel:cats-core*'   # cats-core_2.13, cats-core_3
jvmup --exclude 'com.google.guava:*' --exclude 'org.scala-sbt:sbt'
jvmup --exclude 'org.gradle:gradle'          # skip the Gradle wrapper check
```

## Detection

`jvmup` looks for these files in the directory, in this order, and uses the
first tool that matches. `jvmup --help` prints the same list.

| `--tool` | Detected by |
|---|---|
| `sbt` | `build.sbt` or `project/build.properties` |
| `mill` | `build.mill`, `build.mill.scala` or `build.sc` (Mill 1.0 or later; Mill 1.1 and later read only `build.mill`) |
| `gradle` | `settings.gradle(.kts)` or `build.gradle(.kts)` |
| `maven` | `pom.xml` |
| `bazel` | `MODULE.bazel`, `WORKSPACE` or `WORKSPACE.bazel` |
| `pants` | `pants.toml` |
| `please` | `.plzconfig` |
| `buck2` | `.buckconfig` |
| `amper` | `module.yaml`, or a `project.yaml` that lists `modules` |
| `bleep` | `bleep.yaml` |
| `jeka` | `jeka.properties` or `jeka.project.deps` |
| `bld` | `lib/bld/bld-wrapper.properties`, or a `bld` script with `src/bld/java` |
| `leiningen` | `project.clj` |
| `clojure` | `deps.edn` |
| `ant` | `ivy.xml`, or a `build.xml` that declares dependencies |
| `scala-cli` | `project.scala`, or sources with `//> using` directives |
| `scripts` | JBang `//DEPS`, Kotlin `@file:DependsOn` or Groovy `@Grab` in a script |

Use `--tool` when a directory has more than one (for example a Maven build
with a leftover `build.gradle`). What each tool's reader understands is in
[supported builds](supported-builds.md).

## Output formats

### text

Human-readable, grouped by module, with plugins in their own group. See
[getting started](getting-started.md#3-read-the-report).

Rows that could not be decided are listed per module under **Unchecked**
and **Missing**, with the reason, and the summary line counts each status:
`4 outdated, 12 current, 1 unchecked, 2 missing, 3 managed`.

### Values with control characters

A version, a name or a folder comes from the build or from a repository. In
text, Markdown and messages on stderr, a line end, another control character
or a mark that turns the direction of text shows as `\n`, `\x1b` or `\u202e`,
so that a value cannot end its line, change the terminal or read in another
order. A value at the start of a line that begins with `::`, a command to a
GitHub Actions runner, starts with `\x3a`, and `##vso[` or `##[`, one to an
Azure Pipelines agent, with `\x23`. In Markdown a value is text: a link with
another text, an image, HTML or an `@` mention in it is not one, though GitHub
still links an address written out or `#1`. JSON holds the values
as they are. The output of the build tool that `-v` passes on
is not changed, and the lines of it that an error quotes keep their line ends.

### markdown

The same content as tables, for pull request comments or job summaries.
The Status column shows the status, followed by the reason when there is
one (`unchecked: dynamic version`, `missing: missing from declared
repositories`) and the repositories that failed (`outdated (backup failed)`):

```markdown
## core

| Dependency | Kind | Current | Patch | Minor | Major | Status |
| --- | --- | --- | --- | --- | --- | --- |
| com.google.guava:guava [compile] | library | 32.0.0-jre | 32.0.1-jre | 32.1.3-jre | 33.8.0-jre | outdated |
```

### json

Stable, machine-readable output. It lists every result, whatever its
status, with or without `--show-current`, and the summary counts them:

```json
{
  "schemaVersion": 1,
  "project": { "schemaVersion": 1, "tool": "sbt", "modules": [ ... ], "warnings": [] },
  "results": [
    {
      "module": "app",
      "dependency": { "group": "org.typelevel", "artifact": "cats-core_2.13", "name": "cats-core", "version": "2.9.0", "kind": "library", "scope": "compile" },
      "status": "outdated",
      "minor": "2.13.0",
      "latest": "2.13.0",
      "repositoryId": "central"
    },
    {
      "module": "app",
      "dependency": { "group": "org.hibernate", "artifact": "hibernate-core", "version": "5.6.15.Final", "kind": "library" },
      "status": "outdated",
      "major": "7.4.17.Final",
      "latest": "7.4.17.Final",
      "repositoryId": "central",
      "failedRepositories": [ "backup" ],
      "relocation": { "group": "org.hibernate.orm", "artifact": "hibernate-core", "version": "7.4.17.Final" }
    },
    {
      "module": "app",
      "dependency": { "group": "org.example", "artifact": "internal", "version": "1", "kind": "library" },
      "status": "missing",
      "reason": "missing from declared repositories"
    }
  ],
  "errors": [ "org.hibernate:hibernate-core (backup): metadata request returned HTTP 500 (1 result may be stale)" ],
  "summary": { "outdated": 2, "current": 0, "unchecked": 0, "missing": 1, "managed": 0, "errors": 1 }
}
```

* `schemaVersion`: the version of this report format, `1`. Fields are only
  added within a version; a breaking change increments it (see
  [compatibility](compatibility.md)). `project.schemaVersion` is the
  version of the [model](integration/model.md), which is separate.
* `status`: `outdated`, `current`, `managed`, `missing` or `unchecked`
  (see [version rules](version-rules.md#statuses)).
* `reason`: why a `missing` or `unchecked` row was not decided, e.g.
  `dynamic version`, `repository lookup failed`, `missing from declared
  repositories`, or the exporter's `uncheckedReason`. Omitted for the other
  statuses. The wording may change between releases; match on `status`.
* `patch`, `minor`, `major`: newest eligible version per level; omitted when
  there is none. `latest` is the newest of the three.
* `dependency` is the model entry (see [the model](integration/model.md)),
  with `kind` always set: `library` when the model leaves it out, so
  `select(.dependency.kind == "library")` finds every library.
* `repositoryId`: the repository that answered, named as in error
  messages: its ID, else its host. It is the one that supplied `latest`,
  else the one that lists the current version, else the first that had
  metadata for the dependency. Omitted only when no repository had any:
  `missing` rows, failed lookups, and rows that were not looked up.
* `failedRepositories`: repositories whose lookup failed while others
  answered, named as `repositoryId` is; the status was decided without
  them, so a newer version may be missing. Omitted when every repository
  answered (see
  [failing repositories](repositories-and-credentials.md#failing-repositories)).
  Called `incompleteRepositories` before 0.7.0.
* `scalaVersions`: in a cross-built sbt module, the Scala versions that
  declare this dependency, when not all of them do. Text and Markdown show
  it after the coordinate: `org.scala-lang:scala3-library [compile] (Scala 3.3.1)`.
* `crossArtifacts`: the other physical artifacts (`group:artifact`) the
  module's other Scala versions use for this dependency; updates are only
  offered when published for all of them (see
  [version rules](version-rules.md#cross-built-scala-modules)).
* `requiresMaven`: for a Maven plugin in a Maven build, maps each offered
  version (`patch`, `minor`, `major`) that needs a newer Maven than the
  build's to the Maven version its POM requires, e.g.
  `{ "2.26.0": "3.9.0" }`. Text and Markdown show it after the version:
  `2.26.0 (needs Maven 3.9.0)`. Omitted when there is none (see
  [version rules](version-rules.md#maven-version-of-plugin-updates)).
* `requiresScala`: for a Scala library, maps each offered version that the
  build's Scala cannot use to the distinct Scala versions its POMs were
  built with, e.g. `{ "4.1.6": ["3.9.0"] }`. A cross-built row lists those
  of the artifacts that need a newer Scala; the list does not line up with
  `crossArtifacts`.
  Text and Markdown show it after the version: `4.1.6 (needs Scala 3.9.0)`.
  Omitted when there is none (see
  [version rules](version-rules.md#scala-version-of-library-updates)).
* `summary` counts every row by status: `outdated`, `current`,
  `unchecked`, `missing` and `managed`, and the `errors`. `unchecked` and
  `missing` are counted apart (before 0.7.0 `summary.unchecked` counted
  both); `--strict` treats both as incomplete.

* `errors` and `project.warnings` are always lists of strings, empty when
  there are none.

Example with `jq` — list outdated coordinates and their newest version:

```sh
jvmup --format json | jq -r '.results[] | select(.status=="outdated")
  | "\(.dependency.group):\(.dependency.artifact) \(.dependency.version) -> \(.latest)"'
```

## Exit codes

| Code | When |
|---|---|
| `0` | the check ran (updates may exist) |
| `1` | with `--fail-on-updates`: at least one dependency is outdated |
| `2` | error: bad flags or flag values, the build could not be read or exported, or the report could not be written |
| `3` | with `--strict`: something is unchecked or missing, or a repository failed |

`2` wins over `3`, and `3` over `1`. `--format`, `--include` and `--exclude`
are checked before the build is exported, so a typo fails at once with `2`.

With `--format json`, a check whose build or model cannot be read (no build
found, the build tool fails, an invalid model) still prints a report, from
0.9.0: `project` with the build tool (when known), the root and no modules,
no `results`, and the error in `errors`. It exits `2` as before, so a script
can parse every run the same way and still tell that it failed. Bad flags
and `jvmup export` print nothing on stdout. When Maven cannot build the
model, jvmup reads the POM files itself and reports what they declare,
with Maven's error in `errors`, and still exits `2` (see [supported
builds](supported-builds.md#when-maven-cannot-build-the-model)). `jvmup
export` keeps the error in the model's `errors`, so `jvmup check --model`
on that model reports it and exits `2` too.
Before 0.7.0, an incomplete check with `--strict` exited `2`.

While jvmup exports the build, Ctrl-C, SIGTERM and a hangup (SIGHUP; not
under `nohup`) cancel the export, and jvmup exits `2`. Ctrl-C during the
lookups stops the check: jvmup says so on stderr, prints no report (with
`--format json` one that holds only the error) and exits `2`, whatever the
other flags. At other times, for example while a model is read from stdin,
the signals end jvmup at once.

A cancelled export stops every process that
the sbt, Mill, Maven or Gradle command started, such as the JVM that a
wrapper script starts. On Linux and macOS a Gradle daemon is not stopped,
also when the command itself started it, nor is what the build started in
it: Gradle cancels the build there, the daemon then waits for the next one,
and it ends itself when the build does not stop within about 10 seconds
(seen with Gradle 8.5 and 9.9.4 on macOS).

On Linux and macOS these tools run without the terminal, so a build cannot
ask for something there: git or ssh, which sbt runs for a `ProjectRef` to a
repository, fails at once instead of asking for a password. Give the login
another way (an SSH agent, a credential helper), or load the build once with
the tool itself.

## Exporting and checking models

```sh
jvmup export > model.json          # what jvmup read from the build
jvmup check --model model.json     # check it later or elsewhere
other-tool | jvmup check --model - # check a model from any adapter
```

`export` is useful to see which modules, scopes and repositories `jvmup`
found, and to debug a wrong result. JSON that is not a model (no `modules`, a
`schemaVersion` below 1, a jvmup report) is refused with exit `2`. `jvmup export --model saved.json` prints
a saved model again as this jvmup reads it. A model with the field names of
jvmup 0.6 (`unchecked`, a content rule's `module`) is refused with exit `2`
and a message that names the new field: rename the fields (see
[the model](integration/model.md#compatibility)). The model format is documented in
[the model](integration/model.md).

A partial model, one whose export exited `2` because jvmup could read only
part of the build, carries the error in its `errors` field. `jvmup check
--model` reports it in `errors` and exits `2`, in every format, so a
script that exports in one step and checks in another still sees the
failure.

## Environment variables

| Variable | Used by | Meaning |
|---|---|---|
| `JVMUP_REPO_<ID>_USERNAME`, `JVMUP_REPO_<ID>_PASSWORD` | binary | repository credentials, see [repositories and credentials](repositories-and-credentials.md) |
| `HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY` | binary | the proxy for lookups (for Bazel, read as rules_jvm_external and its resolver read them, `.bazelrc` `--repo_env` included; for Leiningen only `http_proxy`, with `http_no_proxy` or `no_proxy`, read as Leiningen reads them); when unset, the build tool's proxy is used, see [proxies](repositories-and-credentials.md#proxies) |
| `NO_COLOR` | binary | disable colours |
| `JVMUP_BIN` | plugins | path of the `jvmup` binary to run |
| `JVMUP_MILL_BUILD` | binary | set by the Mill plugin and drop-in, see [nested builds](integration/build-tool-plugins.md#nested-builds); do not set it yourself |

## Examples

```sh
jvmup                                         # current directory
jvmup ~/code/my-service                       # another directory
jvmup --command ./gradlew                     # force the wrapper
jvmup --show-current --format markdown > deps.md
jvmup --fail-on-updates --strict              # CI gate
jvmup --include 'org.springframework*:*' --pre-release
jvmup -v                                      # see what the build tool prints
```
