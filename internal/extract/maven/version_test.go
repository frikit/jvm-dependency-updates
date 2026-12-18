package maven

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestMavenVersion(t *testing.T) {
	const maven3 = `<projects><project><build>
<directory>/p/target</directory>  <!-- org.apache.maven:maven-model-builder:3.9.11:super-pom, line 58 -->
</build></project></projects>`
	wrapper := &model.Dependency{Version: "3.8.8"}
	for _, tc := range []struct {
		name, effective string
		wrapper         *model.Dependency
		want            string
	}{
		{"super POM origin", maven3, nil, "3.9.11"},
		{"wrapper wins", maven3, wrapper, "3.8.8"},
		{"unreadable wrapper", maven3, &model.Dependency{UncheckedReason: "cannot identify Maven version"}, "3.9.11"},
		// Maven 4's DefaultSuperPomProvider appends the model version.
		{"Maven 4", `<!--org.apache.maven:maven-api-impl:4.0.0-rc-5:super-pom-4.1.0, line 3-->`, nil, "4.0.0-rc-5"},
		{"wrapper only", `<project/>`, wrapper, "3.8.8"},
		{"no origin", `<project><!-- demo:app:1, line 4 --></project>`, nil, ""},
		{"not a version", `<!-- org.apache.maven:maven-impl:null:super-pom -->`, nil, ""},
		{"not the super POM", `<!-- org.apache.maven:maven-core:3.9.11:pom, line 1 -->`, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mavenVersion([]byte(tc.effective), tc.wrapper); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadProjectSetsMavenVersion(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "pom.xml"), `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version></project>`, 0600)
	effective := `<?xml version="1.0" encoding="UTF-8"?>
<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
<build><directory>/p/target</directory>  <!-- org.apache.maven:maven-model-builder:3.10.2:super-pom, line 58 --></build></project>`
	p, err := readProject(root, "", "", strings.NewReader(effective))
	if err != nil || p.ToolVersion != "3.10.2" {
		t.Fatalf("%+v, %v", p, err)
	}
	// Wrapper properties without the script: jvmup ran mvn, whose version
	// decides how .mvn/maven.config is read (#17).
	writeTree(t, root, map[string]string{filepath.Join(".mvn", "wrapper", "maven-wrapper.properties"): "distributionUrl=https://example.invalid/apache-maven-3.9.6-bin.zip\n"})
	p, err = readProject(root, "", "", strings.NewReader(effective))
	if err != nil || p.ToolVersion != "3.10.2" || wrapperVersion(root) != "" {
		t.Fatalf("%+v, %v", p, err)
	}
	writeTree(t, root, map[string]string{"mvnw": "", "mvnw.cmd": ""})
	p, err = readProject(root, "", "", strings.NewReader(effective))
	if err != nil || p.ToolVersion != "3.9.6" || wrapperVersion(root) != "3.9.6" {
		t.Fatalf("%+v, %v", p, err)
	}
}
