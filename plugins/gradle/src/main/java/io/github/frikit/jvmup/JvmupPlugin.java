package io.github.frikit.jvmup;

import java.util.Arrays;
import java.util.List;
import org.gradle.api.GradleException;
import org.gradle.api.Plugin;
import org.gradle.api.Project;
import org.gradle.api.provider.Provider;

public class JvmupPlugin implements Plugin<Project> {
    @Override
    public void apply(Project project) {
        if (!project.getPath().equals(":")) {
            throw new GradleException("Apply io.github.frikit.jvmup to the root project");
        }
        JvmupExtension extension = project.getExtensions().create("jvmup", JvmupExtension.class);
        extension.getBinary().convention(project.getProviders().environmentVariable("JVMUP_BIN")
                .filter(value -> !value.isEmpty()).orElse("jvmup"));
        Provider<List<String>> extraArgs = project.getProviders().gradleProperty("jvmupArgs")
                .map(String::trim).filter(value -> !value.isEmpty())
                .map(value -> Arrays.asList(value.split("\\s+"))).orElse(List.of());

        project.getTasks().register("jvmupUpdates", JvmupUpdates.class, task -> {
            task.setGroup("help");
            task.setDescription("Reports dependency and plugin updates with jvmup.");
            task.getRootDirectory().set(project.getLayout().getProjectDirectory());
            task.getBinary().set(extension.getBinary());
            task.getArgs().set(extension.getArgs());
            task.getArgs().addAll(extraArgs);
        });
    }
}
