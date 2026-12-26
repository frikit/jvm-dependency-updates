# Getting started

## 1. Install

**With Homebrew** (macOS and Linux, amd64 and arm64):

```sh
brew install frikit/tap/jvmup
jvmup version
```

Upgrade with `brew update && brew upgrade jvmup`. Homebrew refreshes taps
by itself only once every 24 hours, so `brew upgrade` alone does not see a
release from the last day. The formula is in
[frikit/homebrew-tap](https://github.com/frikit/homebrew-tap) and is updated
by every release.

**From a release.** Download the archive for your platform from the
[releases page](https://github.com/frikit/jvm-dependency-updates/releases),
check it and put `jvmup` on your `PATH`:

```sh
VERSION=0.63.1
curl -fsSLO "https://github.com/frikit/jvm-dependency-updates/releases/download/v${VERSION}/jvmup_${VERSION}_darwin_arm64.tar.gz"
curl -fsSLO "https://github.com/frikit/jvm-dependency-updates/releases/download/v${VERSION}/checksums.txt"
shasum -a 256 -c checksums.txt --ignore-missing
tar xzf "jvmup_${VERSION}_darwin_arm64.tar.gz"
install "jvmup_${VERSION}_darwin_arm64/jvmup" ~/.local/bin/
```

From 0.8.0 every archive also carries a signed build attestation, which
proves it was built by this repository's release workflow. With the
[GitHub CLI](https://cli.github.com):

```sh
gh attestation verify "jvmup_${VERSION}_darwin_arm64.tar.gz" -R frikit/jvm-dependency-updates
```

**On Windows** (amd64 and arm64; from 0.5.0), download
`jvmup_<version>_windows_amd64.zip` (or `_arm64`), check it and put the
folder that holds `jvmup.exe` on your `PATH`. In PowerShell:

```powershell
$Version = "<version>"   # without the leading v
$Name = "jvmup_${Version}_windows_amd64"
$Base = "https://github.com/frikit/jvm-dependency-updates/releases/download/v$Version"
Invoke-WebRequest "$Base/$Name.zip" -OutFile "$Name.zip"
Invoke-WebRequest "$Base/checksums.txt" -OutFile checksums.txt
$Want = (Select-String -Path checksums.txt -SimpleMatch "  $Name.zip").Line.Split(" ")[0]
if ((Get-FileHash "$Name.zip" -Algorithm SHA256).Hash -ne $Want) { throw "checksum mismatch" }
Expand-Archive "$Name.zip" -DestinationPath "$env:LOCALAPPDATA\jvmup"
$Dir = "$env:LOCALAPPDATA\jvmup\$Name"
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$Dir", "User")
& "$Dir\jvmup.exe" version
```

Open a new terminal for the `PATH` change. For sbt, Mill, Maven and Gradle
builds, jvmup runs the project's `mill.bat`, `mvnw.cmd` or `gradlew.bat` if
there is one, otherwise `sbt`, `mill`, `mvn` or `gradle` from `PATH`. 

With [Scoop](https://scoop.sh), from 0.5.0:

```powershell
scoop bucket add frikit https://github.com/frikit/homebrew-tap
scoop install frikit/jvmup
```

`scoop update jvmup` upgrades it. The bucket lives in the Homebrew tap
repository, in `bucket/`.

**From source** (Go 1.27, no third-party modules):

```sh
git clone https://github.com/frikit/jvm-dependency-updates.git
cd jvm-dependency-updates
go build -o jvmup ./cmd/jvmup
```

or `go install github.com/frikit/jvm-dependency-updates/cmd/jvmup@latest`.
A build from a clone reports a Go pseudo-version for its commit, such as
`0.63.2-0.20261226120000-abcdef123456`.

For sbt, Mill, Maven and Gradle builds you also need the build tool (or the
project's wrapper) and a JDK, because `jvmup` asks the build tool to read the
build. The other supported builds (Bazel, Pants, Please, Buck2, Amper, Bleep,
JeKa, bld, Leiningen, Clojure CLI, Ant, scala-cli and scripts) are read from
their files, so nothing else is needed; see
[supported builds](supported-builds.md).

## 2. Run it

```sh
cd path/to/your/build
jvmup
```

`jvmup` detects the build tool, runs it once (this takes as long as loading
the build, usually 5–60 seconds), then queries the repositories the build
declares.

## 3. Read the report

```
root
  Dependency                                              Current  Patch       Minor      Major
  org.scala-lang:scala-library [compile] (Scala 2.13.12)  2.13.12  -> 2.13.18  -          -
  org.slf4j:slf4j-api [compile]                           1.7.36   -           -          -> 2.0.20
  org.scala-lang:scala3-library [compile] (Scala 3.3.1)   3.3.1    -> 3.3.9    -> 3.10.1  -

core
  Dependency                                              Current     Patch          Minor          Major
  org.scala-lang:scala-library [compile] (Scala 2.13.12)  2.13.12     -> 2.13.18     -              -
  org.typelevel:cats-core [compile]                       2.9.0       -              -> 2.13.0      -
  com.google.guava:guava [compile]                        32.0.0-jre  -> 32.0.1-jre  -> 32.1.3-jre  -> 33.8.0-jre
  org.scalameta:munit [test]                              0.7.29      -              -              -> 1.3.6
  org.scala-lang:scala3-library [compile] (Scala 3.3.1)   3.3.1       -> 3.3.9       -> 3.10.1      -

project (sbt build)
  Plugins
  Dependency                            Current  Patch     Minor      Major
  org.scala-sbt:sbt                     1.9.9    -         -> 1.13.2  -> 2.1.2
  org.scalameta:sbt-scalafmt [compile]  2.5.0    -> 2.5.6  -> 2.6.2   -

10 outdated (8 distinct), 0 current, 0 unchecked, 0 missing
```

* One section per module. Build plugins and the build tool itself are in
  their own section: `project (sbt build)` for sbt (and
  `scalafmt (sbt-scalafmt)` for the scalafmt of `.scalafmt.conf`, one per
  set of project resolvers),
  `mill-build` (plugins)
  and `mill` (Mill itself and scalafmt) for Mill,
  and a `Plugins` group inside each Maven or Gradle module.
* **Patch / Minor / Major** show the newest version at each level. `-` means
  none.
* `[compile]`, `[test]`, … is the declared scope or configuration.
* This build is also cross-built for Scala 3 (`crossScalaVersions`), and
  every Scala version is checked. `(Scala 3.3.1)` marks a row only that
  Scala version declares; rows without it are declared for every Scala
  version, and their updates are offered only when published for all of
  them (`cats-core_2.13` and `cats-core_3`).
* The summary counts rows; "(8 distinct)" means some updates appear in
  more than one module (here `scala-library` and `scala3-library`).

When a repository fails, an `Error` line above the summary names it; the
check still uses the repositories that answered. For example, a build whose
`company` repository answers HTTP 500 prints this (the number of
attempts is given when jvmup retried as the build tool does):

```
Error: company: metadata request returned HTTP 500 (after 5 attempts, as sbt 1.13.2 makes) (14 lookups, e.g. org.scala-lang:scala3-library_3)
```

A retired repository is not searched and gets a `Warning` line instead:

```
Warning: repository sonatype-releases not searched: Sonatype shut down OSSRH (oss.sonatype.org) in June 2025 and this address answers every request with HTTP 402; its releases are on Maven Central
```

See [troubleshooting](troubleshooting.md).

Up-to-date and managed dependencies (a BOM, parent or plugin owns the
version) are hidden; add `--show-current` to list them. `--format json`
always lists them.

## 4. Next steps

* All flags, output formats and exit codes: [usage](usage.md).
* Run it from sbt, Gradle, Maven or Mill: [build-tool plugins](integration/build-tool-plugins.md).
* Fail a CI job or comment on a pull request: [CI](integration/ci.md).
* Private repositories: [repositories and credentials](repositories-and-credentials.md).
