# Repositories and credentials

## Which repositories are queried

Only the repositories the build declares, per module, plus the build tool's
implicit defaults that the exporter adds:

| Tool | Libraries | Plugins |
|---|---|---|
| sbt | `resolvers` / `fullResolvers` (Central by default) | the meta-build's resolvers, including Ivy-layout ones |
| Mill | each module's `repositoriesTask`, as Mill resolves it: coursier's defaults, `repositories` and repositories added in code (local Ivy repositories such as `ivy2Local` are left out) | the meta-build's: its `repositories` (the `//\| repositories:` header) and coursier's defaults |
| Maven | `<repositories>` from the effective POM (Central by default) | `<pluginRepositories>` |
| Gradle | `repositories {}` of each project, or `dependencyResolutionManagement.repositories` in settings | `pluginManagement.repositories` (Gradle Plugin Portal by default). `buildscript { classpath }` dependencies: the project's `buildscript.repositories`, to which Gradle adds the plugin repositories (those of `pluginManagement`, or the Portal) when a `plugins {}` block applies a plugin |

Gradle Ivy repositories (`ivy { }`) and sbt resolvers that are neither Maven
repositories nor in sbt's own Ivy layout (`Resolver.url` with other patterns,
`Resolver.sftp`) are not searched. A dependency that the other repositories
lack is then **unchecked**, not missing, and the reason names the repository:
`missing from declared repositories; Gradle also resolves from Ivy repository
corp, which jvmup does not search`. A Gradle one is named only where its
content filter admits a dependency of the project, and an sbt one only where
sbt asks it: with coursier, sbt ignores `sftp`, `ssh` and chained resolvers.
Local ones (`flatDir`, `Resolver.file`, a `file:` URL) are left out without a
word.

Gradle content filters (`content { includeGroup(...) }`, `mavenContent {
releasesOnly() }`, `exclusiveContent { }`) are exported with each repository
(`content` in the model), so a dependency is looked up only in the
repositories whose filters admit its group and module, and a releases-only or
snapshots-only repository supplies only that kind of version (a snapshots-only
one is asked only for a `-SNAPSHOT` declaration or with `--pre-release`). Rules the model
cannot express leave the dependencies they may affect unchecked:
version rules (`includeVersion`, `excludeVersionByRegex`, ...) for the modules
they name, and `onlyForConfigurations`, `notForConfigurations` or
`onlyForAttribute` for every module the repository admits. A regular
expression that Go's `regexp` cannot read the way Java does (lookaround,
class intersection, a class in a class such as `[a-c[x-z]]` or
`[[:alpha:]]`, octal escapes, back references) does the same. A dependency
no repository admits is
unchecked ("excluded from every declared repository by content filters").

A coordinate is never sent to a repository the build does not use. If no
declared repository has an artifact, it is reported as **missing**.

Retired repositories are not searched at all: the Sonatype OSSRH addresses
below `/service/local/` on `oss.sonatype.org` and `s01.oss.sonatype.org`,
which answer every request with HTTP 402 since OSSRH was shut down in June
2025 (its releases are on Maven Central). Each one a build declares gets one warning instead of
an error per lookup; a module whose only repositories are retired is
unchecked ("every declared repository is retired"). See
[troubleshooting](troubleshooting.md#error-repo-metadata-request-returned-http-402).

Run `jvmup export` to see exactly which repositories each module uses.

## Credentials

For each repository, credentials are looked up in this order; a later source
overrides an earlier one, but source 2, and source 4 for a build tool that
does not read `settings.xml`, never replace a login that the build tool reads
itself:

| # | Source | Matched by | Applies to |
|---|---|---|---|
| 1 | `~/.netrc` machine entries | host name | Bazel builds only, as rules_jvm_external reads it (below) |
| 2 | sbt credentials files in `~/.sbt/` | host | every build, but not the repositories Ivy reads in Ant and Groovy Grape |
| 3 | coursier credentials (Mill, scala-cli), and scala-cli's `repositories.credentials` for the tools whose coursier reads them | host, scheme and port, as the build tool's coursier matches them | builds that resolve with coursier (Mill, scala-cli, bleep, Pants, Bazel's coursier resolver) and models of other tools jvmup does not know |
| 4 | Maven `settings.xml` `<servers>` (see below for which files) | repository ID | Maven, the Clojure CLI, JBang, Kotlin scripts and Ant, which read the file, but not the repositories Ivy reads in Ant and Groovy Grape; every other build only [within limits](#servers-other-tools) |
| 5 | Gradle properties `<name>Username` / `<name>Password` | repository ID | Gradle builds only |
| 6 | `JVMUP_REPO_<ID>_USERNAME` / `_PASSWORD` | repository ID | every build |

The repository ID is the one the build gives it (sbt resolver name, Maven
`<id>`, Gradle `name`). Repositories the build does not name, such as Mill's
and scala-cli's, are named by the URL's host, with the port when it is not
the scheme's default: `https://repo.example.com/maven2` is
`repo.example.com` (so `JVMUP_REPO_REPO_EXAMPLE_COM_USERNAME`), and
`https://repo.example.com:8443/maven2` is `repo.example.com:8443`. Two such
repositories on the same host share the ID and so its credentials.
`jvmup export` shows the IDs; reports name a repository by its ID, or by its
host when a model gives none.

When jvmup runs Gradle, sbt or Mill itself, or reads a Leiningen, Ivy, Bazel,
Amper, JeKa, bld or bleep build or a Kotlin script (not with `--model`), the credentials the
build tool resolved or the build files give win over sources 1 to 5, and
`JVMUP_REPO_*` still wins over them: see [credentials Gradle and sbt
resolved](#credentials-gradle-and-sbt-resolved), [credentials Mill
resolves](#credentials-mill-resolves) and [credentials in build
files](#credentials-in-build-files).

### 1. ~/.netrc (Bazel)

For Bazel builds, the `machine` entries of `.netrc` in your home directory
(also on Windows, `%USERPROFILE%\.netrc`), matched by host name, port
ignored, for the repositories of the rules_jvm_external installs that read
it, as they read it (added in 0.17.0; checked with rules_jvm_external 6.7 and 7.2 on Bazel
7.7.3 and 8.9.0 through a logging repository and proxy):

* **The coursier resolver** (the default) reads it only for an install with
  `use_credentials_from_home_netrc_file = True` (rules_jvm_external 4.5 and
  later; the `maven.install` tags of one name share it), from the `HOME`
  (on Windows `USERPROFILE`) of the repository rule, which a `.bazelrc`
  `--repo_env=HOME=...` changes (observed with 6.7). It passes each
  machine with a login and a password to coursier, after coursier's own
  credentials (source 3 wins over it), also for http repositories. It
  reads the file with Bazel's `parse_netrc`: a `#` comment must start its
  line, a later entry for a machine replaces an earlier one, and any other
  token (`port`, a `#` after other text) stops the rule. Bazel's own
  `http_archive` downloads read the file too, whatever the installs say,
  and stop at the same tokens, so every lookup fails, naming the line but
  not the token, which may be part of a password (observed with 8.9.0).
  When `$NETRC` is set, those downloads read the file it names instead,
  and that file decides whether every lookup fails. Bazel reads it as
  given, with no fallback to `~/.netrc`: a file that does not exist stops
  every fetch, and so does an empty or relative `$NETRC`, which Bazel
  reads from the folder of the repository it fetches (observed with Bazel
  7.7.1 and 9.3.3). A relative path that leaves that folder
  (`../../.netrc`) names a file of Bazel's output base, which jvmup reads
  there (observed with 9.3.3); where jvmup does not know the output base,
  every lookup fails. With `$NETRC` unset, a missing `~/.netrc` stops
  nothing. With `$NETRC` set, a `~/.netrc` that stops the rule leaves only the dependencies of the installs that read
  it unchecked, also where they share every repository with installs
  that do not (observed with 8.9.0: only that install's fetch failed).
  Bazel before 8 passes a
  non-ASCII character on with each UTF-8 byte read as an ISO-8859-1
  character (`é` goes as `Ã©`), and jvmup does the same.
* **The maven and gradle resolvers** always read it, from the `user.home`
  of the pin's JVM: the JDK takes the account's home directory, not
  `$HOME` (observed with 7.2 on Bazel 8.9.0, on macOS and Linux: with
  `HOME` changed the pin read no `.netrc` from it), unless `-Duser.home`
  names one (see [Bazel](#bazel) for its Java options). The Linux release
  binaries read accounts from `/etc/passwd` only, which gives the JVM's
  account only when `/etc/nsswitch.conf` takes `passwd` from `files`
  alone: with another source (`systemd`, `sss`, `ldap`, `compat`) or no
  `nsswitch.conf`, jvmup cannot tell that home. Nor can it tell the file
  of an empty or relative `-Duser.home`, which the resolver reads from the
  pin's working directory. Then it warns, sends none of these
  credentials, and a dependency not found in those repositories is
  unchecked; an absolute `-Duser.home` names the directory. The resolvers read the file with their
  own parser: a file it cannot parse gives no credentials at all, which a
  401 then says. They send a machine's entry only after a 401 that asks
  for Basic authentication in a header value that starts with `Basic`,
  so not `Negotiate, Basic realm="x"` nor `, Basic`, and a `Basic` inside
  a quoted Digest realm is no challenge. The maven resolver reads it as
  the JDK's HttpClient does: the value's first key, up to a space or a
  comma, is `Basic` (`Basic="x"` counts, `Basic;x` does not); it sends
  the entry as ISO-8859-1, or UTF-8 when that header value has
  `charset="UTF-8"` anywhere, also in a later Digest challenge
  (`Basic realm="r", Digest charset=UTF-8`), but not with spaces around
  its `=` (`charset = UTF-8` is ISO-8859-1). It asks for HTTP/2, and over
  HTTP/2 a tab after `Basic` stays part of the key, so `Basic<tab>realm="r"`
  gets nothing there; over HTTP/1.1 the tab is a space (observed with
  JDK 21 and 25 through a logging repository, over both). The gradle resolver reads it as Apache HttpClient
  does: the value's text up to its first white space is `Basic`; it sends
  the entry as US-ASCII whatever the challenge asks for (observed with 7.2
  through a logging repository, over TLS for Gradle; the readings
  observed with JDK 21 and 25, and with Maven 3.10.3's HttpClient). They
  answer the URL that asked, never the URL that redirected. From 7.1 the
  maven resolver answers with the entry of the host that asked, also
  when the repository's own host has none, and answers each other host
  that asks along a redirect chain with that host's entry (its
  Authenticator answers any host; checked with JDK 21's HttpClient and
  that Authenticator). Before 7.1 its transport, and the gradle resolver,
  take only the entry of the repository's host and send it only to that
  host, in any scheme: maven-resolver 1.9 on any port, Gradle on the
  port the repository's URL names, or any port when it names none
  (observed with Gradle 9.9.4 through a logging server). After a
  redirect to another host they send nothing, also when that host has an
  entry of its own, and so does jvmup, whose 401 then says why; a 401
  from another port where the entry is bound, after the repository's own,
  is answered again. From 7.1 the maven resolver
  sends a machine's `account`, when it has one, as the user, and answers
  its proxy from the entry of the proxy's host.

Each install reads `~/.netrc` its own way, while jvmup looks a repository
up once (added in 0.17.0): when installs that list one repository read it differently (one
with the attribute, one without, or different resolvers), jvmup sends no
`~/.netrc` credentials to it, with a warning. A repository whose installs
use different resolvers gets no coursier credentials either (source 3),
which only the coursier resolver reads; the maven and gradle resolvers
read none at all. Through a coursier mirror a repository keeps its
installs' way of reading `~/.netrc`, matched against the mirror's host.

The lookups follow resolution (`bazel run @maven//:pin`, or the coursier
run of an unpinned install), not the downloads of a pinned install, which
Bazel makes with `~/.netrc` whatever the attribute says. No credentials
come from `$NETRC` or `_netrc`, which Bazel's Maven rules do not read
either; `$NETRC` only decides which file stops Bazel's archive downloads
(above). The
`default` entry, which these tools send to any other host, is not used:
jvmup sends credentials only to a host named for them. With `--model`
(no build configuration) no repository reads `~/.netrc`. Every other
source but the sbt credentials files overrides it.

### 2. sbt credentials files

Every file in `~/.sbt/` whose name contains `credentials` (e.g.
`~/.sbt/.credentials`), matched by host:

```properties
realm=Artifactory Realm
host=repo.example.com
user=reader
password=secret
```

Only sbt reads these files itself; jvmup uses them for other builds too, when
it finds no login of the build's own for the repository. A `~/.netrc` entry
that Bazel's resolver reads, the user and password in the repository's URL
and coursier's entry for the URL (source 3, for a build that resolves with
coursier) all go instead, when the build tool would send them. That holds for
a coursier entry with a realm too: when the repository names another realm,
no login goes, as in the build. Up to jvmup 0.63.0 the login of the sbt file
could go instead of these.

### 3. Coursier credentials

Mill, scala-cli, bleep, Pants and Bazel's coursier resolver download
through [coursier](https://get-coursier.io/docs/other-credentials), so
the credentials coursier reads are used for their builds, matched by host,
and for a model (`jvmup check --model`) of a tool jvmup does not know.
The other builds read none of them, so jvmup does not use them there
either: with Gradle 8.5 and 9.9.4 and with Maven 3.8.8 and 3.10.3,
`COURSIER_CREDENTIALS` naming the repository's host left its 401
unanswered (checked against a local server); Leiningen, the Clojure CLI,
JBang, Kotlin scripts, Groovy Grape, Ant, JeKa, bld, Amper, Buck2 and
Please resolve with maven-resolver, Ivy or a client of their own (from
their sources, not checked on the wire). A 401 or 403 names the coursier
entry for that host that was not used.
sbt 1.3 and later download through coursier too, but
send none of these credentials: with sbt 1.11.7 and 2.1.3, entries given
by `COURSIER_CREDENTIALS`, inline or as a file, or in
`credentials.properties` of `COURSIER_CONFIG_DIR`, were not sent, over
HTTP or HTTPS, even after a 404 or 401 (checked against a local server).
So jvmup does not use them for sbt builds either; give sbt the credentials
as its `credentials` (see [credentials Gradle and sbt
resolved](#credentials-gradle-and-sbt-resolved)). A 401 or 403 then says
so, and names the coursier entry for that host that was not used.

If the environment variable `COURSIER_CREDENTIALS` is set (even to an
empty value), it is the only coursier source; otherwise these files are
read:

* `credentials.properties` and every `credentials/*.properties` (names not
  starting with `.`) in coursier's config folder:

  | OS | Folder |
  |---|---|
  | Linux and other Unix | `$XDG_CONFIG_HOME/coursier`, default `~/.config/coursier` |
  | macOS | `~/Library/Application Support/Coursier` and `~/Library/Preferences/Coursier` |
  | Windows | `%APPDATA%\Coursier\config` |

  `COURSIER_CONFIG_DIR` replaces the folder, as in coursier. A
  `credentials` folder that cannot be listed is taken as empty, as
  coursier 2.1.27 takes it, and a lookup the repository rejects then says
  `coursier credentials folder cannot be read`.

Each entry has a prefix of your choice:

```properties
corp.host=repo.example.com
corp.username=reader
corp.password=secret
# optional
corp.realm=Artifactory Realm
corp.https-only=true
corp.auto=true
corp.pass-on-redirect=false
```

* `host` is a bare host (`repo.example.com`, any port), a host and port
  (`repo.example.com:8443`), or an origin with a scheme
  (`http://nexus.example.com:8081`, that scheme and port only). Coursier
  before 2.1.27 (Mill before 1.4.0, scala-cli before 1.20.0, bleep,
  rules_jvm_external, Pants unless `[coursier].version` is 2.1.27)
  compares the host, as written, with the URL's host on any port: an
  entry with a port or a scheme never matches there, and jvmup follows
  the tool's version (observed with Mill 1.1.10 and 1.4.1 against a local
  server). Coursier before 2.1.27 also sends an entry only to a URL
  whose scheme is written `http` or `https`, in lower case (it compares
  the scheme as written; 2.1.27 ignores its case): a repository declared
  `HTTP://repo.example/` gets none, and jvmup does the same (the exports
  keep the scheme as written), and says so in the 401 (coursier follows
  no redirect from such a URL, or to a `Location` written so: see
  [redirects](#redirects)) (observed
  with sbt 1.9.9 and 1.13.2; the coursier versions from the bytecode of
  their `DirectCredentials`). Every coursier compares the host in the same case:
  `Repo.Example.com` is not `repo.example.com` for those tools, and jvmup
  does the same; for a model of a tool jvmup does not know, it ignores
  the case.
* `https-only`: a bare host is used for HTTPS only; set it to `false`, or
  write the host with `http://`, for a plain HTTP repository. The default
  is that of the build tool's coursier: `true` from coursier 2.1.27 (Mill
  1.4.0, scala-cli 1.20.0, a Pants `[coursier].version` of `v2.1.27`, and
  for a Mill or scala-cli version jvmup does not know), `false`
  before, Pants' defaults (2.1.24 from Pants 2.31, older ones before)
  included
  (scala-cli 1.19.0 sends them over HTTP after a 404; Mill 1.4.1 does not,
  but does for the host written `http://127.0.0.1:<port>`; checked against
  a local server);
  `true` for a model of a tool jvmup does not know. Bazel's maven and
  gradle resolvers send none of them (added in 0.17.0). A model records the Pants build's coursier
  version (`coursierVersion`) and the Bazel build's resolver
  (`bazelResolver`), so `jvmup check --model` sends as `jvmup check` does.
  A Pants model written without the coursier version takes Pants' default
  coursier, `false`, as for its retries; a Bazel model written without the
  resolver keeps `true`.
* `realm`: the entry is sent only after the repository answers 401 with a
  Basic challenge for that realm (one retry, as coursier does). coursier
  reads the realm from the last `WWW-Authenticate` header only, when it
  starts with `Basic` and spaces, and only a quoted one: `Basic
  realm=Corp` names no realm, and neither does a Basic challenge in an
  earlier header or after another challenge in its header (`BasicRealm`
  in coursier 2.1.24 to 2.1.27; checked with scala-cli 1.20.0 against a
  local server). Java reads each byte of the header as one ISO-8859-1
  character, so a realm sent as the UTF-8 bytes of `é` is `Ã©` and an
  entry for `é` does not answer it (checked with scala-cli 1.20.0). jvmup
  reads it the same way, for every tool that resolves with coursier and
  for sbt's credentials.
* When: for Mill, scala-cli, bleep, Pants and Bazel's coursier, which
  resolve with coursier, an entry goes as coursier sends it: not with the
  first request, but again after a 4xx that may ask for credentials, for
  a realm-bound entry only after a Basic challenge for that realm. Which
  entry goes is picked for each request, as coursier does: the first
  entry for the URL without a realm, held back until that URL asks; when
  the host has none, the first for the realm the challenge names. So a
  host with an entry without a realm and one for realm `R` gets the one
  without a realm, also when it asks for `R`, and a host with entries for
  `R1` and `R2` that asks for `R2` gets the `R2` one (checked with
  scala-cli 1.20.0 and Mill 1.4.1 against a local server; see
  [redirects](#redirects) for the hosts of a redirect chain). A 408
  or 429 is one with coursier before 2.1.26 (Mill before 1.3.0, scala-cli
  before 1.18.0, sbt before 1.13.2, sbt 2 before 2.0.10,
  rules_jvm_external, Pants' default
  coursier, sbt-scalafmt's scalafmt-dynamic), and is retried without them
  from 2.1.26 (checked with scala-cli 1.19.0 against a local server: a 404
  or 401 is asked again with them, a 408 five times without). Coursier
  before 2.1.26 also holds an entry it picks at a 4xx back for one more
  request, and asks once more without credentials when a 4xx names a
  realm it had not seen; jvmup does the same for those versions
  (observed with Mill 1.1.10; Mill 1.4.1 does neither). For a model
  of a tool jvmup does not know, entries without a realm go with the first
  request; the builds that do not resolve with coursier use none (above).
* `auto=false`: the entry is never matched by host, so jvmup does not use it.
* `pass-on-redirect` (default `false`): see [redirects](#redirects).

`COURSIER_CREDENTIALS` holds either a file in the format above (a value
starting with `/` or `file:`; on Windows also `C:\...`) or the entries
themselves, one per line, `host[(realm)] user:password`:

```sh
export COURSIER_CREDENTIALS="repo.example.com reader:secret
nexus.example.com(Sonatype Nexus Repository Manager) reader:secret"
```

A host with a scheme or a port
(`http://nexus.example.com:8081(Sonatype Nexus Repository Manager) reader:secret`)
is read only by coursier 2.1.27 and later (Mill 1.4.0, scala-cli 1.20.0):
with an older coursier one such line makes the whole value ignored (below).

Inline entries follow the same `https-only` default unless the host starts
with `http://`; rules_jvm_external's coursier (2.1.24 and older) sends them
to http repositories too (observed inline with rules_jvm_external 6.7).
Bazel's maven and gradle resolvers read no coursier credentials (added in
0.17.0). As in
coursier, one malformed line makes the whole value ignored. Coursier
before 2.1.27 reads no scheme or port in an inline entry: for those tools
one line with either makes the whole value ignored, as Mill 1.1.10 does
(observed against a local server), and a 401 says so. rules_jvm_external
passes each `~/.netrc` entry to its coursier the same way, so a machine
with a port stops it (from its `coursier.bzl` and coursier's sources). An entry or
file that cannot be used is skipped; a 401 or 403 then says which (without
its content). When several entries match, the first one wins: files in the
order above, and entries in a file sorted by prefix.

**scala-cli's `repositories.credentials`.** Coursier 2.1.0-RC1 and later
also reads the entries set with `scala-cli --power config
repositories.credentials`, before `COURSIER_CREDENTIALS` or the files
above (even when `COURSIER_CREDENTIALS` is set), so for Mill, scala-cli,
bleep, Pants from 2.18 (or with a `[coursier].version` from 2.1.0-RC1)
and rules_jvm_external from 5.0 they come first, and jvmup reads them the
same way (observed with scala-cli 1.20.0 and Mill 1.4.1 against a local
server; the versions from the bytecode of coursier 2.1.0-M7 and
2.1.0-RC1). sbt sends none of them, as for coursier's other entries
(observed with sbt 1.9.9); sbt-scalafmt's scalafmt-dynamic reads them. The
file is the one of [scala-cli's mirrors](#coursier-mirrors) (for Pants,
the `-Dscala-cli.config` of `[coursier].jvm_options` or the default file,
never `SCALA_CLI_CONFIG`), but not one that [a file of the project
names](#project-scala-cli-config), a JSON document such as:

```json
{"repositories": {"credentials": [
  {"host": "repo.example.com", "user": "value:reader", "password": "env:CORP_PASSWORD",
   "realm": "Corp", "httpsOnly": false, "optional": true, "matchHost": true, "passOnRedirect": false}
]}}
```

* `host` is matched as a `credentials.properties` host is, and `realm`,
  `httpsOnly`, `matchHost` (`auto`) and `passOnRedirect` mean the same.
* `user` and `password` are `value:<text>`, `env:<variable>` (the tool's
  environment), `file:<path>` (the whole file, its last newline included,
  as coursier reads it) or `command:<command>`: jvmup does not run
  commands, so such an entry is not used, and a 401 says so.
* `optional` (default `true`): the entry waits for the repository to ask;
  with `false` it goes with the first request (observed with scala-cli
  1.20.0).
* Coursier stops the build on a file that is not valid JSON, an entry
  without a host, a user or password of another form, a variable that is
  not set or a file it cannot read; jvmup then sends none of the entries
  and warns.

### 4. Maven settings.xml servers

`<servers>` in Maven's settings files, matched by repository ID. Which
files, as Maven reads them:

* **Every build:** `~/.m2/settings.xml`.
* **Maven builds** also take `-s` / `--settings` and `-gs` /
  `--global-settings` from `.mvn/maven.config` and `MAVEN_ARGS`. A file
  named with `-s` replaces `~/.m2/settings.xml` and must exist. A relative
  path is resolved from the build root. When the Maven that runs is 3.9.2
  or later (or not known), `${...}` in the path is expanded as Maven
  expands it: `${session.topDirectory}` is the folder jvmup runs in, or
  the folder that the first `-f` or `--file` in `MAVEN_ARGS` names, as a
  word of its own (`-fsub`, `--file=sub` and those of `.mvn/maven.config`
  do not move it), or the folder of the POM it names;
  `${session.rootDirectory}` the nearest folder at or above that one with a
  `.mvn` folder (with none, Maven stops and jvmup leaves it as written);
  then the `-D` options of `.mvn/maven.config` and `MAVEN_ARGS` (or
  `MAVEN_CONFIG`), `MAVEN_ARGS` winning; then the `-D` options of
  `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `.mvn/jvm.config`, `MAVEN_OPTS`,
  `MAVEN_DEBUG_OPTS` and `_JAVA_OPTIONS`,
  `${maven.multiModuleProjectDirectory}` (the base folder below),
  `${user.home}` and `${user.dir}`; then `${env.NAME}` for an environment
  variable (upper-case names only on Windows). A name none of them has stays
  as written, and so does one whose value leads back to itself: Maven
  stops on such a cycle among the `-D` options of `.mvn/maven.config` and
  `MAVEN_ARGS`, even one nothing uses, and on one a path names among its
  JVM's properties, and jvmup warns (checked with Maven 3.9.9, 3.10.3 and
  4.0.0-rc-7); jvmup stops a value from growing past 64 KiB. A relative
  path stays relative to the folder jvmup runs in, also after `-f`. An older Maven takes the path as written, a folder named
  `${user.home}` in the build root, and so does jvmup (checked with Maven
  3.8.8, 3.9.0, 3.9.9 and 3.10.3). `.mvn/maven.config` and
  `.mvn/jvm.config` come from Maven's base folder: `MAVEN_BASEDIR`,
  also set in `~/.mavenrc` (which Maven 4's `mvn` ignores), else
  the nearest folder at or above the build with a `.mvn` folder, else the
  build itself; a JAR-based wrapper's Unix `mvnw` searches from its own
  folder, so in a module below it the wrapper's `.mvn` counts (checked
  with Maven 3.9.9's `mvn` and maven-wrapper 3.3.2, from a module; see
  [which `.mvn` folder](#which-mvn-folder)).
  `.mvn/maven.config` is read as the Maven that runs reads it (see
  [below](#how-mvnmavenconfig-is-read)). When it is a file that cannot be
  read, Maven stops before it reads any settings, and jvmup reads no
  settings file either, also not for the POM reader that stands in for
  Maven: it sends none of their credentials, and the report warns. Maven's
  effective settings from a run that read the file still count. A folder
  named `maven.config` or `jvm.config` is skipped, as Maven skips it.
* **Maven builds** also read the global settings, `conf/settings.xml` of the
  Maven that runs. When jvmup runs Maven, that is the installation Maven
  names as its "Maven home" (`mvn -v`), also with `--command`, or, when
  `--command` names `bin/mvn` of an installation that cannot start, that
  installation. `jvmup check --model` with `--command` takes the
  installation that `--command` names, when it is `bin/mvn` of one.
  Otherwise (`mvnw` runs the build, or `jvmup check --model` without
  `--command`) it is the wrapper's distribution in `~/.m2/wrapper/dists` (or
  `MAVEN_USER_HOME`; the folder the wrapper itself unpacks to first, and
  when the distribution's folder there cannot be listed, that one alone.
  As maven-wrapper 3.3.2 names it, the JAR-based wrapper unpacks to
  `apache-maven-<version>-bin/<hash>/apache-maven-<version>`, the hash
  `java.net.URI`'s of the URL as a properties file reads it (a host that
  is not a valid host name, such as `nexus_repo:8081`, is hashed whole and
  as written, as Java does), and the script-only `mvnw` to
  `apache-maven-<version>/<hash>`, the hash that of the line as written,
  escapes such as `https\://` and all, after it puts `MVNW_REPOURL` in
  front as it does; a script-only `mvnw` that reads no `distributionUrl`
  line (one without a line feed after it) stops, so none is found, and the
  report warns. The script-only `mvnw.cmd` names the folder by an MD5 sum,
  which jvmup does not compute. When that is not
  there either, or
  `maven-wrapper.properties`, or its `.mvn/wrapper` folder, cannot be
  read, the report warns that jvmup reads no global settings for the
  build: the wrapper stops then, so the `mvn` on `PATH` never runs it)
  when the build has `mvnw` (`mvnw.cmd` on Windows; the other one alone
  means `mvn` runs), in the project or a parent up to the
  repository root, as the export runs it (both wrapper types of
  maven-wrapper 3.3.2 read the `maven-wrapper.properties` next to the
  script, also as `../mvnw` from a module), otherwise the installation
  of `mvn` on `PATH`, otherwise `MAVEN_HOME`. `-gs` wins over all of these.
  Of several cached copies of one distribution, jvmup takes the folder the
  wrapper that runs unpacks to, named by a hash of `distributionUrl` after
  `MVNW_REPOURL`: the script-only `mvnw`'s (`String.hashCode` in hex),
  `mvnw.cmd`'s (SHA-256 from 3.3.4, MD5 before, first as the project's
  `mvnw.cmd` computes it), the `maven-wrapper.jar`'s (in a
  `<name>-bin` folder: `java.net.URI.hashCode` in hex, or the older
  io.takari JAR's MD5 in base 32), the layout of the kind `mvnw` names
  first (from the sources of Maven Wrapper 3.1.1 to 3.3.4 and io.takari
  maven-wrapper 0.5.6; checked against the folders Maven Wrapper 3.3.4
  made). When none has that name, the first in name order. The folder of
  the distribution is the last segment of `distributionUrl` without what
  follows its last dot, and for the script-only wrapper without `-bin`
  too: a `.tar.gz` URL is `apache-maven-3.9.9-bin.tar` (which the script
  uses only when it is already there: it downloads only a `.zip`). The
  JAR's is in the `distributionPath` (`wrapper/dists`; an absolute one
  as it is) of the `distributionBase`, `MAVEN_USER_HOME` or `PROJECT`
  (the folder Maven runs in, which for a module checked on its own is
  the module's, not the folder of `mvnw`), and is the one folder the
  archive unpacked to, whatever its name; the script-only wrapper reads
  neither property (checked by running Maven Wrapper 3.3.4). For the
  JAR, the Maven user home is the system property `maven.user.home`
  (from `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `.mvn/jvm.config`,
  `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` and `_JAVA_OPTIONS`, then the `-D` options of `MAVEN_CONFIG`, then
  `systemProp.maven.user.home` in `maven.properties` of that home and
  then of the project), else `MAVEN_USER_HOME`, else `.m2` in the JVM's
  `user.home`; a relative or empty one is taken from the folder Maven
  runs in. The script-only `mvnw` takes an empty `MAVEN_USER_HOME` as
  unset (checked by running Maven Wrapper 3.3.4 from a module folder).
  As in Maven, a user-settings server or mirror wins over a global one with
  the same ID.

For the Clojure CLI and JBang, a server's username and password wait for a
401 that asks for Basic authentication, its `<httpHeaders>` going with the
first request, as the tools send them (see
[userinfo in repository URLs](#userinfo-in-repository-urls)).
So does the native transport of Maven 3.9, 3.10 and 4, without `preemptiveAuth`
([Maven's resolver options](#non-ascii-characters-on-the-wire)): a 401
that also offers Digest is answered with Digest, which jvmup cannot send,
and a 403, a 404 or a 401 without a challenge gets nothing. Once a 401 was
answered with Basic authentication, Maven 3.10 and Maven 4 from rc-6 send
the credentials at once with the later requests to that repository, and
Maven 3.9 and 4.0.0-alpha-3 to rc-5 with the later requests to every
repository on the same scheme, host and port,
each with its own server's credentials, also to one whose 401 offers
Digest. jvmup does the same. With `preemptiveAuth=true` they go with the
first request (observed with Maven 3.9.11, 3.10.3, 4.0.0-rc-7 and rc-6, and
rc-5 with `maven.resolver.transport=apache`, through a logging server;
the wait and the kept answer also with 3.9.0, 3.9.16 and 4.0.0-alpha-3 to
alpha-8).
Wagon waits for that 401 anew for each file, and so does Maven
4's JDK transport for each request (see Maven's resolver options and
[Maven's retries](#maven)). In two cases jvmup sends them with the first
request although Maven waits for the 401: when it does not know the version
of Maven, and for 4.0.0-alpha-1 and alpha-2. Only the tool's own
credentials wait: `JVMUP_REPO_<ID>_*` and an sbt credentials file, which
the tool never reads, go with the first request. For a
repository that offers Digest, set `JVMUP_REPO_<ID>_USERNAME` and
`JVMUP_REPO_<ID>_PASSWORD`: jvmup sends them as Basic authentication with
the first request.

<a id="servers-other-tools"></a>**Build tools that do not read `settings.xml`.**
Only Maven, the Clojure CLI, JBang, Kotlin scripts and the Maven Resolver Ant
Tasks send a server's login themselves. For every other build tool (sbt, Mill,
Gradle, scala-cli, bleep, Pants, Bazel, Leiningen, Amper, JeKa, bld, Buck2 and
Please), and for a model of a tool jvmup does not know, only jvmup matches the
server's `<id>` to the repository, whose URL the build chooses. So the whole
login, `<httpHeaders>` included, is held back (from 0.64.0; earlier versions
sent it with the first request):

* It goes only after a 401 that asks for Basic authentication; a server with
  headers and no username answers any 401. A 403 or 404 gets nothing.
* It never goes over plain `http://`, except to this machine (`localhost`,
  `127.0.0.1`, `::1`), also when the settings declare that URL.
* It goes only to the origins (scheme, host and port) that the settings
  declare for the ID, by the rule of [credentials bound to
  origins](#credentials-bound-to-origins): those of the mirrors with that ID,
  of the repositories of the active profiles, and the server's
  `<repositoryOrigins>`. `central` is bound to Maven Central
  (`https://repo.maven.apache.org`) unless the settings declare another. For
  an ID with no origin the login goes, and the report warns.
  `maven.repository.credentialScope` counts only in an active profile of the
  settings, not in a file of the project.
* It never replaces a login that the build tool has itself: the user and
  password in the repository's URL when the tool sends them, coursier's entry
  for the URL, a `~/.netrc` entry that Bazel's resolver reads, sbt's own.

When it is held back, the error of the lookup (401, 403), or a warning when the
repository answers only 404, says why. `JVMUP_REPO_<ID>_USERNAME` and
`_PASSWORD` name the repository on purpose: together they go with the first
request, over `http://` too, without anything of the server; one of them alone
completes the server's login, which waits as above.

**Maven's rc files.** Before Maven starts, the `mvn` script sources
`/usr/local/etc/mavenrc` (Homebrew's script: `$HOMEBREW_PREFIX/etc/mavenrc`
instead), `/etc/mavenrc` and `~/.mavenrc`; `mvn.cmd` calls
`%USERPROFILE%\mavenrc_pre.bat` and then `mavenrc_pre.cmd`, and that of
Maven 4 (4.0.0-rc-5 and rc-7) calls `%PROGRAMDATA%\mavenrc.cmd` before them
and `%USERPROFILE%\mavenrc.cmd` after them; `MAVEN_SKIP_RC`
turns them off (checked with the scripts of Maven 3.8.8, 3.9.9, 3.9.11,
3.10.3, 4.0.0-rc-5 and rc-7). On Windows jvmup reads the batch files that
the `mvn.cmd` next to that Maven's `bin/mvn` calls, as its lines name them
(Maven 3's two when it names none or cannot be read). jvmup reads the `MAVEN_OPTS`, `MAVEN_ARGS` (`MAVEN_CONFIG` for
a [JAR-based wrapper](#4-maven-settingsxml-servers)), `MAVEN_DEBUG_OPTS`,
`MAVEN_BASEDIR` and `JAVA_HOME` they set wherever it reads those variables for a Maven
build (proxies, resolver
options, `settings.security`, `-s` in `MAVEN_ARGS`, the JDK whose
`net.properties` applies). It does not run them. It reads the system
files the `mvn` script sources, read from that script (following
Homebrew's `bin/mvn`, which runs `libexec/bin/mvn`; Maven's own two when
it names none), then `~/.mavenrc`. The script is that of the Maven that
runs the build, for every reader alike (the lookups' proxies, resolver
options, credential scope, settings files and `settings.security`, the
`-s` the export passes to Maven, the options and files its static
fallback reads, and the `JAVA_HOME` it records): `bin/mvn` of the Maven
home `mvn -v` reported or that `--command` names; else, when the build
runs its Maven wrapper (`mvnw`, in the project or a parent up to the
repository root, as the export runs it), `bin/mvn` of the distribution
`maven-wrapper.properties` names when it is installed, else Apache
Maven's own files, which both wrapper scripts of maven-wrapper 3.3.2 and
the distribution they start source (for a JAR-based wrapper, which never
runs `bin/mvn`, the files its `mvnw` sources); else the script `--command` names;
else that of the `mvn` on `PATH`. A model checked later has no command,
so a wrapper in the project counts as the one that runs. The scripts
differ only for Homebrew on Apple silicon. From each file it takes only lines that do
nothing but assign variables (`NAME=value`, `export NAME=value`,
`export "NAME=value"`, several
on a line; single and double quotes, `\` escapes, `$NAME` and `${NAME}`)
outside any block. A line that goes on on the next one (a `\` at its end, or
quotes or a `${` it does not end) counts with it as one line. The command `:` with `${NAME:=word}` or `${NAME=word}`
in its arguments, in double quotes or not (`: ${MAVEN_OPTS:=-Xmx1g}`),
counts as such a line, and assigns when the shell would: when `NAME` is not
set, or for `:=` empty (observed with macOS's `sh` and `dash`; one exported
empty is set for `=`). A word the two shells read
differently (`\}` in it, or a quote in one that is itself in double quotes)
is not read. In the batch files jvmup reads only what it is
certain of: blank lines, `rem`, `::`, `@echo off`, a plain
`set NAME=value` or `set "NAME=value"` whose value expands `%NAME%` only
(no `%NAME:~0,4%`, `%1`, `!NAME!` or `^`), outside any parenthesised
block, on a line of its own that no `^` continues, and `setlocal` or
`endlocal` alone on its line; any other line (`if`, `for`, `call`,
`goto`, `exit`, `set /p`, `set/a`, `endlocal & set ...`, `set A=1 & set B=2`)
makes jvmup unsure of the whole file. Everything else is skipped: conditions and loops, on one line or
several, with the assignments inside them, subshells and `{ }` groups,
functions, command substitution, other commands, the lines
of here-documents (`<<WORD`, `<<-WORD`), and
everything after `return`, `exit` or `exec` (a line with `goto` or `exit`
in a batch file). `exec` with only redirections (`exec 2>/dev/null`,
`exec 2>&1`, `exec 2>> "$HOME/mvn rc.log"`) changes the shell's files and
goes on, so jvmup reads on; `exit`, and `exec` of a command, end the `mvn`
script, also in a file another sources or in a system file, so Maven never
starts and jvmup reads nothing after it for options, the files after it
included (it still masks the values they give); `return` ends only its
own file (observed with the scripts of Maven 3.9.9 and 4.0.0-rc-7 under
`sh` and `dash`). jvmup takes a line for such an end only when it is
certain the line runs on its own: alone on its line, outside any block,
and not after a line that goes on (`&&`, `||` or `|`
at its end, or an open `$(` or backquote); else, and for `exec`
with anything it cannot read (`exec "$JAVA"`), it reads on and says the
file may end there (the scripts of 3.9.9 and rc-7 under `sh` and `dash`
ran the lines after `[ -n "$X" ] && \` and `exit 0`, `false &&` and
`exit`, and an `exit` inside a quoted string or `$(...)` that spans
lines). In a batch file, what `set` changes after `setlocal` (until
`endlocal`) is used only within that file, as cmd drops it when the file
ends; nested `setlocal` scopes end one at a time. Function bodies are
skipped, not run: a `return` or `exit` in one does not end the file. A
skipped line that names `MAVEN_OPTS`, `MAVEN_ARGS`, `MAVEN_DEBUG_OPTS`,
`MAVEN_BASEDIR` or `JAVA_HOME` gets a warning, since Maven may then run with options jvmup did
not see. In Maven's rc files (not in `~/.antrc`, `ant.conf` or
`~/.groovy/startup`), a line that sources a file with `.` (also written
`\.`, as nvm's installer does) by a path
jvmup can tell (`. ~/.secrets`, `. "$HOME/.secrets"`, also with its output
sent to `/dev/null`, or after a test
that it exists, can be read or is not empty: `[ -f ~/.secrets ] && . ~/.secrets`, which
does nothing when the test fails) is read as that file's lines, in its
place, up to 16 files of at most 1 MiB each; a `return` there ends only
that file, as in the shell. So is a `. FILE` at the end of a line, after
other commands (`[ -n "$CI" ] && . ~/.secrets`), but as one that may not run.
jvmup reads some files only to mask the passwords in them:
those a line sources in a condition, a loop, a `{ }` group or a function, or
before other commands (`. ~/.secrets; true`). What such a file sets is not
used for the lookups, and the line counts as one jvmup cannot tell the effect
of (next paragraph); a later line that gives
Maven a variable the file sets (`MAVEN_OPTS=-Drepo.password=$P`) is masked with
the file's value too, also when a line it reads first copies the variable to
another (`Q=$P`), but not from `${P:-x}`, `` `echo $P` `` or a here-document,
which get the warning alone. A line also counts so when jvmup is not sure
which file it reads, or whether it does: the path is made from a variable that
an earlier line, or the same one, may have changed (`HOME` for `~`; what only a
function sets that the files never call does not count, unless the function is
named as a command jvmup reads itself, such as `command` or `test`), it has a redirection
to another file, which may fail, or more words after the path
(`. ~/.secrets word`). jvmup reads at most 64 sourced files, for the lookups and
for the passwords together, each time a file is read counted, and 1 MiB of
files it read before; a file past that is one it cannot read. A path without a `/`, which the shell looks up
in `PATH`, a relative one, one made from a variable jvmup does not know, a
file it cannot read, one that is not a regular file (a named pipe passes
`[ -r ... ]`, and jvmup neither opens nor reads it), and `source`, which
`dash` does not have (it says `source: not found` and goes on, where
macOS's `sh` reads the file), count so too (checked with the scripts of
Maven 3.9.9, 3.10.3, 4.0.0-rc-4, rc-5 and rc-7 under both shells).

When jvmup cannot tell what a file sets (it calls a function it or an
earlier rc file defines, uses `eval`, a `source` or `.` it does not read,
`set`, `read`, `printf -v`, `declare` and the like, assigns inside a condition, loop or
subshell, or has a `return`, `exit` or `exec` that may not run; in a batch
file any line it is not certain of, as above), or may not read the file as the
shell does, it takes the safe side for
credentials: for Maven 3.10 and later it assumes
`maven.repository.credentialScope=strict`, so settings.xml credentials go
only to repositories they declare an origin for, and warns once, naming
the file and line. The `mvn` script sources its rc files in one shell, so
a function one file defines runs when a later file calls it (checked with
Maven 3.9.16: a function of a system `mavenrc` that `~/.mavenrc` calls
sets what Maven sees).

jvmup may not read a file as the shell does when:

* it defines a function or an alias named as a command jvmup reads itself:
  `command`, `test`, `[`, `[[`, `.`, `export`, `exit`, `return`, `exec`;
* it defines a function whose name starts with a `{`, as bash reads `{f()`;
* jvmup does not find where a block or a here-document ends;
* a function is written `name(){` in a `{ }` group or another block: jvmup may
  take the function's `}` for the group's. The warning then says that the line
  is in a condition, loop, subshell or `{ }` group, or after a function;
* a `$(...)` in a `( )` group goes over several lines or holds a `case`, or a
  `}` follows a `$(...)` at once, as in `{a,$(b)}`: jvmup may take their end
  for that of a block.

The shell cases were checked against `/bin/sh`; the batch rules come from
cmd's documented behaviour and were not run on Windows.

**Maven's effective settings.** When jvmup exports a Maven build itself, it
also asks Maven for its effective settings (`help:effective-settings` with
passwords, written to a private file in jvmup's temporary folder, mode
0600, deleted afterwards, never logged) and uses their servers and mirrors
in place of the files above. They hold what Maven was really given, however
it was given: `-s` in `MAVEN_ARGS` or `.mvn/maven.config`, a wrapper, or a
`~/.mavenrc` that sets `MAVEN_ARGS`. This is a second, short Maven start
(`-N -o`; on a small build it adds about 0.7 s), after the effective POM has
been read. If it fails, jvmup reads the
files as above (`-v` says so once). `jvmup check --model FILE` has no build
to ask and always reads the files.

**The same files for Maven and jvmup.** jvmup runs Maven with the settings
files it reads itself. `-s` and `-gs` found in `MAVEN_ARGS` are passed to
Maven on the command line (Maven before 3.9 ignores `MAVEN_ARGS`) and taken
out of the `MAVEN_ARGS` that Maven sees, so Maven 3.9 and later, which keep
the first value of an option, never get two. When an rc file names them and
the environment has no `MAVEN_ARGS`, or an empty one, jvmup leaves the
variable as it is, so that a line of the file that tests it
(`${MAVEN_ARGS+x}`) does what it does in your own Maven. Options in
`.mvn/maven.config` are left to Maven, which reads that file itself.

**The JAR-based Maven wrapper.** maven-wrapper has two kinds of `mvnw`
(and `mvnw.cmd`). The script-only one (type `only-script`) runs the
distribution's `bin/mvn`, so everything above applies. The JAR-based one
(types `bin` and `script`, whose script starts
`org.apache.maven.wrapper.MavenWrapperMain` from
`.mvn/wrapper/maven-wrapper.jar`) sources the same rc files itself and
starts Maven without `bin/mvn`: Maven never sees `MAVEN_ARGS`, and gets
`MAVEN_CONFIG` before the command's own arguments, whatever the Maven
version (observed with maven-wrapper 3.3.2 and Maven 3.9.11). When such an
`mvnw` runs the build (also one that `--command mvnw` finds on `PATH`),
jvmup reads `MAVEN_CONFIG` (from the environment or the rc files, on
Windows `mavenrc_pre.bat` and `mavenrc_pre.cmd`, which `mvnw.cmd` calls
too) where it would read `MAVEN_ARGS`: `-s`, `-gs`, `-D` options and
`-P`. It passes nothing again on the command line, since the wrapper
passes `MAVEN_CONFIG` itself, and ignores `MAVEN_ARGS`. Values of
password-like `-D` options in `MAVEN_CONFIG`, `MAVEN_ARGS`, `MAVEN_OPTS`
and `MAVEN_DEBUG_OPTS` are masked in the output, also those the rc files
set. jvmup
never names a file you did not name: without `-s`, Maven reads
`~/.m2/settings.xml` on its own. A path with spaces can be quoted in
`MAVEN_ARGS`: on Windows with double quotes (`-s "C:\My Settings\settings.xml"`),
and with the Unix `mvn` script of Maven 3.10.1 and later 3.x with double or
single quotes (`-s "/My Settings/settings.xml"`), which group and are
removed, nothing else being special; jvmup splits it the same way.

The following instead split at every space and keep the quotes, so there a
path cannot contain one (checked with the scripts of Maven 3.9.16, 3.10.0,
3.10.1, 3.10.3 and 4.0.0-rc-7):

* the Unix `mvn` script of Maven before 3.10.1;
* that of Maven 4.0.0-rc-7 and earlier, except rc-4 and rc-5, which run
  `MAVEN_ARGS` through `eval` (below);
* a JAR-based wrapper's `mvnw`, for `MAVEN_CONFIG`.

Maven 3 then joins
the arguments as it joins those of `.mvn/maven.config` (below): `-s
"/a/settings.xml"` names `/a/settings.xml`, but `-s "/My
Settings/settings.xml"` names `/My Settings/settings.xml"` followed by the
rest of the command line, which no file is, and Maven stops. Those
unquoted scripts (Maven 3 before 3.10.1, Maven 4, and the wrapper's
`mvnw`) also let the shell expand `*`, `?` and `[...]` in the variable
against the
folder Maven runs in: `-s conf/*.xml` names the first file it matches,
the others following as arguments of their own, leaves out names that
start with a dot unless the pattern does, and stays as written when it
matches none. jvmup reads both the same way (observed
with Maven 3.9.9 and 3.10.3, and Maven 3.9.9 under maven-wrapper 3.3.2).
The Unix script of Maven 4.0.0-rc-4 and rc-5 runs `MAVEN_ARGS` through
`eval`: the shell reads it as a command line, quotes and backslashes
removed, a leading `~` or `~/` replaced by `HOME`, `$NAME` and `${NAME}`
replaced, also with the operators every `sh` reads (`${NAME:-word}`,
`${NAME-word}`, `:=` and `=`, which also set it for later words, `:+` and
`+`, `${#NAME}`, and `#`, `##`, `%` and `%%`, which remove a matching
prefix or suffix; the word is expanded only when it is used), `$?` (0)
and `$!` (empty), an unquoted expansion split at
white space, and file name patterns expanded, where only an unquoted `*`,
`?` or `[` makes one (`"$HOME"/conf/*.xml` is a pattern,
`conf/"*".xml` and `"$P"` are not), and `[!...]` matches what the class
does not hold, as in every unquoted `MAVEN_ARGS` above. The variables are those of the
script's own shell: the environment, every variable the rc files set,
also one they do not export (`CONF=/etc/maven` followed by
`MAVEN_ARGS='-s $CONF/settings.xml'`), and the variables the script
sets after reading them: `MAVEN_PROJECTBASEDIR`, `MAVEN_HOME` (the
installation that runs, or that of the `mvn` on `PATH`, its links
followed), `CLASSWORLDS_CONF`, `LAUNCHER_JAR`, `JAVACMD` (from
`JAVA_HOME`, else the `java` on `PATH`), `LAUNCHER_CLASS`,
`MAVEN_MAIN_CLASS`, `cygwin`, `mingw`, and `MAVEN_OPTS` with the text
the script adds from `.mvn/jvm.config` (below). A password-like `-D`
value that the `eval` gives `MAVEN_ARGS`, `MAVEN_OPTS` or `MAVEN_DEBUG_OPTS`
is masked in the output, when jvmup can evaluate it (below). jvmup does the same, keeping a
word it cannot evaluate as written, whole, up to where the shell ends it:
one with command substitution, a positional or special parameter (`$1`,
`${1}`, `$@`, `$*`, `$#`: the arguments jvmup runs Maven with, which differ
between its runs, `-v` for the version check and `-q` for the others, and
hold the `-s` read from `MAVEN_ARGS` itself; `$0`, the script's path; `$$`,
its process; `$-`, the shell's flags, `hB` under macOS's `sh` and empty
under `dash`), `MAVEN_OPTS` with a
`.mvn/jvm.config` jvmup does not follow (below), or a form only some
shells read (`${NAME:1:2}`). A
`${...}` that is no shell expansion, such as Maven's
`${session.topDirectory}` unquoted or in double quotes, makes the shell
stop with "bad substitution" before Maven starts, and so does
`${NAME:?word}` (or `${NAME?word}`) when `NAME` is not set (or empty);
jvmup warns, naming the `${...}` alone, and reads the argument as written.
The warning leaves out the `word`, and the whole `${...}` where it may be a
part of a password: after a name that holds one (`-Drepo.password=…`),
before an `@`, or when it holds more than a name (write a Maven `${...}`
in single quotes, or as `\${...}`) (observed with
the scripts of 4.0.0-rc-3, rc-4, rc-5 and rc-7 running a `java` that
printed its arguments, the operators under macOS's `sh` and `dash`).
That script also puts its own arguments through the `eval`, in double
quotes, so when the settings path holds `$`, `` ` ``, `"` or `\`, jvmup
leaves `MAVEN_ARGS` as written, its `-s` and `-gs` options included, rather
than passing them as arguments of their own. It also does so when a word it keeps as written
follows a `:=` or `=` assignment: the `eval` would otherwise read the
arguments it gives back without the assignment, which such a word, a
`$(...)` too, may read (`-s ${S:=conf/ci.xml} -Dz=$(echo $S)` gives
`-Dz=conf/ci.xml` only as written).

The `eval` reads `MAVEN_OPTS`, the text the script adds to it from
`.mvn/jvm.config`, and `MAVEN_DEBUG_OPTS` the same way, in that order and
before `MAVEN_ARGS`, as they come first on the command line the script
builds: what they assign holds for `MAVEN_ARGS`
(`MAVEN_OPTS='-Dx=${U:=a}' MAVEN_ARGS='-s $U.xml'` names `a.xml`; an
assignment in `MAVEN_ARGS` does not reach `MAVEN_OPTS`), and a `${...}` in
any of them stops the script as above, the warning naming the variable or
the file. The scripts of 4.0.0-rc-6 and rc-7 run `MAVEN_OPTS`,
`.mvn/jvm.config` and `MAVEN_DEBUG_OPTS` through the same `eval`, but not
`MAVEN_ARGS`, which they split at white space as other scripts do
(`MAVEN_OPTS='-Dx.password=$(printf v)'` gives `-Dx.password=v` from rc-4
to rc-7, and rc-3 passes the text as written). jvmup reads the JVM options
of `MAVEN_OPTS` and `MAVEN_DEBUG_OPTS` as the `eval` gives them, quotes
removed and variables replaced (`-Dhttps.proxyHost=$PROXY` takes the value
of `PROXY`).

It reads `.mvn/jvm.config` as these scripts give it to the `eval` too.
Each cuts every line at its first `#` (`-Dk=abc#def` gives `-Dk=abc`, a
line that starts with `#` gives nothing) and replaces
`${MAVEN_PROJECTBASEDIR}` and `$MAVEN_PROJECTBASEDIR`, also in single
quotes. rc-4 splits the lines with `xargs`, which takes quotes and
backslashes off itself, and puts a word that holds a space in double
quotes, so `-Dk='a $HOME'` gives your home folder there; rc-5 gives the
`eval` each line as it is (there `-Dk='a $HOME'` stays as written); rc-6
and rc-7 split each line at spaces outside quotes with
`bin/JvmConfigParser.java`, which drops the quotes, and put each word in
double quotes (`'"-Dl=a b"'` gives `-Dl=a` and `b` there, `-Dl=a b` under
rc-4 and `"-Dl=a b"` under rc-5). Each script also passes the text through
`echo`, which reads backslash escapes differently in each shell: jvmup does
not follow a file whose text would reach `echo` with a backslash escape it
reads (`\b`, `\t`, `\\` and the like, or a backslash at the end; another,
such as `\$`, reaches the `eval`) or as a word such as `-n`, nor one
where rc-4's `xargs` stops on an unterminated quote. Of such a file it reads each word as written: one of letters,
digits and `-_.,:/@%+=^` only as its value, any other not known, so that a
variable it assigns is not known after it either. A `${...}` in the file
stops the script before Maven starts on every script, written as it is;
what avoids it differs: `-Dx="'${a.b}'"` under rc-4, `-Dx='${a.b}'` or
`-Dx=\${a.b}` under rc-5, `-Dx=\${a.b}` under rc-6 and rc-7, and the
warning says which. These are also the options jvmup takes for proxies and
`settings.security` (observed with the scripts of rc-4 to rc-7 under
macOS's `sh` and `dash` running a `java` that printed its arguments, for
each of these cases).

A variable that an rc file may set in a way jvmup does not read (`P=$(...)`,
an assignment in a condition, `read P`, ``export P=`...` ``) is not known
either. After a line that may set any variable (`eval`, a function call,
a sourced file jvmup does not read), jvmup reads the variables as the lines
it reads leave them; a settings path in `MAVEN_ARGS` made from such a
variable then stays in `MAVEN_ARGS` for the script to read, rather than
jvmup's reading of it, and jvmup warns that the file it reads may not be
Maven's. So does a settings path in a `MAVEN_ARGS` that such a line may
have set or changed, also one the rc file expands itself
(`MAVEN_ARGS="-s $C/settings.xml"` after `eval`), for Maven 3.9 and later,
which read `MAVEN_ARGS` as the shell leaves it; Maven before 3.9 ignores
`MAVEN_ARGS` and gets jvmup's `-s`. For a JAR-based wrapper's
`MAVEN_CONFIG` jvmup only warns (observed with the scripts of Maven 3.8.8,
3.10.3, rc-4, rc-5 and rc-7 under macOS's `sh` and `dash` running a `java`
that printed its arguments).

**A value only the shell knows is not masked.** A password-like `-D`
option (in `MAVEN_ARGS`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` or
`.mvn/jvm.config`) whose value the `eval` makes with what jvmup does not
evaluate, such as a command substitution (`-Drepo.password=$(security
find-generic-password -w -s repo)`), a positional parameter, a variable
that such a word assigns, or one that an rc file sets in a way jvmup does
not read (also `MAVEN_ARGS="-Drepo.password=$P"`, which the rc file
expands itself), reaches Maven with a value jvmup does not know. jvmup
masks the text as written, not that value, so Maven's output, or a build
that prints the property, may show it.

What jvmup masks, besides the text as written:

* Of a variable that a line which may set any variable (`eval`, a function
  call, a sourced file jvmup does not read) may have changed, jvmup masks
  the value it reads, and the warning names that line, as only the shell
  knows whether it changes it.
* Of a `.mvn/jvm.config` jvmup does not follow, it masks the value of such
  an option, cut at `#`, when it holds only letters, digits and
  `-_.,:/@%+=^`, and warns for any other: set that option in `MAVEN_OPTS`
  instead.
* To have the value masked, put it in a variable jvmup reads (exported
  before jvmup runs, or set by a plain assignment in the rc files) and
  name that variable in the option (`-Drepo.password=$REPO_PASSWORD`).

When it warns:

* jvmup warns for each such option, naming the option and the variable,
  never the word; an option whose name jvmup cannot evaluate gets the
  warning too, and so does a word that may expand to options of its own:
  an unquoted command substitution or variable, which the shell splits at
  white space (`-Dname=$(cat opts)`), `"$@"`, or a quoted one with nothing
  before it (`"$(cat args)"`).
* A script that stops before Maven starts prints nothing of it, so then
  there is no such warning, unless the text it stops on is in a variable
  that a line of the rc files jvmup does not read may set (an `if` block,
  `eval`): the script then may not stop (with `CI` set, rc-5 ran
  `MAVEN_OPTS='-Dx=${a.b}'` replaced in such a block), the warnings stay,
  and the one about the stop says it may happen.

The rc files have the same gap for every Maven, as they are sourced by the
shell that starts it: a line jvmup does not read that may set
`MAVEN_OPTS`, `MAVEN_ARGS` or `MAVEN_DEBUG_OPTS` (`MAVEN_CONFIG` for a
JAR-based wrapper) from a command substitution
(`MAVEN_OPTS="-Dx.password=$(pass x)"`), `read`, `printf -v`, a variable jvmup does not
know, `eval` or a sourced
file it does not read, through a name it does not read
(`export $N=...`, `export $(cat .env)`, `export {A,B}=...`; the same
for `readonly`, `declare`, `typeset`, `local`, `read` and `mapfile`), or that sets a
password-like `-D` option to a value that is not plain text inside a
condition, gets a warning naming the file and line (the scripts of Maven
3.8.8, 3.9.9, 3.10.3, 4.0.0-rc-5 and rc-7 gave `java` the value of
`$(...)` in such a line). So does what may set any variable in a way jvmup
does not follow:

* a command it cannot tell (`$CMD ...` with a variable it does not know), an
  alias or a function of the files, and a command it does not know that
  names one of these variables as an argument (`exec env MAVEN_OPTS=... mvn`);
* `declare` or `typeset` with an option such as `-n` (another name for a
  variable) or `-l` (its value in lower case), and a `trap` on `DEBUG`,
  `ERR` or `RETURN`: these hold for every line after them, so a later plain
  assignment does not end the doubt;
* `command` and `builtin`, which run another command; `command -v` and
  `command -V`, which only tell what a name is, give no warning;
* a quote that does not end;
* `IFS` set for the lines after it, when one of the variables names a
  password or a token: the shell then splits them elsewhere than at white
  space.

`jvmup export` prints the same warnings. When jvmup does not know the
version of Maven (`mvn -v` names none, as when its JVM does not start), it
gives them too, and those of the `eval` of 4.0.0-rc-5 above, as Maven may be
that one.

What jvmup reads and masks of such a line:

* jvmup reads the value such a line gives the variable (`MAVEN_OPTS=word`,
  `"MAVEN_OPTS=word"` after `export` and the like,
  or the word of `${MAVEN_OPTS:=word}` or `${MAVEN_OPTS[0]:=word}` anywhere
  in the line) as one shell word,
  with the variables it reads expanded (`$P` also inside `'...'` in double
  quotes, which the shell expands) to the values they have where that line
  runs, not those a later line gives them (`PW=a`, `if ...; then
  MAVEN_OPTS="-Drepo.password=$PW"; fi`, `PW=b` gives `a`, as the scripts
  of 3.9.9, rc-5 and rc-7 under `sh` and `dash` did).
* In a loop or a function body, which may run after a later line, a
  variable the rc files set or may set is not known there. jvmup finds the
  password-like options of such a value in every form: `-Dname=value`, `-D
  name=value`, `--define name=value` and `--define=name=value`, also from
  a variable that holds one (`CRED=-Drepo.password=...` and then
  `MAVEN_OPTS="$MAVEN_OPTS $CRED"`).
* It masks each value it can read, the whole word (`a;b` in quotes too),
  with the variables' values where the line runs, at the end of the files,
  and every value a line it reads gave them before or after (a function
  that sets `MAVEN_OPTS` from `$PW` and is called after a later `PW=...`):
  masking more than Maven gets does no harm. When a line copies such a
  variable to another (`Q=$P`), jvmup follows at most 512 values of each,
  and 4,096 in all such lines together; past that it only warns.

jvmup warns when it cannot read the value (a variable such a line may
set) or when the `eval` of rc-4 to rc-7 would read it again and it is not
plain text (there `-Drepo.password="a;b"` gives `a`, and runs `b`).

**Other variables of the rc files.** The rc files may also give Maven a
password in a variable of its environment. jvmup masks those as it masks the
ones of its own environment ([below](#secrets-jvmup-knows)): the value of a
variable whose name holds `password`, `token` or the like
(`export REPO_PASSWORD=...`), and the password-like `-D` options in
`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `_JAVA_OPTIONS` and any other
`*_OPTS` or `*_OPTIONS` variable. It masks every value it can read, also one
in a condition, a loop or a function, one set again later, and one not
exported, which `MAVEN_OPTS` may hold. A line that may give a variable with
such a name, or one the JVM reads options from, a value jvmup does not know
(`export REPO_PASSWORD=$(pass x)`, `read`) gets the warning when the variable
may reach Maven: the environment already holds it, or the files may export it.
A line that may set any variable (`eval`, a sourced file jvmup does not read)
has the warning about `MAVEN_OPTS` above, which says that it may be another
variable; none when later lines set `MAVEN_OPTS`, `MAVEN_ARGS` and
`MAVEN_DEBUG_OPTS`. In the batch files every value a `set` in the file gives
such a variable is masked, and the warning is the one of the file (checked with
Maven 3.9.16 and 3.10.3, whose messages printed `${env.REPO_PASSWORD}` and
`${repo.password}`; which lines export a value, with macOS's `sh`, `dash` and
bash 5).

The Windows batch rc files get warnings too, and when in doubt jvmup
warns. A file is unsure when it has any line jvmup is not certain of (see
above), such as:

* an `if`, `for`, `call`, `goto` or `exit`;
* `set /p`, `set /a` or `endlocal & set`;
* a `%NAME:~0,4%` or `%NAME:a=b%`;
* a `^` continuation;
* a line with more than one command.

Such a file gets one warning, naming that line, for each of `MAVEN_OPTS`,
`MAVEN_ARGS` and `MAVEN_DEBUG_OPTS` (`MAVEN_CONFIG` for a JAR-based
wrapper's `mvnw.cmd`) that no later line sets with a plain `set`. jvmup
then masks every password-like `-D` value written anywhere in the file: as
written, without its quotes and `^`, and with `%NAME%` replaced by each
value the file or the environment gives the variable.

A file of only the lines it is certain of gets no warning, and its values
are masked as they end up. These rules come from the batch language and
the text of `mvn.cmd` of Maven 3.9.9, 4.0.0-rc-5 and rc-7 (which put
`%MAVEN_OPTS%` on `java`'s command line); they were not run on Windows.

With `-v`, these warnings are printed on stderr before Maven's output,
when the Maven version is known before Maven runs (the wrapper's, or what
`mvn -v` said); the report and the model carry them too, and `jvmup
export` and the JSON report do not print them on stderr a second time.

#### Which `.mvn` folder

Maven reads `.mvn/maven.config`, `.mvn/jvm.config` and
`.mvn/extensions.xml` from one folder, `MAVEN_PROJECTBASEDIR`, and jvmup
reads the same one for every reader (settings files, `settings.security`,
proxies and resolver options, the static fallback's properties, the core
extensions, the masked values and the warnings): the
nearest folder that has a `.mvn`, from the folder Maven runs in up to the
file system root, so a module run alone reads its parent's when it has
none of its own (as `bin/mvn` and `mvnw.cmd` find it); for the `mvnw` of a
JAR-based wrapper, from the script's own folder up (so `../mvnw` run from a
module with a `.mvn` of its own reads the parent's); `MAVEN_BASEDIR` wins
in all of them, except that Maven 4's own `mvn` ignores it (checked with
Maven 3.8.8, 3.9.16, 3.10.3 and 4.0.0-rc-7). On Windows a `.mvn` of any
kind counts, also a file. `mvn` and `mvn.cmd` of Maven 3.10 and later put that
folder in for `${MAVEN_PROJECTBASEDIR}` and `$MAVEN_PROJECTBASEDIR` in
`jvm.config`, and jvmup does the same; earlier Mavens and the JAR-based
wrapper's scripts leave them as written (Maven 3.9.11 looked for the
file `${MAVEN_PROJECTBASEDIR}/sec.xml`), and so does jvmup.
Checked with Maven 3.9.11 and 3.10.3 and both script types of
maven-wrapper 3.3.2, run from a module (`-X` names the settings read, and
`mvn --encrypt-password` the `settings.security` of the parent's
`jvm.config`); the `mvn.cmd` and `mvnw.cmd` rules are read from the
scripts. With a Maven before 3.3.1, which reads no `.mvn` folder, an
unreadable file there gives no warning.

#### How `.mvn/maven.config` is read

jvmup splits `.mvn/maven.config` as the Maven that runs the build splits it
(checked with Maven 3.8.8 and 3.10.3). The version is the model's
`toolVersion`: the wrapper's Maven when `mvnw` runs the build, else the Maven
that ran (with `--command`, always the latter). When it is not
known, jvmup reads the file as Maven 3.9 and later
do: every current Maven does, and a file with one option or value per line
reads the same under both rules.

* **Maven 3.9 and later** take each line as one argument, exactly as
  written; Maven 3.9.3 and later skip lines that start with `#`. The line
  `-s ci.xml` gives `-s` the value ` ci.xml`, with a leading space, so Maven
  and jvmup both stop with "settings file does not exist". Put the option
  and its value on separate lines, or write `-sci.xml` or `--settings=ci.xml`.
  The line `-gs g.xml` is not an option at all; Maven stops on it.
* **Maven before 3.9** splits the whole file at white space. A comment line
  is split too, and Maven stops on it.
* **Maven before 3.3.1** (3.2.5) reads neither `.mvn/maven.config` nor
  `.mvn/jvm.config`, and jvmup ignores them for it too. A JAR-based
  wrapper's `mvnw` and `mvnw.cmd` read `.mvn/jvm.config` themselves, for
  every Maven version, and leave `${MAVEN_PROJECTBASEDIR}` in it as
  written, as Maven's own `mvn` does before 3.10.0 (it replaces
  `${MAVEN_PROJECTBASEDIR}` and `$MAVEN_PROJECTBASEDIR` from 3.10.0); jvmup
  reads it the same way (checked with maven-wrapper 3.3.2 and Maven 3.2.5
  and 3.9.9, and Maven 3.3.9, 3.9.9, 3.10.0 and 3.10.3's `mvn`).
* **Maven 3's Unix `mvn` and the JAR-based wrapper's `mvnw`** join the
  lines of `.mvn/jvm.config` with `tr` and let the shell split them at
  white space, quotes kept: the line `-Dx="a"` gives `x` the value `"a"`,
  and `-Dx="a b"` gives `-Dx="a` and `b"`, on which `java` stops. jvmup
  reads the file the same way there; on Windows `mvn.cmd` puts the lines on
  `java`'s command line, which takes the quotes off (observed with
  Maven 3.9.9's `mvn` under `sh` and `dash`, read from the scripts of
  3.8.8, 3.10.3 and maven-wrapper 3.3.2).

Either way, Maven then joins an argument that starts with `"` with the ones
after it (before 3.9 the closing `"` is kept) and keeps `'` as written, and
jvmup does the same. `-sci.xml`, `-s=ci.xml`, `--settings=ci.xml` and
`-gs=g.xml` all name the file, in `.mvn/maven.config` and in `MAVEN_ARGS`.
The `-Dsettings.security=...` line follows the same rules: with Maven 3.9
and later, the rest of the line is the value. Maven before 3.9 ignores
`MAVEN_ARGS`, so jvmup does not read `-Dsettings.security` there for it.

**Encrypted passwords.** A server or proxy password encrypted with
`settings-security.xml` (the `{...}` that `mvn --encrypt-password` prints,
also with a comment around it) is decrypted as Maven 3 decrypts it, from
the settings files and from Maven's effective settings, which show it
still encrypted. The master password is read from:

* for Maven builds, the `settings.security` property set with `-D` in
  `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `.mvn/jvm.config`,
  `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS`, `_JAVA_OPTIONS`, `.mvn/maven.config`
  or `MAVEN_ARGS` (a later one wins, but Maven 4's scripts put `.mvn/jvm.config` after
  `MAVEN_OPTS`; a leading `~` is your home directory). From Maven 3.9.2,
  `${...}` in the value of `.mvn/maven.config` and `MAVEN_ARGS` is expanded
  as in a `-s` path; in the JVM's options it stays as
  written (checked with Maven 3.9.1, 3.9.9 and 3.10.3);
* otherwise `~/.m2/settings-security.xml`.

A `<relocation>` in that file is followed, as in Maven: a relative path is
relative to the build root, and a `file:` URL is read. Other URLs are not.

A password counts as encrypted only when the text between its braces is
what `mvn --encrypt-password` prints: base64 of an 8-byte salt, a padding
byte and whole AES blocks (at least 25 bytes). Any other password with
braces, such as `pa{ss}word` or `{abc}`, is a plain password: Maven cannot
decrypt it and sends it as written (trimmed), with or without
`settings-security.xml`, and so does jvmup (from 0.10.2).

If an encrypted password cannot be decrypted (no `settings-security.xml`, a
master password that does not decrypt it, or Maven 4's
`{[name=master,cipher=...]...}` format), jvmup does not send it: the
username and password are skipped, and a 401 or 403 says why, naming the
server and the file, never the password. The server's
[HTTP headers](#http-headers) are still sent, as Maven sends them
(observed with Maven 3.8.8 and 3.10.3; earlier jvmup versions skipped them too). A proxy is skipped the same
way. Maven itself would send the encrypted text as the password, which no
repository accepts. Give such a repository's credentials as
`JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD`.

A 401 or 403 names the file when it is not `~/.m2/settings.xml`
(`settings.xml server corp (/home/me/.m2/corp-settings.xml)`), and says
when the server came from Maven's effective settings
(`settings.xml server corp (Maven's effective settings, from
/home/me/.m2/corp-settings.xml)`; the file is named when jvmup finds the
same entry in it).

```xml
<server>
  <id>company-releases</id>
  <username>reader</username>
  <password>secret</password>
</server>
```

As in Maven, `${env.NAME}` reads the environment variable `NAME` and
`${user.home}` is your home directory:

```xml
<server>
  <id>company-releases</id>
  <username>${env.REPO_USER}</username>
  <password>${env.REPO_TOKEN}</password>
</server>
```

If a variable is not set, the server entry is ignored (nothing is sent
for it) and a 401 or 403 from that repository names the variable. Other
expressions, such as `${settings.localRepository}`, are not expanded and
also make the entry ignored.

<a id="http-headers"></a>**HTTP headers.** From 0.10.3 jvmup also sends the headers in a server's
`<configuration><httpHeaders>`, as Maven does, to the repository with that
ID (or the mirror with that ID). This is how a GitLab package registry
takes a token:

```xml
<server>
  <id>gitlab</id>
  <configuration>
    <httpHeaders>
      <property>
        <name>Private-Token</name>
        <value>${env.GITLAB_TOKEN}</value>
      </property>
    </httpHeaders>
  </configuration>
</server>
```

As in Maven 3.8.8 and 3.10.3 (observed on the wire): names and values are
trimmed, `${env.NAME}` is expanded, the last of two headers with the same
name wins, and an `Authorization` header replaces the username and
password. A server for a mirrored repository's ID sends nothing to the
mirror; the mirror's own ID counts. Maven does not decrypt an encrypted
`{...}` header value, and jvmup sends it as written too. A header value
with an undefined variable is sent as written, with the text `${env.NAME}`,
as Maven sends it, and a 401 or 403 names the variable (earlier jvmup
versions ignored the whole server entry). An undefined variable in a
header name still makes jvmup ignore the entry, as for a username: Maven
would send that name as written, which is not a valid HTTP header name.
Headers are read from Maven's effective settings and from the files. For a
build tool that does not read `settings.xml` they wait like the username and
password (see [above](#servers-other-tools)).

Wagon's legacy `<configuration><httpConfiguration>` headers, those of
`<all>` and of `<get>` requests, are sent too when Maven reaches
repositories with Wagon: Maven before 3.9, or Maven 3.9 and later with
`-Dmaven.resolver.transport=wagon` (in `.mvn/maven.config`, `MAVEN_ARGS`,
the JVM's options (`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
`.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS`, `_JAVA_OPTIONS`) or the properties of an
active settings profile), unless Wagon cannot
load (see [the transport Maven uses](#the-transport-maven-uses)), and,
in Maven 3.10 and Maven 4 from rc-6, for a repository whose URL has a
query or a fragment, which their native transport refuses and Wagon
reads (observed with 3.10.3 and 4.0.0-rc-7). As in Wagon, they win over `<httpHeaders>` of the same
name, and `<get>`'s over `<all>`'s (observed with Maven 3.5.4, 3.6.0,
3.6.2, 3.8.8 and 3.10.3). Maven 3.9 and later with their default transport
ignore them, and so does jvmup. Maven 3.2.5 (Wagon 2.8) sends both values
of a header named in both places; jvmup sends the `<httpConfiguration>`
one.

```xml
<server>
  <id>legacy</id>
  <configuration>
    <httpConfiguration>
      <all>
        <headers>
          <property>
            <name>X-Team</name>
            <value>builds</value>
          </property>
        </headers>
      </all>
    </httpConfiguration>
  </configuration>
</server>
```

<a id="credentials-bound-to-origins"></a>**Credentials bound to origins (Maven 3.10 and 4).** Maven 3.10 sends a server's
username and password only to the origins (scheme, host and port) declared
for its ID: those of the mirrors with that ID, of the repositories and
plugin repositories of the settings profiles that `<activeProfiles>` names
(not those turned on with `-P` or `<activation>`), of central
(`https://repo.maven.apache.org`, unless such a profile declares
`central`), and the server's own `<repositoryOrigins>`:

```xml
<server>
  <id>corp</id>
  <username>reader</username>
  <password>secret</password>
  <repositoryOrigins>
    <repositoryOrigin>https://repo.example.com</repositoryOrigin>
  </repositoryOrigins>
</server>
```

When origins are declared for the ID and the repository's is not one of
them, jvmup does not send the username and password either, and a 401 or
403 says so; the server's headers are still sent, as Maven sends them.
With `-Dmaven.repository.credentialScope=strict` (read from the same places
as `maven.resolver.transport` above), an ID with no declared origin gets no
username and password; with `=id`, Maven and jvmup match by ID only, as
before 3.10 (observed with Maven 3.10.3; the code is in 3.10.2, not in
3.9.16). jvmup applies this to Maven 3.10, and when the Maven version is
not known. When no origin is declared for the ID (the common case of a
repository declared only in the POM), Maven sends the credentials and
warns, once per ID and origin; jvmup sends them too and adds the same
warning to the report's warnings, naming the origin to add to
`<repositoryOrigins>`.

Maven 4 does the same from 4.0.0-rc-7 (observed with rc-7; rc-6 has no such
code), with one difference: it has no `<repositoryOrigins>`. Its settings
builder reports the element as a problem and goes on without it, so only
mirrors, the repositories of `<activeProfiles>` profiles and central
declare origins there, and jvmup reads it that way for Maven 4.

### 5. Gradle properties

A Gradle repository that takes its credentials from Gradle properties,
declared in the build like this,

```kotlin
repositories {
    maven {
        name = "mySecure"
        url = uri("https://repo.example.com/maven2")
        credentials(PasswordCredentials::class)
    }
}
```

reads `mySecureUsername` and `mySecurePassword`. jvmup reads them from the
same places Gradle does, a later one winning:

1. `gradle.properties` in the build root;
2. `gradle.properties` in the Gradle user home (`GRADLE_USER_HOME`, default
   `~/.gradle`);
3. environment variables `ORG_GRADLE_PROJECT_mySecureUsername` and
   `ORG_GRADLE_PROJECT_mySecurePassword`.

`-P` and `-Dorg.gradle.project.*` exist only on Gradle's command line, so
jvmup cannot read them itself; use the environment variables instead. A
subproject's or included build's own `gradle.properties` is not read. When
jvmup runs Gradle, Gradle resolves these properties itself, from every place
it reads them (`-Dorg.gradle.project.*` in `GRADLE_OPTS` included); see
[credentials Gradle and sbt resolved](#credentials-gradle-and-sbt-resolved).

Gradle properties are used only when the model comes from a Gradle build
(`jvmup` on a Gradle project, or `--model` with `"tool": "gradle"`; the
build root comes from the model's `root`). They are not used:

* for Maven, sbt or other builds, even when a repository has the same ID;
* for names Gradle makes up for unnamed repositories (`maven`, `maven2`,
  `ivy`, `MavenRepo`, `Google`, `MavenLocal`), or names with characters other
  than letters and digits, which Gradle itself refuses for
  `credentials(PasswordCredentials::class)`;
* when only one of the two properties is set, or the username is empty.

The export does not say whether a repository declares
`credentials(PasswordCredentials::class)`, so a named repository gets
`<name>Username` / `<name>Password` whenever both exist.

Gradle properties override a `settings.xml` server with the same ID, because
they are what Gradle itself sends; `JVMUP_REPO_*` overrides both. Gradle does
not read `settings.xml`, so such a server's login waits (see
[above](#servers-other-tools)).

**Credentials set in the build script** (`credentials { username =
providers.gradleProperty("artifactoryUser").get() }`, or from
`System.getenv`) are found only when jvmup runs Gradle (see [credentials
Gradle and sbt resolved](#credentials-gradle-and-sbt-resolved)). With
`--model` their property names are only in the script, the repository
answers 401, and the error names the variables to set:

```
Error: corp: metadata request returned HTTP 401 (no credentials found; set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD, or the Gradle properties corpUsername and corpPassword)
```

### Credentials Gradle and sbt resolved

When jvmup exports a Gradle or sbt build by running the build tool, the
build tool also reports the repository credentials it resolved, so jvmup
uses the credentials the build itself would send, however the build wires
them. They win over the files jvmup reads itself (sources 1 to 5);
`JVMUP_REPO_*` still wins over them.

The credentials go to a file in jvmup's own temporary directory that only
the user can read, and the directory is removed after the export. They
never appear in `jvmup export`, the model, reports, warnings or the
`-v` output; `jvmup export` asks for them only to mask them in the
build tool's output, and keeps none. `jvmup check --model FILE` has no build tool run behind it,
so it reads the credential files above, as before.

**Gradle** reports the username and password of each Maven repository it
exports: project repositories, `dependencyResolutionManagement`,
`pluginManagement` and `buildscript` repositories, in the main build and in
included builds. That covers credentials set in build scripts and in init
scripts in `~/.gradle/init.d`, from environment variables or providers, and
`credentials(PasswordCredentials::class)` with its properties from any
`gradle.properties`, `-Dorg.gradle.project.*` in `GRADLE_OPTS` or
`ORG_GRADLE_PROJECT_*`. Init scripts and `-P` that you pass on your own
Gradle command line are not seen, since jvmup runs Gradle without them.
jvmup reads what the repositories are configured with and resolves
nothing:

* `credentials(PasswordCredentials::class)` is read only when both
  `<name>Username` and `<name>Password` exist, because Gradle fails a build
  that asked for them otherwise, and only when the repository asked for
  password credentials: a `credentials(HttpHeaderCredentials::class)`
  repository whose name also has those two properties is not asked, since
  Gradle would fail the build for its missing `<name>AuthHeaderName` and
  `<name>AuthHeaderValue` (checked with Gradle 8.5 and 9.9.4). Other lazily
  computed credentials are not read. A credential that fails to compute is
  skipped, with a warning.
* Telling `credentials { }` apart from `credentials(PasswordCredentials::class)`
  needs Gradle internals. They are tested with Gradle 8.5, 8.7, 8.10.1,
  8.14.4, 9.0.0, 9.3.1, 9.6.0 and 9.9.4, and CI runs these tests on the
  oldest supported and the latest, 8.5 and 9.9.4. On a Gradle version where they differ,
  the export warns instead of reading nothing in silence, for example
  `Gradle 9.10 keeps the credentials of repository corp in a way jvmup does
  not know (...), so they were not read`. The warning names the repository
  and a Java class name, never a value. jvmup then uses the credential files
  it reads itself; set `JVMUP_REPO_<ID>_*` if those do not have them.
* HTTP header credentials (`HttpHeaderCredentials`) of a Maven repository
  are reported when it has an `authentication { header(HttpHeaderAuthentication) }`,
  set in the build or taken from the Gradle properties `<name>AuthHeaderName`
  and `<name>AuthHeaderValue` by `credentials(HttpHeaderCredentials)` (read
  only when both exist; an empty `<name>AuthHeaderName` counts). jvmup sends the header as Gradle does: with every
  request to the repository's host and port, through a proxy too, but not
  on a CONNECT, and not to another host or port after a redirect. A header
  without a value goes with an empty one. In the request that answers an
  `http://` proxy's 407, Gradle sends the header twice, and so does jvmup,
  except an `Authorization` header, which goes once (observed with Gradle
  8.5 and 9.9.4 through a logging proxy; through a CONNECT tunnel the proxy
  never sees it). Without
  an `HttpHeaderAuthentication` Gradle sends the header with no request,
  and nothing else in its place, so jvmup sends nothing to that repository
  either, not even its `<name>Username` and `<name>Password` Gradle
  properties; only `JVMUP_REPO_<ID>_*`, and a 401 says why (observed with
  Gradle 8.5 and 9.9.4 through a logging server).
* Gradle fails every request to a repository, before it sends anything,
  when its URL has user information (`https://user:password@host/...`) and
  its `authentication { }` an `HttpHeaderAuthentication` with
  `HttpHeaderCredentials` ("Only HttpClientHttpHeaderCredentials supported
  ... got UsernamePasswordCredentials"), and when its
  `HttpHeaderCredentials` have no name, with an `HttpHeaderAuthentication`
  or without ("Name may not be null"; both observed with Gradle 8.5 and
  9.9.4 through a logging server). `HttpHeaderCredentials` with an empty
  name (`name = ''`, or an empty `<name>AuthHeaderName`) and an
  `HttpHeaderAuthentication` go as the header line `: value`, which HTTP
  does not allow and jvmup cannot send (observed with Gradle 8.5 and
  9.9.4; a server that follows HTTP answers it with 400). jvmup sends
  nothing to such a repository either, and its lookups fail with the
  reason, unless `JVMUP_REPO_<ID>_*` is set. Without an
  `HttpHeaderAuthentication`, an empty name is held and not sent, as any
  other header. For the repositories projects resolve their dependencies
  through, only the projects whose own repository list holds the failing
  one count: another project that declares a repository of the same name
  and URL without the failure is looked up there with its own credentials,
  as Gradle resolves it alone or before the failing one. After the failing
  one, Gradle 9.9.4 fails it too, with no request ("Repository corp is
  disabled due to earlier error"), while Gradle 8.5 still resolves it
  (observed through a logging server). A plugin or buildscript repository's
  failure counts for every repository of its name and URL.
* Gradle refuses a repository's `authentication { }` when it first
  resolves through it, and then fails the whole resolution, before any
  request, also to the repositories listed before it: a scheme without
  credentials ("You cannot configure authentication schemes for this
  repository type if no credentials are provided"), credentials of a kind
  the scheme does not take (a username and password next to an
  `HttpHeaderAuthentication`, `HttpHeaderCredentials` next to a
  `BasicAuthentication`: "Credentials type of ... is not supported by
  authentication scheme ..."), or two schemes of one kind (observed with
  Gradle 8.5 and 9.9.4 through a logging server, also with user
  information in the URL, which fails later). Ivy repositories are
  checked the same way: one with such an `authentication { }` fails the
  resolution, and the Maven repositories next to it are not asked either
  (observed with Gradle 8.5 and 9.9.4, the Ivy repository before, after or
  without a Maven one). jvmup then checks none of
  the library dependencies of a project that resolves through such a
  repository: they are unchecked with the reason, for example `Gradle
  cannot resolve the dependencies of this project through repository
  corp: its authentication { } needs credentials and it has none; give it
  the credentials its authentication { } takes, or remove the
  authentication { }`; `JVMUP_REPO_<ID>_*` does not change that, as
  Gradle would fail all the same. Only the projects whose own repository
  list holds it count: another project that declares a repository of the
  same name and URL without that `authentication { }` resolves through it
  (observed with Gradle 8.5 and 9.9.4), and jvmup looks its dependencies
  up there with that project's credentials. Its
  plugins and buildscript classpath resolve through repositories of their
  own while Gradle configures the build, where such a repository fails the
  export itself. The kind of `credentials(PasswordCredentials)` and
  `credentials(HttpHeaderCredentials)` is read from Gradle internals
  (checked with Gradle 8.5 and 9.9.4), never by asking for the
  credentials; where that fails, nothing is marked.
* When Gradle sends a username and password depends on the repository's
  `authentication { }` (observed with Gradle 8.5 and 9.9.4 through a
  logging server), and jvmup sends them the same way:
  * With a `BasicAuthentication` (`authentication { basic(BasicAuthentication) }`),
    with the first request.
  * Without `authentication { }`, only after a 401 that asks for Basic
    authentication as Apache HttpClient 4.5 reads it, on any realm, to the
    URL that asked on the repository's own scheme, host and port: a 401
    from another port after a redirect gets nothing. Once a 401 was
    answered, the later requests to that repository carry them at once,
    until one is refused, as Gradle shares an HTTP context between the
    requests to a repository with credentials. Gradle keeps it within one
    dependency resolution: the first request of the next configuration it
    resolves waits for a 401 again (observed with Gradle 8.5 and 9.9.4
    through a logging server, two configurations in one build). jvmup has
    no resolutions and keeps it per repository name and URL for all its
    lookups, so a repository sees fewer 401s from jvmup than from Gradle;
    the credentials sent, and whether a lookup succeeds, are the same. A 401
    without a challenge goes unanswered, and one that asks for Digest
    authentication, which Gradle answers, is not answered by jvmup either:
    the lookup fails, and says so. Gradle answers a 401 with both a Basic
    and a Digest challenge, in either order, with Digest, and falls back to
    Basic only when it cannot answer the Digest one (one without a
    `nonce`), so jvmup sends nothing to the first and Basic to the second.
    `<name>Username` and `<name>Password` that jvmup reads from the Gradle
    properties itself (when the export did not report the repository's
    credentials, as for `jvmup check --model`) wait for such a 401 too.
  * With a `DigestAuthentication` and no `BasicAuthentication`, only as
    Digest authentication, which jvmup cannot send: nothing goes, and a
    401 says to add `basic(BasicAuthentication)` or to set
    `JVMUP_REPO_<ID>_*`; either variable alone keeps the build's other
    value.

  The user and password in a repository URL follow the same rule: with
  the first request next to a `BasicAuthentication`, else after a 401 that
  asks for Basic authentication, also next to a `DigestAuthentication`
  alone; without credentials of the repository's own, Gradle waits for a
  401 at each request. `JVMUP_REPO_<ID>_*` goes with the first request.
* AWS credentials are not reported; use `JVMUP_REPO_<ID>_*` for such
  repositories. Their values (the AWS secret key and session token), set
  in the build or taken from the Gradle properties `<name>SecretKey` and
  `<name>SessionToken` by `credentials(AwsCredentials)`, the values of HTTP
  header credentials, and the passwords of Ivy repositories (with the
  Basic authentication of their user, also when
  `credentials(PasswordCredentials)` takes both from `<name>Username` and
  `<name>Password`) and of Maven repositories with an
  `HttpHeaderAuthentication`, are written to
  a file of their own and masked in Gradle's output (checked with Gradle
  8.5 and 9.9.4).
* Credentials are matched by repository name. Gradle names unnamed
  repositories `maven`, `maven2` and so on in each project, so when
  repositories with the same name get different credentials (or some get
  none), each credential is matched by the repository's name and URL
  instead (a declaration with user information in its URL and one without
  are two), never by its host alone: Gradle sends a repository's credentials
  to that repository only, and another repository on that host may use
  another port. When declarations with the same name and URL get different
  credentials, none is used, and the export warns, naming the repository:
  give it a name of its own.
  A `buildscript` classpath whose repositories have the same URLs and
  filters as the plugin repositories is looked up in those, with the
  `buildscript` repositories' credentials.

**sbt** reports `allCredentials` (sbt 1.3 and later), which is what sbt's
own `update` sends: the `credentials` of `ThisBuild`, the root project and
each project, including entries added in build code, `Credentials(file)`
files (a missing or unreadable file is skipped, with sbt's own warning),
`SBT_CREDENTIALS`, global settings in `~/.sbt/<version>/` and the
meta-build's (`project/*.sbt`), one per host and realm, as sbt keeps
them (the same user and password for two realms are two entries). sbt's
coursier takes them as coursier takes its own entries, and so does jvmup:
they are matched by host, over HTTP too, and held back: the first request
goes without them, and they are sent when the repository answers with a
4xx that may ask for them; with a realm, only when that answer is a Basic
challenge for exactly that realm. sbt before 1.13.2 and sbt 2 before
2.0.10 (coursier before 2.1.26) also send them after a 408 or 429; sbt
1.13.2 and later 1.x and sbt 2.0.10 and later retry those without them
(checked against a local server with sbt 1.11.7, 1.13.1, 1.13.2 and
2.1.3, which sent them over HTTP as well). sbt before 1.13.2 and sbt 2 before 2.0.10 (coursier before
2.1.26) send one more request without them when a 4xx names a realm the
lookup had not seen: before the entry for that realm, and before giving
up when there is none; jvmup does the same (observed with sbt 1.13.1 and
2.0.9 against a local server; 1.13.2 and 2.1.0 do not). The entry is picked for each request, by the URL that asks
and its realm: the host's entry without a realm when it has one, else the
one for the realm of the challenge, and after a redirect the entry of the
new host (see [redirects](#redirects); checked with sbt 1.11.7 and 2.1.3
against a local server: a host with entries for realms `R1` and `R2` that
asks for `R2` gets the `R2` one). An entry whose host has a port
(`Credentials(realm, "repo.example:8443", user, password)`) goes only
with sbt 1.13.2 and later and sbt 2.1.1 and later, whose coursier matches
the host and port: sbt before 1.13.2 and sbt 2 before 2.1.1 compare the
entry's host, as written and in the same case, with the URL's host, on
any port, so `repo.example:8443` never matches and `repo.example` matches
every port. jvmup follows the sbt version, for the same entry in an
[sbt credentials file](#2-sbt-credentials-files) too, and a 401 says why
the entry was not sent (observed with sbt 1.13.1, 1.13.2, 2.1.0 and 2.1.1 against a
local server; the coursier versions from the bytecode of their
`DirectCredentials`). sbt's coursier and Ivy compare the host in the same
case, and the export keeps it: an entry for `Repo.Example` does not go to
`repo.example`, nor one in a credentials file of `~/.sbt`, and a 401 says
why (observed with sbt 1.13.1 and 1.13.2). The coursier of sbt before
1.13.2 and of sbt 2 before 2.1.1 also sends an entry only to a URL whose
scheme is written `http` or `https`, in lower case: a resolver declared
`HTTP://repo.example/` gets none, and jvmup does the same, for the
entries of sbt's credentials files too when the model has none of the
build's (Ivy takes them), and says so in
the 401 (observed with sbt 1.9.9, which sends none there, and 1.13.2, which
does). sbt also
reports whether each project resolves with Ivy (`useCoursier := false`);
the credentials for that project's repositories go as Ivy sends them (see
[Non-ASCII characters on the wire](#non-ascii-characters-on-the-wire)):
only after a 401, through the JDK, with the entry for the host that asks
and exactly the realm of its challenge, else the host's entry without a
realm (sbt's Ivy falls back to it); an entry for a realm answers no
challenge without one, and an entry whose host has a port matches no
host, as the JDK names the host without it (checked with sbt 1.11.7 and
1.13.2 against a local server).
The plugins follow the meta-build's own `useCoursier`: a
`useCoursier := false` in `build.sbt` does not reach `project/`, so sbt
resolves the plugins with coursier unless `project/*.sbt` sets it too
(observed with sbt 1.11.7).

### Credentials Mill resolves

Mill shows nobody a module's `repositoriesTask`, the list it resolves
with: `mill show` reads only named tasks. So jvmup loads a small plugin of
its own into the build for one run (`mill --no-daemon --import
mvn:jvmup:jvmup-mill:... jvmup.MillRepositories/write`). The plugin
evaluates `repositoriesTask` of every module and writes the repositories,
with the coursier `Authentication` of each, to a file that jvmup creates
in its temporary folder, readable only by you (mode 0600), and deletes.
Your build files are not changed.

* **What it covers.** Repositories added in code by overriding
  `repositoriesTask`, for example a coursier `MavenRepository` with an
  `Authentication`; the user and password, or the HTTP headers, of that
  `Authentication`; credentials written into a repository URL in
  `repositories` (`https://user:pass@host/path`; coursier keeps them as
  written, without percent-decoding); and coursier's default repositories
  (`COURSIER_REPOSITORIES`, the `coursier.repositories` Java property or a
  scala-cli `config.json`).
* **The meta-build.** Build plugins (`//| mvnDeps:`) are looked up where
  Mill resolves them: the meta-build's `repositories` (the
  `//| repositories:` header, read with `mill --meta-level 1`) followed by
  coursier's defaults, as the plugin reads them. Mill 1.0.x cannot show
  header values at `--meta-level 1`, so there jvmup reads the `//|` header
  of `build.mill` itself, with `$NAME` and `${NAME}` put in as Mill 1.0.x
  does (environment variables, and Mill's `PWD`, `PWD_URI`,
  `MILL_VERSION` and `MILL_BIN_PLATFORM`; `WORKSPACE` only from the
  environment), each value as Java's `appendReplacement` makes it (`\x`
  gives `x`, `$1` a group of the match). A value Mill would fail on (an
  unset variable, a `$` that names no group), or one that names
  `MILL_VERSION` when the version of the Mill that runs is unknown, leaves
  the header unread. A `mill-build/build.mill` that overrides `repositoriesTask`
  keeps its `repositories` and Maven Central, with a warning.
* **Mill itself and scalafmt.** Mill resolves its own jars and the
  scalafmt of `.scalafmt.conf` from coursier's defaults alone, never from
  the meta-build's `repositories` (checked against local servers with
  Mill 1.0.0 and 1.4.1). So `mill-dist` and scalafmt are in a module of
  their own, `mill`, with the defaults the plugin reads (a module that
  adds no repositories). When the plugin cannot read them, the module
  keeps Maven Central and is marked incomplete.
* **Repository types.** Maven repositories over HTTP(S) and `file:` are
  searched. An Ivy repository is searched when the folder coursier lists
  for a module's revisions (its metadata pattern up to `[revision]`) is
  `<root>/[organisation]/[module]/`, whatever the pattern says after
  `[revision]`, or `<root>/[orgPath]/[module]/` (the group's dots as
  slashes), whose revision folders jvmup lists without asking for
  `maven-metadata.xml` or POMs, as coursier does. Other Ivy patterns, URL schemes jvmup cannot fetch
  (`s3://`, `gs://`) and other repository classes are skipped with a
  warning that names them and the modules that use them. A dependency
  that the searched repositories lack is then **unchecked**, with the
  reason, not missing: it may be in the skipped one. Local Ivy
  repositories (`ivy2Local`) are left out, as for sbt.
* **Realm and optional.** A coursier `Authentication` with a `realmOpt`
  or `optional = true` is held back, as coursier does: the first request
  goes without it, and it is sent when the repository answers with a 4xx
  other than 408 and 429; with a realm, only when that answer is a Basic
  challenge for exactly that realm. (When the realm differs, coursier
  asks once more, again without them, and keeps that answer; so does
  jvmup.) Mill 1.0.0 and 1.4.1 send them the
  same way (checked against a local server), except that Mill before
  1.3.0 (coursier before 2.1.26) also sends an optional one after a 408
  or 429; so does jvmup for those versions, and for every tool whose
  coursier is older than 2.1.26 (checked with Mill 1.0.0, 1.0.5, 1.1.0,
  1.3.1 and 1.4.1, sbt 1.11.7 and 2.1.3 and scala-cli 1.19.0; the
  coursier milestones in sbt 2.0 and scala-cli 1.11 to 1.17 from source). The version is that of the Mill that
  runs: with the project's `./mill` or `mill.bat`, `MILL_VERSION` when it
  is set (the script takes it over the pin), else the one the build pins,
  else the one `mill --version` reports; with a `mill` on `PATH` or
  `--command`, the one that command's `--version` reports, else the pin,
  since Homebrew's launcher runs its own version whatever the build pins
  (the same version decides whether jvmup supports the Mill). When none
  is known, jvmup sends them as Mill 1.3.0 and later do. The `mill-dist`
  row always shows the pinned version.
* **Redirects.** As coursier does, a redirect drops the credentials of an
  `Authentication`, to the same host too, unless it has
  `passOnRedirect = true` and the new location is `https://`, or
  `http://` with `httpsOnly = false`; then the user, password and headers
  all go along. Credentials written into a repository URL are never
  passed on. Mill 1.0.0, 1.0.5, 1.1.0 and 1.4.1 behave the same way
  (checked against a local server).
* **How credentials are used.** They are matched by the repository's ID
  (its host, see above) and win over sources 1 to 5; `JVMUP_REPO_*` still
  wins over them. `jvmup export` asks for them only to mask them in Mill's
  output, and keeps none; they never appear in the model, the report or
  messages. jvmup sends them to every
  repository with that ID, so they are used only when every repository on
  that host carries the same ones. Otherwise none are used, and the export
  warns: set `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD` for that host.
* **How the plugin is loaded.** `--import` resolves from the meta-build's
  repositories, so jvmup puts a temporary repository holding the plugin in
  front of `COURSIER_REPOSITORIES` (your own value, or coursier's defaults
  `ivy2Local|central`) for that run. The plugin takes it out of each
  module's list again and puts back the default repositories coursier would
  have used without it: through coursier's `CoursierEnv` on Mill 1.0.6 and
  later, and through coursier's `Resolve`, as Mill 1.0.0 to 1.0.5 read
  them (with mirrors and a scala-cli `config.json` applied), on those. A
  list where that cannot be done (a `repositoriesTask` that changes the
  defaults themselves) keeps the module's `repositories` task, with a
  warning; dependencies missing from it are unchecked, not missing.
  A scala-cli `config.json` with `repositories.default` does not stop
  the plugin on Mill 1.0.1 and later, which read `COURSIER_REPOSITORIES`
  first (checked with 1.0.1, 1.0.5 and 1.4.1). Mill 1.0.0 cannot load any
  build with such a file: its coursier (2.1.25-M13) replaces every
  repository list with those repositories, Mill's own internal one too,
  so even `mill resolve __` fails (`mill-internal::0+mill-internal`
  not found), and so does jvmup. Upgrade Mill, or unset
  `repositories.default` (or point `SCALA_CLI_CONFIG` at another file)
  for that build.
* **Side effects.** Mill runs without its daemon for that run, as for
  every Mill command jvmup runs, so jvmup leaves no Mill process behind
  and a daemon you run keeps its loaded build. The run writes the meta-build's
  and the evaluated tasks' entries in `out/`, and the plugin's own
  `out/jvmup.MillRepositories/` (no credentials are stored there); your
  next Mill run re-evaluates those few tasks, which took under a second in
  our tests. Each export starts Mill once more, which takes a few seconds.
* **When the plugin cannot run** (no network to resolve Mill's own
  meta-build, a Mill release that breaks it), each module's `repositories`
  task is used instead, with a warning. Repositories added in
  `repositoriesTask` are then not searched, and a second warning names the
  build files (`*.mill`, and `.scala` files under `mill-build/`) that
  define it, even in a comment. A dependency the searched repositories
  lack is unchecked ("missing from declared repositories; jvmup could not
  read the repositories Mill resolves with (repositoriesTask)"), not missing. List such
  repositories in `repositories`, with the credentials in the URL or in
  `JVMUP_REPO_<ID>_*`.

Checked with Mill 1.4.1 and 1.0.0 against local servers that require a
password, a header, a realm challenge or any 401, and a local Ivy server;
the plugin also runs on Mill 1.0.5, 1.0.6 and 1.3.1.

### Credentials in build files

For the build tools jvmup reads without running them, it uses the
credentials their own configuration gives a repository, as the tool would.
They are used for lookups only: like all credentials, they never appear in
`jvmup export`, the report or messages, and `--model` does not have them.
Each goes only to its repository, on that repository's host.

Java `.properties` files are read as `java.util.Properties` reads them:
`\uXXXX` escapes are decoded (a surrogate pair is one character), and a
credential keeps its trailing spaces. Versions, URLs and paths lose theirs.
A malformed `\u` escape, which Java rejects, is kept as written.

Each file is also decoded as its tool decodes it, so a non-ASCII byte in a
credential gives the same characters:

| File | Tool reads it as |
|---|---|
| `gradle.properties`, `gradle-wrapper.properties` | ISO-8859-1 (Gradle loads them from an `InputStream`) |
| `jeka.properties`, JeKa's `global.properties` | ISO-8859-1 |
| sbt credentials files, `project/build.properties` | ISO-8859-1 |
| coursier `mirror.properties` | ISO-8859-1 |
| Ant `<property file>`, Ivy `<properties file>` | ISO-8859-1 |
| `.mvn/wrapper/maven-wrapper.properties` | ISO-8859-1 |
| coursier `credentials.properties` | the platform charset: UTF-8 on Java 18 and later |
| bld `local.properties`, `bld.properties`, `bld-wrapper.properties`, `RIFE2_PROPERTIES_FILE` | the platform charset: UTF-8 on Java 18 and later |
| Amper credentials files | UTF-8 |

In ISO-8859-1 every byte is one character: the UTF-8 bytes of `é` are read
as `Ã©`, as the tool reads them. In UTF-8 a byte that is not valid UTF-8
becomes U+FFFD, as in Java. A `\uXXXX` escape gives the same character
under either. How the character then goes over the wire is the tool's
own, and jvmup sends it the same way: see
[Non-ASCII characters on the wire](#non-ascii-characters-on-the-wire).

* **Leiningen.** As Leiningen's `add-repo-auth` does, for every
  repository that is searched (the defaults, `:repositories`,
  `:plugin-repositories`, their profile versions, and `:mirrors`):
  * The `:repository-auth` map of the `:auth` profile in your user profiles
    (`profiles.clj` in Leiningen's home, or `profiles.d/auth.clj`) is
    merged over the repository's own map, so its values win. Leiningen's
    home is `LEIN_HOME`, else `~/.lein`, else
    `$XDG_CONFIG_HOME/leiningen` (`~/.config/leiningen`) when only that
    exists. `LEIN_NO_USER_PROFILES` turns the profiles off.
  * `:username` and `:password` are then resolved. A value is a string,
    `:env` (the variable `LEIN_USERNAME` or `LEIN_PASSWORD`), `:env/name`
    (the variable `NAME`, upper-cased, dashes kept), `:gpg`, or a vector of
    these, the first that resolves.
  * `:gpg`, and `:creds :gpg` for the values the map does not give, read
    `credentials.clj.gpg` in Leiningen's home. jvmup decrypts it once, only
    when a repository asks for it, with `gpg --quiet --batch --decrypt`
    (`LEIN_GPG` names another program; `GNUPGHOME` is passed on). gpg gets
    no terminal and 10 seconds, so the key must need no passphrase or be
    unlocked in `gpg-agent`, as Leiningen also requires.
  * In both maps a key is the repository's URL, as written, or a
    `#"regex"` that finds a match in it. The URL wins over a regex, and the
    first matching regex wins. A regex Go cannot read (lookaround,
    possessive quantifiers) is skipped with a warning.

  When a username, or a password that is given, cannot be resolved,
  nothing is sent and a warning names the repository and why: the
  variable, or that gpg is missing, failed or timed out (never its
  output). `:mirrors` are applied as Leiningen applies them: a mirror
  keyed by a repository ID or a `#"regex"` takes the place of every
  repository it matches, under its `:name`, with its own credentials.
  The username and password wait for a 401 that asks for Basic
  authentication, as Leiningen sends them (see
  [userinfo in repository URLs](#userinfo-in-repository-urls)).
* **Ivy.** `<credentials host="…" realm="…" username="…" passwd="…"/>`
  in `ivysettings.xml` (Ant) or Groovy Grape's `grapeConfig.xml` and the
  files they include, with `${…}` properties expanded. Ivy keeps one entry
  per realm and host, the last, and sends none with the first request: it
  waits for the repository's 401 and sends the entry for that host whose
  `realm` is exactly the one the `WWW-Authenticate: Basic` challenge
  names (in the same case), or the entry without a realm when the
  challenge has none. With several challenges (`Basic realm=public,
  Bearer realm="private"`), the realm is the Basic challenge's. After a
  redirect, the host is the one that answered with the 401, and the
  credentials go there, also when the repository that redirected has no
  entry (over the JDK; HttpClient authenticates only to a host that has
  one). Over the JDK the answer goes with that request only: after a
  redirect, also to the same host and folder, no credentials go until the
  new location answers with a 401 of its own, which is answered again and
  costs one more step of the redirect budget below; HttpClient keeps
  sending them to the host it authenticated (observed with Ant 1.10.15,
  Ivy 2.5.3 and HttpClient 4.5.14). Over the JDK, Ivy follows only a 300 to 307 redirect, and only to
  the same scheme (`HttpURLConnection.followRedirect`), so jvmup stops at
  a 308 or another scheme too; so does sbt's Ivy (`useCoursier := false`,
  observed with sbt 1.11.7: a 302 was followed, a 308 was not). A
  `300 Multiple Choices` with a `Location` is followed as a 302 there, and
  by jvmup too (observed with Ant 1.10.15 and Ivy 2.5.3 on JDK 21, also
  for a relative `Location`); over HttpClient it is not. Over the JDK, the
  20th redirect of a chain fails, or the `http.maxRedirects`th when the
  tool's JVM sets that property where jvmup sees it (`JAVA_TOOL_OPTIONS`,
  `JDK_JAVA_OPTIONS` and `ANT_OPTS` for Ant, `ANT_OPTS` winning;
  `JDK_JAVA_OPTIONS` and `JAVA_OPTS` for Groovy Grape; sbt's JVM
  as the export reads it); jvmup stops there too. Over HttpClient, Ivy
  follows 50. The table under [redirects](#redirects) has the limits of
  the other tools. Over the JDK, each 401 it
  answers counts as one more redirect in the same budget: when it would be
  the last, the 401 stays the answer and no credentials go (observed with
  JDK 21 and `-Dhttp.maxRedirects=3`: a redirect and a 401 send them, two
  redirects and a 401 do not). The limit and the 305 below hold for Ant,
  sbt's Ivy and Groovy Grape alike (observed with Ant 1.10.15 and Ivy
  2.5.3, sbt 1.11.7 with `useCoursier := false`, and Groovy 6.0.1 with Ivy
  2.6.0). A `305 Use Proxy` is answered as the
  JDK answers it, and counts as a redirect: the same request goes once
  more, to the host and port of its `Location` (80 or 443 without one; a
  relative `Location` names the repository), over http with the request
  line it had before (the path, or the whole URL when a configured HTTP
  proxy got that), over https through a `CONNECT` tunnel, and without the
  credentials Ivy answered a challenge with, the proxy's credentials or
  the repository's own headers; the redirect after it goes as any request
  does. A `Location`
  on another scheme, or none, leaves the 305 as the answer (observed with
  JDK 21 and 25, and with Ant 1.10.15 and Ivy 2.5.3). When the
  repository offers Digest as well as Basic, the JDK answers with Digest,
  so nothing. HttpClient reads only the challenge that starts each
  `WWW-Authenticate` field, the last field of a scheme winning, so a
  Basic challenge after Digest in the same field is not offered to it; it
  answers with Digest when it has an entry for the Digest challenge's
  realm and can answer that challenge (a `realm` and a `nonce`, a `qop`,
  if any, that lists `auth`, and an algorithm Java has), with Basic
  otherwise, and with nothing when the Digest field has no parameters
  (`AuthenticationStrategyImpl`, `DigestScheme` and `HttpAuthenticator`
  in HttpClient 4.5). jvmup, which cannot send Digest, then sends nothing
  and says so. Over the JDK, Ivy reads the challenges as
  `HttpURLConnection` does, not as RFC 9110 writes them: of each scheme it
  keeps the last challenge, across `WWW-Authenticate` headers and within
  one, so after `Basic realm="R1"` and `Basic realm="R2"` it sends the
  entry for `R2`, in the charset that challenge asks for; it answers
  Digest, else NTLM, before Basic, unless `-Dhttp.auth.preference` names
  another scheme that is offered (see [proxy credentials](#proxies));
  a parameter given twice counts once,
  the first (`realm="public", REALM="private"` is `public`); a quoted
  string without its end runs to the end of the header; and a header
  without a scheme (`realm="x"`) fails the request, so nothing is sent
  (observed with Groovy 6.0.1 and with JDK 21 and 25 through a logging
  repository). jvmup reads them the same way. Over HttpClient, Ivy reads
  the challenge that starts each `WWW-Authenticate` header, up to its first
  white space, and the rest of the header as its parameters, however it
  is written: a quoted string without its end runs to the end of the
  header, of a parameter given twice the last one counts, and a value runs
  to the next comma or semicolon outside quotes (`realm="p" realm="q"` is
  the realm `p realm=q`). jvmup reads them the same way (observed with Ivy
  2.6.0 and HttpClient 4.5.14), with one exception it cannot avoid: a
  quoted realm without its end at the end of the header keeps any white
  space after it in HttpClient (`Basic realm="corp ` asks for the entry for
  `corp `), but Go's HTTP client drops white space at the end of every
  header before jvmup sees it, so jvmup sends the entry for `corp`. Over
  the JDK, and with the end quote, there is no difference: the JDK trims
  the header, and HttpClient trims an unquoted value. Either way, Java reads each byte of the
  header as one ISO-8859-1 character, so a realm sent as the UTF-8 bytes
  of `é` asks for the entry for `Ã©`, and a realm that is empty or only
  white space (`realm=""`, `realm=" "`) asks for the entry without a
  realm, as does an entry whose `realm` is only white space (observed with
  Ivy 2.6.0 on JDK 21 and 25, also over HttpClient; sbt's Ivy keys its
  entries the same way). The entries of a host answer it on any port.
  Ivy looks the host up case-sensitively, as each entry writes it: over the
  JDK the host as the repository's URL (or the redirect that asked) writes
  it, so an entry for `repo.example.com` does not answer
  `https://Repo.Example.com/`; over HttpClient only a repository whose URL
  writes the host as an entry does is authenticated at all, and then with
  the entry for that host in lower case, so an entry whose host has an
  upper-case letter never answers there (observed with Ivy 2.6.0 over the
  JDK and HttpClient 4.5.14; sbt's Ivy keys its entries the same way).
  jvmup does the same, and a 401 names the entries it skipped for their
  case. When no entry matches, nothing
  is sent and the 401 says why: `(credentials from ivysettings.xml
  credentials for host repo.example.com and realm "Nexus" not sent: Ivy
  sends an entry only for exactly the realm of the challenge; the entries
  for this host are for "Nexus" and the repository asked for realm
  "Sonatype Nexus Repository Manager")`. A 403, or a challenge for another
  scheme, gets no credentials. `JVMUP_REPO_<ID>_*` for the repository is
  sent as before; credentials matched by host from other tools
  (`~/.sbt/.credentials`, `SBT_CREDENTIALS`, coursier's credentials,
  `settings.xml` servers) are not sent to the repositories Ant's Ivy and
  Grape read, which use only their own `<credentials>`. An entry with a
  property jvmup cannot resolve is skipped with a warning. The user and
  password go as ISO-8859-1, or UTF-8 when the challenge asks for it, as
  Ivy does through the JDK (observed with Ant 1.10.18, Ivy 2.6.0 and 2.5.3,
  and Groovy 6.0.1).

  In Ant, Ivy 2.5 and later use Apache HttpClient instead when HttpClient 4
  can be loaded by the class loader that loads Ivy. It then sends the user
  and password as US-ASCII, every non-ASCII character as `?`, whatever the
  challenge asks for (observed with Ant 1.10.18, Ivy 2.6.0 and 2.5.3,
  HttpClient 4.5.14). jvmup looks for it where Ant looks, in the order of
  Ant's launcher (`Launcher.getJarArray` in Ant 1.10.15), the first Ivy
  winning: `CLASSPATH` (unless `ANT_ARGS` has `-noclasspath`), each `-lib`
  in `ANT_ARGS`, `~/.ant/lib` (unless `-nouserlib`), then `$ANT_HOME/lib`
  (`ANT_HOME`, else the folder of the `ant` on `PATH`), `ANT_ARGS`,
  `ANT_HOME` and `CLASSPATH` as Ant's rc files leave them (see `ANT_OPTS`
  under proxies below); a folder in `-lib`
  stands for the jars in it, a folder in `CLASSPATH` only for itself, as
  Ant's launcher reads them. When Ivy is in none of them, the
  `classpath`, `classpathref` or nested `<classpath>` of the
  `<taskdef>` or `<typedef>` in `build.xml` and its imports that defines
  Ivy's resolve task is read too. Definitions run as Ant runs them:
  those outside targets first (also in a top-level `<sequential>`), then
  those in targets as Ant runs the targets: each target's `depends`
  first, left to right and depth first, and only targets that run, those
  the default target runs when it runs a target that uses an Ivy task,
  else those of the first target that uses an Ivy task and runs, up to the first
  Ivy task, skipping a target whose `if` or `unless` does not hold with
  the properties set outside targets and in the targets that ran before
  it, in the order they ran, the first that sets one winning (an imported target that the main file overrides is not run; an
  included file's targets carry its prefix, nested includes both,
  `outer.inner.name`). An Ivy task outside targets runs as Ant reads the
  files, before any target, at its place among the other tasks outside
  targets (an imported file's run at its `<import>`): a definition after
  it comes too late. A definition outside targets sees only the
  properties set before it outside targets, for its attributes and for
  `ant.reuse.loader`. A task name is Ivy's only once a definition that
  registers it has run: a `<resources>` before Ivy's antlib in the default
  namespace is Ant's own. Of the definitions that run before the first Ivy
  task, the last that registers that task (by its name and namespace: an
  antlib's tasks in its `uri`, a `classname`'s under its `name`) counts,
  since it replaces the tasks an earlier one defined; one in a target that
  does not run counts for nothing. Each definition has a class loader of
  its own unless they share a `loaderref`; a shared loader is made by the
  first definition that runs with it, also a `<typedef>`, `<componentdef>`
  or `<scriptdef>` of another library, and keeps that definition's class
  path for every later one, so jvmup reads that first definition's, with
  the properties set when it runs; a `<javaresource loaderref>` never
  makes one, since Ant fails when the loader does not exist yet; with the
  property `ant.reuse.loader` set, to any value, in the build, with `-D`
  in `ANT_ARGS` or in the JVM's options (`ANT_OPTS`, `JAVA_TOOL_OPTIONS`,
  `JDK_JAVA_OPTIONS`, `_JAVA_OPTIONS`; Ant makes system properties properties of the
  build, and `-D` in `ANT_ARGS` wins over every other) a `classpathref` shares the loader
  `ant.loader.<path id>`, which a `<script>`, `<scriptcondition>`,
  `<scriptselector>`, `<scriptmapper>` or `<scriptfilter>` with a
  `classpathref`, and XSLT's `<factory><attribute
  classloaderforpath="id">`, also make when they run, also outside
  targets (in a `<condition>`, say), but not in a `<macrodef>`. A definition with
  the same `loaderref` in a target Ant does not run by default, whose
  class path would give Ivy the other client, gets a warning: run by name
  first (`ant other …`), it makes the loader. jvmup runs that target as
  Ant would, its `depends` first, then the default ones, with the loader
  keys and `ant.reuse.loader` that the properties set in that run give
  (also a `loaderref="${name}"` its `depends` set), also for a target
  whose `depends` run the definition that makes the loader, and warns only
  when the client changes: not when the loader is made outside targets or
  by the target's `depends` with the same client, nor when the target's
  `if` or `unless` does not hold. When the
  definition that makes the loader has no Ivy on its class path and Ant's
  own class path has none either, nor a jar's manifest `Class-Path`, Ant
  cannot define the Ivy tasks ("failed to create task or type") and jvmup
  warns; observed with
  Ant 1.10.15, Ivy 2.5.3 and HttpClient 4.5.14; paths, `<pathelement>` and
  `<fileset>`s with their includes and excludes, in Ant's pattern syntax,
  with properties expanded and nested patterns counted only when their
  `if` and `unless` hold), relative
  to the project's `basedir` also in an imported file, `${basedir}`
  included, and split as Ant splits paths (at `;` and `:`,
  keeping a Windows drive letter), since Ant loads Ivy
  and HttpClient from there; HttpClient found only there does not count
  when Ivy comes from Ant's own class path, because Ant's class loaders ask
  their parent first. jvmup cannot see `-lib` given on the command line,
  a `<path>` built by a task (`<ivy:cachepath>`), or jars a build
  downloads before it defines Ivy; with HttpClient only there, jvmup
  sends as the JDK does, and a password with a non-ASCII character can
  work in jvmup and fail in the build. Groovy Grape uses the JDK whatever
  is on Groovy's class path (observed with HttpClient 4.5.14 in
  `~/.groovy/lib` and in Groovy's own `lib`).
* **scala-cli.** The user and password written into a `//> using
  repository` URL (`https://user:pass@host/m2`), sent as written, percent
  escapes kept, as scala-cli 1.19.0 sends them; the URL in the model has
  no userinfo.
* **Bazel.** In rules_jvm_external repositories
  (`maven_install(repositories = [...])` or the `maven.install` tag):
  * user information in the URL, `"https://user:pass@host/path"`, sent
    as written, percent escapes kept, as coursier sends it (observed with
    rules_jvm_external 6.7 on Bazel 7.7.3 and 8.9.0). The URL in the
    model has it removed.
  * `{"repo_url": "...", "credentials": {"user": "...", "password": "..."}}`
    and `maven.repository(url, user = ..., password = ...)` (the
    `specs.bzl` helper of rules_jvm_external before 7.0). Both values must
    be given, as rules_jvm_external requires. Credentials in the URL win,
    as they do for coursier.

  A value jvmup cannot evaluate is skipped with a warning. Two installs
  that send one repository different credentials (in the URL, in the
  spec, or none at all) each send their own; jvmup looks the repository
  up once, so it sends none, with a warning. The pin of the maven and gradle resolvers stops at a repository
  with `credentials` (rules_jvm_external 6.1 and later), so that install's
  dependencies are unchecked with that reason. See also
  [~/.netrc](#1-netrc-bazel).
* **Amper.** A repository's `credentials` block in `module.yaml` or a
  module template: `file` (a Java `.properties` file; a relative path is
  relative to the YAML file, `//` to the project root), `usernameKey` and
  `passwordKey`. A later entry with the same `id` replaces them, and
  `resolve: false` sends nothing. A file that cannot be read or a missing
  key gives a warning naming the file or key.
* **JeKa.** `jeka.repos.download.username` and `.password` for every URL
  listed in `jeka.repos.download`, and `jeka.repos.<name>.username` and
  `.password` for a repository named there and defined as
  `jeka.repos.<name>=<url>`. A username or a password alone is sent too,
  as JeKa sends Basic authentication unless both are blank. For repository
  settings jvmup reads JeKa's sources, highest first:
  * Java system properties: `-D` options in `_JAVA_OPTIONS` (which the
    JVM reads after its command line), `JEKA_OPTS` (which the `jeka`
    launcher passes to Java as one argument), `JDK_JAVA_OPTIONS` and
    `JAVA_TOOL_OPTIONS`, in that order, and over them the `-Dname=value`
    options of the `jeka.cmd._append*` properties, which JeKa appends to
    its command line. jvmup cannot see `-D` options typed on the `jeka`
    command line. Put them in `JEKA_OPTS` or `jeka.cmd._append` instead,
    which both read, or write the properties into `jeka.properties`,
    `global.properties` or the environment (`JEKA_REPOS_CORP_PASSWORD`).
    Avoid `JAVA_TOOL_OPTIONS` for secrets: every JVM prints it. (JeKa sets
    command-line `-D` options after it reads the repositories of
    `jeka.classpath`, so there they apply only to the project's
    dependencies; jvmup uses them for both.)
  * environment variables, each under its own name and lower-cased with
    `_` as `.` (`JEKA_REPOS_CORP_USERNAME` sets `jeka.repos.corp.username`);
  * the project's and parent folders' `jeka.properties`;
  * `$JEKA_USER_HOME/global.properties` (default `~/.jeka`).

  The `jekaGithub` alias gets the `GITHUB_TOKEN` variable when it is not
  blank (user `GITHUB_TOKEN`), else `jeka.repos.jekaGithub.username` and
  `.password`. The `mavenCentral` alias takes no credentials, in JeKa
  either.

  Headers are sent as JeKa 0.11.79 sends them: `jeka.repos.download.headers.<Name>`
  to every URL listed in `jeka.repos.download`, and
  `jeka.repos.<name>.headers.<Name>` to that named repository (and to
  `jekaGithub`; JeKa does this since 0.11.77), from the same sources. A header from an environment
  variable has JeKa's lower-cased name with `_` as `.`
  (`JEKA_REPOS_CORP_HEADERS_TOKEN` sends `token`, which jvmup writes as
  `Token` over HTTP/1.1). Basic authentication
  replaces an `Authorization` header: JeKa drops the header of a URL
  repository and sends it Basic authentication twice, as two identical
  `Authorization` lines, and sends a named repository both, Basic first.
  A header whose value uses an undefined property, or that is not a valid
  HTTP header, is skipped with a warning naming its key. jvmup sends the
  same `Authorization` lines as JeKa does. Header values are sent as JeKa's
  HTTP client sends them (see
  [Non-ASCII characters on the wire](#non-ascii-characters-on-the-wire)).

  `jeka.repos.<name>.realm` changes nothing: JeKa 0.11.73 and later send
  the credentials with the first request, whatever the realm, and so does
  jvmup. JeKa 0.11.72 and earlier (the Ivy engine) sent a named
  repository's credentials only after a challenge for that realm; jvmup
  does not follow that.
* **bld.** For a repository the build names (`repository("corp")`), its URL
  `bld.repo.<name>` and `bld.repo.<name>.username` and `.password`, from
  the sources the build's `properties()` has, highest first:
  * Java system properties: the `-D` options of `_JAVA_OPTIONS` (which
    the JVM reads after its command line), of `bld.javaOptions` in
    `lib/bld/bld-wrapper.properties`, `JDK_JAVA_OPTIONS` and
    `JAVA_TOOL_OPTIONS`. jvmup cannot see the `./bld` command line, whose
    `-D` options the wrapper passes to the build's JVM. Put them in
    `bld.javaOptions` (both read it), or write the properties into
    `local.properties` or `~/.bld/bld.properties`.
  * the project's `local.properties`;
  * `~/.bld/bld.properties` (or `~/.rife2/bld.properties`);
  * the file `RIFE2_PROPERTIES_FILE` names;
  * environment variables of the same name.

  They are sent only when both are set. The build does not read
  `bld-wrapper.properties` itself; only the wrapper does, first, for the
  repositories of `bld.repositories`, which it uses to fetch extensions.
  Credentials written in a build class are read too:
  `repository(location, user, password)`, `new Repository(location, user,
  password)` and `.withCredentials(user, password)` after any repository.
  A value is a string literal, a variable holding one, or `property("key")`
  (with an optional default), looked up as above. Anything else is skipped
  with a warning that names the repository, never the value.
* **bleep.** The `authentications` of bleep's user `config.yaml`
  (`~/.config/bleep` or `$XDG_CONFIG_HOME/bleep` on Linux,
  `~/Library/Application Support/build.bleep` on macOS,
  `%APPDATA%\bleep\config` on Windows) go to the resolver whose `uri` in
  `bleep.yaml` is the same URI as the entry's key (scheme and host ignore
  case; a trailing slash matters). `user` and `password` are sent when both
  are given, as coursier does, and `headers` (a map of header names to
  values) with every request. An `Authorization` header replaces the user
  and password. As in coursier, all of it is dropped on a redirect, to the
  same host too, unless `passOnRedirect` is `true` (bleep's default) and
  the new location is `https://`, or `http://` with `httpsOnly: false`
  (bleep's default is `true`); see [redirects](#redirects). A
  `passOnRedirect` or `httpsOnly` that is not `true` or `false` makes
  bleep reject `config.yaml`; jvmup skips that entry with a warning
  (source: bleep 1.0.0-RC1 and RC2).

  `realm` and `optional: true` hold the entry back, user, password and
  headers, as coursier 2.1.26 (bleep 1.0.0-RC1) does. The first request
  goes without them. An optional entry is sent again with them when the
  repository answers with any 4xx but 408 and 429, also a 403 or 404 of a
  repository that hides what it holds. An entry with a `realm` is sent
  only when that answer is a Basic challenge for exactly that realm (case
  counts); otherwise the error says which realm the repository asked for.
  (coursier asks once more without them, now that it knows the realm, and
  keeps that answer; so does jvmup.)
  An `optional` that is not `true` or `false`, or a `realm` that is not a
  string, makes bleep reject `config.yaml`; jvmup skips that entry with a
  warning.

  Resolvers with bleep's private schemes are searched where bleep
  searches them: `github://owner/repo` at
  `https://maven.pkg.github.com/owner/repo`, `artifactregistry://host/path`
  and `gitlab://host/path` at `https://host/path`. bleep sends them a
  token that it gets by running `gh auth token`, `gcloud auth
  print-access-token [account]` or `glab config get token --host <host>`
  (the `account` of a matching `authentications` entry only goes to
  gcloud). jvmup runs none of these tools, so it has no token: a warning
  says to set `JVMUP_REPO_<ID>_USERNAME` to `token`, `oauth2accesstoken`
  or `Private-Token` (as bleep does) and `JVMUP_REPO_<ID>_PASSWORD` to the
  token, for example `JVMUP_REPO_<ID>_PASSWORD=$(gh auth token)`. The
  warning goes once the password is set. The ID is the resolver's `name`,
  else its URI as written.
* **Kotlin scripts.** `username` and `password` in the `options` of
  `@file:Repository`, sent after a 401:

  ```kotlin
  @file:Repository("https://repo.example/m2/", options = ["username=reader", "password=\$REPO_PASSWORD"])
  ```

  They go to that declaration only, also when the script declares the same
  URL again with other options, and take the place of a `settings.xml`
  server; a user and password in the URL win over them. jvmup reads them as
  Kotlin does (observed with 2.5.0 through a logging server):
  * The names are in lower case, with or without blanks around `=`; one
    string may hold several options.
  * A value may hold letters, digits and `-_,/$.:`, and a space or a
    backslash when a backslash stands before it. With any other character
    Kotlin does not run the script. The value of an environment variable may
    hold any character.
  * A value that starts with `$` is the environment variable of that name.
    In the script the `$` is written `\$NAME`, `${'$'}NAME` or in a
    `$$"..."` string.
  * A `username` alone is sent with the password `null`.

  An environment variable that is not set or empty, options Kotlin cannot
  parse, a string with script code in it (`"password=$x"`) and a `password`
  without a `username` give no login: a warning says why, and nothing is
  sent, neither the options' nor the URL's login nor a `settings.xml`
  server's. The warning does not name the variable of a `password` or a
  `key_passphrase`, as the text may be the secret itself. `key_file` and `key_passphrase` add nothing to the login of an
  HTTP repository. `maven_repository_id` in the `options` is the ID of
  the repository's server and mirror in `settings.xml`, and the repository's ID
  in jvmup (see [servers](#kotlin-script-servers)).

Header values are secrets like passwords: they never appear in output, and
`JVMUP_REPO_<ID>_USERNAME` / `_PASSWORD` replace an `Authorization` header,
but not a password without a username, which is not sent.

### 6. Environment variables

`JVMUP_REPO_<ID>_USERNAME` and `JVMUP_REPO_<ID>_PASSWORD`, where `<ID>` is
the repository ID upper-cased with every character other than `A–Z` and
`0–9` replaced by `_` (`company-releases` →
`JVMUP_REPO_COMPANY_RELEASES_USERNAME`, `mySecure` →
`JVMUP_REPO_MYSECURE_USERNAME`, `repo.example.com:8443` →
`JVMUP_REPO_REPO_EXAMPLE_COM_8443_USERNAME`). Each one overrides only its
own field. A password is not sent without a username: set both, unless
another source gives the repository its username.

### Non-ASCII characters on the wire

Build tools do not all send a non-ASCII character of a username, password
or header value the same way. Some send `?` in its place, so the
repository rejects a password that is right in the file. jvmup encodes
credentials as the build tool does, from every source (also
`JVMUP_REPO_<ID>_*`), so a password that fails in the build fails in jvmup
too, and one that works works.

| Tool | Basic authentication | Header values | How it was checked |
|---|---|---|---|
| Gradle (8.5, 9.9.4) | US-ASCII: every non-ASCII character is `?` | ISO-8859-1; U+0080–U+009F and characters above U+00FF are `?` (Apache HttpCore) | observed on the wire; source (`HttpClientConfigurer`) |
| Maven 3.9 and later (3.9.11, 3.10.0, 3.10.1, 3.10.3), and when the version is not known | ISO-8859-1: characters above U+00FF are `?`; its `credentialEncoding` when set; US-ASCII with `preemptiveAuth` before 3.10.3 and in 4.0.0-alpha-9 to rc-7 (below) | as Gradle (observed with 3.10.3) | observed on the wire; source (maven-resolver `credentialEncoding`) |
| Maven before 3.9 (3.8.8), and Maven 3.9 and later with `-Dmaven.resolver.transport=wagon` (Wagon) | UTF-8 | as Gradle | observed on the wire |
| JeKa (0.11.79) | UTF-8 | JDK HTTP client: over HTTP/1.1 each non-ASCII character is `?`; over HTTP/2 a character up to U+00FF is its ISO-8859-1 byte; a character above U+00FF fails the request | observed on the wire, over HTTP/1.1 and over TLS with and without HTTP/2 |
| sbt, Mill, scala-cli, bleep, Pants (coursier) | UTF-8 | UTF-8 | observed on the wire (sbt 1.11.7, scala-cli 1.19.0); source (coursier 2.1.27) |
| sbt projects with `useCoursier := false` (Ivy) | ISO-8859-1; UTF-8 when the challenge asks for it | — | observed on the wire with sbt 1.11.7; the plugins follow the meta-build's own `useCoursier` |
| Leiningen 2.11–2.13, Clojure CLI (tools.deps 0.33), JBang 0.145, Kotlin scripts 2.5 (maven-resolver) | ISO-8859-1, whatever the challenge asks for | as Gradle | observed on the wire (Basic) with Leiningen 2.13.1, Clojure CLI 1.12.8 (tools.deps 0.33, over HTTPS: it refuses `http://`) and JBang 0.145.0; Kotlin scripts: source |
| Groovy Grape, Ant with Ivy (the JDK's Basic authentication) | ISO-8859-1; UTF-8 when the challenge asks for it | — | observed on the wire with Groovy 6.0.1 (Ivy 2.6.0) and Ant 1.10.18 (Ivy 2.6.0, 2.5.3) on JDK 21; source (JDK 21) |
| Ant with Ivy and Apache HttpClient on its class path | US-ASCII, whatever the challenge asks for | — | observed on the wire (HttpClient 4.5.14); jvmup follows it when it finds HttpClient where Ant loads Ivy from (see [Ivy](#credentials-in-build-files)) |
| bld 3.0, Amper 0.10 | UTF-8 | — | source (bld: the platform charset, UTF-8 on Java 18 and later) |
| Bazel, rules_jvm_external's coursier resolver | UTF-8 (`~/.netrc` on Bazel before 8: each byte read as ISO-8859-1, then UTF-8) | — | observed with 6.7 on Bazel 7.7.3 and 8.9.0 |
| Bazel, rules_jvm_external's maven resolver (7.2) | after a Basic 401, ISO-8859-1, or UTF-8 when the challenge asks for it | — | observed on the wire |
| Bazel, rules_jvm_external's gradle resolver (7.2) | after a Basic 401, US-ASCII as Gradle, whatever the challenge asks for | — | observed on the wire, over TLS (Bazel 7 sends a fetch-time `JDK_JAVA_OPTIONS` `é` as `??`) |
| Please 17 | the bytes of the file, unchanged | — | source |

The header column matters for the tools whose headers jvmup reads (Maven's
`<httpHeaders>`, JeKa, bleep, Mill, and Gradle's `HttpHeaderCredentials`
with an `HttpHeaderAuthentication`).

So `é` (U+00E9) goes as the byte `E9` with ISO-8859-1 and as `C3 A9` with
UTF-8, and `€` (U+20AC) goes as `?` with ISO-8859-1. When a repository
rejects credentials that the tool sends with `?`, the message says so:
`(credentials from settings.xml server corp were rejected; Maven sends some
characters of the password as '?', and so did jvmup)`. It never shows the
password or the character.

**A challenge that asks for UTF-8.** The JDK's Basic authentication (Ivy
in Ant and Groovy Grape) and sbt's Ivy wait for the repository's 401 and
send UTF-8 when its `WWW-Authenticate: Basic` challenge has
`charset="UTF-8"` (RFC 7617; name and value in any case); of several
Basic challenges, the last one's (see [Ivy](#credentials-in-build-files)). jvmup sends the
credentials with the first request, as ISO-8859-1, and when such a
challenge comes back, sends them once more as UTF-8; Ivy's own
`<credentials>` wait for the challenge (above) and go in its charset at
once. That applies, from every source (also `JVMUP_REPO_<ID>_*`), to the
repositories that Ivy reads: those of sbt projects with `useCoursier :=
false` (of the meta-build when `project/*.sbt` sets it), of Groovy Grape
scripts and of Ant's Ivy settings, unless Ant's Ivy uses HttpClient
(above). sbt-scalafmt downloads scalafmt with coursier whatever
`useCoursier` says, so the scalafmt row, in a module of its own,
`scalafmt (sbt-scalafmt)`, is looked up as coursier does
([scalafmt](supported-builds.md#scalafmt)). Gradle, Maven, coursier, JeKa and maven-resolver in JBang, Kotlin
scripts, Leiningen and the Clojure CLI ignore the charset, and so does
jvmup for them. A model keeps how each repository is read in its
`client` field ([model](integration/model.md#repository)). A repository
that two clients read, such as a Grape script and a JBang script, is
looked up once for each.

**JeKa over HTTPS.** JeKa's client asks for HTTP/2 and uses it when the
repository offers it. jvmup does the same over `https://`; when the
repository answers over HTTP/1.1, the request is sent once more with the
header values JeKa sends over HTTP/1.1, and from then on directly.

**Maven's resolver options.** Maven 3.9 and later read these from
`-D` options (observed with Maven 3.9.11, 3.9.16, 3.10.2 and 3.10.3), and
jvmup does too:

* Wagon (`maven.resolver.transport=wagon`, or an `aether.priority`
  that puts it first) sends as Maven 3.8 does: UTF-8 to the
  repository, US-ASCII to the proxy, and userinfo as written. The options
  below then change nothing. When Wagon cannot load, the native
  transport sends, and the options below apply (see
  [the transport Maven uses](#the-transport-maven-uses)).
* Wagon sends the repository's user and password (from a `settings.xml`
  server or the URL's userinfo) only after a 401 that asks for Basic, for
  each file: every lookup goes first without them, and with the server's
  headers. It sends none when the username or the password is empty
  (the native transport sends a username alone). A server's
  `<configuration><httpConfiguration>` with `<usePreemptive>true</usePreemptive>`
  in `<all>` or in `<get>` sends them with the first request, but only
  when the other of the two is not there (even an empty `<all/>`), as
  Wagon merges them; the native transport ignores it. jvmup does the
  same (observed with Maven 3.8.8, 3.9.16 with
  `maven.resolver.transport=wagon`, and 3.10.3 and 4.0.0-rc-7 for a
  repository whose URL has a query, which they read with Wagon; source:
  wagon-http-shared 3.5.3). A repository that answers the request
  without them with a 403, or a 401 that does not ask for Basic, never
  gets them, and the build fails ("authorization failed ... 403
  Forbidden", observed with 3.8.8); jvmup's error says so ("credentials
  from settings.xml server corp not sent: ... HTTP 403, asking for
  none") rather than "no credentials found". A 404 is "not found", as for
  Maven, and the report warns when the repository answered no request
  without the credentials with a file: what it has only for them is not
  found by the build either. So does jvmup for the other credentials a
  tool holds for a 401 that asks for Basic: those of the native transport
  in Maven 3.9 and later, of Leiningen, the Clojure CLI, JBang and Kotlin
  scripts, a URL's userinfo for Gradle, and `~/.netrc` for Bazel's
  resolvers. With Wagon,
  `JVMUP_REPO_<ID>_*` are jvmup's own, not Maven's, and go with the first
  request.
* `credentialEncoding` (`aether.connector.http.credentialEncoding` in
  Maven 3.9 and 4.0.0-alpha-3 to alpha-8,
  `aether.transport.http.credentialEncoding` in 3.10 and 4 from alpha-9; with
  `.<repository ID>` added for one repository, which wins) sets the
  charset of the repository's and the proxy's credentials and of
  userinfo. Maven 3.10 ignores the 3.9 name. A charset other than UTF-8,
  ISO-8859-1 and US-ASCII (and their Java aliases) is not followed.
* `preemptiveAuth` (the same two names, observed up to rc-7; Maven 3.9.0
  and 4.0.0-alpha-3 and alpha-4 have no such option, as maven-resolver
  brought it in 1.9.6) sends the repository's
  credentials with the first request as US-ASCII, whatever
  `credentialEncoding` says, in Maven 3.9, in 3.10 before 3.10.3 and in
  4.0.0-alpha-5 to rc-7 (maven-resolver before 2.0.27), so `é` goes as `?`;
  Maven 3.10.3 keeps `credentialEncoding`, and jvmup takes a Maven 4 after
  rc-7 to do so too. The proxy's credentials are not affected.

  Observed for the repository's and the proxy's credentials with 3.9.11,
  3.9.16, 3.10.0, 3.10.1, 3.10.2 and 3.10.3, and for the repository's with
  4.0.0-alpha-5, alpha-7, alpha-8 and every Maven 4 from alpha-9 to rc-7. From
  alpha-9 to rc-5 it was seen with `maven.resolver.transport=apache`: the JDK
  transport, their default, ignores the option. So do 3.9.0 and alpha-3.

**Maven sometimes sends `?` for `é`.** Maven 3.9.0 to 3.9.12 and
4.0.0-alpha-3 to rc-5, with the native transport and without
`preemptiveAuth`, send some requests with a `?` for each non-ASCII
character of the username and password, whatever `credentialEncoding`
says. It depends on timing, so it varies between runs: once the first 401
was answered, a request that starts while another one is under way may
get an encoder of its own, which is always US-ASCII (`AuthSchemePool` in
maven-resolver up to 1.9.25 and 2.0.14; the later versions no longer have
it). Mostly the jars and checksums, which Maven gets several at a time,
go that way, and a repository that checks the password then answers with
a 401 and the build fails (observed with 3.9.0, 3.9.9, 4.0.0-alpha-8,
alpha-9 and rc-5; not with 3.9.16, 3.10.3, rc-6 and rc-7). jvmup sends
`é` with each request, as Maven does with the first ones, so it can find
versions that such a build fails to download. Maven 3.9.13 or later, or a
password of ASCII characters only, avoids it.

jvmup reads them, as system properties, from `JAVA_TOOL_OPTIONS`,
`JDK_JAVA_OPTIONS`, `.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` and
`_JAVA_OPTIONS`, then from `.mvn/maven.config` and `MAVEN_ARGS`, a later one
in this list winning (but with the `mvn` and `mvn.cmd` scripts of Maven 4,
`.mvn/jvm.config` wins over `MAVEN_OPTS`), and, below all of these, from
the properties of the
`settings.xml` profiles Maven takes them from: those `<activeProfiles>` or
`-P` (in `.mvn/maven.config` or `MAVEN_ARGS`) names, and, from Maven 3.10,
those active by default that `-P` does not turn off (the settings files, or
Maven's effective settings). That holds for every resolver option above, for
`maven.repository.credentialScope` and for the `useSystemProperties`
options of the [proxy section](#proxies) (observed with Maven 3.9.11,
3.10.3 and 4.0.0-rc-7). jvmup cannot see `-D` options typed on the `mvn`
command line, which Maven reads too, nor those a script named with
`--command` adds; give them in `MAVEN_ARGS` (Maven 3.9 and later; jvmup
runs Maven with it) or `.mvn/maven.config` instead, or in an active
`settings.xml` profile.

### When a repository refuses

A 401 or 403 says what happened, never the secret:

* credentials were sent: `(credentials from settings.xml server corp were
  rejected)` (403: `have no access`), naming the source, and whether the
  tool sends some of their characters as `?`;
* they were not sent to the host that refused, which a redirect of the
  repository led to: `(credentials from JVMUP_REPO_CORP_PASSWORD not sent: the
  401 came from other.example after a redirect, and jvmup sends a repository's
  credentials only to the repository)`; they may well be right (from 0.64.0;
  earlier versions said `were rejected`);
* none were found: the `JVMUP_REPO_*` names to set, and any source that
  was skipped (`settings.xml server corp ignored: ${env.REPO_TOKEN} is not
  defined`, `COURSIER_CREDENTIALS ignored: entry 2 is not "host
  user:password"`).

### Redirects

Credentials are only sent over the connection to that repository. On a
redirect to another host, port or scheme they are dropped, headers from
`<httpHeaders>` included, as Maven 3.10.3 drops those (Maven 3.8, through
Wagon, sends them on to the other host; jvmup does not follow that).
Maven 3.9.11, Leiningen 2.13.1 and the Clojure CLI 1.12.8.1686 also send a
`settings.xml` server's or configured username and password to another port
of the same host name (observed); jvmup does not follow that either. A
coursier entry with `pass-on-redirect=true` is passed on (to HTTPS, or to
HTTP when `https-only=false`), and a coursier entry that matches the new
host is used there, as coursier does.

For a tool that resolves with coursier (Mill, scala-cli, bleep, Pants,
Bazel's coursier resolver) and for sbt with its own credentials, jvmup
follows the redirects one at a time and picks the credentials at each, as
coursier does: at a redirect, the first entry for the new location without
a realm takes the place of what was sent, held back until that location
asks (an entry for the same host is picked again and waits too); at a
challenge, the entry in hand goes, or else the one for that location and
its realm. So in a chain from host A, which asks for its entry and
redirects, to host B, which asks for its own, each gets its own (checked
with scala-cli 1.20.0, Mill 1.4.1, sbt 1.11.7 and 2.1.3 against a local
server, also for a chain back to A), and so do the scalafmt lookups of
sbt-scalafmt before 2.6, with coursier's own entries
([scalafmt](supported-builds.md#scalafmt)).

Like coursier, jvmup does not follow a redirect from `https://` to
`http://` for these tools: the lookup fails. Nor does it follow one whose
`Location` writes its scheme in upper case (`HTTPS://`), or any redirect
from a repository written so (`HTTP://repo.example/`): coursier compares
both, as written, with `http://` and `https://` (every version from 2.1.0
to 2.1.27; observed with scala-cli 1.20.0 and Mill 1.1.10 against a local
server), and takes the 3xx as the answer. jvmup reports that 3xx with the
reason (`metadata request returned HTTP 302 (redirect not followed:
coursier follows none from https to http)`).

coursier reads a `Location` with `java.net.URI`, and so does jvmup for
these tools: one it cannot parse (a space, `|`, `"`, `<`, `>` or `[` in the
path, a malformed percent escape, a byte from 0x80 to 0xA0) fails the
lookup (`failed to parse the Location header of a redirect`), as does one
whose port is not a number or whose authority has more than one `@` (Java
finds no host there); one that does not start with `http://` or `https://`
once resolved (`http:/path`) is not followed, and the 3xx is the answer;
and bytes beyond US-ASCII, each read as an ISO-8859-1 character, are asked
for percent-encoded as UTF-8 (`é` written as UTF-8 goes as `%C3%83%C2%A9`;
observed with scala-cli 1.20.0 against a local server). It reads the last
of several `Location` fields, and resolves a relative one as `java.net.URI`
does, not as RFC 3986 says: from `/g/a/maven-metadata.xml`, `?t=x` goes to
`/g/a/?t=x`, an empty `Location` to `/g/a/`, and a path that starts with
`/` keeps its `.` and `..` segments (`/x/../a`), as does a `..` beyond the
root (`/../a`); so does jvmup for these tools (observed with scala-cli
1.20.0 against a local server).

The userinfo of a `Location` (`https://token@repo.example/...`):

* coursier never sends the userinfo of a `Location`, not even after a 401
  (observed with scala-cli 1.20.0), and neither does jvmup for these tools.
* Maven and Gradle (Apache HttpClient) send it only when a request to the
  scheme, host and port that `Location` names went without credentials, or
  with the repository's own, and got a 401 that asks
  for Basic authentication: the user and password
  percent-decoded, a user alone as `user:null`, in the charset the tool
  sends Basic authentication in, a password without a user as `:password`;
  a 401 that asks for another scheme, or none, gets nothing (HttpClient
  reads only the first scheme of each `WWW-Authenticate` field, so
  `Negotiate, Basic realm="r"` in one field asks for none) (observed with
  Maven 3.8.8 and 3.10.3 and Gradle 9.9.4 against a local server), and so
  does jvmup. The repository's credentials, once sent, go on with a
  redirect to the same host and port, and that userinfo answers a 401 to
  them there; to another host they do not go, and the userinfo answers that
  host's 401, and so on along a chain of such redirects. So it is for
  Leiningen, the Clojure CLI and JBang too, for configured credentials and
  for the user and password of the repository's URL (observed with Maven
  3.8.8, 3.9.11, 3.10.3 and 4.0.0-rc-7, Gradle 9.9.4, Leiningen 2.13.1, the
  Clojure CLI 1.12.8.1686 and JBang 0.145.0), and jvmup does the same, also
  for Kotlin scripts, over the same client (not measured). Gradle does not
  for a repository whose `authentication { }` has a `BasicAuthentication`:
  a 401 to its credentials is final there (observed), for jvmup too. For the
  Maven Resolver Ant Tasks and the gradle resolver of rules_jvm_external
  (not measured), jvmup sends that userinfo only after a 401 to a request
  without credentials.
* Ivy, over the JDK or Apache HttpClient, and the JDK's clients never send
  it, not even after a 401 (observed with Ivy 2.6.0 and the HttpClient and
  HttpURLConnection of the JDK 21), and neither does jvmup for these, for
  JeKa and the maven resolver of rules_jvm_external (the JDK's HttpClient),
  and for the tools not measured (bld, Amper, Please and Buck2).

Within one build, what that userinfo gave stays, and
jvmup keeps it the same way (observed with Maven 3.8.8, 3.9.11 and 3.10.3
and Gradle 9.9.4 against a local server):

* Maven 3.9, 3.10 and 4 (the native transport; observed with 4.0.0-rc-7
  too, which does all of this as 3.10; before rc-6 as 3.9, observed with
  rc-5 and `maven.resolver.transport=apache`): once that userinfo was
  accepted at a scheme, host and port (an answer other than 401), a later
  redirect whose `Location` has userinfo for it sends that userinfo with
  the first request, without waiting for the 401; Maven 3.9 does this for
  the whole build, Maven 3.10 per repository (its ID and URL). After a 401
  to it Maven 3.10 forgets the host, Maven 3.9 does not (observed with
  3.9.11), and whatever the answer, it is reported as the
  answer to that userinfo. The userinfo itself is not kept: a `Location` without one gets
  nothing there. The repository's own credentials fill this cache too:
  Maven sends them after the repository's 401, or at once with
  `preemptiveAuth`, and either way puts the host in the cache. Where they
  go at once from the cache, a redirect to the same host whose `Location`
  has userinfo sends that userinfo in their place, and so does the next
  redirect to that host without userinfo; a later `Location`'s userinfo
  for that host goes with the first request (observed with Maven 3.9.11
  and 3.10.3). In the lookup where they were accepted after the
  repository's 401, they stay on such a redirect, and the userinfo
  answers a 401 to them there (observed with Maven 3.8.8 too, over
  Wagon). jvmup does the same for a server's username and password and for
  those of the repository's URL, with one difference: Maven 3.10 forgets the host when the repository refuses
  that userinfo for the file's checksum, which jvmup does not ask for, so
  for 3.10 jvmup always lets them go first on such a redirect. In Maven
  3.10 a 401 to them forgets the host too.
* When the redirect of a repository that asked for nothing gets a 401 at
  the repository's own scheme, host and port, Maven 3.8 and 3.9 answer it
  with the `Location`'s userinfo, as does Maven 4 up to rc-6 (its native
  transport), and Maven 3.10, Maven 4 from rc-7 and JBang with the
  repository's own credentials, if a `settings.xml` server has any, and with
  the `Location`'s userinfo if they are those of the repository's URL, and
  none sends the other ones after a second
  401 (observed with Maven 3.8.8, 3.9.11, 3.10.2, 3.10.3, 4.0.0-rc-7, rc-6
  and rc-5, and JBang 0.145.0); so does
  jvmup. `JVMUP_REPO_<ID>_*`, which no tool knows, go with the first
  request: they fill the cache only with `preemptiveAuth`, and stay on a
  redirect to the same host, whose userinfo answers a 401 to them there, as
  for the tool's own credentials (in Maven 3.9, once such userinfo was
  accepted there, it goes at once in their place). An
  `Authorization` header the repository configures stays on every such
  request.
* Gradle keeps the userinfo for the repository: any later 401 that asks
  for Basic authentication from that scheme, host and port, to a request
  of the same repository that sent none, is answered with it, also after
  a redirect without userinfo and for the repository's own requests to
  that host; when the repository's URL has a user and password, those answer
  its own 401 instead, and one at that scheme, host and port after a
  redirect without userinfo (observed). It never goes before the 401, but to a
  repository with `credentials` on whose own scheme, host and port it was
  accepted: Gradle then sends it there in their place, and fails on the 401
  (observed), while jvmup goes on with `credentials` that were accepted. The
  gradle resolver of rules_jvm_external is read as Gradle (not measured).
* Maven 3.8 (Wagon, also `maven.resolver.transport=wagon`) keeps nothing.
  With `usePreemptive` for the server, its username and password go with the
  first request, and a redirect to the same host whose `Location` has
  userinfo sends that userinfo in their place, with the next redirect there
  too; a 401 to it is final, and another host or port waits for its 401
  (observed with 3.8.8 and with 3.9.11 over Wagon). So does jvmup.
* For the other tools jvmup keeps nothing. Leiningen keeps nothing either
  (observed). The Clojure CLI, once its credentials were accepted, sends the
  userinfo at once in their place on a redirect to the same host (observed);
  jvmup sends them first and the userinfo after a 401, which finds the same
  files unless the `Location`'s userinfo is wrong.

jvmup looks files up in parallel, so which lookup meets such a host first
can differ from the build's order. Either way the userinfo is masked in
all output ([secrets jvmup knows](#secrets-jvmup-knows)).

The other tools' clients read a `Location` their own way too, and jvmup
follows each (observed with Maven 3.8.8 and 3.10.3, Gradle 9.9.4 and Ivy
2.6.0 over Apache HttpClient 4.5.14 and over the JDK 21, against a local
server):

* Apache HttpClient (Maven, Gradle, Ivy over HttpClient; also Leiningen,
  the Clojure CLI, JBang and Kotlin scripts, the Maven Resolver Ant Tasks
  and the gradle resolver of rules_jvm_external, not measured) reads the
  first `Location` field and resolves it as RFC 3986 says (`?t=x` goes to
  `maven-metadata.xml?t=x`), removing `.` and `..` segments (a `..` at the
  root dropped), and then requests it without its empty path segments, a
  last one kept (`/a//b` goes as `/a/b`, `/a//` as `/a/`, `/a//../b` as
  `/a/b`; observed with Maven 3.8.8, 3.9.11 and 3.10.3, Gradle 9.9.4 and
  Ivy 2.6.0 over HttpClient). It reads bytes beyond US-ASCII in the path as UTF-8 (`é`
  written as UTF-8 goes as `%C3%A9`, a byte that is not UTF-8 as
  `%EF%BF%BD`), and in the userinfo each as an ISO-8859-1 character, sent
  in the tool's charset (above). A `Location` that `java.net.URI` does not
  parse (a space in the path) fails the lookup (`failed to parse the
  Location header of a redirect`), and so does a redirect back to a URL an
  earlier redirect of the request went to, userinfo and fragment
  compared too, an empty `Location` included (`circular redirect`). A
  `Location` whose authority has more than one `@`
  (`http://user:pw@a.example@host/`) names no host it can reach (the
  userinfo ends at the first `@`), and fails the lookup too (`names no
  host`; observed with Maven 3.8.8 and 3.10.3, Gradle 9.9.4 and Ivy
  2.6.0). The circular check compares the URLs with their empty
  segments, so `/y//z` and then `/y/z` is no loop. Ivy over HttpClient
  follows 50 redirects of a request and fails on the 51st, and so does
  jvmup (`too many redirects`).
* Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`)
  reads the last field and resolves it as `java.net.URL` does: `?t=x` goes
  to `/g/a/?t=x`, an empty `Location` to the same URL again until too many
  redirects, and a path that starts with `/` keeps its dot segments and
  its empty segments; one
  whose authority has more than one `@` names no host there. It
  requests the path and query as written: a space and
  `|"{}^`<>[]` unescaped, a percent escape as it is, and each byte beyond
  US-ASCII, read as an ISO-8859-1 character, as the UTF-8 of that
  character, unescaped (`é` written as UTF-8 goes as the four bytes
  `C3 83 C2 A9`; observed with Ivy 2.6.0 over the JDK 21 and 25), and so
  does jvmup, through a proxy too; a relative `Location` after it, and
  the request that answers a 401 there, take that path as written. A path
  that starts with `//` goes as the whole URL (`GET http://host//x`),
  where the JDK sends the path alone. It follows 19 redirects of a
  request and fails on the 20th, or on the `http.maxRedirects`th where
  jvmup sees that property, and so does jvmup (`too many redirects`).
* The JDK's HttpClient (JeKa's native engine, the maven resolver of
  rules_jvm_external) reads the first `Location` field and resolves it as
  `java.net.URI` does: `?t=x` and an empty `Location` go to `/g/a/`, and
  dot and empty segments of a path that starts with `/` stay. One that
  `java.net.URI` does not parse (a space, `|`, `{` or `}` in the path)
  fails the lookup (`failed to parse the Location header of a
  redirect`), and so do one without a host and one whose authority has
  more than one `@`; one to another scheme than `http` or `https` is not
  followed, and the 3xx is the answer. Bytes beyond US-ASCII, each read as
  an ISO-8859-1 character, are asked for percent-encoded as UTF-8, in the
  query too (observed with the HttpClient of the JDK 21 against a local
  server), and so does jvmup. It follows 4 redirects of a request (see the
  table below), and the
  fifth 3xx is the answer, as is one from `https` to `http` for JeKa
  (`Redirect.NORMAL`; rules_jvm_external follows it with
  `Redirect.ALWAYS`); jvmup reports that answer (`HTTP 302`), as JeKa
  does.
* The other tools (bld, Amper, Buck2, and Please, which is written in Go)
  are not measured: jvmup reads the `Location` as Go's net/http does (the
  first field, RFC 3986). How Maven 4's native transport reads a `Location`
  is not measured either: jvmup reads it as Maven 3.10's Apache HttpClient
  does, and its JDK transport's (4.0.0-alpha-9 to rc-5) as the JDK's
  HttpClient does.

sbt sends none
of coursier's entries there either. sbt's Ivy answers each 401 of a chain
with the entry of the host that asks, in the charset that challenge names. Mill's and bleep's credentials are dropped on any
redirect, to the same host too, unless their `Authentication` passes them
on (see [Mill](#credentials-mill-resolves); bleep passes them on to
`https://` by default).

How many redirects a lookup follows is the tool's; the next one fails
it, as it fails the build. Apache HttpClient counts the redirects before
and after a 401 it answers together, and compares where they go for the
circular check, and so does jvmup (observed with Maven 3.8.8, 3.9.11,
3.10.3 and 4.0.0-rc-7, Gradle 9.9.4 and Leiningen 2.13.1):

| Tool | Redirects followed |
|---|---|
| Maven through Wagon (before 3.9, and `maven.resolver.transport=wagon`), and Maven 3.9.0 to 3.9.9 with the native transport | 50 |
| Maven 3.9.10 and later, Maven 3.10 and 4, with the native transport | 5, or `aether.connector.http.maxRedirects` (3.9) or `aether.transport.apache.maxRedirects` (3.10 and 4), with `.<id>` for one repository; 0 or less is 50 |
| Maven 4.0.0-alpha-9 to rc-5 with the JDK transport | 4, and 5 attempts in all ([Maven's retries](#maven)) |
| JeKa's native engine, rules_jvm_external's maven resolver from 7.1 (the JDK's `HttpClient`) | 4, and 5 attempts in all for each of the tool's retries: one less than `jdk.httpclient.redirects.retrylimit` (5) of the tool's JVM; then the 3xx is the answer (see below for rules_jvm_external) |
| Gradle (9.9.4) | 10 |
| Leiningen, the Clojure CLI, JBang and Kotlin scripts, the Maven Resolver Ant Tasks (maven-resolver), for Maven repositories | 5 |
| Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`) | 19, or one less than `http.maxRedirects`, each 401 the JDK answers counted too |
| Ivy over Apache HttpClient | 50 |
| sbt, Mill, scala-cli, bleep, Pants and Bazel's coursier resolver (coursier's `maxRedirections`) | 20 |
| the other tools | 9 |

Observed through a logging server with Maven 3.8.8, 3.9.9, 3.9.16,
3.10.3 and 4.0.0-rc-7 ("Maximum redirects (50) exceeded"), the options
with 3.9.16 and 3.10.3, and Gradle 9.9.4. For the JDK's `HttpClient`,
observed with JeKa 0.11.79 on JDK 21 (HTTP 302 at the fifth request; 7
requests with the limit at 8, set in `JAVA_TOOL_OPTIONS` or
`jeka.cmd._append`) and with an `HttpClient` built as rules_jvm_external
7.3's `HttpDownloader` builds it. JeKa (`Redirect.NORMAL`) does not follow
a redirect from `https` to `http`, while rules_jvm_external
(`Redirect.ALWAYS`) does; the limit is read from the JVM options jvmup
knows for the tool (for Bazel, those of the pin's JVM), and for JeKa from
the `conf/net.properties` of its JDK below them (see [proxies](#proxies)).
For rules_jvm_external jvmup reads no `net.properties`: the pin runs on
the Java runtime Bazel's toolchain picks, which jvmup does not follow.

maven-resolver follows 5 redirects by default from 1.9.23, and these
tools bundle 1.9.25 (Leiningen 2.13.1, through pomegranate 1.3.27),
1.9.27 (the Clojure CLI 1.12.8.1686, through MIMA 2.4.48; Kotlin 2.5.0's
scripting), 2.0.26 (JBang 0.145.0, through MIMA 3.0.3) and 2.0.21 (the
Resolver Ant Tasks 2.0.0). Observed through a logging server with
Leiningen 2.13.1, the Clojure CLI 1.12.8.1686 (over `https`: it refuses an
`http` repository), JBang 0.145.0 and the Resolver Ant Tasks 2.0.0 on Ant
1.10.15: 5 redirects are followed, the sixth fails the transfer
(`ClientProtocolException`); Kotlin scripts from the sources. JBang
also refuses a redirect from `https` to `http` (observed;
`followInsecureRedirect` of resolver 2.0.26), and so does jvmup for the
repositories of a JBang script, which the exporter marks as JBang's
(`client` `jbang` in the model); it follows it for a Kotlin script's.

rules_jvm_external's `HttpDownloader` takes the 3xx it gets after its
redirects, as most answers other than a 2xx, as a file that is not there,
and goes on to the next repository; so does jvmup, with a warning, for a
build it reads whose rules_jvm_external is known to be 7.1 or later (see
[the maven resolver's retries](#retries)).

Maven's native transport also reads which redirects it follows at all,
each option for all repositories or, with `.<id>` added, for one, which
wins; the lookup fails where Maven fails:

| Option | Maven | Effect |
|---|---|---|
| `aether.connector.http.followRedirects` | 3.9.10 and later 3.9 | `false` (anything but `true`, in any case) follows none: Maven fails on the 3xx |
| `aether.transport.apache.followRedirects` | 3.10 and 4 | the same |
| `aether.transport.apache.followInsecureRedirects` | 3.10.0, 4.0.0-rc-7, and later as the fallback of the next name | unless `true`, a redirect from `https` to `http` fails the request, also with no option set |
| `aether.transport.http.followInsecureRedirect` | 3.10.1 and later, Maven 4 after rc-7 | the same, and wins over the name above |
| `aether.transport.http.redirectMode` | 3.10.1 and later, Maven 4 after rc-7 | `NONE` (follows none), `SAME_AUTHORITY` (only to the host, port and userinfo of the repository's URL as written, against which a relative `Location` is read: an absolute `Location` to the same host without the URL's userinfo is refused, observed with 3.10.3) or `ANY`, in any case; it wins over `followRedirects`. Another value makes Maven read no repository at all ("Cannot access ... using the available connector factories"), and jvmup sends nothing |

Maven 3.9.0 to 3.9.9 and Wagon, which also reads a repository whose URL
has a query in Maven 3.10 and 4 (and then reads none of these options),
follow every redirect, also from `https` to `http`. Maven 4's JDK
transport reads none of them either. Observed through a logging server, over TLS for `https`, with
Maven 3.9.9, 3.9.16, 3.10.0, 3.10.1, 3.10.3 and 4.0.0-rc-7; the keys and
their defaults are from the sources of maven-resolver 1.9.22 to 1.9.27
and 2.0.13 to 2.0.27 (2.0.24 in 3.10.0, 2.0.25 in 3.10.1, 2.0.27 in
3.10.3, 2.0.23 in rc-7).

### Userinfo in repository URLs

URLs are removed from error messages, and IDs never contain userinfo, so
credentials do not appear in reports. The model never carries the userinfo
of a repository URL either, whichever build tool it comes from (sbt,
Gradle and Maven models used to keep it, and `jvmup export` printed it):
one rule takes it out of every
repository and plugin repository URL of every exported model and of every model `jvmup check --model` reads,
and keeps the user and password, as written, with jvmup's other build
credentials, which are never encoded. They go to that repository alone
(the same ID and URL, declared with them), never to another repository on
its host, to a mirror that stands in for it, or to a declaration of the
same repository without them (a plugin repository declared with a token
and a library repository declared without one are two lookups). Tools that
send them after a 401 send them only within the URL's protection space: a
401 from another scheme or port, after a redirect, gets nothing (RFC 9110,
section 11.5). The model's warnings, errors and reasons,
the error of a failed export and the build tool's output that `-v` shows
lose the userinfo of URLs they quote. So a model saved with `jvmup export`
no longer holds these credentials: `jvmup check --model` then needs them
from one of the sources above, such as `JVMUP_REPO_<ID>_USERNAME` and
`_PASSWORD`, as for the other credentials the build tool resolved. Two
repositories with the same ID and URL but different userinfo are one
repository once it is gone, so jvmup sends neither and warns; give them
IDs of their own. The same holds when one declaration has userinfo and
another with the same ID and URL has none, as two JBang scripts may: the
tool sends it for the first only, so jvmup sends it for neither.

Credentials in a URL's query leave the model the same way: the parameters
`access_token`, `token`, `private_token`, `auth`, `password`, `passwd`,
`secret`, `client_secret`, `apikey`, `api_key`, `api-key`, `key`, `sig`,
`signature`, and the `X-Amz-` and `X-Goog-` signature and credential
parameters, in any case. `https://repo.example/m2?access_token=T&x=1` is
`https://repo.example/m2?x=1` in the model; the query as written stays
with jvmup's build credentials, for that repository alone, and messages
show `access_token=***`, also when the name is percent-encoded
(`%74oken`). A parameter of any name whose value is itself a URL with
credentials (`?next=https://cdn.example/m2?token=T`, written or
percent-encoded) is one of them too: it leaves the model whole, and
messages mask the credentials in it. Two declarations of one repository,
one with such parameters and one without, are looked up apart, and a
coursier mirror matches the URL as written, so a mirror of the bare URL
leaves the one with the token alone. A model saved with `jvmup export` no longer holds the token,
and nothing puts it back into the query, but the repository keeps the
names of its credential parameters (`"queryCredentials": "access_token"`):
`jvmup check --model` asks that repository without them, and a dependency
that it alone could have is unchecked, not missing, with the reason
`jvmup searched repository <ID> without the credential parameters of its
URL`. Give it credentials the repository
accepts another way, such as `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD`
(many repositories take a token as the password of Basic authentication)
or, for Maven, an `<httpHeaders>` header of its `settings.xml` server; or
check the build itself rather than the saved model. When jvmup has such
credentials for the repository (from any source above, or those of a
`settings.xml` mirror that stands in for it), the lookup may succeed with
them, so there is no such reason: a dependency the repository lacks is
missing. So may an entry for another host, when the tool picks the
credentials of each host a redirect leads to (coursier's entries for
Mill, scala-cli, bleep, Pants and Bazel's coursier, sbt's credentials,
Ivy's over the JDK, and for a model of a tool jvmup does not know
coursier's entries without a realm, sent with the request a redirect leads to; see
[redirects](#redirects)): a repository without
credentials of its own that redirects to that host gets the entry there. Some of those go only when the repository asks for them, such
as a coursier entry or sbt credential for a realm, which goes only to a
challenge for that realm: a lookup that finds nothing with a request that
sent no credentials (after a redirect, the last one) fails instead (`not found, perhaps for want of
credentials`), and the dependency is unchecked. Where the lookups put the query is
the tool's, observed on the wire with `?access_token=T&x=1`:

| Tool | The query in the URLs asked for |
|---|---|
| Gradle (9.9.4), Maven 3.9 (3.9.9, 3.9.11, 3.9.12, 3.9.16) with its default transport, Maven 4.0.0-alpha-9 to rc-5 (rc-5), which reads that repository with its native transport | left out: `/m2/com/example/lib/maven-metadata.xml` |
| Maven before 3.9 (3.8.8), 3.9 with `maven.resolver.transport=wagon`, Maven 3.10 (3.10.2, 3.10.3) and Maven 4 from rc-6 (rc-7), which read that repository with Wagon, sbt (1.9.9, coursier and Ivy), Mill (1.4.1) | before the path, which lands in the query: `/m2?access_token=T&x=1/com/example/lib/maven-metadata.xml` |
| the other tools | after the path: `/m2/com/example/lib/maven-metadata.xml?access_token=T&x=1` |

So with none of the measured tools does a token in the query reach a
repository as a query of the file asked for; jvmup sends what the tool
sends, and a lookup that fails fails as the build would. A redirect never
carries the URL it came from in a `Referer`, nor its query with it: the
tools' Java clients send none, and neither does jvmup. A coursier mirror
whose `from` is the URL with its query still stands in for the
repository, and gets none of the query.

A user and password written into the URL (`https://user:pass@host/m2`) go
to that repository as the tool sends them, or not at all, whether jvmup read
the build or a model with the userinfo still in its URLs (observed on the
wire, but for the rows that say otherwise). When a repository refuses a request
without them, the error says that the tool does not send them:

| Tool | Userinfo |
|---|---|
| Gradle (8.5, 9.9.4) | percent-decoded, US-ASCII, after the 401, or with the first request when the repository's `authentication { }` has a `BasicAuthentication`; it wins over the repository's `credentials` |
| Maven 3.9 and later (3.9.11, 3.10.3), but Maven 4's JDK transport | percent-decoded, as its `credentialEncoding` (ISO-8859-1), after the 401, or with the first request with `preemptiveAuth`; it wins over a `settings.xml` server for the repository (or for the mirror whose URL it is) in Maven 3.9 (3.9.0, 3.9.9, 3.9.11, 3.9.16) and in 4.0.0-alpha-3 to rc-6 (with `maven.resolver.transport=apache` for alpha-9 to rc-5); the server's wins in Maven 3.10 and in Maven 4 from rc-7, for the files jvmup asks for (their checksums and later jars go with the URL's) |
| Maven 4's JDK transport (4.0.0-alpha-9 to rc-5; rc-5) | not sent, also not after a 401; a `settings.xml` server's go (alpha-9, rc-4, rc-5) |
| Maven before 3.9 (3.8.8), and with `maven.resolver.transport=wagon` | as written: percent escapes are sent as they are, after the 401; a `settings.xml` server wins |
| Mill (1.4.1), scala-cli (1.19.0) | as written, UTF-8 |
| sbt (1.11.7), with coursier or Ivy | not sent |
| Groovy Grape (6.0.1), Ant with Ivy (1.10.18, Ivy 2.6.0, with or without HttpClient), JeKa (0.11.79) | not sent |
| Leiningen (2.13.1), Clojure CLI (1.12.8), Kotlin scripts (2.5.0) | percent-decoded, ISO-8859-1, after the 401; it wins over Leiningen's `:username` and `:password`, the `options` of a Kotlin script's `@file:Repository` and a `settings.xml` server for the repository |
| JBang (0.145.0) | percent-decoded, ISO-8859-1, after the 401; a `settings.xml` server for the repository wins |
| Bazel (rules_jvm_external 6.7 on Bazel 7.7.3 and 8.9.0) | as written, UTF-8 |
| Pants (2.33.2, 2.34.0) | as written, UTF-8, with the first request: Pants hands the URL to coursier (from the source of Pants and coursier 2.1.24) |
| Please (17.37.1, java-rules 0.4.5) | percent-decoded, UTF-8, with the first request (from the source, and Go's `net/http` observed) |
| bleep (1.0.0-RC1, 1.0.0-RC2) | not sent, only the login of its own configuration (from the source, with coursier 2.1.26) |
| Amper (0.10.0), bld (3.0.1), Buck2 (2026-12-26) | not sent (from the source, and the HTTP clients they use observed: the JDK's `HttpClient` and `HttpURLConnection` on JDK 21, hyper 1.13.1) |

The `<httpHeaders>` of the repository's `settings.xml` server go with
every request, whichever user and password win, in Maven, the Clojure CLI
and JBang (Maven 4.0.0-rc-5 with `maven.resolver.transport=apache` asks for
a parent POM without them, but not for `maven-metadata.xml`, which jvmup
reads). With each of them but Maven 4's JDK transport, which never
sends the URL's, the server's headers also decide which go:

* A server with headers and no username leaves the answer to the URL's
  user and password, also in the versions where a server's would win.
* An `Authorization` header goes alone: neither the server's nor the URL's
  user and password go, also not after a 401.

jvmup does the same (observed with Maven 3.8.8, 3.9.0, 3.9.9, 3.9.16,
3.10.3 and 4.0.0-alpha-2 to rc-7, the Clojure CLI 1.12.8.1686 and JBang
0.145.0 through a logging server). `JVMUP_REPO_<ID>_PASSWORD` for a
repository with no username from a server or a variable is not sent: the
server's `Authorization` header goes as without the variable, else the URL's
user and password.

<a id="kotlin-script-servers"></a>
A Kotlin script (`@file:Repository`) takes only the username and the password
of a `settings.xml` server, never its `<httpHeaders>`. The server's `<id>` is
the repository's URL as written, with each of ``/ \ : < > " | ? *`` as `_`:
`https___repo.example_m2_` for `https://repo.example/m2/`. jvmup reads that
one, else the one whose `<id>` is the repository's ID in jvmup (the URL's
host, with a port that is not the scheme's default, as in
`JVMUP_REPO_<ID>_USERNAME`), and sends no headers
(observed with Kotlin 2.5.0 through a logging server).

With `options = ["maven_repository_id=corp"]` the ID is `corp`, with a line
break or a tab in it as a blank. It is the ID of the server, of a mirror's
`<mirrorOf>` and of the repository in jvmup (`JVMUP_REPO_CORP_USERNAME`), and
no other server is looked up. One exception: jvmup treats an ID that is the
URL's host (and port) or `central` as if the script gave none, and looks up the server
named after the URL.

Kotlin asks the URL without the blanks and line breaks around it, but looks
for a server with them in its ID, so it finds none, unless the script gives a
`maven_repository_id`. jvmup does the same, but for `check --model`: a model
holds the URL without the blanks, so jvmup sends the server's login there.

A login in the
annotation's `options` goes instead of the server's (see
[credentials in build files](#credentials-in-build-files)).

The Clojure CLI refuses an `http://` repository unless
`CLOJURE_CLI_ALLOW_HTTP_REPO` is set, and fails before it asks any
repository (tools.deps' `maven.clj`, which checks the URL as written,
so also `http:/repo`), so jvmup asks none of that module's repositories
or plugin repositories, also for a model that `jvmup check --model`
reads, and warns. A JBang repository with userinfo is
looked up at the URL written, under its ID, also when the URL is Maven
Central's (`https://user:pass@repo.maven.apache.org/maven2/`), so the
password never goes to the stock `central` repository.
Leiningen, the Clojure CLI, JBang, Gradle, and the native transport of
Maven 3.9 and later without `preemptiveAuth`, send the userinfo after a 401
whose `WWW-Authenticate` header starts with `Basic` and white space, as
Apache HttpClient 4.5 reads it (also a Basic challenge without its end
quote, not `Negotiate, Basic realm="x"` in one header), and only to the
repository's own scheme, host and port; Gradle with the first request
when the repository's `authentication { }` has a `BasicAuthentication`
(see [credentials Gradle and sbt resolved](#credentials-gradle-and-sbt-resolved)).
A 401 that offers Digest as well as Basic, in either order, or Digest
first in one header, they all answer with Digest, which jvmup cannot
send: jvmup sends nothing, and the lookup's 401 says that the repository
asks for Digest authentication. A Digest challenge without a `nonce`,
which they cannot answer, gets Basic (observed with Leiningen 2.13.1,
Clojure CLI 1.12.8.1686 and JBang 0.145.0 through a logging server;
Kotlin scripts use the same maven-resolver transport, from its source).
Leiningen's `:username` and `:password` and, for the Clojure CLI and JBang, a
`settings.xml` server's username and password wait for the 401 in the same way, and jvmup holds
them back as the tools do: they go after a 401 that asks for Basic
authentication, not to one that offers Digest too, and not after a 403,
a 404 or a 401 without a challenge; a `settings.xml` server's
`<httpHeaders>` go with the first request (observed with Leiningen
2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0 through a logging
server). `JVMUP_REPO_<ID>_*` and an sbt credentials file, which the tool
never reads, still go with the first request, also to a
repository that offers Digest.
Once a 401 was answered, the Clojure CLI and JBang send the credentials
at once with each later request to that repository, other files and
`maven-metadata.xml` alike; another repository on
the same host and port waits for its own 401. jvmup waits for a 401 again
once such a request is refused (the tools end the resolution there, so
what they do next is not observed). Leiningen waits for a 401
at each file (it sends them at once only for the checksum of a file it
just got, which jvmup does not ask for). jvmup does the same per
repository, for the user and password in the URL too (observed with the
same versions). Kotlin scripts (2.5.0) keep the answer only within one
resolution, so each `@file:DependsOn` waits for its 401 again (observed);
jvmup cannot tell their repositories from JBang's and keeps it, so such a
repository sees fewer 401s from jvmup, with the same credentials sent.

So `p%40ss` reaches the repository as `p@ss` from Gradle, Maven 3.9,
Leiningen, the Clojure CLI and JBang, and as `p%40ss` from Maven 3.8, Mill,
scala-cli and Bazel. `JVMUP_REPO_<ID>_*` always wins over userinfo. For
the tools that do not send it (sbt, Groovy Grape, Ant's Ivy, JeKa), jvmup
does not send it either; give those credentials through the sources
above.

A repository is looked up at the host the URL names, as Java's and Go's
URL parsers read it: `https://host/path@v2` stays on `host`. A password
with an unencoded `/`, `?` or `#` ends the host early, so
`https://user:12/pass@host/m2` would name host `user` on port 12. jvmup
does not search such a repository: it warns, quoting the URL without the
password, and asks you to percent-encode it (`%2F` for `/`, `%40` for `@`)
or to give the credentials as `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD`.
It also refuses a URL that cannot be parsed and has an `@`, and one with
an `@` after a host that has a port or follows userinfo, since these
cannot be told apart from a password that moved the host; write an `@`
that belongs to such a path as `%40`. This holds for every build tool and
for `--model`: such a repository is left out of the model, with the
warning. A refused repository is not replaced by a default such as Maven
Central; dependencies found nowhere else are reported as not looked up.
A URL quoted in the path or query of a repository URL is read on its own,
up to the next one: it is refused when an `@` follows it there, unless an
apostrophe opened it and closes it after a host name with a dot (a port
allowed) and a path, so that
`https://repo.example/m2?next='https://download.example:8443/m2'&to=ops@example.com`
is searched. The warning names such a repository as declared, without the
userinfo of the URL in it
(`repository https://repo.example/m2?next=https://cdn.example/m2 is not searched: a URL in its path or query has user information`),
and asks you to percent-encode that URL, which then goes as a credential
parameter (above).
A refused plugin repository is not replaced by the library repositories
either: when it was the module's only plugin repository, its plugins and
build dependencies are unchecked with the reason, and the model keeps it
in the module's `pluginRepositoriesIncomplete`, so `jvmup check --model`
on an exported model does the same.

In messages, the `-v` output and the JSON report, where hiding too much is
harmless, everything between `://` and the last `@` of a URL counts as
userinfo. The URL ends at whitespace, a double quote, a backquote or an
angle bracket, never at a single quote or a bracket: userinfo may hold
`'`, `(`, `)` and the other characters RFC 3986 allows there (`! $ & * + , ; = :`,
percent escapes), so `https://user:pa'ss@repo.example/m2` loses
`user:pa'ss` whether it stands alone or in `"…"`, `'…'`, `(…)`, `<…>` or
`maven(…)`. A single-quoted URL followed at once by more text with an `@`,
as in `'https://a.example/m2','u@b.example'`, is hidden up to that `@`.
The build tool's output is redacted as it is written, a line at a time,
before anything cuts it short: the `-v` output and the end of it that an
error quotes (Maven, Gradle, sbt and Mill). The end an error quotes
leaves out the line its 8 KiB limit cut, so a URL whose scheme was cut
away keeps no part of its userinfo. When the build failed or was stopped,
its last line may end inside userinfo whose `@` never came
(`https://user:tok`, or `https://user:first@second` cut before the last
`@`): a URL at the very end of the output then loses all that follows its
`://`. A line longer than 1 MiB is left out of that output, as
`[jvmup: a line of more than 1 MiB left out]`, and the quotes in it still
count for the lines that follow.

The same output masks the values of password-like system properties in
`-D` options, which the JVM prints as it starts when it picks up
`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS` or `_JAVA_OPTIONS` (seen with
Maven 3.10.3, Gradle 9.9.4, sbt 1.9.9 and Mill 1.4.1):
`Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=***`. A name counts
when it holds `password`, `passwd`, `passphrase`, `secret`, `token` or
`apikey` in any case, with any `-`, `_` or `.` between the words. The
option is read as the JVM reads these variables (checked against the
values JDK 21 and 25 report): quotes may stand anywhere in it, in the `-D`
and the name too (`-"D"p.password=v`, `-D"p.password=a b"`,
`-Dp.pass"word"=v`), and the value runs to whitespace outside quotes. In
the line the JVM prints, a quoted value goes on across lines, as the JVM
reads it (`-Dp.password="first` and `second"` on the next line), and
the `-v` output and the end an error quotes hold such lines back until the
value ends (64 KiB at most; past that, they are written, the lines that
follow are still read as part of the record, and a value still open is
masked up to its closing quote). Elsewhere, such as in a build file that a message quotes,
a value ends with its line, also written as `-J-D` (a launcher's form,
which the JVM itself refuses), and an element of a list ends at its
closing quote when the list's separator and its next quoted element,
another option or the list's end follow
(`["-Dp.password=***","com.example.Main"]`). Any number of quotes may lead
an option (`-""""Dp.password=v`, as JDK 21 and 25 read it). Quotes are read from the start of each
line, so a quote that closes one never starts an option. The userinfo and the
values are found in the text as it is written, so removing one never
changes where the other ends. Where the reading is unsure, more is masked:
a quote after a backslash closes nothing, and the rest of the line is
masked when it leaves a quote open, or when a quote opened the option and
what follows its value is not another JVM option (`"-Dp.password=a" "b"`):
the JVM refuses both. The JVM also splits these variables at line breaks
and prints them as they are, so the lines after the `Picked up` line that
start with an option belong to it too, as do lines that hold an option
after other words (`foo "-Dp.password=first`: with
`-XX:+IgnoreUnrecognizedVMOptions` the JVM reads such a line, checked with
JDK 21 and 25) and lines of whitespace alone between them (held back in
the same way). An option there is a word that starts with `-` and a
letter, or `--` and a letter, quotes left out (`-D`, `-X`, `--add-opens`;
not `---` or `-1`). A message that names an option is not such a line:
one that starts with `[`, or has a level (`warning`, `warn`, `error`,
`note`, `info`, `severe`, `fatal`, `debug`, `trace`, `caution`, in any
case) and `: ` before the option (`[info] ...`,
`WARNING: Use --enable-native-access=...`), so an apostrophe in it holds
back no output. A line of the variable that holds no option cannot be told from
the output that follows, and is read as ordinary text. In a query, an apostrophe is part of a
credential's value (`?token=first'second`), unless one opened the URL
(`'https://…?token=…'`): then the last one before whitespace closes it.

### Secrets jvmup knows

Behind these patterns, jvmup masks every value it knows to be a secret,
wherever it appears, in all its output: the build tool's output (`-v` and
the end an error quotes), messages on stderr, and the strings of the
report and of the model `jvmup export` prints (keys and structure stay as
they are). It reads them before the build tool runs:

* the passwords of `settings.xml` servers (decrypted) and proxies, and the
  values of their headers;
* coursier and sbt credentials; for Bazel builds, `~/.netrc` passwords; for
  Gradle builds, Gradle properties whose name holds `password`, `passwd`,
  `passphrase`, `secret`, `token` or `apikey`;
* `JVMUP_REPO_<ID>_PASSWORD`, and the Basic authentication of it with
  `JVMUP_REPO_<ID>_USERNAME` or the user another source gives;
* for Maven, the `settings.xml` files every reading of
  `.mvn/maven.config` selects (Maven before 3.9 splits it at white space,
  later ones read a line as one argument) until the Maven version is known,
  then those that version selects;
* the values of password-like `-D` options in the environment's `*_OPTS`
  and `*_OPTIONS` variables (`JAVA_TOOL_OPTIONS`, `MAVEN_OPTS`,
  `GRADLE_OPTS`, `SBT_OPTS` and the like), `MAVEN_ARGS`,
  `org.gradle.jvmargs`, and the project's `.mvn/jvm.config`,
  `.mvn/maven.config`, `.jvmopts`, `.sbtopts`, `.mill-jvm-opts`,
  `.config/mill-jvm-opts`, `.mill-opts` and `.config/mill-opts` (under
  the `eval` of Maven 4.0.0-rc-4 to rc-7, the values it gives them; one it
  makes with a command substitution jvmup cannot know, and warns about:
  see [MAVEN_ARGS](#4-maven-settingsxml-servers)). They are split at
  white space and also one option a line, as Maven 3.9 and later read
  `.mvn/maven.config` and Mill reads its option files (with their
  variables put in), so that a value with a space, or from a variable,
  is masked whole. Maven's files are those of the
  [`.mvn` folder it reads](#which-mvn-folder), and those of the nearest
  of the project and its parents that has one when that differs. When an
  option file of the build's tool exists but cannot be read, the report
  warns that jvmup uses none of its options and masks none of its values,
  and says what the tool does: Maven stops on `.mvn/maven.config` (jvmup
  then reads no settings file either), and
  its launcher goes on without `.mvn/jvm.config`; sbt's launcher goes on
  without `.jvmopts` and `.sbtopts` (checked with Maven 3.10.3 and sbt
  2.1.3); Mill's launcher stops on the `mill-jvm-opts` or `mill-opts`
  file, or root build file, it reads (checked with Mill 1.4.1; Mill 1.0
  takes such an option file as empty, from its class files, and reads no
  `.config` file), while one
  after the first that exists is never read and gives no warning. The
  warning shows in a report: a tool that stops on the file fails jvmup's
  export, so it shows when a model is checked (`jvmup check --model`);
  a Mill run that fails names the file in its own line instead;
* the values of environment variables whose name holds `password`,
  `passwd`, `passphrase`, `secret`, `token` or `apikey`
  (`CORP_PASSWORD`, `NEXUS_TOKEN`), which build code may read and print;
* for Maven, those of the variables its rc files set, by the same rules
  ([MAVEN_ARGS](#4-maven-settingsxml-servers));
* of every one of these credentials that has a user and no password (a
  `settings.xml` server or proxy with an empty `<password>`, an inline
  coursier `host user:`, an empty `.password` in `credentials.properties`,
  scala-cli's `"password": "value:"`, a `~/.netrc` `login` without a
  `password`), the user, which is then a token. When that user is an
  ordinary word (`jenkins`, `corp-deployer`: lower-case letters only, in
  parts joined by `.`, `-` or `_`) and no other secret has the same value,
  it stays in the coordinates and versions of the report and the exported
  model (`io.jenkins.plugins:workflow-api`), and in the IDs, URLs and content
  filters of the exported model's repositories, its `root` and the files of
  its declarations, so that `jvmup check --model` finds them (not in the
  query of a URL, a URL with an `@`, or right before the `@` of a path). It
  is masked everywhere else: in messages, the build tool's output, module
  names, and the repository names and URLs of a report. A user with a digit
  or an upper-case letter may be a token, and is masked in coordinates too;

* for sbt, the passwords of the credentials file `SBT_CREDENTIALS` names,
  which sbt adds to every project, and of the files that
  `Credentials(Path.userHome / ...)`, `Credentials(file("..."))` or
  `Credentials(new File("..."))` in the build definition name;

and, once the build is read, the build's own credentials (also a user
without a password) and the userinfo and query credentials of its
repository URLs; and, at each lookup, the user and password it sends,
whatever their sources (`JVMUP_REPO_<ID>_USERNAME` alone, for one),
and the userinfo of any redirect's `Location` ([redirects](#redirects)). Gradle's, sbt's and
Mill's output with `-v` is held until jvmup has read the credentials the
tool resolved for the build's repositories and the proxy passwords of its
JVM (for `jvmup export` too, whose model keeps none of them), then passed
on without them; so is the end of that output an error quotes. A password
that build code takes from a source jvmup does not read
(`sys.env("CORP_PW")`, `System.getenv(...)`) is masked that way. A Gradle
build that fails while Gradle configures it (its settings script or a
project's build script throws) still gives the credentials of the
repositories configured by then.

A build tool that fails or is stopped (Ctrl-C) before it reports what it
resolved gives none: an sbt build that fails while sbt loads it (a setting
that throws), since jvmup's plugin only runs once the build has loaded; a
Mill run that fails or is stopped before jvmup's Mill plugin reports; and
a Gradle or sbt run stopped before then. A stopped Gradle run counts as one
even after the main build reported, since an included build that only
jvmup's `:help` configures may not have; the builds read then include
those Gradle had started to configure, also when the settings script names
them by a path jvmup cannot read (`includeBuild(dir)`). A failed Gradle run counts as one
for each included build or `buildSrc` that Gradle had started to configure
but that had not reported: one whose settings script failed (Gradle runs
it with the main build's settings, so the export fails), or one that only
`:help` configures and that failed after the main build reported (the
export is kept, with a warning); then only what those builds read is
masked, not what the main build reads, and the line at the end names them
(`jvmup: Gradle failed before included build lib reported ...`). An
included build whose settings had run when the main build failed in its
own configuration did not fail: what it reads is masked too, but the line
does not name it (`jvmup: Gradle failed before it reported ...`). A build
is matched to its export by its settings directory, also when its settings
script moves its root project (`rootProject.projectDir = file("core")`).
When the folder that jvmup's init script writes to cannot be listed, or a
file of it read (the proxy file included), any Gradle run counts as one,
failed or not: the credentials of the files found are still masked, and
the main build's files are looked for by name; what every build Gradle
had started reads is masked, those that wrote their export too; the line
at the end says that jvmup could not read all the credentials Gradle
reported; and the export fails rather than leave the nested builds'
modules out. A stopped
run's error names the stop (`context canceled`), not the signal that ended
the tool. jvmup then also masks the values that the build definition reads
by a literal name:
environment variables (`sys.env("CORP_PW")`, `sys.env.get(...)`,
`System.getenv(...)`, `providers.environmentVariable(...)`, Mill's
`Task.env(...)`), system properties (`sys.props(...)`,
`System.getProperty(...)`, as `-D` options in `JAVA_TOOL_OPTIONS`,
`JDK_JAVA_OPTIONS`, `JAVA_OPTS`, `SBT_OPTS`, `GRADLE_OPTS`, `.jvmopts`,
`.sbtopts`, `org.gradle.jvmargs`, Mill's `mill-jvm-opts` and `mill-opts`
(`.mill-jvm-opts`, `.config/mill-jvm-opts` or the build header, each read,
with `${VAR}`, `$VAR`, `$$`, `PWD`, `WORKSPACE` and `PWD_URI` put in as
Mill 1.4.1's launcher does; a value with `\` or `$` is taken both as Java's
`appendReplacement` makes it, as Mill passes it, and as it is),
`_JAVA_OPTIONS` or a `systemProp.` set them)
and, for Gradle, Gradle properties (`findProperty(...)`, `property(...)`,
`providers.gradleProperty(...)`, `properties["..."]`, `extra["..."]`,
`val token: String by project`, and a bare name in a Groovy build script
such as `password = corpPassword`, from the `gradle.properties` of each
build and of the Gradle user home, `ORG_GRADLE_PROJECT_<name>` and
`-Dorg.gradle.project.<name>`.

Some Gradle properties that a build script names are not masked:

* the project's own `version`, `group`, `description`, `status` and
  `buildDir`;
* a version number that a Groovy script names bare, such as
  `kotlin_version=2.0.21`: numbers joined by dots, and, when the
  property's name says it is a version (a word `version` or `ver`:
  `guavaVersion`, `VERSION_JUNIT`), also with short qualifiers such as
  `-RC1`, `.RELEASE` or `-jre` (under another name `2.5-Winter2024` is
  masked);
* a bare-named value that is the name of a project's folder of the build
  (one with a build or settings script), such as a project name
  (`rootProject.name = appName`), which masked would hide every path to
  that folder.

The last two exceptions do not apply to a property whose name holds
`password`, `token` or the like: its value is masked.

**`$MILL_VERSION` in Mill's JVM options.** When the version of the Mill
that runs is unknown, a value of `mill-jvm-opts` or `mill-opts` is masked
with any version in place of `$MILL_VERSION` (up to 64 characters: digits,
a dot and a digit, then letters, digits, `.`, `-` and `_`, as every Mill
version on Maven Central is, so that a word between the parts is not one;
not in base64; an absolute path that exists with such a version in place,
such as a folder of the Mill that runs, is not masked at all; the folder's
name is compared without case, so `mill-$MILL_VERSION` that a file system
ignoring case, as macOS and Windows do by default, finds as `Mill-1.4.1`
is such a path). This applies when the text around `$MILL_VERSION` is 6
characters or more in all; the text on each side of it is also masked on
its own when that is 6 characters or more.

The build definition is, for sbt, the `.sbt` files of the
build and of its subprojects' folders (`core/build.sbt`), `project/` and
the global settings and plugins (`sbt.global.base`, or `~/.sbt/1.0` for
sbt 1 and, for sbt 2, the folder `2` in `SBT_CONFIG_HOME`, in `sbt` of
`XDG_CONFIG_HOME` (`LOCALAPPDATA` on Windows) or in `~/.config/sbt`, the
first that is set); for Gradle, its `.gradle` and `.kts` files, `buildSrc`,
the builds that its settings scripts include by a literal path
(`includeBuild("build-logic")`, also nested ones), with all the `.kt`,
`.groovy` and `.java` sources of an included build such as its convention
plugins, and the init scripts of the Gradle user home; for Mill, its
`*.mill` files, `build.mill.scala`, `build.sc` and the sources of
`mill-build/`; of a Mill folder that cannot be listed, only its
`package.mill` is read, by name, and a line before the note names the
folders and build files jvmup could not read, whose reads are not masked
(`jvmup: could not read these Mill build files or folders: core/; ...`).
Mill 1.4.1 itself skips a folder whose `package.mill` it cannot see, and
fails on one it cannot list (read from its source). The line also names a
`mill-jvm-opts` or `mill-opts` file (`.mill-jvm-opts`,
`.config/mill-opts`, `build.mill.yaml`) that exists but cannot be read,
whose `-D` values are then not masked; Mill 1.4.1's launcher fails on
such a file (read from its class files). A file in a `.config` folder
that cannot be searched is not named: Mill finds no file there and goes
on (checked with Mill 1.4.1). A value that is an existing file or directory by absolute
path, or a URL without userinfo, query or fragment, is not masked; of such
a URL, a segment of its path that may be a token is masked, wherever it
appears, and the rest of the URL still shows
(`https://dl.example/***/maven/`); so is the base64 of the whole URL. A segment may be a token when it is
letters, digits, `-` and `_` that mix letters and digits as a random string
does: a part between `-` and `_` that changes between letters and digits at
least twice in 10 or more characters (`a8F3k2Lq9Z`), or at least once in 24
or more, or parts that together change at least four times in 16 or more
characters (a UUID). This is a guess: `maven-releases-2024`, `maven2` and
`log4j` are not tokens, nor is a token of letters only, one shorter than
10 characters, or one of 16 to 23 that changes once
(`0123456789abcdefgh`): a rule that found those would also mask ordinary
segments such as `releases20240101`, `v1alpha2` or a GitHub owner's name. The output, still shown so that a load error can be
read, ends with a line that says so:

```
jvmup: sbt failed before it reported the repository credentials it resolved; its output is masked with the secrets jvmup reads itself and the values of the environment variables and properties that the build files read by name, and may still show another secret
```

A secret the build reads another way (a name it builds at run time, a file
it reads, a plugin that reads the environment) may still show then (seen
with sbt 1.9.9 and 2.1.1 and Gradle 9.9.4). Each is masked as written,
percent-encoded (upper- or lower-case hex; as a query, a path or a URL's user
information, and with every reserved character escaped, a space as `%20` or
`+`, as Java's `URLEncoder` writes it too)
and percent-decoded (a query value with `+` as a space too),
escaped as JSON or as XML, in base64, and as the Basic authentication of its user
(of `token:` for a token given as the user alone) in each charset a build tool sends it in (UTF-8; ISO-8859-1, as Maven 3.9
and later and Ivy send it, with `?` for a character above U+00FF, and as
Gradle does, with `?` for U+0080 to U+009F too; and US-ASCII with `?` for
every other character), and a value on several lines by each of its lines. A value shorter than 6
bytes is left alone, since it would mask ordinary words, but the Basic
authentication made from it is masked; a `${...}` placeholder is left alone
too.

In the path of a URL, the value of a session or credential parameter
(`/;jsessionid=...`, `;token=...` and the other names masked in a query) is
`***` in messages and in the report's repository URLs. A model that
`jvmup export` writes keeps it, as part of the URL that the lookups ask. For
a repository whose ID is its URL, the names of `JVMUP_REPO_<ID>_*` leave the
value out (`..._JSESSIONID__USERNAME`).

## Mirrors

`<mirrors>` in the settings files above are used only for build tools
that use them, the way each tool matches them. Gradle and Mill do not read
settings.xml mirrors, so for their builds jvmup asks the repositories the
build declares, as the build does. (Before 0.10.1 jvmup applied
settings.xml mirrors to every build.) When such a lookup fails and a
mirror would have matched, the error says so: `(settings.xml mirror corp
not used: Gradle does not read settings.xml mirrors)`. The Gradle wrapper
check is jvmup's own lookup, so a mirror of `gradle-releases` still
applies to it (see [troubleshooting](troubleshooting.md#the-gradle-wrapper-row-fails-or-is-unwanted)).

| Tool | settings.xml mirrors | `mirrorOf` matches | Checked |
|---|---|---|---|
| Maven | yes (also `-s`, global settings, or Maven's effective settings) | repository ID | Maven 3.10.3 |
| Clojure CLI, JBang | yes | repository ID | source (tools.deps, JBang use Maven Resolver) |
| Ant, scripts | yes, except for the repositories Ivy and Groovy Grape read | repository ID | the resolver Ant tasks and JBang apply them; Ivy and Groovy Grape read neither the mirrors nor the servers of `settings.xml` (observed with Ant 1.10.18 and Ivy 2.6.0, with and without HttpClient, and Groovy 6.0.1), and jvmup does not apply them there |
| sbt 1.13.2 and later 1.x | yes | root URL or `central` | sbt 1.13.2 (coursier 2.1.27) |
| sbt before 1.13.2 | no | | sbt 1.9.9 and 1.13.0 (coursier 2.1.7 and 2.1.23) |
| sbt 2 | only with `COURSIER_MAVEN_SETTINGS` set | root URL or `central` | sbt 2.1.2 ([sbt/sbt#9821](https://github.com/sbt/sbt/issues/9821)) |
| scala-cli | yes | root URL or `central` | scala-cli 1.19.0 (coursier 2.1.26) |
| bleep | yes | root URL or `central` | source (coursier 2.1.26) |
| Gradle | no | | Gradle 9.9.4 and 8.14.4 |
| Mill | no | | Mill 1.4.1, also with `COURSIER_MAVEN_SETTINGS` |
| Pants, Bazel | no | | source (coursier 2.1.24, before mirror support; rules_jvm_external's Maven resolver reads servers only) |
| Leiningen, Amper, JeKa, bld, Buck2, Please | no | | source (Leiningen has its own `:mirrors`, see [credentials in build files](#credentials-in-build-files)) |

Mirrors only replace **Maven-layout** repositories; Ivy-layout ones are
never mirrored. `${env.NAME}` and `${user.home}` are expanded in a mirror's
`id`, `url` and `mirrorOf`. A mirror whose variable is not set fails the
lookup with an error; the mirrored repository is not used in its place.

**Maven's rule** (repository ID). `mirrorOf` supports an exact ID, `*`,
`external:*` (anything that is not `file:` or localhost), `external:http:*`
(of these, only `http://`) and `!id` exclusions, with comma-separated lists.
An exact ID match wins over a wildcard. A mirror whose `mirrorOfLayouts`
leaves out `default` is not used. A repository whose mirror is `blocked`
fails with an error, as in Maven 3.8.1 and later, whose own settings block
external `http://` repositories so (JBang and the Clojure CLI refuse it too, Ant's
Resolver tasks do not).

**coursier's rule** (sbt, scala-cli, bleep). coursier repositories have no
ID, so `mirrorOf` names a repository by its root URL
(`https://repo.example.com/releases`) or, for Maven Central, `central`;
`*`, `external:*`, `external:http:*` and `!` exclusions work as in Maven.
The first matching mirror is used. A `blocked` mirror, or one whose
`mirrorOfLayouts` leaves out `default`, is ignored. As coursier does,
jvmup reads one file: the one `COURSIER_MAVEN_SETTINGS` names (`false`
turns settings.xml mirrors off), else `settings.xml` in `CS_MAVEN_HOME` or
`MAVEN_HOME` if it exists there, else `~/.m2/settings.xml`. coursier's own
mirrors (below) come first.

### Coursier mirrors

For builds that resolve with coursier (sbt, Mill, scala-cli, bleep, Pants,
and Bazel with rules_jvm_external's default `coursier` resolver),
coursier's mirrors come first, as in coursier:

* the file named by `COURSIER_MIRRORS`, or else `mirror.properties` in
  coursier's config directory (`COURSIER_CONFIG_DIR`, or
  `~/.config/coursier` on Linux, `~/Library/Application Support/Coursier`
  and `~/Library/Preferences/Coursier` on macOS, `%APPDATA%\Coursier\config`
  on Windows);
* and the file named by `COURSIER_EXTRA_MIRRORS`.

```properties
corp.from=https://repo1.maven.org/maven2;https://repo.example.com/maven
corp.to=https://nexus.example.com/repository/maven-public
corp.type=maven
```

`from` lists URLs separated by `;`. A `maven` mirror replaces a Maven
repository whose URL is one of them exactly (`*` for every Maven
repository). A `tree` mirror, the default, also replaces repositories under
them, keeping the rest of the path, Ivy-layout ones included. The mirror is
named by its host, and credentials go with the host, not with the mirrored
repository. coursier reads the mirrors of one file in no fixed order;
jvmup takes them by name, so keep mirrors from overlapping. A mirror that
cannot be used (no `from`, an unknown `type`, a `to` that is not an http(s)
URL or holds credentials) is skipped with a warning in the report.

The Java properties `coursier.mirrors` and `coursier.mirrors.extra` stand
in for `COURSIER_MIRRORS` and `COURSIER_EXTRA_MIRRORS` when those are not
set (and `coursier.config-dir` for `COURSIER_CONFIG_DIR`), for the tools
whose coursier reads them:

* Mill: `-D` options in `mill-jvm-opts` (`.mill-jvm-opts`,
  `.config/mill-jvm-opts` or the build header), `JAVA_OPTS`,
  `JDK_JAVA_OPTIONS` and `JAVA_TOOL_OPTIONS`, in the order of
  [proxies](#proxies);
* Pants: `-D` options in `[coursier].jvm_options`; the variables do not
  reach its coursier (see [Pants](#coursiers-proxy-setup) below);
* Bazel: `-D` options in `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
  `COURSIER_OPTS` and `_JAVA_OPTIONS`, as rules_jvm_external's repository
  rule sees them (see
  [Bazel](#bazel) below; checked with rules_jvm_external
  4.5, 5.3 and 6.7, whose coursier is 2.0.16, 2.1.2 and 2.1.24);
* scala-cli: `-D` options in `.scala-jvmopts`, the `java.properties` of
  its configuration, `JAVA_OPTS` and then
  `JDK_JAVA_OPTIONS` (scala-cli also takes `-D` before the sub-command,
  which jvmup cannot see);
* sbt: only under lm-coursier's shaded names, such as
  `-Dlmcoursier.internal.shaded.coursier.mirrors=…`, in `.jvmopts`,
  `.sbtopts`, `JAVA_OPTS`, `SBT_OPTS` or `JAVA_TOOL_OPTIONS`. sbt ignores
  `-Dcoursier.mirrors` (checked with sbt 1.9.9, 1.13.2 and 2.1.2).

**scala-cli's `repositories.mirrors`.** coursier also reads the mirrors set
with `scala-cli --power config repositories.mirrors`, after its mirror
files, so they apply to sbt, Mill, scala-cli, bleep, Pants and Bazel
builds alike (checked with scala-cli 1.19.0, Mill 1.4.1, sbt 1.9.9, 1.13.2
and 2.1.2, and rules_jvm_external 5.3 and 6.7; rules_jvm_external before
5.0 runs coursier 2.0, which does not read them, checked with 4.5), and so
does jvmup. The file is `SCALA_CLI_CONFIG`, else (for Mill, scala-cli and
Bazel) the `scala-cli.config` property, else `secrets/config.json` in
scala-cli's data folder. Pants runs coursier without the environment, so
for Pants it is the `-Dscala-cli.config` of `[coursier].jvm_options`, else
the default file, never `SCALA_CLI_CONFIG` (see [coursier's proxy setup](#coursiers-proxy-setup)):

| OS | File |
|---|---|
| Linux and other Unix | `$XDG_DATA_HOME/scalacli/secrets/config.json`, default `~/.local/share/scalacli/...` |
| macOS | `~/Library/Application Support/ScalaCli/secrets/config.json` |
| Windows | `%LOCALAPPDATA%\ScalaCli\data\secrets\config.json` |

<a id="project-scala-cli-config"></a>Only your own environment, home folder
and system files may name the file. When a file of the project names one
(`-Dscala-cli.config` in `.scala-jvmopts`; the same in `[coursier].jvm_options`
of `pants.toml` or the project's `.pants.rc`; `--repo_env` or `--action_env` in
the project's `.bazelrc` or a file it imports, also through `COURSIER_OPTS`,
the `JAVA_*` variables or `XDG_DATA_HOME`), jvmup does not read it and warns,
although the build tool would: the file may hold logins, which may come from
your files and variables, and proxies, and jvmup reads these builds without
running them. To use it, name it yourself: `SCALA_CLI_CONFIG` for scala-cli,
`common --repo_env=SCALA_CLI_CONFIG=...` in `~/.bazelrc` for Bazel,
`~/.pants.rc` or `PANTS_COURSIER_JVM_OPTIONS` for Pants (from 0.64.0; earlier
versions read it). Mill, which jvmup runs, keeps its `.mill-jvm-opts`.

Each entry is `<to>=<from1>;<from2>`, a `maven` mirror (an exact root, or
`*` for every Maven repository) unless it starts with `tree:`; `maven:` may
be written. Note the order: the mirror comes first.

```sh
scala-cli --power config repositories.mirrors \
  'https://nexus.example.com/maven-public=https://repo1.maven.org/maven2'
```

An entry that cannot be used is skipped with a warning. scala-cli itself
still asks the original repository for its "newer version" hints; its
resolution, which jvmup follows, uses the mirror. `SCALA_CLI_HOME` moves
scala-cli's own configuration, but coursier does not read it there, so
jvmup does not either.

### sbt's repositories file

sbt's `[repositories]` file (`~/.sbt/repositories`, or
`-Dsbt.repository.config=…`) is part of what jvmup exports from sbt: its
repositories come first in each project's resolvers. With
`-Dsbt.override.build.repos=true` (in `SBT_OPTS`, `.sbtopts` or
`.jvmopts`), sbt resolves from that file alone, and so does jvmup: the
build's and the meta-build's resolvers are not searched. jvmup takes each
project's resolvers from its `fullResolvers`, as sbt resolves, so a
resolver a build adds there (`fullResolvers += …`) is searched too, also
with that option.

## Proxies

When `HTTPS_PROXY` or `HTTP_PROXY` (or their lower-case forms) is set,
jvmup uses it, with `NO_PROXY`, for every lookup but those to `localhost` and
loopback addresses, which go direct; as before, except for
Bazel and Leiningen builds: rules_jvm_external and Leiningen read these
variables their own way, or not at all, and jvmup does the same (see
[Bazel](#bazel) and Leiningen below). A proxy whose host is not a host
name, such as `-Dhttp.proxyHost=user:password@proxy.example.com`, or whose
URL has a `/`, `?` or `#` in its user or password, is not used: the lookups
that need it fail with a message that names the setting and leaves out its
value, whatever sets it. Bazel's proxy variables differ, as
rules_jvm_external splits them its own way (see [Bazel](#bazel)): there a
`/`, `?` or `#` keeps the proxy unused only when the host taken from the
variable is not the one after the last `@`, or the port taken from it is a
number that is not the one written there, such as digits of a password before
a `/`. Else the proxy is used, at the default port (80 or 443) when what is
taken as the port is no number.

With a proxy it can use, jvmup takes the one the build tool would:

* **Maven**: the active `<proxies>` of the settings files Maven reads (or
  its effective settings). As in Maven, an https repository uses the first
  `https` proxy, else the first `http` one (`http` is the default
  `protocol`); an http repository uses the first `http` proxy. A proxy whose
  `nonProxyHosts` names the host is skipped for the next. As in Maven, its
  entries are separated by `|` alone, `*` matches any text and `.` a dot, and
  the rest is a regular expression; an entry with a space or a line break
  beside its `|` names no host. Its `username` and `password` are sent to the
  proxy, decrypted if it is encrypted (see [encrypted
  passwords](#4-maven-settingsxml-servers)): by Wagon (Maven 3.8, and
  later with `maven.resolver.transport=wagon`) with every request; by the
  native transport of Maven 3.9 and later only once the proxy answered a
  request of that repository with 407, and from then on with each of its
  requests, so a proxy that never asks never sees them (observed with
  Maven 3.8.8, 3.9.11 and 3.10.3 through a logging proxy, and with
  4.0.0-rc-7's Apache transport for three repositories through one proxy,
  two of them on one host: the first request to each went without them,
  and after a rejecting 407 the next request too). jvmup does the
  same, as Apache HttpClient 4.5.14 (that transport) does: it answers only
  a 407 that offers Basic, sends them from then on only once the proxy
  accepted them, and again only after a 407 once it rejected them. A
  proxy that asks for Digest or Negotiate only gets no credentials from
  jvmup, and the error says so. HttpClient reads only the challenge that
  starts each `Proxy-Authenticate` header, up to its first white space,
  and jvmup does the same: `Negotiate, Basic realm="p"` in one header,
  `Basic="x"` and a parameter named `Basic` (`Digest realm="p", Basic =
  "x"`) get no credentials, while `Basic realm="p` without its end quote
  does (observed with Maven 3.10.3 through a logging proxy). A proxy with an undefined
  `${env.X}`, or with a password that cannot be decrypted, is skipped.
  Maven's default transport ignores `-Dhttps.proxyHost` in `MAVEN_OPTS`,
  and so does jvmup. A repository that no `settings.xml` proxy serves goes
  through the JVM's `http(s).proxyHost` (as described for Gradle below,
  `http.nonProxyHosts` included; for `http(s).proxyUser` see below) when the
  transport reads the system properties:
  * the Wagon transport: the default before Maven 3.9, and
    `-Dmaven.resolver.transport=wagon` (or an `aether.priority` that puts
    Wagon first) later, unless Wagon cannot load (see
    [the transport Maven uses](#the-transport-maven-uses));
  * Maven 3.9 with `-Daether.connector.http.useSystemProperties=true`;
  * Maven 3.10 and 4 with `-Daether.transport.apache.useSystemProperties=true`.

  Either key can also be given for one repository, with its ID after it
  (`-Daether.transport.apache.useSystemProperties.corp=true`); that value
  wins over the key without an ID, also when it is `false`, and only
  `true` (any case) counts as true. Behind a `settings.xml` mirror the
  mirror's ID counts, not the repository's (as in maven-resolver 1.9.24,
  2.0.23 and 2.0.27; checked with Maven 3.9.11 and 3.10.3 through a
  logging proxy).

  Of these, only Maven 3.10's native transport (maven-resolver 2.0.24 and
  later) answers the proxy's 407 with the JVM's credentials, for `http://`
  and `https://` repositories alike: `http.proxyUser` and
  `http.proxyPassword` for an `http://` repository (`https.*` for an
  `https://` one) when `http.proxyHost` and `http.proxyPort` (read as a
  decimal number, 80 or 443 when not set) name that proxy, else the other
  prefix's under the same rule; the password defaults to empty. Maven
  sends them only in answer to a 407, for each request again: a proxy that
  does not ask never sees them, and neither does it from jvmup (observed
  with Maven 3.10.3, for plain requests and `CONNECT`). The same
  credentials answer a 407 from a `settings.xml` proxy that has no
  `username` of its own, when that proxy is at the host and port the
  properties name (`-Dhttp.proxyHost` and `-Dhttp.proxyPort`, under the
  same rule) and the transport uses system properties for the repository
  (observed with Maven 3.10.3). They are
  read from the same places as the proxy properties below, and encoded with
  the resolver's `credentialEncoding` (ISO-8859-1 unless set; see [Maven's
  resolver options](#non-ascii-characters-on-the-wire)). jvmup sends them
  the same way. Wagon (Maven 3.8, and later with
  `maven.resolver.transport=wagon`), Maven 3.9 and Maven 4.0.0-rc-7
  (maven-resolver 2.0.23) send none, and a 407 then says so (observed with
  Maven 3.8.8, 3.9.11, 3.10.2, 3.10.3 and 4.0.0-rc-7 through a logging
  proxy that asks for credentials, the `http://` repositories behind a
  `settings.xml` that drops Maven's default HTTP blocker mirror).

  The proxy properties and the transport settings are read from
  `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS` (which the `java` launcher
  puts before its command line), `.mvn/jvm.config`, `MAVEN_OPTS`,
  `MAVEN_DEBUG_OPTS` (which every launcher puts after them on `java`'s
  command line: the scripts of Maven 3.8.8, 3.9.9, 3.10.3, 4.0.0-alpha-13
  and rc-3 to rc-7, and maven-wrapper 3.3.2's `mvnw`), `_JAVA_OPTIONS`
  (which the JVM reads after its command line; checked with Maven 3.10.3),
  `.mvn/maven.config`
  and `MAVEN_ARGS`, a later one winning: Maven sets the `-D` options of the
  last two as system properties before it resolves anything (checked with
  Maven 3.8.8, 3.9.11, 3.10.3 and 4.0.0-rc-7 through logging proxies).
  The `mvn` and `mvn.cmd` scripts of Maven 4 put `.mvn/jvm.config` after
  `MAVEN_OPTS` on `java`'s command line, so there the file wins (the
  scripts of 4.0.0-alpha-13, beta-5, rc-3, rc-4, rc-5 and rc-7; Maven 3's
  put it first, and jvmup keeps that order for a JAR-based wrapper, which
  reads the file itself). The
  transport settings also come from the properties of the requested
  `settings.xml` profiles, below all of these (see [Maven's resolver
  options](#non-ascii-characters-on-the-wire)); the proxy properties do not,
  as Maven makes no system properties of them.
  Maven's HTTP clients open plain sockets, so `-DsocksProxyHost` in any of
  these carries their connections, also those to a `settings.xml`
  proxy, unless `socksNonProxyHosts` names the host (checked with the same
  versions). jvmup does the same, as described for Gradle below. Maven
  4.0.0-rc-7 uses Apache HttpClient too: it ships no transport on the
  JDK's HTTP client.
* **Gradle, sbt and Mill, when jvmup runs them**: the proxy system
  properties of the JVM the build ran in, which the exporter reads inside
  it (for Mill, jvmup's plugin, in the JVM that resolves). That covers
  every place the tool takes JVM options from: `GRADLE_OPTS`, `JAVA_OPTS`,
  `org.gradle.jvmargs` and `systemProp.*` in any `gradle.properties`;
  `.jvmopts`, `.sbtopts`, the global `sbtopts`, `JAVA_OPTS` and `SBT_OPTS`;
  Mill's `mill-jvm-opts`, `JDK_JAVA_OPTIONS`, `JAVA_OPTS` and what its
  launcher passes on; `JAVA_TOOL_OPTIONS`; and on macOS the system proxy
  settings the JDK copies into them. They replace the files jvmup reads
  itself (next item). They go to a file in jvmup's temporary directory
  that only you can read, never into the model or the log. `jvmup export`
  does not ask for them. Mill's daemon sets the launcher's properties
  before each command, so it resolves with the same ones as a run
  without a daemon, which is how jvmup runs Mill (checked with Mill 1.0.6
  and 1.4.1 through logging proxies). A daemon that is already running keeps
  the JVM it started with, though: Mill 1.4.1 starts a new one when
  `JAVA_OPTS` changes, but not for `JAVA_TOOL_OPTIONS`; Mill 1.0.6 keeps
  it for a change of either (checked). By Mill's source, a change of
  `mill-jvm-opts` also starts a new daemon. jvmup reads the current
  settings, and cannot see what a running daemon started with: Mill
  1.4.1's `out/mill-daemon/daemonLaunchFingerprint.json` records only the
  Mill version, the JDK, `mill-jvm-opts` and Mill's repositories, not
  `JAVA_TOOL_OPTIONS` or the environment, and Mill 1.0.6 writes no such
  file. After changing `JAVA_TOOL_OPTIONS`, run `mill shutdown` so that
  the build resolves with what jvmup reads.
* **Every other tool**, Gradle, sbt and Mill with `--model`, and Mill
  when jvmup's plugin fails: the same properties, read from `-D` options in
  `JAVA_TOOL_OPTIONS` (not for scala-cli, Pants and bleep), and in the
  sources below. For sbt, Gradle, Mill, Ant, Groovy Grape and the JVMs of
  JBang and Kotlin scripts, which start with the `java` launcher,
  `JDK_JAVA_OPTIONS` comes before the tool's own sources and
  `_JAVA_OPTIONS` after them, so it wins: the JVM reads it after its
  command line (checked with JDK 21 and 25, and with Mill 1.4.1 through a
  logging proxy, where it wins over `mill-jvm-opts`; with Gradle 9.9.4,
  with and without a forked daemon, `org.gradle.jvmargs` and
  `systemProp.*` still win, as Gradle sets them once it runs):
  * Ant: `JDK_JAVA_OPTIONS`, then `ANT_OPTS`, which Ant's launcher puts on
    the command line of its JVM, so it wins (observed with Ant 1.10.15 and
    Ivy 2.5.3 on JDK 21 through a logging proxy); on Unix its launcher
    runs `java` through `eval`, so jvmup splits `ANT_OPTS` as the shell
    does: quotes and backslashes hold a word together, and `\|` is a plain
    `|` (expansions such as `$HOME` stay as written); `JAVA_OPTS` does not
    count; `ANT_OPTS` as the files
    Ant's launcher runs first leave it: `/etc/ant.conf` (only without
    `ANT_HOME`, or with `/usr/share/ant`; Homebrew's `ant` wrapper sets
    only `JAVA_HOME`, so it reads the file too, from the formula of Ant
    1.10.18), `~/.ant/ant.conf` and
    `~/.antrc` on Unix, `antrc_pre.bat` in `%HOME%`,
    `%HOMEDRIVE%%HOMEPATH%` and `%USERPROFILE%` on Windows (the scripts of
    Ant 1.10.15), read as Maven's rc files are, plain assignments only,
    with a warning for a line jvmup cannot follow; `ant --noconfig` is not
    seen;
  * Groovy Grape (the repositories of a scripts build read through Ivy):
    `JDK_JAVA_OPTIONS`, then `JAVA_OPTS`, which the `groovy` launcher
    puts on its JVM's command line, split at white space, quotes kept, as
    `~/.groovy/startup` (which the Unix launcher sources first) leaves it
    (observed with Groovy 6.0.1: `http.proxyHost` and `http.maxRedirects`
    in `JAVA_OPTS`, and `JAVA_OPTS` set in `~/.groovy/startup` winning).
    The scripts build's other repositories do not take them (JBang and
    Kotlin scripts below);
  * these files of Ant and Groovy may set `JAVA_TOOL_OPTIONS`,
    `JDK_JAVA_OPTIONS` or `_JAVA_OPTIONS` too: `java` sees what a shell
    file exports, or assigns to a variable already in the environment
    (checked with Ant 1.10.15: an exported `_JAVA_OPTIONS` in `~/.antrc`
    is used, an unexported one is not), and every `set` of a batch file;
    jvmup reads them so;
  * on Windows, `startGroovy.bat` calls `preinit.bat`, `init.bat` and
    `postinit.bat` in `%USERPROFILE%\.groovy`; jvmup reads their `set`
    commands as it reads `mavenrc_pre.bat`. `ant.bat` and `startGroovy.bat`
    put `ANT_OPTS` and `JAVA_OPTS` on
    `java`'s command line unquoted, so jvmup splits them as the `java`
    launcher splits its command line on Windows: at spaces and tabs
    outside double quotes, single quotes kept, backslashes literal except
    before a double quote (`cmdtoargs.c`); cmd.exe's `^`, `&`, `|`, `<`,
    `>` and, in `startGroovy.bat`, `!` are not followed (from the scripts
    of Ant 1.10.15 and Groovy 6.0.1 and the JDK 21 source; not run on
    Windows);
  * sbt: `JAVA_OPTS`, `.jvmopts` (which the runner appends to it),
    `.sbtopts`, the global `sbtopts` (the first that exists of
    `$SBT_ETC_FILE`, `~/.config/sbt/sbtopts` and `/etc/sbt/sbtopts` or
    Homebrew's `etc/sbtopts`, else `conf/sbtopts` in the sbt
    installation), which the runner reads after `.sbtopts`, so it wins,
    and `SBT_OPTS` (from the scripts of 1.9.6, 1.11.7 and 1.12.0, run with
    a `java` that prints its arguments). `sbt.bat` takes, after
    `JAVA_OPTS` and `.jvmopts`, only the first of `.sbtopts`, `SBT_OPTS`
    and `conf/sbtconfig.txt`, and of `.jvmopts` and `.sbtopts` only the
    first word of each line, so a `.sbtopts` with only comments leaves
    `SBT_OPTS` in use (from the scripts of 1.9.7, 1.10.0, 1.11.7, 1.12.0
    and 2.1.3; not run on Windows).
    Then come `JAVA_TOOL_OPTIONS` and `JDK_JAVA_OPTIONS` again:
    sbt's runner (`sbt` and `sbt.bat` from 1.12.0) puts their words on
    `java`'s command line after `SBT_OPTS`, so they win over it. Runners
    1.9.7 to 1.11.7 put only `JAVA_TOOL_OPTIONS` there, and earlier ones
    neither, so `SBT_OPTS` wins over both (from the scripts of 1.9.6,
    1.9.7, 1.11.7 and 1.12.0, run with a `java` that prints its
    arguments). The runner's version is not the build's `sbt.version`:
    jvmup reads it from the `init_sbt_version` line of the `sbt` on `PATH`
    (`sbt.bat` on Windows), following a wrapper that runs another script
    as Homebrew's does, and takes the latest when it cannot tell. The
    system properties an sbt build reads before jvmup's plugin runs are
    masked in the same order;
  * Mill: `JDK_JAVA_OPTIONS`, `JAVA_OPTS`, then `mill-jvm-opts`, which
    Mill's launcher puts on the command line of the JVM that resolves:
    the first that exists of `.mill-jvm-opts`, `.config/mill-jvm-opts`
    (Mill 1.1.7 and later) and the `mill-jvm-opts` entry of the root build
    file's header (`build.mill.yaml`, then `//| mill-jvm-opts:` in
    `build.mill`; before Mill 1.1, `build.mill`, `build.mill.scala` and
    `build.sc`), a string or a list. An empty file hides the others; one
    that exists but cannot be read stops Mill's launcher (checked with Mill
    1.4.1; Mill 1.0 takes it as empty), so jvmup takes no `mill-jvm-opts`
    then and warns, while a
    `.config` folder that cannot be searched hides its file, as for Mill. Each
    line, or list item, is one option, not split at spaces, with `$VAR`
    and `${VAR}` filled in as Mill does. The native launcher, which the
    `./mill` script downloads on macOS and Linux, stops there. The JVM
    launcher (a `mill` on `PATH`, such as Homebrew's, or a `-jvm` version)
    passes the properties of its own JVM (`JAVA_TOOL_OPTIONS`,
    `JDK_JAVA_OPTIONS`, `JAVA_OPTS`) after `mill-jvm-opts`, so they win,
    except `jdk.*` and `user.*` (checked with Mill 1.0.6 and 1.4.1 through
    logging proxies). On Linux, the `./mill` scripts of Mill 1.1.0 to
    1.3.1 take the JVM launcher when glibc is older than 2.39, those of
    1.4.x when it is older than 2.43; jvmup reads the version from the
    project's `./mill` and glibc's from `ldd --version`, as the script
    does (from the scripts' source; not run on Linux);
  * scala-cli: the lines of `.scala-jvmopts` that start with `-D`, whole;
    the `java.properties` of its configuration (`scala-cli config
    java.properties …`, in the file `SCALA_CLI_CONFIG` names, else
    scala-cli's own), with or without `-D`; then `JAVA_OPTS` and
    `JDK_JAVA_OPTIONS`, split on white space, each word with or without
    `-D`, `JDK_JAVA_OPTIONS` last (`ScalaCli.loadJavaProperties`; the order
    and both spellings checked with scala-cli 1.19.0 through a logging
    proxy); its native launcher does not read `JAVA_TOOL_OPTIONS`
    (checked with scala-cli 1.19.0);
  * Gradle: `JAVA_OPTS`, `GRADLE_OPTS`, `org.gradle.jvmargs` and then
    `systemProp.*` in the build's and the Gradle user home's
    `gradle.properties` (the user home wins). The JDK's SOCKS user is the
    `-Duser.name` the daemon's JVM started with, from `JAVA_TOOL_OPTIONS`,
    `JDK_JAVA_OPTIONS` or `_JAVA_OPTIONS` only;
  * Bazel: `JDK_JAVA_OPTIONS` and `COURSIER_OPTS`, which rules_jvm_external
    passes to coursier, then the proxy variables, as the repository rule
    sees them; the maven and gradle resolvers differ (see [Bazel](#bazel));
  * JeKa: `JDK_JAVA_OPTIONS`, then `JEKA_OPTS`, which the `jeka` launcher
    passes to Java as one argument, so it holds one option (checked with
    JeKa 0.11.79 through a logging proxy: two options there make one host
    name, which fails). They also give `jdk.httpclient.disableRetryConnect`
    for [JeKa's retries](#jeka). The native engine's JDK `HttpClient`
    takes a SOCKS proxy as none, as Maven's JDK transport does; the Ivy
    engine takes it. Then the `-D` options of `jeka.cmd._append` in the
    JeKa properties, which JeKa sets once it runs, over the others: they
    reach its proxy and its HttpClient's limits too (checked with JeKa
    0.11.79 through a logging proxy and server, for `http.proxyHost` and
    `jdk.httpclient.redirects.retrylimit`). jvmup reads them when it reads
    the build, not from a model `jvmup check --model` reads. Below all of
    them, the `conf/net.properties` of the JDK the `jeka` launcher runs
    JeKa on (`JEKA_JDK_HOME`; else `JAVA_HOME` when `jeka.java.version` is
    not set; else `jeka.jdk.<version>`; else
    `jdks/<jeka.java.distrib>-<version>` in JeKa's cache, `temurin-21` by
    default), as the launcher reads those properties: an environment
    variable of that very name, a `key=value` line of the build's
    `jeka.properties`, its parents' while they have one, then
    `global.properties` (from the source of its `jeka` script 0.11.79,
    and observed with a JDK whose `net.properties` sets
    `jdk.httpclient.redirects.retrylimit`, picked each of these ways).
    The Windows launcher picks its JDK otherwise, and jvmup reads no
    `net.properties` for it;
  * Pants: only `-D` options in `[coursier].jvm_options` (Pants 2.34), from
    `pants.toml`, the rc files or `PANTS_COURSIER_JVM_OPTIONS` (see
    [Pants](supported-builds.md#pants)). Pants runs coursier with an empty
    environment, so not even `JAVA_TOOL_OPTIONS` reaches it;
  * bleep: none. Its native image does not read `JAVA_TOOL_OPTIONS`, and it
    takes `-D` options only on its command line, which jvmup cannot see
    (bleep 1.0.0-RC2: its sources and its networking documentation);
  * JBang and Kotlin scripts: no HTTP proxy from these properties. JBang
    (0.145.0) and Kotlin's `*.main.kts` (2.5.0) resolve with
    maven-resolver over Apache HttpClient through the `settings.xml`
    proxies of `~/.m2/settings.xml`, as Maven's native transport does
    (described above: the credentials once the proxy answered 407, an
    `http` proxy for `https` repositories too, in ISO-8859-1, so `€` goes
    as `?`), and ignore
    `-Dhttp(s).proxyHost`, whether it comes from `JAVA_TOOL_OPTIONS` or
    from their launchers' own variables, `JBANG_JAVA_OPTIONS` and
    kotlinc's `JAVA_OPTS` (observed through a logging proxy). jvmup does
    the same. Their connections take the JVM's `-DsocksProxyHost`, as
    Maven's do, to the repository and to a `settings.xml` proxy alike,
    with the host name resolved first, from `JAVA_TOOL_OPTIONS`,
    `JDK_JAVA_OPTIONS`, then the variable their launcher puts on `java`'s
    command line unquoted, then `_JAVA_OPTIONS`: `JBANG_JAVA_OPTIONS` for
    JBang, `JAVA_OPTS` for Kotlin scripts (`kotlinc`, which `kotlin` and
    `kotlinr` run). Each runner's variable reaches only its own
    repositories: jvmup marks each script's repositories with the runner
    that reads them (`client` in the [model](integration/model.md)) and
    looks them up through that runner's SOCKS proxy (observed with JBang
    0.145.0 and Kotlin 2.5.0, `kotlin` and `kotlinc -script`, through a
    logging SOCKS proxy). Both variables are split at white space, with
    their quotes kept. On Windows `jbang.cmd` and `kotlinc.bat` put them
    on `java`'s command line unquoted, and jvmup splits them as the `java`
    launcher does, while `jbang.ps1` passes `JBANG_JAVA_OPTIONS` to `java`
    as one argument (0.145.0), so the JVM reads it as a single option
    (from the scripts; not run on Windows). With `JBANG_USE_NATIVE=true`
    (exactly; `jbang.ps1` also takes `TRUE`) the `jbang` script runs
    JBang's native binary when one sits beside it
    (`jbang.bin-<os>-<arch>` or `jbang.bin`, `.exe` on Windows, as in the
    platform downloads from 0.141.0), else `jbang.jar` on a JVM as above.
    The native binary reads none of the JVM's variables, not even
    `JAVA_TOOL_OPTIONS`: only `JBANG_JAVA_OPTIONS`, itself, split at
    white space (space, tab, line breaks, `\v`, `\f`) with quotes kept,
    each word that starts with `-D` (JBang 0.140.0 and later; an earlier
    binary reads none, and scripts before 0.133.0 never run it). A
    `-Duser.name` there does not change the SOCKS user, which stays the
    login name. jvmup follows the `jbang` on `PATH`, symbolic links
    resolved: with the binary beside it, jvmup reads the options as the
    binary does (its version from `version.txt` or `jbang.jar`'s
    manifest), and with only `jbang.jar` beside it, as the JVM does. When
    it cannot tell, with no `jbang` on `PATH` or one with neither beside
    it (a version manager's shim), it reads the JVM's sources, which
    include `JBANG_JAVA_OPTIONS`, so neither proxy is lost, and warns
    (the binary observed with JBang 0.145.0 for macOS through logging
    SOCKS proxies; the Windows names from `jbang.cmd` and `jbang.ps1`);
  * the Clojure CLI: the same as JBang. It (1.12.8.1686, tools.deps 0.33)
    resolves with maven-resolver over Apache HttpClient through the
    `settings.xml` proxies of `~/.m2/settings.xml`, an `http` proxy for
    `https` repositories too, with the credentials once the proxy answered
    407, in ISO-8859-1, and ignores `-Dhttp(s).proxyHost` from
    `JAVA_TOOL_OPTIONS` (observed through a logging proxy);
  * Leiningen: none. Leiningen (2.13.1) ignores `settings.xml` proxies and
    `-Dhttp(s).proxyHost`, and takes its proxy only from `http_proxy`
    (lower case; Windows ignores the case of variable names), for `http`
    and `https` repositories alike, and jvmup does the same:
    `https_proxy`, `HTTPS_PROXY` and `HTTP_PROXY` are not read for a
    Leiningen build. All of this was observed with Leiningen 2.13.1 through
    a logging proxy, and read in `leiningen.core.classpath` and
    maven-resolver 1.9.25's `DefaultProxySelector`:
    * **Host and port.** Leiningen reads the value with `java.net.URL`,
      again with `http://` in front when that fails (a value without a
      scheme, `proxy.example.com:3128`), and keeps its host and port; the
      port is 80 when none is given, whatever the scheme, and the proxy is
      always spoken to in plain HTTP.
    * **User and password.** They are taken as written, without
      percent-decoding, split at every `:`: the user before the first, the
      password up to the second (`u:p:q` sends `u:p`), and a user without a
      password sends `null` as the password. They go in ISO-8859-1 (`€` as
      `?`) only in answer to a 407, again on each new connection (Leiningen
      opened one for every request).
    * **A `/`, `?` or `#` in the user or password.** Leiningen takes what
      stands before that character for the host and port
      (`http://user/x:pw@proxy.example`): jvmup sends nothing through such
      a proxy, and its error leaves the value out.
    * **Hosts that go direct.** They come from `http_no_proxy`, else from
      `no_proxy`, split at `,` with `*` put before each entry (so
      `example.com` also covers `repo.example.com`, and an empty entry
      covers every host); the list is split at `|`, `*` matches any text
      and the whole host must match, case ignored. Nothing is trimmed: in
      `a, b` the second entry is ` b`, which no host matches.
    * **Values that stop Leiningen.** A value it cannot read stops it before
      it resolves anything, whatever the repository's host, and jvmup then
      fails every lookup: an `http_proxy` that is no URL even with
      `http://` in front (`proxy.example.com:abc`), or a host entry such as
      `(` that is no regular expression.
    * **Host entries are Java regular expressions.** Leiningen also reads
      what Go's `regexp` cannot: lookaround, backreferences, possessive
      quantifiers (observed: `(?=repo)…`, `r(e)p(o).cl\2jars.org` and
      `…or?+g` sent those hosts direct). jvmup fails every lookup for an
      entry Java rejects as far as it can tell without Java: parentheses or
      brackets that do not close (Java's classes nest), a stray `)`, a
      trailing backslash, an escape Java gives no meaning (`\i`) or that
      lacks what must follow it (`\x4`), and a `{` that is no `{n}`, `{n,}`
      or `{n,m}` with n up to m (`{x}`, `a{`, `a{2,1}`; observed: `{x}` and
      `a{` stop Leiningen with "Illegal repetition"; the rest checked with
      JDK 21's `java.util.regex`).
    * **Entries jvmup cannot read.** Any other entry Go cannot read matches
      no host, so the hosts it may name go through the proxy, and a warning
      names it: Leiningen may send them direct, or stop if Java cannot read
      it either (`\p{Foo}`). jvmup sends no repository credentials on that
      guess: while such an entry is set, a lookup of a plain `http`
      repository that would send its credentials through the proxy fails
      and names the entry; lookups without credentials, and `https` ones,
      whose credentials only the repository sees, go on.
    * **What the messages quote.** An entry is quoted only when the whole
      list has no `@`, `%`, `/`, `:` or `=` (but `(?:`, `(?=` and `(?<=`);
      any other list may hold a user and password, so the messages give the
      entry's place in it.
    * **A proxy Leiningen cannot connect to** (two `@`, a `file:` URL, port
      0 or out of range) fails only the lookups that go through it; hosts
      that go direct are still asked.

    Leiningen and the Clojure CLI take `-DsocksProxyHost` as JBang does,
    also to `http_proxy`'s proxy, from `JAVA_TOOL_OPTIONS`,
    `JDK_JAVA_OPTIONS`, then the variable their script puts on `java`'s
    command line unquoted (`LEIN_JVM_OPTS` for Leiningen, `CLJ_JVM_OPTS`
    for the Clojure CLI), then `_JAVA_OPTIONS` (observed with the `lein`
    script of 2.13.1 and the `clojure` script of 1.12.8.1686 through a
    logging SOCKS proxy).

  Later sources override earlier ones.
* **Mill, scala-cli, Pants and Bazel** also run coursier's own proxy setup,
  and so does jvmup (see [coursier's proxy
  setup](#coursiers-proxy-setup)). sbt and bleep do not run it.

### How the JVM properties are used

jvmup uses them as the JDK's proxy selector reads them, which Gradle and
coursier use (read in the JDK 17 and 21 sources, and checked with JDK 21,
Gradle 9.9 and sbt 1.9 and 1.13 through a logging proxy):

* An https repository uses `https.proxyHost`, else the legacy `proxyHost`,
  else the SOCKS proxy `socksProxyHost`; an http repository the same with
  `http.proxyHost`.
* The port is the matching `https.proxyPort` or `http.proxyPort`, then
  `proxyPort` (for `proxyHost`, the other way round), else 443 or 80. A
  SOCKS proxy uses `socksProxyPort`, else 1080. Ports are read as Java
  reads integers: `0x50` and `#50` are hexadecimal, `010` is octal, and a
  value that is not a number, or 0, counts as missing. A port below 0 or
  above 65535 makes the JVM fail every request through that proxy, and
  jvmup fails the lookup too, naming the property.
* Hosts in `http.nonProxyHosts` go direct. The JDK always adds its defaults
  (`localhost|127.*|[::1]|0.0.0.0|[::0]`) unless the property is set but
  empty. Entries match the whole host name, case ignored; `*` is a
  wildcard only at the start or the end (`*.corp`, `10.*`, `*corp*`),
  and nothing is trimmed. An IPv6 host is written with brackets (`[::1]`).
  A CIDR range such as `169.254/16`, which macOS puts in the list, names no
  host, so it does not keep `169.254.1.1` direct, in the JDK or in jvmup.
* `socksProxyHost` also applies to every connection the JVM opens directly,
  unless `socksNonProxyHosts` names its host. So a host in
  `http.nonProxyHosts` still goes through the SOCKS proxy when both kinds
  of proxy are set.
  * Gradle's HTTP client opens plain sockets: the connection to an HTTP
    proxy goes through the SOCKS proxy too, and a repository without an
    HTTP proxy uses SOCKS unless `socksNonProxyHosts` names it.
  * sbt, Mill and the other tools (coursier's URLConnection) connect to an
    HTTP proxy directly, and a repository with only a SOCKS proxy goes
    direct only when it is in both lists.
* `socksProxyVersion=4` makes it a SOCKS4 proxy, which needs an IPv4
  address. As in the JDK, jvmup resolves the host itself and sends a SOCKS
  proxy its address (the first IPv4 one); a SOCKS5 proxy gets the host
  name only when it cannot be resolved.
* A proxy that answers the SOCKS5 greeting with another version gets a
  SOCKS4 request on the same connection, from the JDK and from jvmup.
* The SOCKS user id (SOCKS4) and user name (SOCKS5) is your login name,
  or `-Duser.name` when the JVM starts with it. For Gradle only
  `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS` and `_JAVA_OPTIONS` count, also
  when jvmup reads the properties of
  Gradle's JVM: its daemon sets `-Duser.name` from `org.gradle.jvmargs`,
  `GRADLE_OPTS` or `systemProp.user.name` after the JVM started, and the
  JDK keeps the login name (checked with Gradle 9.9.4, with and without
  the daemon).
* A host is used as written. A host with white space around it, such as
  `systemProp.https.proxyHost=proxy.example.com ` with a trailing space,
  cannot be resolved, so the JVM fails every request through that proxy;
  jvmup fails the lookup too, naming the property (checked with JDK 21 and
  Gradle 9.9.4).
  An empty value counts as not set.

Proxy credentials:

* Gradle sends `http(s).proxyUser` and `http(s).proxyPassword` to the
  proxy at `http(s).proxyHost` and the port it reads from
  `http(s).proxyPort`, and so does jvmup. Gradle trims these values and
  reads the port with `Integer.parseInt`: a port that is not a decimal
  number, or not set, counts as 80 (`http.`) or 443 (`https.`). So
  `-Dhttps.proxyPort=0xC38` routes through port 3128, as the JDK reads it,
  but the credentials are kept for port 443 and not sent, and the same
  for a port that only the legacy `proxyPort` sets; a 407 then says so.
  The credentials go to whichever proxy is at that host and port, also for
  the other scheme or a legacy `proxyHost`, and `https.` ones win over
  `http.` ones there (checked with Gradle 9.9.4 through a logging proxy).
* They go with the bytes the tool sends (`Proxy-Authorization`), on a
  CONNECT tunnel too:
  * Gradle (9.9.4) US-ASCII, every non-ASCII character `?`;
  * Maven 3.9 and later (3.9.11, 3.10.3) ISO-8859-1, or the
    `credentialEncoding` of [Maven's resolver
    options](#non-ascii-characters-on-the-wire);
  * Maven 3.8 (3.8.8) and Maven with the Wagon transport US-ASCII;
  * Mill (1.4.1) and scala-cli (1.19.0), through the JDK, ISO-8859-1, and
    UTF-8 once the proxy's 407 challenge asks for `charset="UTF-8"` (of
    several Basic challenges, the last one, as `HttpURLConnection` keeps
    it):
    * The JDK answers each 407 in that 407's charset and keeps it for the
      next requests: after a 407 for UTF-8, a later 407 that names no
      charset is answered in ISO-8859-1 again (observed with JDK 21 and 25,
      `HttpURLConnection` and `HttpClient`, through a logging proxy).
    * For Mill, scala-cli, Pants and Bazel, jvmup answers a 407 to
      credentials it sent once more only when that 407's charset changes
      their bytes, never the same bytes twice in a row, where the tools
      repeat them while the proxy keeps refusing.

  Gradle and Maven ignore the charset. Credentials in `HTTPS_PROXY` or
  `HTTP_PROXY` are jvmup's own and go as UTF-8; Leiningen's `http_proxy`
  is read as Leiningen reads it (above).
* Gradle sends them only in answer to the proxy's 407, on a CONNECT
  tunnel too, and only when the 407 asks for Basic authentication as
  Apache HttpClient 4.5 reads it (`Basic realm="p` with no end quote is
  answered, `Negotiate, Basic realm="p"` in one header is not). It keeps
  the proxy's answer for the later requests of a repository with
  credentials of its own (a username and password, or an HTTP header), and
  waits for a new 407 at each request to a repository without, or with
  only a user and password in its URL (observed with Gradle 9.9.4 through
  a logging proxy). An HTTP header counts without an
  `HttpHeaderAuthentication` too, when Gradle does not send it, also one
  without a value (observed with Gradle 8.5 and 9.9.4). Gradle keeps the
  answer only within one dependency resolution: the first request of the
  next configuration it resolves waits for a 407 again (observed with
  Gradle 8.5 and 9.9.4 through a logging proxy, two configurations in one
  build). jvmup has no resolutions, and keeps the answer per repository
  name and URL for all its lookups, so a proxy sees fewer 407s from jvmup
  than from Gradle; the credentials sent, and whether a lookup succeeds,
  are the same. A proxy that never asks never sees them, and a 407 it does
  not answer says why.
* A proxy that refuses the credentials it asked for gets them once from
  jvmup (once more only when a 407 changes their charset); the tools
  repeat the same bytes, which cannot change the proxy's answer, and fail
  as jvmup reports the 407:
  * Mill, scala-cli and coursier: coursier's proxy setup installs an
    `Authenticator` that answers every time (coursier 2.1.25), so the
    JDK's `HttpURLConnection` makes 20 requests, or 20 CONNECTs, before it
    gives up with `Server redirected too many times (20)`, and coursier
    tries a file again (observed with scala-cli 1.20.0 through a logging
    proxy, on `http://` and over a CONNECT tunnel);
  * Bazel's maven resolver answers from `~/.netrc` every time, so the
    JDK's `HttpClient` repeats them up to its limit of 3 retries ("too many
    authentication attempts"), and rules_jvm_external then retries the
    request up to 3 times (read in rules_jvm_external 7.2's
    `HttpDownloader`);
  * the JDK's `HttpURLConnection` also resends a cached value once more
    after the proxy refused it, before it asks again (observed with JDK
    21 and 25).
* Mill, scala-cli, Pants and Bazel send what coursier's proxy setup gives
  (next section), through the JDK's `HttpURLConnection`: never with the
  first request, only in answer to the proxy's 407, already in the charset
  it asks for, and then with every later request through that proxy, to
  any repository, as long as the proxy takes them (the JVM's
  authentication cache, keyed by the proxy's host and port; a proxy that
  refuses a tunnel after taking them counts as taking them). A proxy that
  never asks never sees them. jvmup does the same (observed with Mill
  1.4.1 and scala-cli 1.20.0, and JDK 21 and 25 for plain requests and
  CONNECT, through a logging proxy; Bazel with rules_jvm_external 6.7 on
  Bazel 8.9.0 and 9.3.3; Pants not checked on the wire). Maven's
  Wagon sends them with every request; Gradle waits for the 407, as the
  bullet above says.
* The JDK keeps the charset a proxy took the credentials in, with them.
  When the proxy rejects them, it drops both and answers that 407, and
  each later one, in the charset its own Basic challenge asks for: UTF-8
  rejected, ISO-8859-1 taken, then ISO-8859-1 with every later request
  (observed with `HttpURLConnection` and the JDK's `HttpClient`, which
  rules_jvm_external's maven resolver uses, of JDK 21 and 25 through a
  logging proxy; CONNECT with `HttpURLConnection` only). jvmup does the same, each request
  from the 407 it got, never from what another request met meanwhile. The
  JDK sends rejected credentials again up to its retry limit:
  `HttpURLConnection` asks its Authenticator again after each 407 and
  stops after `http.maxRedirects` requests in all (20 by default), and
  the JDK's `HttpClient` after `jdk.httpclient.auth.retrylimit` retries (3
  by default: five requests, then `too many authentication attempts`;
  observed with JDK 21 and 25 through a proxy that rejects everything,
  plain and CONNECT). jvmup sends rejected credentials once more only
  when the new charset changes their bytes, and does not send the same
  bytes up to 19 more times. A proxy that takes the same bytes on a later
  try, after a passing failure, or that asks again in another charset
  after the first retry, lets the build tool's lookup through where
  jvmup's fails.
* The JDK sends Basic proxy credentials on an https tunnel only when
  `jdk.http.auth.tunneling.disabledSchemes` does not name `Basic`, and to
  an http repository when `jdk.http.auth.proxying.disabledSchemes` does
  not. The first names `Basic` by default, but coursier's proxy setup
  removes it when it has credentials and the property is not set. So a
  `-Djdk.http.auth.tunneling.disabledSchemes=Basic` you set keeps Mill and
  Bazel from sending the credentials, and jvmup too; a 407 then says so
  (checked with Mill 1.4.1 and coursier 2.1.24). scala-cli ignores the
  property and always sends them (checked with scala-cli 1.19.0); jvmup
  takes Pants' native coursier to do the same (not checked). Gradle's HTTP
  client ignores it too (checked with Gradle 9.9.4). The same properties
  can disable the other schemes: a proxy that offers Digest and Basic gets
  Digest from the JDK, but Basic, in the charset its Basic challenge asks
  for, when the property names `Digest`. For Mill and Bazel jvmup reads the
  proxy's 407 the same way, and sends the credentials once more as UTF-8
  when that Basic challenge asks for it (observed with JDK 21 and 25
  through a logging proxy). The JDK splits the list at commas and the
  white space around them, so `Basic, Digest` names both, but in
  ` Digest` the leading space stays and names no scheme.
* When a proxy or repository also offers `Negotiate` or `Kerberos`, the
  JDK answers with that only when it can start a Kerberos context: a
  Kerberos login (a ticket) and a KDC to ask. Without one it reads the
  other challenges as if those were not there (observed with JDK 21 and
  25). jvmup does the same and cannot send Negotiate, so when the build's
  JVM has a Kerberos login it may authenticate where jvmup's Basic
  credentials are refused.
* `-Dhttp.auth.preference` changes that order: when the proxy or
  repository offers the scheme it names (any case; `spnego` and `kerberos`
  name Negotiate), and the disabled schemes above do not name it, the JDK
  answers that one first. So `basic` gets Basic from a proxy or repository
  that also offers Digest, and `negotiate` picks Negotiate without looking
  for a Kerberos login, which then sends nothing (observed with JDK 21 and
  25, Mill 1.4.1 and Ivy 2.6.0 through a logging proxy and repository).
  jvmup reads it as the JDK does, for Mill and Bazel's coursier and for
  Ivy over the JDK (Ant, Groovy Grape, sbt with `useCoursier := false`),
  from the same places as the proxy properties; a scheme it cannot send
  gets nothing, and the error names the scheme the JDK answers in place
  of Basic (Digest, NTLM or the preferred one). scala-cli's native launcher ignores
  the property (checked with scala-cli 1.20.0), and jvmup takes Pants'
  native coursier to do the same (not checked); so does Ivy over Apache
  HttpClient, which prefers Digest, then Basic (checked with Ivy 2.6.0
  and HttpClient 4.5.14).
* Ivy (Ant, Groovy Grape, sbt with `useCoursier := false`) answers a
  proxy its own way. Over the JDK, its Authenticator gives
  `-Dhttp.proxyUser` and `-Dhttp.proxyPassword` (empty when not set), as
  written, for http and https repositories alike, unless the user is blank;
  never `-Dhttps.proxyUser`. The JDK sends them as for coursier above:
  after the proxy's 407, in the charset it asks for, then with every
  request through that proxy; not through a tunnel while
  `jdk.http.auth.tunneling.disabledSchemes` names `Basic`, as it does by
  default. Over Apache HttpClient (Ant), Ivy ignores those properties and
  answers with its own `<credentials>` entry for the proxy's host, in lower
  case, and the realm of the proxy's Basic challenge, in US-ASCII, only for
  a repository whose host it has an entry for (as the URL writes it), and
  again for each request, a tunnel included (observed with Ivy 2.6.0 over
  JDK 21 and 25 and over HttpClient 4.5.14 through a logging proxy; sbt's
  Ivy reads the same properties, by its bytecode). jvmup does the same for
  the repositories Ivy reads, and a 407 says why nothing was sent.
* sbt's coursier sends none of these properties' credentials, and neither
  does jvmup. Of Maven, only 3.10's native transport sends them (see
  [Proxies](#proxies)). Tools not named in this list send none.
* No tool sends `java.net.socks.username` and `java.net.socks.password`:
  the JDK does not read them, although its documentation says it does. A
  SOCKS5 proxy that asks for a user name and password gets your user name
  and an empty password, from the JDK and from jvmup.

### coursier's proxy setup

Mill 1.1 and later (its launcher and its daemon), scala-cli and coursier's
own launcher run coursier's proxy setup (`coursier.proxy.SetupProxy`) when
they start (checked with Mill 1.4.1, scala-cli 1.19.0 and coursier 2.1.24;
Mill 1.0 does not run it, and sbt carries it but does not run it). Pants
and Bazel's rules_jvm_external resolve with coursier's launcher, so they
run it too. bleep uses coursier as a library and does not. jvmup does the
same for these builds:

* It reads one `settings.xml`: in `$CS_MAVEN_HOME`, else `$MAVEN_HOME`
  (not its `conf` folder), else the `cs.maven.home` or `maven.home` Java
  property, else `~/.m2`. If the first of these that is set has no
  `settings.xml`, no file is read. There is no merging with other settings
  files, no `${...}` and no password decryption.
* Every active proxy with a `host`, in order, sets `http.proxyHost` and
  `https.proxyHost`, their ports, users and passwords, and
  `http.nonProxyHosts`, over any `-D` options. The last one wins, and keeps
  what an earlier one set and it does not. Values are used as written, not
  trimmed.
* The `username` and `password` go to the proxy only when its `protocol` is
  `http`: coursier compares the protocol with the one the JDK asks for,
  which is always `http`. Without a `protocol` (coursier's default is
  `https`) no credentials are sent, and Mill fails with HTTP 407 as jvmup
  does. The same rule applies to `-Dhttp.proxyUser` and
  `-Dhttp.proxyPassword`: they are sent to the proxy at `http.proxyHost`
  and `http.proxyPort` (80 by default), whichever property chose it.
  `-Dhttps.proxyUser` and `-Dhttps.proxyPassword` go, the same way, to the
  proxy at `https.proxyHost` and `https.proxyPort` (443 by default) only
  with `-Dhttps.proxyProtocol=http`: with only the four `https.` proxy
  properties, Mill answers the 407 of a CONNECT with nothing, also when
  `jdk.http.auth.tunneling.disabledSchemes` allows Basic, and with the
  credentials once `https.proxyProtocol` is `http` (checked with Mill 1.4.1
  through a logging proxy). jvmup does the same, and its 407 error says
  why nothing was sent.
* A `settings.xml` it cannot read, or that is not XML, stops Mill,
  scala-cli and coursier when they start. jvmup fails every lookup the same
  way, naming the file, as it does for a Maven settings file it cannot
  read: `Mill stops when it starts: /home/me/.m2/settings.xml, which
  coursier's proxy setup reads, is not valid XML or cannot be read`. A
  file in an encoding jvmup does not read (UTF-16, `windows-1252`) is
  skipped with a note instead.
* When no proxy user is set, the proxy of scala-cli's configuration is used
  instead, also with no `nonProxyHosts`:

  ```sh
  scala-cli --power config httpProxy.address http://proxy.example.com:3128
  scala-cli --power config httpProxy.user value:me
  scala-cli --power config httpProxy.password env:PROXY_PASSWORD
  ```

  The user and password may be `value:`, `env:` or `file:` secrets; jvmup
  does not run `command:` ones, and then uses no scala-cli proxy. The
  configuration file is the one of [scala-cli's
  `repositories.mirrors`](#coursier-mirrors). A file that is not JSON, a
  user or password without one of these prefixes, or, with an address, an
  address without a host, a variable that is not set or a file that
  cannot be read stops Mill and scala-cli when they start, and jvmup fails
  its lookups the same way.

**Pants** runs coursier's native launcher (2.1.24 by default) with an empty
environment (read in the Pants 2.34 sources; the native launcher was not
run). So `CS_MAVEN_HOME`, `MAVEN_HOME`, `SCALA_CLI_CONFIG`,
`COURSIER_MIRRORS`, `COURSIER_CONFIG_DIR`, `COURSIER_CREDENTIALS` and the
`XDG_*` folders are not used, by coursier or by jvmup: the settings file is
`~/.m2/settings.xml`, unless `[coursier].jvm_options` sets
`-Dcs.maven.home` or `-Dmaven.home`; the scala-cli configuration is the
default one, unless it sets `-Dscala-cli.config` ([in a file of your
own](#project-scala-cli-config)); and the mirror and
credential files are those of coursier's default config folder, unless it
sets `-Dcoursier.mirrors`, `-Dcoursier.mirrors.extra` or
`-Dcoursier.config-dir`.

#### Bazel

**The environment.** rules_jvm_external reads the variables of its
repository rule, which Bazel builds from its own environment and the
`.bazelrc` files, and jvmup does the same (checked with Bazel 7.7.3,
8.9.0 and 9.3.3):

* The rc files are `/etc/bazel.bazelrc` (`%ProgramData%\bazel.bazelrc` on
  Windows), the workspace's `.bazelrc` and `~/.bazelrc`, with their
  `import` and `try-import` lines (`%workspace%` is the workspace; Bazel
  reads a relative path from the folder it runs in, which jvmup takes to
  be the workspace). `try-import-if-bazel-version CONDITION PATH`
  (Bazel 8.7 and later, added in 0.17.0; checked with 8.9.0 and 9.3.3, while 7.0.2 and
  7.1.2 ignore the line) imports PATH when the Bazel version (below)
  meets CONDITION: `<`, `<=`, `>`, `>=`, `==` or `!=` a semantic version,
  or `~8` (any 8.x) or `~9.3` (any 9.3.x). When the exact version is not
  known (none is set, or Bazelisk's `8.x`, `latest` or a commit) and
  PATH exists,
  every lookup fails with that reason, as the file could change the
  `HOME`, proxies or credentials of the lookups; set an exact version in
  `.bazelversion` or `USE_BAZEL_VERSION`. A missing PATH changes nothing,
  and a known Bazel before 8.7 skips the line (`7.x` too: 7.7.3, the
  latest 7, ignores it).
* Their `always`, `common` and `build` lines apply, in that order across
  the files (so a workspace `build` line wins over a home `common` one;
  Bazel before 6.3 skips the `always` lines, checked with 5.4.1, 6.0.0,
  6.1.2, 6.2.0, 6.5.0 and 7.0.2),
  each in file order, with `--config=name` expanding the `common:name`
  and then the `build:name` lines where it stands, as often as it is
  named. `fetch` and `sync` lines do not apply to a build, and a line with
  no options (`build:corp` alone) does not define its config (checked
  with Bazel 9.3.3: `Config value 'corp' is not defined`). The words are
  read as Bazel reads them: a `\` at the end of a line joins the next
  line with nothing in between, single and double quotes group a word, a
  `\` takes the next character as it is (in quotes too), `""` is no word,
  and a `#` outside quotes ends the line, also inside a word.
* With `--enable_platform_specific_config` (its last value in that
  order; off by default in Bazel 7, 8 and 9; added in 0.17.0), the lines of the OS's
  config (`common:macos` and `build:macos`, or `linux`, `windows`,
  `freebsd`, `openbsd`) apply where that last value stands.
* Where Bazel stops, every lookup fails with Bazel's reason: a missing
  `import`, an import loop, an import line with the wrong number of words
  or a condition Bazel cannot read, a `--config` that no line defines, a
  config that expands to itself (`Config expansion has a cycle`), and
  `--config name` as two words inside a config's lines. Past what jvmup
  reads (1000 imported files, 64 MiB of rc files, or configs that expand
  to 65536 options, as configs that keep naming the next one twice do),
  every lookup fails too, as part of the options could send other
  credentials or proxies than all of them.
* A stop of the whole build (the `.bazelrc` files above, Bazelisk, the
  `.netrc` of Bazel's archive downloads, a lock file Bazel refuses) is
  one error of the report, and every dependency is unchecked with it,
  also those a BOM manages, which are otherwise reported as managed.
  jvmup looks nothing up then. When there are several, the report names
  the first in Bazel's order: Bazelisk, the `.bazelrc` files (which
  Bazel's client reads before the server reads the lock file), the lock
  file, then the archive downloads; `check --model` too, whose model
  keeps the lock file's stop.
* `--repo_env=NAME=VALUE` sets a variable, `--repo_env=NAME` takes the
  value of Bazel's environment if it has one, and `--repo_env==NAME`
  removes it (Bazel 9). Before Bazel 9 `--action_env=NAME=VALUE` sets it
  too, with `--repo_env` winning whatever the order; Bazel 9 ignores
  `--action_env` here unless
  `--noincompatible_repo_env_ignores_action_env` is set, and Bazel 8 does
  too with `--incompatible_repo_env_ignores_action_env`.
  With `--experimental_strict_repo_env` (Bazel 8.6 and later; added in
  0.17.0) the rules
  inherit only `PATH` (and `PATHEXT` on Windows) and what `--repo_env`
  names, so `HOME`, `NETRC`, `COURSIER_OPTS` and the proxy variables are
  unset unless `--repo_env` passes them (checked with Bazel 9.3.3): no
  `~/.netrc` credentials for the coursier resolver then.
* The Bazel version is the one Bazelisk picks (checked with Bazelisk
  1.31.0): `USE_BAZEL_VERSION`, else the first line of the nearest
  `.bazelversion` (in the workspace or, from 0.21.0, a folder above it),
  else `USE_BAZEL_FALLBACK_VERSION`. Each of the two settings is the
  first non-empty value of the environment, the nearest `.bazeliskrc` (in
  the workspace or, from 0.21.0, a folder above it) and `~/.bazeliskrc`
  (`USE_BAZEL_FALLBACK_VERSION` there from 0.21.0); in a `.bazeliskrc`
  the last line of a key wins (from 0.21.0), also an empty one, which
  falls through to the next file. An empty first line of `.bazelversion`
  falls through to the fallback; from 0.21.0 the line, like the
  environment value, is otherwise taken as it stands, not trimmed.
  `USE_BAZEL_FALLBACK_VERSION` is `silent:`, `warn:` or `error:` and a
  version, a bare version being `silent:`, and an empty version the
  latest; `warn:` adds Bazelisk's warning to the report (from 0.21.0),
  also when Bazelisk or Bazel then stops, as Bazelisk logs it first.
  With `error:`, or another mode, Bazelisk runs no Bazel and every lookup
  fails with its reason (from 0.21.0), as it does when a `.bazeliskrc` or
  `.bazelversion` it finds cannot be read (or a first line over 64 KiB).
  A version that is an absolute path, or a path in the home folder
  (`~/bin/bazel`), is a local Bazel binary of a version jvmup cannot
  tell; any other version is `fork/version`, so with more than one `/`
  (a URL, for example) Bazelisk runs no Bazel and every lookup fails
  with its reason (`could not parse version with more than one slash`),
  as it does for `~user/...`, which Bazelisk cannot expand.
  When none is set jvmup takes
  the latest, as for `latest`, `last_rc`, `last_green` and `rolling`. An
  exact version (`8.4.2`, `8.0.0rc3`,
  `5.0.0-pre.20210317.1`) or a series (`8.x`, `8.*`), with an optional
  `fork/`, gives the major version; a commit, `latest-N` or another name
  does not, and every lookup fails where that matters: an `--action_env`
  (which reaches the repository rule before Bazel 9) without
  `--[no]incompatible_repo_env_ignores_action_env`, a non-ASCII value
  jvmup reads, or a non-ASCII `~/.netrc` for the coursier resolver. Set
  an exact version then. These messages show the version without the
  user information of a URL in it. Bazel before 8 passes a non-ASCII
  value on with each UTF-8 byte read as an ISO-8859-1 character (`é` reaches coursier
  as `Ã©`; observed in `http_proxy`, `COURSIER_OPTS`, `JAVA_TOOL_OPTIONS`
  and `JDK_JAVA_OPTIONS` with Bazel 6.5.0 and 7.7.3), and jvmup does the
  same.
* From Bazel 9 (added in 0.17.0) the files `BAZELRC` names, separated by
  commas, come after
  `~/.bazelrc` (a relative path from the workspace; checked with 9.3.3);
  one that cannot be read stops Bazel, and every lookup. With `BAZELRC`
  set and a Bazel version that does not tell, or an `--action_env==NAME`
  that reaches the repository environment (which jvmup does not model),
  jvmup cannot tell that environment: it warns, sends no `~/.netrc` or
  coursier credentials for the build, and a dependency not found is
  unchecked.
* Command-line options and `--bazelrc` are not seen.

**The coursier resolver** (the default): rules_jvm_external runs
coursier's `coursier.jar` with `java -jar`, adding `COURSIER_OPTS` (from
3.2) and JVM options it makes of the proxy variables (evaluated with
Bazel 9.3.3 for rules_jvm_external 2.9, 3.1, 4.1, 4.2, 4.3, 5.0 and 7.3,
and checked through a logging proxy with 4.5, 5.0, 5.3, 6.0 and 6.7).
`_JAVA_OPTIONS` of the repository rule's environment wins over all of
them, as the JVM reads it after its command line; Bazel's client passes
it on, as it does `JAVA_TOOL_OPTIONS` and `JDK_JAVA_OPTIONS`, and only
its own server ignores the three (`blaze.cc` in 8.4.2; observed with
Bazel 8.4.2 and rules_jvm_external 6.7 through a logging proxy: an
`-Dhttp.proxyHost` in `_JAVA_OPTIONS` wins over the one in
`COURSIER_OPTS`).
jvmup reads the rules_jvm_external version from `bazel_dep` and
`single_version_override` in `MODULE.bazel`, or from the `http_archive`
(`strip_prefix` or URL) or `git_repository` (`tag`) of `WORKSPACE`, and
takes the latest when it cannot tell. `jvmup export` records it as
`rulesJvmExternal`, so `check --model` follows the same version (a model
written without it takes the latest).

Bazel picks a later version than the root module's `bazel_dep` when another
module asks for one; jvmup takes the version Bazel selected from
`MODULE.bazel.lock` (added in 0.17.0) when the root module has that
`bazel_dep` (other modules pull rules_jvm_external in too, so the lock file
of a `WORKSPACE` build names one it does not use) and a lock file (the
root's dependency in `moduleDepGraph` for Bazel 7.0 and 7.1, else the
version whose `source.json` the lock file records; checked against `bazel
mod graph` with Bazel 7.1.2, 7.7.3, 8.9.0 and 9.3.3). An override wins over
it, and a locked version older than the `bazel_dep` is out of date: jvmup
warns and takes the `bazel_dep`.

* Bazel 7.0 and 7.1: jvmup also takes as out of date a `moduleDepGraph`
  whose `moduleFileHash` or `localOverrideHashes` no longer match the
  SHA-256 of `MODULE.bazel` or of a `local_path_override` module's
  `MODULE.bazel`, or whose `flags` differ from the resolution options of
  the `.bazelrc` files (`--registry`, `--override_module`,
  `--allow_yanked_versions`, `--ignore_dev_dependency`,
  `--check_direct_dependencies`, `--check_bazel_compatibility`) and
  `BZLMOD_ALLOW_YANKED_VERSIONS` (Bazel 7.0.2 and 7.1.2 then resolve again;
  checked with 7.1.2: `common --ignore_dev_dependency` makes the lock file
  "no longer up-to-date"; boolean options take Bazel's values, `true`, `t`,
  `yes`, `y` or `1` in any case). With `--lockfile_mode=error` Bazel 7.0
  and 7.1 stop at such a lock file, also when an override sets the
  rules_jvm_external version, and so does every lookup, with Bazel's
  message; with `--lockfile_mode=off` jvmup does not use the lock file.
* Bazel 6 reads the lock file only with `--enable_bzlmod` and
  `--lockfile_mode=update` or `error` (`off` is its default, but in 6.3.0):
  6.4 to 6.6 read schema 3 as 7.0 does, and name it "Lock file" in their
  messages (checked with 6.5.0); 6.0 and 6.1 have none, and 6.2 and 6.3
  read any schema, which jvmup does not model: it warns and takes the
  `bazel_dep`. Bazel 5 and older have no lock file either (Bazel 5.4.1
  ignores even a broken one).
* Each Bazel release reads only the lock file schema of its own
  (`lockFileVersion`: 3 for 7.0, 6 for 7.1, up to 28 for 9.3): Bazel does
  not use another, and with `--lockfile_mode=error` it stops at one, as
  every lookup does then. With `--incompatible_use_plus_in_repo_names` in
  the `.bazelrc` files, Bazel 7.3.1 to 7.7 read the schema after their own
  (14, not 13, for 7.7; 7.3.0 and Bazel 8 do not; checked with 7.3.0,
  7.3.1, 7.7.3 and 8.9.0). Bazel 8.8, 8.9 and 9.3 also take a file of their
  own schema for another when a repository its module extensions generate
  has no `repoRuleId`, or when it holds no JSON value (checked with 8.8.0,
  8.9.0, 9.2.0 and 9.3.3).

jvmup checks a file of the schema of Bazel 7.2 to 9.3 as that release reads
it (for a track, its newest release; checked with 7.2.1, 7.7.3, 8.0.0,
8.4.2, 8.7.0, 8.9.0, 9.1.0 and 9.3.3). Those releases stop at:

* a null module extension or repository, or a module extension without
  `generatedRepoSpecs`;
* a top-level `lockFileVersion` that is not an `int` in any of its
  occurrences;
* a map in it (`moduleExtensions`, an extension's eval factors,
  `generatedRepoSpecs`, `selectedYankedVersions`, and where the release
  reads them `facts` from 8.5, `factsVersions` in 8.8, 8.9 and from 9.2,
  and `recordedFileInputs`, `recordedDirentsInputs` and `envVariables` in
  7.2 to 8.7) that names a key twice (as Bazel compares keys: `@@//:a.bzl`
  is `//:a.bzl`, and from 7.3 a version's build metadata does not count)
  unless its first value was `null`, or holds `null` (other than in
  `envVariables`);
* a module extension without `bzlTransitiveDigest`, `usagesDigest`,
  `recordedInputs` (from 8.8 and 9.0) or the three maps above (7.2 to 8.7);
* a digest that is not Base64;
* a 7.x repository without `ruleClassName` or `attributes`;
* a null `repoRuleId` (8.0 and later) or one whose `.bzl` file is no label;
  and
* a value of the wrong JSON type: a map, extension or repository that is no
  object, a string that is an object or array (or `null` or a boolean, from
  8.8 and 9.0), a `recordedInputs` that is no array, a
  `recordedRepoMappingEntries` that is no array of a row, column and value
  (or names a row and column twice), `moduleExtensionMetadata`,
  `attributes` or a `facts` value that are no object, a `factsVersions`
  value that is no `int`.

Bazel crashes (an internal error, which it does not catch) at a key it
cannot read: an extension ID in `moduleExtensions`, `facts` or
`factsVersions` without `%`, whose `.bzl` file is no canonical label (with
a `~` in its repository name from 8.0, a `+` in 7.2) or whose isolation key
is no module and usage, and a module in `selectedYankedVersions` without
`@` or with a version Bazel cannot parse; jvmup stops with that.

Bazel before 7.6, and 8.0 and 8.1, stop instead at a version number beyond
Java's `int`, which later releases read up to an unsigned `long`. jvmup
does not check the syntax of recorded inputs or attribute values, a
non-ASCII character in a label (which Bazel before 9 refuses in part), nor
a map written as an array of pairs, which Gson also reads; nor does it
check schemas 3 and 6 (Bazel 7.0 and 7.1) or Bazel 6.

Bazel takes `lockFileVersion` from the file's text, as jvmup does: the
first `"lockFileVersion":` followed by digits anywhere in the file, also in
a nested object, with no space before the colon; without one it is -1. It
parses the JSON only when that is its own schema, and stops at a file it
cannot parse then, such as a merge conflict or a cut-off file, or at a
`lockFileVersion` beyond Java's `int` range (the first match, or the
top-level field), in every `--lockfile_mode` in which it reads the file:
jvmup stops with it, and so does every lookup. Bazel 6.4 to 7.1 crash at a
first match beyond the `int` range instead (checked with 6.5.0, 7.0.2 and
7.1.2).

With `--lockfile_mode=off` Bazel 7.0, 7.1 and 9.3 or later do not read the
file, while 7.2 to 9.2 do (checked with Bazel 7.0.2, 7.1.2, 7.2.1, 7.7.3,
8.9.0, 9.2.0 and 9.3.3). They check registry files against its
`registryFileHashes` as with `update`, and stop at a wrong hash, but never
update it (checked with 7.7.3 and 8.9.0 and a local HTTP registry), so
jvmup does not take the rules_jvm_external version it records.

With `--noenable_bzlmod` in the `.bazelrc` files Bazel 7 and 8 do not read
it, while 9.0 and later do (checked with 7.1.2, 7.7.3, 8.9.0, 9.0.0 and
9.3.3); when jvmup cannot tell the Bazel version, `--lockfile_mode=error`
then gives a warning, not a stop.

jvmup parses the file as Bazel's Gson parser does (checked with Bazel
7.7.3, 8.9.0 and 9.3.3).

* A byte order mark at the start, comments (`//`, `#`, `/* */`), unquoted
  or single-quoted names and strings, `=` or `=>` after a name, `;` between
  members or elements, a missing array element and control characters in
  strings pass.
* Bazel stops at anything but whitespace after the top-level object, at a
  top-level value that is no object, at a `registryFileHashes` that names a
  URL twice or holds `null`, and at a top-level `lockFileVersion` that Gson
  does not read as an `int` (a quoted `" 28 "` it does read, and so are the
  decimal digits of other scripts, such as `"٢٨"` or `"２８"`, but not those
  beyond the Basic Multilingual Plane, such as `"𝟐𝟖"`; checked with 7.7.3
  and 9.3.3).
* Bazel 7.2 and later crash at a `registryFileHashes` value that is neither
  64 hexadecimal digits, in any case, nor `"not found"`, also with
  `--lockfile_mode=off` where they read the file; Bazel 7.0 and 7.1 skip
  the field (checked with 7.1.2, 7.7.3, 8.0.0, 8.9.0 and 9.3.3). jvmup
  stops with that, and a `source.json` recorded as `"not found"` names no
  selected version.
* A file with no JSON value, only comments or `null`, crashes the releases
  without the check above in every mode in which they read it (checked with
  7.0.2, 7.1.2, 7.7.3, 8.7.0 and 9.2.0): jvmup stops with that.
* Other values of the wrong type in the fields jvmup reads make jvmup warn
  that it cannot read the file and take the `bazel_dep`.

jvmup knows the schema of each release from 6.0 to 9.3; with
`--lockfile_mode=error` and no exact version in `.bazelversion` or
`USE_BAZEL_VERSION`, every lookup fails (from 0.17.0). Without an exact
version and without `--lockfile_mode=error`, jvmup takes the `bazel_dep`,
with a warning, for a lock file that no Bazel the selector can mean reads:
one without `lockFileVersion`, or, for a Bazelisk track `N.x` or `N.*`, one
of an older schema than the newest release of Bazel N that jvmup knows, and
for `latest` or no version at all, than the newest release jvmup knows
(`bazelbuild/` before a version is Bazel's own, as for Bazelisk); and for a
lock file it cannot parse, which Bazel stops at when the schema is its own.
For another it keeps the lock file's version and, when that is above the
`bazel_dep`, warns that it cannot tell whether Bazel reads the lock file.

`jvmup export` records each of these lock file stops in the model as
`stop`, so `check --model` stops the same way: one report error, and every
dependency unchecked with it, BOM-managed ones too (a model from an older
jvmup has none and looks the dependencies up). When Bazelisk stops, `jvmup
export` still reads the lock file, for a Bazel version it cannot tell: with
`--lockfile_mode=error`, also when only the `BAZELRC` files the latest
Bazel reads give it or a `try-import-if-bazel-version` may, the model's
`stop` says that the version was not known, with Bazelisk's reason. `check
--model` reports Bazelisk's own stop while Bazelisk still stops, and the
model's once it does not; export the model again then.

A Bazel 7.2 or later lock file records no module hashes: it shows the
selection of the last Bazel run (Bazel drops the `source.json` of a version
it no longer selects when it next resolves; observed with 8.9.0), so after
editing `MODULE.bazel` run `bazel mod deps` before jvmup. jvmup keeps the
version such a lock file selects; when it is above the root module's
`bazel_dep`, it warns with both versions, as it cannot tell a raise from
another module from a stale lock file.

Command-line options are not seen. `-Dscala-cli.config` in
`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`, `COURSIER_OPTS` or `_JAVA_OPTIONS`
names the scala-cli configuration when `SCALA_CLI_CONFIG` is not set; what
the project's `.bazelrc` sets does [not name
one](#project-scala-cli-config).

* `https_proxy` (else `HTTPS_PROXY`) sets `https.proxyHost`, its port, user
  and password; `http_proxy` (else `HTTP_PROXY`) the `http.` ones, for
  http repositories only. The lower-case variable wins even when empty.
* The URL is split its own way: the user and password before the last `@`
  (a user without `:` is also the password), the host after it up to a
  `:`, and a path stays in the host when there is no port. Before 3.1 the
  port runs to the next `:` rather than the first `/`; before 4.1 a URL
  without `://` stops the rule, and jvmup fails the lookups with the same
  reason; before 2.9 only the host and port are read, and a URL without a
  port stops the rule too.
* `no_proxy` becomes `http.nonProxyHosts`, with `,` turned into `|` and
  `,.` into `|*.` (from 4.3 also a leading `.`). 4.2 to 4.5 put the list
  in quotes, which then belong to its first and last entries, so those
  never match (checked with 4.5).
* coursier sends `https_proxy`'s user and password to no proxy; it sends
  `http_proxy`'s to the same host and port, also for https repositories
  (checked with 4.5, 5.3 and 6.7).
* From 5.0 (coursier 2.1) coursier's proxy setup runs after these, so a
  `settings.xml` proxy replaces them (checked with 5.0, 5.3, 6.0 and 6.7).
  rules_jvm_external before 5.0 runs coursier 2.0, which has no proxy
  setup (checked with 4.5).

**The maven resolver** (`resolver = "maven"`, 6.1 and later) and **the
gradle resolver** (`resolver = "gradle"`, 6.8 and later) do not run
coursier. They resolve when the lock file is pinned (`bazel run
@maven//:pin`), and do not read the proxy variables, `settings.xml`
proxies or coursier's mirrors (checked with 6.7 and 7.2 through a logging
proxy and repository):

* The maven resolver before 7.1 uses no proxy at all, and neither does
  jvmup.
* From 7.1 it uses the JDK's HTTP client, and the gradle resolver uses
  Gradle: both take the proxy from the Java properties of the pin's JVM,
  that is, a later one winning, `JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`
  and `JVM_FLAGS` of the shell (the `java_binary` launcher puts
  `JVM_FLAGS` on the command line split at white space, quotes kept as
  they are), from 6.8 the repository rule's `JDK_JAVA_OPTIONS`, of which
  only the first word counts (rules_jvm_external puts it unquoted on the
  command line, so a second word stops the pin), then `_JAVA_OPTIONS` of
  the shell, which the JVM applies last (`JVM_FLAGS` and `_JAVA_OPTIONS`
  from the sources of rules_java 8.14.0 and Bazel 6.5.0 and a JDK 21 and
  25 run, not a pin; the `jvm_flags` of the resolver's target are not
  read). jvmup uses these, the gradle
  resolver's with Gradle's proxy rules. The maven resolver uses no SOCKS
  proxy and answers a proxy's 407 only from the `~/.netrc` entry of the
  proxy's host (its `account`, else its login, as the user); the JDK
  sends nothing through an https tunnel unless
  `-Djdk.http.auth.tunneling.disabledSchemes` leaves `Basic` out (observed
  with 7.2: credentials to an http repository's proxy, none on a
  CONNECT). jvmup does the same.
* Both resolvers send the proxy's credentials only after a 407 that asks
  for Basic authentication, read as for a 401 (see
  [~/.netrc](#1-netrc-bazel)): the maven resolver as
  ISO-8859-1, or UTF-8 when that Basic challenge has `charset="UTF-8"`, the
  gradle resolver as
  US-ASCII (`é` goes as `?`) whatever it asks for (observed with 7.2).
  Once a proxy accepted them, the maven resolver's JDK client sends them
  with every later request through that proxy to a URL of the same scheme,
  for every repository (its authentication cache is per proxy and scheme;
  observed with JDK 21's HttpClient), and jvmup does the same. The charset
  goes with them: after a 407 that asked for UTF-8 on an `http://`
  request, a CONNECT to an `https://` repository through the same proxy
  is answered in the charset of its own 407 (observed with JDK 21 and 25,
  `Basic` tunnelling enabled). Gradle keeps them for the later requests
  of a repository it has credentials for (a `~/.netrc` entry for its
  host), and sends them again only after a new 407 for each request to a
  repository without (it shares the proxy's answer only between the
  requests of a repository with credentials; observed with Gradle 9.9.4
  through a logging proxy); jvmup does the same.
  The repository's credentials follow the same rules (see
  [~/.netrc](#1-netrc-bazel)).
* The maven resolver looks everything up with one `HttpClient` of the JDK
  (`HttpDownloader` in 7.2), which keeps the credentials a proxy took for
  the whole client, apart for plain requests and for CONNECT tunnels:
  once the proxy took them, every later request of the same kind through
  it sends them at once, also for another repository (observed with JDK
  21 and 25 through a logging proxy that tunnels). jvmup does the same.
  The JDK keeps a tunnel's credentials only once a request through it got
  its response, not after a refused CONNECT (403, 502) or a tunnel that
  closed before it, and so does jvmup. When the proxy rejects credentials
  the client kept, it drops only those: credentials another request had
  taken meanwhile stay and go at once with the next request (observed
  with JDK 21 and 25 through a logging proxy that rejects one
  repository's request late). `HttpURLConnection` (coursier) tries the
  proxy's current entry again with the rejected request and drops it when
  the proxy rejects that too (observed the same way), and Apache
  HttpClient (Maven's native transport) drops its entry for the proxy
  whichever credentials were rejected (`authFailed` in 4.5.14). jvmup
  does the same.
  The gradle resolver keeps them per repository, as Maven's native
  transport does.

When the installs of a build use different resolvers, jvmup looks each
repository up as the resolver of the installs that list it does: with its
proxies, mirrors, credentials and encoding. A repository listed by
installs with different resolvers is looked up as coursier does, with a
warning, and only when the coursier, maven and gradle resolvers take the
same proxies to it (jvmup does not record which resolvers share it):
otherwise its dependencies are unchecked.

### Other JDK proxy settings

**`$JAVA_HOME/conf/net.properties`.** The JDK takes the proxy settings
that are not system properties (`http(s).proxyHost` and `Port`,
`proxyHost`, `socksProxyHost` and the rest, `http.nonProxyHosts`,
`socksNonProxyHosts` and the `jdk.http.auth.*.disabledSchemes`) from
`conf/net.properties` of its installation, and so does jvmup for the JDK
it knows the build tool ran on: Gradle's, sbt's and Mill's, which the
exporter reads inside their JVM, and Maven's, from `mvn -v` or else
`JAVA_HOME` (checked with Gradle 9.9.4, Maven 3.8.8 and Mill 1.0.0, 1.0.6
and 1.4.1 on a copy of JDK 21 whose `net.properties` names a proxy). Mill
1.1 and later run on a JDK of their own (`mill-jvm-version`, Zulu 25 by
default for Mill 1.4.1), unless `mill-jvm-version` is `system`; Mill 1.0.x
on `JAVA_HOME`. Gradle's proxy credentials and coursier's proxy setup read
system properties only, so a proxy that only `net.properties` names gets
no credentials from them. For the other tools, and with `--model`,
`net.properties` is not read. scala-cli's native launcher (Homebrew's)
reads none: a proxy in the `net.properties` of `JAVA_HOME` or of the
`java` on `PATH` is not used (checked with scala-cli 1.19.0). Bazel's
rules_jvm_external runs coursier on `JAVA_HOME`, else the `java` on
`PATH`, before 6.8, and from 6.8 when `RJE_COURSIER_USE_JAVA_HOME` is
set to anything (in the environment or a `--repo_env`); jvmup reads that
JDK's `net.properties`, following a `java` on `PATH` through its links to
the JDK (macOS's `/usr/bin/java` is not a link, so there none is read).
It finds that `java` as `repository_ctx.which` does: a file its owner may
execute in an absolute `PATH` entry, so a relative entry or a `java`
without the owner's execute permission is skipped (Bazel 8.0.0's
`StarlarkBaseExternalContext` and `UnixFileSystem`).
From 6.8 it otherwise runs coursier on Bazel's own JDK, whose
`net.properties` is the JDK's default: Bazel refuses an install base with
a changed file ("corrupt installation"), so there is nothing to read
(`_java_path` in rules_jvm_external's `coursier.bzl`, 6.7, 6.8 and 7.3).
It finds Bazel's java with the `test` command, so when the repository
rule's `PATH` holds no `test` (on Windows, no `test` or `test.exe` such
as Git's; a `test.cmd` or `test.bat` is not found, and only absolute
`PATH` entries count, as in Bazel 8.0.0's `repository_ctx.which`), it
takes `JAVA_HOME` or `PATH` as before 6.8, and jvmup does the same.
The same holds when Bazel has no java of its own (`bazel_nojdk`): `test
-f` looks for `external/bazel_tools/jdk/bin/java` in Bazel's output base,
and jvmup looks there too: the last `startup --output_base` of the
`.bazelrc` files, else the MD5 of the workspace's path in the output user
root (`startup --output_user_root`, else `_bazel_$USER` in
`$TEST_TMPDIR`, `$XDG_CACHE_HOME/bazel` or `~/.cache/bazel` on Linux,
`/var/tmp` on macOS; from Bazel 8.0.0's source). When that output base
holds no `external/bazel_tools` (Bazel has not run in the workspace
yet), or on Windows without
`--output_base` (where Bazel hashes the folder as Windows spells it,
not checked), jvmup takes Bazel's own release, which has the java.
On Windows the embedded java is `java.exe`, which `test -f …/java` may
not find even with a `test`; that was not checked (from the source; not
run on Windows).

Not used: `java.net.useSystemProxies` outside macOS.

A connection error, a timeout or HTTP 407 names the proxy and where it was
set, never its password: `(through proxy proxy.example.com:3128 from
settings.xml proxy corp)`, `(through proxy 127.0.0.1:3128 from
-Dhttps.proxyHost (Gradle's JVM), reached through SOCKS proxy
socks.example.com:1080 from -DsocksProxyHost (Gradle's JVM))`, or why none
was used.

## Local repositories

`file:` URLs (Gradle `mavenLocal()`, sbt `Resolver.mavenLocal`, a Maven
`file://` repository) are read from disk. The host must be empty or
`localhost`. On Windows, a drive letter may follow the scheme in any of
the usual forms (`file:/C:/repo`, `file:///C:/repo`, `file://C:\repo`).

## Repositories without metadata

Some repositories do not publish `maven-metadata.xml`. When it is missing,
`jvmup` reads the directory listing instead and takes the child directories
whose names start with a digit as versions. A repository that shows no
listings (it answers 400, 401, 403, 405 or 410 for the folder) does not have
the artifact, as for the build tool, which got a 404 for the metadata.

## Failing repositories

A repository that answers with an error (HTTP 401/402/5xx, timeout, network
failure) is reported once, grouped:

```
Error: company: metadata request returned HTTP 500 (after 5 attempts, as sbt 1.13.2 makes) (14 lookups, e.g. org.scala-lang:scala3-library_3; 3 results may be stale)
```

The dependency is still decided from the repositories that did answer, so
a newer version held only by the failed repository can be missed. Those
results keep their status (`outdated`, `current`) and counts, but name the
failed repository: the text report adds `(company failed)` to the
row, markdown adds it to the status, and JSON lists it in
`failedRepositories` (named as in the error line). The error line counts them as "results may be
stale"; it has no such note when no other repository answered (those
dependencies are `unchecked`). When a `settings.xml` mirror was asked
instead, the line names both: `private via mirror corp: …`. Use `--strict`
to exit 3 when any repository failed. See
[troubleshooting](troubleshooting.md) for common cases.

### Retries

For builds that resolve with coursier (sbt, Mill, scala-cli, bleep, Pants,
and Bazel with rules_jvm_external's coursier resolver), jvmup asks again
where the coursier of that tool's version does. What coursier repeats
changed between its versions:

| coursier | Tools | Asked again | Waits |
|---|---|---|---|
| 2.0.15 to 2.1.10 | sbt 1.5 to 1.10.4 (earlier sbt taken as the same), scala-cli up to 1.5.0, Pants up to 2.30, rules_jvm_external before 6.7 | a TLS failure, 3 more times | none |
| 2.1.13 to 2.1.24, 2.1.25-M13 to M19 | sbt 1.10.5 to 1.13.1, sbt-scalafmt's scalafmt-dynamic under any sbt, Mill 1.0.x, scala-cli 1.5.1 to 1.10, Pants 2.31 and later, rules_jvm_external 6.7 and later | nothing | |
| 2.1.25-M20 to M24 | Mill 1.1.0 to 1.1.6, scala-cli 1.11 to 1.13 | HTTP 5xx | 10 ms, doubling; coursier without end, jvmup 5 attempts |
| 2.1.25-M25 | sbt 2.0.0, scala-cli 1.14 | HTTP 5xx; a refused or reset connection, a TLS failure | 5 attempts: 10, 20, 40, 80 ms |
| 2.1.25-M26 | sbt 2.0.1 to 2.0.9, Mill 1.1.7 to 1.1.10, scala-cli 1.15 to 1.17 | as M25, and HTTP 429 | 5 attempts: 10, 20, 40, 80 ms, or `Retry-After` |
| 2.1.26 and later | sbt 1.13.2 and later 1.x, sbt 2.0.10 and later, Mill 1.3.0 and later, scala-cli 1.18.0 and later, bleep | HTTP 408, 500, 502, 503, 504, 522, 524 | 5 attempts: 1, 2, 4, 8 s, or `Retry-After` |
| 2.1.26 and later | the same | a refused or reset connection, a timeout, an unknown host, a TLS failure | 5 attempts (with the HTTP ones): 10, 20, 40, 80 ms |
| 2.1.26 and later | the same | HTTP 429 | the host's pause (see below) |

On top of that, the JDK's `HttpURLConnection`, which coursier uses, sends a
request once more at once when the connection fails after the request
went out and before an answer (a reset, a closed connection; not a
timeout, nor a body that breaks off), for every coursier version, and so
does jvmup. After a redirect, the JDK sends the request of the hop that
failed again, while coursier's own retries start over from the
repository's URL (observed with scala-cli 1.20.0 through a 302 to another
port: a reset there asks that port again, a 503 asks the repository
again).

This was checked against a server that logs each request: sbt 1.11.7
gives up after a 503 but survives a reset connection (sent again at
once); sbt 1.13.2, sbt 2.1.3 and scala-cli 1.19.0 repeat a 503 after a second, and a
connection that is always reset 10 times (5 attempts of 2 requests), a
read that always times out 5 times; Mill as in the table (1.0.6, 1.1.0,
1.1.10, 1.3.1, 1.4.1). The other rows, and which coursier each tool
uses, come from the sources of coursier, sbt, lm-coursier, scala-cli
(its `coursierDefault` at each release), bleep, Pants and
rules_jvm_external. For Pants, the version is the one the `pants`
launcher runs: `PANTS_VERSION` when it is set and not empty, else
`[GLOBAL].pants_version` of the file `PANTS_TOML` names (relative to
the build root), else of the root `pants.toml`, as written (the launcher
reads no other config file, whatever `PANTS_CONFIG_FILES` says; from
scie-pants 0.13.4's source). Its coursier is `[coursier].version` (also from
an rc file or `PANTS_COURSIER_VERSION`), else Pants' default (2.1.6 from
Pants 2.18, 2.1.24 from 2.31, older 2.0 and 2.1.0 milestones before 2.18;
from each release's source up to 2.34); `jvmup export` records it as
`coursierVersion`, so `check --model` uses it too, and a model without it
takes the default of its Pants version. For Bazel, it is the coursier
that `COURSIER_URL` names in place of rules_jvm_external's own, with
`COURSIER_SHA256` set (rules_jvm_external 6.10 and later; before, the
download is checked against its own launcher's checksum), read from the
URL (`…/download/v2.1.26/coursier.jar`, `…/2.1.25-M23/…`); a URL without a
version gets a warning and rules_jvm_external's own (from the sources of
6.7, 6.10 and 7.3; not run). A version jvmup does not know
(Bazel and bleep builds, a Pants build that pins none, a scala-cli whose
version its files do not tell, a model without one) is taken as the
latest. For scala-cli, it is read, without running it, from the
`scala-cli` of `--command` or on `PATH`: the `SCALA_CLI_VERSION` of a
launcher script (`scala-cli.sh`, or `scala-cli.bat` on Windows), or the
Homebrew Cellar folder it resolves to.

A `Retry-After` is followed up to 5 s (1 minute when `CI` is set to
anything, even empty), or `COURSIER_MAX_HTTP_RETRY_AFTER`, else the system
property `coursier.max-http-retry-after`. On coursier 2.1.26 and later a
429 pauses every request to that host: for its `Retry-After`, or for
coursier's own pause (1 s, doubled by each 429 that starts a pause, up to
1 minute, back to 1 s after any other answer), whichever is longer, plus
up to the smaller of that and a second at random, as coursier adds; these
waits do not count as attempts. A request that waits for the pause looks
at it again when it wakes, since another answer may have made it longer.
A `Retry-After` over the limit is not waited for: that request fails, and
so does every later one to that host, without being sent, until the time
it asked for has passed, as in coursier. A host stays rate limited for up
to 1 minute (5 with `CI`; `COURSIER_MAX_THROTTLE_WAIT`, else
`coursier.max-throttle-wait`).

These durations are read as coursier reads them: Scala's syntax, a number
and a unit (`30s`, `500ms`, `2 minutes`, `1.5 h`; `m` is not a unit), or
only zeros; a value it cannot read, or an infinite one, is skipped for the
next source. On coursier 2.1.25-M25 and later, jvmup also follows the
system properties `coursier.exception-retry` (attempts),
`coursier.exception-retry-backoff-initial-delay` and
`coursier.exception-retry-backoff-multiplier`, and on 2.1.26 and later
`coursier.exception-retry-backoff-max-delay`,
`coursier.http-retry-backoff-initial-delay`,
`coursier.http-retry-backoff-max-delay`,
`coursier.retry-throttle-initial-delay` and
`coursier.retry-throttle-max-delay`. The properties come from the JVM
the tool resolves in: for sbt and Mill, what jvmup's plugin read there
(their options files, `JAVA_OPTS`, `JAVA_TOOL_OPTIONS`, and so on), else
from the same files and variables as the [proxy
properties](#proxies). sbt shades coursier, and its property names with
it: sbt reads `lmcoursier.internal.shaded.coursier.*` and ignores
`coursier.*`, and so does jvmup (observed with sbt 2.1.3: with
`-Dcoursier.http-retry-backoff-initial-delay=3s` a 503 is still asked
again after 1, 2, 4 and 8 s, with the `lmcoursier.internal.shaded.`
name after 3, 6, 12 and 24 s; Mill 1.4.1 reads `coursier.*`, the same
check through `JAVA_OPTS`). scala-cli's native launcher reads them from
`.scala-jvmopts`, then the `java.properties` of its configuration
(`scala-cli config java.properties …`), then `JAVA_OPTS` and
`JDK_JAVA_OPTIONS`, which wins, and from `-D` before the sub-command, which jvmup cannot
see; not from `JAVA_TOOL_OPTIONS`, and `--java-prop` is for the program
it runs (checked with scala-cli 1.19.0, the same check, one source
against another). The variables are read from the environment, or for
Bazel from the `--repo_env` of its `.bazelrc`; Pants runs coursier
without them. sbt reads them under their own names
(`COURSIER_MAX_HTTP_RETRY_AFTER=20s` makes sbt 2.1.3 wait out a
`Retry-After` of 10 s that it otherwise fails at once on, and
`COURSIER_MAX_THROTTLE_WAIT=3s` makes it give up on a host that answers
429 after 2 requests instead of 6; checked against a local server, and
jvmup does the same).

To stay fast, jvmup is bounded where coursier is not: it waits at most
15 s in all for one request (Mill waits up to a minute for a 429), starts
no attempt after 30 s (so at the default `--timeout` of 20 s a request
that times out is tried twice, not 5 times), and once a host used up a
request's retries, the next requests to it are asked once, until it
answers without an error. As in coursier, no request goes to a host while
its pause runs: one whose pause is longer than jvmup waits fails without
being sent, saying so. The error says why it stopped, for example
`metadata request returned HTTP 503 (after 5 attempts, as Mill 1.4.1
makes)`. Gradle, Maven, the other tools that resolve with
maven-resolver, and JeKa follow below.

#### Gradle

For Gradle builds, jvmup asks again as Gradle does: 3 attempts in all,
after 1 and 2 s, for an HTTP 5xx, 408 or 429, or a connection that is
refused, reset or closed before the answer, or times out (not an unknown
host or a TLS failure); a `Retry-After` is not read. Each attempt starts
over at the repository's URL, and Gradle's Apache HttpClient sends a
request whose connection closed or was reset before the answer 3 more
times at once, the hop of a redirect chain that failed (a connection that
is always closed is 12 requests). The system properties
`org.gradle.internal.repository.max.tentatives` (attempts; 0 sends
nothing, and jvmup says so) and `org.gradle.internal.repository.initial.backoff`
(milliseconds, doubled for each wait; below 0 Gradle fails at its first
wait, so a request is not asked again) change this, read as
`Integer.getInteger` reads them, from the JVM Gradle resolves in (as the
[proxy properties](#proxies): `systemProp.` in `gradle.properties`,
`org.gradle.jvmargs`, `GRADLE_OPTS` and so on). Observed with Gradle 9.9.4
against a server that logs each request, for each status, closed, reset
and refused connections, a redirect and both properties; other versions
are taken as the same. Gradle stops asking a repository for the rest of
the build once a request to it failed this way; jvmup asks the next
requests to it once, as for the other tools.

#### Leiningen, the Clojure CLI, scripts and Ant

Leiningen, the Clojure CLI, JBang and Kotlin scripts, and the Maven
Resolver Ant Tasks resolve with maven-resolver's Apache transport, whose
defaults jvmup follows as for Maven's native transport below: a request
whose connection closed or was reset before the answer is sent 3 more
times at once, and an HTTP 429 or 503 is asked again 3 times, after the
`Retry-After` or 5, 10 and 15 s, of the hop of a redirect chain that
answered it. The script runner's resolver (JBang 0.145.0, which presents
itself as Maven 3.10.2) also asks a 502 and a 504 again. Observed with
Leiningen 2.13.1 and JBang 0.145.0 against a server that logs each
request, also the waits of 5, 10 and 15 s for a server that sends no
`Retry-After` (Leiningen for a 429 and a 503, JBang for a 503 and a 504);
the Clojure CLI is taken as Leiningen (tools.deps uses resolver 1.9 too),
Kotlin scripts as JBang, and the Ant tasks (2.0.0, resolver 2.0) as Maven
3.10.0, from their sources. jvmup reads none of their retry options.
Repositories these tools read through Ivy (Groovy Grape, Ant's Ivy tasks)
are asked once.

#### JeKa

JeKa's native dependency engine (0.11.75 and later) asks a request
that got no answer (an unknown host excepted) or an HTTP 5xx again until
5 attempts in all, and a 429 until 8, counted together. Before each
attempt it waits 0.5 s, twice as long each time (0.5, 1, 2, 4 s), or,
after a 429, the `Retry-After` in seconds when that is longer (a date is
not read). Each attempt starts over at the repository's URL, and below it
the JDK's `HttpClient` sends a request again at once as for
[Maven's JDK transport](#maven): once after a closed or reset connection,
3 more times after a refused one. jvmup does the same within its own
limit of 15 s of waiting, so a 429 that stays is asked 5 times, not 8.
This comes from the sources of JeKa 0.11.73 to 0.11.79 (`RepoClient`).
From 0.11.76, a host whose 429s used up a request's attempts gets one
attempt on a 429 for the rest of the run, until it answers 200, 404 or
410 (another status leaves it so), while a 5xx and a request that got no
answer still get 5; the host is its scheme and authority as written.
jvmup keeps the same state for the run, and counts a request that it
stops at its 15 s on a 429 as one JeKa gave up (observed with 0.11.79
through a logging server: after a pom that got 429s to the end, its jar
got one request, "HTTP 429 (1 attempt); the server has been
rate-limiting requests in this run, not retried"). That state takes the
place of jvmup's own bound, which asks a host once after a request to it
used up its retries: a 5xx or a request that got no answer right after
such a 429 still gets its 5 attempts. Before 0.11.76 jvmup's bound
holds.

The JeKa version is the build's `jeka.version` (of its `jeka.properties`,
a parent's or `global.properties`, as the `jeka` launcher reads it); an
unknown one is taken as 0.11.79. JeKa 0.11.73 and 0.11.74 resolve with
Apache Ivy unless `jeka.dep.engine=native`, and Ivy asks once (observed
with 0.11.73 against a server that answers 503: one `HEAD` for each
file); their native engine makes 3 attempts in all, a 429 too, and does
not read `Retry-After` (observed with 0.11.73: 3 attempts for a 503).
0.11.75 to 0.11.77 use Ivy with `jeka.dep.engine=ivy`; 0.11.78 and later
have only the native engine (observed with 0.11.75 and 0.11.79: 5
attempts for a 503). Every version takes a 410 as a 404: the file is not
there (observed with 0.11.73 and 0.11.79).

Ivy takes any answer other than 200 as a file that is not there: a 5xx
ends as "module not found" with an `Error: [Ivy] SERVER ERROR` line,
and a 403 or a 429 as "module not found" alone, as a 404 does (observed
with 0.11.76 and `jeka.dep.engine=ivy` against a server that answers
503, 500, 429, 403 and 404). jvmup reports such a status as the
lookup's error (`HTTP 503`, `HTTP 403`), not as a version list that is
empty: the build fails on it as well, and the status says why.

#### Bazel's maven and gradle resolvers

rules_jvm_external's coursier resolver is in the coursier table above. Its
other resolvers ask again as follows, by the rules_jvm_external version
of the build (an unknown one is taken as the latest):

* The maven resolver from 7.1 reads through its own `HttpDownloader` on
  the JDK's `HttpClient`, which asks again:
  * an HTTP 500, 502, 503 or 504, with no limit on the attempts;
  * a request that got no answer (a reset, a timeout, a TLS failure) only
    while fewer than 4 attempts were made in all, those after an HTTP status
    counted too;
  * not a refused connection or an unknown host.

  Before each attempt it waits 0.5 s times the attempts made (0.5, 1, 1.5 s
  and so on) and reads no `Retry-After`. Each attempt starts over at the
  repository's URL. Below it, the JDK sends a request once more at once when
  its connection was reset, and connects 3 more times when it was refused
  (twice on each of two connections; once in all when the pin JVM's
  `jdk.httpclient.disableRetryConnect` is empty or `true`, as for [Maven's
  JDK transport](#maven)). jvmup does the same, and stops within its own
  limit (15 s of waiting).

  rules_jvm_external then takes any
  answer other than a 2xx, and a refused connection, as an artifact that
  is not there, and goes on with the next repository
  (`HttpDownloaderTransporter.classify` in 7.1 to 7.3): a 403 (it logs
  "Authentication failed for <host>. Results from this host will be
  missing from the generated lock file."), the 3xx after its last
  redirect, a 429 or any other status but the 5xx above. A 401 is such
  an answer only when it asks for Basic authentication and `~/.netrc`
  has no entry for the host (the JDK's "No credentials provided"), or
  when none of its challenges is Basic. A 401 without `WWW-Authenticate`,
  or one to the `~/.netrc` credentials the resolver sent ("too many
  authentication attempts"), is an error the resolver reports (the JDK
  21 `AuthenticationFilter`). jvmup takes the answers that are not found
  as "not found" too, so what only that repository holds is missing from
  the report as from the lock file, and warns once per repository and
  status (from the sources; Bazel is not run here). It does so only when
  jvmup reads the build itself and knows its rules_jvm_external is 7.1 or
  later: with `jvmup check --model`, or an unknown version, the status
  stays a failure. A repository that installs with different resolvers
  share keeps the status, and so does a 401 when jvmup holds back the
  build's `~/.netrc` credentials. jvmup keeps a refused connection, and a
  5xx it stopped asking, as a failure: the row names that repository
  under `failedRepositories`, or, when no repository answers, carries the
  error.
* The maven resolver before 7.1 (6.1 to 7.0) reads through maven-resolver
  1.9's native transport, which jvmup follows as Maven 3.9's below, with
  the retry options of the pin's JVM (`JAVA_TOOL_OPTIONS` and
  `JDK_JAVA_OPTIONS`, as for its [proxies](#proxies)). rules_jvm_external
  names each repository by its URL as the build writes it, so an option
  for one repository ends with that URL, trailing slash included
  (`-Daether.connector.http.retryHandler.count.https://repo.example/maven2/=0`),
  and jvmup reads it so; it matches the URL without any user and password
  in it. The default Maven Central is `https://repo1.maven.org/maven2`,
  without the slash, and so is Maven Central written that way.
* The gradle resolver runs Gradle (8.13 in 6.8 to 7.0, 9.5.0 from 7.1),
  which asks again as [Gradle](#gradle) does, with
  `org.gradle.internal.repository.max.tentatives` and
  `org.gradle.internal.repository.initial.backoff` read from the same JVM
  options.

These come from the sources of rules_jvm_external 6.1 to 7.3; the waits of
7.1 and later were observed with 7.2 and Bazel 8.9.0 against a server
that logs each request (8 answers of 503, asked again after 0.5, 1, 1.5
... 4 s).

#### Maven

For Maven builds, jvmup asks again as Maven's transport does, for the
Maven version that runs the build:

| Maven | Transport | Asked again at once | Asked again after a wait |
|---|---|---|---|
| 3.8 | Wagon | no answer: 3 more times | none |
| 3.9.0 to 3.9.4 | native | no answer: 3 more times | none |
| 3.9.5 to 3.10.1, 4.0 | native | no answer: 3 more times | HTTP 429, 503: 3 more times |
| 3.10.2 and later | native | no answer: 3 more times | HTTP 429, 502, 503, 504: 3 more times |
| 3.9 and later with `-Dmaven.resolver.transport=wagon` | Wagon | no answer: 3 more times | none |
| 4.0.0-alpha-9 to 4.0.0-rc-5 | JDK | no answer: once more; a refused connection: 3 more times | none |

Maven 4.0.0-alpha-9 to 4.0.0-rc-5 ship maven-resolver's JDK transport,
which reads repositories with the JDK's `HttpClient` and is picked by its
priority unless `-Dmaven.resolver.transport` names `apache`, `native` or
`wagon`; it reads none of the options below (observed with 4.0.0-alpha-13,
rc-4 and rc-5 on JDK 21 and 25: 2 requests for a connection that is
always closed, 1 for a 503). A refused connection is tried 4 times: the
JDK's `HttpClient` connects once more on each connection it opens, and
sends the request once more on a new one (observed with JDK 21 and 25
through the `HttpClient`'s debug log). The system property
`jdk.httpclient.disableRetryConnect`, empty or `true`, turns off both
for a refused connection, which is then tried once; jvmup reads it from the JVM's options
and from the `-D` options of `.mvn/maven.config` and `MAVEN_ARGS`, which
Maven makes system properties, else from the JDK's `conf/net.properties` (observed with rc-5 on JDK 21 through the
`HttpClient`'s debug log), not from a settings profile. 4.0.0-rc-6 and
later ship none.

The JDK transport also sends as the JDK's `HttpClient` does, and jvmup
does too: the server's user and password only after a 401 that asks for
Basic, in ISO-8859-1, or UTF-8 when the challenge has `charset="UTF-8"`,
whatever `credentialEncoding` says; the server's `<httpHeaders>` from the
first request, a character above U+007F as `?` over HTTP/1.1, but not an
`Authorization` header beside a user and password; a settings.xml
proxy's credentials after its 407, in the charset the 407 asks for, and
none to an https repository's tunnel, where the JDK disables Basic
(`jdk.http.auth.tunneling.disabledSchemes`). It routes a repository no
settings.xml proxy serves through the JVM's `http(s).proxyHost`, without
`useSystemProperties` and without `http(s).proxyUser`, and never through
`socksProxyHost`. Observed with rc-5 on JDK 21 through a logging server
and proxy; rc-7, with the native transport, sends Basic in the first
request, `é` as its ISO-8859-1 byte, and goes direct without
`useSystemProperties`. `JVMUP_REPO_<ID>_USERNAME` and `_PASSWORD` are
jvmup's own, which Maven never reads: they go with the first request, as
with Wagon.

After a redirect to another host the JDK's `HttpClient` keeps the
server's `<httpHeaders>` but `Authorization`, `Cookie`, `Origin`,
`Referer` and `Host`, and its Authenticator answers that host's 401
with the repository's `settings.xml` user and password (a URL's
userinfo it never sends, to any host). jvmup sends neither to another
host: it sends a repository's credentials and headers only to the
repository. The `HttpClient` follows 4 redirects, none from https to
http, and Maven fails on the 3xx it gets then, and so does jvmup
(observed with rc-5 on JDK 21 through a logging server: a redirect from
`127.0.0.1` to `localhost`, and a chain of redirects that ended at the
fifth request with HTTP 302; `RedirectFilter` in JDK 21 and 25). The
`HttpClient` also makes 5 attempts for a request at most: its
redirects, its answer to a 401 or a 407 and its own re-sends count
together, and Maven fails with "Too many retries" where a sixth would
go, as jvmup does (3 redirects then a 401 get their fifth request, 4
redirects then a 401 fail). `jdk.httpclient.redirects.retrylimit`, as a
system property or in the JDK's `conf/net.properties`, sets both
numbers: the redirects followed are one less (observed with rc-5 on JDK
21 through a logging server, also with the limit at 3; `MultiExchange`
in JDK 21 and 25). The native transport sends nothing of the
repository's to another host and follows more redirects.

"No answer" is a connection that closed or was reset before the
answer's headers came (also before the TLS handshake, which the JDK
reports as a reset), not a refused connection, an unknown host, a TLS
failure or a timeout, and not a body that breaks off. Each attempt of an
HTTP status gets its 3 tries at once of its own (a 503, then three
closed connections, then a 200 is 5 requests). The native transport
waits the answer's `Retry-After` (seconds, or a date; a negative or past
one means at once), else 5 s times the attempt: 5, 10 and 15 s. A wait
over 300 s (`retryHandler.intervalMax`) is not waited for before Maven
3.10.1: the answer stands; from 3.10.1 it is cut to 300 s. Each hop of a
redirect chain has its own count of these attempts.

Every transport asks again the request of the redirect chain that failed:
after a 302 to another host that answers 503 or closes the connection,
Maven asks that host again, not the repository (Apache HttpClient's
`RedirectExec` runs both retries for each hop; observed with Maven 3.8.8,
3.9.16, 3.10.3 and 4.0.0-rc-5), and so does jvmup.

The native transport's options change these, for one repository with the
repository ID as a suffix (the mirror's ID when a mirror stands in,
`…count.my-repo`) or for all: `retryHandler.count` (from Maven 3.9.1),
`retryHandler.interval` and `retryHandler.intervalMax` (milliseconds),
and `retryHandler.serviceUnavailable` (a list of statuses), under
`aether.connector.http.` in Maven 3.9 and `aether.transport.http.` in
3.10 and 4 (3.10 ignores the 3.9 names). A count, interval or maximum
Maven cannot read as a number (or with spaces around it) leaves the next
key, then the default. Maven refuses the repository, before any request,
for an option it reads but cannot use: from Maven 3.9.5 a count, interval
or `intervalMax` below 0, or a `serviceUnavailable` entry that is not a
number (spaces are not trimmed: `429, 503` is refused; empty entries are
skipped); from Maven 3.9.3 a `retryHandler.name` (`aether.connector.http.`
in 3.9, `aether.transport.apache.` in 3.10 and 4) other than `standard` or
`default`. Maven 3.9 fails the build ("Internal error"), 3.10 and 4 the
repository; jvmup reports the repository as not sent, naming the option
but not its value (observed with 3.9.9, 3.9.16, 3.10.3 and 4.0.0-rc-7). jvmup reads them
where Maven's session does: the properties of the active settings
profiles, then the JVM's options (`JAVA_TOOL_OPTIONS`, `JDK_JAVA_OPTIONS`,
`.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS` and `_JAVA_OPTIONS`),
then the `-D` options of `.mvn/maven.config` and `MAVEN_ARGS` (Maven 3.9
and later), a later one winning.

Wagon reads the system properties `maven.wagon.http.retryHandler.count`
(3, read as `Integer.getInteger` does: `0x1` and `010` are numbers too) and
`maven.wagon.http.serviceUnavailableRetryStrategy.class`: `standard`
asks 408, 429, 500, 502, 503 and 504 again, `default` only 503, up to
`…serviceUnavailableRetryStrategy.maxRetries` (5) more times,
`…retryInterval` (1000 ms) apart; from the same places, but not from
settings profiles. `maven.wagon.http.retryHandler.class` (`standard`)
`default` reads `maven.wagon.http.retryHandler.nonRetryableClasses`, a
comma-separated list of exceptions that replaces HttpClient's own
(`InterruptedIOException`, `UnknownHostException`, `ConnectException`,
`NoRouteToHostException`, `SSLException`) and matches subclasses too: a
connection closed before the answer is
`org.apache.http.NoHttpResponseException`, a reset `SocketException`, a
refused one `ConnectException`, a timeout `SocketTimeoutException` or
`ConnectTimeoutException`, a TLS failure `SSLHandshakeException`, and
jvmup sends again what the list leaves. Maven 3.8's Wagon relocates
HttpClient to `org.apache.maven.wagon.providers.http.httpclient`. The
HttpClient handler classes `DefaultHttpRequestRetryHandler` and
`StandardHttpRequestRetryHandler` are made with no arguments (3 more
times; the count is not read); another class is the user's, and jvmup
sends the request once, saying so (the status strategy still applies). A
class Wagon cannot load, or a strategy's `maxRetries` or `retryInterval`
that is not above 0, breaks Wagon: Maven 3.8 then reads no repository,
and jvmup sends nothing and names the option; Maven 3.9 and later read
the repository with the next transport instead, and so does jvmup (see
[the transport Maven uses](#the-transport-maven-uses)). Wagon loads these
classes from Maven's own class path, the `[plexus.core]` entries of the
installation's `bin/m2.conf` (`lib`, `lib/ext` and, in Maven 4,
`~/.m2/ext`), which jvmup reads from the Maven home `mvn -v` names or,
when `mvnw` runs the build (jvmup then does not ask Maven), from the
wrapper's distribution in `~/.m2/wrapper/dists` (or `MAVEN_USER_HOME`),
also for a model checked with `--model`. The
retry handler and the status strategy must be classes there that Wagon
can create and cast: public, neither abstract nor an interface, with a
public constructor without arguments, and a handler
(`HttpRequestRetryHandler`) or a strategy
(`ServiceUnavailableRetryStrategy`) through their superclasses and
interfaces, which jvmup reads from the class files. A
`nonRetryableClasses` entry may also be a class of the JDK Maven runs on,
which jvmup lists from that JDK's `lib/modules` (the `java.home` of `mvn
-v`, else `JAVA_HOME`). So a
name with a space or a slash, an empty entry, an HttpClient class under
the other package, a class that is not there (a typo, a missing jar), a
file that is not a class file (no magic number, or cut short: a
`ClassFormatError`, observed with Maven 3.9.16 and 3.10.3 for the handler
and among `nonRetryableClasses`), a class of another type, or a JDK class
as the handler breaks Wagon. Observed with Maven 3.9.16: `org/example/Handler`,
`com.example.Missing` and `java.lang.String` as the handler or the
strategy, and a missing class among `nonRetryableClasses`, give the
native transport; a handler class in a jar of `lib/ext`, and
`java.io.IOException`, `java.net.http.HttpTimeoutException` or
`java.sql.SQLException` among `nonRetryableClasses`, keep Wagon. Observed
with Maven 3.10.3: a class of Maven's jars that is not a handler, an
abstract one without that constructor, and the default strategy as the
handler, give the native transport, as do `javax.net.ssl.Missing` and
`javax.Missing` among `nonRetryableClasses`; `javax.net.ssl.SSLException`
and `java.lang.String` there keep Wagon. When the installation is not
known (a model checked with `--model` that names none and has no `mvnw`,
or a wrapper whose distribution is not downloaded yet), only the name is
checked. A class jvmup cannot follow (its superclass is in no jar of
Maven's, or its class file has a constant pool entry jvmup does not
know), and a JDK class when the JDK is not known or jvmup cannot read its
classes and the name is in a JDK package (`java.`, `javax.`, `jdk.`,
`sun.` and the like), are taken as there. Observed with Maven 3.9.16 on
JDK 21 (`mvn -X`: "Using transporter"): `javax.net.ssl.SSLException`,
`com.sun.crypto.provider.SunJCE` and
`java.net.http.HttpTimeoutException` among `nonRetryableClasses` keep
Wagon.

Wagon's own wait after a 429 (5 s, doubling) sends the request again, but
Maven loses that answer: it fails the transfer even when it is a 200
(Maven 3.8.8: "transfer failed"; 3.10.3 with Wagon: an empty file). jvmup
takes the 429 as the answer and does not wait.

This was checked against a server that logs each request, with Maven
3.8.8, 3.9.4, 3.9.9, 3.9.16, 3.10.0, 3.10.1, 3.10.2 and 3.10.3, for
closed and reset connections (also behind TLS), each status, `Retry-After`
in seconds and as a date, the options above and the repository-ID suffix.
The other versions, and Maven 4 (4.0.0-rc-7 runs maven-resolver 2.0.23,
whose retries are those of Maven 3.10.0), come from the sources of
maven-resolver, Wagon 3.5.3 and Apache HttpClient 4.5.14. Maven 3.9 and
3.10 offer no JDK `HttpClient` transport
(`-Dmaven.resolver.transport=jdk` fails: "Supported transports are:
wagon, native, auto"). An unknown version is taken as the latest.

jvmup's bounds above hold for Maven too: it waits at most 15 s in all
for one request (a 503 that stays is asked 3 times, after 5 and 10 s, not
4), and once a request used up its retries, the next requests to that
repository are asked once (per repository ID, as Maven's options are),
without the re-sends at once too. As
in Maven, the answer to ask again is decided on its headers and closed
without reading its body. Go's HTTP client would send a request once more
by itself when a connection it reused closes before the answer: jvmup
keeps it from doing so over `http://`, and counts that send as one of the
tool's over `https://` (where the connection may be HTTP/2), so only a
count of 0 over `https://` may see one request more than Maven.

**HTTP/2 refused streams.** Over HTTP/2 (`https://` only), Go's client
sends a request again by itself when the server refuses its stream
(`RST_STREAM` with `REFUSED_STREAM`) or closes the connection with a
`GOAWAY` before taking it: up to 8 sends in all, the second at once and the
later ones after about 1, 2, 4, 8, 16 and 32 s. jvmup counts these sends as
the tool's, but cannot stop them, so a server that refuses streams may see
more requests from jvmup than from the tool.

Go only gives up such a re-send for a request with a body it cannot replay,
and then every HTTP/2 `GET` carries an empty `DATA` frame (a part of the
request body with no bytes in it) after its headers, which none of the
tools sends (measured with Go 1.27: a server that refuses every stream saw
4 requests in 4 s, and 1 request with such a body).

Of the tools jvmup follows, only those that read through the JDK's
`HttpClient` speak HTTP/2 (JeKa, Maven 4's JDK transport and
rules_jvm_external's maven resolver from 7.1); that client sends a refused
stream once more, as it does a request whose connection was refused
(`MultiExchange` in JDK 21). Maven 3 and Gradle (Apache HttpClient 4) and
coursier (the JDK's `HttpURLConnection`) speak HTTP/1.1, where a server has
no streams to refuse.

#### The transport Maven uses

jvmup decides once per Maven build which transport Maven reads its
repositories with; the retries above, the encoding of credentials, the
`settings.xml` server headers and the JVM proxies all follow that one
decision:

* Maven before 3.9 has only Wagon. When Wagon cannot load (above), Maven
  reads no repository, and jvmup sends nothing.
* Maven 3.9 and later have several transports, each with a priority, and
  read a repository with the first one, by priority, that works:

  | Maven | Transports, by default priority |
  |---|---|
  | 3.9 | native (`HttpTransporterFactory`, 5), Wagon (`WagonTransporterFactory`, -1) |
  | 3.10, 4.0.0-rc-6 and later | native (`ApacheTransporterFactory`, 5), Wagon (-1) |
  | 4.0.0-alpha-9 to rc-5 | JDK (`JdkTransporterFactory`, 10), native (`ApacheTransporterFactory`, 5), Wagon (-1) |

  `-Daether.priority.<name>=<number>` changes a priority, where the name
  is the class name (`org.eclipse.aether.transport.wagon.WagonTransporterFactory`),
  the simple name (`WagonTransporterFactory`) or the simple name without
  `Factory` (`WagonTransporter`), the first one whose value is a number
  winning; the value is read as Java's `Float.parseFloat` does (`1000`,
  ` 1e3f `, `Infinity`; a number beyond a float is `Infinity`). `NaN`
  turns a transport off. A tie goes to the transport Maven registered
  first: the native transport before Wagon, and in rc-5 the JDK one, then
  Wagon, then the native one. `-Daether.priority.implicit=true` orders
  them as registered whatever their priorities.
* `maven.resolver.transport`, as written, raises one transport to
  Java's largest float through its simple name: `wagon` Wagon, `native`
  (and in Maven 4 `apache`) the native transport, in Maven 4 `jdk` the
  JDK one (which rc-6 and later do not have); `auto`, `default` or no
  value raise none. A priority set under the class name, or `Infinity`,
  still wins over it. Any other value (`WAGON`, ` wagon`, an empty
  value) makes Maven fail the build before any request ("Unknown
  resolver transport"), so jvmup sends nothing and says so.
* When Wagon comes first but cannot load (above), Maven reads with the
  next transport, and so does jvmup: in 3.9 and 3.10 the native
  transport's retries, credentials as its `credentialEncoding` says, no
  `<httpConfiguration>` headers, no JVM proxy unless
  `useSystemProperties` asks for one, and in 3.9 no query; in rc-5 the
  JDK transport. When no transport is left, Maven reads no repository
  ("Cannot access ... using the registered transporter factories"), and
  jvmup sends nothing and says so.
* The JDK transport (4.0.0-alpha-9 to rc-5) refuses a repository URL
  with a query or a fragment, also an empty one (`m2?`, `m2#`), and
  Maven reads that repository with the next transport, the native one
  unless it is off, while the JDK transport reads the others; so does
  jvmup, through the URL Maven reads (the mirror's when a mirror stands
  in), with that transport's retries and credentials and a
  `settings.xml` proxy's wait for a 407. The native transport of these
  versions leaves the query out (observed with rc-5 through `mvn -X` and
  a logging server: `http://host/m2?x=1` read as `/m2/g/a/...`, with
  Basic after a 401, which Maven's own `.meta/prefixes.txt` gets first).
  The proxies follow the transport that reads the repository: for the native transport no JVM proxy unless
  `useSystemProperties` asks for one, `-DsocksProxyHost`, and a
  `settings.xml` proxy's Basic credentials after its 407 on an https
  tunnel too (observed with rc-5 on JDK 21 through a logging proxy). A
  server's Wagon `<httpConfiguration>` headers go to such a repository
  only when Wagon reads it, as when the native transport is off and Wagon
  comes next (from the sources; that case was not run).
* From maven-resolver 2.0.18 the native transport refuses such a URL
  too ("URL must not have fragment or query"): Maven 3.10 (resolver
  2.0.24 and later) and Maven 4 from rc-6 (2.0.21) read that repository
  with Wagon, the query before the path (`m2?` too: `m2?/g/a/…`; after
  a fragment, which is not sent, Wagon asks `m2` itself), and the others
  with the native transport; with Wagon off or unable to load, with none. jvmup does the
  same, with Wagon's retries, credentials, proxies and the server's
  `<httpConfiguration>` headers, which the other repositories do not get
  (observed with
  3.10.3 and rc-7 through `mvn -X` and a logging server, for `m2?x=1`,
  `m2?`, `m2#f` and `m2#`, also with `maven.resolver.transport=native`;
  with 3.10.3 through a logging proxy, the JVM's proxy without
  `useSystemProperties`).

jvmup reads these options from the active settings profiles, `JAVA_TOOL_OPTIONS`,
`JDK_JAVA_OPTIONS`, `.mvn/jvm.config`, `MAVEN_OPTS`, `MAVEN_DEBUG_OPTS`,
`_JAVA_OPTIONS`, `.mvn/maven.config`
and `MAVEN_ARGS`, a later one winning, as Maven's session does. The
settings profiles are those `<activeProfiles>` or `-P` name and, from
Maven 3.10, those active by default; a profile that a property
activates gives no resolver option, although Maven uses its
repositories (observed with Maven 3.9.16, 3.10.3 and 4.0.0-rc-7 through
a logging server: a `maxRedirects` in a profile activated by `-Dx` or
`-Dx=1` was not followed, nor in one active by default on 3.9.16). The
value of `maven.resolver.transport` was checked with Maven 3.9.16 and
3.10.3 against a server that logs each request: `WAGON`, ` wagon` and an
empty value, `auto`, `default`, a settings profile, and a Wagon class
that is not found. That last case gave the native transport's retries,
ISO-8859-1 credentials, no `<httpConfiguration>` header, no JVM proxy
and, with 3.9.16, no query. The priorities were checked with `mvn -X`
("Using transporter ... with priority ...") on Maven 3.9.16, 3.10.3,
4.0.0-rc-5 and rc-7: Wagon above the native transport, a key under each
of the three names, a value that is not a number, `native` with Wagon at
`Infinity` or `3.5e38`, the native transport or both off, ties,
`aether.priority.implicit`, and a Wagon that cannot load (rc-5 then
reads with the JDK transport, rc-7 with the native one).

## Timeouts and concurrency

`--timeout` (default `20s`) applies to each request; `--concurrency`
(default `16`) limits parallel requests across all repositories. `0` or less
means the default for both.
