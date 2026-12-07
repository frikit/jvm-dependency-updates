package gradle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// KGP 2.4+ adds kotlinAbiValidationCompatClasspath to every Kotlin project,
// with kotlin-build-tools-compat at the plugin version and kotlin-build-tools-impl
// pinned strictly to a version of its own. Both belong to the plugin.
func TestIntegrationKotlinPluginToolClasspaths(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"settings.gradle.kts": `rootProject.name = "kgp-tools"
dependencyResolutionManagement { repositories { mavenCentral() } }`,
		"build.gradle.kts": `plugins { kotlin("jvm") version "2.5.0" }
dependencies {
    testImplementation(kotlin("test"))
    // An explicit override of a toolchain classpath stays visible.
    "kotlinBuildToolsApiClasspath"("org.jetbrains.kotlin:kotlin-build-tools-impl:2.4.21")
}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Modules[0]
	wantDependency(t, m, "org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.jvm.gradle.plugin", "2.5.0", "plugins", "plugin")
	wantDependency(t, m, "org.jetbrains.kotlin", "kotlin-build-tools-impl", "2.4.21", "kotlinBuildToolsApiClasspath", "library")
	for _, d := range m.Dependencies {
		if strings.Contains(d.Scope, "AbiValidation") {
			t.Errorf("Kotlin plugin internal dependency reported: %+v", d)
		}
	}
	if len(m.Dependencies) != 3 {
		t.Errorf("unexpected dependencies: %+v", m.Dependencies)
	}
}

// kotlin-dsl requests the plugin version that Gradle expects and adds the Kotlin
// that Gradle embeds; Kover adds its agent to configurations of its own. None of
// it is written in the build, so only the user's plugin and library remain.
func TestIntegrationPluginToolDependencies(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"settings.gradle.kts": `rootProject.name = "plugin-tools"`,
		"build.gradle.kts": "plugins {\n    `kotlin-dsl`\n    id(\"org.jetbrains.kotlinx.kover\") version \"0.9.11\"\n}\n" +
			`repositories { gradlePluginPortal() }
dependencies { implementation("com.diffplug.spotless:spotless-plugin-gradle:6.0.0") }`,
	})
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Modules[0]
	wantDependency(t, m, "org.jetbrains.kotlinx.kover", "org.jetbrains.kotlinx.kover.gradle.plugin", "0.9.11", "plugins", "plugin")
	wantDependency(t, m, "com.diffplug.spotless", "spotless-plugin-gradle", "6.0.0", "implementation", "library")
	if len(m.Dependencies) != 2 {
		t.Errorf("unexpected dependencies: %+v", m.Dependencies)
	}
}
