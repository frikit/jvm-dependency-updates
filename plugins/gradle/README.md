# Gradle plugin

From the repository root, build the plugin, run its TestKit tests and install
it into your local Maven repository:

```sh
gradle --no-daemon -p plugins/gradle build publishToMavenLocal
```

Add `mavenLocal()` to the plugin repositories in `settings.gradle(.kts)`.
For a build using only the default Gradle Plugin Portal, use:

```kotlin
pluginManagement {
    repositories {
        mavenLocal()
        gradlePluginPortal()
    }
}
```

Apply the plugin to the root project in `build.gradle(.kts)`:

```kotlin
plugins {
    id("io.github.frikit.jvmup") version "0.1.0-SNAPSHOT"
}
```

Run `gradle --no-daemon jvmupUpdates`. The task streams the report and fails
if jvmup exits with a nonzero status: `jvmup: updates available` for exit 1,
`jvmup: check incomplete (exit 3)` for an incomplete check with `--strict`,
`jvmup failed (exit N)` otherwise. It supports Gradle 8.5+ and the
configuration cache. To override the executable or supply arguments:

```kotlin
jvmup {
    binary = "/path/to/jvmup"
    args = listOf("--format", "markdown")
}
```

In Groovy use `args = ['--format', 'markdown']`. The binary defaults to
`JVMUP_BIN`, then `jvmup` on PATH. Arguments from `-PjvmupArgs="--fail-on-updates"`
are split on whitespace and appended to the configured list. Use the list
for an argument containing spaces.

## Standalone init script

As an alternative to installing the plugin, run
`gradle --no-daemon -I /path/to/drop-in/jvmup.gradle jvmupUpdates`, or copy
[the init script](drop-in/jvmup.gradle) to `~/.gradle/init.d/`.
