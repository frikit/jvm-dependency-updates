# Build-tool plugins

Optional tasks that run the `jvmup` binary from inside a build tool. They
contain no checking logic; see
[docs/integration/build-tool-plugins.md](../docs/integration/build-tool-plugins.md)
for installation and usage.

| Directory | Plugin | Drop-in |
|---|---|---|
| [sbt](sbt/) | `io.github.frikit:sbt-jvmup` (sbt 1 and 2) | `drop-in/JvmupPlugin.scala` |
| [gradle](gradle/) | plugin id `io.github.frikit.jvmup` (Gradle 8.5+) | `drop-in/jvmup.gradle` (init script) |
| [maven](maven/) | `io.github.frikit:jvmup-maven-plugin`, goal `updates` | exec-maven-plugin recipe in its README |
| [mill](mill/) | `io.github.frikit::mill-jvmup` (Mill 1.x) | `drop-in/jvmup.mill` |

Each directory is an independent build with its own tests; CI builds and
tests all four, and runs jvmup itself from inside each tool
(`plugins/run-jvmup.sh`). Publishing them is out of scope for now: install them locally as the
plugin READMEs describe.
