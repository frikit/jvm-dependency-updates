# mill-jvmup

From this directory, run `mill publishLocal` with Mill 1.4.2. This installs
`io.github.frikit:mill-jvmup_mill1_3:0.1.0-SNAPSHOT` in local Ivy.
Run `./test.sh` to test a consumer against that installation.

Add the dependency to the header of the consuming `build.mill`:

```scala
//| mvnDeps:
//| - io.github.frikit::mill-jvmup::0.1.0-SNAPSHOT
```

Run the external command from the build root:

```sh
mill --no-build-lock io.github.frikit.mill.jvmup.Jvmup/updates --format markdown
```

`--no-build-lock` is needed: `jvmup` runs Mill again on the same build, and that
run would wait for the lock of the first one and never end.

For the shorter `mill --no-build-lock jvmupUpdates`, mix the trait into your root module:

```scala
package build
import io.github.frikit.mill.jvmup.JvmupModule

object `package` extends JvmupModule
```

Both commands stream the report and forward their arguments to the native binary.
Use `mill --no-build-lock -Djvmup.binary=/path/to/jvmup jvmupUpdates --fail-on-updates` to
override `JVMUP_BIN` and the default `jvmup` on PATH. Exit 1 fails the command
with `updates available`, exit 3 (an incomplete check with `--strict`) with
`jvmup: check incomplete (exit 3)`. Other nonzero exits show
`jvmup failed (exit N)`.

For a single-file installation, see [the drop-in](drop-in/jvmup.mill).
