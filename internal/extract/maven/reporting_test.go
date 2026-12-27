package maven

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// reportingPOM declares reporting plugins: one that <build> has at another
// version, one with a property, one without a version, and one each in an
// active and an inactive profile.
const reportingPOM = `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId><artifactId>app</artifactId><version>1.0</version>
  <properties><jxr.version>3.3.0</jxr.version></properties>
  <build><plugins>
    <plugin><artifactId>maven-javadoc-plugin</artifactId><version>3.5.0</version></plugin>
  </plugins></build>
  <reporting><plugins>
    <plugin>
      <groupId>org.apache.maven.plugins</groupId>
      <artifactId>maven-javadoc-plugin</artifactId>
      <version>3.6.0</version>
    </plugin>
    <plugin>
      <artifactId>maven-jxr-plugin</artifactId>
      <version>${jxr.version}</version>
    </plugin>
    <plugin>
      <artifactId>maven-pmd-plugin</artifactId>
    </plugin>
  </plugins></reporting>
  <profiles>
    <profile>
      <id>on</id>
      <activation><activeByDefault>true</activeByDefault></activation>
      <reporting><plugins>
        <plugin>
          <artifactId>maven-checkstyle-plugin</artifactId>
          <version>3.3.0</version>
        </plugin>
      </plugins></reporting>
    </profile>
    <profile>
      <id>off</id>
      <reporting><plugins>
        <plugin>
          <artifactId>maven-changelog-plugin</artifactId>
          <version>2.3</version>
        </plugin>
      </plugins></reporting>
    </profile>
  </profiles>
</project>
`

var reportingRows = []string{
	"org.apache.maven.plugins:maven-javadoc-plugin:3.5.0:plugin:",
	"org.apache.maven.plugins:maven-javadoc-plugin:3.6.0:plugin:",
	"org.apache.maven.plugins:maven-jxr-plugin:3.3.0:plugin: managed by property jxr.version",
	"org.apache.maven.plugins:maven-checkstyle-plugin:3.3.0:plugin:",
}

func checkReporting(t *testing.T, p *model.Project) {
	t.Helper()
	if len(p.Modules) != 1 {
		t.Fatalf("modules %+v", p.Modules)
	}
	if got := rowsOf(p.Modules[0]); !slices.Equal(got, reportingRows) {
		t.Errorf("rows\n got %q\nwant %q", got, reportingRows)
	}
	for _, d := range p.Modules[0].Dependencies {
		if d.Artifact == "maven-checkstyle-plugin" && (d.Source == nil || filepath.Base(d.Source.File) != "pom.xml" || d.Source.Line != 27) {
			t.Errorf("source %+v, want line 27", d.Source)
		}
	}
}

// The plugins of <reporting> are rows, those of an active profile too (#268).
func TestReportingPlugins(t *testing.T) {
	root := t.TempDir()
	writePOMs(t, root, map[string]string{"pom.xml": reportingPOM})
	p, err := staticProject(root, testSession(t, root))
	if err != nil {
		t.Fatal(err)
	}
	checkReporting(t, p)
}

// The same rows from Maven's effective POM.
func TestMavenIntegrationReporting(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 for real Maven")
	}
	root := t.TempDir()
	writePOMs(t, root, map[string]string{"pom.xml": reportingPOM})
	p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Log: os.Stderr, Command: os.Getenv("JVMUP_TEST_MVN")})
	if err != nil {
		t.Fatal(err)
	}
	checkReporting(t, p)
}
