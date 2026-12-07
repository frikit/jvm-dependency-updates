package io.github.frikit.jvmup;

import java.nio.file.Files;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.List;
import org.gradle.testkit.runner.GradleRunner;
import org.junit.jupiter.api.io.TempDir;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.ValueSource;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

class JvmupPluginTest {
    @TempDir Path project;

    @ParameterizedTest
    @ValueSource(ints = {0, 1, 2, 3, 7})
    void runsFromRootAndReportsExitCode(int code) throws Exception {
        Path root = project.toRealPath();
        Path stub = Files.writeString(root.resolve("stub jvmup"), """
                #!/bin/sh
                pwd -P > cwd
                printf '%s\\n' "$@" > args
                echo stdout-marker
                echo stderr-marker >&2
                exit "$STUB_EXIT"
                """);
        assertTrue(stub.toFile().setExecutable(true));
        Files.writeString(root.resolve("settings.gradle"), "rootProject.name = 'sample'\ninclude 'child'");
        Path child = Files.createDirectory(root.resolve("child"));
        Files.writeString(root.resolve("build.gradle"), """
                plugins { id 'io.github.frikit.jvmup' }
                jvmup {
                    args = ['--command', 'tool with spaces']
                }
                """ + (code == 0 ? "jvmup.binary = file('stub jvmup').absolutePath" : ""));
        var environment = new HashMap<>(System.getenv());
        environment.put("STUB_EXIT", String.valueOf(code));
        environment.put("JVMUP_BIN", code == 0 ? "missing-binary" : stub.toString());
        var runner = GradleRunner.create().withPluginClasspath().withProjectDir(child.toFile())
                .withEnvironment(environment)
                .withArguments(":jvmupUpdates", "--configuration-cache", "-PjvmupArgs=--format   markdown");
        var result = code == 0 ? runner.build() : runner.buildAndFail();
        assertEquals(List.of("check", root.toString(), "--command", "tool with spaces", "--format", "markdown"),
                Files.readAllLines(root.resolve("args")));
        assertEquals(root.toString(), Files.readString(root.resolve("cwd")).trim());
        assertTrue(result.getOutput().contains("stdout-marker"));
        assertTrue(result.getOutput().contains("stderr-marker"));
        if (code != 0) {
            String message = switch (code) {
                case 1 -> "jvmup: updates available";
                case 3 -> "jvmup: check incomplete (exit 3)";
                default -> "jvmup failed (exit " + code + ")";
            };
            assertTrue(result.getOutput().contains(message));
        }
    }
}
