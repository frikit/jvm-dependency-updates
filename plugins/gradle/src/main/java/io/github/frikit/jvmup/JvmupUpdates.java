package io.github.frikit.jvmup;

import java.io.File;
import javax.inject.Inject;
import org.gradle.api.DefaultTask;
import org.gradle.api.GradleException;
import org.gradle.api.file.DirectoryProperty;
import org.gradle.api.provider.ListProperty;
import org.gradle.api.provider.Property;
import org.gradle.api.tasks.Input;
import org.gradle.api.tasks.Internal;
import org.gradle.api.tasks.TaskAction;
import org.gradle.process.ExecOperations;
import org.gradle.work.DisableCachingByDefault;

@DisableCachingByDefault(because = "Checks current repository metadata on every invocation")
public abstract class JvmupUpdates extends DefaultTask {
    @Inject protected abstract ExecOperations getExecOperations();
    @Internal public abstract DirectoryProperty getRootDirectory();
    @Input public abstract Property<String> getBinary();
    @Input public abstract ListProperty<String> getArgs();

    @TaskAction
    public void check() {
        File root = getRootDirectory().getAsFile().get();
        int exit = getExecOperations().exec(spec -> {
            spec.workingDir(root);
            spec.commandLine(getBinary().get(), "check", root.getAbsolutePath());
            spec.args(getArgs().get());
            spec.setIgnoreExitValue(true);
        }).getExitValue();
        if (exit == 1) {
            throw new GradleException("jvmup: updates available");
        }
        if (exit == 3) {
            throw new GradleException("jvmup: check incomplete (exit 3)");
        }
        if (exit != 0) {
            throw new GradleException("jvmup failed (exit " + exit + ")");
        }
    }
}
