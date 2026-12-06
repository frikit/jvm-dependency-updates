package maven

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeTree writes files under root, creating directories.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, content, 0600)
	}
}

func modulePOMXML(artifact string) string {
	return `<project><parent><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></parent>
<artifactId>` + artifact + `</artifactId>
<dependencies><dependency><groupId>g</groupId><artifactId>` + artifact + `-dep</artifactId><version>1</version></dependency></dependencies>
</project>`
}

func effectiveXML(projects ...string) string {
	return "<projects>" + strings.Join(projects, "") + "</projects>"
}

func effectiveModule(artifact string) string {
	return `<project><parent><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></parent>
<groupId>demo</groupId><artifactId>` + artifact + `</artifactId><version>1</version>
<dependencies><dependency><groupId>g</groupId><artifactId>` + artifact + `-dep</artifactId><version>1</version></dependency></dependencies>
</project>`
}

const profileRoot = `<project><groupId>demo</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging>
<modules><module>child</module></modules>
<profiles>
 <profile><id>on</id><modules><module>extra</module></modules></profile>
 <profile><id>off</id><modules><module>off</module><module>missing</module></modules></profile>
</profiles>
</project>`

// Maven merges the modules of active profiles into the effective <modules>.
const effectiveProfileRoot = `<project><groupId>demo</groupId><artifactId>root</artifactId><version>1</version>
<modules><module>child</module><module>extra</module></modules>
<profiles><profile><id>on</id><modules><module>extra</module></modules></profile>
<profile><id>off</id><modules><module>off</module><module>missing</module></modules></profile></profiles>
</project>`

func moduleNames(t *testing.T, root, effective string) ([]string, []string) {
	t.Helper()
	p, err := readProject(root, strings.NewReader(effective))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
		if m.Name != "root" && (len(m.Dependencies) != 1 || m.Dependencies[0].Artifact != m.Name+"-dep") {
			t.Errorf("%s dependencies: %+v", m.Name, m.Dependencies)
		}
	}
	return names, p.Warnings
}

func TestActiveProfileModulesAreExported(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"pom.xml":       profileRoot,
		"child/pom.xml": modulePOMXML("child"),
		"extra/pom.xml": modulePOMXML("extra"),
		"off/pom.xml":   modulePOMXML("off"),
	})
	for _, tc := range []struct {
		name, effective string
		want            []string
	}{
		{"active profile", effectiveXML(effectiveProfileRoot, effectiveModule("child"), effectiveModule("extra")), []string{"root", "child", "extra"}},
		{"no active profile", effectiveXML(strings.Replace(effectiveProfileRoot, "<module>extra</module></modules>\n<profiles>", "</modules>\n<profiles>", 1), effectiveModule("child")), []string{"root", "child"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names, warnings := moduleNames(t, root, tc.effective)
			if !slices.Equal(names, tc.want) || len(warnings) != 0 {
				t.Fatalf("modules %v, warnings %q; want %v", names, warnings, tc.want)
			}
		})
	}
}

func TestUnmatchedReactorProjectsWarn(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"pom.xml":       strings.Replace(profileRoot, "<module>child</module>", "<module>child</module><module>stale</module>", 1),
		"child/pom.xml": modulePOMXML("child"),
		"extra/pom.xml": modulePOMXML("extra"),
		// The effective project of this module has another version.
		"stale/pom.xml": modulePOMXML("stale"),
	})
	stale := strings.Replace(effectiveModule("stale"), "<version>1</version>\n<dependencies>", "<version>2</version>\n<dependencies>", 1)
	// A module path jvmup cannot read, such as one served by a Maven extension.
	rootProject := strings.Replace(effectiveProfileRoot, "<module>extra</module></modules>", "<module>extra</module><module>gone</module></modules>", 1)
	effective := effectiveXML(rootProject, effectiveModule("child"), effectiveModule("extra"), stale, effectiveModule("ghost"))
	names, warnings := moduleNames(t, root, effective)
	if !slices.Equal(names, []string{"root", "child", "extra"}) {
		t.Errorf("modules %v", names)
	}
	want := []string{filepath.FromSlash("stale/pom.xml") + " (stale): expected one effective project, found 0; skipped",
		filepath.FromSlash("/gone"),
		"reactor project demo:stale:2 has no matching module POM",
		"reactor project demo:ghost:1 has no matching module POM"}
	if len(warnings) != len(want) {
		t.Fatalf("warnings %q", warnings)
	}
	for i, w := range want {
		if !strings.Contains(warnings[i], w) {
			t.Errorf("warning %q does not contain %q", warnings[i], w)
		}
	}
}

func TestUnmatchedRootFails(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"pom.xml": profileRoot})
	if _, err := readProject(root, strings.NewReader(effectiveXML(effectiveModule("child")))); err == nil {
		t.Fatal("root POM without an effective project was accepted")
	}
}
