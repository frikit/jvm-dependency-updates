# mill-jvmup

The plugin runs on every Mill 1.x (tested with 1.0.6 and 1.4.2).
From this directory, run `mill publishLocal`. This installs
`io.github.frikit:mill-jvmup_mill1_3:0.1.0-SNAPSHOT` in local Ivy.
Run `./test.sh` to test a consumer against that installation, with a stand-in
for `jvmup` and with the real one (needs Go, and as `mill` on PATH Mill's
launcher script, which runs both versions; Homebrew's runs only its own).

Add the dependency to the header of the consuming `build.mill`:

```scala
//| mvnDeps:
//| - io.github.frikit::mill-jvmup::0.1.0-SNAPSHOT
```

Run the external command from the build root:

```sh
mill io.github.frikit.mill.jvmup.Jvmup/updates --format markdown
```

With `jvmup` 0.63 or older, start Mill with `--no-build-lock`.

For the shorter `mill jvmupUpdates`, mix the trait into your root module:

```scala
package build
import io.github.frikit.mill.jvmup.JvmupModule

object `package` extends JvmupModule
```

Both commands stream the report and forward their arguments to the native binary.
Use `mill -Djvmup.binary=/path/to/jvmup jvmupUpdates --fail-on-updates` to
override `JVMUP_BIN` and the default `jvmup` on PATH. Exit 1 fails the command
with `updates available`, exit 3 (an incomplete check with `--strict`) with
`jvmup: check incomplete (exit 3)`. Other nonzero exits show
`jvmup failed (exit N)`.

For a single-file installation, see [the drop-in](drop-in/jvmup.mill).
