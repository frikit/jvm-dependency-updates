# Changelog

All notable changes are listed here. Versions follow
[semantic versioning](https://semver.org/); until 1.0, minor versions may
change behaviour.

## Unreleased

## 0.64.0 — 2026-12-27

### Security

- Text, Markdown and messages on stderr show line ends, control characters and
  marks that turn the direction of text in names, versions and folders as
  `\n`, `\x1b` or `\u202e`, so that a build file or a repository cannot change
  the terminal or forge a line of the report. In Markdown such a value can no
  longer be a link with another text, an image or an `@` mention, and no value
  can give a command to a GitHub Actions or Azure Pipelines runner (#283).
- For a build tool that does not read `settings.xml` (sbt, Mill, Gradle,
  scala-cli, bleep, Pants, Bazel, Leiningen, Amper, JeKa, bld, Buck2,
  Please), the login of a `settings.xml` server now goes only after the
  repository asks for one, never over plain HTTP to another machine, and only
  to the origins that the settings declare for its ID, if they declare one.
  The error or a warning says when it is held back; set
  `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD` to send a login with the first
  request. Maven, the Clojure CLI, JBang, Kotlin scripts and Ant are as before
  (#291).
- A scala-cli configuration that only a file of the scanned project names
  (`.scala-jvmopts`, `pants.toml`, `.bazelrc`) is no longer read, and the
  report warns: it may hold logins and proxies. One that your own environment
  or home folder names (`SCALA_CLI_CONFIG`, `~/.bazelrc`, `~/.pants.rc`) works
  as before (#292).
- SECURITY.md says that builds read from their files can also decide where
  requests and logins go, so do not check a build you do not trust, whichever
  tool it uses (#292).
- Masked in all output now too: the Basic authentication of a login with a
  password shorter than 6 characters, a password with every reserved character
  percent-encoded or escaped as XML, and a session or credential in the path
  of a repository URL (`/;jsessionid=...`) (#293).

### Added

- Mill: Scala and Kotlin compiler plugins, annotation processors, Kotlin symbol processors
  and `depManagement` are checked, in the scopes `compiler-plugin`, `annotationProcessor`,
  `ksp` and `dependencyManagement`; a dependency without a version that `depManagement` sets is
  reported as managed (#266).
- Mill: `scalaJSVersion` with Scala 2 and `scalaNativeVersion` are checked too, as the
  compiler plugins `scalajs-compiler` and `nscplugin` that Mill adds (#266).
- Mill: `kotlinVersion` is checked, as `kotlin-stdlib`, and so are the BOMs of Spring Boot
  and Quarkus modules (`springBootPlatformVersion`, `quarkusPlatformVersion`) and, from
  Groovy 4.0.26 on, of Groovy modules (`groovyVersion`) (#295).
- Mill: the versions of test frameworks (`munitVersion`, `scalaTestVersion`,
  `jupiterVersion`, `junit4Version` and the others), `groovyVersion`, and `scalaJSVersion`
  with Scala 3 are checked, as the libraries Mill adds for them (#297).
- sbt: `dependencyOverrides` of the projects, their cross builds and the
  meta-build are checked, with the scope `override` (#276).
- Maven: the plugins of `<reporting>` that give a version are checked, those
  of active profiles too, also when jvmup reads the POM files itself (#268).
- Bleep: `scala.compilerPlugins`, `platform.jsVersion` and `platform.nativeVersion` are
  checked. Amper: the `processors` of KSP and Java annotation processing are (#287).

### Changed

- The sbt, Gradle and Mill drop-in files run `jvmup check <build root> <your arguments>`
  from the build root, as the plugins do; `sbt "jvmupUpdates export"` no longer exports:
  run `jvmup export` (#275).
- Mill: a dependency without a version (`mvn"org:name"`) is reported as managed by the
  BOMs of its module, or as unchecked with "no version declared" when it has none (#265).
- Mill: a dependency declared with several classifiers has one row per module and scope
  (#265).
- Mill: a dependency without a version in a module with `bomModuleDeps` is reported as
  managed by that BOM module, no longer as "no version declared" (#295).
- Gradle: `buildscript { dependencies { classpath ... } }` dependencies are
  looked up in the project's `buildscript.repositories`, with their content
  filters, and in the plugin repositories that Gradle adds to them for a
  `plugins {}` block. Where these are not just the plugin repositories, the
  dependencies are listed under `:app (buildscript)`; before, jvmup left the
  dependencies of such a classpath unchecked (#267).
- On Linux and macOS, sbt, Mill, Maven and Gradle run without the terminal:
  what a build asks there, such as a git or ssh password for an sbt
  `ProjectRef`, fails at once; before, sbt, Maven and Gradle builds could
  ask (#286).
- `--model` refuses JSON that is not a model (no `modules`, a `schemaVersion`
  below 1, a jvmup report) with exit code 2; before, it passed as a build
  without dependencies. `--model` next to a directory or `--tool` is refused
  too, also from the build tool plugins, which always pass a directory (#282).
- An `--include` pattern that matches no dependency gives a warning in the
  report (#282).
- With `--format json`, the warnings of the check itself also go to stderr
  (#282).
- Such a server's login no longer replaces a login that the build tool has
  itself: the one in the repository's URL, when the tool sends it, coursier's
  entry, `~/.netrc` for Bazel, sbt's credentials files (#291).
- Maven builds: a repository whose `settings.xml` mirror is `blocked` is reported as
  such and not read, as Maven refuses it. Maven 3.8.1 and later block external `http://`
  repositories that way in their own settings. JBang and the Clojure CLI refuse a mirror
  that is `blocked` in your `settings.xml`, too (#280).
- The release is published with GitHub's own `gh` command instead of a third-party
  action, and only the job that publishes it may write to the repository. A unit
  test now also compares the embedded Mill plugin with its recorded checksum, and CI
  runs jvmup itself from inside sbt, Gradle, Maven and Mill (#290).

### Fixed

- The Mill plugin and drop-in file work with plain `mill jvmupUpdates`: the Mill that
  `jvmup` starts for the same build no longer waits for ever for the lock of the first
  one. Copy the drop-in file again, or reinstall the plugin, to get this (#263).
- The Mill drop-in file fails the command when `jvmup` does, also with
  `--fail-on-updates` and `--strict`; before, Mill always succeeded (#275).
- Mill: one dependency with `.optional()`, `.withConfiguration(...)` or
  `.withDottyCompat(...)` no longer hides the other dependencies of its module, and is
  checked itself; an entry `jvmup` cannot read gives a warning (#264).
- Mill: builds with very many modules no longer make a command line that is too long (#266).
- The Mill plugin runs on every Mill 1.x; before, Mill 1.0.6 could not load it. Reinstall
  it with `mill publishLocal` to get this (#296).
- sbt: jvmup no longer stops with a panic on a Play build whose `build.sbt` starts with a comment or a blank line (#261).
- Gradle `ivy { }` repositories and sbt resolvers with patterns of their own
  are named as not searched, and a dependency that the other repositories
  lack is unchecked; before, it was called missing (#277).
- Gradle: a dependency that a convention plugin in a package folder named
  `build` adds to a configuration of its own is no longer left out (#289).
- Gradle content filters with a class in a class (`[a-c[x-z]]`,
  `[[:alpha:]]`), an octal escape or a back reference leave the
  dependencies they may affect unchecked; before, they were read with
  another meaning (#289).
- sbt 2: jvmup reads the global settings folder that sbt 2 uses,
  `~/.config/sbt/2` or the one `SBT_CONFIG_HOME`, `XDG_CONFIG_HOME` or, on
  Windows, `LOCALAPPDATA` gives; before, it looked in `~/.sbt/2` (#294).
- A cancelled export (Ctrl-C, SIGTERM, a hangup) stops every process that
  sbt, Maven or Gradle started, also the JVM of a wrapper script; before,
  only the script was stopped. On Linux and macOS a Gradle daemon is left,
  also one that the export started: Gradle cancels the build in it (#286).
- Older Gradle versions (seen with 8.5 and 8.7): `releasesOnly()` and
  `snapshotsOnly()` of a repository are read, as with newer ones; before,
  jvmup could offer a snapshot from a releases-only repository, and searched
  a snapshots-only one for releases (#298).
- A release now always wins over a pre-release of itself, for every slot, for
  Latest, with `--pre-release` and in cross-built rows, also for names that
  Maven sorts above the release (`1.0-dev`, `1.0-preview`, `1.0-ea`,
  `1.0-canary`). Before, the order in which a repository listed them could
  decide (#269).
- A `git describe` version such as `1.2.3-4-7c55e0` is no longer offered the
  older `1.2.3` as its release (#269).
- Google API client libraries (`v3-rev20240101-2.0.0`) are compared by the
  revision and the client version, and a `v2-` version is not offered a `v3-`
  one (#270).
- Jenkins plugin versions that end in a commit hash
  (`1429.v7a_1b_efb_a_f7c5`) are compared by their number; before, such rows
  were unchecked with "newer versions use a different qualifier" (#270).
- `v1.2.4` is offered for `1.2.3`: a leading `v` no longer makes a version
  older than every other (#270).
- Text and Markdown show a dependency declared in several scopes as one row
  also when its newest version has moved to other coordinates (#288).
- Every `latest.<status>` and the ranges written `]1.0,2.0[` are dynamic
  versions, reported as unchecked, for every build tool (#288).
- A directory that does not exist, a build tool that is not on `PATH` and a
  `--timeout` without a unit get a short error that says what to do. A wrong
  flag no longer prints the whole usage text (#282).
- Ctrl-C during the lookups stops the check: jvmup says so on stderr, prints no
  report of half the dependencies and exits 2; before, it could exit 0 (#272).
- Ctrl-C, SIGTERM and a hangup end jvmup while it reads a model from stdin
  (#272).
- When a repository redirects to another host that answers 401 or 403, the
  error no longer says that the repository's login was rejected, or that none
  was found: it says that the login was not sent there, and names the host
  (#278).
- A user and password in a repository's URL now go for a Pants or Please
  build, as those tools send them; jvmup left them out (#279).
- For bleep, Amper, bld, Buck2 and JeKa, which do not send them, a model with
  such a URL no longer does either, so a build and its model behave the same,
  and a 401 or 403 says that the tool does not send them (#279).
- A repository that answers 404 for the metadata of an artifact and refuses to list its
  folder (400, 401, 403, 405 or 410) no longer counts as a failed repository: it does
  not have the artifact (#271).
- A `maven-metadata.xml` larger than 64 MiB ends in an error that says so instead of
  filling the memory, and a read that times out says "timed out". Directory listings are
  read up to 16 MiB; a larger one is an error, not a part of its versions (#285).
- POMs, `maven-metadata.xml` and `settings.xml` in ISO-8859-1 or windows-1252 with a
  character outside ASCII are read, also their relocations and passwords (#281).
- `settings.xml` mirrors: `external:http:*` and `mirrorOfLayouts` work as in Maven.
  `nonProxyHosts` is matched as Maven does: its entries are regular expressions, and one
  with a space or a line break beside its `|` names no host (#280).
- Bazel, Pants, Please and Buck2: a rule called in a list comprehension or a conditional
  expression gives a warning instead of nothing, and rules in a plain list are read. A
  list extended with a call such as `select({...})` keeps its known entries (#273).
- Ant: `coords` may be a property that holds the whole coordinate, build files may share
  parts through DTD entities (`&common;`), and a `<dependencies file>` may have lines of
  any length. Coordinates jvmup cannot split give an unchecked row instead of an error
  for the whole build (#274).
- scala-cli: a `//> using` line after the first code, in a block comment or in a string is
  no directive. bld: methods of other objects, such as `jlinkOptions().module(...)`, give
  no row. JeKa: a child base reached again through a link is read once (#287).
- A build file, or a file it names, that is a pipe or a device no longer hangs jvmup, a
  build file of more than 4 MiB no longer fills the memory, and Starlark, Ant, JeKa and
  Amper values that build on each other stop growing. Long continued lines in `.properties` files and Ant builds with
  many targets are read faster (#284).
- Bazel, Pants, Please and Buck2: rules in a list that is assigned to a name are read (#284).
- Windows: `jvmup` reads an sbt build while another sbt runs in the same folder, so the
  sbt plugin and drop-in file work there; before, the export failed with "sbt could not
  create the boot server socket". With sbt 2 this could also happen on Linux and macOS,
  while the other sbt was starting (#299).

## 0.63.3 — 2026-12-27

### Changed

- jvmup is built with Go 1.27.5, a security release (#256).
- The plugins in `plugins/` build with the latest tools: sbt 2.1.4, Mill 1.4.2,
  Gradle 9.9.4 and JUnit 6.1.3, and newer Maven plugins. The Maven plugin still
  runs on Maven 3.9.16 and the sbt plugin on sbt 1.9.9; the tests also cover
  Mill 1.4.2 (#256).

## 0.63.2 — 2026-12-26

### Fixed

- With only one of `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD` set, and a login in
  the repository's URL, jvmup no longer joins that variable with the other half of a
  login in an sbt credentials file, when the tool is not sbt (#253).
- Docs: the example of a failing repository names the number of attempts, as jvmup
  prints it, and the page on Pants says what was not compared with Pants (#254).

## 0.63.1 — 2026-12-26

### Fixed

- A login in an sbt credentials file in `~/.sbt` no longer goes instead of one
  that the build tool reads itself, when the tool is not sbt. An old sbt login gave
  a 401 where the build resolves (#249). It now gives way to:
  - coursier's login for the host (`COURSIER_CREDENTIALS`,
    `credentials.properties`, scala-cli's `repositories.credentials`) with
    scala-cli, Mill, bleep, Pants and Bazel's coursier resolver;
  - the user and password in the repository's URL, for example in a JBang script;
  - a `~/.netrc` entry that Bazel's resolvers read.
- Maven's rc files: a line with very many open blocks is read faster, in 1 s
  instead of 10 for 50,000 of them (#250).
- The docs were compared with the code, and what was found out of date, incomplete
  or contradictory is corrected (what a build tool itself does was not checked
  again): the platforms, what jvmup runs and reads
  (`SECURITY.md`), Gradle credentials set in the build script, an example for
  `COURSIER_CREDENTIALS` that older coursier versions ignored, and Buck2's
  `maven_repo`, among about 60 passages (#251).
- The warning about a build tool on a Java before 17 says that jvmup looks
  versions up with the rules of Java 17, no longer "as if" the tool ran on it: the
  Java version that a POM reads stays the real one (#251).

## 0.63.0 — 2026-12-26

### Security

- Kotlin scripts: comments nest, as in Kotlin. With a commented-out login that
  held a comment itself, jvmup sent that login to the repository, not the real
  one (#245).
- Kotlin scripts: the warning about a password in the `options` of
  `@file:Repository` that starts with `$` and names no set variable no longer
  shows the text, which may be the password itself (#245).

### Added

- Kotlin scripts: `maven_repository_id` in the `options` of `@file:Repository`
  is the ID of the repository's server and mirror in `settings.xml`, as in Kotlin
  2.5.0 (#245).

### Changed

- Kotlin scripts: a repository with a `maven_repository_id` has that ID in jvmup
  too. If you set its login with `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD`, use
  the new ID: `JVMUP_REPO_CORP_...` for `maven_repository_id=corp`, no longer the
  host's (#245).

### Fixed

- Kotlin scripts: a repository whose URL has a blank or a line break before it
  is looked up. jvmup took it for a local folder, without a warning. As in
  Kotlin, no `settings.xml` server is used for a URL with a blank before or after
  it, unless the script gives an ID (#245).
- Kotlin scripts: a warning when jvmup cannot read the URL of a
  `@file:Repository` (#245).
- Maven's rc files: a warning said that a line was in a function when it was in
  the `{ }` group around one written `name(){`, or after it. It now says so. What
  jvmup masks and which files get a warning stay the same (#247).

## 0.62.0 — 2026-12-25

### Security

- Maven's rc files: more places where jvmup may not read a file as the shell
  does get the warning that it cannot mask what the file sets. These gave none
  although a password could show: `function name(){` with an `exit` or `return`
  in it; two functions written `name(){` that start on one line; `name(){` with
  a `{ }` group on that line or `{a,$(b)}` in the function; a call of a function
  that a file read with `source` defines, or that sources a file which defines a
  function named `command` or an alias named `[`; `{name()` in bash; and a
  `$(...)` over several lines, or with a `case`, in a `( )` group (#244).
- Maven's rc files: when a line copies a variable to another (`Q=$P`), jvmup
  masks up to 512 values it may have, not 64 (#244).
- Maven's rc files: jvmup also masks the values in a file that a line it does
  not read as a plain command names with `source`, as it did for `.` (#244).

### Added

- Kotlin scripts: the `username` and `password` in the `options` of
  `@file:Repository` are sent to that repository, as Kotlin 2.5.0 sends them:
  after a 401 and instead of a `settings.xml` server's; a login in the URL
  wins. A value that starts with `$` is read from the environment. When it is
  not set, or Kotlin cannot parse the options, nothing is sent and a warning
  says why (#241).

### Fixed

- Kotlin scripts: the same repository URL declared twice with different
  `options` is searched with each login (#241).
- Kotlin scripts: `"""..."""` strings keep their backslashes, and `$$"..."`
  strings and `${'$'}` are read as Kotlin reads them. In all scripts
  `\uXXXX`, `\r` and `\b` in a string are the characters they stand for (#241).
- Scripts: a comment before the name of an annotation's argument no longer hides
  the argument (#241).
- Test cleanup: a sweep no longer passes over the record of an ended test
  process because another cleanup, or its own process, looks at that record at
  the same moment. The sweep took the look for a claim, so the files that
  the record lists stayed until a later sweep; `TestRemoveAtExitLegacy` failed now and then.
  Tests only, jvmup itself does not change (#243).
- Maven's rc files: no needless warning for a function written
  `function name(){`, for one that holds a `{ }` group on its first line, for two
  functions that start on one line, or for `echo A=$(cmd) for ...` (#244).
- Maven's rc files that source a long file (`nvm.sh`) no longer make a check
  wait for seconds: jvmup keeps what it read while neither the files nor the
  variables they use change (#244).

## 0.61.1 — 2026-12-25

### Security

- Maven's rc files: where jvmup may not read a file as the shell does, it now
  says that it cannot mask what the file sets. These gave no warning although
  a password could show: a call of a function with a name such as `my+f`,
  written after `then`, or defined in a file that is sourced in a block; a
  function written `name(){` that sets a variable, sources a file or exits, and
  may never run; a command after the `)` that ends a function; a block that ends
  without a `;` before the next one's end (`if ...; fi }`); `$(...)` in a
  `( )` group; a function or an alias named as a command jvmup reads itself
  (`command`, `test`). Such files may get a warning they do not need (#238).
- Maven's rc files: a password that a file sourced in a block gives a variable
  is masked too after a line copies it to another (`Q=$P`) (#238).
- Maven's rc files: jvmup reads the lines after a here-string (`<<<"$X"`).
  It took them for a here-document's, so it neither masked a password there nor
  warned (#238).

### Fixed

- Maven's rc files: a function written `f () {`, with a space, that the files
  never call gives no warning (#238).
- `JVMUP_REPO_<ID>_PASSWORD` for a repository without a username is not sent,
  and no longer keeps back the `Authorization` header of the repository's
  `settings.xml` server or build (#240).
- Kotlin scripts: jvmup sends what Kotlin's resolver sends (measured with
  2.5.0). The username and password in the repository's URL, which it left
  out, go after a 401 and win over a `settings.xml` server's, whose
  `<httpHeaders>` do not go; the server is also found by the ID Kotlin gives
  the repository, its URL with `/`, `:` and the like as `_`
  (`https___repo.example_m2_`) (#240).

## 0.61.0 — 2026-12-24

### Security

- Maven's rc files: a password that a file sourced in a condition, a loop, a
  `{ }` group or a function gives a variable is masked where a later line gives
  that variable to Maven (`MAVEN_OPTS=-Drepo.password=$P`). So is one in a file
  sourced as `\command . FILE`. Both lines keep the warning (#236).

### Changed

- Maven 3.9: the username and password in a repository's or mirror's URL win
  over those of its `settings.xml` server, as in Maven, which sends only the
  URL's. jvmup sent the server's, so it could be refused by a repository the
  build reads, and the other way round. With Wagon, and in Maven 3.10, the
  server's win as before. `JVMUP_REPO_<ID>_*` win over both (#233).
- Docs: why Maven 3.9.0 to 3.9.12 and 4.0.0-alpha-3 to rc-5 send some requests
  with `?` for a non-ASCII character of a password, so that a build can fail
  where jvmup finds versions, and what avoids it (#234).

### Fixed

- Maven, the Clojure CLI and JBang: a `settings.xml` server with
  `<httpHeaders>` and no username, next to a URL with a username and
  password: both go, as with the tools. jvmup sent only the headers, and the
  Clojure CLI's only the URL's (#233).
- A server's `Authorization` header goes alone also when the URL has a
  username and password, and an error then names the server, not the URL
  (#233).
- Maven 4.0.0-alpha-3 to alpha-8: jvmup reads `credentialEncoding` and, from
  alpha-5, `preemptiveAuth` under their Maven 3.9 names, and waits for a 401
  before it sends credentials, as they do. Maven 3.9.0 has no
  `preemptiveAuth`, and jvmup ignores it there (#233).
- Maven's rc files: jvmup reads at most 64 files that they source, and at most
  1 MiB of files it read before. A file that sources itself was read up to 272 times, which took 42 s for
  one of 256 KiB. A line that names one more file gets the warning that jvmup
  cannot mask what it sets (#236).
- Maven's rc files: no more warning that jvmup cannot mask what a sourced file
  sets when only a function that is never called sets `HOME`, or when its name
  stands as text in an earlier line (`true F=.s`) (#236).

## 0.60.0 — 2026-12-24

### Security

- Maven's rc files: when a line sources a file whose name the shell reads
  before an assignment on that line (`F=.a . "$HOME/$F"`), and jvmup does not
  know that name, a password in the file could reach jvmup's output unmasked
  and without a warning. The line now gets the warning (#232).
- Maven's rc files: a password in a file that a line sources as `\. FILE` (as
  nvm's installer writes it), after a test with `-s`, or with a redirection is
  masked. So is one in a file sourced in a condition, a loop, a `{ }` group or
  a function, or before other commands; such a line keeps the warning that
  jvmup cannot mask everything it may set, as does one whose file name an
  earlier line may have changed (#232).

### Changed

- Maven's rc files: what a file sets that is sourced as `\. FILE`, after a test
  with `-s`, or with its output sent to `/dev/null` counts for the lookups, as
  after `. FILE` (#232).

### Fixed

- Maven 4.0.0-alpha-9 to rc-7 (the native transport) with
  `aether.transport.http.preemptiveAuth=true`: a non-ASCII character of a
  username or password goes as `?`, whatever `credentialEncoding` says, as
  Maven sends it. jvmup sent the character and found versions where Maven is
  refused (#230).
- Maven 4.0.0-alpha-3 to rc-6 with the native transport (the default but in
  alpha-9 to rc-5): the username and password in a repository's or mirror's
  URL win over those of its `settings.xml` server, whose `<httpHeaders>`
  still go, as in Maven. From rc-7 on, and in Maven 3.10, the server's win.
  `JVMUP_REPO_<ID>_*` win over both (#230).

## 0.59.0 — 2026-12-24

### Security

- Maven's rc files: a password in `MAVEN_OPTS` or `MAVEN_ARGS` could reach
  jvmup's output unmasked and without a warning when the file set it in a way
  jvmup did not notice: a line that goes on on the next one, `export` behind
  an assignment or a redirection, `declare -n`, an alias, `${!N:=...}`, a
  `trap`, another `IFS` and the like. Such a line now gets the warning, in
  `jvmup export` too (#223).
- `: ${MAVEN_OPTS[0]:=-Drepo.password=...}` in Maven's rc files: the password
  is masked (#223).
- Maven's rc files: the password in a file that a line loads after other
  commands (`[ -n "$X" ] && . ~/.secrets`) is masked (#223).
- Maven: when `mvn -v` names no version, the warnings that jvmup cannot mask a
  password are given too, and a value that the `eval` of Maven 4.0.0-rc-5
  would give is masked (#223).
- Maven's rc files: a password they give Maven in another variable than
  `MAVEN_OPTS` and the like is masked in Maven's output, as one of your own
  environment is: `export REPO_PASSWORD=...`, or a `-D` option in
  `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS` or `_JAVA_OPTIONS`. When jvmup cannot
  read the value (`export REPO_PASSWORD=$(pass x)`), it warns that it cannot
  mask it (#227).

### Changed

- Maven 4 (4.0.0-rc-6 and later, its native transport): the userinfo of a
  redirect's `Location` is sent as in Maven 3.10: once it was accepted, at
  once with later redirects of that repository to that host (#221).
- Maven 3.9: with `JVMUP_REPO_<ID>_*` or a user and password in the
  repository's URL, once a `Location`'s userinfo was
  accepted at the repository's own scheme, host and port, it is sent at once
  with later such redirects, as with a `settings.xml` server's credentials
  (#221).
- A build whose sbt, Gradle, Mill or JeKa runs on a Java before 17 gets a
  project warning too, as a Maven build does: the build is read, and its
  versions are looked up as if the tool ran on Java 17. `jvmup export` now
  gives the warning, for Maven too, and writes it into the model, so
  `jvmup check --model` shows it, once, and never judges a model by the JDK
  of the machine it runs on. Its text now ends "and looks versions up as if
  Maven ran on Java 17" (before: "and checked the build as if ...") (#222).
- The Maven plugin is compiled for Java 17 (before: 11), so it needs Maven to
  run on Java 17 or later (#222).
- The release workflow's Homebrew check passes when a later release is already
  in the tap, instead of failing because its job waited too long for a runner
  (#225).
- Docs: the proxy rules of Leiningen and of `Proxy-Authorization` are split
  into one item per rule, and `docs/architecture.md` names the statuses that
  count as "not found" with rules_jvm_external 7.1 and later (#225).
- Maven's rc files: `export "NAME=value"` and a line that goes on on the next
  one (`\` at its end, or open quotes) are read as the shell reads them;
  jvmup warned about them before (#223).
- The warning about a line of an rc file that may set any variable (`eval`, a
  file jvmup does not read) says that it may also be a variable of another
  name than `MAVEN_OPTS` (#227).
- Maven 4 (4.0.0-rc-6 and later, and the native transport of 4.0.0-alpha-9
  to rc-5): the username and password of a `settings.xml` server or of the
  repository's URL wait for a 401 that asks for Basic authentication, as in
  Maven 4 and as jvmup did for Maven 3.9 and 3.10. A repository that answers
  404 or 403 without them, or whose 401 also offers Digest, no longer gets
  them: Maven finds nothing there either, and the report says so. With
  `aether.transport.http.preemptiveAuth=true` they go with the first
  request, and so do `JVMUP_REPO_<ID>_*` (#226).

### Fixed

- Redirects within the repository's own scheme, host and port: when the
  target answers the repository's credentials with a 401, the userinfo of
  the redirect's `Location` now answers it for Gradle, Leiningen, the
  Clojure CLI, JBang and Kotlin scripts and Maven 4 (4.0.0-rc-6 and later)
  too, and for the user
  and password of the repository's URL and `JVMUP_REPO_<ID>_*` with any of
  these tools and Maven 3. jvmup reported the 401 (#221).
- Maven 3.8, and 3.9 over Wagon, with `usePreemptive`: such a redirect gets
  its `Location`'s userinfo at once in place of the server's credentials, as
  from Maven (#221).
- Gradle: the userinfo of an earlier redirect's `Location` no longer answers
  the repository's own 401 in place of the user and password of the
  repository's URL (#221).
- Tools over Apache HttpClient (Maven, Gradle, Leiningen, the Clojure CLI and
  others): the redirects before and after an answered 401 count together
  against the tool's limit, and a circular redirect is found across the 401,
  as in the tool. jvmup counted from zero again and could follow more
  redirects than the build (#221).
- Maven 3.9: a 401 to a `Location`'s userinfo that was sent at once no longer
  makes the next lookup wait for a 401 there again (#221).
- The hint for a Gradle, sbt or Maven that is too old for the JDK it runs on
  no longer advises a JDK older than 17, which jvmup does not support: it
  names JDK 17 or later, or says to update the tool (#222).
- Maven's rc files: a variable exported empty counts as set for
  `${NAME=word}`, as in the shell (#223).
- Maven: when an rc file names the settings (`-s`) and `MAVEN_ARGS` is not
  set, it is not set for the Maven that jvmup runs either, so
  `${MAVEN_ARGS+x}` in the file does what it does in your own Maven (#223).
- `jvmup export` no longer masks a user name known without a password, when it
  is an ordinary word such as `jenkins`, in the IDs, URLs and content filters
  of repositories, so `jvmup check --model` finds them (#223).
- Maven's rc files: `command -v java` and `command -V java` no longer give a
  warning (#227).
- `jvmup export` no longer masks a user name known without a password, when it
  is an ordinary word such as `jenkins`, in the model's `root` and source
  files, so `jvmup check --model` finds the project's `.mvn/maven.config` and
  the settings it names (#227).
- `jvmup export` no longer masks a user name known without a password, when it
  is an ordinary word such as `jenkins`, in the coordinates of cross builds,
  nor in a `root` or a source file whose path has an `@` elsewhere, as
  Jenkins' `app@2` for a parallel build (#229).
- Maven 4 from rc-7 and JBang: when a repository that asked for nothing
  redirects within its own scheme, host and port and gets a 401 there, the
  `settings.xml` server's credentials answer it, not the userinfo of the
  redirect's `Location` (#226).
- Maven 4.0.0-alpha-9 to rc-5 with the native transport: that userinfo is
  sent as in Maven 3.9, also after a 401 to the repository's own credentials
  (#226).
- Gradle with a user and password in the repository's URL: they answer a 401
  at the repository's own scheme, host and port after a redirect without
  userinfo, not the userinfo of an earlier lookup's `Location` (#226).

## 0.58.0 — 2026-12-23

### Security

- YAML files of bleep and the Kotlin Toolchain: an error about a file names
  the line and the problem and never repeats the text of the line. A value
  such as `password: > S3cretPw`, which is no valid block scalar, was
  printed whole (`bad block scalar header > S3cretPw`) (#210).
- Maven: a password that an rc file sets through a default assignment
  (`: ${MAVEN_OPTS:=-Drepo.password=...}`, `: "${MAVEN_OPTS=...}"`) is now
  masked. jvmup reads such a line as the shell does, for `MAVEN_OPTS` and for
  any other variable, also in Ant's and Groovy's rc files. In a line it does
  not read as a whole (a condition, another command), it masks the values it
  can read in the `${NAME:=word}` (#216).
- Maven: an rc-file line that sets a launcher variable through `printf -v`, or
  through a name jvmup does not read (`export $N=...`,
  `export "MAVEN_OPTS=..."`, `export $(cat .env)`, and the same with
  `readonly`, `declare`, `typeset`, `local` and `read`), now gets the warning
  that jvmup cannot mask a password in it, in `jvmup check` and
  `jvmup export` (#216).
- Maven: with only `-s` or `-gs` in `MAVEN_ARGS`, the Maven that jvmup runs no
  longer takes the default an rc file gives the variable
  (`: ${MAVEN_ARGS:=...}`), which the user's own Maven does not take. A
  password in it was shown (#216).

### Changed

- jvmup supports build tools that run on Java 17, 21 and 25, and the rules
  for older Java are gone. A build whose Maven runs on an older Java is
  still checked, as if Maven ran on Java 17, and a project warning says so:
  the options of `JDK_JAVA_OPTIONS`, which Java 8 ignores, then count too
  (#203).
- YAML files of bleep and the Kotlin Toolchain: the errors `duplicate key`
  and `unknown escape` no longer show the key or the escaped character, which
  may be a part of a password; the line number tells where it is (#210).
- Maven: an rc file that sets a variable through `printf -v` or a name jvmup
  does not read (`export $N=...`) outside a function counts as one whose
  effect jvmup cannot tell, as one with `read` or `eval` does: for Maven 3.10
  and later jvmup takes `maven.repository.credentialScope=strict` (#216).

### Fixed

- Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`):
  after a `305 Use Proxy` to a request that went through a configured HTTP
  proxy, the named host gets the same request line, with the whole URL, as
  from the JDK. jvmup sent the path only (#211).
- Maven 3.8, 3.9 and 3.10: a repository that asks for its `settings.xml`
  credentials and then redirects to a `Location` with userinfo is read as
  Maven reads it. When the target on the same scheme, host and port
  answers those credentials with a 401, or the target is on another host
  or port, that `Location`'s userinfo answers the 401; in Maven 3.9 later
  lookups send it at once. jvmup sent nothing more and reported the 401.
  The second case holds for the other tools over Apache HttpClient that
  wait for the 401 too. The repository's own credentials still go only to
  its own scheme, host and port (#187).
- Maven 3.10: when a repository that asks for nothing redirects to its own
  host and port and gets a 401 there, the `settings.xml` credentials
  answer it, as in Maven 3.10, and not the `Location`'s userinfo, as in
  Maven 3.8 and 3.9 (#187).
- Maven wrapper: on macOS and Linux, the warning about a distribution
  folder that cannot be listed names the folder it is in also when the
  query of `distributionUrl` holds a backslash (#187).
- Docs: corrected stale or wrong passages on proxy credentials, Bazel's proxy
  variables, repeated requests after a realm challenge, the model's `stop`
  field, Ivy proxies over https, Maven 4's property order, bld detection and
  the release jobs; example hosts are `example.com` ones (#198).
- Docs: long paragraphs, bullets and table cells are split into lists and
  subsections (#198).
- A user name without a password (a `settings.xml` server with an empty
  `<password>`, a `~/.netrc` `login` alone) no longer masks a part of
  dependency coordinates and versions in the report and in the model
  `jvmup export` prints: with the user `jenkins`,
  `io.jenkins.plugins:workflow-api` was shown as
  `io.***.plugins:workflow-api`. This holds for a user name that is an
  ordinary word (lower-case letters, in parts joined by `.`, `-` or `_`). One
  with a digit or an upper-case letter may be a token and stays masked there.
  In URLs, messages, the build tool's output, module names and repository
  names the user is masked as before (#213).
- Bazel: a proxy port written as a hexadecimal number with `#`
  (`http://u:p@proxy.example:#BEEF`) is no longer refused as a part of the
  password (#216).

## 0.57.0 — 2026-12-23

### Added

- JeKa: the model records the JeKa version (`toolVersion`, from
  `jeka.version`) and the dependency engine (`jekaEngine`: `ivy` or
  `native`), and the lookups are retried as that JeKa does. Apache Ivy (the
  default of 0.11.73 and 0.11.74) asks once, and the native engine of these
  versions makes 3 attempts. 0.11.75 and later make 5 for a failure or a
  5xx and 8 for a 429, waiting 0.5 s and then twice as long each time, or
  longer when `Retry-After` asks for it, within jvmup's own 15 s of
  waiting. From 0.11.76, once a request's 429s used up its attempts, a 429
  from that host is not asked again in the run until the host answers 200,
  404 or 410 (#139, #153, #167, #181).
- JeKa: jvmup now reads the `conf/net.properties` of the JDK the `jeka`
  launcher runs JeKa on (`JEKA_JDK_HOME`, `JAVA_HOME`, `jeka.jdk.<version>`
  or JeKa's cached JDK), below the JVM options. Its
  `jdk.httpclient.redirects.retrylimit`, `jdk.httpclient.disableRetryConnect`
  and proxy settings now apply to the lookups, as they do in JeKa (#181).

### Changed

- Maven 3.9 and later: jvmup picks the transport by maven-resolver's
  priorities, as Maven does. It reads `-Daether.priority.<factory>` under
  the class name, the simple name or the simple name without `Factory`, and
  `aether.priority.implicit`. `maven.resolver.transport` raises one
  transport to the top, `NaN` turns one off, and ties go by registration
  order. In Maven 4, `maven.resolver.transport=apache` and `jdk` are
  accepted, and when Wagon comes first but cannot load, jvmup reads with
  the next transport (the JDK one in 4.0.0-rc-5, the native one in rc-6 and
  later) instead of sending nothing (#125).
- Maven 4's JDK transport (4.0.0-alpha-9 to rc-5): the server's credentials
  go only after a 401 that asks for Basic, in ISO-8859-1 or the UTF-8 the
  challenge asks for, whatever `credentialEncoding` says;
  `JVMUP_REPO_<ID>_*` still go with the first request. The user and
  password in a repository URL are never sent. Headers are sent as the
  JDK's HttpClient sends them. A repository with no `settings.xml` proxy
  goes through the JVM's `http(s).proxyHost`, even without
  `useSystemProperties`, and never through `socksProxyHost` (#125, #139,
  #181).
- rules_jvm_external 6.1 to 7.0 (the maven resolver): a retry option for
  one repository is read under the repository's URL as the build writes
  it, which is how the resolver names it; the default Maven Central is
  `https://repo1.maven.org/maven2`, without a trailing slash (#125, #139).
- Maven 4's JDK transport (4.0.0-alpha-9 to rc-5) follows no redirect from
  `https` to `http`, and at most 4 of a request, and then reports the 3xx,
  as the JDK's HttpClient does. Answers to a 401 or a 407 and requests sent
  again count against the same limit of 5 attempts, which
  `jdk.httpclient.redirects.retrylimit`, a system property or in the JDK's
  `conf/net.properties`, changes (#139, #153).
- JDK HttpClient (Maven 4's JDK transport, rules_jvm_external's maven
  resolver from 7.1, JeKa): a refused connection is tried 4 times, not 2,
  as the JDK connects once more on each connection.
  `jdk.httpclient.disableRetryConnect`, empty or `true`, turns off the
  further tries; jvmup reads it from the JVM's options,
  `.mvn/maven.config`, `MAVEN_ARGS` and the JDK's `conf/net.properties`.
  Once a host used up a request's retries, a refused connection there is
  not tried again at all (#125, #139).
- Maven 4.0.0-rc-5: a repository whose URL has a query or a fragment is
  read with the next transport (normally the native one), as Maven does,
  because the JDK transport refuses such a URL. Retries, credentials and
  proxies follow that transport, and the query is left out, also when it
  held only credential parameters (#139, #153).
- Redirects: jvmup follows as many redirects as each tool. Wagon and Maven
  3.9.0 to 3.9.9 follow 50. The native transport from resolver 1.9.23
  (Maven 3.9.10 and later, 3.10 and 4) follows 5, or
  `aether.connector.http.maxRedirects` /
  `aether.transport.apache.maxRedirects`, a value of 0 or less meaning 50.
  Gradle follows 10 (#153).
- Maven 3.9 takes no resolver option from a settings profile that is active
  by default. A profile that a property activates gives no resolver option
  on any Maven (#153).
- Maven Wagon (Maven before 3.9, and `maven.resolver.transport=wagon`)
  sends Basic authentication only after the 401 of each file, as Wagon
  does. A server's `<httpConfiguration>` `usePreemptive` is followed as
  Wagon merges `<all>` and `<get>`: it counts only when just one of them is
  present. A username without a password is not sent. `JVMUP_REPO_<ID>_*`
  still go with the first request (#167).
- Credentials that wait for a 401 (Maven, Gradle, Leiningen, the Clojure
  CLI, JBang, Kotlin scripts, `~/.netrc` for Bazel's resolvers): when the
  repository answers the request without them with a 403, the error says
  the credentials were not sent and why, not "no credentials found". A 404
  stays "not found", as for the tool, with a warning when the repository
  answered no such request with a file (#167).
- Maven's native transport follows redirects as its resolver options say:
  `aether.connector.http.followRedirects` (3.9.10 and later 3.9),
  `aether.transport.apache.followRedirects` (3.10 and 4),
  `aether.transport.http.redirectMode` (`NONE`, `SAME_AUTHORITY` or `ANY`,
  from 3.10.1; `SAME_AUTHORITY` compares the userinfo the repository URL
  was written with) and `followInsecureRedirect(s)`. From Maven 3.10.0 and
  4.0.0-rc-7, a redirect from `https` to `http` is refused unless that
  option is `true`. An unknown `redirectMode` makes the lookup send
  nothing, as Maven reads no repository with it (#167).
- JeKa's native engine and rules_jvm_external's maven resolver (7.1 and
  later) follow 4 redirects, as the JDK's `HttpClient` does, or one less
  than `jdk.httpclient.redirects.retrylimit`. JeKa does not follow a
  redirect from `https` to `http`. Leiningen, the Clojure CLI, JBang,
  Kotlin scripts and the Maven Resolver Ant Tasks follow 5 redirects, the
  default of the maven-resolver they bundle (#167).
- rules_jvm_external's maven resolver (7.1 and later): an answer it does
  not ask again, other than a 2xx (a 403, a 429, the last 3xx of a
  redirect chain), is now taken as "not found" and jvmup moves on to the
  next repository, as the resolver does. A 401 counts only when it asks
  for Basic authentication and `~/.netrc` has no entry for the host, or
  when it asks for no Basic authentication at all. A 401 without
  `WWW-Authenticate`, or one that rejects the `~/.netrc` credentials,
  stays a failure. A warning names the repository and the status, once
  each. This applies only when jvmup reads the build and knows its
  rules_jvm_external version: with `jvmup check --model` the status stays
  a failure. A 5xx and a refused connection are still reported as
  failures (#181).
- JBang scripts: jvmup no longer follows a redirect from `https` to `http`
  for their repositories, as JBang does not. Kotlin scripts still follow it
  (#181).

### Fixed

- Maven: Wagon's retry handler, status strategy and `nonRetryableClasses`
  are looked up on Maven's own class path (`bin/m2.conf`: `lib`, `lib/ext`,
  and `~/.m2/ext` in Maven 4), that of the wrapper's Maven with `mvnw`. A
  class that is not there breaks Wagon, as it does for Maven (#125, #139).
- Maven 4's JDK transport: a configured `Authorization` header is no longer
  sent next to a password, as the JDK drops it. A `settings.xml` proxy gets
  no Basic credentials on an https tunnel unless
  `jdk.http.auth.tunneling.disabledSchemes` allows it, and its credentials
  follow the charset of the 407 (#125).
- Maven: `jvmup check --model` for a model saved without its build root now
  reads `maven.repository.credentialScope` from the environment too
  (`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `MAVEN_OPTS`, `_JAVA_OPTIONS`
  and `MAVEN_ARGS`) (#125).
- Maven Wagon: a handler or strategy class is checked from its class file
  (public, concrete, a public no-argument constructor, the right
  interface), and `nonRetryableClasses` against the JDK's `lib/modules`. A
  class Maven cannot use, or a file that is no class file, now makes jvmup
  read with the native transport, as Maven 3.9 and 3.10 do (#139, #153).
- Maven 3.10, and Maven 4 from rc-6, read a repository whose URL has a
  query or a fragment with Wagon, as their native transport refuses such a
  URL. The query now goes before the path, an empty query (`m2?`) included.
  After a fragment, the repository URL itself is asked. The proxies,
  credentials, encodings and `<httpConfiguration>` headers of Wagon apply.
  When Wagon cannot load, the repository is not read (#153, #167).
- Connections are not reused between repositories of one host that take
  different SOCKS routes (#153).
- Maven wrapper: of several cached copies of one distribution, jvmup takes
  the folder the running wrapper unpacks to, named by the hash of
  `distributionUrl` after `MVNW_REPOURL`, also for `mvnw.cmd` (its own hash
  first) and the older io.takari JAR. A URL with a query is looked up under
  the file name of its path, and the script-only `mvnw` names a `.tar.gz`
  URL's folder `apache-maven-x-bin.tar`. `maven-wrapper.jar`'s
  `distributionBase` (`PROJECT` or `MAVEN_USER_HOME`), `distributionPath`,
  `maven.user.home` (JVM options, `MAVEN_CONFIG`, `maven.properties`) and
  the JVM's `user.home` are read; `PROJECT` and an empty or relative
  `MAVEN_USER_HOME` are under the folder Maven runs in. If no folder has
  the name, the first in name order is taken (#153, #167, #181).
- JeKa: proxies and `jdk.httpclient.disableRetryConnect` are read from
  `JDK_JAVA_OPTIONS`, and from `JEKA_OPTS` as one argument. The native
  engine takes a SOCKS proxy as none, as the JDK's `HttpClient` does
  (#153).
- JeKa: an HTTP 410 is taken as "not found", as JeKa does, not as an error
  (#153).
- JeKa: the `-D` options of `jeka.cmd._append` now reach the proxies, the
  retries and the redirect limit, as they reach JeKa's own `HttpClient`
  (#167).
- Warnings that come up while jvmup reads POMs for relocations and Maven
  requirements are now in the report. Before, they could be read too
  early and missed (#181).

## 0.56.0 — 2026-12-23

### Security

- Proxy credentials are no longer sent, or sent again in UTF-8, because
  another request met a proxy that asked for UTF-8 meanwhile: each request
  answers its own 407 (#127).
- Bazel: when `http_proxy` or `https_proxy` has a `/` in its password,
  rules_jvm_external takes what stands before it for the proxy's port. When
  that is a number, also a hexadecimal one (`0x…`, `#…`), jvmup no longer
  shows it, whatever setting names the proxy's host: it sends no request
  through that proxy, and the message names the setting only. A number that
  is also the port written after the `@` is that port, and is used (#158).
- Password-like values of a `-D` or `--define` in `.mvn/maven.config` whose
  `name=value` is the next argument are masked in the build tool's output
  too, as each Maven version splits the file (#155).

### Added

- Proxy settings are also read from `_JAVA_OPTIONS` for Maven, Gradle,
  sbt, Mill, Ant and Groovy Grape, and from `JDK_JAVA_OPTIONS` for Gradle
  and sbt, in the JVM's order: `JDK_JAVA_OPTIONS` before the tool's own
  options, `_JAVA_OPTIONS` after them, so it wins; Gradle's
  `org.gradle.jvmargs` and `systemProp.*` and Maven's `.mvn/maven.config`
  and `MAVEN_ARGS` still win over it (checked with JDK 21 and 25, Maven
  3.10.3, Gradle 9.9.4 and Mill 1.4.1). For Maven both variables also
  count for `settings.security`, `maven.repository.credentialScope`, the
  resolver's transport options, and the system properties the POM reader
  expands, such as `user.home` for the local repository (#142).
- The `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS` and `_JAVA_OPTIONS` that the
  files Ant's and Groovy's launchers source (`~/.antrc`, `~/.groovy/startup`
  and the others) export are read too, and on Windows Groovy's
  `preinit.bat`, `init.bat` and `postinit.bat` (checked with Ant 1.10.15
  and Groovy 6.0.1; not run on Windows) (#142).
- In a Maven build, `${java.version}`, `${maven.version}`, `${os.name}`,
  `${os.arch}` and the other system properties Maven 3.10 and 4 fill in a
  dependency's POM (`java.version`, `java.home`, `os.version`,
  `maven.home`, the separators, `revision`, `changelist`, `sha1`) are now
  resolved in relocations, `<prerequisites><maven>` and the Scala library
  version. Values come from `mvn -v` (or the wrapper's version and
  `JAVA_HOME`) and from `-D` options of those names in `JAVA_TOOL_OPTIONS`,
  `JDK_JAVA_OPTIONS`, `.mvn/jvm.config`, `MAVEN_OPTS`, `_JAVA_OPTIONS`,
  `.mvn/maven.config` and `MAVEN_ARGS`, a later one winning.
  Environment variables and other properties stay unresolved, so a POM
  cannot put a secret into the report (#126).
- `${project.parent.groupId}` and `${project.parent.artifactId}` (also with
  `pom.` or no prefix) are now resolved in those POM values (#126).
- In a Maven build, `${java.vendor}`, `${java.specification.version}`,
  `${java.vm.specification.version}` and `${java.class.version}` are now
  resolved in a dependency's POM, from the vendor `mvn -v` prints and the
  Java version Maven runs on (#141).
- In a Maven build, `${project.packaging}`, `${pom.packaging}` and
  `${packaging}` are now resolved in a dependency's POM (`jar` when none is
  declared) (#141).
- The properties of a dependency POM's `<profiles>` now count when the build
  tool activates the profile: Maven by `activeByDefault`, JDK, OS and
  property (with Maven 4 also the POM's own properties), coursier by
  `activeByDefault` and the POM's properties, Gradle by `activeByDefault`
  and a `!` property; sbt's Ivy applies none. A placeholder that an
  undecided profile could set stays unresolved (#155).
- In a Maven build, `${java.runtime.version}`, `${java.vm.version}` and
  `${java.vendor.version}` are now resolved in a dependency's POM, from the
  `release` file of the JDK Maven runs on (#155).

### Changed

- Ant: on Unix `ANT_OPTS` is split as the shell splits it for the
  launcher's `eval` (quotes and backslashes) (checked with Ant 1.10.15 on
  JDK 21) (#127).
- Groovy Grape: the proxy user and password (`-Dhttp.proxyUser` and the
  like) and `-Dhttp.auth.preference` of `JDK_JAVA_OPTIONS` and `JAVA_OPTS`
  are used for Grape's repositories (checked with Groovy 6.0.1 on JDK 21)
  (#127).
- JBang and Kotlin scripts: their repositories go through the
  `settings.xml` proxies of `~/.m2/settings.xml`, as JBang 0.145.0 and
  Kotlin 2.5.0 do (the credentials after the proxy's first 407, an `http`
  proxy for `https` repositories too, in ISO-8859-1), no longer through the
  `-Dhttp(s).proxyHost` of `JAVA_TOOL_OPTIONS`, which neither uses (#142).
- The Clojure CLI's repositories go through the `settings.xml` proxies of
  `~/.m2/settings.xml`, as JBang's do (the credentials after the proxy's
  first 407, an `http` proxy for `https` repositories too, in ISO-8859-1),
  no longer through the JVM's `-Dhttp(s).proxyHost`, which it ignores.
  Leiningen's repositories no longer go through `settings.xml` proxies or
  the JVM's `-Dhttp(s).proxyHost` either: it takes its HTTP proxy only
  from `http_proxy`. Both keep the JVM's SOCKS proxy, now read also from
  `JDK_JAVA_OPTIONS`, their scripts' `LEIN_JVM_OPTS` and `CLJ_JVM_OPTS`, and
  `_JAVA_OPTIONS` (checked with the Clojure CLI 1.12.8.1686 and Leiningen
  2.13.1) (#158).
- sbt: whether `JAVA_TOOL_OPTIONS` and `JDK_JAVA_OPTIONS` win over
  `SBT_OPTS` now follows the version of the `sbt` runner on `PATH` (`sbt.bat`
  on Windows), read from its `init_sbt_version` line and through a
  wrapper such as Homebrew's: `JAVA_TOOL_OPTIONS` from 1.9.7,
  `JDK_JAVA_OPTIONS` from 1.12.0, neither before 1.9.7; the latest when
  the version cannot be read. The order of the files follows the runner
  too: `.jvmopts` after `JAVA_OPTS`, the global `sbtopts` after
  `.sbtopts`, then `SBT_OPTS`; with `sbt.bat`, only the first of
  `.sbtopts`, `SBT_OPTS` and `conf/sbtconfig.txt`. The system properties
  an sbt build reads before jvmup's plugin runs are masked in the same
  order, so a value from `JAVA_TOOL_OPTIONS` that wins over `SBT_OPTS` is
  masked (#158).
- `_JAVA_OPTIONS`, which the JVM reads after its command line, now wins
  for bld, JeKa, Groovy Grape's settings (`grape.root`, `ivy.*`), the
  values sbt and Gradle builds read (such as `sbt.ivy.home` and
  `maven.repo.local`), and Bazel: rules_jvm_external's coursier (also
  through `--repo_env`) and the pin of its maven and gradle resolvers.
  For Gradle builds, `org.gradle.jvmargs` and `systemProp.*` still win
  over it, as Gradle sets them once it runs (#158).
- Leiningen builds now use `http_proxy` the way Leiningen 2.13.1 reads it.
  `HTTPS_PROXY`, `https_proxy` and `HTTP_PROXY` are no longer used for
  them. The user and password are sent as written: they are not
  percent-decoded, they are split at each `:`, and they go in ISO-8859-1
  only in answer to a 407, again on each new connection. A value with no
  port uses port 80. Hosts in `http_no_proxy` or `no_proxy` go direct,
  matched as Leiningen matches them. A value that stops Leiningen (an
  `http_proxy` that is no URL, a host entry that is no regular expression)
  fails every lookup with the reason, and a proxy Leiningen cannot connect
  to fails the lookups through it, with an error that leaves out a value
  that may hold a password. An ignored `HTTPS_PROXY` is named in
  connection errors (#173).
- In a scripts build, JBang's repositories now take the SOCKS proxy of
  `JBANG_JAVA_OPTIONS`, and Kotlin scripts' repositories that of
  `JAVA_OPTS`. Each variable applies to its own runner's repositories only.
  The model marks these repositories with the new `client` values `jbang`
  and `kotlin-script` (#173).
- sbt, Mill, scala-cli, Bleep, Pants, Bazel's coursier resolver and Gradle
  builds now resolve POM placeholders by their own tool's rules: the POM's
  own coordinates win over a property of the same name (`${version}` is the
  version), `${pom.parent.*}` and the bare `${packaging}` stay unresolved,
  and Gradle fills `${parent.version}` with the POM's own version when it
  has no parent (#141).
- With Maven 3.8.5 and 3.8.6, a `-D` option of `.mvn/maven.config` now wins
  over a dependency POM's property of the same name, as those versions do
  (MNG-7563); with Maven before 3.10, a `-D` option named like `version`
  (also in `JDK_JAVA_OPTIONS` or `_JAVA_OPTIONS`) leaves `${version}`
  unresolved instead of showing the POM's own (#141).
- Maven 4's `mvn` ignores `MAVEN_BASEDIR`, so jvmup does too with Maven 4;
  with Maven 3 one set in `~/.mavenrc` also names the folder whose `.mvn`
  is read. On Windows a `.mvn` of any kind marks that folder, as in
  `mvn.cmd` (checked with Maven 3.8.8, 3.9.16, 3.10.3 and 4.0.0-rc-7; not
  run on Windows) (#155).
- With Maven before 3.10, an environment variable named like `version`, or a
  `-Denv.version` option, leaves `${version}` and its like unresolved, as
  Maven fills them from the environment first (#155).
- Gradle and Bazel's `gradle` resolver now fill placeholders in a POM's
  parent coordinates from the POM's own coordinates and properties and
  those of the POMs below it, as Gradle does; a parent they cannot fill is
  not read (#155).
- An sbt repository read by Ivy (`useCoursier := false`) now resolves POM
  placeholders by Ivy's own rules (checked with sbt 1.9.9) instead of
  Maven's (#155).
- For Bazel's `maven` resolver (rules_jvm_external 6.1 and later), the
  profiles of a dependency's POM (#155) count when they depend only on the
  POM: `activeByDefault`, a `packaging` property and activations with no
  condition Maven 3.9 knows. `<jdk>`, `<os>`, `<file>` and other properties
  are undecided, as the resolver's JVM is not known (#168).
- The environment variables that leave `${version}` and its like
  unresolved with Maven before 3.10 (#155) include one exported empty (for
  example `version= mvn`), as Maven fills them with the empty value, and one
  that `~/.mavenrc` or a system `mavenrc` exports. When an rc file `jvmup`
  cannot follow may set, export or unset the variable (a condition,
  `unset`, `set -a`, `eval`, `source`, a function of another rc file), the
  placeholder stays unresolved (#168).
- The profiles of a dependency's POM (#155) follow Maven's rules for these
  cases too: an `env.NAME` activation with `<value>!</value>` does not hold
  when `NAME` is exported empty; an empty `<os>` never holds; and a
  `packaging` activation takes the requested POM's packaging with Maven 3.9
  and 4, also in its parents' profiles and whatever `-Dpackaging` says,
  while Maven 3.10 sets no `packaging` property (#168).
- Bazel's `maven` and `gradle` resolvers: the `-D` options of `JVM_FLAGS`,
  which the `java_binary` launcher passes on, now count as options of the
  pin's JVM, for its proxy and the `user.home` whose `~/.netrc` it reads
  (#178).

### Fixed

- Mill, scala-cli, Pants, Bazel, Ant, Groovy Grape and sbt's Ivy: once a
  proxy rejects credentials it took in UTF-8, jvmup forgets that charset, as
  the JDK does, also when the second try fails and for a lookup over a
  tunnel already open (checked with JDK 21 and 25, plain, and CONNECT with
  `HttpURLConnection`) (#127).
- A 407 jvmup does not answer names the scheme the JDK answers in place of
  a Basic challenge next to it (Digest, NTLM, or the one
  `-Dhttp.auth.preference` names) instead of calling the Basic challenge
  malformed, also when it rejects credentials sent, and rules_jvm_external's
  maven and gradle resolvers explain such a 407 too (#127).
- A 401 from a repository Ivy reads over Apache HttpClient names Ivy's
  entries whose host differs from the URL's only in case (#127).
- On Windows, `ANT_OPTS` and Groovy's `JAVA_OPTS` are split as the `java`
  launcher splits its command line: double quotes group, single quotes
  are plain characters, backslashes count only before a double quote
  (#142).
- Mill, scala-cli, Pants and rules_jvm_external's coursier: a 407 says why
  `-Dhttps.proxyUser` was not sent when `-Dhttps.proxyProtocol` is not
  `http`, which coursier's Authenticator needs (Mill 1.4.1 sends nothing
  then either) (#142).
- rules_jvm_external's maven resolver: jvmup no longer keeps a proxy's
  credentials for later tunnels after a refused `CONNECT` (403 or 502) or a
  tunnel closed before any response, as the JDK's `HttpClient` keeps them
  only once a request through the tunnel got a response. A late 407 to one
  request no longer erases the credentials another request had accepted
  since: only the entry the rejected request sent is dropped (checked with
  JDK 21 and 25) (#158).
- JBang: with `JBANG_USE_NATIVE=true` and JBang's native binary beside the
  `jbang` on `PATH`, a scripts build's JBang repositories take only the
  `-D` options of `JBANG_JAVA_OPTIONS`, which the binary reads itself
  (split at white space, quotes kept; none before JBang 0.140.0, by the
  version in `version.txt` or `jbang.jar`); `JAVA_TOOL_OPTIONS`,
  `JDK_JAVA_OPTIONS` and `_JAVA_OPTIONS` no longer set their SOCKS proxy,
  and `-Duser.name` no longer sets its SOCKS user. With only `jbang.jar`
  beside it JBang runs on a JVM as before. When jvmup cannot tell (a
  version manager's shim, no `jbang` on `PATH`), it reads the JVM's
  sources, `JBANG_JAVA_OPTIONS` among them, and warns (checked with JBang
  0.145.0) (#183).
- Leiningen: a `no_proxy` or `http_no_proxy` entry in Java-only regular
  expression syntax (lookaround, backreferences, possessive quantifiers),
  which Leiningen reads and jvmup cannot, matches no host, so those hosts
  go through `http_proxy`, and a warning names the entry. While it is set,
  a lookup of a plain `http` repository that would send its credentials
  through `http_proxy` fails and names the entry, rather than sending them
  through a proxy Leiningen may not use for that host. An entry Java
  rejects (`{x}`, `a{`, `a{2,1}`, `\i`, `[[a]`, `a)(b`) fails every
  lookup, as it stops Leiningen. The messages quote an entry only when
  nothing in the list may belong to a user and password; else they give
  its place in the list (checked with Leiningen 2.13.1 and JDK 21) (#183).
- sbt on Windows: of `.jvmopts` and `.sbtopts` only the first word of each
  line is read, as `sbt.bat` reads them, and a `.sbtopts` with only
  comments leaves `SBT_OPTS` in use (read in the `sbt.bat` scripts of
  1.9.7, 1.10.0, 1.11.7, 1.12.0 and 2.1.3; not run on Windows) (#183).
- Properties defined in a parent POM more than four levels up, or in a
  parent POM that is in another repository of the build, are now resolved.
  Parents are looked for in the build's repository order, as Maven does
  (#126).
- With Maven 4.0.0-rc-5 or later, a POM property now wins over
  `${project.*}` of the same name, and with Maven before 3.9.0 a `-D`
  `revision`, `changelist` or `sha1` wins over the POM's, as those Mavens
  do (#126).
- In a Maven build, a relocation is no longer shown when a parent POM's
  packaging is not `pom`, which Maven refuses: any parent up the chain with
  Maven 3, the POM's own parent with Maven 4 (#141).
- Parent POMs are now looked up in every repository the module declares,
  with Gradle's content filters applied to the parent's coordinates and
  version: a repository whose filter excludes the parent is no longer
  asked, not even the POM's own, and one that admits the parent but not the
  dependency is. A repository whose rule for the parent also names a
  version (`includeVersion`), or whose filter depends on configurations or
  attributes, is not asked for it; Gradle models now carry those as
  `content.versioned` and `content.limits` (#141).
- The Maven integration tests no longer touch `~/.m2`: Maven gets a user
  home and local repository of the test process's own, whatever
  `_JAVA_OPTIONS`, `MAVEN_ARGS` and `~/.mavenrc` say (#141).
- In a Maven build, a POM whose parent packaging Maven refuses no longer
  gives a Maven prerequisite label or a Scala library (#155).
- The sbt integration tests no longer touch the boot and Ivy lock files in
  `~/.sbt` and `~/.ivy2` (#155).
- Bazel's `maven` resolver: a `-Dversion=...` or `-Denv.version=...` in the
  pin JVM's options now leaves `${version}` (and the other unprefixed POM
  fields) unresolved in a dependency's POM, as the resolver takes the
  option there; `-Drevision` and the other names `jvmup` takes from a
  Maven build's JVM now fill their placeholders (#178).
- With Maven 3.9 and Bazel's `maven` resolver, `${packaging}` in a
  dependency's POM is now the requested POM's packaging, also when the POM
  has a `packaging` property; Maven 3.8, 3.10 and 4 keep the property.
  With the Maven version not known, a differing property leaves it
  unresolved (#178).
- When `jvmup` reads the POM files itself, Maven 3.8 no longer gets a
  `packaging` property for profile activation, and Maven 3.9 and 3.10 take
  the project's packaging for `${packaging}` over a property of that name.
  A `packaging` property of an active `settings.xml` profile wins over the
  project's packaging for activation with Maven 3.8 and 4, not with 3.9 or
  3.10. With the Maven version not known, a profile on which the versions
  disagree is taken as inactive with a warning (#178).

## 0.55.0 — 2026-12-23

### Security

- Gradle: credentials are now matched by repository name and URL, never by
  host alone. URL alone is used only when no repository of that name has
  the URL, as for a `buildscript` repository. A repository on the same
  host but another port, or another named repository at the same URL, no
  longer gets another repository's username and password. The "credentials
  ... are not used" warning now appears only for declarations with the same
  name and URL (#134).
- Gradle: a username and password next to a `DigestAuthentication` alone
  are no longer sent as Basic authentication, which Gradle never does; a
  401 says why. `JVMUP_REPO_<ID>_USERNAME` or `_PASSWORD` alone completes
  them (#147).
- Gradle: when jvmup could not list the folder that its init script
  writes to, it no longer reads that as "no files". An export whose
  nested builds' files could not be listed now fails instead of leaving
  their modules out. Credentials from the files that were listed are
  still masked, and the main build's own files are looked for by name.
  When a file of the report cannot be listed or read, `proxy.json`
  included, Gradle's output is also masked with what every build Gradle
  started reads by name, whether Gradle failed or not. A line at the end
  says that jvmup could not read all the credentials Gradle reported
  (#130).
- Mill: when the version of the Mill that runs is unknown, a value the
  build reads that holds `$MILL_VERSION` (in `mill-jvm-opts` or
  `mill-opts`) is now masked whole, with any version in its place. Before,
  only the text on each side of `$MILL_VERSION` was masked, each part on
  its own, so a value like `Abc12${MILL_VERSION}Xyz34` stayed visible
  (#130).
- Secret masking: a password-like `-D` value in Mill's `mill-jvm-opts` and
  `mill-opts` (also `.config/mill-jvm-opts` and `.config/mill-opts`, now
  scanned) and in `.mvn/maven.config` is masked whole, as the tool reads a
  line, also when it holds a space or comes from a `$VAR`; before, only
  its first word was. For a module run alone, this covers the `.mvn`
  folder Maven reads, a parent's (checked with Maven 3.10.3)
  (#169).
- Maven: when the `.mvn/maven.config` Maven reads exists but cannot be
  read, jvmup no longer sends the credentials of `~/.m2/settings.xml` (or
  any settings file): Maven stops before it reads any settings, and jvmup
  now reads none either, also for the POM reader that stands in for Maven
  when it fails; the warning that names the file says so (checked
  with Maven 3.8.8 and 3.10.3). Effective settings from a run that
  succeeded are still used, and Maven 3.2.5, which reads no `.mvn` folder,
  gets no such warning (#179).

### Added

- Gradle: the HTTP header credentials (`HttpHeaderCredentials`) of a Maven
  repository with an `authentication { header(HttpHeaderAuthentication) }`,
  set in the build or from the Gradle properties `<name>AuthHeaderName` and
  `<name>AuthHeaderValue`, are now exported and sent as Gradle sends them:
  with every request to the repository's host and port, through a proxy
  too, never on a CONNECT or to another host after a redirect.
  `JVMUP_REPO_<ID>_*` is no longer needed for them (#119).

### Changed

- Gradle: a repository with HTTP header credentials but no
  `HttpHeaderAuthentication`, which Gradle never sends, gets nothing from
  jvmup either, not even its `<name>Username` and `<name>Password` Gradle
  properties, and keeps the proxy's answer for its later requests as
  Gradle does. A 401 from it says that the header needs an
  `HttpHeaderAuthentication` (#119).
- Gradle: coursier's credentials (`COURSIER_CREDENTIALS` and coursier's
  credential files) are no longer used for Gradle builds, since Gradle never
  reads them. A 401 or 403 names the coursier entry for that host that was
  not used (#134).
- Gradle: a repository without a `BasicAuthentication` in its
  `authentication { }` now gets its username and password only after a 401
  that asks for Basic authentication, as Gradle sends them, and then with
  each later request to it until one is refused. With a
  `BasicAuthentication` they still go with the first request. The
  `<name>Username` and `<name>Password` Gradle properties that jvmup reads
  itself follow the same rule. The user and password in a repository URL
  also wait for that 401 without a `BasicAuthentication`, at each lookup
  when the repository has no credentials of its own. A 401 that also offers
  Digest authentication, which Gradle prefers, gets nothing, and a 401 that asks
  for Digest authentication, or names no scheme, now says why nothing was
  sent (#147).
- Maven and the other builds that do not resolve with coursier (Leiningen,
  the Clojure CLI, scripts, Ant, JeKa, bld, Amper, Buck2, Please) no longer
  use coursier's credentials (`COURSIER_CREDENTIALS` and coursier's
  credential files), since those tools never read them. A 401 or 403 names
  the coursier entry for that host that was not used (#147).
- Leiningen, the Clojure CLI and JBang (and Kotlin scripts): the user and
  password in a repository URL are no longer sent as Basic authentication
  to a 401 that also offers Digest authentication, in either order, since
  these tools answer it with Digest, which jvmup cannot send. The lookup's
  401 now says that the repository asks for Digest authentication. A
  Digest challenge without a `nonce` still gets Basic, as the tools send
  (#162).
- Leiningen, the Clojure CLI and JBang: Leiningen's `:username` and
  `:password` and a `settings.xml` server's username and password now wait
  for a 401 that asks for Basic authentication, as the tools send them.
  A 401 that also offers Digest gets nothing, and the lookup's 401 says
  that the repository asks for Digest authentication; a 403, a 404 or a
  401 without a challenge gets nothing either. A server's `<httpHeaders>`
  still go with the first request, and so do `JVMUP_REPO_<ID>_*`, an sbt
  credentials file and the other sources the tools never read; for a
  repository that offers Digest, set `JVMUP_REPO_<ID>_*` (#175).
- The Clojure CLI and JBang: once a repository's 401 was answered, the
  later lookups in that repository send the credentials at once, until
  they are refused, as the tools keep the answer; Leiningen waits for a
  401 at each lookup. This holds for the user and password in the URL too
  (#175).
- Maven 3.9 and 3.10 (their own transport, without `preemptiveAuth`): a
  `settings.xml` server's username and password now wait for a 401 that
  asks for Basic authentication, and a 401 that also offers Digest gets
  nothing, as Maven answers it with Digest. Once answered, Maven 3.10 sends
  them at once to that repository, Maven 3.9 to every repository on the
  same host and port, and so does jvmup. The user and password in the
  repository URL wait the same way. With `preemptiveAuth=true` they go
  with the first request, as before (#175).

### Fixed

- Gradle: a repository that Gradle fails before sending any request now
  fails the same way in jvmup. Nothing is sent, and its lookups give the
  reason. This covers user information in the repository URL together with
  an `HttpHeaderAuthentication` (whatever the credentials), and
  `HttpHeaderCredentials` without a name.
  Before, jvmup sent the URL's user and password in the first case, and
  looked the repository up as if it had no credentials in the second.
  `JVMUP_REPO_<ID>_*` still wins (#134).
- Gradle: an `HttpHeaderCredentials` with a name but no value is now
  exported. With an `HttpHeaderAuthentication` it is sent as an empty
  header. Without one, it keeps the proxy's answer for the repository, as
  Gradle does (#134).
- Gradle: in the request that answers an `http://` proxy's 407, the
  `HttpHeaderAuthentication` header goes twice, as Gradle sends it, an
  `Authorization` header once (#134).
- Gradle: when Gradle refuses a repository's `authentication { }` (a scheme
  without credentials, credentials of a kind the scheme does not take, or
  two schemes of one kind), the library dependencies of each project that
  resolves through it are now unchecked with the reason, since Gradle
  fails the whole resolution. Before, jvmup looked them up anyway. With
  user information in the URL, the reason also says to remove it (#147).
- Gradle: `HttpHeaderCredentials` with an empty name and an
  `HttpHeaderAuthentication` now fail the repository's lookups with the
  reason, since Gradle sends a header line HTTP does not allow. Without an
  `HttpHeaderAuthentication` they are held and not sent, as any other
  header (#147).
- Gradle: a repository whose `authentication { }` Gradle refuses leaves
  unchecked only the dependencies of the projects whose own repository
  list holds it. A repository of the same name and URL in another
  project, declared without that `authentication { }`, is looked up with
  its credentials (#162).
- Gradle: an Ivy repository whose `authentication { }` Gradle refuses now
  leaves the project's dependencies unchecked with the reason, since Gradle
  fails the whole resolution, the Maven repositories next to it included.
  Before, jvmup looked them up in those Maven repositories (#162).
- Gradle: a library repository whose requests Gradle fails before sending
  anything (`HttpHeaderCredentials` without a name, an empty name, or user
  information next to an `HttpHeaderAuthentication`) fails only the lookups
  of the projects whose own repository list holds it. Another project's
  repository of the same name and URL keeps its credentials; before, it
  could lose them with a warning about two declarations (#175).
- Coursier credentials: a `credentials` folder in coursier's config folder
  that cannot be listed is still taken as empty, as coursier 2.1.27 takes
  it, but a lookup the repository rejects now says
  `coursier credentials folder cannot be read`. Before, it was skipped
  without a word (#149).
- Maven: the global settings of the wrapper's distribution are found when
  the wrapper cache path (`MAVEN_USER_HOME` or the home folder) holds `[`.
  Before, the path was read as a pattern, the lookup failed silently, and
  the distribution's `conf/settings.xml` was not used (#149).
- Mill: when Mill fails or is stopped before jvmup's plugin reports, a
  line before the note now names the build folders and files jvmup could
  not read, whose reads are not masked. The `package.mill` of a folder
  that cannot be listed is still read by name. Before, they were skipped
  without a word (#149).
- Mill: when the version of the Mill that runs is unknown, only a version
  (digits, a dot and a digit first) counts as `$MILL_VERSION` in a value
  the build reads, so an ordinary word between two short parts is not
  masked. An absolute path that exists with a version in place,
  such as a folder of the Mill that runs, is no longer masked, whole or
  by its parts (#149).
- Mill: when the version of the Mill that runs is unknown, an absolute
  path in a value the build reads whose folder name differs from the value
  only in case (`mill-$MILL_VERSION` found as `Mill-1.4.1`) is not
  masked either on a file system that ignores case, as macOS and Windows
  do by default (#159).
- Maven: when the wrapper's distribution folder in the wrapper cache cannot
  be listed and no folder in it named by the hash of `distributionUrl`
  holds `conf/settings.xml`, or the wrapper's `maven-wrapper.properties`
  cannot be read, the report warns that jvmup reads no global settings for
  the build. Before, the global settings were left out without a word
  (#159).
- Mill: when Mill fails or is stopped before jvmup's plugin reports, the
  line that names the build files jvmup could not read now also names a
  `mill-jvm-opts` or `mill-opts` file (`.mill-jvm-opts`, `.config/mill-opts`,
  `build.mill.yaml`) that exists but cannot be read, whose `-D` values are
  not masked. Before, it was skipped without a word (#159).
- Maven: a module whose `mvnw` (`mvnw.cmd` on Windows) is in a parent
  folder, up to the repository root, now reads the global settings of
  that wrapper's distribution, as `../mvnw` does, not those of the `mvn`
  on `PATH`; the warnings for an unlisted distribution folder or
  unreadable wrapper properties cover it too. Only the script the export
  runs on the host counts (checked with both wrapper types of
  maven-wrapper 3.3.2) (#169).
- Maven: when the wrapper's `.mvn/wrapper` folder cannot be searched, jvmup
  no longer reads the global settings of the `mvn` on `PATH` without a
  word: the wrapper stops then, so jvmup reads none and warns when the
  model is checked (#169).
- Mill: a `mill-jvm-opts` file (or the root build file holding it) that
  exists but cannot be read is no longer passed over for the next source:
  Mill's launcher stops on it (Mill 1.0 takes it as empty), so jvmup takes
  no `mill-jvm-opts` and warns (checked with Mill 1.4.1). A file in a
  `.config` folder that cannot be searched is not named as unread
  after a failed Mill run, as Mill does not see it either (#169).
- The report warns when an option file of the build's tool exists but
  cannot be read (`.mvn/maven.config`, `.mvn/jvm.config`, `.jvmopts`,
  `.sbtopts`, Mill's `mill-jvm-opts` and `mill-opts`), and says whether
  the tool stops on it: jvmup uses none of its options and masks none of
  its values. When the tool stops, the export fails, so the warning shows
  with `jvmup check --model`; a failed Mill run names the file in its own
  line (#169).
- Maven: core extensions (`.mvn/extensions.xml`) come from the `.mvn`
  folder Maven reads, as `.mvn/maven.config` and `.mvn/jvm.config` do: the
  one of `MAVEN_BASEDIR` when it is set, and for the `mvnw` of a JAR-based
  wrapper the nearest from its own folder up (checked with Maven 3.10.3
  and maven-wrapper 3.3.2) (#179).
- Maven: when the wrapper's distribution folder cannot be listed, the
  folder the wrapper unpacked to is now found by the name it gives it: the
  script-only `mvnw` hashes the `distributionUrl` line as written, escapes
  such as `https\://` and all, after `MVNW_REPOURL` as the script puts it
  in, and the JAR-based wrapper uses `java.net.URI`'s hash (a host such as
  `nexus_repo:8081` whole, as Java does) in
  `apache-maven-<version>-bin/<hash>/`. The wrapper's own folder is now
  taken first when there are several, and a script-only `mvnw` that reads
  no `distributionUrl` line (no line feed after it) is taken to stop, with
  a warning (checked with maven-wrapper 3.3.2) (#179).
- Maven: the Maven version and the wrapper row come from the wrapper
  script the export runs on the host (`mvnw`, or `mvnw.cmd` on Windows);
  a parent's `maven-wrapper.properties` next to the other system's script
  alone no longer decides how `.mvn/maven.config` is read (#179).

## 0.54.0 — 2026-12-23

### Security

- A proxy setting that holds a user and password in place of the host
  (`-Dhttp.proxyHost=user:password@proxy.example.com`), or whose URL has a
  `/`, `?` or `#` in its user or password, is no longer shown in the error
  of a failed lookup, nor looked up in DNS: the lookup fails before it is
  sent, naming the setting only. This holds for `HTTPS_PROXY` and
  `HTTP_PROXY`, the JVM's proxy properties from every variable and file,
  SOCKS proxies, `settings.xml` proxies, and Bazel's and scala-cli's own
  proxy settings (#115).
- Maven 4.0.0-rc-4 to rc-7: a password-like `-D` value that the script's
  `eval` takes from a variable in `MAVEN_OPTS` or `MAVEN_DEBUG_OPTS`
  (`-Drepo.password=$PW`) is now masked in Maven's output (with rc-4 and
  rc-5 also one in `MAVEN_ARGS`). A `.mvn/jvm.config` value is now masked
  as the script cuts it at `#` (#164).
- Maven 4.0.0-rc-4 to rc-7: jvmup cannot know some password-like `-D`
  values, so it cannot mask them in Maven's output. This covers a value made
  by a command substitution (`-Drepo.password=$(...)`), by a positional
  parameter, or by a variable that an rc file or such a word sets in a way
  jvmup does not read, and a value in a `.mvn/jvm.config` that jvmup cannot
  follow.
  A warning now names the option and the variable, never the command. It
  appears in the report, in `jvmup export`, and in the error when Maven
  fails. To have the value masked, export it in a variable and name that
  variable in `MAVEN_OPTS` or `MAVEN_ARGS` (#164).
- Maven: jvmup now warns about an rc-file line that sets `MAVEN_OPTS`,
  `MAVEN_ARGS` or `MAVEN_DEBUG_OPTS` from a command substitution
  (`MAVEN_OPTS="-Dx.password=$(...)"`), `read`, a variable jvmup does not
  know, or `eval`. The warning names the file and line, because jvmup cannot
  mask a password such a line gives Maven. Default assignments
  (`: ${MAVEN_OPTS:=...}`), `printf -v` and `export $N=...` are covered
  since 0.58.0 (#216).
  In a line inside a condition, jvmup reads the value as one shell word,
  with the variables it reads expanded. It finds password-like options in
  every form: `-Dname=value`, `-D name=value`, `--define name=value` and
  `--define=name=value`, also inside a variable that holds the option.
  It masks each value it can read, and warns when it cannot. It also warns
  when the `eval` of rc-4 to rc-7 would read the value again and the value
  is not plain text. A variable inside `'...'` within double quotes counts
  as expanded, as in the shell (#177).
- Maven 4.0.0-rc-4 to rc-7: a word the script's `eval` may expand into
  options of its own now gets a warning. Examples are `$(cat args)`,
  `"$@"`, and an unquoted command substitution in a `-D` value. Such an
  option may carry a password jvmup cannot mask (#177).
- Maven: password-like `-D` values in `MAVEN_DEBUG_OPTS` are now masked
  (#177).
- Maven 4: the "cannot mask" warning for a variable that an earlier `eval`
  or sourced file may change names that line, and does not suggest
  exporting the variable, which would not help (#177).
- Maven: an rc line's warning is left out only when the `eval`'s warnings
  name each of its password-like options in the same variable. A warning
  about another option does not hide it (#177).
- Maven: a line of the rc files that jvmup does not read is now read with
  the values its variables have at that line, not at the end of the files.
  With `PW=first`, then `if ...; then MAVEN_OPTS="-Drepo.password=$PW"; fi`,
  then `PW=other`, Maven gets `first`, and jvmup masks that. It
  masks every value it can read for such a line: the one at the line,
  the one at the end of the files, and every value an earlier or later line
  gave its variables, so a function called after a later `PW=...` is masked
  too. A variable that a line jvmup does not read may have set before that
  line gives the warning. So does one read in a loop or a function body,
  which may run after a later line sets it again (#188).
- Maven on Windows: the batch rc files (`mavenrc_pre.bat` and
  `mavenrc_pre.cmd`) now get "cannot mask" warnings like `~/.mavenrc`.
  jvmup reads for certain only blank lines, `rem`, `::`, `@echo off`, a
  plain top-level `set NAME=value` or `set "NAME=value"` with `%NAME%`
  only, and `setlocal` or `endlocal` alone on its line. Any other line
  (`if`, `for`, `call`, `goto`, `exit`, `set /p`, `set/a`,
  `endlocal & set`, `%NAME:~0,4%`, a `^` continuation, a line with more
  than one command) gives a warning for each launcher variable that no
  later plain `set` sets, naming that line. Every password-like `-D` value
  written in such a file is masked, as written, without quotes and `^`,
  and with `%NAME%` expanded to each value the variable may hold (#188).
- Maven 4 on Windows: `mvn.cmd` of 4.0.0-rc-5 and rc-7 also calls
  `%PROGRAMDATA%\mavenrc.cmd` and `%USERPROFILE%\mavenrc.cmd`. jvmup now
  reads the batch files that the `mvn.cmd` of the Maven that runs names.
  It used to read neither file, so their options were neither used nor
  masked (#188).

### Changed

- Ant: the warning about a target that Ant does not run by default but that
  makes Ivy's shared class loader is given only when running that target
  first (`ant <target> <default>`) would really change Ivy's HTTP client.
  It is no longer given when the loader is already made outside targets, by
  a target that runs anyway, or by a target that the named one depends on
  (#115).
- Ant: the warning about a target that Ant does not run by default now uses
  the loader keys and `ant.reuse.loader` that the simulated run
  (`ant <target> <default>`) sets. A `loaderref="${name}"` that the
  target's `depends` set counts. So does `ant.reuse.loader` set there, also
  when Ivy's definition has its own loader in the default run. A target
  whose `depends` run the definition that makes the loader is warned about
  too (#132).
- Ant: when Ant runs an Ivy task by default, `ivysettings.xml` and
  `ivy.xml` see the properties of the targets that run before Ivy reads
  them, in run order.
  Properties of a target that does not run no longer count. What Ivy's
  settings set no longer counts as a build property for Ant's definitions
  (#132).
- Ant: when Ant runs an Ivy task by default, `ivysettings.xml` sees the
  properties set when the first Ivy task that loads the settings runs, and
  `ivy.xml` those set when the first task that reads it runs. A target
  that runs later no longer counts. A `<settings>` only declares the
  settings, so the task that first uses them loads them; `<configure>`
  loads them at once. An Ivy task outside targets no longer sees the
  default run's targets (#144).
- Ant: inline Ivy and Maven Resolver dependencies see the properties set
  when their task runs: those of the targets that ran before it and those
  set before it in its own target. A property set by a target that does not
  run, or set after the task, no longer counts. A dependency in a target
  that the default run skips uses the run of its own target (#144).
- Ant: the Ivy settings file is that of the first `<settings>` or
  `<configure>` that runs, not of one written first in a target that does
  not run. When the named settings file does not exist, or its path names
  a property that is not set, Ivy fails; jvmup now warns and looks up no
  repository rather than Maven Central (#144).

### Fixed

- Ant: an Ivy task outside targets ends the plan. Only the definitions
  written before it count, and targets do not. The Ivy definition that
  counts is the last one that registers the task name and namespace that is
  used, not just the last Ivy definition (#115).
- Ant: a `<property>`'s value, the values of a `<property file>` and that
  file's path are expanded when Ant sets them, with the properties set by
  then. A reference to a property set later, or only in a target, stays as
  written, as Ant leaves it. Ivy's settings and `ivy.xml` expand such a
  value again (#115).
- Ant: `ANT_OPTS`, `ANT_ARGS`, `ANT_HOME` and `CLASSPATH` are read from
  `~/.antrc`, `~/.ant/ant.conf` and `/etc/ant.conf` (on Windows
  `antrc_pre.bat`). `-D` in `ANT_ARGS` and the JVM's options (`ANT_OPTS`,
  `JAVA_TOOL_OPTIONS`) set build properties, `ant.reuse.loader` among them.
  Password values among them are masked in the output (#115).
- Ivy over the JDK's client: an `Authorization` header sent to answer a 401
  is not repeated after a redirect to the same host. The new location's
  401 is answered again and costs a hop of `http.maxRedirects`, as in the
  JDK. Apache HttpClient keeps sending it (#115).
- Groovy Grape: `JAVA_OPTS`, also as set in `~/.groovy/startup`, and
  `JDK_JAVA_OPTIONS` set the proxies and `http.maxRedirects` for the
  repositories that Grape reads through Ivy. Connections through a SOCKS
  proxy are not shared with direct ones. A line of `~/.groovy/startup` that
  jvmup cannot follow is warned about, and Grape's settings then count as
  unknown (#115).
- Maven: the first `-f`/`--file` in `MAVEN_ARGS` moves
  `${session.topDirectory}` and the search for `${session.rootDirectory}`.
  From Maven 3.9.2, `${...}` in `-Dsettings.security` is expanded when the
  option comes from `.mvn/maven.config` or `MAVEN_ARGS`. A property cycle in
  the `-D` options, on which Maven stops, now gives a warning (#115).
- Maven 4: the Unix script expands file name patterns in `MAVEN_ARGS`.
  The scripts of 4.0.0-rc-4 and rc-5 run it through `eval`, so quotes,
  backslashes and `$NAME` are read as on a command line. jvmup now reads
  `MAVEN_ARGS` the same way (#115).
- Ant: the path of a `<property file>` in a target is expanded, and the file
  read, when the target runs. A property set by a target that is written
  later but runs first now names the file. Before, the file was missed.
  Values in targets that name the file's properties (inline Ivy and Resolver
  dependencies, the Ivy settings file) are read again once it is loaded
  (#132).
- Ant: a definition outside targets sees only the properties set before it
  outside targets. This applies to its attributes and to
  `ant.reuse.loader` (#132).
- Ant: a task name counts as Ivy's only once a definition that registers it
  has run. A built-in `<resources>` written before Ivy's antlib in the
  default namespace no longer ends the plan early (#132).
- Maven 4.0.0-rc-4 and rc-5: under the script's `eval`, only an unquoted
  `*`, `?` or `[` makes a file name pattern, so `"$HOME"/conf/*.xml` is
  expanded. Unquoted expansions are split at white space (#132).
- Maven: `[!...]` in a file name pattern of `MAVEN_ARGS` matches what
  the class does not hold, as in the shell (#132).
- Maven 4.0.0-rc-4 and rc-5: `MAVEN_ARGS` sees every variable the rc files
  set, also ones they do not export, and the script's
  `MAVEN_PROJECTBASEDIR` and `MAVEN_HOME`. Password-like `-D` values that
  the `eval` produces are masked in the output where jvmup can evaluate
  them (#132).
- Maven 4.0.0-rc-4 and rc-5: a `${...}` in `MAVEN_ARGS` that is not a shell
  expansion, such as `${session.topDirectory}`, makes the script stop with
  "bad substitution". jvmup now warns about it and names only the `${...}`,
  or not even that where it may be a part of a password (#132).
- Ant: the file of a `<property file>`, of Ivy's `<settings>` or
  `<configure>`, and of a `<dependencies file>` is found against the
  project's `basedir`, as Ant does. Before, a file named in an imported
  build file in another folder, or in a build with `<project basedir>`,
  was looked up next to the build file. A `-Dbasedir` in `ANT_ARGS` wins
  over `<project basedir>`, as in Ant (#144).
- Ant: a BOM whose name uses a property set in a target is counted once.
  The "managed by bom" label of the dependencies it manages names the
  resolved BOM rather than the unresolved `${...}` name (#144).
- Maven 4.0.0-rc-4 and rc-5: under the script's `eval`, `MAVEN_ARGS` now
  reads `${NAME:-word}`, `${NAME-word}`, `:=`/`=`, `:+`/`+`, `${#NAME}`,
  the `#`, `##`, `%` and `%%` pattern removals, `$?`, `$!` and a leading
  `~`. It also reads the script's own variables (`CLASSWORLDS_CONF`,
  `JAVACMD`, `LAUNCHER_JAR`, `LAUNCHER_CLASS`, `MAVEN_MAIN_CLASS`,
  `MAVEN_OPTS`, `cygwin`, `mingw`) as the script sets them (#144).
- Maven 4.0.0-rc-4 and rc-5: a word that jvmup cannot evaluate (command
  substitution, positional parameters) is kept whole up to where the
  shell ends it, so `-Dnote="$(cmd -s fake.xml)"` gives no false `-s`. A
  `${NAME:?word}` whose variable is not set stops the script before Maven
  starts, and jvmup now warns about it. A settings path holding `$`, a
  backtick, `"` or `\` stays in `MAVEN_ARGS`, single-quoted, because the
  script would expand it again as one of its own arguments (#144).
- Maven 4.0.0-rc-4 and rc-5: when a word of `MAVEN_ARGS` that jvmup keeps
  as written (command substitution, for example) follows a `${NAME:=word}`
  or `${NAME=word}` assignment, jvmup leaves `MAVEN_ARGS` as written, with
  its `-s` and `-gs`, instead of passing them on their own. The script's
  `eval` then still makes the assignment the later word reads (#154).
- Maven 4.0.0-rc-4 and rc-5: the script's `eval` reads `MAVEN_OPTS`,
  `.mvn/jvm.config` and `MAVEN_DEBUG_OPTS` before `MAVEN_ARGS`, and jvmup
  now reads them in that order too. A `${NAME:=word}` assignment there
  holds for `MAVEN_ARGS`: `MAVEN_OPTS='-Dx=${U:=a}'` with
  `MAVEN_ARGS='-s $U.xml'` names `a.xml`. A `${...}` in `MAVEN_OPTS` or
  `MAVEN_DEBUG_OPTS` that stops the script now gets a warning, which names
  the variable it is in (#164).
- Maven 4.0.0-rc-4 and rc-5: jvmup reads the JVM options of `MAVEN_OPTS` as
  the script's `eval` gives them, with quotes removed and variables replaced,
  for proxies, `settings.security` and `${...}` in settings paths (#164).
- Maven 4.0.0-rc-4 and rc-5: a variable that an rc file sets in a way
  jvmup does not read (`P=$(...)`, inside a condition, `read P`) is not
  read as unset when the script's `eval` expands it in `MAVEN_ARGS`
  (`MAVEN_ARGS='-s $P/settings.xml'`). A `-s` path that uses it stays in
  `MAVEN_ARGS` as written, so the script reads it itself (#164).
- Maven 4: `.mvn/jvm.config` now wins over `MAVEN_OPTS` for the same `-D`,
  because Maven 4's `mvn` and `mvn.cmd` put the file last on java's command
  line. This affects proxies, `settings.security`, `${...}` in settings paths
  and the profile and resolver properties (#164).
- Maven 4.0.0-rc-4 to rc-7: jvmup now reads `.mvn/jvm.config` the way each
  Unix `mvn` script passes it to its `eval`. rc-4 splits it with `xargs`,
  rc-5 keeps whole lines, and rc-6 and rc-7 use `JvmConfigParser`. Every
  version cuts at `#` and replaces `MAVEN_PROJECTBASEDIR`. jvmup then
  evaluates the result: variables, quotes and `${NAME:=word}` assignments.
  Proxies and `settings.security` now come from the values Maven gets.
  When jvmup cannot follow the file, it reads each word as written. That
  happens for a backslash escape that `echo` reads (such as `\t`), an
  `echo` option such as `-n`, or an unterminated quote under rc-4. A
  backslash such as `\$`, which `echo` leaves alone, is followed (#177).
- Maven 4.0.0-rc-6 and rc-7: the script runs `MAVEN_OPTS`,
  `.mvn/jvm.config` and `MAVEN_DEBUG_OPTS` through `eval`, but not
  `MAVEN_ARGS`. jvmup now evaluates them for these versions too (#177).
- Maven: `-D` options in `MAVEN_DEBUG_OPTS` are now read as JVM properties
  for proxies, `settings.security` and the static POM reader. Every
  launcher puts them after `MAVEN_OPTS` and `.mvn/jvm.config`, so they win.
  An rc file that sets `MAVEN_DEBUG_OPTS` is read too (#177).
- Maven: a line in Maven's rc files that sources a regular file of up to
  1 MiB with `.` by a path jvmup can tell (`. ~/.secrets`,
  `[ -f "$HOME/x" ] && . "$HOME/x"`) is now read as that file's lines.
  Before, it left every variable unknown. `source` is not followed, because
  `dash` does not have it. A named pipe is never opened (#177).
- Maven 3.9 and later: if an rc line jvmup does not read (`eval`, or a
  sourced file it does not follow) may change the `-s` or `-gs` path in
  `MAVEN_ARGS`, or a variable that path uses, the path now stays in
  `MAVEN_ARGS` for Maven or the script to read. A warning says so. This also
  covers a path the rc file expands itself (`MAVEN_ARGS="-s $C/s.xml"`).
  For a JAR-based wrapper's `MAVEN_CONFIG`, jvmup only warns (#177).
- Maven 4.0.0-rc-4 to rc-7: a `${...}` in `.mvn/jvm.config` stops the
  script before Maven starts. It now gets a warning naming the file, with
  advice for that version (#177).
- Maven 4.0.0-rc-4 to rc-7: when the script stops before Maven starts (bad
  substitution), the "cannot mask" warnings are not given, since
  Maven never prints anything. If an rc line jvmup does not read (an `if`
  block, `eval`) may replace the text the script stops on, the warnings stay,
  and the stop warning says the script may stop (#177).
- With `-v`, jvmup prints the "cannot mask" warnings on stderr before
  Maven's output, which they are about. They are not printed a second time
  by `jvmup export`, by the JSON report, or in the error when there is no
  model (#177).
- Maven: `exec` with only redirections in an rc file (`exec 2>/dev/null`,
  `exec 2>&1`, `exec 2>> "$HOME/mvn rc.log"`) no longer stops jvmup from
  reading the lines after it, which the shell runs (#188).
- Maven: `exit`, or `exec` of a command, in a file sourced from
  `~/.mavenrc` or in a system rc file now ends the reading there, as it
  ends the `mvn` script, when jvmup is certain the line runs on its own.
  After a line that goes on (`\`, `&&`, `||` or `|` at its end, or an open
  quote, `$(` or backquote), jvmup reads on and says the file may end
  there. Values after a certain end are still masked (#188).
- Maven 3 on Unix and the JAR-based wrapper's `mvnw`: `.mvn/jvm.config` is
  now split at white space with its quotes kept, as these scripts give it
  to `java` (`-Dhttp.proxyHost="p"` has the value `"p"`). On Windows the
  quotes are still taken off (#188).

## 0.53.0 — 2026-12-23

### Security

- A credential with a user and no password (a token given as the user) is
  now masked in all of jvmup's output, as written and as the Basic
  authentication it is sent as, from every source: a `settings.xml` server
  or proxy with an empty `<password>`, an inline coursier `host user:`, an
  empty `.password` in `credentials.properties`, scala-cli's
  `"password": "value:"`, a `~/.netrc` `login` without a `password`, a
  build credential, and `JVMUP_REPO_<ID>_USERNAME` alone. Only a user
  written into a repository URL was masked before (#135).
- The user and password a redirect's `Location` carries
  (`https://token@repo.example/...`) are now masked in all of jvmup's
  output, as written and as the Basic authentication they are sent as,
  whether the redirect is followed or not. They were not masked before
  (#140).
- An error for a redirect whose `Location` cannot be parsed no longer
  quotes that `Location`, whose userinfo could show (#140).
- A user without a password is now also masked as `user:null`, the Basic
  authentication Apache HttpClient sends for it (#151).

### Added

- scala-cli's `repositories.credentials` (`scala-cli --power config
  repositories.credentials`) are read for Mill, scala-cli, bleep, Pants
  from 2.18 and rules_jvm_external from 5.0, before `COURSIER_CREDENTIALS`
  and `credentials.properties`, as coursier 2.1.0-RC1 and later reads
  them: `value:`, `env:` and `file:` users and passwords, `optional`
  (`false` goes with the first request), `realm`, `httpsOnly`,
  `matchHost` and `passOnRedirect`. A `command:` entry is not run and not
  used, and a configuration coursier stops on sends none of them, with a
  warning. sbt sends none of them, as for coursier's other entries
  (observed with scala-cli 1.20.0, Mill 1.4.1 and sbt 1.9.9) (#120).

### Changed

- sbt Play: a name that a library's wildcard import may bind instead of
  the build's own object is no longer followed to a Play constant, so the
  module stays checked. With sbt 2 (Scala 3), `import com.example.lib._`
  hides a top-level object or definition of another file
  (`Versions.pekko` with `object Versions` in `project/`), as Scala 3 binds
  it. With sbt 1 and 2, a library's wildcard import inside a block hides
  what a wildcard import or a plugin's `autoImport` around it brings, and a
  bare `PlayVersion` that `import play.core._` brings. sbt's
  own imports (`sbt._`, `Keys._`) and a name the selector hides
  (`import com.example.lib.{Versions => _, _}`) do not count (#138).
- sbt Play: a bare `PlayVersion` counts as Play's `play.core.PlayVersion`
  only when an import brings it (`import play.core.PlayVersion`, a renamed
  import, or `import play.core._`). Play's sbt plugin does not import it, so
  without such an import a library or another plugin provides the name, and
  a dependency declared with it stays checked (#150).
- sbt Play: the build's sources are now only what sbt compiles into the
  build. jvmup reads `project/*.scala` and the `.scala` files under
  `project/src/main/scala` and the folders of the meta-build's Scala
  version (`scala-2.12`, `scala-2`, `scala-sbt-1.0` with sbt 1; `scala-3`,
  `scala-sbt-2` with sbt 2), in subfolders too. It no longer reads a
  subfolder of `project/` (`project/foo/X.scala`), `project/src/test`,
  `project/project`, hidden files, or `project/*.sbt` (the meta-build's
  own settings, whose dependencies are not the build's) (#160).
- sbt Play: a parent class or trait that jvmup cannot read, such as a
  library's, may bring the name. Inside such an object, class or trait, a
  name bound by an import or a package member around it (with sbt 1 also a
  definition around it) is no longer followed to a Play constant. A wildcard
  import of such an object counts as a library's (#160).
- A Pants model without a coursier version now takes the default coursier
  of its Pants version (2.1.0-M5 for Pants 2.12 to 2.17, 2.1.6 from 2.18,
  2.1.24 from 2.31) for credentials and retries, and for the https-only
  default of coursier's entries too: an entry without `https-only` also
  goes over HTTP (#120).
- The docs say that Pants reads scala-cli's configuration (its mirrors and
  `repositories.credentials`) from the `-Dscala-cli.config` of
  `[coursier].jvm_options` or the default file, never from
  `SCALA_CLI_CONFIG`, since Pants runs coursier without the environment
  (#135).
- A redirect that coursier does not follow (a scheme not written in lower
  case, or https to http) now says why, for example `metadata request
  returned HTTP 302 (redirect not followed: coursier follows none from
  https to http)`; POM errors now carry the same explanations as metadata
  and listing errors (#140).
- Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`)
  now requests a redirect's path and query as the JDK writes them: a
  space and `|"{}^`<>[]` unescaped, a percent escape as it is, and each
  byte beyond US-ASCII, read as an ISO-8859-1 character, as the UTF-8 of
  that character. jvmup sent them percent-encoded. A relative `Location`
  after such a redirect, the request that answers a 401 there and the one
  that follows a 305 Use Proxy keep
  that path; through an HTTP proxy the request names the whole URL (#176).
- JeKa's native engine and the maven resolver of rules_jvm_external read
  a `Location` as the JDK's HttpClient does: the first field, resolved as
  `java.net.URI` does (`?t=x` and an empty `Location` go to the
  directory, dot segments stay). A `Location` that `java.net.URI` does not
  parse, or without a host, fails the lookup; one to another scheme than
  http or https is not followed (#176).
- Maven 3.9 and 3.10 with `preemptiveAuth`: the repository's own
  credentials fill Maven's AuthCache as a `Location`'s userinfo does. A
  later `Location`'s userinfo for that host goes with the first request,
  and on a redirect to the same host takes the place of the repository's
  own credentials, also on the next redirect to that host without
  userinfo. A configured `Authorization` header stays (#176).
- JeKa's native engine and the maven resolver of rules_jvm_external
  follow 4 redirects of a request, and the fifth 3xx is the answer, as
  the JDK's HttpClient does; JeKa does not follow one from https to http
  (#176).

### Fixed

- sbt Play: a module that the sources name only in a helper
  (`Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % PlayVersion.pekkoVersion)`)
  is now marked as managed by Play's plugin only when the constant counts
  for that module's project and is Play's own `play.core.PlayVersion`. A
  helper or import in one project's folder no longer marks another
  project's module, and a build's own `object PlayVersion` (a local one
  too, or another object imported under that name) no longer counts as
  Play's (#123).
- sbt Play: the first name of a path such as `Versions.pekko` is now bound
  as Scala binds it: an enclosing object, the file's package, a top-level
  object, an import, or, in a `.sbt` file, an `AutoPlugin` object or an
  object of its `autoImport`. An object of the build in a package that is
  not imported no longer matches just because its name is the same, since
  a library jvmup cannot see may bring that name. Scala 3 top-level `val`s
  belong to their package (#123).
- sbt Play: the indented body of a Scala 3 `def` or `val` is now its own
  scope (also after a signature that ends in `) =` on its own line), so a
  local `val` in it no longer counts as a member of the enclosing object,
  and in a `.sbt` file the whole definition is one statement (#123).
- sbt Play: a `val`, `def` or `import` in a `.sbt` file now counts only for the
  projects its file gives settings to (the project based in that folder
  and the projects the file defines), since sbt makes it visible only in
  that file. It still counts for every project when the file also has a
  `ThisBuild`/`Global` statement, or when jvmup cannot find where a project
  is defined (#123).
- sbt Play: the text of an interpolated string is no longer read as code.
  `s"pekkoVersion"` after `import play.core.PlayVersion._` no longer counts
  as a use of the constant; only `$name` and `${...}` do. Quotes and
  comments inside `${...}` no longer end the string or hide the code, and
  deeply nested interpolations are read in linear time (#138).
- sbt Play: a `lazy val` named like a project counts as that project's
  definition only when the project has no other definition and the val
  may be a `Project` (declared as one, `project` in its value, or a helper
  called with the project's id, not a collection). `lazy val api = Seq(...)`
  does not narrow the projects that the other vals of its file count
  for (#138).
- sbt Play: sbt 1 builds are read as Scala 2. A line indented deeper after
  a definition's value is a statement of its own (a setting in a `.sbt`
  file, a member of the object in `project/`), not part of the
  definition's body, unless the value goes on (`if (...)` and its
  branches, `else`, `try`, `catch`). With sbt 2 (Scala 3) it is part
  of the body. Each build is read by its own meta-build's Scala version
  (#138).
- sbt Play: a name in the build's sources now resolves to the first scope
  that binds it, as Scala does, instead of to every object of that name.
  An object or `val` of the enclosing object wins over an import of an outer
  scope and over a same-named object in another file. An inner wildcard
  import wins over an outer one. An object of the empty package is no
  longer seen from a file in a named package. With sbt 1 (Scala 2.12), an
  object of the package in another file still wins over the file's own
  imports, but a block's imports win over it (#150).
- sbt Play: a wildcard import of a package that the build's sources also
  define (`import com.example._`) is now treated as a possible library
  import too: a library can add members to the same package, so a name it
  may hide is no longer followed to a Play constant (#150).
- sbt Play: an object, class or trait now binds the members it inherits
  from the classes and traits of the build's sources, as Scala does. This
  covers `Deps.pekko`, `import Deps._` and a name in its body, and also an
  `autoImport` object that extends a trait. An inherited member binds
  before an import of the body or around it, and before a member of the
  package in another file. Objects, classes and traits without a body and
  anonymous classes are read too (Scala 3 `new Base:` included), as are
  parents with named arguments, a path that goes on in the next line and
  a Scala 3 head on two lines. A `val` or `var` parameter of a class is
  one of its members and overrides an inherited one; other parameters
  bind only in the class's body. An abstract member, or an inherited `def`
  that reads a member the object overrides, is not followed (#160).
- sbt Play: an object that extends sbt's `AutoPlugin` through a class or
  trait of the sources is now an AutoPlugin, so its `autoImport` binds in
  `.sbt` files. `AutoPlugin`'s own members (`projectSettings`,
  `requires`, ...) bind as inherited ones (#160).
- sbt Play: an object nested in a trait or class of the build's sources
  is now followed through the objects that extend it. With
  `trait Base { object Versions { ... } }` and `object Deps extends Base`,
  `Deps.Versions.pekko`, `import Deps.Versions._` and `Versions.pekko` in
  the body of `Deps` reach a Play constant, nested objects included. A
  value that reads a member of the trait that `Deps` overrides is not
  followed, also when the trait is nested in another that an object
  further out extends and overrides (#174).
- sbt Play: private members (`private`, `private[this]`, a `private val`
  class parameter, a private object, class or trait) are not taken
  as inherited, so a name in a subclass binds around it, as Scala does.
  `private[p]` and `protected` members stay inherited, and so does a name
  with a member that is not private beside a private overload (#174).
- sbt Play: a parent's name binds as Scala binds a type. A class or
  trait that an object around inherits, or that the object of a path
  inherits (`extends Deps.Inner`), binds before an import or a class of
  the package in another file. A `type` member, also one a wildcard
  import brings, is not followed. A parent jvmup cannot read, such as a
  library's, may hide a class around (#174).
- sbt Play: `_root_.Versions.pekko` no longer names an object of the empty
  package, which Scala rejects; nor does `_root_.Base` name a class of it
  (#174).
- sbt Play: a declaration in the body of a trait or class (or of an
  object nested in one) whose version reads a member that an object or
  class of the sources extending it overrides is not followed to a
  Play constant: that object has its own value (#174).
- Coursier before 2.1.27 (sbt before 1.13.2, sbt 2 before 2.1.1, Mill
  before 1.4.0, scala-cli before 1.20.0, bleep, Pants, rules_jvm_external)
  sends no credentials to a repository whose URL scheme is not written in
  lower case (`HTTP://...`); jvmup sent them. It now keeps the scheme as
  written, in the Mill, scala-cli, bleep, Pants and Bazel exports too, also for the entries of sbt's credentials files, and a
  401 says why (observed with sbt 1.9.9 and 1.13.2) (#120).
- For the builds that resolve with coursier (sbt, Mill, scala-cli, bleep,
  Pants, rules_jvm_external), jvmup no longer follows a redirect whose
  `Location` writes its scheme in upper case (`HTTPS://...`), or any
  redirect from a repository written so (`HTTP://repo.example/`): coursier
  compares both, as written, with `http://` and `https://` and takes the
  3xx as its answer (coursier 2.1.0 to 2.1.27; observed with scala-cli
  1.20.0 and Mill 1.1.10) (#135).
- For the builds that resolve with coursier (sbt, Mill, scala-cli, bleep,
  Pants, rules_jvm_external), jvmup no longer sends a `Location`'s userinfo
  as Basic authentication: coursier never sends it, not even after a 401
  (observed with scala-cli 1.20.0) (#140).
- Maven, Gradle and the other builds over Apache HttpClient (Leiningen,
  the Clojure CLI, JBang and Kotlin scripts, the Maven Resolver Ant Tasks,
  the gradle resolver of rules_jvm_external) no longer send the userinfo of
  a redirect's `Location` (`https://token@repo.example/...`) with the
  request the redirect leads to. As Maven 3.8.8 and 3.10.3 and Gradle 9.9.4
  do, it goes only after a 401 that asks for Basic authentication (or at
  once to a host where it was accepted earlier in the build, for the tools
  that keep it: see below) from the
  host and port that `Location` names, percent-decoded, a user alone as
  `user:null`, in the tool's charset, and along a chain of such redirects
  to each host that asks. Whether a 401 asks for Basic authentication is
  read as Apache HttpClient reads `WWW-Authenticate` (`Negotiate, Basic
  realm="r"` in one field does not). Ivy, the JDK's clients and the tools not
  measured never send it (#151).
- For the builds that resolve with coursier, a redirect's `Location` is read
  as coursier reads it with `java.net.URI`: one it cannot parse (a space,
  `|` or `"` in the path, a malformed escape), or whose authority has more
  than one `@`, now fails the lookup instead of being followed; one that does not start with `http://` or `https://`
  once resolved (`http:/path`) is reported as the 3xx with the reason; and
  bytes beyond US-ASCII are asked for as coursier asks for them (#151).
- A saved model whose repository has a `client` value this jvmup does not
  know, or `scalafmt-dynamic` for a tool other than sbt, is now looked up as
  with the tool's usual client in every respect; for the builds that
  resolve with coursier it could follow redirects and send a `Location`'s
  userinfo as coursier does not (#151).
- Maven, Gradle and the other builds over Apache HttpClient (Ivy over
  HttpClient, Leiningen, the Clojure CLI, JBang and Kotlin scripts, the
  Maven Resolver Ant Tasks, the gradle resolver of rules_jvm_external) now
  read a redirect's `Location` as HttpClient does: the first field,
  resolved as RFC 3986 says with `.` and `..` segments removed, path bytes
  beyond US-ASCII read as UTF-8. A `Location` that `java.net.URI` refuses
  (a space in the path) and a redirect back to a URL an earlier redirect of
  the request went to (an empty `Location` included) now fail the lookup
  as `failed to parse the Location header of a redirect` and
  `circular redirect`. The circular check compares whole URLs, userinfo
  and fragment included. A `Location` whose authority has more than one
  `@` (`http://user:pw@a.example@host/`) now fails the lookup as naming no
  host, for these tools and for Ivy over the JDK; jvmup followed it to the
  host after the last `@` (#161).
- Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`)
  now reads the last `Location` field and resolves it as `java.net.URL`
  does: `?t=x` goes to the directory, dot segments stay, and an empty
  `Location` redirects to the same URL until too many redirects (#161).
- The builds that resolve with coursier now read the last `Location` field
  and resolve it as `java.net.URI` does: `?t=x` and an empty `Location` go
  to the directory, and dot segments of a path that starts with `/` stay.
  An empty `Location` was taken as the answer (#161).
- A `Location` whose userinfo has bytes beyond US-ASCII
  (`http://u:p\xC3\xA9@host/`) is now followed for Maven and Gradle, as they
  follow it, instead of failing in Go's HTTP client. After the 401, it is
  sent in each tool's charset (#161).
- Within one build, a `Location`'s userinfo is now kept as each tool keeps
  it. Maven 3.9 (for the whole build) and Maven 3.10 (per repository) send
  it at once to a host where it was accepted. Gradle answers the
  repository's later Basic 401s from that host with it. Maven 3.8 keeps
  nothing. A repository is its ID and URL, so two without an ID do not
  share it. Userinfo sent at once is masked in all output like any
  credentials, and any answer to it (a 403 too) is reported as the answer
  to the `Location`'s userinfo (#161).
- A 401 from a host that a redirect reached after the `Location`'s
  userinfo was accepted is not reported as that userinfo being rejected
  (#161).
- Maven, Gradle and the other builds over Apache HttpClient request a
  redirect's target without its empty path segments, a last one kept
  (`/a//b` as `/a/b`, `/a//` as `/a/`), as HttpClient does. The circular
  redirect check still compares the targets with them (#176).
- Ivy over Apache HttpClient follows 50 redirects of a request, as it does
  in the build; jvmup stopped at 9 (#176).
- Tests: the cleanup tests that check what happens between two passes of a removal, such as `TestRemoveAfterWatchesAWhile`, now act at the pause itself instead of after a sleep, so a slow CI runner no longer fails them. They check more than before: a file that shows up at any of the first four pauses is removed, and the number of pauses is exact. Three other tests that needed something to happen within a second or less now wait for a signal, or have a much longer limit (#199).
- Tests: Mill's launcher script is no longer downloaded once for each integration test, where one rate limit from Maven Central failed several tests at once. The tests use the `mill` on `PATH` when it is that very script (checked by its SHA-256), as on CI. Otherwise they download it once per test run, and try again after a 429, a 5xx or a failed connection, waiting as long as `Retry-After` asks, up to five minutes in all. The Mill versions that script would download, with a single try, are downloaded the same way, once each, to where the script looks for them (#199).
- Tests: a Gradle integration test no longer fails because its temporary Gradle user home cannot be removed. Even with `--no-daemon`, Gradle can run the build in a daemon that goes on closing its caches after the `gradle` command has returned. The tests now wait for that daemon, stop it if it does not end, and leave a folder they cannot remove to the cleanup after the test process (#199).
- Test cleanup: on Windows, two cleanups that ran at once could get in each other's way. While one read a record's folder, the other could not remove it, and the folder stayed behind, empty. While one removed it, the other could not read it, and could leave a path that nothing used any more. A sweep more than a minute later removed them, but `TestRunChildBaseWithPatternChars` and `TestRemoveAtExitLegacy` failed on the folder. A cleanup now opens these folders so that others can still remove them, and tries again for a moment when Windows refuses. A record that another cleanup only looks at is also claimed a moment later, on every system, and a record that cannot be read is no longer taken for an empty one (#199).

## 0.52.0 — 2026-12-23

### Security

- Bazel: in the "Unrecognized option" stop, everything before the last `@` of an option's value is hidden, so a registry password is not shown whatever form the URL has (#171).

### Changed

- Bazel: `WORKSPACE` files are read only when the Bazel version reads
  them: Bazel 7.0 and older always, 7.1 to 7.7 unless
  `--noenable_workspace`, 8 only with `--enable_workspace` in the
  `.bazelrc` files, and 9 and later never. A skipped file with
  `maven_install` rules gives a warning, and a build with nothing else to
  check fails with the reason. Without a version in `.bazelversion` or
  `USE_BAZEL_VERSION`, Bazelisk runs the latest Bazel, which reads no
  `WORKSPACE` (#157).
- Bazel: with Bzlmod on, `WORKSPACE.bzlmod` replaces `WORKSPACE` and
  `WORKSPACE.bazel` when it exists, as in Bazel 6 to 8; with
  `--noenable_bzlmod` it is not read. A `WORKSPACE.bzlmod` or
  `WORKSPACE.bazel` that is a directory counts as missing, and a
  `WORKSPACE` file that Bazel does not read no longer fails the lookups
  when it cannot be read (#157).
- Bazel 6 and older: `MODULE.bazel` is read only with `--enable_bzlmod`
  (or `--experimental_enable_bzlmod`), off by default, also for a release
  jvmup does not know yet, and
  `MODULE.bazel.lock` only with `--lockfile_mode=update` or `error`. Bazel
  6.4 to 6.6 lock files are read as Bazel 7.0's, with Bazel 6's "Lock
  file" messages; 6.0 and 6.1 have none, and the 6.2 and 6.3 lock file
  gives a warning (#157).
- Mill on Windows: a cancelled export (Ctrl-C, SIGTERM) now also stops
  the processes the Mill launcher started after the launcher itself has
  exited. The launcher starts suspended in a Job Object of its own and
  runs once it is in it; ending the job ends every process in it. Only a
  thread that is still the launcher's and was suspended once is resumed;
  anything else fails the run rather than leaving it waiting. When the
  job cannot be made, or the launcher not put in it, `taskkill /T` is
  used as before. Closing the job
  ends nothing, so a daemon that Mill 1.0.0 to 1.0.4 start on Windows
  stays, as before (not run on Windows when this was written; first
  exercised by the Windows CI jobs) (#128).
- Pants: a table name in a config file that no Pants scope can have (a
  capital letter, two dashes in a row, `pants`, a dotted name such as
  `[Coursier.repos]` or a top-level `Coursier.repos = ...`) stops the
  lookups, as Pants' config check fails on it ("Invalid table name"),
  unless `[GLOBAL] verify_config = false` (also in `[DEFAULT]`, an rc file,
  `PANTS_VERIFY_CONFIG` or `PANTS_GLOBAL_VERIFY_CONFIG`, which wins) turns
  the check off. A `verify_config` that is neither true nor false (`7`,
  `" false "`) stops the lookups, as Pants fails on it. A table or option name
  that may be a scope or option of some backend or plugin (`[x]`,
  `a.b = 1`, `[x.y]`, `"repos.add"`) is still read: which ones Pants
  knows depends on its version, backends and plugins (#136).
- Pants: a YAML `@file` flow node that starts with `?` (`{?a: x}`,
  `[? a]`) is read as an explicit key, as libyaml reads it; a `?`
  elsewhere in a flow collection (`{a: ?b}`) stops the lookups, as Pants fails on it
  (#136).
- Pants: a JSON, YAML or TOML boolean that `[GLOBAL] verify_config` or
  `[GLOBAL] pantsrc` reads from an `@file` (`"@v.json:check"`) is now
  the value: `true` keeps Pants' config check on, where jvmup used to take
  any value that is not a string as turning it off. A number, list or
  dict there stops the lookups, as Pants fails on it ("Expected value of
  type bool") (#152).
- Pants: `PANTS_GLOBAL_PANTSRC` and `PANTS_GLOBAL_PANTSRC_FILES` are read,
  and win over `PANTS_PANTSRC` and `PANTS_PANTSRC_FILES`, as in Pants. A
  `pantsrc` that is neither true nor false (`"yes"`, `" false "`) stops the
  lookups, as Pants fails on it; jvmup used to read the rc files (#152).
- Pants: a YAML `@file` map key that is a list or a map (`[[a]: x]`,
  `{?[a]: x}`, `? [a]`) stops the lookups, as Pants fails on it; jvmup
  used to skip the file as YAML it does not read. An explicit key in a
  block map (`? key`, then `: value`, also `- ? key`) is read, for bleep,
  the Kotlin Toolchain and Mill's header too (#152).
- Pants: a tab in a YAML `@file` is read as Pants' libyaml reads it. A
  tab right after a block `-`, `?` or explicit `:` (`-\tx`, `- \tx`,
  `? \tx`), and a tab in a line of blanks or a comment line that no plain
  scalar goes on over (a tab-only line between map entries, after a quoted
  value or after a comment), now stop the lookups, as Pants fails on them;
  jvmup used to read them. A tab before a line of a plain scalar, also in
  a flow collection, is a blank only at a column deeper than the block
  the scalar is in (`k: [a`, then a tab and `b]`, stops the lookups)
  (#166).
- yamlite (Pants, Mill, bleep, Kotlin Toolchain): a list or map that
  starts on the `---` line (`--- - x`, `--- a: b`, `--- ? a`) is not
  valid YAML, as in libyaml, snakeyaml-engine and Pants; jvmup used to
  read it. For Pants it now stops the lookups (#166).

### Fixed

- Integration tests: a test cleanup that removes a large left-over cache no
  longer holds up registrations in parallel test processes. The cleanup
  (a sweep, or the child at the end of a test process) now claims the
  record it removes from, and the lock on the whole records folder is gone.
  A registration writes its entry first and then waits only for a cleanup
  that may remove its own path (#116).
- Integration tests: a cleanup that is stuck, such as in a suspended test
  run, holds up such a registration for two minutes at most, and only once
  per test process. Later registrations report it as an error without
  waiting (#116).
- Integration tests: the cleanup child at the end of a test process no
  longer removes a path that another running test process has registered
  too. The path is removed by the last of them to end. A record that keeps
  such a path stays until a later run (#116).
- Integration tests: records now live in `jvmup-at-exit-<uid>` in the user
  cache folder (`~/Library/Caches`, `~/.cache`, `%LocalAppData%`), not in
  the temp folder. Test processes started with different temp folders now
  see each other's records (#116).
- Integration tests: the checks of which paths are still in use, made by
  the sweep and by the cleanup child at exit, now also compare paths
  through a match that is a link to a folder elsewhere. On Windows, the
  cleanup child keeps the user profile the test process started with
  (#116).
- The `internal/testcache` package builds for `GOOS=js` (#116).
- Integration tests: a registration no longer waits for a cleanup that is
  removing another pattern in the same folder, when the two patterns cannot
  match the same name (such as `a` and `b`). Patterns with wildcards on
  both sides still wait, as they may overlap (#133).
- Integration tests: when two test processes that share a path end within
  about two seconds of each other, neither record is left behind. The child
  that kept the path checks it again for up to two seconds. Before, its
  record stayed, listing a path already gone, until a later run's sweep
  (#133).
- Integration tests: records that older versions of these tests kept in
  `jvmup-at-exit-<uid>` in the temp folder are no longer left behind. Once
  their test processes have ended, the cleanup child moves them into the
  user cache folder and removes what they list there, under claims that
  every registration sees. A path that a record still held in either
  folder lists stays. The old folder itself is left in place (#133).
- Integration tests on Windows: the cleanup child no longer falls back to
  removing without the check of live records when it cannot hold its record
  at start-up. A look at whether a record is held no longer keeps readers
  from opening it or counts them as holders (#133).
- Test cleanup: removing a path left by an ended test process, or a test process's own paths at its end, now takes the lock file of the old records folder in the temp folder. Test binaries from the #102 era take that lock while they register a path, so one that registers a path while it is being removed waits until the removal ends instead of losing the path. The old folder is made (empty) when it is missing, so that the lock can be taken. The earliest versions (#72 era) take no lock and stay unprotected (#146).
- Test cleanup: when a test process's cleanup keeps a fixed path because another running test process also lists it, and that process runs on for more than two seconds, the record is no longer left for a sweep a minute or more later. The record is handed over, listing only the kept path. The next cleanup to end removes the path and the record once no running test process lists it (#146).
- Test cleanup: when the removal of a killed test process's paths keeps some of them, because a running test process also lists them, the record is now handed over and lists only the kept paths. Before, it still listed every path. A later removal could then delete a path that had already been removed and that something had since made again. The next cleanup to end finishes the record once no running test process lists the kept paths, without waiting a minute. A test process's cleanup that finds its record narrowed this way removes only what the record still lists (#156).
- Test cleanup: a registered path whose removal fails, such as a file another process still holds open on Windows, is no longer forgotten. Before, a cleanup that then removed or handed over the record dropped the path, and nothing tried it again. Now the path is kept like a path still in use: the test process's own cleanup tries it again for two seconds, and the record is then handed over listing it, so the next cleanup to end tries again. This has two costs. When a removal fails after the tests have run, the test process exits up to two seconds later. A path that can never be removed, such as a read-only folder, keeps one record for each test process that registered it, with no age limit, and every later cleanup tries it again. Delete such a path by hand, and the next cleanup removes those records (#165).
- Test cleanup: a record with two handed-over lists, which a cleanup killed while handing over a record again can leave on Windows, now counts as handed over. The next cleanup to end finishes it at once, instead of the sweep after the one-minute grace period. It uses the newest list and removes the stale one (#165).
- Bazel: jvmup now finds a lock file's `lockFileVersion` the way Bazel
  does. It takes the first `"lockFileVersion":` followed by digits anywhere
  in the file's text, including in a nested object, with no space before the
  colon. Before, it read only the top-level JSON field, so it could judge
  the lock file's schema differently from Bazel (#129).
- Bazel: a `MODULE.bazel.lock` of the running Bazel's own schema that is
  not valid JSON, such as a merge conflict or a cut-off file, now stops the
  check with Bazel's "Failed to read and parse the MODULE.bazel.lock file",
  and every lookup fails with it. A `lockFileVersion` beyond Java's `int`
  range does the same. Before, jvmup warned and took the root module's
  `bazel_dep`. The stop applies in every `--lockfile_mode` in which Bazel
  reads the file: with `--lockfile_mode=off`, Bazel 7.2 to 9.2 still read
  it, while 7.0, 7.1 and 9.3 or later do not. A lock file of another schema
  is not parsed, as in Bazel. When jvmup cannot tell the exact Bazel version,
  it warns and takes the `bazel_dep` (#129).
- Bazel: with `--noenable_bzlmod` in the `.bazelrc` files, Bazel 7 and 8 do
  not read `MODULE.bazel.lock`. jvmup no longer applies the lock file's stops
  to them, and takes the root module's `bazel_dep`. Bazel 9.0 and later still
  read the file. Also as in Bazel, a byte order mark at the start of the lock
  file is skipped, and a top-level `lockFileVersion` beyond Java's `int`
  range stops the check even when the first match is a nested one (#129).
- Bazel: jvmup now reads `MODULE.bazel.lock` the way Bazel's Gson parser
  does. Comments (`//`, `#`, `/* */`), unquoted or single-quoted names and
  strings, `=` or `=>` after a name, `;` between members, and control
  characters in strings no longer stop the check. Bazel does stop, and so
  does jvmup, at text after the top-level object, at a top-level value
  that is not an object, at a `registryFileHashes` that names a URL twice
  or holds `null`, and at a top-level `lockFileVersion` that Gson cannot
  read as an `int`, in any of its occurrences. With schema 28 (Bazel 8.8
  to 9.3), a null module extension or repository, a null `repoRuleId` or
  a module extension without `generatedRepoSpecs` stops Bazel and jvmup.
  Messages about such values name their kind, not their text. A lock file with no JSON value (only comments, or
  `null`) crashes Bazel 7.7, 8.7 and 9.2, and jvmup stops there too.
  Bazel 8.8 and later treat such a file as another schema (#145).
- Bazel: with `--noenable_bzlmod` in the `.bazelrc` files, Bazel 7 and 8
  do not read `MODULE.bazel` or `MODULE.bazel.lock`. jvmup now reads only `WORKSPACE` for them,
  with a warning. When WORKSPACE is off too (`--noenable_workspace`, the
  default from Bazel 8), the check stops with Bazel's error. Bazel 9
  ignores the option and still reads `MODULE.bazel`. When jvmup cannot
  tell the Bazel version, it reads `MODULE.bazel` and warns (#145).
- Bazel: with `--noenable_bzlmod`, `--lockfile_mode=error` and a Bazel
  version jvmup cannot tell, jvmup now warns instead of stopping, because
  Bazel 7 and 8 do not read the lock file then (#145).
- Bazel: with `--incompatible_use_plus_in_repo_names`, Bazel 7.3.1 to 7.7
  read the lock file schema after their own (14 instead of 13 for 7.7).
  jvmup now does the same (#145).
- Bazel: Bazel 8.8, 8.9 and 9.3 do not use a lock file of their own
  schema when a repository generated by one of its module extensions has
  no `repoRuleId`. jvmup now skips such a file too, and stops with
  `--lockfile_mode=error` (#145).
- Bazel: the `--lockfile_mode=off` warning for Bazel 7.2 to 9.2 now says
  that Bazel checks registry files against the lock file but never
  updates it. jvmup still takes the root module's `bazel_dep` (#145).
- Bazel: a `registryFileHashes` value in `MODULE.bazel.lock` that is
  neither 64 hexadecimal digits nor `"not found"` now stops the lookups,
  as Bazel 7.2 and later crash at it (also with `--lockfile_mode=off`
  where they read the file). A `source.json` recorded as `"not found"` no
  longer counts as the selected rules_jvm_external version, and Bazel 7.0
  and 7.1, which skip the field, no longer stop at it (#157).
- Bazel: a quoted top-level `lockFileVersion` in the decimal digits of
  another script, such as `"٢٨"` or `"２８"`, is read as Bazel reads it,
  not as a lock file Bazel stops at (#157).
- Bazel: a schema 28 lock file (Bazel 8.8 to 9.3) now stops the lookups
  where Bazel stops at it: a map in it that names a key twice or holds
  `null`, a module extension without `bzlTransitiveDigest`, `usagesDigest`
  or `recordedInputs`, a digest that is not Base64, and a value of the
  wrong JSON type, such as `recordedInputs` that are no array or
  `attributes` that are no object (#157).
- Bazel: user information in a Bazel version jvmup cannot tell, such as
  `USE_BAZEL_VERSION=user:password@fork/8.9.0`, is no longer printed in
  warnings (#157).
- Bazel 7.0 and older: `--enable_workspace` or `--noenable_workspace` in
  the `.bazelrc` files stops the lookups, as these versions do not know
  the option (#157).
- Bazel: a `MODULE.bazel.lock` of the schema of Bazel 7.2 to 8.7 or 9.0 and 9.1 is now checked as that release reads it, not only schema 28: the older recorded inputs (`recordedFileInputs`, `recordedDirentsInputs`, `envVariables`, `recordedRepoMappingEntries`), Bazel 7 repositories (`bzlFile`, `ruleClassName`), `facts` from 8.5, and strings as each release reads them. jvmup stops where Bazel stops ("Failed to read and parse the MODULE.bazel.lock file") (#171).
- Bazel: jvmup now stops with "Bazel stops: it crashes at a MODULE.bazel.lock whose ..." where Bazel crashes at a lock file key: an extension ID without `%`, whose `.bzl` file is not a canonical label or whose isolation key is not a module key, or a `selectedYankedVersions` key without `@` or with a version Bazel cannot parse. Duplicate keys are compared as Bazel compares them (#171).
- Bazel: a `lockFileVersion` beyond Java's `int` is now reported as a crash for Bazel 6.4 to 7.1, which do not catch the error, not as a stop (#171).
- Bazel: jvmup now stops with Bazel's "Unrecognized option" message at the first `.bazelrc` option it reads that the Bazel version does not know. For example, `--incompatible_use_plus_in_repo_names` is known only from Bazel 7.3, `--lockfile_mode` from 6.2, `--enable_bzlmod` from 6.0, `--registry` from 5.0. Such an option no longer turns Bzlmod on or sets the lock file mode (#171).
- Bazel: Bazel 5 now reads `MODULE.bazel` only with `--experimental_enable_bzlmod` and has no lock file. Bazel 4 and older never read `MODULE.bazel` (#171).
- Bazel: `always` lines in `.bazelrc` files are now skipped for Bazel before 6.3, 0.x included, as Bazel skips them (#171).
- Mill 1.0.x: a cross module of two axes (`cr[a,x]`) no longer makes the
  export fall back to `mvnDeps` only with a "Mill task listing failed"
  warning. Inside the `{a,b}` selector, such a cross segment is now
  selected as `cr[__]`, every value of that cross module, which shows the
  same tasks; Mill split the path at its comma (checked with Mill 1.0.0
  and 1.0.6; Mill 1.4.1 names these paths `cr.a.x` and is not affected)
  (#128).
- Pants: in a TOML file a dotted key (`a.b = ...`) and a quoted key with a
  dot (`"a.b" = ...`) are two keys, as in Pants: `@f.toml:a.b` reads the
  dotted one. jvmup used to keep only one of them, so the trail could fail
  or read the wrong value, and a quoted `"repos.add"` in `pants.toml` was
  taken as an edit of `repos` (#122).
- Pants: a CRLF line break inside a TOML multi-line string is read as a
  line feed, as in Pants. jvmup used to keep the carriage return (#122).
- Pants: a TOML `[[array]]` of tables is read as an array of tables, as in
  Pants. jvmup used to read it as one table holding the last table's keys,
  so `[[coursier]]` set `[coursier]` options and `[[coursier.repos]]` with
  `add = [...]` added repositories, where Pants fails; and a `%(name)s`
  placeholder without a value in an earlier table of the array was missed
  (#122).
- Pants: a config file (`pants.toml`, an rc file or a `PANTS_CONFIG_FILES`
  file) whose top level holds a value that is not a table (`x = 1`,
  `[[x]]`) fails as in Pants ("Expected the config file to contain tables
  per section"): jvmup fails on `pants.toml` and rc files, and stops the
  lookups for a `PANTS_CONFIG_FILES` file. The message names the value's
  type, not the key. jvmup used to read the file (#122).
- Pants: an `@file` that is not UTF-8 (JSON, plain text, as already YAML
  and TOML) stops the lookups, as Pants fails on it. jvmup used to read a
  JSON or text file with the invalid bytes replaced (#122).
- Pants: a YAML `@file` that libyaml refuses stops the lookups, as Pants
  fails on it: in a flow collection a `:` inside a plain scalar followed
  by one of `,?[]{}` (`[a:]`, `{a:?}`, `[a :,b]`), a key whose `:` is on a
  later line, and a key whose `:` comes more than 1024 bytes after its
  start (also across a carriage return, NEL, LS or PS, which libyaml takes
  as line breaks) (#122).
- yamlite (Pants, Mill, bleep, Amper): a flow collection over many lines,
  a plain scalar folded over many lines, and a flow map with many keys
  are read in linear time. A 1.7 MB flow list over 100,000 lines took
  about 48 seconds; it now takes well under one (#136).
- Pants: in a YAML `@file`, a carriage return, NEL, LS and PS are line
  breaks everywhere, as in libyaml: `[a<NEL>b]` is `a b`, an LS or PS in
  a folded scalar is kept, and each blank line in a folded scalar is a
  line feed. A quoted scalar or a flow collection may go on over lines
  at any indentation, a quoted flow scalar over lines keeps a `#` in it,
  and a double-quoted scalar may escape its line break. Block scalars
  keep the LS or PS of a blank line and blank lines before their first
  line. jvmup used to stop on these or read other values (#136).
- yamlite (Pants, Mill, bleep, Amper), as libyaml 0.2.5, SnakeYAML 2.5
  and snakeyaml-engine 3.1.1 read YAML: a `#` right after a token that is
  not a plain scalar starts a comment (`[a,#c`, `"a"#c`, `[a]#c`); a
  comment ends a plain scalar, so a line after it (`[a # c` then `b]`, a
  comment line inside a folded scalar) is not valid YAML; a quote after
  text in a flow collection is text; a quoted scalar may go on over lines
  in a block map or list too, with a `#` or a `%` at column 0 in it as
  text; `|+` keeps the blank lines at its end, and the blanks past a
  block scalar's indentation on a blank line are text; a document that
  is a plain scalar or flow collection may go on at column 0, and a
  scalar below its key over lines indented less than its first; blank
  lines in a folded plain scalar are line feeds; a list item on a key's
  line (`'s': - x`) and a plain scalar or key that starts with `,`, `]`,
  `}` or `%` are not valid YAML. A comment less indented than a
  block scalar ends it, a list item or explicit key after a tab on a key's
  line (`a: -\tx`) is not valid YAML, and a comment after the node on the
  `---` line is read. jvmup used to read other values or stop on valid
  YAML (#152).
- yamlite (Mill, bleep, Amper): a flow key whose `:` is on a later line
  or more than 1024 characters after its start, and a `:` followed by a
  blank in a later line of a scalar over lines, are not valid YAML, as in
  snakeyaml-engine; jvmup used to read them (#152).
- Pants: with libyaml, a `#` right after the `?` of an explicit flow key
  (`{?#c`) or a block scalar header (`|#c`) starts a comment, a tab where a block scalar's
  indentation is expected is not valid YAML, a tab before a line of a
  flow collection is a blank, and a block scalar at the
  end of the file without a line break ends without one (#152).
- yamlite (Mill, bleep, Kotlin Toolchain), as snakeyaml-engine 3.2 reads
  YAML: a tab right after a `-`, `?` or `:` indicator, or after the spaces
  that indent a value below its key, is a blank (`-\tx` and `-\t x` are
  list items, `? \tx` an explicit key, `a:` then `  \tx` the value `x`), but not
  before a list item or a key; a line of blanks with a tab is skipped, but
  not right after a block scalar; and a tab before a line of a plain
  scalar, also in a flow collection (`[a`, then two spaces, a tab and
  `b]`), ends the scalar, so the line after it is not valid YAML (#166).
- yamlite: a tab between a quoted key and its `:` (`"a"\t: x`), or
  between the `:` and the value, is a blank, as in libyaml and
  snakeyaml-engine; such a line was not read as a map entry (#166).
- Docs: the Kotlin Toolchain section says which YAML parser the toolchain
  uses (IntelliJ's, which reads some files that are not valid YAML) and
  that jvmup stops with an error on those; the libyaml 1024-byte key limit
  is the one Pants applies (#166).
- YAML (Pants `@file`s, `bleep.yaml`, Amper files, Mill build headers): a
  `...` line before the document, or with text after it, and a `...` line
  inside a multi-line quoted scalar or flow collection, are no longer read
  as text or as an empty document. libyaml and snakeyaml-engine refuse
  them, so Pants stops on them (checked with Pants 2.33.2) (#180).
- YAML: `--- ...` is now the scalar `...` rather than an empty document,
  and a scalar whose first line ends in `:` and goes on below a blank line
  (`url: a:`, a blank line, `  b`) is no longer read; Pants stops on it
  (#180).
- Pants: an `@file` with a map key inside a value (`url: a: b`) now stops
  the lookups as Pants does ("not valid YAML") instead of being skipped
  with a warning that jvmup does not read it (#180).
- YAML: a block scalar may start at the column of its key or `-` (`url:`,
  then `|-` on the next line), as libyaml, snakeyaml-engine and Pants read
  it; jvmup used to fail on it (#180).
- `bleep.yaml`, Amper and Mill YAML, as snakeyaml-engine 3.2 reads it:
  - no longer read: a line starting with `---` inside a plain scalar
    (`a`, then `---x`), a `-` or `?` before `,` or `]` in a flow
    collection (`[?]`, `[a: -]`), a key with an anchor or tag
    (`&a x: y`, which was read as the key `&a x`; a line that holds only
    an anchor, alias or tag where a key is expected is not valid YAML, as
    before), and a block scalar
    whose first lines are blank lines deeper than the next line;
  - now read: a scalar after an explicit key that has ended, as its value
    (`? 'a'` then `  b`, `? a # c` then `  b`, `? 'a' b`, `? 'a' 'b #c'`),
    and a flow explicit key (`[? a]`, `{? a: b}`) (#180).
- Pants: a flow collection used as a block map key (`- [a]: x`) now stops
  with "has a map key that is not a string", as other non-string keys do
  (#180).

## 0.51.1 — 2026-12-23

### Fixed

- Gradle: an included build whose settings script moves its root project (`rootProject.projectDir = file('core')`) is now matched by its settings directory. It is named as the includer names it (`:lib`, not `:core`), and it no longer gets a false "was not configured" warning. When Gradle fails, it no longer counts as a build that had not reported its credentials.
- Gradle: jvmup now finds the files the init script writes (nested exports, credentials, masked values, problems) even when the temp folder's path holds `[` or `]`. Before, a credential could be missed in that case and stay unmasked in Gradle's output.
- Gradle: when the main build fails in its own configuration, the closing note no longer names an included build that did not fail (`jvmup: Gradle failed before it reported ...`). What that build reads is still masked, and the credentials it resolved are now masked too.
- Gradle: when Gradle reports no credentials, a qualified version under a bare Groovy name (`2.5-Winter2024`) stays visible only when the property's name says it is a version (`guavaVersion`, `kotlin_version`). Plain dotted numbers stay visible under any name. A bare-named value that is the name of a project folder of the build, such as a project name used as `rootProject.name = appName`, is no longer masked.
- Mill 1.0.x: header values (`//| repositories:`) are now read as Mill puts them in through Java's `appendReplacement` (`\x` gives `x`, `$1` a group). `WORKSPACE` comes only from the environment. A value Mill would fail on, or one that names `MILL_VERSION` when the Mill version is unknown, leaves the header unread.
- Mill: when Mill fails or is stopped and its version is unknown, the text on each side of `${MILL_VERSION}` in `mill-jvm-opts` and `mill-opts` values is masked, each part on its own. Before, `${MILL_VERSION}` was put in as an empty string.

## 0.51.0 — 2026-12-23

### Fixed

- Bazel: a `.bazelrc` stop (such as a `BAZELRC` file or an `import` that
  cannot be read) is now reported before the lock file's stop in
  `jvmup check` and `check --model`, because Bazel's client reads the
  `.bazelrc` files before the server reads `MODULE.bazel.lock`. Before, the
  lock file's stop that the check or the model kept was reported instead
  (#118).
- Bazel: without an exact Bazel version and without
  `--lockfile_mode=error`, jvmup now checks the lock file's schema where
  it can tell. A lock file without `lockFileVersion` is not used. Nor is
  one of an older schema than the newest known release reads, for a
  track `N.x`/`N.*` (that track's newest) or for `latest` or no version
  set (the newest overall). In those cases jvmup warns and takes the root
  module's `bazel_dep`. `bazelbuild/` before a version counts as Bazel's
  own, as in Bazelisk. For other selectors (`latest-N`, release
  candidates, forks, local binaries, or after a Bazelisk stop), jvmup
  keeps the lock file's rules_jvm_external version. When that version is
  above the `bazel_dep`, it warns that it cannot tell whether Bazel reads
  the lock file (#118).

## 0.50.0 — 2026-12-23

### Changed

- Mill: when the `--version` probe of a `--command` or a `mill` on `PATH`
  fails, the version the build pins no longer chooses the flag that runs
  Mill without a daemon: the commands get `-i` first, as for a Mill of
  unknown version. With `MILL_VERSION=0.12.17` over a pin of 1.4.1 and
  `--no-daemon` in `.mill-opts`, Mill 0.12 no longer starts its server
  (checked with Mill 0.12.17 and 1.4.1). The pin is still the reported
  tool version. When the meta-build cannot be shown then, the build
  header is read as for Mill 1.0.x, except for values that use
  `$MILL_VERSION`, which a pin later than 1.0.x does not give (#112).
- Mill: a Mill of unknown version that refuses `-i` next to the build's
  `mill-opts` `--no-daemon` is refused once per export; the later
  commands get `--no-daemon` at once (checked with Mill 1.4.1) (#112).

### Fixed

- Mill on Windows, version unknown: the `showNamed` runs no longer hold
  commas, which `mill.bat` turned into spaces, so the export no longer
  falls back to `mvnDeps` only with a "Mill task listing failed" warning.
  Each task name is shown in a run of its own (`__.mvnDeps`, ...), which
  selects the same tasks (checked with Mill 1.0.0, 1.0.6 and 1.4.1;
  `mill.bat` itself through the test double only) (#112).

## 0.49.0 — 2026-12-22

### Added

- Ivy (Ant, Groovy Grape, sbt with `useCoursier := false`) now answers a
  proxy's 407 as Ivy does. Over the JDK: `-Dhttp.proxyUser` and
  `-Dhttp.proxyPassword` (empty when not set), for http and https
  repositories, never `-Dhttps.proxyUser`; sent after the 407, in the
  charset it asks for, then with every request through that proxy; not
  through a tunnel while `jdk.http.auth.tunneling.disabledSchemes` names
  Basic (the default). Over Apache HttpClient: Ivy's `<credentials>` entry
  for the proxy's host (lower case) and the 407's realm, only for a
  repository whose host has an entry. A 407 says why nothing was sent
  (checked with Ivy 2.6.0 over JDK 21 and 25 and over HttpClient 4.5.14)
  (#111).
- Mill, Ant, Groovy scripts, sbt's Ivy and Bazel's coursier resolver read
  `-Dhttp.auth.preference`, as `HttpURLConnection` does: `basic` answers a
  repository or proxy that also offers Digest with Basic, and
  `negotiate`, `spnego` or `kerberos` means nothing is sent (checked with
  JDK 21 and 25 and Mill 1.4.1; scala-cli ignores it, as it does) (#111).

### Changed

- Mill, scala-cli, Pants and Bazel's coursier resolver no longer send proxy
  credentials with the first request: they go in answer to the proxy's
  407, in the charset it asks for, and then with every later request
  through that proxy, to any repository, as the JDK keeps them (checked
  with Mill 1.4.1, scala-cli 1.20.0 and JDK 21 and 25, plain and CONNECT)
  (#111).

### Fixed

- Ivy: `<credentials>` hosts (in `ivysettings.xml` and sbt's credentials)
  keep their case and are matched case-sensitively, as Ivy keys them; over
  Apache HttpClient, the entry must be in lower case. An entry that
  differs only in case is not sent and the 401 says why (checked with Ivy
  2.6.0 over the JDK and HttpClient 4.5.14) (#111).

## 0.48.0 — 2026-12-22

### Fixed

- A relocation field that mixes a `${...}` placeholder with text, such as
  `<version>${project.version}-new</version>`, is now resolved as Maven
  resolves it, so the `(moved to …)` label and the JSON `relocation` object
  show the new version instead of the old one. Properties from the POM and
  its parent POMs and `${project.artifactId}` are resolved too. A
  placeholder that cannot be resolved still keeps the original value
  (#113).
- An unprefixed `${version}`, `${groupId}` or `${artifactId}` in a POM is
  now overridden by a property of the same name, as in Maven, for
  relocations, `<prerequisites><maven>` and the Scala library version
  (#113).

## 0.47.0 — 2026-12-22

### Changed

- Maven builds use one transport decision for retries, credential
  encoding, `<httpConfiguration>` headers, query strings and JVM proxies.
  On Maven 3.9 and 3.10, `maven.resolver.transport=wagon` with a Wagon
  option Maven cannot load now reads the repository as Maven does, with
  the native transport, instead of sending nothing; a
  `maven.resolver.transport` value Maven rejects (such as `WAGON`) is
  reported as not sent (#110).
- A Maven that runs on Java 8 no longer takes options from
  `JDK_JAVA_OPTIONS`, which Java 8's launcher ignores. The Java version
  comes from `mvn -v`, else from the `release` file of `JAVA_HOME`; when
  neither is known, Java 9 or later is assumed (#110).
- Bazel builds with rules_jvm_external's maven or gradle resolver are
  retried as that resolver does. From 7.1 the maven resolver asks an HTTP
  500, 502, 503 or 504 again after 0.5, 1, 1.5 s and so on, and a failed
  connection up to 4 attempts in all. Before 7.1 it follows
  maven-resolver's native transport with the pin JVM's retry options. The
  gradle resolver follows Gradle's retries. Before, these builds were
  asked once (#110).

## 0.46.1 — 2026-12-22

### Fixed

- sbt Play: a declaration now counts only for the projects that can get
  that setting, as sbt applies it. A project definition
  (`lazy val api = project.settings(...)`, `Project("api", ...)`) counts
  for its own project. Any other statement of a `.sbt` file counts for the
  project based in that folder (on sbt 2, which adds the bare settings of
  the root folder's `.sbt` files to every subproject, for every project).
  Statements that name `ThisBuild`, `Global`
  or another project's scope count for every project, as do shared `val`s
  and the files of `project/`. So when another project writes
  `"play-server" % "3.0.12"`, the `play-server` that Play's plugin adds to
  a Play project is reported as managed by the plugin, and is no longer
  checked as an update of its own (#107).
- sbt Play: names in versions are now looked up as Scala and sbt bind
  them. `Versions.pekko` is the `pekko` of `object Versions` (also when
  nested, in a package, or imported under another name), not a `pekko` of
  another object. A plain name first takes a `val` of the block around it,
  then an import by name, then a wildcard import (of `PlayVersion` or of an
  object of the build), then a plugin's `autoImport`. A `val` in another
  object or block no longer hides `import play.core.PlayVersion._`. The
  `val`s of a `.sbt` file count only in that file. sbt applies a `.sbt`
  file's imports to the whole file. Only `play.core.PlayVersion` counts as
  Play's, so an object of the build that is also named `PlayVersion` does
  not. A name that a selector hides (`import Deps.{pekko => _, _}`) is not
  taken from that wildcard import. Only the `autoImport` object of an
  `AutoPlugin` is imported. Quoted project names
  (`` lazy val `web-app` = project ``), Scala 3 `import x.*` lines and
  CRLF files are now read correctly (#107).
- sbt Play: a project's files are matched however the folder is named.
  `/var` and `/private/var` on macOS, or a Windows short name against the
  long one, no longer cause a `.sbt` file to be read twice or missed for
  its project (#107).

## 0.46.0 — 2026-12-21

### Fixed

- Pants: a TOML file (`pants.toml`, an rc file, a `PANTS_CONFIG_FILES`
  file or an `@file`) that defines a key or table twice (`a = 1` then
  `a = 2`, `[x]` twice, `[x.a]` after the dotted key `x.a.b`) is invalid,
  as in Pants. jvmup used to take the last value (#108).
- Pants: a control character other than tab in a TOML string, comment or
  bare value (a number, boolean or date),
  a carriage return that is not before a line feed, and text that is not
  UTF-8 make the file invalid, as in Pants. jvmup used to keep the
  character (#108).
- Pants: TOML arrays and inline tables nested up to 79 deep, and keys and
  table names of up to 79 parts, are read, as Pants reads them. Before,
  nesting deeper than 64 failed jvmup in `pants.toml`, skipped a
  `PANTS_CONFIG_FILES` file with a warning, and stopped the lookups in an
  `@file`. One level more than 79 is invalid TOML, as in Pants (#108).
- Pants: a byte order mark at the start of a TOML file is skipped, as in
  Pants. jvmup used to fail on it (#108).
- An empty YAML map key (`{: x}`, `: x`) and a flow scalar that starts
  with `:` (`[:x]`) are invalid YAML, as in Pants, SnakeYAML and
  snakeyaml-engine. jvmup used to read them with an empty key or as text
  (#108).

## 0.45.0 — 2026-12-21

### Changed

- sbt 1.13.2 and later 1.x: a 408 or 429 is retried without sbt's
  credentials, and a 503 after a second, as coursier 2.1.26 does. Before,
  jvmup sent the held-back credentials after a 408 or 429 and did not
  retry, as for sbt 1.13.1 (observed with sbt 1.13.1 and 1.13.2) (#104).
- Mill before 1.4.0, scala-cli before 1.20.0, bleep, Pants and Bazel's
  coursier resolver (coursier before 2.1.27) are now treated as their
  coursier: a coursier entry whose host has a port or a scheme never
  matches, an inline `COURSIER_CREDENTIALS` value with such a line is
  ignored whole (a 401 says so), and a `~/.netrc` machine with a port
  stops rules_jvm_external's coursier; with a coursier 2.1.27 in place of
  rules_jvm_external's, `~/.netrc` entries go over HTTPS only. Before
  2.1.26 (Mill before 1.3.0, scala-cli before 1.18.0, rules_jvm_external,
  Pants' default coursier), jvmup also sends the extra request without
  credentials that their coursier sends (observed with Mill 1.1.10 and
  1.4.1) (#104).
- Coursier entries, and sbt's credentials, are matched in the same case
  for the tools that read them with coursier or sbt's Ivy: an entry for
  `Repo.Example` no longer goes to `repo.example`. The sbt export keeps
  the case of sbt's credentials, credentials files of `~/.sbt` for one
  host in two cases are both kept, and a 401 says why such an entry was
  not sent (observed with sbt 1.13.1 and 1.13.2, and Mill 1.1.10 and 1.4.1)
  (#104).

### Fixed

- sbt-scalafmt before 2.6: the scalafmt lookup sends coursier's entries
  after a 408 or 429 under any sbt, as scalafmt-dynamic's coursier
  (2.1.24) does, and retries no HTTP answer, as that coursier; its 401
  names coursier's credentials and the entries that coursier skips
  instead of saying that sbt does not send them (#104).

## 0.44.0 — 2026-12-21

### Changed

- Gradle: the proxy's credentials (`systemProp.http(s).proxyUser` and
  `proxyPassword`) now wait for the proxy's 407, on CONNECT tunnels too,
  as Gradle 9.9.4 does; a proxy that never asks never sees them. The 407
  is read as Apache HttpClient 4.5 reads it, and a 407 that jvmup does not
  answer says why. A repository with credentials of its own keeps the proxy's
  answer for its later requests; one without, or with only a user and
  password in its URL, waits for a new 407 at each request (#105).

### Fixed

- Mill, scala-cli, Pants and Bazel: a proxy's 407 that names no charset,
  after one that asked for UTF-8, is answered in ISO-8859-1 again, as the
  JDK answers each 407 in that 407's own charset; before, jvmup kept
  sending UTF-8 (#105).
- Proxy credentials are sent again after a 407 only when its charset
  changes their bytes: a CONNECT or `http://` request that was answered in
  UTF-8 and then refused no longer sends one more identical request (#105).

## 0.43.0 — 2026-12-21

### Fixed

- Bazel: `jvmup export` now checks `MODULE.bazel.lock` also when Bazelisk
  stops at the version selector (a `USE_BAZEL_FALLBACK_VERSION=error:...`
  fallback, or a version it cannot parse). With `--lockfile_mode=error`,
  also when only the `BAZELRC` files the latest Bazel reads give it or a
  `try-import-if-bazel-version` may, the model records a stop for a Bazel
  version not known, with Bazelisk's reason, so `check --model` no longer looks dependencies up against a
  lock file Bazel may refuse once the selector is fixed; export the model
  again then. While Bazelisk still stops, its own stop is reported first
  (#106).
- Bazel: Bazelisk's `USE_BAZEL_FALLBACK_VERSION=warn:...` warning is kept in
  the report when Bazelisk then stops at that version, and when Bazel
  stops later (at a `.bazelrc` or the lock file). Before, only the stop was
  reported. Bazelisk's stop and warning no longer need a home folder
  (#106).
- Tests no longer depend on the developer's JVM option variables
  (`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `JAVA_OPTS`, `COURSIER_OPTS`,
  `SBT_OPTS`, `GRADLE_OPTS`, `MAVEN_OPTS`) or on a `.bazelversion` or
  `.bazeliskrc` above the temporary folder in the command tests (#106).

## 0.42.0 — 2026-12-21

### Fixed

- Gradle: when Gradle fails while an included build or `buildSrc` it had started to configure has not reported its credentials, the values that build's files read by name are now masked, and the log ends with a note that names it (`jvmup: Gradle failed before included build lib reported ...`). This covers an included build whose settings script throws (the export fails) and one that only jvmup's `:help` configures and that fails after the main build reported (the export is kept, with a warning). Before, a value such as one from the included build's own `gradle.properties` was printed as is.
- Gradle: a version number that a Groovy build script names bare (`kotlin_version=2.0.21` used as `$kotlin_version`) is no longer masked when Gradle reports no credentials, unless the property's name is password-like.
- Gradle: a stopped run also masks what an included build reads when the settings script includes it by a path jvmup cannot read (`includeBuild(dir)`), as long as Gradle had started to configure it.
- Mill: when Mill fails or is stopped before jvmup's plugin reports credentials, `${VAR}`, `$VAR` and `$$` in `mill-jvm-opts` are put in as Mill's launcher does before the values are masked, and the `-D` options of `mill-opts`, which also set system properties for the build, are masked too.
- All tools: when a build tool reports no credentials, only the token-like segment of a URL that a build reads is masked (`https://dl.example/***/maven/`), also where it is printed alone, and so is the base64 of the whole URL. A segment counts as a token when it mixes letters and digits as a random string does, so `maven-releases-2024` no longer hides the URL, and tokens of 10 to 15 characters (`a8F3k2Lq9Z`) and UUIDs are found. A token of 16 to 23 characters with a single change between letters and digits (`0123456789abcdefgh`) is no longer found.

## 0.41.1 — 2026-12-21

### Fixed

- Integration tests: the cleanup child's sweep of records left by killed
  test processes no longer removes a path that a running test process has
  registered too. A match of an ended record is left when it is, holds or
  lies in what another unclaimed record lists (one still held, made under
  a minute ago, or the sweeping child's own). Paths are compared with
  links resolved, and a listed link also by its own name. That ended
  record is kept until a later sweep finds the path no longer listed.
  Ended records that list the same path still remove it. When the records
  cannot be read in full, the path is kept. A sweep checks and removes
  under a lock (`.lock` in the records' folder) that a registration also
  takes, so a fixed path registered before it is used is not removed
  while in use. After two minutes without the lock, a sweep stops and
  keeps the records, and a registration is written anyway. Only test processes that register a fixed path, not a new
  temporary one, were affected (#102).

## 0.41.0 — 2026-12-19

### Fixed

- Ant: Ivy's client comes from the Ivy definition that runs last before the
  first Ivy task, in the order Ant runs: top-level definitions first, then
  those in the targets that run. Before, the first Ivy definition in the
  files counted, also one in a target that never runs (#97).
- Ant: a target's `if` and `unless` see only the properties set outside
  targets and in the targets that ran before it, the first to run winning;
  within a target, only those set before the definition. Before, a property
  set in any target counted, in the order the targets are written (#97).
- Ant: under `ant.reuse.loader`, a `<script>`, `<scriptcondition>`,
  `<scriptselector>`, `<scriptmapper>` or `<scriptfilter>` with a
  `classpathref`, and XSLT's `<factory><attribute classloaderforpath>`, make
  the shared loader `ant.loader.<id>` when they run first, also outside
  targets (#97).
- Ant: `ANT_OPTS` (and `JDK_JAVA_OPTIONS`) are read for the JVM's proxy
  properties and `http.maxRedirects`; `ANT_OPTS` wins, as the `ant` script
  puts it last (#97).
- Maven 3.9.2 and later: `-s`/`-gs` values expand `${env.*}`, `-D` user
  properties (from `MAVEN_ARGS`, `MAVEN_CONFIG`, `.mvn/maven.config`),
  `MAVEN_OPTS` and `.mvn/jvm.config` system properties, and
  `${session.topDirectory}`, as `MavenCli` does. A value that names itself
  stays as written, and expansion stops at 64 KiB (#97).
- Maven: `.mvn/jvm.config` and `.mvn/maven.config` are read from the
  nearest folder with `.mvn` (or `MAVEN_BASEDIR`), also when jvmup runs in a
  module; a Unix JAR-based `mvnw` starts from its own folder (#97).
- Maven before 3.10.1 on Unix: a quoted word in `MAVEN_ARGS` or
  `MAVEN_CONFIG` is cleaned as `MavenCli` cleans it, an unclosed quote
  running on to the end, and glob patterns expand against the project
  folder, as the unquoted `${MAVEN_ARGS}` in the `mvn` script does (names
  that start with a dot left out) (#97).
- sbt with `useCoursier := false`: `-Dhttp.maxRedirects` given to sbt's JVM
  sets the redirect limit for its repositories (#97).
- Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`): a
  `401` answered with credentials counts against the same budget as
  redirects, as `HttpURLConnection` counts it; when the budget runs out the
  `401` stays the answer; the same goes for the retry a challenge for
  UTF-8 asks for (#97).

### Security

- Maven: password-like `-D` options in the base folder's `.mvn/jvm.config`
  and `.mvn/maven.config` are masked in jvmup's output also when jvmup runs
  in a module below it (#97).

### Added

- Ant: a warning when a definition in a target that Ant does not run by
  default makes Ivy's shared class loader with a class path that gives Ivy
  the other HTTP client: running that target by name first changes the
  client (#97).

## 0.40.2 — 2026-12-19

### Fixed

- A relocation whose `<distributionManagement><relocation>` group, artifact
  or version is not a Maven coordinate, such as text with a tab, a newline
  or a `|` in it, is now ignored. It no longer breaks the table row with a
  `(moved to …)` label or reaches the JSON `relocation` object. Versions
  such as `7.4.17.Final`, `1.0.0.RELEASE` and `r09` are still reported
  (#100).

## 0.40.1 — 2026-12-19

### Fixed

- Mill: a cancel that comes after Mill's launcher has exited, while a
  process it started still holds its output, now fails the export and, on
  Linux and macOS, stops that process. Before, the run counted as a
  success once the output wait ran out, and the process kept running
  (#99).
- Mill: a cancel during the Mill version check now ends the export at
  once, with an error that names the check. Before, the export went on to
  the task listing (#99).
- Mill: when the Mill version cannot be found and the build's `mill-opts`
  hold `--no-daemon`, Mill now runs with `-i` first, and Mill 1.x, which
  refuses the two flags together, runs the command again with
  `--no-daemon`. Before, `--no-daemon` came first, and Mill 0.12 read it as
  a task and started its server, which kept running (#99).

## 0.40.0 — 2026-12-18

### Fixed

- Ivy over Apache HttpClient (Ant with HttpClient on Ivy's class path): a
  Basic challenge that RFC 9110 calls malformed is answered, as HttpClient
  4.5 answers it, with the realm HttpClient reads: a quoted realm without
  its end runs to the end of the header, of a realm given twice the last
  counts, and a value runs to the next comma or semicolon outside quotes.
  Before, jvmup sent nothing (checked with Ivy 2.6.0 and HttpClient
  4.5.14) (#98).
- Ivy (Ant, Groovy Grape, sbt with `useCoursier := false`): a realm that
  is empty or only white space, in the challenge (`realm=" "`) or in a
  `<credentials>` entry, is no realm, as Ivy keys it; such a challenge
  gets the entry without a realm (checked with Ivy 2.6.0 over the JDK and
  HttpClient, and sbt's Ivy) (#98).
- Ivy and the tools that resolve with coursier: a realm with non-ASCII
  bytes is read as Java reads it, one ISO-8859-1 character a byte, so the
  UTF-8 bytes of `é` ask for the entry for `Ã©`, not the one for `é`
  (checked with JDK 21 and 25, Ivy 2.6.0, HttpClient 4.5.14 and scala-cli
  1.20.0) (#98).
- Mill and Bazel's coursier resolver: `jdk.http.auth.proxying.disabledSchemes`
  and `jdk.http.auth.tunneling.disabledSchemes` now also remove schemes
  other than Basic from the proxy's 407. With Digest disabled, a proxy that
  offers Digest and a Basic challenge with `charset="UTF-8"` gets the
  credentials once more as UTF-8, as the JDK sends them (checked with JDK
  21 and 25) (#98).
- Ivy over Apache HttpClient: a Digest challenge whose algorithm is a name
  or alias Java accepts (`SHA256`, `sha3-256`, `SHA-512/256`) is taken as
  answered with Digest, as HttpClient answers it, so no Basic credentials
  are sent and the 401 says why (checked with Ivy 2.6.0 and HttpClient
  4.5.14 on JDK 21) (#98).

## 0.39.0 — 2026-12-18

### Changed

- Retries now repeat the request of a redirect chain that failed, as the
  build tools do: Maven's transports send a hop that got no answer again
  and ask a retried status of the hop that answered it, not the
  repository; the JDK re-send under coursier is per hop, while coursier's
  own retries still start over (#93).
- Gradle builds are retried as Gradle does: 3 attempts, after 1 and 2 s,
  for an HTTP 5xx, 408 or 429 or a refused, reset or closed connection or
  a timeout, each with its HttpClient's 3 re-sends at once;
  `org.gradle.internal.repository.max.tentatives` and `initial.backoff`
  are followed. Before, Gradle builds were asked once (#93).
- Leiningen, Clojure CLI, JBang and Kotlin script and Maven Resolver Ant
  Tasks lookups get maven-resolver's default retries: 3 re-sends at once,
  and HTTP 429 and 503 (also 502 and 504 for scripts) asked again after
  the `Retry-After` or 5, 10 and 15 s. Repositories read through Ivy are
  still asked once (#93).
- Maven 4.0.0-alpha-9 to rc-5, which read repositories with the JDK
  transport unless `maven.resolver.transport` names another, are retried
  as that transport does: once more after a closed or refused connection,
  no status asked again (#93).
- Wagon's `maven.wagon.http.retryHandler.class` and
  `retryHandler.nonRetryableClasses` are followed; a handler class jvmup
  does not know is asked once, saying so (#93).

### Fixed

- Maven: a repository whose retry options Maven refuses (a negative
  count, interval or `intervalMax`, a `serviceUnavailable` entry that is
  not a number, an unknown `retryHandler.name`, or on Maven 3.8 a Wagon
  class or a status strategy count that Wagon cannot load) is no longer
  asked: jvmup reports it as not sent, naming the option but not its
  value. From Maven 3.9, where Maven then falls back to its native
  transport, jvmup sends nothing and says so (#93).
- Maven: a retried status is counted per redirect hop, and once a
  request's re-sends at once were used up, the next requests to that
  repository are sent once (#93).
- Maven: `JDK_JAVA_OPTIONS` is read for Maven's JVM, after
  `JAVA_TOOL_OPTIONS` and before `.mvn/jvm.config` and `MAVEN_OPTS`, for
  retry options and proxy settings (#93).
- Go's own re-send of a request on a reused connection no longer goes
  beyond the tool's retry count: it is turned off over `http://` and
  counted as one of the tool's re-sends over `https://` (#93).

## 0.38.0 — 2026-12-18

### Fixed

- Pants: a `key: value` item of a YAML flow list (`[key: value]`) in an
  `@file` is read as a map of one entry, with the same key rule as other
  nested maps, instead of skipping the file as YAML jvmup does not read
  (#95).
- Pants: a key that repeats in a YAML or JSON `@file` takes its last
  value, as in Pants, instead of stopping the lookups as invalid YAML. A
  `null` or a value Pants refuses under a key that a later entry replaces
  still stops the lookups, as it stops Pants (#95).
- Pants: TOML strings in `pants.toml`, rc files, `PANTS_CONFIG_FILES`
  files and `@file`s are read as TOML 1.0, as Pants 2.33 reads them. An
  escape TOML 1.0 does not have (TOML 1.1's `\e` and `\xHH`, `\q`, a
  surrogate `\uD800`) makes the file invalid instead of being kept as
  text. A `PANTS_CONFIG_FILES` file that is not valid TOML now stops the
  lookups instead of being skipped with a warning (#95).
- Pants: one or two quotes just before the closing `"""` or `'''` of a
  multi-line TOML string are part of the string, as in TOML 1.0, instead
  of making the file invalid (#95).
- Pants: an anchor, alias or tag inside a YAML flow collection
  (`[key: &v x]`) is reported as YAML jvmup does not read, with a warning,
  instead of stopping the lookups as invalid YAML. A flow scalar that
  starts with `@`, `` ` ``, `%` or `- ` is invalid YAML (Pants rejects
  `@` and `- ` there) (#95).
- Pants: TOML error messages no longer quote a key, which may hold a
  password (#95).

## 0.37.0 — 2026-12-18

### Changed

- sbt: the modules Play's sbt plugin adds itself (`play-server`,
  `play-test`, `play-logback`, the server backend, ...) in a project with
  Play's AutoPlugins, and the `PlayImport` components (`guice`, `ws`,
  `caffeine`, ...) in any project, are now reported as managed by the
  plugin at `PlayVersion.current`. Modules released apart from Play
  (`play-json`, `play-mailer`, ...) and modules the build declares with a
  literal stay checked (#92).
- sbt: `twirl-api` at sbt-twirl's `twirlVersion` is now managed by the
  plugin that brings sbt-twirl (`plugin org.playframework:sbt-plugin
  (twirlVersion)`, or sbt-twirl itself), when that is the version
  sbt-twirl sets itself; a project whose build sets another stays checked
  (#92).
- sbt: each declaration of a module is now followed to its version: a
  `PlayVersion` constant, an import of it or a `val`/`def` that holds one
  marks the module, any constant included (Play 2.9's `jacksonVersion`
  too; never `scalaVersion` or `sbtVersion`); a version jvmup cannot
  follow (a call such as `sys.env.getOrElse(...)`, a name the sources do
  not define, a name defined twice with different values) keeps the
  module checked even when another declaration, in any project, names the
  constant. Modules written only in helpers keep the per-build
  check of #77 (#92).
- sbt: projects of another build (`ProjectRef`) are now marked too, with
  the constants as that build's meta-build reads them and with that
  build's own sources (#92).

## 0.36.1 — 2026-12-18

### Fixed

- Bazel: a Bazel version with more than one `/` (a URL, for example) in
  `USE_BAZEL_VERSION`, `.bazelversion` or `USE_BAZEL_FALLBACK_VERSION` now
  fails every lookup with Bazelisk's reason ("could not parse version with
  more than one slash"), as Bazelisk 1.31.0 runs no Bazel then. Before,
  jvmup took it as a version it could not tell and went on. A version of
  `~user/...` fails the same way with Bazelisk's own reason; an absolute
  path and `~/...` stay a local Bazel binary (#94).
- Bazel: a local Bazel binary as the version (`/opt/bazel/8.4.2`,
  `~/bin/latest`) is a version jvmup cannot tell, as Bazelisk reports it
  "unknown". Before, jvmup read the file name as a version selector,
  which could pick the wrong environment rules for the lookups (#94).
- Tests no longer read the machine's system bazelrc
  (`/etc/bazel.bazelrc`) or depend on `HTTP_PROXY`/`HTTPS_PROXY` in the
  developer's environment (#94).

## 0.36.0 — 2026-12-18

### Added

- Bazel: a model records the stop of a `MODULE.bazel.lock` that Bazel
  refuses with `--lockfile_mode=error` (`stop`), so `jvmup check --model`
  reports it once and leaves every dependency unchecked, BOM-managed ones
  too, without looking anything up, as `jvmup check` does. Before, a saved
  model looked the dependencies up and reported BOM rows as managed for a
  build Bazel refuses (#90).

### Changed

- Bazel's gradle resolver: a repository without credentials of its own
  waits for a new 407 from its proxy at each request, as Gradle shares a
  proxy's answer only between the requests of a repository with
  credentials (observed with Gradle 9.9.4). A repository with a
  `~/.netrc` entry keeps it as before (#90).

### Fixed

- Bazel's maven resolver: the charset a proxy asked for is kept per proxy
  and scheme, as the JDK's HttpClient keeps it. A CONNECT to an
  `https://` repository through a proxy that asked for UTF-8 on an
  `http://` request is answered in the charset of its own 407 (with
  `Basic` tunnelling enabled), not in UTF-8 (#90).
- Bazel's gradle resolver and the maven resolver before
  rules_jvm_external 7.1: after a redirect, a 401 from another host is
  no longer answered with that host's `~/.netrc` entry. They send only
  the repository host's entry, to that host: Gradle on the port the
  repository's URL names (any port when it names none), maven-resolver
  1.9 on any port (Gradle observed with 9.9.4). A 401 from another port
  where the entry is bound, after the repository's own, is answered
  again, and a refused one says why (#90).

## 0.35.0 — 2026-12-18

### Changed

- sbt: a credential written as `host:port` is sent only by sbt 1.13.2
  and later and sbt 2.1.1 and later, whose coursier matches the host and
  port. Older sbt compares the host as written with the URL's host, on
  any port, so `repo.example:8443` never matches; sbt's Ivy never takes
  `host:port` either. The same holds for such an entry in a credentials
  file of `~/.sbt`. A 401 now says why such an entry was not sent
  (observed with sbt 1.13.1, 1.13.2, 2.1.0 and 2.1.1) (#80).
- sbt before 1.13.2 and sbt 2 before 2.0.10 (coursier before 2.1.26):
  jvmup sends the extra request without credentials that their coursier
  sends when a 4xx names a realm it had not seen, before the entry for
  that realm and before giving up (#80).
- `jvmup check --model`: a repository that lost the credential
  parameters of its URL and has no credentials of its own, but redirects
  to a host the tool has an entry for (also coursier's entries without a
  realm, which Maven and other tools send after a redirect), no longer
  leaves what it lacks unchecked up front. The lookup decides: missing when the entry went,
  unchecked when nothing was sent (#80).

### Fixed

- sbt-scalafmt before 2.6: the scalafmt lookup now sends coursier's own
  credentials (`COURSIER_CREDENTIALS`, `credentials.properties`) as
  scalafmt-dynamic's coursier does: after a 4xx, and at the host a
  redirect leads to, matched by host as written and over HTTP too. An
  inline line with a scheme or a port makes it ignore the whole value.
  Before, they were never sent (observed with sbt-scalafmt 2.5.6) (#80).

## 0.34.1 — 2026-12-18

### Fixed

- Integration tests: on Windows, the child process that cleans up after a
  test process now runs from a copy of the test binary in the temp folder.
  Before this, after a `go test -timeout` panic, it ran the test binary in
  `go test`'s work folder, which `go test` then could not remove (#72).
- Integration tests: when a test process and its cleanup child are both
  killed (for example `kill -9` on the process group), what they
  registered (the private coursier cache, the fixture copies, the Mill
  daemons' `processId` files) is now removed by the cleanup child of a
  later test process. Before this it stayed in the temp folder. The
  records live in a folder of the user's own; on Windows it must be inside
  the user profile, where `TEMP` is by default. Without that folder, the
  cleanup after a timeout still works; only this later removal is lost
  (#72).
- Integration tests: the real-wrapper Gradle daemon test now drops the
  developer's `-Dgradle.user.home` and `-Dorg.gradle.daemon.registry.base`
  options whole and keeps the other options as written. On Unix,
  `GRADLE_OPTS` and `JAVA_OPTS` are split as Gradle's start script splits
  them (quotes and backslashes, as `xargs` reads them); on Windows, and
  for the other variables, they are split as the JVM splits them. A quoted value with several spaces in a row is no
  longer rejoined with one space. A quoted or backslash-escaped Gradle
  user home with a space no longer leaves part of itself behind. An
  escaped quote no longer hides the option that follows it (#72).

### Added

- Integration tests: tests for a registered file that is held past the
  cleanup's retry window and for one released within it. On Windows the
  file is held open, as by a process that is still ending; elsewhere its
  folder is made read-only (#72).

## 0.34.0 — 2026-12-18

### Fixed

- sbt: when sbt fails to load the build or is stopped before it reports credentials, the values that subproject `.sbt` files (`core/build.sbt`) read by name are masked too, and the passwords of the credentials files they name are masked from the start. A stopped sbt run now reports `context canceled` instead of `signal: killed`.
- Gradle: when Gradle stops before it reports credentials, jvmup now finds included builds from the settings scripts, also when the main build wrote nothing. It reads each included build's own `gradle.properties` and its convention-plugin sources (`.kt`, `.groovy`, `.java`) outside `buildSrc`. It also masks Gradle properties read without a call: `val token: String by project`, a bare name in a Groovy script, `properties["x"]`, and values from `-Dorg.gradle.project.<name>`.
- Gradle: property-backed Ivy credentials (`credentials(PasswordCredentials)` with `<name>Username`/`<name>Password`) also have their Basic authentication form masked.
- Gradle: a header repository (`credentials(HttpHeaderCredentials)`) is no longer asked for password credentials just because `<name>Username` and `<name>Password` exist. That had failed the build with "The following Gradle properties are missing for '<name>' credentials".
- Mill: when Mill fails or is stopped before jvmup's plugin reports credentials, the values that the build files read by name are masked: `sys.env`, `Task.env`, `sys.props`, with `-D` options from `mill-jvm-opts` and `JAVA_OPTS`. The log and the error then end with the same note as for sbt and Gradle.
- All tools: when a build tool reports no credentials, a read value is now masked even if it equals a file name in the current folder. A URL whose path holds a token-like segment (`https://dl.example/<token>/maven/`) is masked too.

## 0.33.1 — 2026-12-18

### Fixed

- The `(needs Maven …)` label of a Maven plugin update is no longer shown
  when the POM's `<prerequisites><maven>` value is not a version, such as
  text with a tab, a newline or a `|` in it, which broke the table row.
  The check is the one the Scala label uses (#89).
- The `(needs Maven …)` label is read from the POM in the first repository
  that lists the version, the one it is offered from. A version whose first
  repository has the Ivy layout is no longer labelled from a later Maven
  repository's POM (#89).

## 0.33.0 — 2026-12-18

### Changed

- While jvmup exports the build, SIGTERM and a hangup (SIGHUP) now cancel
  the export as Ctrl-C does, and jvmup exits `2`. Before, they ended jvmup
  at once and left the build tool running. At other times they still end
  jvmup at once. A hangup that is ignored, as under `nohup`, stays ignored
  (#83).

### Fixed

- Mill: a cancelled export (Ctrl-C, SIGTERM, a hangup) now stops the JVM
  that Mill's launcher starts, not only the launcher. Before, that JVM kept
  running until its task ended and held the lock on the build's `out`
  folder. Each Mill command now runs in a process group of its own; on
  Windows, `taskkill /T` ends its process tree (#83).
- Mill: a cancelled export now fails at once, with an error that names the
  cancelled Mill run. Before, a cancel during the task listing ran the
  `mvnDeps` fallback. A cancel during the meta-build or plugin run gave a
  model with a warning (#83).
- Mill: when the Mill version cannot be found (the version check failed
  and nothing pins it), Mill now runs with `-i` instead of `--no-daemon`.
  Mill 0.x reads `--no-daemon` as a task name and starts its server to run
  it (#83).

## 0.32.0 — 2026-12-17

### Fixed

- Tools that resolve with coursier (Mill, scala-cli, bleep, Pants,
  Bazel's coursier resolver) and sbt's credentials: the realm of a 401 is
  read as coursier reads it. Only the last `WWW-Authenticate` header
  counts, when it starts with `Basic` and spaces, and only a quoted realm.
  So an entry for realm `Corp` is no longer sent after
  `Basic realm=Corp`, and after the headers `Basic realm="R1"` and
  `Basic realm="R2"` the entry for `R2` is sent, not the one for `R1`
  (checked with scala-cli 1.20.0 and coursier-cache 2.1.24 to 2.1.27)
  (#74).
- Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`)
  and the proxy credentials of Mill, scala-cli, Pants and Bazel's coursier
  resolver: of several Basic challenges, the last one is answered, with
  its own realm and charset, as the JDK's `HttpURLConnection` does. A
  repository that offers NTLM next to Basic gets nothing from Ivy, as it
  already did for Digest, and the 401 says so (checked with JDK 21 and 25
  and Groovy 6.0.1) (#74).
- Bazel's maven resolver: UTF-8 is used when the header value it answers
  has `charset=UTF-8` anywhere, also in a later Digest challenge, and not
  when the charset has spaces around its `=`. Over HTTP/2 a tab after
  `Basic` gets no answer; over HTTP/1.1 it still does (checked with JDK 21
  and 25 over HTTP/1.1 and HTTP/2) (#74).

### Changed

- Ivy over the JDK: challenges are read as `HttpURLConnection` reads them,
  not strictly as RFC 9110 writes them. `Basic realm="unterminated`,
  a realm given twice (the first counts) and bytes after a quoted realm
  now get the entry for that realm, as Ivy sends it (checked with Groovy
  6.0.1). A header without a scheme, such as `realm="x"`, still gets
  nothing, as the JDK fails that request (#74).

## 0.31.0 — 2026-12-17

### Fixed

- Ant: a shared class loader (`loaderref`, or `ant.reuse.loader`) is made by
  the first definition in the order Ant runs: top-level definitions (also in
  a top-level `<sequential>`) first, then targets in run order (`depends`
  first, only targets that run, `if`/`unless`, `extensionOf`, imported
  targets the main file overrides skipped, included and nested included
  targets by their prefixed names). Before, definitions in targets counted in
  document order, also in targets that never run (#70).
- Ant: when the definition that makes Ivy's shared loader has no Ivy on its
  class path, and neither Ant's class path nor a jar's manifest `Class-Path`
  has it, jvmup warns that Ant cannot define the Ivy tasks and the build
  fails (#70).
- Maven: `${user.home}`, `${maven.multiModuleProjectDirectory}` and
  `${session.rootDirectory}` in `-s`/`-gs` (from `MAVEN_ARGS`,
  `MAVEN_CONFIG` or `.mvn/maven.config`) are expanded only for Maven 3.9.2
  and later, as Maven does; older versions take them as written (#70).
- Maven: on Unix, quotes in `MAVEN_ARGS` group words and are removed for
  Maven 3.10.1 and later 3.x, as their `mvn` script does; earlier versions,
  Maven 4.0.0-rc-7 and `MAVEN_CONFIG` still split at every space (#70).
- Maven: under a JAR-based wrapper, `.mvn/jvm.config` is read for every
  Maven version, also before 3.3.1, as `mvnw` reads it itself (#70).
- Repositories read through Ivy over the JDK (Ant, Groovy Grape, sbt with
  `useCoursier := false`): a `305 Use Proxy` is followed as
  `HttpURLConnection` follows it, once through the host of its `Location`,
  without the answered credentials or the repository's own headers; and up
  to 20 redirects are followed, or `http.maxRedirects` from
  `JAVA_TOOL_OPTIONS`, instead of 10 (#70).

### Changed

- Maven: `${MAVEN_PROJECTBASEDIR}` and `$MAVEN_PROJECTBASEDIR` in
  `.mvn/jvm.config` are replaced only for Maven 3.10.0 and later run by its
  own `mvn` script; Maven before 3.10.0 and a JAR-based wrapper's `mvnw`
  pass them as written, and jvmup now reads them that way (#70).

## 0.30.0 — 2026-12-17

### Fixed

- Pants: a YAML `@file` read with a trail, or as a dict, stops the lookups
  as Pants does when a nested map has an unquoted number, boolean or null
  key (`{7: x}`), or when it holds an unquoted integer past 64 bits that
  fits in 128 (#68).
- Pants: `[scala].version_for_resolve` strings are read with Pants' own
  dict grammar. A value it rejects (text after the `}`, `None`, `.5`,
  `1e5`, an empty value) or an integer past 64 bits now stops the lookups,
  as it stops Pants, instead of only leaving the Scala versions unknown
  (#68).
- Pants: TOML strings in `pants.toml` and rc files decode `\uXXXX` and
  `\UXXXXXXXX` escapes. A backslash at the end of a line in a multi-line
  basic string now drops the line break and the white space after it, as
  in Pants (#68).

### Changed

- Pants: a `[scala].version_for_resolve` dict string nested more than
  1000 levels deep is skipped with a warning (#68).

## 0.29.1 — 2026-12-17

### Security

- Bazel: the messages that say the Bazel version is not known (an
  `--action_env`, a non-ASCII variable or `~/.netrc`, a
  `try-import-if-bazel-version` file, `BAZELRC`, and `--lockfile_mode=error`
  with a lock file of another schema) show the version from
  `USE_BAZEL_VERSION`, `.bazelversion` or a `.bazeliskrc` without the user
  information of a URL in it, also a scheme-relative one (`//user:pass@host`);
  the fallback-version messages now remove that one too (#69).

## 0.29.0 — 2026-12-17

### Changed

- Maven: repository requests are retried as Maven's transport does. A
  request that gets no answer (a connection closed or reset before the
  answer's headers) is sent 3 more times at once, for Wagon and the
  native transport alike; the native transport asks HTTP 429 and 503
  again from Maven 3.9.5 (also 502 and 504 from 3.10.2), after the
  `Retry-After` or 5, 10 and 15 s, within jvmup's 15 s of waits. The
  resolver's `retryHandler.*` options (per repository ID too) and
  Wagon's `maven.wagon.http.retryHandler.count` and
  `serviceUnavailableRetryStrategy.*` properties are followed. Before,
  Maven builds were asked once (#78).

## 0.28.0 — 2026-12-17

### Changed

- sbt: a dependency whose version comes from a constant of Play's sbt
  plugin (`play.core.PlayVersion.pekkoVersion`, `pekkoHttpVersion`,
  `current`, and `akkaVersion`/`akkaHttpVersion` before Play 3) is now
  reported as `managed`, with `managedBy` naming the plugin
  (`plugin org.playframework:sbt-plugin (play.core.PlayVersion.pekkoVersion)`),
  instead of an update of its own: Pekko and Akka refuse to start with
  mixed module versions, so the update is the plugin's. jvmup reads the
  constants from the meta-build and marks a dependency only when its
  version equals one, the constant is the version of that module (Pekko's
  own modules, not Pekko HTTP, Connectors or Management; Play's modules,
  not play-json or the standalone WS client), and the build's sources name
  the constant outside comments and strings (also through a renamed
  `PlayVersion`). A literal version that happens to be the same stays
  checked, and so does a module the build also pins with a literal of that
  version (#77).
- `managedBy` values that start with the word `plugin` now count as
  managed, as `bom` and `platform` do (#77).

## 0.27.0 — 2026-12-17

### Added

- Bazel: a model records the rules_jvm_external version
  (`rulesJvmExternal`), so `jvmup check --model` follows it as `jvmup
  check` does. Before, a saved model of a 6.7 build took the latest
  version, whose coursier runs in Bazel's own JDK, and missed a proxy in
  `JAVA_HOME`'s `net.properties` (#50).

### Changed

- Bazel: a stop of the whole build (a `.bazelrc` Bazel stops at,
  Bazelisk, the `.netrc` of Bazel's archive downloads, a lock file Bazel
  refuses) is one error of the report, and every dependency is unchecked
  with Bazel's reason, also those a BOM manages, which were reported as
  managed. jvmup looks nothing up then (#50).
- Bazel's maven resolver: once a proxy accepted the credentials from
  `~/.netrc`, they go with every later request through that proxy, for
  every repository, as the JDK's HttpClient keeps them per proxy. Before,
  jvmup kept them per repository and waited for a new 407 (#50).

### Fixed

- Bazel: a `$NETRC` that is set is read as given, as Bazel's archive
  downloads read it. A file that does not exist, an empty `$NETRC` or a
  relative path now stops every lookup with Bazel's reason, rather than
  reading as an empty file or falling back to `~/.netrc`. A relative path
  that leaves the repository's folder (`../../.netrc`) is read from
  Bazel's output base, as Bazel reads it (observed with Bazel 7.7.1 and
  9.3.3) (#50).
- Bazel's maven resolver (rules_jvm_external 7.1 and later): after a
  redirect to another host, a 401 is answered with that host's `~/.netrc`
  entry also when the repository's own host has none, and each host along
  a redirect chain that asks gets its own entry, as the resolver's
  Authenticator does (#50).
- Bazel: rules_jvm_external's `java` on `PATH` (before 6.8, or without
  Bazel's own java) and the `test` command are found as
  `repository_ctx.which` finds them: relative `PATH` entries and files
  without the owner's execute permission are skipped (#50).
- Bazel: the rules_jvm_external version is read from the path of an
  archive URL only, never from its query (#50).

## 0.26.0 — 2026-12-17

### Added

- Scala library updates built with a newer Scala than the build can use
  are labelled with the Scala version they need:
  `core 4.0.15 -> 4.0.27 -> 4.1.6 (needs Scala 3.9.0)`. jvmup reads the
  `scala3-library_3` or `scala-library` dependency in the POM of each
  offered version of a `_3` or `_2.13` library. On Scala 3 a later minor
  version is labelled with every build tool (its TASTy cannot be read),
  and with sbt 2.1 and later a later patch of `scala3-library` too; on
  Scala 2.13, with sbt 1.10 and later, any later version (SIP-51). A
  Scala version without a minor (scala-cli's `3`) is not compared.
  Cross-built rows compare each artifact with its own Scala version. The
  update is still offered; JSON output carries `requiresScala` (checked
  with sbt 1.13.2 and 2.1.3) (#63).

## 0.25.0 — 2026-12-17

### Fixed

- Mill: jvmup no longer leaves a Mill daemon running in the checked
  project. Every Mill command it runs, the version check included, now runs
  without a daemon (`--no-daemon`, and `-i --version` for the version
  check). A daemon you already run in the project is neither used nor
  stopped. When the build's `mill-opts` (`.mill-opts`, `.config/mill-opts`
  or the build header) already holds `-i`, `--interactive` or
  `--no-server`, that flag is passed instead, since Mill stops when it is
  given two different ones; before, jvmup's plugin run failed on such a
  build. On Windows the flag follows `--ticker false`, since `mill.bat`
  turns the commas of task selectors into spaces when a flag comes first;
  Mill 1.0.0 to 1.0.4, which read it only in front, run there with their
  daemon as before (#81).

### Changed

- Mill: an export no longer reuses a Mill daemon that is already running,
  so repeated runs in a project with a warm daemon take a few seconds
  longer (about 9.5 s instead of 4.2 s for a small build with Mill 1.4.1);
  a first run, as in CI, takes about the same time (#81).

## 0.24.0 — 2026-12-17

### Changed

- Tools that resolve with coursier (Mill, scala-cli, bleep, Pants,
  Bazel's coursier resolver) and sbt: credentials are now picked for each
  request of a redirect chain, as coursier does. A redirect takes the
  first entry without a realm for the new location, held back until it
  asks; a challenge gets the entry in hand or the one for that location
  and its realm. Each host of a chain gets its own entry, and a host with
  an entry without a realm and one for realm `R` gets the one without a
  realm, also when it asks for `R` (checked with scala-cli 1.20.0, Mill
  1.4.1, sbt 1.11.7 and 2.1.3 against a local server). As in coursier, a
  redirect from `https://` to `http://` is not followed for these tools
  (#53).
- sbt: its credentials are kept per host and realm, as sbt keeps them.
  The same user and password for two realms are two entries, and the
  entry for the realm of the challenge goes (#53).
- `jvmup check --model`: a repository that lost its credential
  parameters and has only credentials held back for a realm is no longer
  taken as reached with credentials when it never asked for that realm. A
  lookup that found nothing without sending any fails with `not found,
  perhaps for want of credentials`, and the dependency is unchecked, not
  missing (#53).

### Fixed

- sbt with `useCoursier := false`: Ivy's credentials are those of the
  host that asks and exactly the realm of its challenge, else the host's
  entry without a realm, and each 401 of a redirect chain is answered for
  its own host and in the charset its challenge names, as sbt's Ivy does
  through the JDK. Before, an entry for another realm or another host's
  entry could be sent (#53).

## 0.23.0 — 2026-12-17

### Security

- Gradle: the values of HTTP header credentials (`HttpHeaderCredentials`),
  AWS credentials (secret key and session token, set in the build or by
  `credentials(...)` from Gradle properties) and the passwords of Ivy
  repositories are masked in the `-v` log and in errors, whether the build
  succeeds or fails while Gradle configures it. They never reach the model
  (#61).
- Mill: the `-v` log is held until jvmup's plugin has reported the
  credentials Mill resolved, then shown without them; `jvmup export` asks
  for them too, only to mask them (#61).
- sbt: the passwords of the file `SBT_CREDENTIALS` names (relative to the
  build) and of `Credentials(Path.userHome / ...)`, `Credentials(file(...))`
  files in the build are masked from the start, trimmed as sbt reads them
  (#61).
- A Gradle or sbt run that fails or is stopped before it reports the
  credentials it resolved (an sbt build that fails to load, Ctrl-C) now also
  masks the values the build files read by name from environment
  variables, system properties and Gradle properties (`sys.env("CORP_PW")`,
  `System.getenv(...)`, `findProperty(...)`), also those of an included
  build Gradle was configuring when stopped. The output is still shown, and
  ends with a line saying it may show another secret (#61).

## 0.22.1 — 2026-12-17

### Fixed

- Integration tests: a Mill daemon is no longer stopped shortly before the
  `go test -timeout` deadline, which could fail a test still running Mill
  then. A child process of the test process now waits for that process to
  end, however it ends, and only then stops the daemons the test process
  left (#60).
- Integration tests: after a `go test -timeout` panic or a signal, the
  private coursier cache in the temp folder (used when the tests' shared
  cache cannot be) and the tests' copies of the fixtures are removed once
  the test process has ended. Before this they stayed in the temp folder
  (#60).

### Added

- Integration tests: a test runs the real Gradle wrapper with a temporary
  Gradle user home whose `gradle.properties` sets
  `systemProp.org.gradle.daemon=true`, and checks that no daemon is left. It
  copies a Gradle distribution already on the machine into that home and
  downloads none; with none to copy it is skipped (#60).

## 0.22.0 — 2026-12-17

### Fixed

- Ant: when Ivy's `<taskdef>` shares a `loaderref` with a definition that
  ran before it (also a `<typedef>`, `<componentdef>` or `<scriptdef>` of
  another library), Ivy's class path is that first definition's, as in Ant,
  so Apache HttpClient found there makes jvmup send Ivy's credentials as
  US-ASCII. Definitions outside targets count first, and `ant.reuse.loader`
  shares the loader of a `classpathref` (#54).
- Ivy over the JDK (Ant, Groovy Grape, sbt without coursier): a
  `300 Multiple Choices` with a `Location` on the same scheme is followed
  like a 302, as the JDK's `HttpURLConnection` follows it, instead of being
  reported as a failed lookup; over Apache HttpClient it is still not
  followed (#54).
- Maven: a build run by a JAR-based Maven wrapper (an `mvnw` that starts
  `MavenWrapperMain`) no longer takes `-s`, `-gs`, `-D` or `-P` from
  `MAVEN_ARGS`, which that wrapper never passes to Maven, and jvmup no
  longer passes them on its command line; it reads `MAVEN_CONFIG` instead,
  from the environment or the rc files (on Windows `mavenrc_pre.bat` and
  `.cmd`), whatever the Maven version; `--command mvnw` counts as the
  wrapper found on `PATH`. Error hints name `MAVEN_CONFIG` for such
  builds, and password-like `-D` values in `MAVEN_CONFIG`, and those the rc
  files put in `MAVEN_OPTS`, `MAVEN_ARGS` or `MAVEN_CONFIG`, are masked in
  the output (#54).

## 0.21.0 — 2026-12-17

### Fixed

- Bazel: the Bazel version is picked as Bazelisk 1.31.0 picks it:
  `USE_BAZEL_FALLBACK_VERSION` is read from `.bazeliskrc` (workspace and
  home) as well as the environment, the last line of a key in
  `.bazeliskrc` wins, an empty value or an empty first line of
  `.bazelversion` falls through, and `.bazelversion` and `.bazeliskrc` are
  also found in the folders above the workspace (#57).
- Bazel: a bare `USE_BAZEL_FALLBACK_VERSION` value is read as `silent:`
  and an empty fallback version as the latest; `error:`, an unknown mode
  or a `.bazeliskrc`/`.bazelversion` that cannot be read now stops every
  lookup with Bazelisk's reason (credentials in the value masked) instead
  of continuing with an unknown version; a `warn:` fallback adds
  Bazelisk's warning to the report (#57).

### Changed

- Bazel: the first line of `.bazelversion` and a `USE_BAZEL_VERSION`
  environment value are taken as they stand, as Bazelisk takes them: a
  value with stray spaces is no longer trimmed, so jvmup treats it as an
  unknown version (Bazelisk cannot run it either) (#57).

## 0.20.1 — 2026-12-17

### Fixed

- Tests: the CONNECT proxy in the proxy challenge tests no longer drops
  the first byte of the TLS handshake now and then, which failed
  `TestProxyChallengeSchemesConnect/Basic` with `EOF` (#66).

## 0.20.0 — 2026-12-17

### Changed

- Every `WWW-Authenticate` and `Proxy-Authenticate` header is read with
  one RFC 9110 challenge parser. Where a build tool reads a header
  differently, that is a rule on top of the parser's result (#56).

### Fixed

- Maven (native transport), Leiningen, the Clojure CLI, JBang and Bazel's
  gradle resolver: a 401 or a 407 is read as Apache HttpClient 4.5 reads
  it. Only a header that starts with `Basic` and white space counts, even
  when the challenge is malformed (checked with Maven 3.10.3). So
  `Negotiate, Basic realm="p"` in one header, `Basic="x"` and
  `Digest realm="p", Basic = "x"` get no credentials, while
  `Basic realm="p` without its end quote does (#56).
- Bazel's maven resolver: a 401 or a 407 is read as the JDK's HttpClient
  reads it (checked with JDK 21 and 25). The first key of a header value
  must be `Basic`: `Negotiate, Basic`, `, Basic`, `Basic;x` and
  `Basic=x=y` get nothing, while `Basic="x"` and a tab after `Basic` do.
  UTF-8 is used when the Basic challenge that the JDK answers asks for it
  (#56).
- Bazel's maven and gradle resolvers: after a redirect, the 401 of the
  URL that answered gets the `~/.netrc` entry of that URL's host. The URL
  that redirected gets nothing (#56).

## 0.19.0 — 2026-12-17

### Changed

- `jvmup check --model`: a repository whose URL lost its credential
  parameters in a saved model no longer makes a dependency unchecked when
  jvmup has other credentials for it that the tool sends there
  (`JVMUP_REPO_<ID>_*`, a `settings.xml` server, coursier or sbt
  entries, `~/.netrc` as Bazel's resolvers read it, Ivy's `<credentials>`, a coursier entry held back
  until the repository asks, the userinfo of its URL, or those of a
  mirror). Those may let the lookup succeed, so a dependency the repository lacks is missing, also when the
  saved model already holds that reason (#52).
- `jvmup export` on an sbt build now asks sbt for the repository
  credentials and proxy properties it resolved, to mask them in sbt's
  output. The model still keeps none of them (#52).

### Fixed

- A repository whose query quotes a URL with userinfo
  (`?next=https://u:pw@cdn.example/m2`) is now named as declared in its
  warning and reason, without that userinfo, instead of by the inner
  host. The message says that a URL in its path or query has user
  information; an `@` in the repository's path is shown as `%40`, and a
  list of refused plugin repositories gives each its own reason (#52).

### Security

- sbt's output with `-v` is now held until jvmup has read the credentials
  (each project's own too) and proxy passwords sbt resolved, then passed on without them; the end
  of the output an error quotes is masked too. A password that
  `build.sbt` takes from `sys.env` no longer reaches the log, unless the
  build fails while sbt loads it and the variable's name does not look
  like a password (#52).
- Gradle's and sbt's output is held as written and redacted once the
  resolved credentials are known, so a password that a pattern would
  have cut in two (`?token=` inside it) is masked whole (#52).
- The values of environment variables named like a password or a token
  (`CORP_PASSWORD`, `NEXUS_TOKEN`) are now masked in all output, as
  build code may read and print them (#52).
- A Gradle build that prints a resolved password and then fails while
  Gradle configures it (settings script or build script) no longer keeps
  the password in the `-v` log or the error (#52).
- The Basic authentication of a pair with non-ASCII characters is also
  masked in ISO-8859-1 (as Maven 3.9 and later, Ivy and Gradle send it)
  and in US-ASCII, and so is the Basic authentication `token:` of a
  token given as the user alone (#52).
- A line of a JVM startup record (`Picked up JAVA_TOOL_OPTIONS: ...`)
  that holds an option after other words now belongs to the record, so a
  quoted password value that continues across lines is masked in full
  (#52). A message line that names an option (`[info] ...`,
  `WARNING: Use --enable-native-access=...`) is not part of the record.

## 0.18.0 — 2026-12-17

### Fixed

- Pants: a list read with `@file.toml:key` (or from JSON or YAML at a
  trail) that has an item other than a string, such as `7` or `true`, now
  stops the lookups as Pants does, instead of dropping the item and
  querying the rest. At a trail, unquoted YAML numbers and booleans count
  as such, and a `null` anywhere in the file stops too (#51).
- Pants: a `[scala].version_for_resolve` entry that interpolation leaves
  unread, that is not a string, or a value jvmup cannot read now leaves
  the `scala_artifact`s of the affected resolves unchecked, instead of
  looking up the default Scala suffix (`_2.13`); `false`, `0` and empty
  values still give the default version, as in Pants. A `version_for_resolve`
  that is an array or a number stops the lookups, as in Pants (#51).

## 0.17.0 — 2026-12-17

### Security

- Bazel: `~/.netrc` credentials go only to the repositories of the
  rules_jvm_external installs that read the file, and as they read it.
  The coursier resolver reads it only with
  `use_credentials_from_home_netrc_file = True`, after coursier's own
  credentials, held back until a 4xx as coursier holds them. The maven and
  gradle resolvers always read it, and send an entry only after a 401 with
  a Basic challenge. A repository that installs read differently gets no
  `~/.netrc` credentials, with a warning (#45).
- Bazel: when jvmup cannot tell what Bazel's repository environment holds,
  it sends no `~/.netrc` or coursier credentials for the build, warns, and
  a dependency not found is unchecked. That covers `BAZELRC` with a Bazel
  version that does not tell, and an `--action_env==NAME` that reaches the
  repository environment (#45).
- Bazel on Linux: the release binaries read accounts from `/etc/passwd`
  only. When `/etc/nsswitch.conf` takes `passwd` from a source other than
  `files` (`sss`, `ldap`, `systemd`, `compat`), or is missing, jvmup cannot
  tell the home directory of the maven and gradle resolvers' JVM. It then
  withholds their `~/.netrc` credentials unless the pin's `-Duser.home` is
  an absolute path, and a dependency not found is unchecked. An empty or
  relative `-Duser.home` is withheld the same way on every OS (#45).
- Bazel: a repository whose installs use different resolvers that take
  different proxies to it is left unchecked rather than looked up through
  one of them (#45).
- Bazel: `~/.netrc` logins and passwords are masked in the output, also
  when jvmup withholds them (#45).

### Changed

- Bazel: with `--lockfile_mode=error`, every lookup now stops unless the
  exact Bazel version is known (`.bazelversion` or `USE_BAZEL_VERSION`),
  as Bazel stops at a `MODULE.bazel.lock` of another schema. With an exact
  version, lookups stop only where Bazel stops: a lock file of another
  schema, or on Bazel 7.0 and 7.1 one that is no longer up to date (#45).
- Bazel: the rules_jvm_external version comes from `MODULE.bazel.lock`
  when the root module has a `bazel_dep` on it. An override wins, and a
  locked version below the `bazel_dep` is out of date: jvmup warns and
  takes the `bazel_dep`. A locked version above it is kept, with a warning
  naming both (#45).
- Bazel: the maven and gradle resolvers read no coursier credentials, so
  jvmup sends none to their repositories (#45).

### Fixed

- Bazel: the maven resolver (rules_jvm_external 7.1 and later) answers its
  proxy's 407 with the `~/.netrc` entry for the proxy host, in the charset
  the challenge asks for. A machine's `account` is sent as the user (#45).
- Bazel: `.bazelrc` files are read as Bazel reads them: configs expanded
  in place, the platform's config with
  `--enable_platform_specific_config`, `try-import-if-bazel-version`
  (Bazel 8.7 and later), Bazel's quoting and line joins, and from Bazel 9
  the files `BAZELRC` names. A file `BAZELRC` names that cannot be read
  stops every lookup, as it stops Bazel (#45).
- Bazel: `--experimental_strict_repo_env` (Bazel 8.6 and later) leaves the
  repository rules only `PATH` and what `--repo_env` names, so `HOME`, the
  proxy variables and `~/.netrc` apply only when passed on (#45).
- Bazel: a `~/.netrc` that Bazel's archive downloads cannot parse fails
  every lookup with Bazel's reason, without the token. Before Bazel 8,
  non-ASCII values reach coursier with each UTF-8 byte read as ISO-8859-1,
  as Bazel passes them (#45).
- Bazel: the root module's `maven.install` tags of one name merge as
  rules_jvm_external merges them (#45).
- Pants: a placeholder without a value, in any section and also inside
  nested arrays and the tables of an array, stops every lookup, as it
  stops Pants. So does a list or string option of a shape or TOML type
  Pants rejects, and an `@file` it cannot use for an option jvmup reads.
  Type errors name the types, never the value (#45).
- Pants: list values follow Pants' grammar (`+[...],-[...]` edits, Python
  escapes), and only the winning value of a string option is read (#45).

## 0.16.0 — 2026-12-16

### Security

- Maven 3.10 and later: when jvmup cannot tell what a `~/.mavenrc`,
  `mavenrc` or `mavenrc_pre` file sets, it assumes
  `maven.repository.credentialScope=strict`. Examples are a call to a
  function the file defines, `eval`, `source`, or an assignment inside a
  condition; in batch files, `call` or `goto`. Settings.xml credentials
  then go only to the repositories they declare an origin for, and one
  warning names the file and line (#44).

### Changed

- Credentials are held back as each tool's coursier holds them back.
  scala-cli, Mill, Pants and Bazel's coursier resolver send coursier's own
  credentials only after the repository asks. After a redirect, the entry
  is the one for the URL that asks. sbt sends none of coursier's own
  credentials, so jvmup sends none either. Bazel's `maven` and `gradle`
  resolvers keep them HTTPS-only (#44).
- Maven proxy credentials are sent only after a 407 with a Basic
  challenge, as maven-resolver sends them, and are kept once accepted
  (#44).
- New optional model fields: `bazelResolver` (Bazel) and `coursierVersion`
  (Pants). With them, `jvmup check --model` sends and retries as
  `jvmup check` does. jvmup 0.15.0 and earlier ignore them (#44).

### Fixed

- sbt, scala-cli, bleep, Pants and Bazel retry as their coursier does.
  That covers 5xx answers, refused or reset connections, unknown hosts,
  timeouts, and a 200 whose body stalls. Waits, jitter and a 429's
  pause per host follow the tool's coursier version, with coursier's retry
  properties (sbt's shaded names too), within jvmup's own bounds. A host
  inside a pause gets no request (#44).
- Maven: the per-repository
  `aether.transport.apache.useSystemProperties.<id>` key is read (#44).
- Maven: `MAVEN_OPTS`, `MAVEN_ARGS` and `JAVA_HOME` are read from the rc
  files of the Maven that runs. That Maven is the one `--command` names
  (a link to an installation's `bin/mvn` included), the Maven home, or
  the wrapper's distribution. Only plain assignments are read, and
  function bodies are skipped. `check --model` takes the Maven home and
  rc files from `--command`. Secrets in the settings those rc files
  select are masked (#44).
- Mill: lookups follow the Mill that runs. That is the version a `mill`
  on PATH or `--command` reports, `MILL_VERSION` with the project's
  launcher, and the pin otherwise (#44).
- Pants: the version the launcher runs (`PANTS_TOML` included) and the
  coursier that `[coursier].version` or that Pants release selects decide
  the retries and credentials (#44).
- scala-cli: the version is read from the launcher's files, the Windows
  `scala-cli.bat` included, without running it. Its JVM properties come
  from its configuration and launcher, not `JAVA_TOOL_OPTIONS` (#44).
- Bazel: proxy settings come from the `conf/net.properties` of the JDK
  that runs rules_jvm_external's coursier. That is Bazel's embedded JDK
  from rules_jvm_external 6.8. Before 6.8, or when the output base has no
  embedded java, it is `JAVA_HOME` or the `java` on PATH (#44).
- Docs: what jvmup cannot see of a running Mill daemon (#44).

## 0.15.1 — 2026-12-16

### Fixed

- Integration tests: when `go test -timeout` is about to fire, the Mill
  fixtures stop their daemon. The timeout's panic skips the cleanup that
  would stop it, so before this the daemon kept running, together with a
  launcher still waiting on it (#55).
- Integration tests: a Mill daemon left behind some other way, such as by a
  signal, stops itself after a minute without a client
  (`MILL_SERVER_TIMEOUT_MILLIS=60000`). A `-Dmill.server_timeout` in your
  JVM options is set aside for the run (#55).
- Integration tests: the Gradle exporter's tests pass `--no-daemon`. Before
  this, a Gradle wrapper left a daemon running when your
  `gradle.properties` set `systemProp.org.gradle.daemon=true`, which the
  wrapper takes over `GRADLE_OPTS` (#55).

## 0.15.0 — 2026-12-16

### Fixed

- sbt: a build that depends on a project of another build
  (`ProjectRef(file("../other"), "core")`) keeps the root build's plugins
  in the `project (sbt build)` module. Before, it listed the other build's
  plugins, and sbt-scalafmt went missing. This holds when the root build's
  projects disable `JvmPlugin` too. Each meta-build compiles into a folder
  of its own, named by the SHA-256 of its path (#48).
- sbt: a project of another build that shares its name with one of this
  build is named after its build, relative to the root:
  `core in ../other` (#48). In such names:
  - a build that is not a folder shows its URI without user information,
    query or fragment (`core in git:https://git.example.com/lib.git`);
  - a URI that does not parse shows as `another build`;
  - builds that would share a name are numbered, `(2)`, `(3)` and so on,
    skipping names already in use.
- Module names are redacted like the rest of the output (#48).
- sbt: scalafmt is looked up only for the root build's projects. When the
  root build's meta-build cannot be read, jvmup warns and the scalafmt
  version is unchecked rather than guessed (#48).

## 0.14.0 — 2026-12-16

### Security

- Credentials from a repository URL's userinfo go only to that
  repository's origin (scheme, host and port). A 401 from elsewhere, after a
  redirect, gets nothing. Ivy's JDK transport follows redirects only to the
  same scheme, and stops at a 308, as Ivy does (#43).

### Changed

- New model field `client` on a repository: `ivy`, `ivy-httpclient` or
  `scalafmt-dynamic`, for a repository the build tool reads with another
  client than its usual one. It decides how credentials are sent. jvmup
  0.13.0 and earlier ignore it (#43).

### Fixed

- Leiningen, the Clojure CLI and JBang: the userinfo of a repository URL
  is sent as these tools send it: percent-decoded, as ISO-8859-1, after the
  401. Before, their exporters dropped it. tools.deps refuses `http:`
  repositories. When a Clojure CLI build declares one, its module asks no
  repository, as the Clojure CLI asks none, and its dependencies are
  unchecked, with a warning. This also applies in `jvmup check --model`
  (#43).
- Ant's Ivy: `<credentials>` are sent only after a 401 whose realm
  matches, and each realm of a host keeps its own entry, as Ivy's
  `CredentialsStore` does. When Apache HttpClient is on the Ivy class path
  (Ant's lib folders and the `<taskdef>` class path, read as Ant reads
  them), credentials go as US-ASCII. Basic or Digest is chosen as
  HttpClient 4.5 chooses it (#43).
- Ivy settings are read as Ivy reads them: properties (with `override`,
  `ifset` and `unlessset`), includes, Ivy's stock resolvers, `dual`
  resolvers and `<modules>` rules (#43).
- Groovy Grape no longer gets `settings.xml` mirrors and servers. It reads
  the Ivy settings Groovy reads (`grape.config`, or `grapeConfig.xml` in
  `grape.root`, `groovy.root` or `~/.groovy`) and asks the repositories of
  the `downloadGrapes` chain. A grab is marked unchecked, not missing, in two
  cases: Ivy might route it elsewhere, or Groovy uses another Grape engine
  (#43).
- `WWW-Authenticate` and `Proxy-Authenticate` are parsed with one strict
  RFC 9110 parser. A malformed challenge is ignored, as the build tools
  ignore it (#43).
- sbt: scalafmt is looked up as sbt-scalafmt fetches it, with coursier.
  The lookup uses the formatted project's `fullResolvers` and credentials,
  once for each set of resolvers. It no longer uses the meta-build's Ivy
  encoding. Before sbt-scalafmt 2.6:
  - only the project's own credentials are sent;
  - they are bound to their repository's URL;
  - hosts are matched as written (#43).

## 0.13.0 — 2026-12-16

### Security

- Secrets that reached jvmup's output are masked (#46):
  - A repository URL whose userinfo holds an apostrophe or another
    sub-delimiter is redacted in full.
  - Build output is redacted as it is written, before the end an error
    quotes is cut, so a truncated message keeps no token prefix.
  - The values of password-like `-D` options are masked in JVM startup
    lines (`Picked up JAVA_TOOL_OPTIONS`), read as the JVM reads them:
    quotes anywhere, values over several lines, and list elements.
- jvmup masks every secret value it knows, wherever it appears in its
  output: `-v` output, messages on stderr, and the strings of the report
  and of the model `jvmup export` prints. The values come from:
  - `settings.xml` servers and proxies, coursier, sbt and `.netrc`
    credentials, and Gradle properties;
  - `JVMUP_REPO_<ID>_PASSWORD`;
  - password-like `-D` options in `*_OPTS` and `*_OPTIONS` variables,
    `MAVEN_ARGS` and the project's JVM option files;
  - the build's own credentials.

  Each value is masked as written, percent-encoded and percent-decoded, as
  JSON, in base64 and as Basic authentication. Values shorter than 6 bytes
  are left alone (#46).
- Credential parameters of a repository URL's query (`access_token`,
  `token`, `sig` and the like, also percent-encoded, and any parameter
  whose value is itself a URL with credentials) are taken out of the model
  and sent only to that repository, where each tool puts them (#46).
- Redirects carry no `Referer` header, which held the query and its
  tokens (#46).
- Gradle's output with `-v` is held until jvmup has read the credentials
  Gradle resolved, then shown in full without them (#46).
- For Maven, the secrets of the settings files that every reading of
  `.mvn/maven.config` selects are masked before the Maven version is known.
  Once it is known, those of the settings that version selects are masked
  too (#46).
- Markdown reports mask known secrets before escaping them (#46).

### Changed

- `jvmup export` now has Gradle resolve repository credentials, as
  `jvmup check` does. jvmup uses them only to mask them in Gradle's output
  and never keeps them in the model (#46).
- New model fields:
  - `queryCredentials` on a repository names the credential parameters
    taken out of its URL. A model read back without them marks a dependency
    only that repository could have as unchecked, not missing.
  - `repositoriesIncompleteLibrariesOnly` says that `repositoriesIncomplete`
    covers the library repositories alone (#46).
- Each declaration of a repository keeps whether its own URL had
  credentials. Lookups of a declaration with them and of one without do
  not share cached metadata or POMs (#46).

### Fixed

- Plugins whose plugin repository is refused, for example a URL whose host
  a password may have given, are no longer looked up in the library
  repositories. They are unchecked with the reason why (#46).
- A coursier mirror of a bare repository URL no longer replaces a
  declaration that has credential parameters. A mirror of the URL as
  written still replaces it, in coursier's mirror files and in
  `settings.xml` alike (#46).
- A mirror keeps its userinfo when the repository's query goes before the
  path (#46).

## 0.12.2 — 2026-12-16

### Fixed

- Integration tests (`JVMUP_INTEGRATION=1`) no longer leave test-server or
  placeholder entries in the developer's caches. sbt, Mill and scala-cli use
  a cache of the tests' own, `jvmup-integration-tests` in the user cache
  folder (pruned of test-server entries when no other test process uses it,
  or a private one in the temp folder). The Maven test uses a local
  repository inside its build, and Gradle and Mill leave no daemons (#47).

## 0.12.1 — 2026-12-16

### Fixed

- Groovy Grape: credentials for a Grape script's repositories, from any
  source, are sent again as UTF-8 when the repository's 401 asks for
  `charset="UTF-8"`, as Grape does; JBang and Kotlin scripts are
  unchanged (#37).
- sbt: plugins get coursier's UTF-8 credentials even when the build sets
  `useCoursier := false`, unless `project/*.sbt` sets it too, and a build
  that mixes Ivy and coursier projects is followed per project (#37).
- bleep: credentials are passed on to a redirect's `https://` location by
  default, as bleep does, and `passOnRedirect` and `httpsOnly` in
  `config.yaml` are read (#37).

## 0.12.0 — 2026-12-16

### Fixed

- Bazel: `--repo_env` (and `--action_env` before Bazel 9) is read from the
  `.bazelrc` files the way Bazel applies them, for the variables the
  lookups use (#36).
- Bazel: proxy options follow the rules_jvm_external version in use, and
  the `maven` and `gradle` resolvers get their own proxy rules (none for
  `maven` before 7.1; Java properties from 7.1 and for `gradle`) (#36).
- Bazel: coursier mirror files and `-Dcoursier.mirrors` (in
  `COURSIER_OPTS`, `JDK_JAVA_OPTIONS` or `JAVA_TOOL_OPTIONS`) are used, and
  scala-cli mirrors from rules_jvm_external 5.0 (#36).
- Bazel: user information in a repository URL is sent as written, as
  rules_jvm_external does, instead of percent-decoded (#36).
- Pants: `@file` option values, `%(…)s` interpolation in config and rc
  files, `[DEFAULT]` fallbacks and exact `scala.version_for_resolve` dict
  edits work as in Pants 2.34 (#36).

## 0.11.0 — 2026-12-16

### Fixed

- Mill: proxy settings come from the JVM Mill resolves in, so that JDK's
  `net.properties` is followed, and so are `.config/mill-jvm-opts` and the
  `mill-jvm-opts` build header; without the plugin, jvmup reads them as
  the launcher does (#34).
- Mill on Linux: `./mill` falling back to the JVM launcher on an older
  glibc (2.39 or 2.43, as the script requires) is detected, and the
  launcher's option order follows (#34).
- Mill: build modules named `mill` or `mill-build` no longer merge with
  jvmup's own modules for Mill and its meta-build, which become `(mill)`
  and `(mill-build)` (#34).

### Changed

- Mill: a 408, 429 or 5xx is tried again as that Mill version's coursier
  does (none on 1.0.x; up to 5 attempts with backoff later, and 429 pauses
  that follow `Retry-After`), waiting at most 15 s per request. A failing
  Mill repository can cost up to about 15 s, once per host (#34).

## 0.10.11 — 2026-12-16

### Fixed

- Maven: when Maven's effective settings are unavailable, the global
  settings come from the Maven that ran (also with `--command`, and when
  jvmup reads the POM files itself), not from the wrapper or the `mvn` on
  PATH (#35).
- Maven 3.2.5: `.mvn/extensions.xml` is no longer reported, since Maven
  before 3.3.1 ignores it; a warning says so (#35).
- Maven: resolver options (`credentialEncoding`, `preemptiveAuth`,
  `useSystemProperties`, `maven.resolver.transport`) are also read from
  the properties of active `settings.xml` profiles (#35).
- Maven 3.10 with `-Daether.transport.apache.useSystemProperties=true`
  sends the JVM proxy's `http(s).proxyUser` and `http(s).proxyPassword`
  after a 407, and so does jvmup; other versions get a 407 hint saying
  they do not send them (#35).

### Changed

- Maven 3.10 and 4.0.0-rc-7 and later: jvmup warns, as Maven does, when a
  server's credentials go to an origin not declared for its ID. Maven 4
  binds credentials to origins as 3.10 does and ignores
  `<repositoryOrigins>`, and so does jvmup (#35).

## 0.10.10 — 2026-12-16

### Fixed

- `jvmup export`, reports, warnings, export errors and `-v` output no
  longer show the user and password written into a repository URL for
  Gradle, Maven and sbt builds, or in a `--model` file. The URL is written
  without them and lookups still send them as each tool does (#33).

### Changed

- A model saved with `jvmup export` no longer carries URL credentials: a
  later `check --model` takes them from `JVMUP_REPO_<ID>_*` or the other
  credential sources, as for other credentials the build resolves (#33).
- A repository URL whose host a password may have given (such as
  `https://user:12/pass@host`) is left out with a warning, as the build
  file readers already did; write an `@` in a path as `%40` (#33).
- If two declarations of the same repository carry different user
  information, jvmup sends neither and warns (#33).

## 0.10.9 — 2026-12-15

### Fixed

- Mill: proxy `-D` options in `JDK_JAVA_OPTIONS` are read, in the order
  Mill's launcher applies them: the native `./mill` launcher lets
  `.mill-jvm-opts` win, the JVM launcher lets the environment win (#21).
- Maven: `-Dhttps.proxyHost` and the other JVM proxy options (from
  `MAVEN_OPTS`, `.mvn/jvm.config`, `.mvn/maven.config` or `MAVEN_ARGS`) are
  used for repositories without a settings.xml proxy when the transport
  reads system properties: Wagon, or that version's `useSystemProperties`
  setting. Maven 4 gets SOCKS too (#21).
- Pants: options are read from `.pants.rc`, `~/.pants.rc`, `/etc/pantsrc`,
  `PANTS_CONFIG_FILES` and `PANTS_COURSIER_*` variables, with Pants' list
  grammar; `-Dscala-cli.config` in `[coursier].jvm_options` is followed.
  Bazel follows `-Dscala-cli.config` in `COURSIER_OPTS`,
  `JDK_JAVA_OPTIONS` and `JAVA_TOOL_OPTIONS` (#21).
- Proxies set in the JDK's `conf/net.properties` are followed for Gradle,
  sbt and Maven builds (#21).

### Changed

- Gradle: proxy credentials go only to the host and decimal port Gradle
  scopes them to (a hex port or the legacy `proxyPort` gets none), with a
  hint on the 407; the SOCKS user comes only from `JAVA_TOOL_OPTIONS` (#21).
- Pants: coursier variables in jvmup's environment (`COURSIER_MIRRORS`,
  `SCALA_CLI_CONFIG`, …) no longer apply, since Pants clears them for
  coursier; `-D` options in `jvm_options` do (#21).

## 0.10.8 — 2026-12-15

### Fixed

- Mill: Ivy repositories with an `[orgPath]` pattern are listed without
  `maven-metadata.xml` or POM requests (#24).
- Mill before 1.3.0: held-back credentials are sent after a 408 or 429, as
  its coursier does (#24).
- Mill: redirects follow the `passOnRedirect` and `httpsOnly` options of a
  coursier `Authentication`; credentials are dropped on other redirects,
  to the same host too, as coursier drops them (#24).

### Changed

- Mill: `mill-dist` (Mill itself) and scalafmt are in a module of their
  own, `mill`, looked up in Mill's default repositories, which Mill
  downloads them from, instead of the meta-build's. JSON consumers and
  module filters see them move from `mill-build` to `mill` (#24).
- Docs: a scala-cli `repositories.default` stops Mill 1.0.0 itself from
  loading any build; on Mill 1.0.1 and later jvmup's plugin loads (#24).

## 0.10.7 — 2026-12-15

### Fixed

- Proxy credentials are sent with the bytes the build tool uses, also on
  HTTPS tunnels: US-ASCII for Gradle and for Maven 3.8 or Wagon;
  ISO-8859-1 or `credentialEncoding` for Maven 3.9 and later; ISO-8859-1,
  then UTF-8 when asked, for Mill, scala-cli, Pants and Bazel (#22).
- Maven's `credentialEncoding`, `preemptiveAuth` and
  `maven.resolver.transport` options are followed for repository and proxy
  credentials (#22).
- sbt with `useCoursier := false`, and Ivy credentials in Ant, answer a
  `charset="UTF-8"` challenge in UTF-8 (#22).
- JeKa: a repository that speaks only HTTP/1.1 gets JeKa's HTTP/1.1 header
  bytes, and a URL repository with credentials gets Basic twice, as JeKa
  sends it (#22).

### Changed

- A user and password written into a repository URL are sent as the tool
  sends them: decoded for Gradle and Maven 3.9 and later, as written for
  Maven 3.8, Mill and scala-cli, and not at all for sbt (jvmup sent them
  before) (#22).
- A repository or proxy that asks for UTF-8 first gets one ISO-8859-1
  attempt, and an HTTP/1.1-only JeKa host one extra request (#22).

## 0.10.6 — 2026-12-15

### Fixed

- Maven 3.2.5 to 3.6.2 are asked for the model with maven-help-plugin 3.3.0
  instead of jvmup reading the POM files; 3.2.5 is now the oldest Maven
  jvmup runs. For Maven before 3.3.1, `.mvn/maven.config` and
  `.mvn/jvm.config` are ignored, as that Maven ignores them (#23).
- With `--command`, `toolVersion`, global settings and the POM-reader
  fallback follow that Maven, not the project's `mvnw` (#23).
- Settings headers match Maven more closely: a server whose encrypted
  password cannot be decrypted still sends its `<httpHeaders>` (never the
  ciphertext); a header value with an undefined `${env.X}` is sent as
  written; Wagon's `<httpConfiguration>` headers for all and GET requests
  are sent on Maven before 3.9, or with `maven.resolver.transport=wagon`
  (#23).

### Changed

- Maven 3.10: server usernames and passwords are held back as Maven holds
  them back, by origin, `<repositoryOrigins>` and
  `maven.repository.credentialScope` (`strict`, `id`). Headers are still
  sent, and a 401 says what to change. A model without `toolVersion` gets
  the 3.10 rules (#23).

## 0.10.5 — 2026-12-15

### Fixed

- When Gradle, sbt or Maven cannot run on the JDK it was started with
  ("Unsupported class file major version", or an older sbt launcher
  refusing the Security Manager on Java 18 and later), the error now ends
  with a hint to set `JAVA_HOME` or update the tool. Gradle's own message
  names jvmup's init script, which read as a jvmup bug (#26).

## 0.10.4 — 2026-12-15

### Fixed

- Gradle: a constraint on a project of the same build in a `java-platform`
  module (`api(project(":core"))`) is no longer checked as a repository
  module; with a `-SNAPSHOT` version it was reported as missing (#25).

## 0.10.3 — 2026-12-12

Closes the issues left open in 0.10.2: Mill's meta-build and repository
edge cases, the last proxy differences from the JVM and the tools, how
`.mvn/maven.config` is split, and the bytes credentials are sent with.

### Fixed

- Mill (#15):
  - when jvmup cannot read the repositories a module resolves with (the
    plugin did not run, the module's `repositoriesTask` failed, or a
    repository is one jvmup does not search), dependencies the listed
    repositories lack are unchecked with the reason, not missing;
  - build plugins, `mill-dist` and scalafmt are looked up in the
    meta-build's repositories (the `//| repositories:` header or
    `mill-build/build.mill`) and coursier's defaults, not Maven Central
    only;
  - credentials of a coursier `Authentication` with a realm or `optional`
    are held back until the repository asks for them, as coursier does;
  - Ivy repositories laid out as `[organisation]/[module]/[revision]` or
    `[orgPath]/[module]/[revision]` are searched; other patterns, S3, GCS
    and other repository types get a precise warning;
  - on Mill 1.0.0 to 1.0.5, coursier's default repositories are restored
    exactly when `COURSIER_REPOSITORIES` is not set.
- Proxies (#16):
  - Pants and Bazel (rules_jvm_external) builds use coursier's proxy setup,
    as their coursier launcher does: `settings.xml` proxies, scala-cli's
    `httpProxy`, Pants' `[coursier].jvm_options` (Pants 2.34) and, for
    Bazel, `COURSIER_OPTS` and `JDK_JAVA_OPTIONS`;
  - Mill and Bazel builds do not send Basic proxy credentials when
    `-Djdk.http.auth.tunneling.disabledSchemes` (or
    `jdk.http.auth.proxying.disabledSchemes`) names `Basic`, as the JDK
    does; a 407 says why;
  - `-Duser.name` is the SOCKS4 user id and SOCKS5 user name, as in the
    JVM, and a proxy that does not answer SOCKS5 gets a SOCKS4 request on
    the same connection;
  - Maven 3 builds go through `-DsocksProxyHost` from `JAVA_TOOL_OPTIONS`,
    `.mvn/jvm.config`, `MAVEN_OPTS`, `.mvn/maven.config` or `MAVEN_ARGS`,
    as Maven's HTTP client does.
- Maven: `.mvn/maven.config` is read for the settings files,
  `-Dsettings.security` and SOCKS options as the Maven version in use reads
  it: one argument per line from Maven 3.9, at white space before. `-sfile`,
  `-s=file`, `-gs=file` and `--define=` are read as Maven reads them, and
  `-Dsettings.security` in `MAVEN_ARGS` is ignored before Maven 3.9, as that
  Maven ignores `MAVEN_ARGS`. Wrapper properties without an `mvnw` script
  no longer set the Maven version. The failure hint suggests `-s` and the
  path on separate lines. (#17)
- Credentials are sent with the bytes each build tool sends: US-ASCII for
  Gradle; ISO-8859-1 for Maven 3.9+, Leiningen, the Clojure CLI, script
  runners and Ant/Ivy; UTF-8 for Maven 3.8, JeKa and coursier tools. A
  character the tool sends as `?` is sent as `?`, and a 401 or 403 says so.
  A JeKa named repository with credentials and an `Authorization` header
  gets both, Basic first, as JeKa sends them. (#18)
- Maven 3.6.3 to 3.8: jvmup runs maven-help-plugin 3.5.2 there (3.6.0
  needs Maven 3.9), so the full model is read instead of falling back to
  the POM files. The bold `mvn -v` output of Maven 3.6.3 is read, and
  without a wrapper `.mvn/maven.config` follows the rules of the Maven on
  PATH. (#19)
- Maven: headers in a `settings.xml` server's
  `<configuration><httpHeaders>` are sent to that repository or mirror, as
  Maven sends them, and never to another host. (#20)

### Changed

- Model: a new optional module field `repositoriesIncomplete` gives the
  reason a dependency may resolve from repositories jvmup does not list.
  (#15)
- Bazel builds read `http_proxy`, `https_proxy` and `no_proxy` as
  rules_jvm_external does instead of the Go way: `https_proxy` credentials
  are not sent, `http_proxy` serves only http repositories, and a
  `settings.xml` proxy wins over them. (#16)
- A proxy host with white space around it fails the lookup with a message
  naming the property, as the JVM fails, instead of being trimmed. (#16)
- A `settings.xml` or scala-cli configuration that stops coursier's proxy
  setup (Mill, scala-cli, Pants, Bazel) fails lookups with an error naming
  the file, as the tool fails to start, instead of a note. (#16)
- Pants and bleep builds no longer read proxy options from
  `JAVA_TOOL_OPTIONS`, which their native launchers do not see. (#16)
- Maven 3.9 and later: a single line `-s file` in `.mvn/maven.config` gives
  `-s` the value ` file`, which Maven rejects ("The specified user settings
  file does not exist"); jvmup now reads it the same way, so lookups fail
  as the build does. Put `-s` and the path on separate lines. A model
  without `toolVersion` gets the Maven 3.9 rule. (#17)
- JeKa: a header value with a character above U+00FF fails the lookup, as
  it fails JeKa's request. (#18)
- `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD` values are encoded as the
  build tool would encode them, so a non-ASCII password fails in jvmup
  when it fails in the build. (#18)
- Maven: without a wrapper version, jvmup runs `mvn -v` once before the
  effective POM (about 0.13 s) to pick the plugin version. Maven before
  3.6.3 gets the POM-file model and exit code 2, with a message to use
  3.6.3 or later. (#19)

## 0.10.2 — 2026-12-12

Fixes for the issues left open in 0.10.1: Mill repositories set up in
build code, a fuller Maven fallback, the last proxy cases and more
build-file credentials.

### Fixed

- Mill: repositories added by overriding `repositoriesTask` are searched,
  with the coursier `Authentication` (user and password, or headers) Mill
  sends to them. jvmup reads them through a small plugin loaded for one run
  with `--import`, without changing the build's files. The plugin jar is
  built from source in the repository, and CI checks that it matches. (#4)
- `jvmup check --model` on a partial model saved by `jvmup export` (Maven
  could not build the model) reports the build error in `errors` and exits
  2, like a direct check. (#11)
- Maven: a plain password with braces that is not real ciphertext is sent
  as written (trimmed), as Maven does; real ciphertext that cannot be
  decrypted is still never sent. (#12)
- Maven fallback, when Maven cannot build the model (#13):
  - `-D` and `-P` from `.mvn/maven.config` and `MAVEN_ARGS` are read, so
    CI-friendly `${revision}`, `${sha1}` and `${changelist}` resolve;
  - parents and imported BOMs are read from the build or the local
    repository (`-Dmaven.repo.local`, `<localRepository>`); nothing is
    downloaded;
  - profiles are activated as Maven 3.10.3 does (`activeByDefault`, JDK,
    OS, property, file, `-P` with `!id`/`-id`), with `settings.xml` profile
    properties and repositories.
- bleep: `realm` and `optional` in `authentications` hold the credentials
  back until the repository answers with a 4xx (with `realm`, a Basic
  challenge for exactly that realm), as coursier does. `github://`,
  `artifactregistry://` and `gitlab://` resolvers are searched at the HTTPS
  address bleep uses; their token comes from `gh`, `gcloud` or `glab`,
  which jvmup does not run, so a warning names the `JVMUP_REPO_<ID>_*`
  variables to set. (#14)
- JeKa: `jeka.repos.download.headers.*` and `jeka.repos.<name>.headers.*`
  are sent, and `-Dname=value` options in `jeka.cmd._append*` properties
  are used, as JeKa appends them to its command line. (#14)
- `.properties` files are decoded as their tool reads them: ISO-8859-1 for
  Gradle, JeKa, sbt, coursier `mirror.properties`, Ant, Ivy and the
  wrappers; UTF-8 for bld, Amper and coursier `credentials.properties`.
  (#14)
- Proxies, as the JVM and each tool use them (#7):
  - `-DsocksProxyVersion=4` uses SOCKS4;
  - `socksProxyHost` together with `http(s).proxyHost` routes as in the
    JVM: hosts the HTTP proxy skips go through SOCKS unless
    `socksNonProxyHosts` names them;
  - invalid proxy ports fall back as in the JDK, and `Integer.decode` forms
    such as `0x50` are read;
  - `http.nonProxyHosts` and `socksNonProxyHosts` match as in the JDK:
    `*` only at the start or end, and CIDR entries are literal names;
  - Mill 1.1 and later and scala-cli apply coursier's own proxy setup: the
    proxy in the one `settings.xml` coursier reads, else scala-cli's
    `httpProxy` setting, with credentials sent only as coursier sends them.

### Changed

- Mill modules use the repository list Mill resolves with, in Mill's order,
  following coursier's default repositories (`COURSIER_REPOSITORIES`, a
  scala-cli `config.json`) instead of always assuming Maven Central; local
  Ivy repositories such as `ivy2Local` are left out. Each Mill export starts
  Mill once more, without its daemon, which adds a few seconds. If the
  plugin cannot run, the `repositories` tasks are used, with a warning. (#4)
- Exported models have an optional `errors` field; 0.10.1 and earlier
  ignore it. (#11)
- Maven: when Maven cannot be started, the fallback warning says so, and
  `toolVersion` is the wrapper's version or absent. (#13)
- JeKa: a password without a username is sent (Basic `:password`), and a
  blank username and password send nothing, as in JeKa. (#14)
- A JVM proxy port out of range (such as `-Dhttps.proxyPort=70000`) now
  fails each lookup with a message naming the option, as the JVM fails;
  before, that proxy was dropped. (#7)
- Non-ASCII UTF-8 bytes in Gradle, JeKa, sbt, Ant/Ivy and coursier mirror
  `.properties` files are now read as ISO-8859-1, as those tools read them:
  a UTF-8 `é` becomes `Ã©`. (#14)
- A SOCKS5 proxy is offered your user name with an empty password, as the
  JVM does; `java.net.socks.username` and `java.net.socks.password` are not
  used, because no JVM reads them. A SOCKS proxy gets the resolved address,
  as the JVM sends it. scala-cli builds read proxy `-D` options from
  `.scala-jvmopts`, `JDK_JAVA_OPTIONS` and `JAVA_OPTS`. (#7)

## 0.10.1 — 2026-12-12

Fixes for the open issues: encrypted Maven passwords, wrappers in parent
directories, proxies and mirrors the build tool really uses, a partial
report when Maven cannot read the build, and more build-file credentials.

### Fixed

- Maven: server and proxy passwords encrypted with `settings-security.xml`
  are decrypted as Maven 3 does, from the settings files and from Maven's
  effective settings. `-Dsettings.security` is read from `.mvn/jvm.config`,
  `MAVEN_OPTS`, `.mvn/maven.config` and `MAVEN_ARGS`, and `<relocation>` is
  followed. A password that cannot be decrypted is never sent; the 401 or
  proxy error names the server and the file. Plain passwords and user
  names are trimmed, as Maven trims them. (#2)
- Maven: when Maven cannot build the model (for example an unreachable
  parent POM), jvmup reads `pom.xml`, its modules and the parent POMs on
  disk and checks what they declare. Versions it cannot know are unchecked,
  never guessed; Maven's error stays in `errors`, a project warning says
  the model is partial, and the exit code is still 2. `jvmup export`
  prints the partial model and exits 2. (#1)
- Gradle and Maven: a build in a subdirectory uses the `gradlew` or `mvnw`
  of a parent directory, up to the repository root, and reports that
  wrapper's version. (#5)
- "No supported build found" lists the builds in subdirectories. (#5)
- Proxies set in `org.gradle.jvmargs`, global `sbtopts` files, the legacy
  `proxyHost`/`proxyPort` and `socksProxyHost`/`socksProxyPort` properties
  are used. When jvmup runs Gradle or sbt, it uses the proxy properties of
  the build's own JVM, which covers every place the tool reads them from.
  A non-empty `http.nonProxyHosts` gets the JDK's default local hosts
  added, as the JDK does. (#7)
- scala-cli's `repositories.mirrors` setting is used for sbt, Mill,
  scala-cli, bleep and Pants builds, as coursier uses it. The
  `coursier.mirrors` and `coursier.mirrors.extra` Java properties are read
  for Mill and scala-cli; for sbt only their lm-coursier shaded names,
  since sbt ignores the plain ones. (#6)
- `.properties` files are read as `java.util.Properties` reads them:
  `\uXXXX` escapes are decoded and credentials keep trailing spaces
  (Amper, JeKa and bld credentials, Ivy credentials from Ant property
  files, sbt credentials files). sbt credentials files accept sbt's other
  key names (`hostname`, `username`, `user.name`, `pwd`, `pass`,
  `passwd`). (#10)
- Leiningen: `:gpg` and `:creds :gpg` decrypt `credentials.clj.gpg` with
  `gpg`, and the `:auth` profile's `:repository-auth` is used, matched by
  URL or regex as Leiningen does. (#9)
- bld: credentials in the build class (`repository(location, user,
  password)`, `new Repository(...)`, `.withCredentials(...)`, with
  literals or `property("key")`) are used. bld and JeKa: Java system
  properties from `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, bld's
  `bld.javaOptions` and `JEKA_OPTS` win over the property files, as in the
  tools. JeKa: the `jekaGithub` repository gets `GITHUB_TOKEN`. (#9)
- bleep: header authentication (`headers` in `authentications`) is sent to
  its repository, and never to a host it redirects to. (#9)
- Bazel: the `{"repo_url": ..., "credentials": {...}}` form and
  `maven.repository(url, user, password)` give their repository's
  credentials. (#9)
- Mill: credentials written into a repository URL in `repositories` are
  used, as coursier sends them. (#4)

### Changed

- `settings.xml` mirrors apply only to builds whose tool uses them: Maven,
  the Clojure CLI, JBang, Ant and scripts by repository ID; sbt 1.13.2 and
  later, scala-cli and bleep by root URL or `central`, as coursier does
  (sbt 2 only with `COURSIER_MAVEN_SETTINGS`). Gradle, Mill, Pants, Bazel,
  Leiningen, Amper, JeKa, bld, Buck2 and Please builds look up the
  repositories they declare, and a failed lookup names the unused mirror.
  The Gradle wrapper check still honours a mirror of `gradle-releases`. (#8)
- A Gradle build that runs the `gradle` on PATH, because no wrapper was
  found, gets a warning naming that Gradle and its version. (#5)
- Gradle warns, naming the repository, when the init script cannot read a
  repository's credentials on that Gradle version. The credential tests run
  in CI on Gradle 8.5, 8.10.1, 8.14.4, 9.0.0 and 9.9.4. (#3)
- On macOS, the JDK copies the system proxy settings into its proxy
  properties; when jvmup runs Gradle or sbt, lookups now use them too, as
  the build does. (#7)
- Mill: a build that overrides `repositoriesTask` gets a warning that
  repositories added there are not searched. (#4)
- bld: `bld.repo.*` in `lib/bld/bld-wrapper.properties` is used only for
  the extension repositories, as in bld. bleep: a `user` without a
  `password` sends no Basic authentication, as coursier does, and gives a
  warning. (#9)

## 0.10.0 — 2026-12-12

jvmup now also uses the build tool's proxies and mirrors, and the
credentials that the other build tools configure, so lookups work in the
same company networks as the build.

- Proxies: when `HTTPS_PROXY` and `HTTP_PROXY` are not set, lookups go
  through the proxy the build tool would use: Maven's `settings.xml`
  `<proxies>` (an `https` proxy, else an `http` one, as Maven picks them,
  with `nonProxyHosts`), and for the other tools `-Dhttps.proxyHost` and
  `-Dhttp.proxyHost` from `JAVA_TOOL_OPTIONS`, sbt's `.jvmopts`,
  `.sbtopts`, `JAVA_OPTS` and `SBT_OPTS`, Mill's `.mill-jvm-opts`, and
  Gradle's `GRADLE_OPTS` and `systemProp.*` properties. Connection errors,
  timeouts and HTTP 407 name the proxy used and where it was set. Maven
  ignores proxy options in `MAVEN_OPTS`, and so does jvmup.
- Mirrors: sbt, Mill, scala-cli, bleep and Pants builds use coursier's
  mirrors (`COURSIER_MIRRORS`, `mirror.properties`,
  `COURSIER_EXTRA_MIRRORS`); an unusable mirror is a report warning.
- sbt: with `-Dsbt.override.build.repos=true`, only the repositories file is
  searched, as sbt does; the build's and the meta-build's resolvers no
  longer are.
- Leiningen: `:username` and `:password` of repositories (strings, `:env`,
  `:env/NAME`), and `:mirrors`, which were ignored before, are applied.
- Ivy: `<credentials>` in `ivysettings.xml`.
- Bazel: user information in rules_jvm_external repository URLs, and
  `~/.netrc` machine entries.
- Amper (repository `credentials` blocks), JeKa
  (`jeka.repos.*.username/password`, now also from the environment and
  `global.properties`), bld (`bld.repo.<name>.username/password`, now also
  from `local.properties`, `~/.bld/bld.properties` and the environment) and
  bleep (`authentications` in its user `config.yaml`).
- These credentials are used for lookups only: they never appear in
  `jvmup export`, reports or messages.

## 0.9.0 — 2026-12-11

jvmup now uses the same configuration as your normal build: it asks Maven,
Gradle and sbt which settings and credentials they resolved, instead of only
reading the files it knows (#1).

- Maven: jvmup asks Maven for its effective settings
  (`help:effective-settings`, a second short Maven start during a check, not
  during `jvmup export`) and uses their servers and mirrors for its lookups,
  so settings named in `~/.mavenrc`, `MAVEN_OPTS`, a wrapper or `MAVEN_ARGS`
  are honoured. If that fails, the settings files are read as before;
  `check --model` still reads the files.
- Maven: `-s`/`-gs` in `MAVEN_ARGS` are passed to Maven on the command line,
  so Maven before 3.9 (which ignores `MAVEN_ARGS`) uses the same settings
  files as jvmup's lookups. Within one source the first `-s` wins, as in
  Maven.
- Maven: when Maven cannot read the build (a non-resolvable parent POM, BOM
  or extension), the error leads with Maven's own line, says which settings
  files Maven was given, and suggests `MAVEN_ARGS="-s <file>"` or
  `.mvn/maven.config` (#1).
- Maven: a server in Maven's effective settings whose password is encrypted
  with `settings-security.xml` is skipped, and a 401 or 403 explains why.
- Gradle and sbt: jvmup uses the repository credentials the build tool
  resolved (init.d scripts, credentials in build code, environment lookups,
  `credentials(PasswordCredentials)`, `SBT_CREDENTIALS`, `Credentials(file)`,
  meta-build credentials). They win over the files jvmup reads;
  `JVMUP_REPO_*` still wins. Rows that failed with HTTP 401 can now be
  checked, which can change `--fail-on-updates` and `--strict` exit codes.
  Gradle credentials of repositories that share a name (unnamed `maven`)
  are matched by host, or ignored with a warning. Gradle HTTP header and AWS
  credentials are not used.
- With `--format json`, a check whose build or model cannot be read still
  prints a report: no modules or results, the error in `errors`, exit code 2
  as before (#1).
- Sonatype OSSRH addresses below `/service/local/` on `oss.sonatype.org`
  and `s01.oss.sonatype.org` (sbt's `Opts.resolver.sonatypeReleases`), which
  answer every request with HTTP 402 since OSSRH was shut down in June 2025,
  are not searched; its releases are on Maven Central. Each gets one warning instead of an HTTP 402 error per lookup,
  so `--strict` no longer exits 3 for them; a module whose only repositories
  are retired is unchecked ("every declared repository is retired").

## 0.8.0 — 2026-12-08

- Breaking: a model that uses a field name renamed in 0.7.0, `unchecked`
  (now `uncheckedReason`) or a content rule's `module` (now `artifact`), is
  refused with exit code 2 and a message naming the new field. 0.7 read the
  old names; ignoring them instead would look up dependencies the adapter
  meant to skip. Models written by `jvmup export` 0.7 or later are not
  affected.
- Release archives carry a signed build attestation; check one with
  `gh attestation verify <archive> -R frikit/jvm-dependency-updates`
  ([getting started](docs/getting-started.md#1-install)).
- Fixed: when the Mill daemon did not start in time, as on a busy machine,
  jvmup exported only `mvnDeps`, without Scala versions, and warned. It now
  runs that Mill command once more first.
- The [compatibility](docs/compatibility.md) page says what 1.0 will
  promise more precisely: `--concurrency` and `--timeout` defaults may
  change, a new status value needs a new report `schemaVersion`, fixes to
  version ordering are bug fixes, and the release archives, checksums,
  attestations, Homebrew formula and Scoop bucket are part of the promise.

## 0.7.1 — 2026-12-08

- Fixed: a repository password containing an unencoded `/`, `?` or `#`
  could move the host jvmup searched, and appear in `jvmup export`. Such a
  repository is now not searched; a warning shows its URL without the
  password and says to percent-encode it or use `JVMUP_REPO_<ID>_*`. An
  `@` in a path (`https://host/path@v2`) keeps its host; after a host with
  a port it must be written `%40`.
- Fixed: messages and the JSON report remove everything up to a URL's last
  `@`, and the JSON report no longer prints repository IDs with
  credentials.
- Changed: credentials written into Mill repository URLs are no longer used
  or exported; set `JVMUP_REPO_<ID>_*` or coursier credentials.
- Fixed: a `.properties` key alone on its line is read as an empty value,
  as Java does. This can change a version read from Ant, JeKa, bld or a
  wrapper properties file.
- Fixed: Mill exports no longer contain empty dependency rows.
- Fixed: Ivy settings included by a Windows `file:` URL are found.
- CI fails when a package's unit-test coverage drops more than two points
  (`scripts/coverage.sh`).
## 0.7.0 — 2026-12-07

- Fixes found by new edge-case and fuzz tests:
  - Passwords containing `@`, and repository URLs that cannot be parsed,
    are no longer partly shown in Amper, bld and script messages.
  - Pants, Bazel, Please and Buck2 files that start with a byte order mark
    now read their first section or call.
  - A malformed statement such as `f(1) junk` no longer yields `f`'s
    dependencies as well as reporting it skipped.
  - sbt's `project/build.properties` is read as Java properties
    (`sbt.version: 1.9.9`, the last value wins).
  - Deeply nested TOML, YAML, version catalogs and bld `version()` calls
    are rejected quickly instead of exhausting memory or time.
- The JSON report (`--format json`) starts with `"schemaVersion": 1`, the
  version of the report format, separate from the model's
  `project.schemaVersion`.
- New [compatibility](docs/compatibility.md) page: what stays stable across
  1.x releases (commands, flags, exit codes, the JSON report and the model,
  environment variables) and what may change.
- Breaking: two model fields are renamed. `dependency.unchecked` is now
  `uncheckedReason`, and the Gradle content-filter rule field `module` is now
  `artifact`. `jvmup export` writes only the new names, and so does the JSON
  report in `results[].dependency` and `project`. Models written by 0.6 still
  load: the old names are read too. To adapt, read
  `.uncheckedReason // .unchecked` (and `.artifact // .module`) in scripts that
  must work with both versions.
- `managedBy` must name its owner word on its own: `bom x`, `parent x`,
  `platform(...)` and `dependencyManagement [version]` are managed as before,
  but a value that merely starts with the letters, such as `bombastic` or
  `parentheses`, is now informational and the dependency is looked up. No
  exporter writes such values; a hand-written model that does gains rows
  (`--fail-on-updates`).
- Breaking: Mill repositories are identified by the URL's host (with the
  port when it is not the default) instead of the whole URL, as scala-cli,
  Ant and script repositories are, so `JVMUP_REPO_<ID>_*` for
  `https://repo.example.com/maven2` is now
  `JVMUP_REPO_REPO_EXAMPLE_COM_USERNAME`, and a `settings.xml` `<server>` or
  mirror with that host as `<id>` now applies. Set the new variable names.
  scala-cli, Ant and script repositories on a non-default port now keep the
  port in their ID (`repo.example.com:8443`).
- Breaking: in the JSON report, `incompleteRepositories` is renamed
  `failedRepositories`. `repositoryId` is now set whenever a repository had
  metadata for the dependency (also for `current` rows whose version it does
  not list, and for rows a qualifier or cross build leaves `unchecked`), and
  is the repository's ID, else its host, as in error messages, instead of
  the bare, possibly empty ID. Read `.failedRepositories // .incompleteRepositories`
  to support both versions.
- Breaking: `missing` is counted on its own. The JSON `summary` gains
  `missing`, and `summary.unchecked` now counts only `unchecked` rows (it
  counted both). Text lists missing rows in their own `Missing` group, the
  summary line reads `… 1 unchecked, 2 missing`, and the Markdown Status
  column always starts with the status word, followed by the reason
  (`missing: missing from declared repositories`, `unchecked: dynamic
  version`). `--strict` still treats both as incomplete. Scripts that want
  the old total can add `.summary.unchecked + (.summary.missing // 0)`.
- Breaking: `--format json` lists every row, `current` ones included;
  `--show-current` now only affects text and Markdown. Scripts that relied
  on JSON leaving out current rows should filter on `.status`.
- JSON report: `results[].dependency.kind` is always set; it is `library`
  when the model leaves it out (JBang scripts, scala-cli, hand-written
  models), so `select(.dependency.kind == "library")` finds every library.
  Exports and `project` in the report are unchanged.
- Warnings are printed once: in text and Markdown reports as `Warning: …`
  (no longer also as `jvmup: warning: …` on stderr), and on stderr for
  `--format json` (also in `project.warnings`) and `jvmup export`.
- Breaking: `--strict` exits **3** when the check is incomplete (a row is
  unchecked or missing, or a repository failed), instead of 2. Exit 2 now
  means only an error: bad flags, an unreadable build, a failed export.
  Precedence is 2, then 3, then 1. CI jobs that treated exit 2 as
  "incomplete" should test for 3; jobs that fail on any nonzero exit need
  no change. The sbt, Gradle, Maven and Mill plugins (and the sbt and Gradle
  drop-ins) report exit 3 as `jvmup: check incomplete (exit 3)`.
- Breaking: `--format` and every `--include`/`--exclude` pattern are checked
  before the build is exported, and a bad value exits 2 at once. Before, an
  invalid pattern such as `--include '['` exited 0 with the error only in
  the report, and `--format xml` failed only after the whole check.
- Breaking: `jvmup export` exits 2 when given a flag that only changes the
  check or the report (`--format`, `--include`, `--exclude`,
  `--fail-on-updates`, `--strict`, `--show-current`, `--pre-release`,
  `--concurrency`, `--timeout`, `--no-color`); it used to ignore them. Drop
  them from `export` command lines. `--tool`, `--command`, `-v` and `--model`
  still apply; `jvmup export --model old.json` rewrites a 0.6 model with the
  new field names.
- `jvmup help`, `-h` and `--help` print the usage on stdout and exit 0.
  `help` was taken as a directory name before.
- JSON report: `project.warnings` is always a list, empty when there are no
  warnings, like `errors` (it was left out when empty).
- Docs: the `--tool` flag lists all 17 tools, the JSON fields `reason` and
  `repositoryId` are described, and `JVMUP_INTEGRATION` moved from the
  public environment variables to CONTRIBUTING (it only affects this
  repository's tests).

## 0.6.0 — 2026-12-07

- Maven builds: the settings file named with `-s` / `--settings` in
  `.mvn/maven.config` or `MAVEN_ARGS` is read instead of
  `~/.m2/settings.xml`, and the global settings (`-gs`, else `conf/settings.xml`
  of the wrapper's distribution, of `mvn` on `PATH` or of `MAVEN_HOME`) are
  read too, user entries winning, as in Maven. Servers and mirrors there now
  apply, so private repositories may answer and add rows
  (`--fail-on-updates`); a 401 or 403 names the file.
- Integration tests check credentials (`~/.sbt`, coursier, `settings.xml`,
  Gradle properties, `JVMUP_REPO_*`) and a `settings.xml` mirror through
  real sbt, Maven, Gradle and Mill builds.
- Maven: a plugin update that needs a newer Maven than the build's is
  labelled, such as `-> 2.26.0 (needs Maven 3.9.0)`, from the candidate
  POM's `<prerequisites>`; JSON results gain `requiresMaven`. The columns
  still show the newest versions; no rows, statuses or exit codes change.
- Maven exports set `toolVersion`: the wrapper's Maven version, otherwise
  the version of the Maven that ran.
## 0.5.0 — 2026-12-07

- Gradle: dependencies behind repository content filters (`content { }`,
  `mavenContent { }`, `exclusiveContent { }`) are checked, only in the
  repositories the filters admit, instead of being unchecked. Repositories
  in the model gain an optional `content` filter. On detekt, unchecked rows
  went from 93 to 0.
- Gradle: dependencies replaced through `dependencySubstitution` (by a
  project or an included build) are unchecked with the reason instead of
  looked up and reported missing; when the replacement is another module,
  that module is checked as its own row.
- Gradle: dependencies of JVM test suites (`testing.suites`) are exported,
  with the framework version given to `useJUnitJupiter(v)`,
  `useKotlinTest(v)`, `useSpock(v)`, `useJUnit(v)` or `useTestNG(v)`.
- These Gradle changes check rows that were unchecked and add test-suite
  rows, so `--fail-on-updates` can exit 1 where it did not; `--strict` sees
  fewer unchecked rows on filtered builds and new ones for substitutions.
- Credentials: coursier credentials (`COURSIER_CREDENTIALS`,
  `credentials.properties`, as sbt, Mill and scala-cli use them) are read
  for every build, matched by host with coursier's https-only, realm and
  pass-on-redirect rules. Gradle builds read `<name>Username` and
  `<name>Password` from `gradle.properties` (build root, then Gradle user
  home) and `ORG_GRADLE_PROJECT_*`, for repositories declared with
  `credentials(PasswordCredentials::class)`. The order, a later source
  winning: `~/.sbt` files, coursier, `settings.xml`, Gradle properties,
  `JVMUP_REPO_*`. Private repositories that failed before can now answer
  and add rows (`--fail-on-updates`); a stale coursier or Gradle credential
  now takes precedence over `~/.sbt` files or `settings.xml` and can turn a
  working lookup into a 401 (`--strict`).
- A 401 or 403 now says where the refused credentials came from, or which
  `JVMUP_REPO_*` variables (and Gradle properties) to set.
- Windows: release zips for amd64 and arm64, and a Scoop package
  (`scoop bucket add frikit https://github.com/frikit/homebrew-tap`, then
  `scoop install frikit/jvmup`). sbt, Mill, Maven and Gradle
  exports now run on Windows and are tested in CI, including builds and
  wrappers under paths with spaces. Before, they failed there.
- Windows: `.bat` and `.cmd` launchers (`gradlew.bat`, `mvnw.cmd`,
  `mill.bat`, `sbt.bat`) run through `cmd.exe` with every argument quoted;
  an argument containing `%` is refused. sbt's JVM properties are passed in
  `JAVA_TOOL_OPTIONS`, after any value it already has. For sbt 2 with the
  project and `%TEMP%` on different drives, the injected plugin compiles in
  `project\target\jvmup-meta-*`, removed after the run.
- Windows: a relative `--command` (`.\gradlew`) is looked up in the build
  directory, as on other systems.
- sbt: other `crossScalaVersions` are checked. A dependency is offered only
  versions published for every Scala version the project builds for;
  dependencies declared only for some of them (`scala3-library`,
  `scala-library` 2.12, compiler plugins) get their own rows, labelled with
  their Scala version, such as `(Scala 3.3.1)`. Existing `scala-library` rows
  of cross-built projects gain the same label. When newer versions exist but
  none is published for every Scala version, the row is unchecked with the
  reason, as for other version qualifiers. The export gains `crossBuilds`
  and results gain `scalaVersions` and `crossArtifacts`. This adds rows to
  cross-built sbt projects, so `--fail-on-updates` can exit 1 and `--strict`
  can exit 2 where they did not. A project sbt cannot evaluate at another
  Scala version is warned about and checked at its current one.

## 0.4.0 — 2026-12-07

- When a repository fails and another answers, the result is still
  decided from the answers, but now names the failed repository: the text
  row ends with `(private failed)`, markdown adds it to the status, and
  JSON results get `incompleteRepositories`. The grouped `Error` line says
  how many results may be stale, and names the `settings.xml` mirror when
  one was asked (`private via mirror corp: …`). Statuses, counts and exit
  codes do not change; scripts that match the exact `Error` text may need
  updating.
- sbt, Mill, scala-cli and Bleep: the scalafmt `version` in the root
  `.scalafmt.conf` is checked as `org.scalameta:scalafmt` (artifact
  `scalafmt-core_2.13`, kind `build`). Builds with a `.scalafmt.conf` get
  one new row, which can make `--fail-on-updates` exit 1, or `--strict`
  exit 2 when the version is a substitution. A `.scalafmt.conf` without a
  `version` adds a warning.
- Maven: dependencies declared inside a `<plugin>` (in `<plugins>` or
  `<pluginManagement>`) are checked, as `build` rows whose scope is the
  plugin, e.g. `com.puppycrawl.tools:checkstyle [maven-checkstyle-plugin]`.
  This adds rows, so `--fail-on-updates` and `--strict` can now exit 1 or 2
  where they did not. Plugin dependencies inherited from an external parent
  are not reported, like the parent's plugins.
- Maven: maven-compiler-plugin `annotationProcessorPaths` (in the plugin's
  and its executions' `<configuration>`) are checked as libraries in scope
  `annotationProcessor`. A path without a version takes it, and its
  `managedBy`, from dependency management, as the compiler plugin does; with
  no entry there it is reported as unchecked. This adds rows.
- Maven: build extensions in `.mvn/extensions.xml` are checked as `build`
  rows of the first module. The file is found like Maven finds it, in the
  nearest `.mvn` directory at or above the project. An extension whose
  coordinates use `${...}` is reported as unchecked. This adds rows.
- Maven: dependencies, dependency management, BOM imports and plugins (with
  their dependencies and processor paths) declared in a profile are
  reported when the profile is active in the export run, with their usual
  scopes. A profile is active as Maven decides for that run (JDK, OS,
  property, file, `.mvn/maven.config`, `settings.xml`); inactive profiles
  are still left out. A top-level declaration that an active profile
  overrides keeps its own row next to the profile's. This adds rows.
- Gradle: included builds (also those included in `pluginManagement`) and
  `buildSrc` are exported, so their dependencies and plugins are new rows.
  Their modules come after the main build's and are named by their place in
  the build tree, as Gradle names tasks: `:build-logic`, `:libs:core`,
  `:buildSrc`, `:libs:buildSrc`. Each carries the nested build in the
  model's `build` field and the repositories that build declares. Their
  dependencies keep the kind `library`. To configure every included build,
  jvmup asks for the `:help` task of each one Gradle has not configured by
  then (one with explicit `dependencySubstitution`); Gradle may create
  `.gradle` or `build` directories there, as it does for any build it
  configures. If such a build fails to configure, the export still succeeds
  with a warning. An included build that exports nothing is named in a
  warning.
  Dependencies whose `group:name` is a project of an included build are
  now unchecked ("Built by included build :libs") instead of "missing from
  declared repositories". On detekt this adds 28 rows (14 on detekt 1.23); on Exposed, 4.
  `--fail-on-updates` can exit 1 and `--strict` exit 2 where they did not.

- Gradle: dependencies that plugins add to tool configurations of their own
  are no longer reported, so there are fewer rows and fewer updates. On
  Exposed this removes 218 of 528 rows: binary-compatibility-validator's
  asm, asm-tree and kotlin-metadata-jvm, Dokka's own plugins and Kover's
  agent, repeated in every module. The rule keeps a dependency whenever a
  build script, version catalog or the source of `buildSrc` or an included
  build names its artifact or any of its configurations, or one of its
  configurations belongs to a Java or Kotlin source set. The `kotlin-dsl`
  plugin at the version Gradle expects, and the Kotlin it adds to
  `embeddedKotlin` and `compilePluginsBlocksPluginClasspath`, are no longer
  reported either: Gradle sets those versions. `--fail-on-updates` can
  exit 0 where it exited 1.

## 0.3.2 — 2026-12-07

- Gradle: Kotlin Gradle plugin 2.4 and later no longer add
  `kotlin-build-tools-compat` and `kotlin-build-tools-impl` rows in the
  `kotlinAbiValidationCompatClasspath` scope to every Kotlin module. The
  plugin owns those versions; its own row stays.
- sbt: configuration names that contain `-` are shown whole, so
  `scala-js-test-plugin` and `scala-tool` are no longer shown as `[scala]`,
  and `compile-internal` is no longer shown as `[compile]`.
- Maven: modules added by an active profile's `<modules>` are exported.
  Modules of inactive profiles are still left out. A reactor project that
  cannot be matched to a module POM is reported as a warning, and the rest
  of the build is exported instead of failing.
- Maven `settings.xml`: `${env.NAME}` and `${user.home}` are expanded in
  `<servers>` and `<mirrors>`, as Maven does. They were sent literally. A
  server whose variable is not set is ignored, and a 401 or 403 from its
  repository names the variable. A mirror whose variable is not set fails
  the lookup; the mirrored repository is not used instead.
- sbt: the export works when the temporary directory has a space in its
  path.
- sbt, Maven, Gradle and Mill: a process the build tool leaves running with its
  output open (such as a Gradle daemon) no longer makes `jvmup` hang after
  the build tool exits.
- Groundwork for Windows, which is still not supported and has not been
  run there: code to read `file:` URLs with a drive letter
  (`file:/C:/Users/me/.m2/repository`), run `mvnw.cmd` and `mill.bat`, and turn colours on
  in the console or leave them out. The repository checks out with LF line
  endings.
- Mill: Mill below 1.0 now exits 2 with a clear message before Mill runs.
  The version comes from `.mill-version`, `.config/mill-version` or the
  `//| mill-version:` header, else from `mill --version`. Before, Mill 0.x
  failed on `--ticker`, and Mill 1.x run on a 0.x build reported its own
  `scala3-library` and nothing else.
- Mill: a `build.sc` or `build.mill.scala` build exits 2 unless it uses
  Mill 1.0.x; Mill 1.1 and later read only `build.mill` and reported the
  same wrong row.
- Mill: a test module with the same `scalaVersion` as its parent no longer
  gets its own Scala library row.
- Mill: test modules of the root module (`test`, `test.*`) are scoped
  `test`, not `compile`.

## 0.3.1 — 2026-12-06

- `--tool` no longer runs a build tool in a folder without that tool's
  build files. sbt and Mill created `project/`, `target/` or `out/` there
  and reported their own version; Gradle reported nothing and exited 0.
  It now exits 2 with the files it looked for.
- Mill: a module's `scalaVersion` is checked as `scala-library` (or
  `scala3-library_3`), as sbt, Bleep and scala-cli already do.
- Maven: a plugin whose version comes from `<pluginManagement>` is shown as
  managed by `pluginManagement`, not `dependencyManagement`. JSON
  consumers: `managedBy` values starting with `pluginManagement` are
  managed.

## 0.3.0 — 2026-12-06

- Thirteen more build tools, read from their files without running them:
  Bazel (`rules_jvm_external` in `MODULE.bazel` and `WORKSPACE`), Pants,
  Please, Buck2, Kotlin Toolchain (formerly Amper), Bleep, JeKa, bld,
  Leiningen, Clojure CLI (`deps.edn`), Ant (Ivy and Maven Resolver Ant
  Tasks), scala-cli, and scripts (JBang, Kotlin `.main.kts`, Groovy Grape).
  See `docs/supported-builds.md`.
- `jvmup --help` and the "no supported build found" error list every tool
  and the files that select it; `--tool` accepts every tool name.
- Examples for every supported tool and language live in
  [jvm-dependency-updates-examples](https://github.com/frikit/jvm-dependency-updates-examples),
  tested in CI against the release and `main`.
- Documentation: supported builds; a survey of JVM build tools (tools with
  no release in five years left out).

## 0.2.1 — 2026-12-06

- Old releases numbered by date (`commons-collections` `20040616`, `asm`
  `20041228.180559`) are no longer offered as updates to normal versions.
- When the newest version is a relocation POM, the report names the new
  coordinates: `7.4.17.Final (moved to org.hibernate.orm:hibernate-core)`,
  and JSON output has a `relocation` object.
- The Gradle wrapper version (`gradle/wrapper/gradle-wrapper.properties`) is
  checked, in a module named `gradle wrapper`, against
  `repo.gradle.org`. A newer Gradle counts for `--fail-on-updates`, and an
  unreachable `repo.gradle.org` for `--strict`; skip the check with
  `--exclude 'org.gradle:gradle'`.
- `--include` and `--exclude` also match the name shown in the report
  (`org.typelevel:cats-core` as well as `cats-core_2.13`).
- In a folder with no sbt, Mill, Maven or Gradle build, the message lists
  the files that were looked for and says nothing was checked.
- Documentation: comparison with other update checkers (sbt-updates, Mill,
  Scala Steward, gradle-versions-plugin, versions-maven-plugin, Renovate,
  Dependabot and others), with side-by-side runs and a list of gaps; a
  "Related projects" section in the README.

## 0.2.0 — 2026-12-06

- Install with Homebrew: `brew install frikit/tap/jvmup` (macOS and Linux,
  amd64 and arm64).
- The repository is public.
- Release workflow: release notes come from this changelog, archives include
  the licence, the Homebrew formula is updated automatically and checked
  with `brew install` on macOS and Linux; tags with a hyphen become
  pre-releases.
- `jvmup version` reports the module version for `go install …@vX.Y.Z`
  builds instead of a fixed development string.
- Documentation: getting started, usage, version rules, repositories and
  credentials, troubleshooting, integration guides (plugins, CI, model),
  architecture, contributing, `AGENTS.md`, `llms.txt` and `llms-full.txt`.

## 0.1.0 — 2026-12-05

First release.

- `jvmup check`, `export` and `check --model` for sbt 1.x/2.x, Mill, Maven
  and Gradle (Groovy and Kotlin DSL) builds.
- Lookups only in declared repositories, with credentials
  (`settings.xml`, sbt credentials, environment), mirrors, Ivy-layout sbt
  plugin repositories and directory-listing fallback.
- Version rules: Maven ordering, pre-release and flavour handling, Scala
  binary lines, managed and dynamic versions.
- Text, Markdown and JSON reports; `--fail-on-updates` and `--strict`.
- Plugins (built locally, not published): sbt-jvmup, Gradle plugin
  `io.github.frikit.jvmup`, `jvmup-maven-plugin`, mill-jvmup; plus drop-in
  files.
- Release binaries for macOS and Linux (amd64, arm64).
