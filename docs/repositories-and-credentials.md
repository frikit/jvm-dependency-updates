# Repositories and credentials

## Which repositories are queried

Only the repositories the build declares, per module, plus the build tool's
implicit defaults that the exporter adds:

| Tool | Libraries | Plugins |
|---|---|---|
| sbt | `resolvers` / `externalResolvers` (Central by default) | the meta-build's resolvers, including Ivy-layout ones |
| Mill | `repositories` (Central by default) | the meta-build's repositories |
| Maven | `<repositories>` from the effective POM (Central by default) | `<pluginRepositories>` |
| Gradle | `repositories {}` of each project, or `dependencyResolutionManagement.repositories` in settings | `pluginManagement.repositories` (Gradle Plugin Portal by default) and `buildscript.repositories` |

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
class intersection) does the same. A dependency no repository admits is
unchecked ("excluded from every declared repository by content filters").

A coordinate is never sent to a repository the build does not use. If no
declared repository has an artifact, it is reported as **missing**.

Run `jvmup export` to see exactly which repositories each module uses.

## Credentials

For each repository, credentials are looked up in this order; a later source
overrides an earlier one:

1. **sbt credentials files**: every file in `~/.sbt/` whose name contains
   `credentials` (e.g. `~/.sbt/.credentials`), matched by host:

   ```properties
   realm=Artifactory Realm
   host=repo.example.com
   user=reader
   password=secret
   ```

2. **Maven `~/.m2/settings.xml`** `<servers>`, matched by repository ID:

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

3. **Environment variables** `JVMUP_REPO_<ID>_USERNAME` and
   `JVMUP_REPO_<ID>_PASSWORD`, where `<ID>` is the repository ID upper-cased
   with every character other than `A–Z` and `0–9` replaced by `_`
   (`company-releases` → `JVMUP_REPO_COMPANY_RELEASES_USERNAME`).

The repository ID is the one the build gives it (sbt resolver name, Maven
`<id>`, Gradle `name`). `jvmup export` shows it.

Credentials are only sent over the connection to that repository. URLs are
removed from error messages, and IDs never contain userinfo, so credentials do
not appear in reports.

## Mirrors

`<mirrors>` in `~/.m2/settings.xml` apply to every **Maven-layout** lookup,
whichever build tool declared the repository (Ivy-layout repositories are
never mirrored). `mirrorOf` supports an exact ID, `*`, `external:*` (anything
that is not `file:` or localhost) and `!id` exclusions, with comma-separated
lists. An exact ID match wins over a wildcard. `${env.NAME}` and
`${user.home}` are expanded in a mirror's `id`, `url` and `mirrorOf`. A
mirror whose variable is not set fails the lookup with an error; the
mirrored repository is not used in its place.

## Local repositories

`file:` URLs (Gradle `mavenLocal()`, sbt `Resolver.mavenLocal`, a Maven
`file://` repository) are read from disk. The host must be empty or
`localhost`. On Windows, a drive letter may follow the scheme in any of
the usual forms (`file:/C:/repo`, `file:///C:/repo`, `file://C:\repo`).

## Repositories without metadata

Some repositories do not publish `maven-metadata.xml`. When it is missing,
`jvmup` reads the directory listing instead and takes the child directories
whose names start with a digit as versions.

## Failing repositories

A repository that answers with an error (HTTP 401/402/5xx, timeout, network
failure) is reported once, grouped:

```
Error: sonatype-releases: metadata request returned HTTP 402 (14 lookups, e.g. org.scala-lang:scala3-library_3; 3 results may be stale)
```

The dependency is still decided from the repositories that did answer, so
a newer version held only by the failed repository can be missed. Those
results keep their status (`outdated`, `current`) and counts, but name the
failed repository: the text report adds `(sonatype-releases failed)` to the
row, markdown adds it to the status, and JSON lists it in
`incompleteRepositories`. The error line counts them as "results may be
stale"; it has no such note when no other repository answered (those
dependencies are `unchecked`). When a `settings.xml` mirror was asked
instead, the line names both: `private via mirror corp: …`. Use `--strict`
to exit 2 when any repository failed. See
[troubleshooting](troubleshooting.md) for common cases.

## Timeouts and concurrency

`--timeout` (default `20s`) applies to each request; `--concurrency`
(default `16`) limits parallel requests across all repositories.
