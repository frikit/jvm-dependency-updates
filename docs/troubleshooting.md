# Troubleshooting

Start with `jvmup -v` (shows the build tool's output) and `jvmup export`
(shows what was read: modules, dependencies, repositories).

## "no supported build found"

`jvmup` found none of the build files it knows in the directory, so it
checked nothing and exited with code 2. The message lists the files it
looked for. Run `jvmup` in the build root, or pass the directory:
`jvmup path/to/build`. See [usage](usage.md#detection). Folders holding only
non-JVM build systems (npm, Cargo and so on) are not supported.

When the subdirectories hold builds, the message lists them, for example a
repository that keeps several Gradle builds next to one shared `gradlew`:

```text
builds in subdirectories:
  app (gradle)
  services/api (maven)
```

Run `jvmup` once for each of them. The search goes three levels down, skips
hidden folders, `build`, `target`, `out` and `node_modules`, and does not look
inside a build it found. scala-cli and script folders are not listed.

## The Gradle wrapper row fails or is unwanted

Since 0.2.1 the version in `gradle/wrapper/gradle-wrapper.properties` is
checked against `https://repo.gradle.org/gradle/libs-releases` (as
`org.gradle:gradle-tooling-api`, which is released with every Gradle
version). If that host is blocked, the row is reported as unchecked with
an error, which makes `--strict` exit 3. A Maven `settings.xml` mirror whose
`mirrorOf` matches `gradle-releases` (or `*`) is used instead; it must proxy
`repo.gradle.org`, because Maven Central has only an old nightly of the
Tooling API. Use `mirrorOf` `*,!gradle-releases` to leave it out of the
mirror. To skip the check, pass `--exclude 'org.gradle:gradle'`.

## `brew upgrade jvmup` says the old version is already installed

Homebrew refreshes taps by itself only once every 24 hours
(`HOMEBREW_AUTO_UPDATE_SECS`), so a release from the last day is not seen
yet. Run `brew update && brew upgrade jvmup`, then check with
`jvmup version`. If that still prints the old version, another `jvmup`
comes first on your `PATH`: `which -a jvmup` lists them (for example one
from `go install` in `~/go/bin`).

## The build tool fails or is not found

`jvmup` runs the project wrapper (`./gradlew`, `./mvnw`, `./mill`) when there
is one, else the tool on `PATH`. Use `--command /path/to/tool` to choose.
A Gradle or Maven build in a subdirectory uses the `gradlew` or `mvnw` of a
parent directory, up to the repository root, as `./gradlew -p app` or
`../mvnw` would. When jvmup runs the `gradle` on `PATH` because no wrapper
was found, the report warns and names that Gradle and its version.
Run `jvmup -v` to see the tool's own error; the build must load with the
same JDK and environment you use for it normally.

An older Gradle or sbt cannot run on a newer JDK: Gradle 8.5 on Java 25
fails with "Unsupported class file major version 69", often naming jvmup's
init script because that is the first file it compiles, and an older sbt
launcher (such as sbt 1.4.9) fails with "The Security Manager is
deprecated" on Java 18 and later. jvmup adds a hint to these errors. Set `JAVA_HOME` to a JDK that
version supports (for example `JAVA_HOME=$(/usr/libexec/java_home -v 21)
jvmup .` on macOS), or update the tool. jvmup supports build tools that run
on Java 17, 21 and 25: a tool version that needs an older JDK has to be
updated.

Maven 3.2.5 is the oldest Maven jvmup runs; with an older one (also
through `mvnw`) it reads the POM files itself and exits `2` (see [which
Maven versions](supported-builds.md#which-maven-versions)).

## Maven: "Non-resolvable parent POM" (or import POM, or extension)

Maven could not download something it needs to read the build, such as a
parent POM, an imported BOM or a build extension, so jvmup could not
export the build. The error leads with Maven's own line, then says which
settings files Maven was given, then shows the last lines of Maven's
output (`jvmup -v` shows all of it).

From 0.10.1 jvmup then reads `pom.xml` and its modules itself, and checks
what they declare. See [when Maven cannot build the
model](supported-builds.md#when-maven-cannot-build-the-model) for what that
leaves out. From 0.10.2 it also reads parents and imported BOMs that are in
the local repository, `-D` and `-P` from `.mvn/maven.config` and
`MAVEN_ARGS`, and activates profiles as Maven does; a parent or BOM that is
still missing is named in the project warning. Building once with network
access, so Maven puts them in the local repository, fills the gap. The run still exits `2`, and Maven's error is in the report's
errors.

The usual cause is a repository, mirror or credentials that live in a
settings file other than `~/.m2/settings.xml`, which you name when you run
Maven yourself (`mvn -s ~/.m2/corp-settings.xml ...`). Name it for jvmup
too, in either of these ways:

```sh
MAVEN_ARGS="-s $HOME/.m2/corp-settings.xml" jvmup
```

or two lines in `.mvn/maven.config` in the build root (Maven then uses
them for every run, not only jvmup's). Maven 3.9 and later read one
argument per line, so `-s` and the path go on separate lines:

```text
-s
${user.home}/.m2/corp-settings.xml
```

Maven expands `${user.home}` there from 3.9.2; for an older Maven, write
the full path.

jvmup passes a `-s` from `MAVEN_ARGS` to Maven itself, so it works with
Maven before 3.9 as well, and reads the same file for its own lookups. See
[repositories and credentials](repositories-and-credentials.md#4-maven-settingsxml-servers).

## `Error: <repo>: metadata request returned HTTP 402`

The repository refuses requests ("Payment Required"). It is usually a
repository that was shut down.

From 0.9.0 jvmup does not search the Sonatype OSSRH addresses that answer
402: those below `/service/local/` on `oss.sonatype.org` and
`s01.oss.sonatype.org`. Sonatype shut down OSSRH in June 2025, and
everything published there is on Maven Central. (Its
`/content/repositories/releases/` addresses still redirect to Maven Central
and are searched as usual.) A build that still declares one gets a warning,
`repository sonatype-releases not searched: ...`, instead of an error, so
`--strict` is not affected. Some plugins add it to
every build (for example as `Opts.resolver.sonatypeReleases` in sbt). To
remove the warning, find where the resolver comes from (`sbt "show
resolvers"`, `jvmup export | jq '.modules[].repositories'`) and remove it
from the build or the plugin that adds it; in sbt,
`ThisBuild / resolvers ~= (_.filterNot(_.name == "sonatype-releases"))`
does it for one build.

For any other repository, ask its owner; the error only makes `--strict`
exit 3 when other repositories answered.

## `Error: <repo>: metadata request returned HTTP 401` (or 403)

The repository needs credentials. The text in brackets says which
credentials were sent and were refused, or, when none were found, the
`JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD` variables to set. See
[repositories and credentials](repositories-and-credentials.md) for every
source (sbt, coursier, `settings.xml`, Gradle properties); check the
repository ID with `jvmup export | jq '.modules[].repositories'`.

`... not sent: the 401 came from <host> after a redirect` means that the
repository sent jvmup on to another host, which wants a login of its own; the
repository's login never goes there, and is not known to be wrong.

A repository that takes a token in a header, such as a GitLab package
registry's `Private-Token`, gets it from 0.10.3 from the `<httpHeaders>`
of the `settings.xml` server with the repository's ID, as Maven does (see
[HTTP headers](repositories-and-credentials.md#4-maven-settingsxml-servers)).

`... does not read settings.xml, and jvmup ...` means that a `settings.xml`
server has the repository's ID, but the build tool never sends its login, so
jvmup holds it back: it goes only after a 401 that asks for Basic
authentication, over `https://`, to an origin that the settings declare for
the ID, if they declare one. Set `JVMUP_REPO_<ID>_USERNAME` and
`JVMUP_REPO_<ID>_PASSWORD` to send a login with the first request (see
[build tools that do not read
settings.xml](repositories-and-credentials.md#4-maven-settingsxml-servers)).

`Maven does not send its username and password to https://...` means the
build runs Maven 3.10 (or Maven 4 from 4.0.0-rc-7), which binds server
credentials to the origins declared for the server's ID; jvmup holds them
back as Maven does. Add the origin to the server's `<repositoryOrigins>`
(Maven 3.10 only), or set `maven.repository.credentialScope=id` (see
[credentials bound to
origins](repositories-and-credentials.md#4-maven-settingsxml-servers)). The
warning `Maven sends its username and password to https://... and warns`
is Maven's own warning for an ID with no declared origin: the credentials
are sent, and adding the origin to `<repositoryOrigins>` silences both.

Gradle builds that read credentials in the build script under their own
property names (`providers.gradleProperty("artifactoryUser")`) need no
variables when jvmup runs Gradle, which reports the credentials it resolved.
With `jvmup check --model` they need the `JVMUP_REPO_*` variables: there
jvmup only knows Gradle's `<name>Username` and `<name>Password` convention.

## Lookups time out or fail to connect behind a company proxy

The build works but jvmup reports `metadata request timed out` or
`connection refused` for every repository. jvmup uses `HTTPS_PROXY` /
`HTTP_PROXY` when set (for Leiningen only `http_proxy`, as Leiningen reads
it), else the proxy the build tool uses: Maven's
`settings.xml` `<proxies>` (and `-DsocksProxyHost`, for example in
`MAVEN_OPTS`); for
Gradle, sbt and Mill the proxy properties of the JVM jvmup ran them in,
wherever they were set; for other tools `-Dhttps.proxyHost`, the legacy
`-DproxyHost` or `-DsocksProxyHost` in `JAVA_TOOL_OPTIONS` and the tool's
options files; for Mill, scala-cli, Pants and Bazel also the
`settings.xml` proxy and the scala-cli `httpProxy` setting that coursier
applies, and for Bazel `https_proxy` as rules_jvm_external reads it,
`--repo_env` in `.bazelrc` included (see
[proxies](repositories-and-credentials.md#proxies) for every source). The
error names the proxy used and where it was set,
`(through proxy proxy.example.com:3128 from settings.xml proxy corp)` or
`(through proxy 127.0.0.1:3128 from -Dhttps.proxyHost (Gradle's JVM))`,
or why a proxy was skipped. If your proxy is set somewhere jvmup does not
read, set `HTTPS_PROXY` for the run (for a Bazel build the variables as
rules_jvm_external reads them, for a Leiningen build `http_proxy`):

```sh
HTTPS_PROXY=http://proxy.example.com:3128 jvmup
```

HTTP 407 means the proxy wants credentials: give them in `settings.xml`
(`<username>`, `<password>`), as Gradle's `systemProp.https.proxyUser` and
`proxyPassword`, or in the URL (`http://user:password@proxy.example.com:3128`).
For Mill and scala-cli, a `settings.xml` proxy gets its credentials only
with `<protocol>http</protocol>`, as coursier sends them; without it Mill
fails with HTTP 407 too. For Bazel, `https_proxy`'s credentials are never
sent, as in rules_jvm_external. When the error adds `its credentials are
not sent, as -Djdk.http.auth.tunneling.disabledSchemes ... disables Basic
authentication`, remove `Basic` from that option: Mill fails the same way.
For Ivy (Ant, Groovy Grape, sbt's Ivy) over the JDK, give
`-Dhttp.proxyUser` and `-Dhttp.proxyPassword`, for https repositories too.
The JDK sends them through an https tunnel only when
`-Djdk.http.auth.tunneling.disabledSchemes` does not name `Basic`, which it
does by default, so for https repositories also set that option without
`Basic`. Over Apache HttpClient, give a `<credentials>` entry for the
proxy's host, in lower case, and its realm, next to one for the
repository's host.

`... has white space in its host name` means a proxy host property has a
space or a line break around it, often at the end of a `gradle.properties`
line. The JVM does not trim it and fails every request through the proxy;
remove the space.

`cannot read repository settings: Mill stops when it starts: ...` names a
`settings.xml` or scala-cli configuration that coursier's proxy setup
cannot read. Mill, scala-cli, Pants and Bazel stop on it before they
resolve anything; fix the file.

`the proxy's host from ... is not a host name` means the setting named there
holds something else, often a user and password
(`-Dhttp.proxyHost=user:password@proxy.example.com`) or a whole URL. jvmup
sends nothing through such a proxy and does not show the value. Set the host
alone, and the credentials where the build tool reads them
(`-Dhttp.proxyUser` and `-Dhttp.proxyPassword`). In `HTTPS_PROXY` and
`HTTP_PROXY`, write `/`, `?` and `#` in a user or password as `%2F`, `%3F`
and `%23`.

`... is out of range, so the JVM fails every request through that proxy`
means a proxy port property is below 0 or above 65535; the build tool
fails the same way. A port that is not a number is replaced by the
default, as in the JDK.

## A `settings.xml` mirror is not used

Since 0.10.1 jvmup applies `settings.xml` mirrors only for build tools that
use them, and the way they match them (see
[mirrors](repositories-and-credentials.md#mirrors)). Gradle and Mill never
read them, so jvmup asks the repositories the build declares; a failed
lookup says `(settings.xml mirror corp not used: Gradle does not read
settings.xml mirrors)`. If your build reaches those repositories only
through a mirror, it is configured somewhere else (a Gradle init script,
`repositories` in the build): declare the mirror the build really uses, or
for sbt, Mill and scala-cli, a [coursier
mirror](repositories-and-credentials.md#coursier-mirrors). For sbt,
scala-cli and bleep, coursier matches `mirrorOf` by the repository's root
URL or `central`, not by the resolver's name; sbt before 1.13.2 ignores
`settings.xml` mirrors, and sbt 2 reads them only with
`COURSIER_MAVEN_SETTINGS` set.

## A dependency is "missing from declared repositories"

No repository that module declares has the artifact. Typical causes: a
locally published snapshot (`publishLocal`, `mavenLocal`) that the build
does not list as a repository, an internal artifact whose repository needs
credentials and answered 404, or a wrong cross-version suffix (check
`artifact` in `jvmup export`).

## A dependency is "unchecked"

The reason column says why:

| Reason | Meaning |
|---|---|
| dynamic version | a range, `+` selector or `latest.*`; nothing to compare against |
| no version declared | versionless and no known owner |
| no repositories declared | the module has no repositories |
| every declared repository is retired | all the module's repositories are addresses that no longer serve artifacts; the `Warning` line names them |
| repository lookup failed | every repository that could have it failed |
| missing from declared repositories; Gradle (or sbt) also resolves from … | none of the searched repositories has it, and the build has one that jvmup does not search (a Gradle `ivy { }`, an sbt resolver with patterns of its own), which may |
| metadata contains no versions | the repository answered, but listed no versions |
| newer versions use a different qualifier, e.g. … | only other flavours (`-android` vs `-jre`) are newer |
| No unrestricted Maven plugin repository list | Gradle's plugin repositories are not Maven repositories |
| excluded from every declared repository by content filters | no Gradle repository's content filter admits the module |
| content filter of repository *id*: … | a content filter regular expression jvmup cannot evaluate |
| Repository *id* content filter selects versions / depends on configurations | a Gradle content filter rule the model cannot express, in the project's repositories or in `buildscript.repositories` |
| Repository content filters cannot be represented | the content filters of a Gradle repository could not be read |
| Built by included build :name | Gradle replaces the dependency with a project of that included build |
| Replaced by project :x / by group:name:version through dependencySubstitution | a `dependencySubstitution` rule replaces it; a module target is checked as its own row |
| other text | set by the exporter (project dependency, file dependency, …) |

## An update I expected is not offered

* Pre-releases are hidden for stable versions; add `--pre-release`.
* Flavours stay put (`-jre` never moves to `-android`).
* `scala-library` stays on its binary line.
* Managed versions are hidden; add `--show-current`, then update the BOM,
  parent or plugin that owns them.
* `--include`/`--exclude` match the physical artifact (`cats-core_2.13`),
  so `org.typelevel:cats-core` alone does not match; use `cats-core*`.

## sbt 2 logs "Cannot cache task" with `-v`

Harmless: `jvmup` redirects the meta-build output to a temp directory.

## Gradle: "project directory does not exist" or a stuck daemon

A Gradle daemon started in a different sandbox or environment can confuse
later runs. Run `gradle --stop` and try again.

## Mill: "could not read the repositories Mill resolves with"

jvmup reads each module's `repositoriesTask` through a plugin it loads
into the build for one run (see [credentials Mill
resolves](repositories-and-credentials.md#credentials-mill-resolves)).
When that run fails, jvmup falls back to each module's `repositories`
task, so repositories added in `repositoriesTask` are not searched and
their dependencies show as unchecked ("missing from declared
repositories; jvmup could not read ..."). Run `jvmup -v` to see Mill's
output. To check those dependencies anyway, list the repositories in
`repositories` and give their credentials in `JVMUP_REPO_<ID>_*`.

"Resolution failed ... mill-internal::0+mill-internal ... not found" on
Mill 1.0.0 comes from a scala-cli `config.json` that sets
`repositories.default`: Mill 1.0.0 then cannot load any build, with or
without jvmup. Upgrade to Mill 1.0.1 or later, or unset it for that
build (`scala-cli --power config --unset repositories.default`, or point
`SCALA_CLI_CONFIG` at another file).

"could not read exactly the repositories of Mill modules ..." means the
plugin ran but could not tell coursier's default repositories apart from
the temporary one jvmup added, usually because `repositoriesTask` changes
the defaults themselves. Those modules use their `repositories` task, and
what it lacks is unchecked.

"... is not searched (Mill module ...)" names a repository jvmup cannot
read: an Ivy pattern whose revisions are not in
`[organisation]/[module]/[revision]` or `[orgPath]/[module]/[revision]`
folders, a URL scheme such as `s3://`, or a repository class of the
build's own. Dependencies the other repositories lack are unchecked.

## Plugins: "jvmup failed (exit 2)"

The binary ran but could not finish; run `jvmup -v` directly in the same
directory to see why. If the plugin cannot start `jvmup` at all, install it
on `PATH` or set `JVMUP_BIN`.

"jvmup: check incomplete (exit 3)" means the check ran with `--strict` and
something could not be checked: the report above it lists the `Error` lines
and the unchecked and missing rows.

## Windows

CI runs the unit tests and real sbt, Mill, Maven and Gradle exports on
Windows (windows-latest, JDK 21), including a project and `%TEMP%` under
paths with spaces. jvmup runs the project's `gradlew.bat`, `mvnw.cmd` or
`mill.bat`, otherwise `sbt.bat`, `mill.bat`, `mvn.cmd` or `gradle.bat` from
`PATH`, through `cmd.exe`.

* **"cannot pass ... cmd.exe would change it"**: an argument jvmup passes
  to a `.bat` or `.cmd` launcher, usually the project or temp path,
  contains `%`, or a cmd.exe operator that the quoting cannot protect.
  Move the project, or set `TEMP` and `TMP` to a directory without them.
* **sbt**: `sbt.bat` hands `-D` arguments to sbt as commands, so jvmup
  passes its JVM properties in `JAVA_TOOL_OPTIONS`; every JVM then prints
  "Picked up JAVA_TOOL_OPTIONS" in the `-v` output.
* **sbt 2, project on another drive than `%TEMP%`**: sbt 2 cannot store
  build output across drives ("'other' has different root"), so jvmup
  compiles its plugin in `project\target\jvmup-meta-*` instead of the temp
  directory and deletes it after the run.
