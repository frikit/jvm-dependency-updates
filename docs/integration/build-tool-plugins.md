# Build-tool plugins

You never need a plugin: `jvmup` reads every supported build without one.
The plugins are for people who prefer a task inside their build tool
(`sbt jvmupUpdates`, `gradle jvmupUpdates`, ...).

Every plugin is a thin wrapper. It runs

```
jvmup check <build root> <your arguments>
```

from the build root, streams the report, and maps the exit code:

| jvmup exit | Plugin result |
|---|---|
| `0` | success |
| `1` (updates found, with `--fail-on-updates`) | failure: `jvmup: updates available` |
| `3` (incomplete check, with `--strict`) | failure: `jvmup: check incomplete (exit 3)` |
| `2` or other | failure: `jvmup failed (exit N)` |

The drop-in files differ: they run `jvmup <your arguments> <build root>`, and
Mill's does not map the exit code: Mill succeeds whatever `jvmup` returns, so
it cannot be used as a gate.

The binary is found in this order: the plugin's own setting, the
`JVMUP_BIN` environment variable, `jvmup` on `PATH`.

Each tool has two options:

* **Plugin**: a normal plugin build in `plugins/<tool>/`. Publishing is out
  of scope for now (the `jvmup` command does the same work): build and
  install it locally (version `0.1.0-SNAPSHOT`, group
  `io.github.frikit`).
* **Drop-in**: one file in `plugins/<tool>/drop-in/` that you copy into
  your build or your user configuration. Nothing to build. Maven has no
  drop-in file: use the exec plugin recipe below.

## sbt (1.x and 2.x)

Plugin ([plugins/sbt](../../plugins/sbt/README.md)):

```sh
cd plugins/sbt && sbt +publishLocal
```

```scala
// project/plugins.sbt
addSbtPlugin("io.github.frikit" % "sbt-jvmup" % "0.1.0-SNAPSHOT")
```

```sh
sbt jvmupUpdates
sbt "jvmupUpdates --format markdown --fail-on-updates"
```

Override the binary with `Global / jvmupBinary := Some("/path/to/jvmup")`.

Drop-in: copy `plugins/sbt/drop-in/JvmupPlugin.scala` to
`~/.sbt/1.0/plugins/` (sbt 1, all builds), `~/.config/sbt/2/plugins/`
(sbt 2, all builds) or the build's `project/`.

## Gradle (8.5+)

Plugin ([plugins/gradle](../../plugins/gradle/README.md)):

```sh
gradle --no-daemon -p plugins/gradle build publishToMavenLocal
```

```kotlin
// settings.gradle.kts
pluginManagement {
    repositories {
        mavenLocal()
        gradlePluginPortal()
    }
}

// build.gradle.kts (root project)
plugins {
    id("io.github.frikit.jvmup") version "0.1.0-SNAPSHOT"
}

jvmup {                       // optional
    binary = "/path/to/jvmup"
    args = listOf("--format", "markdown")
}
```

```sh
gradle jvmupUpdates
gradle jvmupUpdates -PjvmupArgs="--fail-on-updates"
```

The task works with the configuration cache.

Drop-in: copy `plugins/gradle/drop-in/jvmup.gradle` to `~/.gradle/init.d/`
(all builds), or run `gradle -I plugins/gradle/drop-in/jvmup.gradle jvmupUpdates`.

## Maven

Plugin ([plugins/maven](../../plugins/maven/README.md)):

```sh
mvn -f plugins/maven/pom.xml install
```

```sh
mvn io.github.frikit:jvmup-maven-plugin:0.1.0-SNAPSHOT:updates
mvn io.github.frikit:jvmup-maven-plugin:0.1.0-SNAPSHOT:updates \
    -Djvmup.args='--format markdown --fail-on-updates'
```

Properties: `jvmup.binary`, `jvmup.args`, `jvmup.skip`. The goal runs once
for the whole reactor.

Zero-install alternative with the exec plugin:

```sh
mvn -q -N org.codehaus.mojo:exec-maven-plugin:3.5.0:exec -Dexec.executable=jvmup \
    '-Dexec.args=--fail-on-updates ${maven.multiModuleProjectDirectory}'
```

## Mill (1.x)

Plugin ([plugins/mill](../../plugins/mill/README.md)):

```sh
cd plugins/mill && mill publishLocal
```

```scala
//| mvnDeps:
//| - io.github.frikit::mill-jvmup::0.1.0-SNAPSHOT
```

The plugin is built for Mill 1.4.2. Mill 1.0.6 cannot load it (its Scala is
older): use the drop-in there, which is tested with both.

```sh
mill io.github.frikit.mill.jvmup.Jvmup/updates --fail-on-updates
```

For a shorter `mill jvmupUpdates`, mix `io.github.frikit.mill.jvmup.JvmupModule`
into the root module. Override the binary with `mill -Djvmup.binary=/path/to/jvmup ...`.

Drop-in: paste `plugins/mill/drop-in/jvmup.mill` into `build.mill`, then
`./mill jvmupUpdates`.

## Nested builds

`jvmup` starts the build tool again on the same build while the plugin's
task is running. The integration tests run the real `jvmup` this way from
the sbt, Gradle and Mill drop-ins and the Mill and Maven plugins.

The Mill plugin and drop-in tell `jvmup` which build runs it
(`JVMUP_MILL_BUILD`). `jvmup` then runs Mill with `--no-build-lock`: the
outer Mill holds the lock on `out/` until the task ends, so the nested one
would wait for it for ever. With `jvmup` 0.63 or older, start the outer run
with `mill --no-build-lock` instead. If you see a lock or server error, run
`jvmup` directly.
