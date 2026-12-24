package extract

import (
	"strings"
	"testing"
)

func TestJDKHint(t *testing.T) {
	for _, tc := range []struct {
		name, tool, output string
		want               []string
	}{
		{"Gradle 7.2 on Java 21", "Gradle", "Could not open cp_init generic class cache for initialization script '/tmp/jvmup-gradle-1/jvmup.init.gradle'.\n> BUG! exception in phase 'semantic analysis' in source unit '_BuildScript_' Unsupported class file major version 65",
			[]string{"Gradle cannot read class files of major version 65 (Java 21)", "newer than this Gradle version supports", "Set JAVA_HOME to an older JDK, 17 or later, or update Gradle, and run"}},
		{"Gradle 7.2 on Java 17", "Gradle", "Unsupported class file major version 61",
			[]string{"(Java 17)", "noticed. jvmup supports Java 17 and later: update Gradle, and run jvmup again."}},
		{"sbt 1.4 launcher on Java 21", "sbt", "java.lang.UnsupportedOperationException: The Security Manager is deprecated and will be removed in a future release\n[error] [launcher] error during sbt launcher",
			[]string{"this sbt version uses the Java Security Manager", "Set JAVA_HOME to JDK 17, or update sbt"}},
		{"Java 24 and later", "sbt", "java.lang.UnsupportedOperationException: Setting a Security Manager is not supported",
			[]string{"Security Manager"}},
		{"unrelated failure", "Maven", "Non-resolvable parent POM for com.example:app:1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JDKHint(tc.tool, tc.output)
			if tc.want == nil {
				if got != "" {
					t.Fatalf("hint %q, want none", got)
				}
				return
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("hint %q, want %q in it", got, w)
				}
			}
		})
	}
}
