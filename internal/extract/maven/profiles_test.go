package maven

import (
	"fmt"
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
	p, err := readProject(root, "", "", strings.NewReader(effective))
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
	if _, err := readProject(root, "", "", strings.NewReader(effectiveXML(effectiveModule("child")))); err == nil {
		t.Fatal("root POM without an effective project was accepted")
	}
}

const profileDeclarations = `<project><groupId>demo</groupId><artifactId>app</artifactId><version>1</version>
<dependencies><dependency><groupId>g</groupId><artifactId>shadowed</artifactId><version>1</version></dependency></dependencies>
<profiles>
<profile><id>on</id><properties><lib.version>3</lib.version></properties>
<dependencies>
<dependency><groupId>g</groupId><artifactId>shadowed</artifactId><version>2</version></dependency>
<dependency><groupId>g</groupId><artifactId>lib</artifactId><version>${lib.version}</version></dependency>
</dependencies>
<build><plugins><plugin><artifactId>maven-enforcer-plugin</artifactId><version>3.4.1</version>
<dependencies><dependency><groupId>org.codehaus.mojo</groupId><artifactId>extra-enforcer-rules</artifactId><version>1.7.0</version></dependency></dependencies>
</plugin></plugins></build>
</profile>
<profile><id>off</id>
<dependencies><dependency><groupId>g</groupId><artifactId>lib</artifactId><version>9</version></dependency>
<dependency><groupId>g</groupId><artifactId>off-only</artifactId><version>1</version></dependency></dependencies>
<build><pluginManagement><plugins><plugin><artifactId>maven-gpg-plugin</artifactId><version>1.6</version></plugin></plugins></pluginManagement></build>
</profile>
<profile><id>bom</id>
<dependencyManagement><dependencies><dependency><groupId>org.junit</groupId><artifactId>junit-bom</artifactId><version>5.10.0</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>
</profile>
<profile><id>bom-off</id>
<dependencyManagement><dependencies><dependency><groupId>other</groupId><artifactId>other-bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>
</profile>
</profiles></project>`

// effectiveDeclarations is the verbose effective POM with the profiles "on"
// and "bom" active; origin names the POM and line of each <artifactId>.
func effectiveDeclarations(origin func(line int) string) string {
	return `<project><groupId>demo</groupId><artifactId>app</artifactId><version>1</version>
<properties><lib.version>3</lib.version></properties>
<dependencyManagement><dependencies><dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId>  <!-- org.junit:junit-bom:5.10.0, line 5 -->
<version>5.10.0</version>  <!-- org.junit:junit-bom:5.10.0, line 6 --></dependency></dependencies></dependencyManagement>
<dependencies>
<dependency><groupId>g</groupId><artifactId>shadowed</artifactId>  <!-- ` + origin(6) + ` --><version>2</version></dependency>
<dependency><groupId>g</groupId><artifactId>lib</artifactId>  <!-- ` + origin(7) + ` --><version>3</version></dependency>
</dependencies>
<build><plugins><plugin><artifactId>maven-enforcer-plugin</artifactId>  <!-- ` + origin(9) + ` --><version>3.4.1</version>
<dependencies><dependency><groupId>org.codehaus.mojo</groupId><artifactId>extra-enforcer-rules</artifactId>  <!-- ` + origin(10) + ` --><version>1.7.0</version></dependency></dependencies>
</plugin></plugins></build>
` + profileDeclarations[strings.Index(profileDeclarations, "<profiles>"):]
}

func TestActiveProfileDeclarations(t *testing.T) {
	topLevel := "g:shadowed:1:library:compile:::2"
	for _, tc := range []struct {
		name      string
		effective string
		want      []string
	}{
		{"active profiles", effectiveDeclarations(func(line int) string { return fmt.Sprintf("demo:app:1, line %d", line) }), []string{
			topLevel,
			// The active profile's declaration is what Maven builds; the
			// top-level one stays, as it is declared too.
			"g:shadowed:2:library:compile:::6",
			"g:lib:3:library:compile:property lib.version::7",
			"org.apache.maven.plugins:maven-enforcer-plugin:3.4.1:plugin::::9",
			"org.codehaus.mojo:extra-enforcer-rules:1.7.0:build:maven-enforcer-plugin:::10",
			// A profile with only an import is active when an imported
			// entry names the BOM.
			"org.junit:junit-bom:5.10.0:bom:import:::19",
		}},
		{"declared at other lines", effectiveDeclarations(func(line int) string { return fmt.Sprintf("demo:app:1, line %d", line+100) }), []string{
			topLevel, "org.junit:junit-bom:5.10.0:bom:import:::19",
		}},
		{"declared in another POM", effectiveDeclarations(func(line int) string { return fmt.Sprintf("demo:parent:1, line %d", line) }), []string{
			topLevel, "org.junit:junit-bom:5.10.0:bom:import:::19",
		}},
		{"no origins", effectiveDeclarations(func(int) string { return "" }), []string{
			topLevel, "org.junit:junit-bom:5.10.0:bom:import:::19",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := exportRows(t, profileDeclarations, tc.effective); !slices.Equal(got, tc.want) {
				t.Errorf("rows\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

const profileImports = `<project><parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>
<artifactId>app</artifactId>
<dependencies>
<dependency><groupId>g</groupId><artifactId>imported</artifactId></dependency>
<dependency><groupId>g</groupId><artifactId>from-nested-bom</artifactId></dependency>
</dependencies>
<profiles><profile><id>bom</id>
<dependencyManagement><dependencies><dependency><groupId>g</groupId><artifactId>bom</artifactId><version>3</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>
</profile>
<profile><id>with-lib</id>
<dependencies><dependency><groupId>g</groupId><artifactId>lib</artifactId><version>1</version></dependency></dependencies>
<dependencyManagement><dependencies><dependency><groupId>g</groupId><artifactId>other-bom</artifactId><version>5</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>
</profile></profiles></project>`

// effectiveImports is the effective POM of profileImports with the "bom"
// and "with-lib" profiles active or not.
func effectiveImports(bom, withLib bool) string {
	importedFrom, lib := "g:parent:1, line 5", ""
	if bom {
		importedFrom = "g:bom:3, line 40"
	}
	if withLib {
		lib = `<dependency><groupId>g</groupId><artifactId>lib</artifactId>  <!-- g:app:1, line 11 --><version>1</version></dependency>`
	}
	return `<project><parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>
<groupId>g</groupId><artifactId>app</artifactId><version>1</version>
<dependencyManagement><dependencies>
<dependency><groupId>g</groupId><artifactId>imported</artifactId><version>3</version>  <!-- ` + importedFrom + ` --></dependency>
<dependency><groupId>g</groupId><artifactId>from-nested-bom</artifactId><version>4</version>  <!-- g:nested-bom:4, line 20 --></dependency>
</dependencies></dependencyManagement>
<dependencies>
<dependency><groupId>g</groupId><artifactId>imported</artifactId><version>3</version>  <!-- ` + importedFrom + ` --></dependency>
<dependency><groupId>g</groupId><artifactId>from-nested-bom</artifactId><version>4</version>  <!-- g:nested-bom:4, line 20 --></dependency>
` + lib + `
</dependencies></project>`
}

// Imports of inactive profiles must not change who manages a version.
func TestProfileImportsAndManagement(t *testing.T) {
	parent := "g:parent:1:bom:parent:::1"
	for _, tc := range []struct {
		name         string
		bom, withLib bool
		want         []string
	}{
		{"inactive", false, false, []string{parent,
			"g:imported:3:library:compile:parent g:parent::4",
			"g:from-nested-bom:4:library:compile:parent g:parent::5",
		}},
		{"active import-only profile", true, false, []string{parent,
			"g:imported:3:library:compile:dependencyManagement::4",
			"g:from-nested-bom:4:library:compile:dependencyManagement::5",
			"g:bom:3:bom:import:::8",
		}},
		// The profile's dependency shows it is active, so its import is
		// reported even though the BOM supplies nothing.
		{"active profile with an import", false, true, []string{parent,
			"g:imported:3:library:compile:parent g:parent::4",
			"g:from-nested-bom:4:library:compile:dependencyManagement::5",
			"g:lib:1:library:compile:::11",
			"g:other-bom:5:bom:import:::12",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := exportRows(t, profileImports, effectiveImports(tc.bom, tc.withLib)); !slices.Equal(got, tc.want) {
				t.Errorf("rows\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}
