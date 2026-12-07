package io.github.frikit.jvmup;

import java.io.File;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import org.apache.maven.plugin.AbstractMojo;
import org.apache.maven.plugin.MojoExecutionException;
import org.apache.maven.plugin.MojoFailureException;
import org.apache.maven.plugins.annotations.Mojo;
import org.apache.maven.plugins.annotations.Parameter;
import org.apache.maven.shared.utils.cli.CommandLineException;
import org.apache.maven.shared.utils.cli.CommandLineUtils;

/** Reports dependency and plugin updates for the reactor. */
@Mojo(name = "updates", aggregator = true, threadSafe = true)
public class UpdatesMojo extends AbstractMojo {
    @Parameter(property = "jvmup.binary", defaultValue = "${env.JVMUP_BIN}")
    private String binary;

    @Parameter(property = "jvmup.args")
    private String args;

    @Parameter(property = "jvmup.skip", defaultValue = "false")
    private boolean skip;

    @Parameter(defaultValue = "${session.topLevelProject.basedir}", readonly = true, required = true)
    private File firstProject;

    @Parameter(defaultValue = "${session.executionRootDirectory}", readonly = true, required = true)
    private File root;

    @Parameter(defaultValue = "${project.basedir}", readonly = true, required = true)
    private File basedir;

    @Override
    public void execute() throws MojoExecutionException, MojoFailureException {
        // Maven also calls inherited lifecycle executions in each child.
        if (skip || !firstProject.equals(basedir)) {
            return;
        }
        String executable = binary == null || binary.isEmpty() ? "jvmup" : binary;
        List<String> command = new ArrayList<>(List.of(executable, "check", root.getAbsolutePath()));
        if (args != null) {
            try {
                command.addAll(Arrays.asList(CommandLineUtils.translateCommandline(args)));
            } catch (CommandLineException e) {
                throw new MojoExecutionException("Invalid jvmup.args: " + e.getMessage(), e);
            }
        }

        int exit;
        try {
            Process process = new ProcessBuilder(command).directory(root).inheritIO().start();
            try {
                exit = process.waitFor();
            } catch (InterruptedException e) {
                process.destroy();
                Thread.currentThread().interrupt();
                throw new MojoExecutionException("Interrupted while running jvmup", e);
            }
        } catch (IOException e) {
            throw new MojoExecutionException("Cannot run " + executable + " in " + root, e);
        }

        if (exit == 1) {
            throw new MojoFailureException("jvmup: updates available");
        }
        if (exit == 3) {
            throw new MojoFailureException("jvmup: check incomplete (exit 3)");
        }
        if (exit != 0) {
            throw new MojoExecutionException("jvmup failed (exit " + exit + ")");
        }
    }
}
