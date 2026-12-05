# Maven

Maven has no cheap way to add a goal without publishing a plugin, so run the
binary directly from the reactor root:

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
