# sbt-jvmup

From this directory, run `sbt +publishLocal` to install both plugin variants in
local Ivy. Run `sbt +scripted` to exercise both variants. The builds target sbt 1.9.9 (Scala 2.12) and sbt 2.1.1 (Scala 3).

Add this line to the consuming build's `project/plugins.sbt`:

```scala
addSbtPlugin("io.github.frikit" % "sbt-jvmup" % "0.1.0-SNAPSHOT")
```

Run `sbt jvmupUpdates` or `sbt "jvmupUpdates --format markdown --fail-on-updates"`.
The command checks the build root, including when invoked from a subproject.
Install the native `jvmup` on PATH, set `JVMUP_BIN`, or override both in `build.sbt`:

```scala
Global / jvmupBinary := Some("/path/to/jvmup")
```

The report streams to the console. Exit 1 fails the command with
`updates available`, exit 3 (an incomplete check with `--strict`) with
`jvmup: check incomplete (exit 3)`. Other nonzero exits show
`jvmup failed (exit N)`.

For a single-file installation, see [the drop-in](drop-in/JvmupPlugin.scala).
