# The dependency model (adapter contract)

Every exporter turns a build into one JSON document, the **model**. The core
only ever sees the model. It is also the public contract for other tools:
anything that writes it — a Bazel aspect, a Leiningen task, a script over
your own build — gets the same lookups, rules and reports:

```sh
my-exporter > model.json && jvmup check --model model.json
my-exporter | jvmup check --model - --format json
```

The Go definition is [`internal/model/model.go`](../../internal/model/model.go).
`jvmup export` prints the model for any supported build, which is the
easiest way to see real examples.

## Example

```json
{
  "schemaVersion": 1,
  "tool": "mytool",
  "toolVersion": "2.3.0",
  "root": "/home/me/code/app",
  "modules": [
    {
      "name": "app",
      "scalaVersion": "2.13.12",
      "scalaBinaryVersion": "2.13",
      "repositories": [
        { "id": "central", "url": "https://repo1.maven.org/maven2/" },
        { "id": "company", "url": "https://repo.example.com/maven/" }
      ],
      "pluginRepositories": [
        { "id": "plugins", "url": "https://repo.example.com/plugins/", "layout": "ivy" }
      ],
      "dependencies": [
        { "group": "org.typelevel", "artifact": "cats-core_2.13", "name": "cats-core",
          "version": "2.9.0", "scope": "compile", "crossVersion": "binary",
          "source": { "file": "/home/me/code/app/build.sbt", "line": 12 } },
        { "group": "com.fasterxml.jackson", "artifact": "jackson-bom", "version": "2.15.0", "kind": "bom" },
        { "group": "com.fasterxml.jackson.core", "artifact": "jackson-databind",
          "version": "2.15.0", "managedBy": "bom com.fasterxml.jackson:jackson-bom" },
        { "group": "org.scalameta", "artifact": "sbt-scalafmt_2.12_1.0", "version": "2.5.0",
          "kind": "plugin", "ivyModule": "sbt-scalafmt/scala_2.12/sbt_1.0" },
        { "group": "com.example", "artifact": "local-lib", "version": "1.0",
          "uncheckedReason": "project dependency" }
      ]
    }
  ],
  "warnings": ["optional text shown to the user"]
}
```

## Project

| Field | Required | Meaning |
|---|---|---|
| `schemaVersion` | yes | `1`. A newer version than the binary supports is rejected, and so is a file without one. |
| `tool` | yes | your adapter's name, or one of the names [`--tool`](../usage.md#flags) takes. Each of those selects that build tool's rules for credentials, mirrors, proxies and retries, so an adapter for another tool must not use one |
| `toolVersion` | no | the build tool's version. With `"tool": "maven"` it is the Maven version the build runs, and Maven plugin updates that need a newer one are labelled ([version rules](../version-rules.md#maven-version-of-plugin-updates)); the Maven exporter sets it since 0.6.0. With `--command` it is the version of that Maven, never the wrapper's. When Maven cannot start, it is the wrapper's version, or absent when no wrapper runs the build. With `"tool": "mill"` it is the version of the Mill that runs: with the project's `./mill` or `mill.bat`, `MILL_VERSION`, else the version the build pins, else the one `./mill --version` reports; with a `mill` on `PATH` or `--command`, the one its `--version` reports, else the pin. It decides how held-back Mill credentials are sent ([Mill](../repositories-and-credentials.md#credentials-mill-resolves)). With `"tool": "sbt"` it decides which Scala library updates are labelled with the Scala version they need ([version rules](../version-rules.md#scala-version-of-library-updates)). With `"tool": "jeka"` it is the build's `jeka.version`, as the `jeka` launcher reads it; it decides how the lookups retry ([JeKa](../repositories-and-credentials.md#jeka)). For sbt it also decides whether `settings.xml` mirrors apply, for scala-cli how coursier's credentials are sent, and for Gradle how the lookups retry ([repositories and credentials](../repositories-and-credentials.md)). |
| `bazelResolver` | no | with `"tool": "bazel"`, the resolver of the build's `maven.install` tags: `coursier`, `maven` or `gradle`. It decides whether coursier's credentials are used: with `coursier` they are held back until a 401 and may go over HTTP; with `maven` and `gradle` none of them is sent. It also decides which proxies and mirrors apply. A model without it is read as coursier's, but keeps coursier's credentials HTTPS-only. Not a secret; `jvmup export` writes it. |
| `rulesJvmExternal` | no | with `"tool": "bazel"`, the rules_jvm_external version the build names (`bazel_dep`, an override, the lock file, or `WORKSPACE`). It decides which proxies, mirrors and retries the lookups follow, as for `jvmup check`: before 6.8 coursier runs in `JAVA_HOME`'s JDK (or the `java` on `PATH`), whose `net.properties` may name a proxy. A model without it takes the latest version. Not a secret; `jvmup export` writes it. |
| `stop` | no | why the build tool stops before it resolves anything, for a reason the exporter found in the build's files: with `"tool": "bazel"`, a `MODULE.bazel.lock` that Bazel refuses with `--lockfile_mode=error`, or one of its own schema that it cannot parse or crashes at, or Bzlmod and WORKSPACE both turned off in the `.bazelrc` files, or an option in them that the Bazel version does not know, in Bazel's words. Bazelisk's own stop is not recorded here: `check --model` reads it again, and it comes before this one (a lock-file reason may quote it, when the Bazel version was not known at export). `jvmup check --model` reports a stop once in the report's `errors` and leaves every dependency unchecked with it, BOM-managed ones too, without looking anything up, as the check that exported it did. Not a secret; `jvmup export` writes it; a model from an older jvmup has none. |
| `coursierVersion` | no | with `"tool": "pants"`, the coursier the build runs: `[coursier].version` without its `v`, else the default of its Pants version (2.0.13 from Pants 2.6, 2.0.16-169-g194ebc55c from 2.9, 2.1.0-M5-18-gfebf9838c from 2.12, 2.1.6 from 2.18, 2.1.24 from 2.31; checked up to 2.34). It decides how the lookups retry and whether coursier's credentials may go over HTTP (before 2.1.27). A model without it takes the default coursier of its Pants version, and so may send them over HTTP. Not a secret; `jvmup export` writes it. |
| `jekaEngine` | no | with `"tool": "jeka"`, the dependency engine the build resolves with: `ivy` (the default of JeKa 0.11.73 and 0.11.74, which asks each file once) or `native` (the default from 0.11.75, the only one from 0.11.78), as `jeka.dep.engine` and the JeKa version choose it. It decides how the lookups retry ([JeKa](../repositories-and-credentials.md#jeka)). A model without it takes the native engine. Not a secret; `jvmup export` writes it. |
| `root` | no | absolute build directory; with `"tool": "gradle"`, its `gradle.properties` is a [credentials source](../repositories-and-credentials.md#5-gradle-properties) |
| `modules` | yes | list of modules (sub-projects); may be empty (`[]`), but a file without it, or with `null`, is rejected |
| `warnings` | no | shown to the user: in the text and Markdown report as `Warning: …` lines, and on stderr (`jvmup: warning: …`) with `--format json` and `jvmup export` |
| `errors` | no | says the model is **partial**: the exporter could not read the whole build. `jvmup check --model` puts each in the report's `errors` and exits `2`, as the check that exported it did. `jvmup export` writes it when Maven fails and jvmup reads the POM files instead (from 0.10.2). |

## Module

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | module name shown in the report |
| `build` | no | the nested build the module belongs to, such as a Gradle included build (`:build-logic`) or `:buildSrc`; absent for the main build |
| `scalaVersion`, `scalaBinaryVersion` | no | `scalaVersion` is the Scala version the module builds with: library updates built with a newer Scala than it can use are labelled ([version rules](../version-rules.md#scala-version-of-library-updates)); `scalaBinaryVersion` is informational |
| `crossBuilds` | no | the module evaluated at its other Scala versions (sbt `crossScalaVersions`); see [cross builds](#cross-builds) |
| `dependencies` | yes | declared dependencies, in declaration order |
| `repositories` | no | repositories for library lookups. **Add the build tool's implicit defaults yourself** (e.g. Central). Empty means none: every dependency becomes unchecked. |
| `pluginRepositories` | no | repositories for `plugin` and `build` dependencies; empty means "use `repositories`" |
| `repositoriesIncomplete` | no | says why the module may also resolve from repositories that `repositories` leaves out, such as a Mill `repositoriesTask` jvmup could not read, a Gradle Ivy repository or an sbt resolver with patterns of its own. A dependency that none of the listed repositories has is then **unchecked** with the reason `missing from declared repositories; <this text>`, not missing. It covers `plugin` and `build` dependencies too when the module has no `pluginRepositories` and no `pluginRepositoriesIncomplete`, as they are then looked up in `repositories`; otherwise those have `pluginRepositoriesIncomplete` alone when `repositoriesIncompleteLibrariesOnly` is `true` (changed in 0.13.0, see below). From 0.10.3. |
| `repositoriesIncompleteLibrariesOnly` | no | `true` says that `repositoriesIncomplete` is about the library repositories alone, and `pluginRepositoriesIncomplete` speaks for the plugin repositories. jvmup sets it when it leaves out a library repository of a model or a Gradle Ivy repository, or searches one without the credentials of its URL. Without it, a reason covers the plugins looked up in `pluginRepositories` too. Added in 0.13.0. |
| `pluginRepositoriesIncomplete` | no | says why `plugin` and `build` dependencies may also resolve from plugin repositories that `pluginRepositories` leaves out: the build declared them, but jvmup does not search them, such as a Gradle Ivy repository or a URL whose host a password may have given ([userinfo](../repositories-and-credentials.md#userinfo-in-repository-urls)). One that none of the listed plugin repositories has is then **unchecked** with the reason `missing from declared repositories; <this text>`. With `pluginRepositories` empty, they are all **unchecked** with this text and are not looked up in `repositories`. jvmup sets it when it leaves out a plugin repository of a model. Added in 0.13.0. |

## Dependency

| Field | Required | Meaning |
|---|---|---|
| `group` | yes | group / organisation |
| `artifact` | yes | **physical** artifact name in the repository, with any cross-version suffix (`cats-core_2.13`, `sbt-scalafmt_2.12_1.0`, `mill-scalafix_mill1_3`) |
| `name` | no | declared name before cross-versioning, used in reports |
| `version` | yes | declared version or selector |
| `kind` | no | `library` (default), `plugin`, `bom`, `build` (meta-build or buildscript dependency, or the build tool itself), `language` (scala-library, kotlin-stdlib). Exporters may leave it out for libraries; the JSON report always fills it in. |
| `scope` | no | as the build calls it: `compile`, `test`, `implementation`, … |
| `crossVersion` | no | informational: `none`, `binary`, `full`, `platform`, … |
| `managedBy` | no | who owns the version. The words `parent`, `dependencyManagement`, `pluginManagement`, `bom`, `platform` and `plugin`, alone or followed by a space or another separator (`bom com.example:bom`, `platform(project(:versions))`, `plugin org.playframework:sbt-plugin`), make the dependency **managed** (not looked up). Other values (e.g. `property x`, `bombastic`) are informational. |
| `source` | no | `{ "file": "...", "line": 12 }` of the declaration |
| `ivyModule` | no | path below the organisation in an Ivy-layout repository (`sbt-scalafmt/scala_2.12/sbt_1.0`); defaults to `artifact` |
| `uncheckedReason` | no | if set, the dependency is not looked up and is reported as unchecked with this reason. Called `unchecked` before 0.7.0; from 0.8.0 that name is refused. |

## Cross builds

A module built for more than one Scala version lists the others in
`crossBuilds`, one entry per Scala version other than the module's own
`scalaVersion`:

```json
"crossBuilds": [
  { "scalaVersion": "3.3.1", "scalaBinaryVersion": "3",
    "dependencies": [
      { "group": "org.scala-lang", "artifact": "scala3-library_3", "name": "scala3-library", "version": "3.3.1", "kind": "language" },
      { "group": "org.typelevel", "artifact": "cats-core_3", "name": "cats-core", "version": "2.9.0" },
      { "group": "com.google.guava", "artifact": "guava", "version": "32.0.0-jre" }
    ] }
]
```

| Field | Required | Meaning |
|---|---|---|
| `scalaVersion` | yes | the Scala version this entry was evaluated at |
| `scalaBinaryVersion` | no | informational |
| `dependencies` | yes | **every** dependency declared for that Scala version, as in the module's own list |

`dependencies` is the full list, including dependencies identical to the
module's own (`guava` above). The check needs that to tell "declared for this
Scala version too" from "not declared for it". Repositories are the
module's. The check matches dependencies across Scala versions by `group`,
`name` (else `artifact`) and `version`:

* declared for the module's own Scala version: one result, whose updates
  are only those published for every physical artifact the Scala versions
  use (`cats-core_2.13` and `cats-core_3`);
* declared only in cross builds, or with another version there
  (`scala3-library_3`, `scala-library` 2.12.18, a compiler plugin for
  Scala 2 only): its own result.

See [version rules](../version-rules.md#cross-built-scala-modules).

## Repository

| Field | Required | Meaning |
|---|---|---|
| `id` | no | the build's name for it; used for credentials and mirrors. Must not contain credentials. |
| `url` | yes | base URL (`https://`, `http://` or `file:`). Userinfo (`https://user:password@host/m2`) is accepted but never kept: jvmup takes it out of every URL of a model it exports or reads, so `jvmup export` and reports never show it, and sends it to this repository as the `tool` sends it ([userinfo](../repositories-and-credentials.md#userinfo-in-repository-urls)). Credential parameters of the query (`?access_token=…`) are taken out the same way, and other parameters stay; from 0.13.0. A query is sent where the `tool` puts it. A URL whose host a password may have given is left out with a warning. |
| `queryCredentials` | no | the names, comma-separated, of the credential parameters jvmup took out of the query of `url` (never their values). A model read back without them asks the repository without them, and a dependency that only this repository could have is **unchecked**, not missing. Added in 0.13.0. |
| `layout` | no | `maven` (default), `ivy` (sbt's Ivy-style patterns) or `ivy-orgpath` (an Ivy repository whose revisions are `org/path/module/<version>/` folders, as a Mill Ivy repository with `[orgPath]`; listed without reading `maven-metadata.xml` or POMs) |
| `content` | no | which modules the build looks up here (Gradle content filters); absent means all. See below. |
| `client` | no | how the build tool reads this repository, when it is not the `tool`'s usual way: `ivy` (Apache Ivy through the JDK: credentials go as ISO-8859-1, or UTF-8 when the challenge asks for it, and Ivy's own `<credentials>` only after a 401 for their realm) `ivy-httpclient` (Ivy with Apache HttpClient: US-ASCII), `scalafmt-dynamic` (the coursier with which sbt-scalafmt before 2.6 downloads scalafmt: only coursier's credentials and those jvmup's sbt export keys to the repository for it, none of the build's others), or, in a `scripts` build, `jbang` or `kotlin-script` (read by JBang or by Kotlin's script runner as usual, in a JVM that takes the SOCKS proxy of `JBANG_JAVA_OPTIONS` or `JAVA_OPTS`; JBang does not follow a redirect from `https` to `http`, a Kotlin script does, and they differ in what [answers a 401 after a redirect](../repositories-and-credentials.md#redirects); these two values added in 0.56.0). jvmup's exporters set it for sbt projects that resolve with Ivy, sbt-scalafmt's scalafmt lookups, Groovy Grape, Ant's Ivy, JBang and Kotlin scripts; absent means the tool's usual client. Other values, `scalafmt-dynamic` for a `tool` other than `sbt`, and `jbang` and `kotlin-script` for one other than `scripts`, are read as the tool's usual client, for every request, redirect and credential of the lookup. See [non-ASCII characters on the wire](../repositories-and-credentials.md#non-ascii-characters-on-the-wire). The field and its first values added in 0.14.0. |

`content` has `include` and `exclude` lists of rules and two flags. A
dependency is looked up in the repository only when its `group` and
`artifact` match at least one `include` rule (or there are none) and no
`exclude` rule. `releasesOnly` takes only versions not ending in `-SNAPSHOT`
from the repository, `snapshotsOnly` only versions ending in `-SNAPSHOT`; a
snapshots-only repository is asked only for a `-SNAPSHOT` declaration or with
`--pre-release`.
`versioned` lists, as rules, the modules for which a rule of the build also
names a version (Gradle's `includeVersion`, `excludeVersion` and their like),
and `limits` names what else the filter depends on (`configurations`,
`attributes`); the model does not express either, so no parent POM is asked
for there where they apply (for `limits`, everywhere).
A dependency that no repository admits is reported as unchecked.

| Rule field | Required | Meaning |
|---|---|---|
| `group` | yes | the group, or a regular expression with `match: regex` |
| `artifact` | no | the artifact (Gradle's module name), or a regular expression with `match: regex`; absent matches all. Called `module` before 0.7.0; from 0.8.0 that name is refused. |
| `match` | no | absent: equal; `subgroups`: the group or one below it (`com.android` matches `com.android.tools`); `regex`: Java-style regular expressions that must match the whole value |

```json
"repositories": [
  {"id": "Google", "url": "https://dl.google.com/dl/android/maven2/",
   "content": {"include": [{"group": "com.android", "match": "subgroups"}]}},
  {"id": "MavenRepo", "url": "https://repo.maven.apache.org/maven2/",
   "content": {"exclude": [{"group": "com.android", "match": "subgroups"}]}}
]
```

## Writing an adapter

1. Read **declared** dependencies, not the resolved graph.
2. Compute the physical artifact name; the core never adds suffixes.
3. Add the tool's implicit repositories; list them in the order the tool
   uses them.
4. Mark what you cannot express with an `uncheckedReason`, rather than
   omitting it.
5. Set `managedBy` for versions that come from a BOM, parent or platform.
6. Check the result with `jvmup check --model your.json --show-current`.

To add a **built-in** exporter instead, see
[CONTRIBUTING.md](../../CONTRIBUTING.md#adding-a-build-tool).

## Check results

The model is what adapters write. What `jvmup check --format json` prints
about it (status, update levels, `repositoryId`, `relocation`,
`failedRepositories`, `scalaVersions`, `crossArtifacts`, `requiresMaven`,
`requiresScala`) is described in
[usage](../usage.md#json); new result fields are added the same way, as
optional fields.

## Compatibility

Fields are only added within `schemaVersion` 1; unknown fields are ignored.
A breaking change increments `schemaVersion`.

`errors` was added in 0.10.2 as an optional field, so `schemaVersion` stays
`1`. jvmup 0.10.1 and earlier ignore it: they check a partial model and exit
`0`, with only the project warning to say it is partial. Check a saved
model with the jvmup that exported it, or a later one.

`repositoriesIncomplete` was added in 0.10.3 the same way. jvmup 0.10.2 and
earlier ignore it and report those dependencies as missing.

`pluginRepositoriesIncomplete` was added in 0.13.0 the same way. jvmup
0.12.1 and earlier ignore it: with `pluginRepositories` empty, they look the
plugins up in `repositories`. From the same release, `repositoriesIncomplete`
no longer applies to plugins looked up in `pluginRepositories`: a plugin
that none of them has is missing, not unchecked, when only a library
repository was left out, in a model that says so with
`repositoriesIncompleteLibrariesOnly`. jvmup 0.10.10 to 0.12.1 wrote a
refused plugin repository into `repositoriesIncomplete`, without that
field: a later jvmup reads their reason as covering the plugins too, as
they did, so a plugin no listed plugin repository has stays unchecked.
`queryCredentials` was added in 0.13.0 the same way; jvmup 0.12.1 and
earlier ignore it.
The repository's `client` was added in 0.14.0 the same way. jvmup 0.13.0
and earlier ignore it and send credentials for that repository as the
`tool`'s usual client does.

Two fields were renamed in 0.7.0, before 1.0: `dependency.unchecked` is now
`uncheckedReason` and the content rule's `module` is now `artifact`. From
0.8.0 jvmup refuses a model that uses an old name, with exit code 2 and a
message naming the new one, rather than ignoring it and looking up a
dependency the adapter meant to skip. Export the model again with 0.7 or
later, or rename the fields. The JSON report has its own
`schemaVersion`; see [compatibility](../compatibility.md).
