# Version rules

How `jvmup` decides what counts as an update. The code lives in
`internal/version` (ordering and classification) and `internal/check`
(applying the rules to a dependency).

## Ordering

Versions are ordered like the `ComparableVersion` of Maven 3 (Maven 4 orders
a few mixed forms differently, such as `1.0.0-rc.1` against `1.0-rc1`): `1.0-RC1 < 1.0`,
`1 == 1.0 == 1.0.0`, `1.0-alpha < 1.0-beta < 1.0-milestone < 1.0-rc <
1.0-SNAPSHOT < 1.0 < 1.0-sp`. Only versions of the same physical artifact are
compared (`cats-core_2.13` and `cats-core_3` are different artifacts).

One thing differs from Maven: a [pre-release](#pre-releases) always comes
before its release. Maven sorts names it does not know, such as `preview`,
`eap`, `ea`, `snap` or `dev`, above the release (`4.0.0-preview2 > 4.0.0`).
`jvmup` puts `dev` below every other pre-release and the other names between
a milestone and a release candidate; Gradle and coursier, too, have `dev`
first, and the others before a release candidate.

Maven's order is not transitive for some strings that mix letters into
numbers (`0a0 < 0 < a`, yet `0a0 > a`; also `1alpha00-a1- < 1 < 1.a-RC`,
yet `1alpha00-a1- > 1.a-RC`). `jvmup` keeps Maven's answers rather than invent
its own. It never sorts a version list: it keeps the newest eligible
version in one pass over the repositories in declaration order, so the
same metadata gives the same result on every run, but among versions
caught in such a cycle the one picked depends on the order the metadata
lists them in.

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
ignored: `v1.2.4` is newer than `1.2.3`.

## Pre-releases

A stable version is never offered a pre-release unless you pass
`--pre-release`. These count as pre-releases (case-insensitive):

* `alpha`, `beta`, `milestone`, `M<n>`, `rc`, `cr`, `snapshot`, `snap`
  (ScalaTest's `-SNAP4`), `preview`, `pre`, `eap`, `canary`, `dev`, `ea`,
  `nightly`, `incubating`;
* `a<n>` / `b<n>` anywhere after the version's first number (`1.0a1`, `3.0.1-b12`);
* git-describe builds such as `1.2.3-4-gabc1234`.

A current pre-release is offered later pre-releases and its own release; the
release wins over the pre-releases of itself (`3.0.0-SNAP4 → 3.0.0`, not
`3.0.0-SNAP13`). With `--pre-release`, a release is never offered a
pre-release of itself. A git-describe build comes after the release it names,
so it is not offered that release.

## Flavours

A trailing qualifier that names a distribution stays put: `32.0.0-jre` only
moves to `*-jre`, `-android` to `*-android`. Build stamps such as Jetty's
`v20231009`, revision stamps (`rev20230822`), the commit hash of a Jenkins
plugin (`1429.v7a_1b_efb_a_f7c5`, `1.2-rc123.0a1b2c3d4e5f`) and git-describe suffixes are not flavours,
and no part of a hash counts as the name of a pre-release.

If the only newer versions are hidden by the flavour rule, the dependency is
reported as **unchecked** with "newer versions use a different qualifier",
never as current.

## Google API client libraries

A version of a `google-api-services-*` library names the API, the revision of
its description and the client: `v3-rev20230822-2.0.0`. `jvmup` offers only
versions of the same API, as `v2` and `v3` (or `v1` and `beta`) are different
ones published side by side: on the newest `v2-` version the dependency is
current, whatever `v3-` has. An update has a later revision or client, and
neither is older. The columns and pre-releases go by the client version, and
of several versions in a column the one with the latest revision is shown:

```
com.google.apis:google-api-services-drive  v3-rev20230822-2.0.0  -> v3-rev20261011-2.0.0  -> v3-rev20261211-2.9.4  -
```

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
checked. Placeholders in the relocation are resolved as the build tool
resolves them in a dependency's POM, also those mixed with text such as
`${project.version}-new`.

**Maven**, and the build tools whose rules `jvmup` has not checked, in this
order:

1. `project.groupId`, `project.artifactId`, `project.version`,
   `project.packaging` and `project.parent.groupId`, `.artifactId` and
   `.version` (also with `pom.`); the packaging is `jar` when the POM
   declares none;
2. with Maven 3.8.5 and 3.8.6, the `-D` options of `.mvn/maven.config`
   (user properties, which those versions let win over a dependency's
   properties: MNG-7563); a name not listed in step 4 leaves the
   placeholder unresolved. With Maven 3.9, `packaging` is the requested
   POM's packaging (`jar` when it declares none), over a property of that
   name and any `-D` option: Maven 3.9 makes it the only user property
   of a dependency's POM, while Maven 3.8, 3.10 and 4 take the property
   (checked with Maven 3.8.8, 3.9.10, 3.9.16, 3.10.2, 3.10.3 and
   4.0.0-rc-7). When the Maven version is not known, a `packaging`
   property that differs from the packaging leaves `${packaging}`
   unresolved;
3. the properties of the POM and of its parent POMs, a child's winning;
4. in a Maven build, these system properties of the JVM Maven runs in,
   which Maven 3.10 and 4 use in a dependency's POM: `java.version`,
   `java.vendor`, `java.home`, `java.specification.version`,
   `java.vm.specification.version`, `java.class.version`,
   `java.runtime.version`, `java.vm.version`, `java.vendor.version`, `os.name`,
   `os.version`, `os.arch`, `maven.version`, `maven.home`,
   `file.separator`, `path.separator`, `line.separator`, `revision`,
   `changelist` and `sha1`. Their values are those `mvn -v` shows exactly
   when `jvmup` ran it (`os.name` only on macOS and Linux, `os.version`
   only without letters, as `mvn -v` prints them in lower case; the
   specification and class versions follow from the Java version: 21 is
   `21` and `65.0`), or, when the Maven wrapper names the
   version and `mvn -v` did not run, that version and the Java version of
   `JAVA_HOME`'s `release` file (no `java.vendor` then). The runtime, VM
   and vendor versions come from the `release` file of the JDK `mvn -v`
   showed (`JAVA_RUNTIME_VERSION`, `JVM_VERSION`, `IMPLEMENTOR_VERSION`),
   when its `JAVA_VERSION` is that Java version. Then come the `-D` options
   of `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
   `.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS`, `_JAVA_OPTIONS`,
   `.mvn/maven.config` and `MAVEN_ARGS`, a later one winning, as the JVM and
   Maven apply them (but Maven 4's scripts put `.mvn/jvm.config` after
   `MAVEN_OPTS`; the
   JVM keeps its own `java.version`, `java.vendor`, runtime, VM, vendor,
   specification and class versions over a `-D` option it starts with);
5. the unprefixed `groupId`, `artifactId`, `version`, `packaging` and
   `parent.groupId`, `.artifactId` and `.version`. With Maven before 3.10,
   a `-D` option or an environment variable of the same name
   (`-Dversion=...`, `version=... mvn`) wins over these, so such a
   placeholder stays unresolved (an environment variable not on Windows,
   where Maven keeps their names in upper case). An environment variable
   exported empty (`version= mvn`) counts too, as Maven then fills an
   empty value, and so does one that `~/.mavenrc` or a system `mavenrc`
   exports (`export version=...`); one it assigns without `export` reaches
   Maven only when the environment already has it. When an rc file that
   `jvmup` cannot follow names the variable (in a condition, with `unset`
   or `set -a`) or may set any variable (`eval`, `source`), the
   placeholder stays unresolved.

So, as in Maven, a property of the same name wins over an unprefixed
`${version}` or `${parent.groupId}`, but not over `${project.version}`. In a
build with Maven 4.0.0-rc-5 or later the properties come first, as Maven 4
lets them win over `${project.*}` too. With Maven before 3.9.0, a `-D`
`revision`, `changelist` or `sha1` wins over the POM's property of that
name (CI-friendly versions). Other system properties, other `-D` options
and environment variables (`${user.home}`, `${maven.password}`,
`${env.HOME}`, `${HOME}`, other `java.*` names) are not resolved, although
Maven resolves some of them (Maven 3.9 and older all of them): a POM could
otherwise put a secret from your environment into the report.

`jvmup` runs Maven itself, so `-D` options typed on your own `mvn` command
line (also with [the Maven plugin](../plugins/README.md)'s `updates` goal)
are not seen: put them in `.mvn/maven.config`, or in `MAVEN_ARGS` with Maven
3.9 and later (in `MAVEN_CONFIG` when a JAR-based Maven wrapper runs the
build, which does not read `MAVEN_ARGS`). `.mvn/maven.config` and `.mvn/jvm.config` are those of the
folder Maven takes as the project's base, the nearest one up from the build
with a `.mvn` folder, as for a module of a larger build
([how `.mvn/maven.config` is read](repositories-and-credentials.md#how-mvnmavenconfig-is-read)).

**coursier** (sbt, Mill, scala-cli, Bleep, Pants and Bazel's coursier
resolver; checked with coursier 2.1.24, and in its source from 2.0.16 to
2.1.27) and **Gradle** (checked with Gradle 9.9.4) fill the POM's own
coordinates first, over any property of the same name: `groupId`,
`artifactId` and `version`, also with `project.` and `pom.`, and
`parent.groupId`, `.artifactId` and `.version`, also with `project.`;
coursier also `project.packaging`. Then come the properties of the POM and
its parents, a child's winning; never a system property. Neither knows
`pom.parent.*`, the unprefixed `packaging` or `pom.packaging`. coursier
fills the parent's names only when the POM has a parent; Gradle fills them
with the POM's own coordinates when it has none. So `${version}` is the
version even when the POM has a `version` property. Bazel's `gradle`
resolver runs Gradle (8.13 in rules_jvm_external 6.9), so it has Gradle's
rules.

**sbt's Ivy** (an sbt repository read with `useCoursier := false`; checked
with sbt 1.9.9) fills `parent.groupId` and `parent.version` first, also with
`project.` (the POM's own group and version when it has no parent), then the
properties of the POM and its parents, then `groupId`, `artifactId` and
`version`, also with `project.` and `pom.`. It knows no other name: not
`parent.artifactId`, the packaging or `pom.parent.*`, and no system property
or environment variable.

Bazel's `maven` resolver reads POMs with Maven's own model builder (3.9.6
in rules_jvm_external 6.1, 3.9.10 in 6.9 to 7.3) and keeps Maven 3.9's
rules, `packaging` included. Its system properties are those of the pin's
JVM (`bazel run @maven//:pin`): the `-D` options of `JAVA_TOOL_OPTIONS`,
`JDK_JAVA_OPTIONS`, `JVM_FLAGS`, the repository rule's `JDK_JAVA_OPTIONS`
and `_JAVA_OPTIONS`, a later one winning (see
[Bazel](repositories-and-credentials.md#bazel)). Of those, `jvmup` takes
the names of step 4 (not the JVM's own versions, which it does not know),
and an option named like an unprefixed field (`-Dversion=...`, or
`-Denv.version=...`) leaves that placeholder unresolved, as it wins there
(read in the sources of rules_jvm_external 6.1 and 7.3 and Maven 3.9.6
and 3.9.10; Maven 3.9.10 and 3.9.16 with `MAVEN_OPTS=-Dversion=...` do the
same). It sees no environment variable. Ant's Ivy and the build tools
whose rules `jvmup` has not checked keep Maven's rules without a system
property.

A parent's coordinates are requested as the POM writes them in Maven and
coursier, `${...}` included. Gradle fills a placeholder there from the
POM's own coordinates and properties (a grandparent's coordinates from
the properties of the POMs below it too, the nearest winning), and sbt's
Ivy from the POM's own properties; a placeholder they cannot fill leaves
the POM without a parent,
as those tools then fail on it (checked with Maven 3.8.8 to 4.0.0-rc-7,
coursier 2.1.24, Gradle 9.9.4 and sbt 1.9.9).

Parent POMs are read however many levels up (up to 32; a parent that comes
round again ends the chain), from the first repository of the module that
has them, in the build's order, as Maven, coursier and Gradle read a
parent from any repository of the build. A repository with a content filter
(Gradle's `content { }`, `mavenContent { }`) is asked only when the filter
admits the parent's group, artifact and version, also when it excludes the
dependency itself, the POM's own repository too (checked with Gradle
9.9.4). A filter that cannot be evaluated is not asked, and neither is one
whose rule for the parent also names a version (`includeVersion`,
`excludeVersion`) or that depends on configurations or attributes
(`onlyForConfigurations`, `onlyForAttribute`), which the model does not
express. Ivy repositories
are not asked, and neither are repositories that only a POM declares (its
`<repositories>`), which Maven also reads: `jvmup` looks only in the
repositories the build declares.

In a Maven build, a relocation is not shown when a parent POM's packaging
is not `pom` (none declared is `jar`, and a `${...}` is not resolved):
Maven refuses such a POM ("Invalid packaging for parent POM") and does not
relocate it. Maven 3 checks every parent up the chain, Maven 4 only the
POM's own parent (checked with Maven 3.8.8, 3.9.16, 3.10.3 and
4.0.0-rc-7). A parent that cannot be read or found leaves the relocation
shown. coursier and Gradle accept such parents. Such a POM gives no
[Maven prerequisite](#maven-version-of-plugin-updates) and no
[Scala library](#scala-version-of-library-updates) in a Maven build either.

### Profiles in a dependency's POM

The `<properties>` of a POM's `<profiles>` count when the build tool
activates the profile there; a later active profile wins over an earlier
one, and an active profile of a parent POM sets that parent's properties
(checked with Maven 3.8.8, 3.9.16, 3.10.3 and 4.0.0-rc-7, coursier 2.1.24,
Gradle 9.9.4 and sbt 1.9.9). The conditions of one `<activation>` must all
hold.

* **Maven**: `<activeByDefault>` when no other profile of that POM is
  active; `<jdk>` against the build's Java version (a prefix such as `21`,
  a range, `!` to negate); `<os>` against the `os.name`, `os.arch` and
  `os.version` above, those of the system `jvmup` and Maven run on (a
  condition on one that is not known, as `os.name` on Windows, is not
  decided, and neither is a `version` with Maven 4 or one that starts with
  `regex:`; an `<os>` with no `name`, `family`, `arch` or `version`
  never holds, so neither does its profile); `<property>` against the system properties above,
  also when a `-D` option of `.mvn/maven.config` or `MAVEN_ARGS` sets them (with Maven 3.9
  and 4, `packaging` is the packaging of the requested POM, also in its
  parents' profiles, `jar` when it declares none, whatever `-Dpackaging`
  says; Maven 3.10 sets no `packaging`), and with Maven 4 also against the POM's own and inherited
  properties. A `-D` option of another name, whose value `jvmup` does not take, and another
  name the JVM or Maven may set on its own (`java.*`, `os.*`, `user.*`, `maven.*` and the
  like) are not decided. `env.NAME` is the environment variable `NAME`, whose value
  `jvmup` never takes: a condition on it is decided only when the variable
  is not set or is exported empty (one exported empty is set, so
  `<value>!</value>` does not hold for it); one that has a value, one an rc
  file may change in a way `jvmup` cannot follow, and any `env.` name on
  Windows are not decided. A `<file>`
  condition never holds with Maven 3.10 and later; with older versions it
  is not decided.
* **Bazel's `maven` resolver** (rules_jvm_external 6.1 and later): Maven
  3.9's rules, with the system properties of the resolver's JVM, which
  `jvmup` does not know beyond its `-D` options, and no user property but
  the requested POM's
  `packaging`. So `<activeByDefault>`, `packaging` and a profile with no
  condition Maven knows are decided; `<jdk>`, `<os>`, `<file>` and any
  other `<property>` are not. Read in the sources of rules_jvm_external
  6.1 to 7.3 and Maven 3.9.6 and 3.9.10, not checked against a Bazel run.
* **coursier**: `<activeByDefault>`, whatever the other profiles; `<jdk>`
  and `<os>` against the Java version and system `jvmup` cannot know for
  coursier, so not decided; `<property>` against the POM's coordinates
  (`project.version` and the like) and its own and inherited properties,
  never a system property. A `<file>` condition is not read: a profile with
  no other condition is not active, and one with other conditions is decided
  by those alone.
* **Gradle**: a profile whose `<property>` name starts with `!`, which is
  always active, and, when there is none, those with `<activeByDefault>`
  (one with both counts as active by default only). Gradle ignores the
  other conditions.
* **sbt's Ivy** applies no profile.

When `jvmup` cannot decide whether a profile is active (a property it does
not know, a `<jdk>` or `<os>` for coursier, a Maven version it does not
know, a system property of Bazel's `maven` resolver, Ant's Ivy and tools
whose rules it has not checked), a placeholder that profile could set
stays unresolved.

A field the relocation omits, or one with a placeholder that cannot be
resolved or that grows past 4096 bytes, keeps the original value. A
relocation whose
coordinates are not Maven coordinates, before or after its placeholders are
resolved, is
ignored: the group and artifact must use only letters, digits, `-`, `_` and
`.`, and the version must not contain a tab, a newline or any of
`\/:"<>|?*`.

## Maven version of plugin updates

A Maven plugin can require a newer Maven than the build uses:
maven-compiler-plugin 4.0.0-beta-5 needs Maven 4.0.0-rc-6, and
versions-maven-plugin 2.26.0 needs 3.9.0. In a Maven build, `jvmup` reads
the POM of each offered plugin version (patch, minor and major) and labels
the versions whose `<prerequisites><maven>` is newer than the build's Maven:

```
org.codehaus.mojo:versions-maven-plugin  2.16.2  -  -> 2.26.0 (needs Maven 3.9.0)  -
```

* The update is still offered and the row stays outdated: the label tells
  you to upgrade Maven first, as versions-maven-plugin's "Require Maven
  3.9.0 to use the following plugin updates" does. Older versions that the
  build's Maven can run are not looked for.
* The build's Maven is the wrapper's version
  (`.mvn/wrapper/maven-wrapper.properties`), else the version of the Maven
  that exported the build. A model file gives it in
  [`toolVersion`](integration/model.md#project) with `"tool": "maven"`;
  without it nothing is read or labelled.
* `${property}` values are resolved from the plugin's POM and its parent
  POMs, as for [relocations](#relocations); a version range such as `[3.9.0,)`
  counts as its lower bound. A value that is not a version, such as text
  with a tab or a newline in it, gives no label.
* The POM is read from the first repository that lists the version, the one
  it is offered from; a version whose first repository has the Ivy layout
  is not labelled.
* Only `<prerequisites>` is read. Plugins that state their requirement only
  in the jar's `META-INF/maven/plugin.xml` (`requiredMavenVersion`), such as
  quarkus-maven-plugin and openapi-generator-maven-plugin, are not labelled,
  nor are plugins that state none (spring-boot-maven-plugin,
  kotlin-maven-plugin). A POM that cannot be read leaves the update
  unlabelled; it is not an error.
* JSON output carries `requiresMaven`, mapping each labelled version to the
  Maven version it needs.

## Scala

`org.scala-lang:scala-library`, `scala-reflect`, `scala-compiler` and
`scalap` stay on their binary line: 2.12.x is only offered 2.12.y, never 2.13
or 3. `scala3-library` follows the normal rules.

## Scala version of library updates

A Scala library version is built with one Scala version, and its POM
depends on that Scala's standard library (`scala3-library_3`, or
`scala-library` 3.x from Scala 3.8; `scala-library` 2.13.x for Scala 2.13).
When that is newer than the build can use, the update does not compile:
`com.softwaremill.sttp.client4:core_3` 4.1.6 depends on `scala3-library_3`
3.9.0, and a Scala 3.3.7 build fails with "TASTy signature has wrong
version". In a build whose module has a Scala version (sbt, Mill,
scala-cli, Bleep), `jvmup` reads the POM of each offered version (patch,
minor and major) of a library whose artifact carries that Scala's suffix
(`_3`, `_2.13`), and labels the versions the build's Scala cannot use:

```
com.softwaremill.sttp.client4:core  4.0.15  -> 4.0.27  -> 4.1.6 (needs Scala 3.9.0)  -
```

* **Scala 3**: a library built with a later minor version (3.9.0 for a 3.3.x
  build) is labelled with every build tool: the compiler cannot read its
  TASTy. A later patch version (3.3.8 for 3.3.7) compiles with sbt 1.x and
  is not labelled, except with sbt 2.1.0 (from 2.1.0-M1) and later, which refuse a
  `scala3-library` newer than `scalaVersion` (a later patch of
  `scala-library` 3.x alone is not checked by sbt and not labelled). A
  Scala version without a minor, such as scala-cli's `3` or `3.nightly`, is
  not compared.
* **Scala 2.13**: with sbt 1.10.0 and later (sbt 2 too), any later version
  (2.13.18 for 2.13.12) is labelled: sbt refuses a `scala-library` newer than
  `scalaVersion` (SIP-51). sbt before 1.10.0 keeps `scala-library` at
  `scalaVersion` instead; there, and with the other build tools, 2.13
  updates are not labelled.
* **Scala 2.12** and older lines are forward compatible and never labelled.
* The update is still offered and the row stays outdated, as with
  [the Maven version of plugin updates](#maven-version-of-plugin-updates):
  the label tells you to upgrade Scala first, or to pick the unlabelled
  version in another column. Older versions in the same column that the
  build's Scala can use are not looked for.
* In a [cross-built module](#cross-built-scala-modules) each artifact is
  compared with the Scala version that uses it, so a row on 2.13.12 and 3.3.7
  can read `2.13.0 (needs Scala 2.13.18, 3.9.0)` when its `_2.13` artifact was
  built with 2.13.18 and its `_3` artifact with 3.9.0. A `_3` artifact that
  a Scala 2.13 build also uses (`for2_13Use3`) is compared with the Scala 3
  build's version.
* Only the POM's own `<dependencies>` count, outside test scope; a
  `${property}` is resolved as for the Maven prerequisite. A POM that cannot
  be read, names no Scala library or uses one of another line (a `_2.13`
  library in a Scala 3 build) leaves the update unlabelled. Plugins and Java
  libraries are not read, nor is a version whose first repository listing
  it has the Ivy layout. Setting sbt's
  `allowUnsafeScalaLibUpgrade := true` turns sbt's error into a warning; the
  label stays.
* JSON output carries `requiresScala`, mapping each labelled version to the
  distinct Scala versions it was built with.

## Cross-built Scala modules

An sbt module with other `crossScalaVersions` is checked for each of them
(the model's [`crossBuilds`](integration/model.md#cross-builds)):

* A dependency declared for every Scala version, or for the module's own
  and some others, is one row. It is only offered versions published for
  every artifact those Scala versions use: `cats-core` 2.9.0 on 2.13 and 3
  is offered 2.10.0 only if both `cats-core_2.13` and `cats-core_3` have it.
* When newer versions exist but none is published for all of them, the row
  is **unchecked** ("newer versions are not published for every Scala
  version, e.g. 2.10.0 is not published as org.typelevel:cats-core_3")
  rather than current.
* A cross artifact that is missing makes the row **missing**; one whose
  lookup failed in every repository makes it **unchecked** ("repository
  lookup failed for …"). A repository that failed for it while others
  answered is listed in `failedRepositories`.
* A dependency found only in cross builds, or with another version there,
  is its own row. Each Scala version's `scala-library` is therefore its own
  row and stays on its binary line.
* A row that not every Scala version of the module declares names the ones
  that do: `org.scala-lang:scala3-library [compile] (Scala 3.3.1)`, or
  `org.typelevel:kind-projector [compiler-plugin] (Scala 2.13.12, 2.12.18)`
  for a compiler plugin used only with Scala 2.
* Rows keep declaration order: the module's own dependencies first, then
  those found only in cross builds, in `crossScalaVersions` order.

## Managed versions

A version owned by something else is reported as **managed** and not looked
up; update the owner instead. Exporters set `managedBy` to:

* `parent <group:artifact>` (Maven parent POM),
* `dependencyManagement` (Maven `<dependencyManagement>`, Gradle
  versionless declarations under a dependency-management plugin, Mill
  dependencies whose version the module's `depManagement` sets),
* `pluginManagement` (Maven `<pluginManagement>`, for plugins),
* `bom ...` / `platform ...` (imported BOMs, Gradle platforms; a Mill
  dependency without a version, `mvn"org:name"`, in a module with BOMs; `bom
  module platform` names a BOM module of the same Mill build, whose rows are
  what to update),
* `plugin ...` (a build plugin whose constant sets the version: sbt
  dependencies set from `play.core.PlayVersion`, the modules Play's plugin
  adds, and twirl-api at sbt-twirl's `twirlVersion`, see
  [Play's sbt plugin](supported-builds.md#versions-from-plays-sbt-plugin)).

The word must stand alone: `bom com.example:bom` is managed, `bombastic`
is not. Any other value is informational.

A version taken from a Maven property (`property X`) is not managed; it is
checked and the report points at the declaration.

## Dynamic versions

Selectors are reported as **unchecked** ("dynamic version"): ranges
(`[1.0,2.0)`, `(1.0,]`, `]1.0,2.0[`), trailing `+` (`1.+`, `0.11+`), `latest.`
and any status (`latest.release`, `latest.integration`, `latest.milestone`),
`LATEST`, `RELEASE`.

## Statuses

| Status | Meaning |
|---|---|
| `outdated` | a newer eligible version exists |
| `current` | the newest eligible version is in use |
| `managed` | a parent, BOM, platform, dependency management or build plugin owns the version |
| `missing` | no declared repository has the artifact |
| `unchecked` | could not be decided; the reason says why (dynamic version, no version, no repositories, lookup failed, only other flavours, no newer version for every Scala version, exporter reason, or not in the declared repositories of a module that also resolves from others jvmup cannot read) |

`missing` and `unchecked` count as incomplete for `--strict`.
