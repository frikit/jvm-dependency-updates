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
          "unchecked": "project dependency" }
      ]
    }
  ],
  "warnings": ["optional text shown on stderr"]
}
```

## Project

| Field | Required | Meaning |
|---|---|---|
| `schemaVersion` | yes | `1`. A newer version than the binary supports is rejected. |
| `tool` | yes | `sbt`, `mill`, `maven`, `gradle`, or your adapter's name |
| `toolVersion` | no | shown in reports |
| `root` | no | absolute build directory |
| `modules` | yes | list of modules (sub-projects); may be empty |
| `warnings` | no | printed on stderr before the report |

## Module

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | module name shown in the report |
| `build` | no | the nested build the module belongs to, such as a Gradle included build (`:build-logic`) or `:buildSrc`; absent for the main build |
| `scalaVersion`, `scalaBinaryVersion` | no | informational |
| `dependencies` | yes | declared dependencies, in declaration order |
| `repositories` | no | repositories for library lookups. **Add the build tool's implicit defaults yourself** (e.g. Central). Empty means none: every dependency becomes unchecked. |
| `pluginRepositories` | no | repositories for `plugin` and `build` dependencies; empty means "use `repositories`" |

## Dependency

| Field | Required | Meaning |
|---|---|---|
| `group` | yes | group / organisation |
| `artifact` | yes | **physical** artifact name in the repository, with any cross-version suffix (`cats-core_2.13`, `sbt-scalafmt_2.12_1.0`, `mill-scalafix_mill1_3`) |
| `name` | no | declared name before cross-versioning, used in reports |
| `version` | yes | declared version or selector |
| `kind` | no | `library` (default), `plugin`, `bom`, `build` (meta-build or buildscript dependency, or the build tool itself), `language` (scala-library, kotlin-stdlib) |
| `scope` | no | as the build calls it: `compile`, `test`, `implementation`, … |
| `crossVersion` | no | informational: `none`, `binary`, `full`, `platform`, … |
| `managedBy` | no | who owns the version. Values starting with `parent`, `dependencyManagement`, `pluginManagement`, `bom` or `platform` make the dependency **managed** (not looked up). Other values (e.g. `property x`) are informational. |
| `source` | no | `{ "file": "...", "line": 12 }` of the declaration |
| `ivyModule` | no | path below the organisation in an Ivy-layout repository (`sbt-scalafmt/scala_2.12/sbt_1.0`); defaults to `artifact` |
| `unchecked` | no | if set, the dependency is not looked up and is reported as unchecked with this reason |

## Repository

| Field | Required | Meaning |
|---|---|---|
| `id` | no | the build's name for it; used for credentials and mirrors. Must not contain credentials. |
| `url` | yes | base URL (`https://`, `http://` or `file:`); userinfo is stripped from reports |
| `layout` | no | `maven` (default) or `ivy` (sbt's Ivy-style patterns) |

## Writing an adapter

1. Read **declared** dependencies, not the resolved graph.
2. Compute the physical artifact name; the core never adds suffixes.
3. Add the tool's implicit repositories; list them in the order the tool
   uses them.
4. Mark what you cannot express as `unchecked` with a reason, rather than
   omitting it.
5. Set `managedBy` for versions that come from a BOM, parent or platform.
6. Check the result with `jvmup check --model your.json --show-current`.

To add a **built-in** exporter instead, see
[CONTRIBUTING.md](../../CONTRIBUTING.md#adding-a-build-tool).

## Check results

The model is what adapters write. What `jvmup check --format json` prints
about it (status, update levels, `repositoryId`, `relocation`,
`incompleteRepositories`) is described in
[usage](../usage.md#json); new result fields are added the same way, as
optional fields.

## Compatibility

Fields are only added within `schemaVersion` 1; unknown fields are ignored.
A breaking change increments `schemaVersion`.
