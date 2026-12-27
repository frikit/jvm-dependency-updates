package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// The sbt and Gradle drop-ins and the Maven plugin run the real jvmup, which
// starts the build tool again on the same build (#263), in the build root
// with the documented command (#275). The plugins' own tests run a stand-in;
// Mill's drop-in is tested in internal/extract/mill, for each Mill version.
func TestIntegrationDropIns(t *testing.T) {
	integrationOnly(t)
	jvmup := extracttest.BuildJvmup(t)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JVMUP_BIN", jvmup)
	// updates runs the command that ends with jvmup's flags, twice: with
	// --fail-on-updates it fails, and jvmup's own export command, which is
	// no flag, is refused as jvmup check refuses it.
	updates := func(t *testing.T, dir, bin string, args func(flags string) []string) {
		for flags, want := range map[string]string{
			"--fail-on-updates": "jvmup: updates available",
			"export":            "jvmup failed (exit 2)",
		} {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
			defer cancel()
			cmd := extract.Command(ctx, dir, bin, args(flags)...)
			cmd.WaitDelay = 10 * time.Second
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("%s %q did not end:\n%s", bin, args(flags), out)
			}
			if err == nil || !strings.Contains(string(out), want) {
				t.Errorf("%s %q: %v, want failure %q\n%s", bin, args(flags), err, want, out)
			}
			if flags != "export" && !strings.Contains(string(out), "org.slf4j:slf4j-api") {
				t.Errorf("%s %q shows no report:\n%s", bin, args(flags), out)
			}
		}
	}
	t.Run("sbt", func(t *testing.T) {
		dropIn, err := os.ReadFile(filepath.Join(plugins, "sbt", "drop-in", "JvmupPlugin.scala"))
		if err != nil {
			t.Fatal(err)
		}
		dir := writeBuild(t, map[string]string{
			"build.sbt":                 "scalaVersion := \"2.13.16\"\nlibraryDependencies += \"org.slf4j\" % \"slf4j-api\" % \"1.7.36\"\n",
			"project/build.properties":  "sbt.version=1.13.2\n",
			"project/JvmupPlugin.scala": string(dropIn),
		})
		updates(t, dir, "sbt", func(flags string) []string { return []string{"jvmupUpdates " + flags} })
	})
	t.Run("gradle", func(t *testing.T) {
		dir := writeBuild(t, map[string]string{
			"settings.gradle": "rootProject.name = 'app'\n",
			"build.gradle":    "plugins { id 'java' }\nrepositories { mavenCentral() }\ndependencies { implementation 'org.slf4j:slf4j-api:1.7.36' }\n",
		})
		t.Setenv("GRADLE_USER_HOME", extracttest.GradleHome(t))
		updates(t, dir, "gradle", func(flags string) []string {
			return []string{"-I", filepath.Join(plugins, "gradle", "drop-in", "jvmup.gradle"), "-PjvmupArgs=" + flags, "jvmupUpdates"}
		})
	})
	t.Run("maven", func(t *testing.T) {
		plugin := extracttest.CopyWithSpaces(t, filepath.Join(plugins, "maven"))
		// The plugin is installed in a local repository of the test's own,
		// in front of the user's, which is only read.
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		repo := []string{"-B", "-Dmaven.repo.local=" + t.TempDir(), "-Dmaven.repo.local.tail=" + filepath.Join(home, ".m2", "repository")}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
		defer cancel()
		if out, err := extract.Command(ctx, plugin, "mvn", append(repo, "-q", "-Dinvoker.skip=true", "install")...).CombinedOutput(); err != nil {
			t.Fatalf("mvn install: %v\n%s", err, out)
		}
		dir := writeBuild(t, map[string]string{"pom.xml": `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId>
  <artifactId>app</artifactId>
  <version>1</version>
  <dependencies>
    <dependency>
      <groupId>org.slf4j</groupId>
      <artifactId>slf4j-api</artifactId>
      <version>1.7.36</version>
    </dependency>
  </dependencies>
</project>
`})
		updates(t, dir, "mvn", func(flags string) []string {
			return append(repo[:len(repo):len(repo)], "io.github.frikit:jvmup-maven-plugin:0.1.0-SNAPSHOT:updates", "-Djvmup.args="+flags)
		})
	})
}
