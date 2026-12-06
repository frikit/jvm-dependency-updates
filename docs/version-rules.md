# Version rules

How `jvmup` decides what counts as an update. The code lives in
`internal/version` (ordering and classification) and `internal/check`
(applying the rules to a dependency).

## Ordering

Versions are ordered like Maven's `ComparableVersion`: `1.0-RC1 < 1.0`,
`1 == 1.0 == 1.0.0`, `1.0-alpha < 1.0-beta < 1.0-milestone < 1.0-rc <
1.0-SNAPSHOT < 1.0 < 1.0-sp`. Only versions of the same physical artifact are
compared (`cats-core_2.13` and `cats-core_3` are different artifacts).

## Columns

For every outdated dependency the report shows the newest eligible version in
three columns:

| Column | Meaning | Example from `1.2.3` |
|---|---|---|
| Patch | same major and minor | `1.2.9` |
| Minor | same major | `1.9.0` |
| Major | higher major | `2.4.0` |

Versions that share `major.minor.patch` with the current one (for example
`1.0.0-M10 → 1.0.0`) count as a patch step. A leading `v` (`v1.2.3`) is
ignored when classifying.

## Pre-releases

A stable version is never offered a pre-release unless you pass
`--pre-release`. These count as pre-releases (case-insensitive):

* `alpha`, `beta`, `milestone`, `M<n>`, `rc`, `cr`, `snapshot`, `snap`
  (ScalaTest's `-SNAP4`), `preview`, `pre`, `eap`, `canary`, `dev`, `ea`,
  `nightly`, `incubating`;
* `a<n>` / `b<n>` directly after a number (`1.0a1`);
* git-describe builds such as `1.2.3-4-gabc1234`.

A current pre-release is offered later pre-releases and its own release
(`0.11.10-dev → 0.11.10`).

## Flavours

A trailing qualifier that names a distribution stays put: `32.0.0-jre` only
moves to `*-jre`, `-android` to `*-android`. Build stamps such as Jetty's
`v20231009` and git-describe suffixes are not flavours.

If the only newer versions are hidden by the flavour rule, the dependency is
reported as **unchecked** with "newer versions use a different qualifier",
never as current.

## Date-numbered releases

Some old Maven Central uploads are numbered by date instead of version:
`commons-collections` `20040616`, `asm` `20041228.180559`. They sort above
every real version, so a version whose first number is a date (eight or more
digits starting with 19 or 20) is never offered to a version that is not
one. Artifacts numbered by date throughout, such as `org.json:json`
`20231013`, are still compared with each other. Calendar versions like
`2023.0.1` are not dates.

## Relocations

When the newest version's POM only points to new coordinates
(`<distributionManagement><relocation>`), the report says where it moved:
`org.hibernate:hibernate-core 5.6.15.Final -> 7.4.17.Final (moved to
org.hibernate.orm:hibernate-core)`. JSON output carries a `relocation`
object with `group`, `artifact` and `version`. Only the newest version's POM
is read; a failed read is ignored, and Ivy-layout repositories are not
checked.

## Scala

`org.scala-lang:scala-library`, `scala-reflect`, `scala-compiler` and
`scalap` stay on their binary line: 2.12.x is only offered 2.12.y, never 2.13
or 3. `scala3-library` follows the normal rules.

## Managed versions

A version owned by something else is reported as **managed** and not looked
up; update the owner instead. Exporters set `managedBy` to:

* `parent <group:artifact>` (Maven parent POM),
* `dependencyManagement` (Maven `<dependencyManagement>`, Gradle
  versionless declarations under a dependency-management plugin),
* `pluginManagement` (Maven `<pluginManagement>`, for plugins),
* `bom ...` / `platform ...` (imported BOMs, Gradle platforms).

A version taken from a Maven property (`property X`) is not managed; it is
checked and the report points at the declaration.

## Dynamic versions

Selectors are reported as **unchecked** ("dynamic version"): ranges
(`[1.0,2.0)`, `(1.0,]`), trailing `+` (`1.+`, `0.11+`), `latest.release`,
`latest.integration`, `LATEST`, `RELEASE`.

## Statuses

| Status | Meaning |
|---|---|
| `outdated` | a newer eligible version exists |
| `current` | the newest eligible version is in use |
| `managed` | a parent, BOM, platform or dependency management owns the version |
| `missing` | no declared repository has the artifact |
| `unchecked` | could not be decided; the reason says why (dynamic version, no version, no repositories, lookup failed, only other flavours, exporter reason) |

`missing` and `unchecked` count as incomplete for `--strict`.
