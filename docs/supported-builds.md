# Supported builds

What `jvmup` reads for each build tool, which repositories it uses when the
build names none, and what it reports as **unchecked** instead of guessing.
How a tool is detected is in [usage](usage.md#detection); a small working
project for every tool is in the
[examples repository](https://github.com/frikit/jvm-dependency-updates-examples).

There are two kinds of exporter:

* **sbt, Mill, Maven and Gradle** are exported by running the build tool
  once (see [architecture](architecture.md#exporters)). The tool and a JDK
  must be installed. jvmup supports build tools that run on Java 17, 21 and
  25 ([an older Java](#a-build-tool-on-an-older-java)).
* **Every other tool** is read from its files. Nothing is run, compiled or
  downloaded while reading, so a JDK is not needed. Values computed by code
  (a version built with a function call, a variable defined somewhere
  `jvmup` cannot follow) are reported as unchecked with a reason.

A build file must be a regular file (a link to one is fine) of at most
4 MiB, a Bazel lock file of at most 64 MiB; jvmup does not read others, nor
pipes that a build names for the lookups, as it would wait for them. Of a
larger source file for scala-cli or a script the first 4 MiB are read. Values
that build on each other stop growing too: a Starlark value that gets too
large is reported as unchecked, and Ant and JeKa properties keep the
references that would take a value past 64 KiB.

In every reader, git, local-path and project dependencies are unchecked,
and repository URLs lose any credentials before they appear in output.

| Tool | Reads | Default repositories |
|---|---|---|
| [sbt](#sbt-mill-maven-and-gradle) | the loaded build, via sbt | Maven Central |
| [Mill](#sbt-mill-maven-and-gradle) | the loaded build, via Mill | Maven Central |
| [Maven](#sbt-mill-maven-and-gradle) | the effective POMs, via Maven | Maven Central |
| [Gradle](#sbt-mill-maven-and-gradle) | the configured build, via Gradle | none (the build's own) |
| [Bazel](#bazel) | `MODULE.bazel`, `WORKSPACE` | Maven Central for bzlmod; none for `WORKSPACE` |
| [Pants](#pants) | `pants.toml`, `BUILD` files | Google's Maven Central mirror, Maven Central |
| [Please](#please) | `.plzconfig`, `BUILD` files | Maven Central |
| [Buck2](#buck2) | `.buckconfig`, `BUCK`/`TARGETS` files | Maven Central |
| [Kotlin Toolchain (Amper)](#kotlin-toolchain-amper) | `project.yaml`, `module.yaml`, templates, catalog | Maven Central, Google |
| [Bleep](#bleep) | `bleep.yaml` | Maven Central |
| [JeKa](#jeka) | `jeka.properties`, `jeka.project.deps` | Maven Central |
| [bld](#bld) | `src/bld/java/**`, `lib/bld/bld-wrapper.properties` | none (the build's own) |
| [Leiningen](#leiningen) | `project.clj` | Maven Central, Clojars |
| [Clojure CLI](#clojure-cli) | `deps.edn` | Maven Central, Clojars |
| [Ant](#ant) | `ivy.xml`, `ivysettings.xml`, `build.xml` | Maven Central |
| [scala-cli](#scala-cli) | `//> using` directives in sources | Maven Central |
| [Scripts](#scripts-jbang-kotlin-groovy) | directives in JBang, Kotlin and Groovy scripts | Maven Central |

## A build tool on an older Java

When sbt, Mill, Maven, Gradle or JeKa runs on a Java before 17, jvmup still
reads the build, looks its versions up with the rules of Java 17, and says
so in a project warning. For Maven, the Java version itself stays the real
one where a POM reads it (`${java.version}`, a `<jdk>` profile condition).
The version is the one `mvn -v` shows; for the
other tools, and for a Maven wrapper that names its Maven version, it is
`JAVA_VERSION` in the `release` file of the JDK the tool runs on. A JDK that
is not known, or has no such file, gives no warning.

`jvmup export` writes the warning into the model, and
`jvmup check --model FILE` shows the model's warnings. It adds none of its
own: the build may have run on another machine, so the JDK here says nothing
about it.

## sbt, Mill, Maven and Gradle

See [architecture](architecture.md#exporters) for how each is exported, and
the README for tested versions. The build tool's own version is checked too:
sbt (`project/build.properties`), Mill, the Maven wrapper and the Gradle
wrapper (`gradle/wrapper/gradle-wrapper.properties`, looked up on
`repo.gradle.org`). A Gradle or Maven wrapper in a parent directory, up to
the repository root, counts as the build's wrapper. For Maven it is the
script the export runs: `mvnw`, or `mvnw.cmd` on Windows; a parent's
`maven-wrapper.properties` next to the other system's script alone is not
read, nor is its Maven version taken.

In a Mill module, `scalaVersion` and `kotlinVersion` are checked as the
library Mill adds for them: `scala-library` or `scala3-library`, and
`kotlin-stdlib` (as for Bleep and JeKa), scope `compile`. A test module has
that row only when its version is not its parent's; for a Kotlin
Multiplatform module, each platform has it. A BOM that one of Mill's
module types adds is checked too, since its version is one the build sets:
`springBootPlatformVersion` (`spring-boot-dependencies`),
`quarkusPlatformVersion` (`quarkus-bom`) or, from Groovy 4.0.26 on,
`groovyVersion` (`groovy-bom`). So are the libraries they add in a version
the build sets: Groovy (`groovyVersion`), those of a test framework, such as
`munitVersion`, `scalaTestVersion`, `jupiterVersion` or `junit4Version`, and
`scalajs-library` for `scalaJSVersion` with Scala 3. With Scala 2 that
version is checked as the compiler plugin `scalajs-compiler`, and
`scalaNativeVersion` as `nscplugin`. What Mill versions itself, such as
`jupiter-interface`, is not checked.

For sbt, `dependencyOverrides` are checked as well as `libraryDependencies`,
in the projects, their cross builds and the meta-build: they have the scope
`override`, or `compile,override` when `libraryDependencies` has the same
version too. Left out is the one sbt adds itself to an sbt plugin's project
(`scripted-plugin`, at the sbt version).

For Maven, the plugins of `<reporting>` are checked as those of `<build>`
are, also those of active profiles. One without a version is left out: the
site plugin takes its version from `<build>`, where it is checked, or uses
the newest.

An sbt build that depends on a project of another build
(`ProjectRef(file("../other"), "core")`) exports that build's projects too.
The meta-build module (`project (sbt build)`) holds the root build's plugins,
not the other build's, also when the root build's projects disable
`JvmPlugin`. sbt 1 allows a project of another build with the
name of one of this build; its module is then named after its build too,
relative to the root: `core in ../other`. A build that is not a folder
shows its URI, parsed, without user information, query and fragment,
also in the URL it wraps, since they may hold a token (`core in
git:https://git.example.com/lib.git`); a URI that does not parse shows as
`another build`. Distinct builds that would get the same name are
numbered in the order of their URIs (`core in ../other (2)`), skipping
any name another module already has. If the root build's meta-build
cannot be read, jvmup warns, and the scalafmt version is unchecked, since
which sbt-scalafmt fetches it is not known. sbt 2 allows such a project only when its
output folder differs, for example with a `target` of its own; otherwise it
refuses the build because the output folders overlap (observed with sbt
1.11.7, 2.1.1 and 2.1.2).

### Versions from Play's sbt plugin

Play's sbt plugin provides the versions it is built on as constants in
`play.core.PlayVersion`: `current` (Play itself), `pekkoVersion` and
`pekkoHttpVersion` (Play 3), `akkaVersion` and `akkaHttpVersion` (Play 2),
`jettyAlpnAgentVersion` (Play 2.6 and 2.7), `jacksonVersion` and others. A
dependency whose version comes from one follows the plugin, and is
reported as **managed** by it rather than as an update of its own: Pekko
and Akka refuse to start with mixed module versions, so the update is the
plugin's.

```scala
import play.core.PlayVersion

libraryDependencies += "org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion
```

```
org.apache.pekko:pekko-stream [compile]  1.0.3  plugin org.playframework:sbt-plugin (play.core.PlayVersion.pekkoVersion)
```

sbt only shows the value, so jvmup reads the constants from the
meta-build and the build's sources, as sbt compiles them into the build
(observed with sbt 1.11.7 and 2.1.1): its `.sbt` files, the `.sbt` files
of each project's folder, and the `.scala` files of the meta-build:
`project/*.scala` and those under `project/src/main/scala` and the
folders of the meta-build's Scala version (`scala-2.12`, `scala-2` and
`scala-sbt-1.0` with sbt 1; `scala-3` and `scala-sbt-2` with sbt 2), in
subfolders too, but for hidden files (`.X.scala`). Not a subfolder of
`project/` (`project/foo/X.scala`),
`project/src/test`, `project/project` (another build's) or `project/*.sbt`
(the meta-build's own settings and `val`s). It reads them without
comments and the text of string literals (an
interpolated string's `$name` and `${...}` are code, `s"pekkoVersion"` is
not), and follows each declaration of the module
(`"pekko-stream" % <version>`):

* a version that is a constant marks the module when it is the constant's
  value: `PlayVersion.pekkoVersion`, the same through a renamed object
  (`import play.core.{PlayVersion => PV}`, Scala 3 `as`), a name imported
  from it (`import play.core.PlayVersion.{pekkoVersion => v}`, Scala 3
  `import play.core.PlayVersion.pekkoVersion as v`, or after
  `import play.core.PlayVersion._`), or a `val` or `def` of the sources
  that holds one. Any constant counts, a future one too, except
  `scalaVersion` and `sbtVersion`: the build picks its own;
* a literal of the module's version (`"pekko-testkit" % "1.0.3"`) keeps
  the module checked, wherever else the constant is used: that version is
  the build's own. So does any other version jvmup cannot follow: a call
  (`sys.env.getOrElse(...)`), an operation, or a name that jvmup cannot
  find the definition of.

Names are looked up as Scala and sbt bind them (observed with sbt 1.11.7
and 2.1.1):

* a name stands for what the first scope around it that binds it gives,
  from the innermost: a block or the body of an object, class or trait,
  then the file. In a scope a definition binds first (a `val`, `def` or
  object of the block, or a member of the object whose body it is; one
  jvmup does not follow, abstract or with parameters, too), then
  an import by name, then a wildcard import (not a name its selector
  renames or hides, as in `import Deps.{pekko => _, _}`). A `.sbt` file
  also has sbt's own imports: each `AutoPlugin` object of a package by
  name, and the members of each `AutoPlugin`'s `autoImport` object. So in
  `object Deps { object Versions { ... }; ... Versions.pekko }` the name is
  `Deps.Versions`, whatever an import around it or another file names
  `Versions`;
* a member of the file's package that another file defines (an object,
  or a Scala 3 top-level definition), of the empty package (seen only
  from a file of the empty package: a `.sbt` file, or a `.scala` file
  without `package`) or a top-level package binds after all of them. sbt
  1 (Scala 2.12) binds it before the imports of the file itself, though
  after those of a block. sbt imports an `AutoPlugin` of the empty package
  not by name: it is such a member;
* `PlayVersion` is Play's `play.core.PlayVersion` only: in full (unless
  the sources bind `play` to something else, as `import pins.{Versions => play}`
  does), or bound to it by an import (`import play.core.PlayVersion`, renamed
  `import play.core.{PlayVersion => PV}` or Scala 3 `as`, or
  `import play.core._`). Play's sbt plugin does not import it, so a bare
  `PlayVersion` that no such import brings is not Play's: a library or
  another plugin brings it. An import's path is bound by the imports
  before it, so `import pins.{Versions => PlayVersion}` then
  `import PlayVersion._` is not Play's;
* a path names a member of the object of the sources that its first name
  binds: `Versions.pekko` is the `pekko` of that `object Versions` (also
  nested, in a package, or imported or renamed:
  `import build.{Versions => V}`), not another object's `pekko`. An object
  of a package that is not imported is not in scope, even when its name
  matches: a library jvmup cannot see brings that name. A member of an
  object that is not in the sources is not followed;
* an object, class or trait binds the members it inherits as its own
  definitions (observed with sbt 1.11.7 and 2.1.1): with `object Deps
  extends Base`, `Deps.pekko`, `import Deps._`, a name in its body and an
  `autoImport` object that extends `Base` have `Base`'s `pekko`, also
  through the classes and traits `Base` extends.
  * A parent is named as Scala binds a name (with arguments, type
    arguments, on the next line, named arguments, or Scala 3's commas:
    `extends K(1) with B`, `extends A, B`; a path may go on in the next
    line: `extends _root_`, then `.pins.Base`), in braces or a Scala 3
    indented body (its head on two lines too), and an anonymous class
    (`new Base(flag = true) { ... }`, Scala 3 `new Base:`) is one as well.
  * A `val` or `var` parameter of a class (`class Pinned(override val
    pekko: String)`) is one of its members, which jvmup does not follow;
    another parameter binds only in the class's body.
  * A private member (`private`, `private[this]`, a `private val`
    parameter, a private object, class or trait) is not inherited: the
    name binds around, as it does with scalac 2.12.20 and 3.9.0;
    `private[p]` and `protected` ones are inherited, and so is a name that
    a member which is not private overloads.
  * An inherited member binds before an import of the body or around it
    and a member of the package in another file. A definition of a scope
    around it in the same file Scala 3 refuses as ambiguous, but for a
    top-level one of a `.scala` file, where the inherited member binds
    first; Scala 2 binds the inherited member (2.12.20, sbt 1.11.7's,
    refuses both). The object's own member overrides an inherited one.
  * An inherited object is followed: with `trait Base { object Versions {
    ... } }`, `Deps.Versions.pekko`, `import Deps.Versions._` and
    `Versions.pekko` in the body of `Deps` have `Base`'s `Versions`, its
    nested objects too.
  * A parent's name binds as a term does (scalac 2.12.20 and 3.9.0): a
    class or trait that an object or class around inherits (`object D
    extends Inner` in `object O extends Base`, with `trait Base { trait
    Inner }`) or that the object of a path inherits (`extends Deps.Inner`)
    binds first, and a `type` member, also one a wildcard import brings,
    is not followed. `_root_` has no member of the empty package: `extends
    _root_.Base` and `_root_.Versions.pekko` name nothing there.
  * jvmup does not follow an abstract member, nor a `def` whose value
    reads a member that the object or another parent overrides (Scala
    calls the override), also from an object, class or trait nested in the
    trait that declares the member (`object Versions { val pekko = v }` in
    `trait Base { def v = ... }` with `object Deps extends Base { override
    def v = ... }`; also when the trait is nested in one that an object
    further out extends and overrides). A declaration in the body of a
    class or trait, or of an object nested in one, whose version reads a
    member that a template of the sources extending it overrides is not
    followed either: each object that extends it has its own value. An
    object nested in a class or trait is followed only through the path of
    an object that extends it.
  * A parent jvmup cannot read (a library's) may bring the name: it hides
    an import and a package member around (with sbt 1 a definition around
    too, with sbt 2 only a top-level one of a `.scala` file), and a
    wildcard import of such an object counts as a library's.
    sbt's `AutoPlugin` brings only its own members (`projectSettings`,
    `requires`, ...), and an object that extends it through a class or
    trait of the sources is an `AutoPlugin` as well, whose `autoImport`
    sbt imports;
* a wildcard import of a library may bring the same name: one whose path
  names no object of the sources (or names a package of the sources, to
  which a library may add members), other than Play's `PlayVersion` and
  the imports sbt adds to every `.sbt` file: `sbt._`, `Keys._`,
  `sbt.nio.Keys._`, sbt 2's `sbt.BareBuildSyntax._`. jvmup follows no
  version through a name that such a wildcard may bind first: one of a
  scope inside hides what a wildcard import or an `autoImport` of a scope
  around brings, and a package member of another file (with sbt 1, a
  wildcard of a block only). So with sbt 2 `Versions.pekko` after
  `import com.example.lib._` in `build.sbt` is not followed to
  `object Versions` in `project/Versions.scala`; with sbt 1 it is. A
  definition or an import by name of a scope around, a name its selector
  hides (`import com.example.lib.{Versions => _, _}`) and a name that
  another wildcard of the same scope brings stay the sources' (the build
  would not compile if both had it);
* the body of a `def` or `val` is a block: in braces, or, with sbt 2
  (Scala 3), the lines indented deeper after its `=`. Its `val`s are not
  the object's. sbt 1 (Scala 2.12) has no indented bodies: a
  deeper-indented line after the value is a statement of its own, a
  member of the object or a setting of the `.sbt` file, unless the value
  goes on (`if (...)` then its branches, `else`, `try`, `catch`; observed
  with sbt 1.11.7 and 2.1.1). Each build's meta-build Scala version tells them
  apart, else sbt's;
* imports hold in the block they are in, after them; sbt applies a `.sbt`
  file's top-level imports to all of it. The `val`s of a `.sbt` file are
  that file's only (observed with sbt 1.11.7 and 2.1.1);
* when several definitions match in the scope that binds the name (two
  wildcard imports that both bring it), all of them must hold the same
  constant.

A declaration counts for the projects whose settings it may be, as sbt
gives them (observed with sbt 1.11.7 and 2.1.1):

* a project definition (`lazy val api = project.settings(...)`,
  `Project("api", file("api"))`) is its own project's, in any `.sbt` file
  (a quoted name too: `` lazy val `web-app` = project ``);
* any other statement of a `.sbt` file is the projects' based in that
  folder (the root project's for the build's folder). sbt 2 gives the
  statements of the build's own folder to every project, per sbt's
  migration guide;
* a `val`, `def` or `import` (`val common = Seq(...)`) holds only in its
  own file, so it counts for the projects that the file's other statements
  give settings to: the folder's and those the file defines (also a
  `lazy val` named as a project that has no other definition, made by a
  helper: of type `Project`, with `project` or `Project` in its value, or
  a call with the project's id first, as in
  `lazy val web = module("web")`; not `lazy val web = Seq(...)` or
  `Seq("web")`, which sbt does not take for a project). It counts
  for every project when one of those statements does, or one names the
  build or another project's scope (a `val` too), or when jvmup
  finds no definition of a project of the build in the `.sbt` files (one
  made by code of `project/`, say);
* a statement that names the build or another project's scope
  (`ThisBuild`, `inThisBuild`, `Global`, `web / libraryDependencies`,
  `` `web-app` / libraryDependencies ``, `ProjectRef`, ...), the files of
  `project/` and anything else jvmup cannot place count for every project
  of the build.

A module is managed only when all the declarations that count for its
project and can give it its version hold the constant. A literal or a
constant of another value is another version and is left aside. So a Play
project's `play-server` stays the plugin's when another project writes
`"play-server" % "3.0.12"`.

A module the sources write by name but never declare that way, as in a
helper (`Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % play.core.PlayVersion.pekkoVersion)`),
is marked when its version equals a constant that the sources name where
it counts for the module's project (as a declaration does, above) and the
constant is the version of its module:

* `current` for the `play` and `play-*` modules of `org.playframework` and
  `com.typesafe.play`, and `filters-helpers` (not `play-json`,
  `play-functional`, the standalone WS client, `play-doc`, `play-ebean`,
  `play-file-watch`, `play-grpc`, `play-mailer`, `play-slick` and others
  released apart from Play);
* `pekkoVersion` and `akkaVersion` for the modules released with Pekko or
  Akka itself (`pekko-actor`, `pekko-stream`, `pekko-testkit`,
  `pekko-cluster-*`, ...; not Pekko HTTP, Management, Connectors, gRPC,
  Projection or the persistence plugins);
* `pekkoHttpVersion` and `akkaHttpVersion` for `pekko-http*`/`akka-http*`
  (`-http2-support` too) and `*-parsing`;
* `jettyAlpnAgentVersion` for `jetty-alpn-agent` of
  `org.mortbay.jetty.alpn`.

A name counts when it stands for Play's constant as above: the
`PlayVersion` of an object of the sources is not Play's, and a `val` that
holds the constant names it too. This check is per project, not per
declaration: another module of the same family at the constant's value,
written in the same kind of helper with a version jvmup cannot follow
where the constant also counts, is marked too. Other constants mark only
the modules declared with them.

The plugins add dependencies of their own, which the sources do not name:

* Play's modules at `PlayVersion.current` (`play-server`, `play-test`,
  `play-logback`, `play-pekko-http-server`, ...) in a project with one of
  Play's AutoPlugins (`PlayScala`, `PlayJava`, ...), and the components of
  `PlayImport` (`guice`, `ws`, `filters`, ...) in any project, are
  managed by Play's plugin, unless the sources write the module's name
  where it counts for that project. Modules released apart from Play, as
  above, are not;
* `twirl-api` at sbt-twirl's `twirlVersion` is managed by the plugin that
  brings sbt-twirl (`plugin org.playframework:sbt-plugin (twirlVersion)`,
  or sbt-twirl itself), as is a declaration of it with
  `twirlVersion.value`, when the project's `twirlVersion` is the one
  sbt-twirl sets itself (its `twirl.version.properties`). A project whose
  build sets another keeps it checked.

A literal version that happens to equal a constant in a build that never
names it stays checked. A project of another build (`ProjectRef`) is
marked with the constants as that build's meta-build reads them, and with
that build's sources. sbt 1 gives every build the plugin classes the root
build loads, so a build whose own plugins name another Play version still
runs with the root build's `PlayVersion` (and fails to load when it names
a constant that Play lacks); jvmup reports the versions sbt runs with
(observed with sbt 1.11.7 and Play 3.0.11 and 3.0.12, 2.9.12).

### Which Maven versions

jvmup asks Maven for the effective POM and settings with maven-help-plugin.
Version 3.6.0 of that plugin needs Maven 3.9.0, so for Maven 3.6.3 to 3.8.x
jvmup runs 3.5.2 instead, and for Maven 3.2.5 to 3.6.2 it runs 3.3.0, the
last release for each. All write the same model (checked with Maven 3.2.5,
3.5.4, 3.6.0, 3.6.2, 3.8.8 and 3.10.3). The version is the wrapper's when
`mvnw` runs the build; otherwise, also when `--command` names the Maven to
run, jvmup runs `mvn -v` first, a short start that reads no POM. That
version is the model's `toolVersion`. When the version is not known, jvmup
takes Maven 3.9 or later.

Maven 3.2.5 is the oldest Maven jvmup runs. With an older Maven it reads
the POM files itself, as [below](#when-maven-cannot-build-the-model), and
the error says to use Maven 3.2.5 or later.

The build extensions of `.mvn/extensions.xml` are reported as `build` rows
of the first module. Maven 3.3.1 is the first to read that file (checked
with Maven 3.2.5, 3.3.1 and 3.3.9 through a logging repository): with
Maven 3.2.5 jvmup does not report them, and a warning says why.

### When Maven cannot build the model

When Maven fails to read the build, for example because a parent POM is in
a repository it cannot reach, or Maven is not installed or cannot start,
jvmup reads the POM files itself. It never downloads anything for this.

* **POMs.** It reads `pom.xml` and its `<modules>` (also those of active
  profiles). A parent comes from `relativePath` (default `../pom.xml`) when
  that leads to a POM with the same coordinates, else from the local
  repository. From these POMs it reports the parent, dependencies,
  dependency management, BOM imports, plugins, plugin management, plugin
  dependencies, annotation processor paths and build extensions, with the
  repositories and plugin repositories they declare and Maven Central.
* **Imported BOMs.** From 0.10.2 a BOM import is read when the BOM is a
  module of the build (matched by its coordinates) or is in the local
  repository, with its own parents, properties, profiles and nested
  imports, as Maven imports it: a POM's own dependency management wins,
  then the first BOM that manages the dependency. The local repository is
  `-Dmaven.repo.local` (from `.mvn/maven.config` or `MAVEN_ARGS`, else from
  the JVM's options: `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
  `.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` or `_JAVA_OPTIONS`),
  else `<localRepository>` in `settings.xml`, else `~/.m2/repository`.
* **Properties.** `${...}` is expanded as Maven expands it, from 0.10.2:
  `project.*` and `basedir`; the user properties, which win over the POM's
  `<properties>`: `-D` from `.mvn/maven.config` and `MAVEN_ARGS` (which wins
  over `maven.config`), so CI-friendly `${revision}`, `${sha1}` and
  `${changelist}` work, then the properties of active `settings.xml`
  profiles; the POMs' properties and their parents'; the system properties
  (`-D` from `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `.mvn/jvm.config`,
  `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` and `_JAVA_OPTIONS`, `user.home`,
  `java.version`, `maven.version`); and `env.*`. Maven 3.9 and 3.10 take
  the project's packaging for `${packaging}`, over a property of that
  name, unless `-D` sets one (Maven 3.8 and 4 take the property; with the
  Maven version not known, a property that differs leaves it
  unresolved; checked with Maven 3.8.8 to 4.0.0-rc-7). An imported BOM from
  the local repository (and its parents), as in Maven, takes only `java.*`,
  `os.*`, `maven.*`, `file.separator`, `path.separator`, `line.separator`,
  `revision`, `sha1` and `changelist` from outside its own properties.
  Maven 3.9 and later read `.mvn/maven.config` one option per line; for an
  older Maven (from the wrapper or `mvn -v`) it is split at white space and
  `MAVEN_ARGS` is ignored, as that Maven does. A JAR-based Maven wrapper
  (an `mvnw` that starts `MavenWrapperMain`) never passes `MAVEN_ARGS` and
  passes `MAVEN_CONFIG` instead, with any Maven version, so jvmup reads
  `MAVEN_CONFIG` in its place wherever `MAVEN_ARGS` is named here. The
  settings files are found with the same rules ([details](repositories-and-credentials.md#how-mvnmavenconfig-is-read)).
* **Profiles.** From 0.10.2 they are activated as Maven 3.10.3 activates
  them, for each POM: `-P` from `.mvn/maven.config` and `MAVEN_ARGS`
  (`!id` or `-id` deactivates), `<activeByDefault>` (off when another
  profile of the same POM is active), `<jdk>` (a prefix, `!` or a range),
  `<os>` (family, name, arch and version, `!` and `regex:`), `<property>`
  (name, `!name`, value and `!value`, from the user and system properties;
  `env.X` names an environment variable; a `-Dx` without a value is empty
  in the JVM's options, `MAVEN_OPTS`, `JAVA_TOOL_OPTIONS` or
  `.mvn/jvm.config`, so `<name>x</name>` is off and `!x` on, and `true` in
  `.mvn/maven.config` or `MAVEN_ARGS`, as observed with Maven 3.10.3 and
  4.0.0-rc-7; Maven 3.9 and later add the
  project's packaging to the user properties when `-D` sets none, also for
  its parents' and the `settings.xml` profiles, and Maven 3.8 does not; a
  `packaging` property of an active `settings.xml` profile wins over it with
  Maven 4, not with 3.9 or 3.10: with the Maven version not known, a
  profile that depends on it is taken as inactive with a warning) and `<file>` (`<exists>` and
  `<missing>`, with `${basedir}` or `${project.basedir}`, relative to the
  project's directory). Every condition of a profile must hold. Profiles
  in `settings.xml` (`<activeProfiles>` or their activation) add their
  properties and repositories. A parent's profiles are evaluated with the
  module's directory. An imported BOM from the local repository (and its
  parents) ignores `<file>` activation and the properties of `settings.xml`
  profiles, as Maven does;
  `-D` still activates its profiles, since Maven also makes it a system
  property.
* **Java and OS.** Activation uses the Java version Maven runs on and the
  OS as Maven sees it, from `mvn -v`. When Maven cannot start, the Java
  version comes from `$JAVA_HOME/release` and the OS name and arch from
  the platform (macOS and Linux). A profile that needs a fact jvmup does
  not know is taken as inactive, and a project warning names it.

A declaration without a version takes it from the dependency or plugin
management these POMs and BOMs give. Left out: parent POMs and imported
BOMs that are neither in the build nor in the local repository (the
warning names them), and the plugin versions Maven's defaults give. A
version is never guessed: a declaration whose version is still unknown,
or still holds `${...}`, is unchecked. Declarations with a literal version
are checked as usual.

The report says the model is partial: a project warning says that Maven
could not build the model, or could not be started, and names what was
not read; Maven's error stays in `errors`. The run exits `2`, as when the
build cannot be read at all, so a script never takes a partial check for
a full one. `jvmup export` prints the partial model, with Maven's error in
its `errors` field, and exits `2` too; `jvmup check --model` on that model
reports the error and exits `2` as well. Maven's effective settings are not
available then, so jvmup reads the settings files itself. When Maven cannot
start, `toolVersion` is the Maven wrapper's version, and is left out of the
model when no wrapper runs the build (there is none, or `--command` names
another Maven), so plugin updates are not labelled with the Maven version
they need.

## scalafmt

For sbt, Mill, scala-cli and Bleep builds, the top-level `version` in the
build root's `.scalafmt.conf` is checked as
`org.scalameta:scalafmt-core_2.13` (kind `build`, shown as
`org.scalameta:scalafmt`), with the file and line as its source; for sbt,
as the scalafmt-core that sbt-scalafmt fetches (below). sbt looks it up in
a module of its own, `scalafmt (sbt-scalafmt)`, in the root project's
resolvers, as coursier does: sbt-scalafmt downloads it with coursier,
whatever `useCoursier` says, from the resolvers (`fullResolvers`, so
also those a build adds there) and credentials of the project it formats,
not the meta-build's (observed with sbt 1.12.15 and sbt-scalafmt 2.6.2;
credentials set in `project/plugins.sbt` were sent too, and the build's
own won over them). sbt-scalafmt before 2.6 hands
scalafmt only the Maven resolvers, which its coursier asks after its own
defaults: Maven Central, also when the build leaves it out, or the
repositories `COURSIER_REPOSITORIES` lists, which jvmup does not read, so
the module then says that more repositories may be asked (observed with
sbt 1.11.7 and sbt-scalafmt 2.5.6: an Ivy-pattern resolver was not asked).
A subproject whose resolvers differ from the root project's gets a lookup
of its own, in the module `scalafmt (sbt-scalafmt, <project>)`, one per
set of resolvers. Projects of another build (a `ProjectRef`) are not
looked up: sbt-scalafmt formats them with that build's plugins and
`.scalafmt.conf`. From sbt-scalafmt 2.6
the credentials are the build's, as for every sbt project
([sbt credentials](repositories-and-credentials.md#credentials-gradle-and-sbt-resolved)).
Before 2.6, each repository from `fullResolvers`, and no other at its
host or with its name, gets the first of the formatted project's own
`credentials` whose host is the repository's,
compared as written (`CORP.example.com` is not `corp.example.com`),
whatever their realm, with the first request, and none of the build's
others; the Maven Central that
coursier asks by default gets none, also when `fullResolvers` lists it
with credentials. scalafmt-dynamic's coursier (2.1.24) also picks
coursier's own entries (`COURSIER_CREDENTIALS`, `credentials.properties`,
and scala-cli's `repositories.credentials` before them), never sbt's, at each request, as coursier does
([redirects](repositories-and-credentials.md#redirects)): for a
repository without credentials of its own when it answers with a 4xx,
and for the host a redirect leads to, where the repository's own
credentials are dropped. It compares their host, as written, with the
URL's host, on any port and in the same case. Whatever the sbt version, it:

* sends them over HTTP too, unless they say `https-only=true`;
* sends them after a 408 or 429 too;
* retries no HTTP answer;
* asks once more without credentials when a 4xx names a realm it had not
  seen.

A 401 there names coursier's credentials, not sbt's. In inline `COURSIER_CREDENTIALS`, one line
whose host has a scheme or a port makes it ignore every line, as jvmup
does for these lookups (observed with sbt 1.13.2 and sbt-scalafmt 2.5.6
against a local server). `credentials +=` on the root project is not sent for a
subproject (observed with sbt 1.12.15 and sbt-scalafmt 2.5.6; with sbt
1.11.7, credentials for `LOCALHOST` and then `localhost` sent the
second). So a subproject whose credentials differ gets a lookup of its
own too, kept apart from the root project's even where a repository ID
and URL are the same. The
artifact is the one sbt-scalafmt's scalafmt-dynamic picks:
`scalafmt-core_2.12` on sbt 1; on sbt 2 `scalafmt-core_2.13` with
sbt-scalafmt 2.5, and from sbt-scalafmt 2.6 `scalafmt-core_3` for
scalafmt 3.11.1 and later and `scalafmt-core_2.13` before (observed with
sbt 1.11.7, 1.12.15 and 2.1.2; by scalafmt-dynamic's source, scalafmt
before 2.1.2 is `_2.12`, before 0.7.0 `_2.11`, and before 2.0.0-RC2 under
`com.geirsson`). Mill looks it
up in coursier's default repositories, which Mill downloads it from (module
`mill`, with `mill-dist`, or `(mill)` when the build has a module named
`mill`); scala-cli in the project's
repositories; Bleep in Maven Central. A `.scalafmt.conf` without a
`version` gives a warning; a `${?VAR}` substitution is reported as
unchecked. Only the root file is read: `version` keys inside objects such
as `fileOverride` are skipped.

## Bazel

`rules_jvm_external` declarations:

* **bzlmod** (`MODULE.bazel` and files it `include`s): `maven.install`
  (`artifacts`, `boms`, `repositories`) and `maven.artifact`, whatever the
  extension variable is called. One module per `maven.install` `name`.
  The root module's tags of one name merge as rules_jvm_external 7.2
  merges them (added in 0.17.0): artifacts add up, the last tag sets the `resolver`, and the
  last one with `repositories` (left out, that is Maven Central; an empty
  list keeps the earlier ones) sets the repositories (observed with a pin
  on Bazel 8.9.0). Before rules_jvm_external 6.1 the repositories of all
  the tags add up instead. A list with only `m2Local` (the local cache,
  which jvmup does not check) adds no Maven Central.
* **WORKSPACE**: `maven_install`, in `WORKSPACE.bazel`, else `WORKSPACE`;
  with Bzlmod on, `WORKSPACE.bzlmod` replaces both when it exists (a
  directory named `WORKSPACE.bzlmod` or `WORKSPACE.bazel` counts as
  missing, as in Bazel; at a directory named `WORKSPACE` jvmup fails, as
  Bazel stops). jvmup
  reads them only when the Bazel version reads them: Bazel 7.0 and older
  always, 7.1 to 7.7 unless `--noenable_workspace`, 8 only with
  `--enable_workspace` in the `.bazelrc` files, and 9 and later never (9
  takes the option and ignores it). Bazel 7.0 and older stop at
  `--enable_workspace`, an option they do not know (see below). When it skips a file
  with `maven_install` rules, jvmup warns; with nothing else to check it
  fails with the reason. Without a version in `.bazelversion` or
  `USE_BAZEL_VERSION`, Bazelisk runs the latest Bazel, which reads no
  `WORKSPACE`: set an older version there for one that does. For a Bazel
  version jvmup cannot tell, it reads the file and warns (checked with
  Bazel 6.5.0, 7.0.2, 7.1.2, 7.7.3, 8.0.0, 8.9.0, 9.0.0 and 9.3.3).
* Bazel 6 reads `MODULE.bazel` only with `--enable_bzlmod` (or
  `--experimental_enable_bzlmod`) in the `.bazelrc` files, off by
  default, Bazel 5 only with `--experimental_enable_bzlmod`, and Bazel 4
  and older never; without it jvmup reads only `WORKSPACE`, with a
  warning (checked with Bazel 4.2.4, 5.4.1 and 6.5.0).
* Bazel stops at an option of the `.bazelrc` files it does not know, and
  so does jvmup, with Bazel's message, for the options it reads:
  `--experimental_enable_bzlmod`, `--registry`,
  `--check_direct_dependencies` and `--ignore_dev_dependency` are known
  from Bazel 5.0, `--enable_bzlmod`, `--override_module`,
  `--allow_yanked_versions` and `--check_bazel_compatibility` from 6.0,
  `--lockfile_mode` from 6.2, `--enable_workspace` from 7.1 and
  `--incompatible_use_plus_in_repo_names` from 7.3 (checked with Bazel
  4.2.4, 5.4.1, 6.0.0, 6.1.2, 6.2.0, 7.0.2, 7.2.1 and 7.3.0). A Bazelisk
  track such as `6.x` counts as its newest release; for a version jvmup
  cannot tell, it does not stop.
* With `--noenable_bzlmod` in the `.bazelrc` files, Bazel 8 and older do
  not read `MODULE.bazel`, so jvmup reads only `WORKSPACE`, with a warning.
  With WORKSPACE off too (`--noenable_workspace`, the default from Bazel
  8), Bazel stops, and so does every lookup. Bazel 9 takes the option and
  reads `MODULE.bazel` all the same; for a Bazel version jvmup cannot
  tell, it reads `MODULE.bazel` and warns (checked with Bazel 7.3.0,
  7.7.3, 8.9.0, 9.0.0 and 9.3.3).
* jvmup sees the options of the `.bazelrc` files (and, from Bazel 9, of
  the files `BAZELRC` names), not those given on the `bazel` command line,
  which it never runs: put options such as `--enable_workspace` or
  `--lockfile_mode` that the build needs in a `.bazelrc` file (a
  `try-import`ed `user.bazelrc` too).
* Coordinates follow rules_jvm_external: `group:artifact:version`, or with
  packaging and classifier. Artifacts without a version under `boms` are
  managed by the BOM.
* String constants, `+`, `%`, `.format()` and `.join()` are evaluated;
  other expressions are unchecked, and code inside `def`, `if` and `for` is
  reported as a warning.
* `bazel_dep` modules (Bazel Central Registry, not Maven) and
  `maven.from_toml` are not read. The rules_jvm_external version
  (`MODULE.bazel.lock` from 0.17.0, else its `bazel_dep`, or its `http_archive` or
  `git_repository` in `WORKSPACE`), the
  `resolver` of `maven.install`, the Bazel version (`.bazelversion`,
  `.bazeliskrc`) and the `.bazelrc` files decide the proxies and mirrors of the lookups (see
  [Bazel proxies](repositories-and-credentials.md#bazel)).

## Pants

`jvm_artifact` and `scala_artifact` targets in `BUILD` and `BUILD.*`
files (`BUILD.pants`, `BUILD.jvm`). `scala_artifact` gets the Scala suffix from
`[scala.version_for_resolve]` in `pants.toml`. Repositories come from
`[coursier] repos`. Artifacts with `jar=` or `url=` are unchecked.

Options are read as Pants 2.34 layers them, a later source editing the
lists of an earlier one: `pants.toml` and the files `PANTS_CONFIG_FILES`
adds to it (a list value such as `['ci.toml']` replaces `pants.toml`), then
the rc files `/etc/pantsrc`, `~/.pants.rc` and `.pants.rc`
(unless `[GLOBAL] pantsrc = false`, or `PANTS_PANTSRC` or
`PANTS_GLOBAL_PANTSRC`, which wins; `pantsrc_files`,
`PANTS_PANTSRC_FILES` and `PANTS_GLOBAL_PANTSRC_FILES` change the list), then `PANTS_COURSIER_REPOS`,
`PANTS_COURSIER_JVM_OPTIONS`, `PANTS_COURSIER_VERSION`, `PANTS_JVM_DEFAULT_RESOLVE` and
`PANTS_SCALA_VERSION_FOR_RESOLVE`. A list value such as `['…']`
replaces the list, and `+['…'],-['…']` edits it (each edit with its `+`
or `-`); any other text is one item to add, with Python escapes such as
`\t` replaced, so `PANTS_COURSIER_JVM_OPTIONS='-Da=1 -Db=2'` is one
option. From 0.17.0, a list value Pants' grammar does not accept (an unclosed list,
`['…'],+['…']`, a `\x` without two hex digits) stops Pants. A
`[DEFAULT]` value stands in for an option its own section does not set,
and its list edits come first. A string option takes the value of the
last source that sets it, and only that value is read: an `@file` that
another source or a hidden `[DEFAULT]` names is never opened, and a value
of another TOML type (`default_resolve = 7`) stops Pants, as in its
`config.rs`. `[scala].version_for_resolve` is a dict: a
table or `"{…}"` replaces it, `{add = {…}}` or `"+{…}"` adds to it, and
a value of another TOML type (an array, a number) stops Pants. A
dict string Pants' grammar does not accept stops Pants (checked with
Pants 2.33.2): an empty value (also a set but empty
`PANTS_SCALA_VERSION_FOR_RESOLVE`), text after the `}`, a space between
`+` and `{`, an unquoted key, Python's `None`, `.5`, `1e5` (an exponent
needs its sign: `1.0e+5`), or an integer past 64 bits, on which Pants
fails. jvmup reads a dict string nested at most 1000 levels deep and
skips a deeper one with a warning. A `scala_artifact` is unchecked when the Scala version of its
resolve is not known: an entry that is not a string (Pants fails on it;
`false`, `0` and an empty list or table give the default version), an
entry jvmup skips past its placeholder limits, or a value jvmup cannot
read (a YAML file it does not read), which may set any resolve.
Command-line flags are not read.

As in Pants (read in the 2.34 sources), the strings of the config and rc
files have their `%(name)s` placeholders replaced, recursively: `env.NAME`
for an environment variable, `buildroot`, `homedir`, `user`,
`pants_workdir` and `pants_distdir`, and the string values of `[DEFAULT]`
and of the value's own section. A placeholder in a value that replaces one
is replaced in turn; jvmup does so in an environment variable's value too,
which was not compared with a run of Pants. The options
that `PANTS_*` variables set are taken literally. A
placeholder without a value, in any section, also inside nested arrays
and the tables of an array, stops Pants before it
resolves anything (checked with Pants 2.33.2), and so jvmup (added in
0.17.0): every
dependency is unchecked with Pants' reason; so do placeholders that lead
back to one another, on which Pants recurses without end. jvmup expands
at most 63 rounds and 1 MiB per value, and writes at most 8 MiB for all
the values of a file (array items included), and skips a value past that
with a warning, although Pants would expand it. These limits are jvmup's
own and were not compared with a run of Pants. A value `@path` (relative to
the build root; `@?path` when the
file may be missing, `@@` for a literal `@`) is read from the file: a
JSON or YAML list of strings replaces a list option, a dict a dict
option, and the text of another file is parsed as the value would be;
`@path:a.b` takes the value at `a.b` in a JSON, YAML or TOML file (the
trail starts at the last `:`, as in Pants; in TOML it names the dotted key
`a.b`, not a quoted key `"a.b"`). A file Pants cannot use for an
option jvmup reads stops Pants too, with the same result. So does a file
of any type that is not UTF-8 (checked with Pants 2.33.2). This includes
a list at a trail with an item that is not a string (a
number, a boolean, or in YAML an unquoted `7`, `true` or `1.5`), and a
file with a trail, or read as a dict, that holds a `null` anywhere. Such a
YAML file also stops Pants when it holds, anywhere, a key
of a nested map that is an unquoted number, boolean or null (`{7: x}`;
the top-level keys are read as strings), or an unquoted integer past 64
bits that fits in 128 (from 2^64, or below -2^63; checked with Pants
2.33.2). A `key: value` item of a YAML flow list (`[key: value]`) is a
map of one entry, under the same key rule. A key that repeats in a JSON
or YAML map takes its last value, as in Pants, but a `null` or a value
Pants refuses under a key that a later entry replaces still stops Pants
(checked with Pants 2.33.2). A
YAML list read without a trail takes every item as a string, as
Pants' YAML reader does.

YAML in an `@file`:

* A YAML map key that is empty (`{: x}`, `: x`) and a flow scalar that
  starts with `:` (`[:x]`) are not valid YAML, as in Pants; a quoted empty
  key (`{'': x}`) is read.
* Pants reads YAML with libyaml, which also refuses, in a flow collection,
  a `:` inside a plain scalar followed by one of `,?[]{}` (`[a:]`, `{a:?}`,
  `[a :,b]`; `[a:b]` and `{a::b: x}` are read), a key whose `:` is on a
  later line, and a key whose `:` comes more than 1024 bytes after its
  start: jvmup does the same (checked with Pants 2.33.2, whose libyaml port
  counts bytes there; PyYAML's libyaml counts characters).
* libyaml takes a carriage return, NEL, LS and PS as line breaks
  everywhere, as it does the line feed: a scalar folded over lines takes a
  space for one (`[a<NEL>b]` is `a b`) but keeps an LS or PS, and a line
  feed for each blank line between (`[a`, a blank line, `b]` is `a` and `b`
  on two lines).
* A quoted scalar or a flow collection may go on over lines at any
  indentation, and a flow node that starts with `?` is an explicit key
  (`{?a: x}`, `[? a]`), whose `:` may be on a later line or past 1024
  bytes; a `?` elsewhere in a flow collection (`{a: ?b}`) is not valid
  YAML. jvmup reads these as Pants does (checked with Pants 2.33.2).
* A `...` line at column 0 ends the YAML document, also inside a quoted
  scalar or a flow collection: text after it, or a `...` before the
  document starts, is not valid YAML, nor is a `:` that ends the first line
  of a scalar going on over lines (`url: a:`, a blank line, then `  b`).
* An explicit key in a block map (`? key`, then `: value`) is read. A map
  key that is a list or a map (`[[a]: x]`, `{?[a]: x}`, `? [a]`, `- [a]:
  x`) stops Pants, whose values have string keys only: jvmup stops the
  lookups too (checked with Pants 2.33.2).

jvmup also reads these as Pants does (checked with Pants 2.33.2 and libyaml
0.2.5):

* A `#` right after a token that is not a plain scalar starts a comment
  (`[a,#c`, `"a"#c`, `[a]#c`, `{?#c`, `|#c`). A comment ends a plain
  scalar, after which the scalar does not go on (`[a # c` then `b]` on the
  next line, or a comment line inside a scalar folded over lines, are not
  valid YAML).
* A `%` at column 0 inside a scalar that goes on over lines is text, not a
  directive; a document may be a plain scalar going on at column 0.
* A tab before a line of a plain scalar is a blank, but not at a column of
  the block the scalar is in: `k: [a`, then a tab and `b]` on the next
  line, is not valid YAML; a tab where a block scalar's indentation is
  expected, right after a `-`, `?` or explicit `:` (`-\tx`), or on a line
  of blanks or a comment that no plain scalar goes on over, is not valid
  YAML; a tab between a quoted key and its `:` is a blank.
* A list item on a key's line (`'s': - x`) or on the `---` line (`--- - x`,
  `--- a: b`) is not valid YAML.
* With block scalars: `|+` keeps the blank lines at its end, the blanks
  past the indentation of a blank line are text, and at the end of the file
  without a line break no line break is added. A block scalar may start at
  the column of its key or `-` (`url:`, then `|-` on the next line).

YAML that Pants reads and jvmup does not (anchors, aliases, tags,
directives) is skipped with a warning instead.

TOML files (`pants.toml`, the rc files, the files
`PANTS_CONFIG_FILES` adds and `@file`s) are read as TOML 1.0, as Pants
2.33 reads them: an escape TOML 1.0 does not have, such as TOML 1.1's
`\e` and `\xHH` or `\q`, makes the file invalid. So do a key or table
defined twice (`a = 1` then `a = 2`, `[x]` twice, `[x.a]` after the
dotted key `x.a.b`), a control character other than tab in a string,
comment or bare value (a carriage return is one, unless a line feed follows
it), and text that is not UTF-8, and arrays and inline tables nested 80 deep or a key or table
name of 80 parts (79 are read), and at the top of a config file (not an
`@file`) a value that is not a table (`x = 1`, `[[x]]`: Pants expects
"tables per section"; jvmup's message does not name the key, which may
hold a password). Pants then fails: jvmup
fails on `pants.toml` and an rc file, and stops the lookups for another
file (checked with Pants 2.33.2). Pants also checks every config file
after it reads the options, unless `[GLOBAL] verify_config` is false (in
any config file, `[DEFAULT]`, `PANTS_VERIFY_CONFIG` or
`PANTS_GLOBAL_VERIFY_CONFIG`, which wins), and fails on a table that is
not a known scope or an option its scope does not have. A
`verify_config` that is neither true nor false (`7`, `" false "`) stops
the lookups, as Pants fails on it. A JSON, YAML or TOML `@file` boolean
there is the value (`verify_config = "@v.json:check"` with `{"check":
true}` keeps the check on), and a number, list or dict stops the lookups,
as Pants fails on it ("Expected value of type bool"; checked with Pants
2.33.2); so it is for `[GLOBAL] pantsrc`, which also stops the lookups
when it is neither true nor false (`"yes"`, `" false "`).
Which scopes and options exist depends on the Pants version, its backends
and plugins (which may add options to any scope), so jvmup stops the
lookups only at a table name no scope can have: `[pants]`, or one with a
character other than `a-z`, `0-9`, `_` and single dashes between them
(`[Coursier]`, `["coursier.repos"]`, `Coursier.repos = …`; checked with
Pants 2.33.2). Other unknown tables (`[x]`, `x = {}`, `[x.y]`,
`[[GLOBAL.x]]`, `a.b = 1`) and options (`Invalid option 'x' under
[coursier]`) are not checked: the files do not tell which exist. Even
`[coursier]` is an invalid table name when no JVM backend is enabled,
and `[java-infer]` a valid one with the Java backend (checked with Pants
2.33.2), and a plugin can register options in any scope. A byte order mark at the start of a
TOML file is skipped, as in Pants, and a CRLF line break in a multi-line
string is read as a line feed. When jvmup cannot read `[coursier].repos`,
`[coursier].jvm_options` or `[GLOBAL].pantsrc_files` (or `pantsrc`) that
way, or skips them past its limits, every dependency is unchecked
(`jvmup stops: …`): the repositories or proxy it would fall back to
could receive private coordinates. A list option of another shape in a
config file (a string `.add`, an array with a number, an `[[array]]` of
tables, a table with other keys than `add` and `remove`) stops Pants, as its `config.rs` does. When
the winning `[jvm].default_resolve` cannot be read, a `scala_artifact`
without its own `resolve` is unchecked: its Scala version is not known.

## Please

`maven_jar` rules in `BUILD` and `BUILD.plz` files, including a per-rule
`repository=`. The default repository comes from the Java plugin settings in
`.plzconfig`.

## Buck2

`remote_file`, `remote_jar` and `http_file` rules whose URL has the form
`mvn:[server:]group:artifact:type[:classifier]:version`. The server, when
given, is the repository; without one it is `[http] maven_repo` of
`.buckconfig` (default Maven Central). `[http] maven_repo_override`, when
set, replaces both for every rule.

## Kotlin Toolchain (Amper)

Kotlin Toolchain was called JetBrains Amper; the `amper` reader handles both.

* Modules listed in `project.yaml` (globs included) or a single
  `module.yaml`, with applied templates.
* `dependencies`, `test-dependencies` and platform forms such as
  `dependencies@jvm`. Items can be `g:a:v`, `g:a:v: exported`,
  `g:a:v: runtime-only` or a map with `scope`, `bom:` entries, and catalog
  references `$libs.*` resolved from `libs.versions.toml`.
* The `processors` of `settings.kotlin.ksp` and
  `settings.java.annotationProcessing`.
* The toolchain version from the `kotlin` or `amper` wrapper script is
  checked as a build dependency.
* Unchecked: module references (`./path`, `../path`, `//path`), `$kotlin`, `$compose` and other
  toolchain catalogs (their version comes from the toolchain).
* `project.yaml`, `module.yaml` and templates are read as snakeyaml-engine
  3.2 reads YAML, as `bleep.yaml` is ([Bleep](#bleep)). The toolchain
  itself reads them with IntelliJ's YAML parser (checked with Kotlin
  Toolchain 0.15.0), which recovers from syntax errors: it reads files
  that are not valid YAML, such as an unclosed `[`, a list item on a
  key's line (`dependencies: - g:a:v`) or a tab as indentation, and may
  drop or join values to do so (`- g:a:v` with `x: y` on the next line,
  indented under it, reads as the map `x: y` alone). jvmup stops with an
  error on such a file instead of guessing what the toolchain read.

## Bleep

Every project in `bleep.yaml`, with `extends` templates and `cross`
variants merged (one module per `project@cross`). `org::name:v`,
`org:::name:v` and map dependencies (`for3Use213`, `for213Use3`) get the
Scala and platform suffixes bleep would use. `$version` is checked as
`build.bleep:bleep-core_3`, and a project's `scala.version` as the Scala
library. `scala.compilerPlugins` are read, and `platform.jsVersion` and
`platform.nativeVersion` are checked as `scalajs-library` and Scala
Native's `nativelib`. Repositories come from `resolvers`;
`github://`, `artifactregistry://` and `gitlab://` resolvers are searched
at the HTTPS address bleep uses for them. `bleep.yaml` is read as
snakeyaml-engine 3.2, bleep's YAML parser, reads it (explicit keys
`? key`, quoted scalars over lines, a key's `:` on its line and at most
1024 characters after its start). So are tabs: a tab after a `-`, `?` or
`:` indicator, or after the spaces that indent a value, is a blank
(`-\tx` is a list item), but not before a list item or a key; a line of
blanks with a tab is skipped, but not after a block scalar; and a tab
before a line of a plain scalar ends the scalar (`[a`, then a tab and `b]`
on the next line, is not valid YAML). A block list or map that starts on
the `---` line (`--- - x`, `--- a: b`) is not valid YAML either; a flow one
(`--- {a: b}`) is read. Nor is, as snakeyaml-engine reads
YAML, a `...` before the document or with text after it, a line starting
with `---` inside a plain scalar (`a`, then `---x`), a `-` or `?` before
`,` or `]` in a flow collection (`[?]`, `[a: -]`), or a block scalar whose
first lines are blank lines deeper than the next line, unless that line
is at column 0. A flow node `? key` is an explicit key, a block scalar
may start at the column of its key or `-`, and a scalar after an explicit
key that has ended is its value (`? 'a'` then `  b` on the next line,
`? a # c` then `  b`, `? 'a' b`). Anchors, aliases, tags, directives, a
second document and keys that are not scalars are not read.

## JeKa

`jeka.project.deps` sections (`[version]`, `[compile]`, `[runtime]`,
`[test]`), including BOMs (`@pom`) and versions inherited from parent
folders, with `${property}` resolved from `jeka.properties` files.
`jeka.version` is checked as `dev.jeka:jeka-core`, and is the model's
`toolVersion`, with the dependency engine (`jekaEngine`) that decides how
the lookups retry ([JeKa](repositories-and-credentials.md#jeka)).
Repositories come from `jeka.repos.download`. Dependencies declared with `@JkDep` in Java code are
not read.

## bld

The build classes under `src/bld/java` are scanned (not compiled) for
`scope(...).include(dependency(...))`, `module`, `bom` and `local` calls,
`version(...)` and simple string variables, and the `repositories` list of
known constants (`MAVEN_CENTRAL`, `RIFE2_RELEASES`, …). In
`bld-wrapper.properties`, `bld.version` is checked as a build dependency
(`com.uwyn.rife2:bld`, on Maven Central) and each `bld.extension*` as a
plugin. Versions computed in other ways are unchecked.

## Leiningen

`project.clj` is code; only literal data is read: `:dependencies`,
`:managed-dependencies`, `:plugins`, `:profiles`, `:repositories`,
`:plugin-repositories`, `:mirrors` and `:parent-project`. A version bound with a
top-level `(def name "1.0")` and used as `~name` is resolved. Dependencies
without a version are managed; versions computed by code are unchecked.

## Clojure CLI

`deps.edn`: `:deps` and, in `:aliases`, `:extra-deps`, `:override-deps`,
`:replace-deps` and `:deps` (each alias is its own scope). `:mvn/repos`
adds repositories or replaces the defaults by name. Only `:mvn/version`
coordinates are checked.

## Ant

* **Ivy**: `ivy.xml` dependencies (`conf` is the scope), `ivysettings.xml`
  `ibiblio` resolvers, properties from `build.xml` and settings. Ivy dynamic
  revisions (`latest.release`, `1.+`, ranges) are unchecked. Resolvers that
  are not Maven-compatible are reported as warnings. The `<credentials>` of
  the settings, and whether Ivy uses Apache HttpClient (from Ant's lib
  folders and the Ivy `<taskdef>` class path), decide how credentials are
  sent ([Ivy credentials](repositories-and-credentials.md#credentials-in-build-files)).
* **Maven Resolver Ant Tasks**:
  `<dependency coords="g:a:v">` or `groupId`/`artifactId`/`version`
  attributes in `build.xml`, BOMs, `dependencyManagement` and
  `<remoterepo>`.
* **Entities**: `<!ENTITY common SYSTEM "common.xml">` and `&common;` are
  written out, as is an entity with a text. Dependencies from such a file have
  the line of the reference. An entity at a URL gives a warning.
* **Properties**: a `<property>`'s value, and the values of a
  `<property file>` with the file's path, are expanded as Ant expands them,
  when Ant sets the property, and kept: outside targets with the
  properties set before it outside targets, in a target with those set
  when the target runs, so a reference to a property set later stays as
  written (`${name}`, unresolved). The path of a `<property file>` in a
  target is expanded, and the file read, when the target runs, also with
  a property that a target written later but run first sets. The file of
  a `<property file>`, of Ivy's `<settings>` or `<configure>` and of a
  `<dependencies file>` is found against the project's `basedir` (a
  `-Dbasedir` in `ANT_ARGS` or the JVM's options winning over
  `<project basedir>`), also in a
  file imported from another folder. The Ivy settings file is that of the
  first `<settings>` or `<configure>` that runs, else of the first
  written; when it names a property that is not set or does not exist,
  Ivy fails, and jvmup warns and looks up no repository for `ivy.xml`. An inline dependency (Ivy's or
  Maven Resolver's) sees the properties set when its task runs: in a
  target, those of the targets that ran before it in the default run
  (in the run of its own target when the default run does not run it)
  and those set before it in its target; outside targets, those set
  before it there. When Ant runs an Ivy task by default,
  `ivysettings.xml` sees the properties set when the first Ivy task that
  loads the settings runs (a `<settings>` only declares them, the first
  task that uses them loads them; `<configure>` loads them at once), and
  `ivy.xml` those set when the first task that reads it runs (`resolve`,
  `info`, and the tasks that resolve it when no resolve ran before them;
  not a resolve of nested dependencies or of another file),
  not those of a later target or of a target that does not run; what the
  settings set stays Ivy's. Ivy expands such a value again in
  `ivysettings.xml` and `ivy.xml`, and so does jvmup. `-D` options in
  `ANT_ARGS` and the JVM's (`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
  `ANT_OPTS`, `_JAVA_OPTIONS`) are properties too, the first winning over
  every other.

## scala-cli

`//> using dep` (also `deps`, `dependency`, `test.dep`, `compileOnly.dep`)
in `.scala`, `.sc` and `.java` sources, `//> using scala` (default Scala 3),
`//> using platform` and `//> using repository`. As in scala-cli, a
directive counts only on a line of its own before the first code. `toolkit` is expanded, and
the Scala version is checked as the Scala library.
Scala-suffixed names (`org::name:v`, `org:::name:v`, `org::name::v`) are
turned into the artifact scala-cli resolves. The version of the
`scala-cli` that resolves (`--command`, else the one on `PATH`), which
decides how the lookups retry and send coursier's credentials, is read
without running it: the `SCALA_CLI_VERSION` of a launcher script
(`scala-cli.sh`, or `scala-cli.bat` on Windows), or the Homebrew Cellar
folder it resolves to; otherwise
it is unknown and taken as the latest.

## Scripts (JBang, Kotlin, Groovy)

Each script is one module:

* **JBang**: `//DEPS` (several per line, `@pom` for BOMs), `//REPOS` with
  JBang's shorthands, and `@Grab`.
* **Kotlin scripts** (`*.kts`, such as `*.main.kts`; not `*.gradle.kts`): `@file:DependsOn` and
  `@file:Repository`, with the login in its `options`
  ([credentials in build files](repositories-and-credentials.md#credentials-in-build-files)).
* **Groovy Grape**: `@Grab` in all its forms, `@Grapes` and `@GrabResolver`.
  Grape's own repositories come from the Ivy settings Groovy reads, found
  as Groovy 6.0.1 finds them: the file the system property `grape.config`
  names (relative to the scripts' folder; `default`, `relaxed` and a missing
  file mean Groovy's packaged settings), else `grapeConfig.xml` in
  `grape.root`, in `groovy.root`, or in `~/.groovy`. The system properties
  are read from `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `JAVA_OPTS`, which
  the `groovy` launcher passes on, and `_JAVA_OPTIONS`, which the JVM reads
  last, each as `~/.groovy/startup` (on Windows `preinit.bat`, `init.bat`
  and `postinit.bat` in `%USERPROFILE%\.groovy`) leaves it, as for
  [Grape's proxies](repositories-and-credentials.md#proxies); `-D` on the
  command line is not seen. A settings file replaces the packaged settings. Grape asks only
  the resolver named `downloadGrapes`, whatever `defaultResolver` says, so
  jvmup reads the `ibiblio` resolvers of that chain, in order, following
  `<resolver ref>`, `chain` and the first resolver of a `dual` (its module
  descriptors; the second gives only artifacts); resolvers outside it are
  not asked. Ivy's stock settings included from
  `${ivy.default.settings.dir}` bring their own resolvers (Ivy 2.5.3):
  `public` on Maven Central, `shared` and `local` on disk, and the chains
  `main` and `default`. Folders on disk are not searched. A resolver in
  the chain that jvmup cannot read (a `url` resolver, an `ibiblio` without
  the Maven layout) or a reference to a resolver the settings do not
  define makes the module say that Grape may read other repositories.
  Without a `downloadGrapes` resolver Groovy fails to grab, and
  jvmup warns. A grab that `<modules>` sends to another resolver is asked
  of that resolver alone (GrapeIvy makes `downloadGrapes` only the
  default resolver), which jvmup does not follow, so it is unchecked; the
  rules are matched as Ivy matches them (a missing attribute is `*`, the
  default matcher `exactOrRegexp`, rules of other matchers before `exact`
  ones, with Ivy properties expanded), and a pattern jvmup cannot
  evaluate counts as a match; the first rule that matches decides, also
  one that names `downloadGrapes`. The settings' `<property>` and
  `<properties>` follow Ivy: a later value replaces an earlier one unless
  `override="false"`, and `ifset` and `unlessset` are honoured. A rule
  with a property jvmup cannot resolve or be sure of (Ivy also reads
  Java's system properties, so an `ifset` or `unlessset` on a variable
  the settings do not define leaves the value open), or an included
  settings file jvmup cannot read or parse, may send any grab elsewhere,
  so every grab is then unchecked and says why. So is every grab when
  `groovy.grape.impl` (in `JAVA_OPTS`, `JAVA_TOOL_OPTIONS`,
  `JDK_JAVA_OPTIONS` or `_JAVA_OPTIONS`) names an engine other than
  GrapeIvy, or
  `groovy.grape.enable` is not `true`, and no Ivy settings are read. The
  settings' `<credentials>` are used as for
  [Ant's Ivy](repositories-and-credentials.md#credentials-in-build-files), with `${user.home}` and `${user.home.url}` set. With
  the packaged settings, Grape looks in Maven Central. A
  `grape.config=classpath:…` cannot be read and replaces Maven Central
  too, and so may a line of `~/.groovy/startup` that jvmup cannot follow
  (a warning names it), so jvmup asks only the scripts' `@GrabResolver`s, the scripts'
  modules say that Grape may read other repositories, and what is found
  nowhere else is unchecked. Grape reads neither `settings.xml` mirrors nor its
  servers ([mirrors](repositories-and-credentials.md#mirrors)).

Versions with unresolved placeholders, `@Grab` without a version, and URL
or local-file dependencies are unchecked.
