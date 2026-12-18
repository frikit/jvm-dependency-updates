package maven

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const extensionsXML = `<?xml version="1.0" encoding="UTF-8"?>
<extensions xmlns="http://maven.apache.org/EXTENSIONS/1.0.0">
  <extension>
    <groupId>kr.motd.maven</groupId>
    <artifactId>os-maven-plugin</artifactId>
    <version>1.7.1</version>
  </extension>
  <extension><groupId>g</groupId><artifactId>from-property</artifactId><version>${ext.version}</version></extension>
  <extension><groupId>g</groupId><artifactId>no-version</artifactId></extension>
</extensions>
`

func TestCoreExtensions(t *testing.T) {
	all := []string{
		"kr.motd.maven:os-maven-plugin:1.7.1:build::3",
		"g:from-property:${ext.version}:build:Maven property in .mvn/extensions.xml:8",
		"g:no-version::build:extension has no version:9",
	}
	for _, tc := range []struct {
		name    string
		files   map[string]string
		dir     string // project root below the temporary directory
		file    string // extensions.xml the rows point to
		version string // the Maven version
		want    []string
		warning bool
	}{
		{"none", map[string]string{"pom.xml": "<project/>"}, ".", "", "", nil, false},
		{"in the project", map[string]string{".mvn/extensions.xml": extensionsXML}, ".", ".mvn/extensions.xml", "", all, false},
		{"in a directory above", map[string]string{".mvn/extensions.xml": extensionsXML, "app/pom.xml": "<project/>"}, "app", ".mvn/extensions.xml", "", all, false},
		// Maven stops at the nearest .mvn directory, even without extensions.xml.
		{"nearest .mvn wins", map[string]string{".mvn/extensions.xml": extensionsXML, "app/.mvn/maven.config": "-B"}, "app", "", "", nil, false},
		// Maven 3.3.1 is the first to read the file (checked with 3.2.5,
		// 3.3.1 and 3.3.9) (#35).
		{"Maven 3.3.1", map[string]string{".mvn/extensions.xml": extensionsXML}, ".", ".mvn/extensions.xml", "3.3.1", all, false},
		{"Maven 3.2.5 ignores the file", map[string]string{".mvn/extensions.xml": extensionsXML}, ".", "", "3.2.5", nil, true},
		{"Maven 3.2.5, no file", map[string]string{"pom.xml": "<project/>"}, ".", "", "3.2.5", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeTree(t, tmp, tc.files)
			deps, warning, err := coreExtensions(filepath.Join(tmp, filepath.FromSlash(tc.dir)), "", tc.version)
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(tmp, ".mvn", "extensions.xml") + " not reported: Maven 3.2.5 does not read it (Maven 3.3.1 and later do)"; tc.warning && warning != want || !tc.warning && warning != "" {
				t.Errorf("warning %q", warning)
			}
			var got []string
			for _, d := range deps {
				if d.Source == nil || d.Source.File != filepath.Join(tmp, filepath.FromSlash(tc.file)) {
					t.Errorf("%s source %+v", d.Artifact, d.Source)
				}
				got = append(got, fmt.Sprintf("%s:%s:%s:%s:%s:%d", d.Group, d.Artifact, d.Version, d.Kind, d.UncheckedReason, d.Source.Line))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("extensions\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	tmp := t.TempDir()
	writeTree(t, tmp, map[string]string{".mvn/extensions.xml": "<extensions><extension>"})
	if _, _, err := coreExtensions(tmp, "", ""); err == nil {
		t.Error("invalid extensions.xml: no error")
	}
	// The .mvn folder Maven reads, when known, wins over the nearest one:
	// a JAR-based ../mvnw or MAVEN_BASEDIR reads the parent's (#179).
	tmp = t.TempDir()
	writeTree(t, tmp, map[string]string{".mvn/extensions.xml": extensionsXML, "app/.mvn/maven.config": "-B"})
	if deps, _, err := coreExtensions(filepath.Join(tmp, "app"), tmp, ""); err != nil || len(deps) != 3 {
		t.Errorf("base folder: %+v, %v", deps, err)
	}
	if deps, _, err := coreExtensions(tmp, filepath.Join(tmp, "app"), ""); err != nil || len(deps) != 0 {
		t.Errorf("base folder without extensions.xml: %+v, %v", deps, err)
	}
}

// Neither the effective POM reader nor the POM reader reports the
// extensions of .mvn/extensions.xml when Maven 3.2.5 runs the build; both
// say why (#35).
func TestCoreExtensionsOfOldMaven(t *testing.T) {
	const pom = `<project><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></project>`
	for _, version := range []string{"3.2.5", "3.3.9"} {
		t.Run(version, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, map[string]string{"pom.xml": pom, ".mvn/extensions.xml": extensionsXML})
			effective, err := readProject(root, "", version, strings.NewReader(effectiveXML(pom)))
			if err != nil {
				t.Fatal(err)
			}
			static, err := staticProject(root, testSession(t, root, func(env *sessionEnv) { env.runtime.version = version }))
			if err != nil {
				t.Fatal(err)
			}
			for name, p := range map[string]*model.Project{"effective POM": effective, "POM files": static} {
				var rows []string
				for _, d := range p.Modules[0].Dependencies {
					rows = append(rows, d.Artifact)
				}
				warned := slices.ContainsFunc(p.Warnings, func(w string) bool {
					return strings.Contains(w, "extensions.xml not reported: Maven 3.2.5 does not read it")
				})
				if old := version == "3.2.5"; old != warned || old == slices.Contains(rows, "os-maven-plugin") {
					t.Errorf("%s: rows %q, warnings %q", name, rows, p.Warnings)
				}
			}
		})
	}
}
