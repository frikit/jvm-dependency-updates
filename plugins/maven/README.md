# Maven plugin

From the repository root, build the plugin, run its Maven Invoker tests and
install it into your local Maven repository:

```sh
mvn -f plugins/maven/pom.xml install
```

Run the goal once from the reactor root:

```sh
mvn io.github.frikit:jvmup-maven-plugin:0.1.0-SNAPSHOT:updates
```

Set `-Djvmup.binary=/path/to/jvmup` to select the executable. Otherwise the
goal uses `JVMUP_BIN`, then `jvmup` on PATH. Set `-Djvmup.skip=true` to skip
the check. Pass CLI arguments with `-Djvmup.args='--format markdown --fail-on-updates'`.
Use quotes inside the property value for arguments containing spaces.
The goal streams the report and fails if jvmup exits with a nonzero status:
`jvmup: updates available` for exit 1, `jvmup: check incomplete (exit 3)`
for an incomplete check with `--strict`, `jvmup failed (exit N)` otherwise.

The plugin needs Maven 3.9.16 or later, running on Java 17 or later.

## Zero-install alternative

Run the binary directly from the reactor root:

```sh
jvmup                      # same as: jvmup check .
jvmup --format markdown    # for a pull request comment
```

To call it from a Maven lifecycle (for example in CI), use the exec plugin:

```xml
<plugin>
  <groupId>org.codehaus.mojo</groupId>
  <artifactId>exec-maven-plugin</artifactId>
  <version>3.5.0</version>
  <configuration>
    <executable>jvmup</executable>
    <arguments><argument>${maven.multiModuleProjectDirectory}</argument></arguments>
  </configuration>
</plugin>
```

and run `mvn exec:exec -N`. Without touching the POM:

```sh
mvn -q -N org.codehaus.mojo:exec-maven-plugin:3.5.0:exec -Dexec.executable=jvmup \
    '-Dexec.args=--fail-on-updates ${maven.multiModuleProjectDirectory}'
```
