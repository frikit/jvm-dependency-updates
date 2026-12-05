# Getting started

## 1. Install

**From a release.** Download the archive for your platform from the
[releases page](https://github.com/frikit/jvm-dependency-updates/releases)
(macOS and Linux, amd64 and arm64), check it and put `jvmup` on your `PATH`:

```sh
gh release download v0.1.0 -R frikit/jvm-dependency-updates \
  -p 'jvmup_0.1.0_darwin_arm64.tar.gz' -p checksums.txt
shasum -a 256 -c checksums.txt --ignore-missing
tar xzf jvmup_0.1.0_darwin_arm64.tar.gz
install jvmup_0.1.0_darwin_arm64/jvmup ~/.local/bin/
```

**From source** (Go 1.27, no third-party modules):

```sh
git clone https://github.com/frikit/jvm-dependency-updates.git
cd jvm-dependency-updates
go build -o jvmup ./cmd/jvmup
```

While the repository is private, `go install` needs
`GOPRIVATE=github.com/frikit/*` and git access:
`go install github.com/frikit/jvm-dependency-updates/cmd/jvmup@latest`.

You also need the build tool your project uses (sbt, Mill, Maven or Gradle,
or the project's wrapper) and a JDK, because `jvmup` asks the build tool to
read the build.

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
  Dependency                              Current  Patch       Minor  Major
  org.scala-lang:scala-library [compile]  2.13.12  -> 2.13.18  -      -
  org.slf4j:slf4j-api [compile]           1.7.36   -           -      -> 2.0.20

core
  Dependency                              Current     Patch          Minor          Major
  org.scala-lang:scala-library [compile]  2.13.12     -> 2.13.18     -              -
  org.typelevel:cats-core [compile]       2.9.0       -              -> 2.13.0      -
  com.google.guava:guava [compile]        32.0.0-jre  -> 32.0.1-jre  -> 32.1.3-jre  -> 33.8.0-jre
  org.scalameta:munit [test]              0.7.29      -              -              -> 1.3.6

project (sbt build)
  Plugins
  Dependency                            Current  Patch     Minor      Major
  org.scala-sbt:sbt                     1.9.9    -         -> 1.13.1  -> 2.1.2
  org.scalameta:sbt-scalafmt [compile]  2.5.0    -> 2.5.6  -> 2.6.2   -

8 outdated (7 distinct), 0 current, 0 unchecked
```

* One section per module. Build plugins and the build tool itself are in
  their own section: `project (sbt build)` for sbt, `mill-build` for Mill,
  and a `Plugins` group inside each Maven or Gradle module.
* **Patch / Minor / Major** show the newest version at each level. `-` means
  none.
* `[compile]`, `[test]`, … is the declared scope or configuration.
* The summary counts rows; "(7 distinct)" means one dependency appears in
  more than one module (here `scala-library`).

When a repository fails, an `Error` line above the summary names it; the
check still uses the repositories that answered. For example, a build that
still declares the retired `oss.sonatype.org` repository prints:

```
Error: sonatype-releases: metadata request returned HTTP 402 (14 lookups, e.g. org.scala-lang:scala3-library_3)
```

See [troubleshooting](troubleshooting.md).

Up-to-date and BOM-managed dependencies are hidden; add `--show-current` to
list them.

## 4. Next steps

* All flags, output formats and exit codes: [usage](usage.md).
* Run it from sbt, Gradle, Maven or Mill: [build-tool plugins](integration/build-tool-plugins.md).
* Fail a CI job or comment on a pull request: [CI](integration/ci.md).
* Private repositories: [repositories and credentials](repositories-and-credentials.md).
