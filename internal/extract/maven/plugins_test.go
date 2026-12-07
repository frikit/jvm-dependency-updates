package maven

import (
	"encoding/xml"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// exportRows exports one module from a raw and an effective POM and
// describes each row as group:artifact:version:kind:scope:managedBy:unchecked:line.
func exportRows(t *testing.T, raw, effective string) []string {
	t.Helper()
	var declaration pom
	if err := xml.Unmarshal([]byte(raw), &declaration); err != nil {
		t.Fatal(err)
	}
	projects, err := effectiveProjects(strings.NewReader(effective))
	if err != nil {
		t.Fatal(err)
	}
	m := modulePOM{path: "pom.xml", data: []byte(raw), raw: declaration, effective: projects[0], props: projects[0].values()}
	local := map[coordinate]bool{projects[0].coordinate: true, {"demo", "checks", "1"}: true}
	var rows []string
	for _, d := range m.export(local, nil).Dependencies {
		line := 0
		if d.Source != nil {
			line = d.Source.Line
		}
		rows = append(rows, fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%d", d.Group, d.Artifact, d.Version, d.Kind, d.Scope, d.ManagedBy, d.UncheckedReason, line))
	}
	return rows
}

const pluginHead = `<project>
<parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>3</version></parent>
<groupId>demo</groupId><artifactId>app</artifactId><version>1</version>
`

func TestPluginDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, raw, effective string
		want                 []string
	}{
		{
			name: "literal and property versions",
			raw: pluginHead + `<properties><checkstyle.version>9.0</checkstyle.version></properties>
<build><plugins><plugin>
<artifactId>maven-checkstyle-plugin</artifactId><version>3.1.2</version>
<dependencies>
<dependency><groupId>com.puppycrawl.tools</groupId><artifactId>checkstyle</artifactId><version>${checkstyle.version}</version></dependency>
<dependency>
  <groupId>io.spring.nohttp</groupId><artifactId>nohttp-checkstyle</artifactId><version>0.0.11</version></dependency>
</dependencies>
</plugin></plugins></build></project>`,
			effective: pluginHead + `<properties><checkstyle.version>9.0</checkstyle.version></properties>
<build><plugins><plugin>
<artifactId>maven-checkstyle-plugin</artifactId><version>3.1.2</version>
<dependencies>
<dependency><groupId>com.puppycrawl.tools</groupId><artifactId>checkstyle</artifactId><version>9.0</version><scope>compile</scope></dependency>
<dependency><groupId>io.spring.nohttp</groupId><artifactId>nohttp-checkstyle</artifactId><version>0.0.11</version><scope>compile</scope></dependency>
</dependencies>
</plugin></plugins></build></project>`,
			want: []string{
				"org.springframework.boot:spring-boot-starter-parent:3:bom:parent:::2",
				"org.apache.maven.plugins:maven-checkstyle-plugin:3.1.2:plugin::::5",
				"com.puppycrawl.tools:checkstyle:9.0:build:maven-checkstyle-plugin:property checkstyle.version::4",
				"io.spring.nohttp:nohttp-checkstyle:0.0.11:build:maven-checkstyle-plugin:::9",
			},
		},
		{
			// As for libraries, a version from a property of an external
			// parent is checked; the source is the declaration.
			name: "property of an external parent, in plugin management",
			raw: pluginHead + `<build><pluginManagement><plugins><plugin>
<groupId>org.liquibase</groupId><artifactId>liquibase-maven-plugin</artifactId><version>${liquibase.version}</version>
<dependencies><dependency><groupId>org.hibernate.orm</groupId><artifactId>hibernate-core</artifactId><version>${hibernate.version}</version></dependency></dependencies>
</plugin></plugins></pluginManagement></build></project>`,
			effective: pluginHead + `<build><pluginManagement><plugins><plugin>
<groupId>org.liquibase</groupId><artifactId>liquibase-maven-plugin</artifactId><version>4.31.0</version>
<dependencies><dependency><groupId>org.hibernate.orm</groupId><artifactId>hibernate-core</artifactId><version>6.6.0.Final</version><scope>compile</scope></dependency></dependencies>
</plugin></plugins></pluginManagement></build></project>`,
			want: []string{
				"org.springframework.boot:spring-boot-starter-parent:3:bom:parent:::2",
				"org.liquibase:liquibase-maven-plugin:4.31.0:plugin::property liquibase.version::4",
				"org.hibernate.orm:hibernate-core:6.6.0.Final:build:liquibase-maven-plugin:property hibernate.version::6",
			},
		},
		{
			name: "inherited from the parent and reactor projects are not reported",
			raw: pluginHead + `<build><plugins>
<plugin><artifactId>maven-enforcer-plugin</artifactId></plugin>
<plugin><artifactId>maven-checkstyle-plugin</artifactId><version>3.1.2</version>
<dependencies><dependency><groupId>demo</groupId><artifactId>checks</artifactId><version>${project.version}</version></dependency></dependencies>
</plugin>
</plugins></build></project>`,
			effective: pluginHead + `<build><plugins>
<plugin><artifactId>maven-enforcer-plugin</artifactId><version>3.5.0</version>
<dependencies><dependency><groupId>org.codehaus.mojo</groupId><artifactId>extra-enforcer-rules</artifactId><version>1.12.1</version></dependency></dependencies>
</plugin>
<plugin><artifactId>maven-checkstyle-plugin</artifactId><version>3.1.2</version>
<dependencies><dependency><groupId>demo</groupId><artifactId>checks</artifactId><version>1</version></dependency></dependencies>
</plugin>
</plugins></build></project>`,
			want: []string{
				"org.springframework.boot:spring-boot-starter-parent:3:bom:parent:::2",
				"org.apache.maven.plugins:maven-enforcer-plugin:3.5.0:plugin::pluginManagement::5",
				"org.apache.maven.plugins:maven-checkstyle-plugin:3.1.2:plugin::::6",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := exportRows(t, tc.raw, tc.effective); !slices.Equal(got, tc.want) {
				t.Errorf("rows\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestAnnotationProcessorPaths(t *testing.T) {
	compiler := func(config string) string {
		return `<build><plugins><plugin><artifactId>maven-compiler-plugin</artifactId><version>3.14.0</version>` + config + `</plugin></plugins></build>`
	}
	const managed = `<dependencyManagement><dependencies>
<dependency><groupId>org.slf4j</groupId><artifactId>slf4j-simple</artifactId><version>2.0.0</version>  <!-- org.springframework.boot:spring-boot-dependencies:3, line 9 --></dependency>
</dependencies></dependencyManagement>`
	for _, tc := range []struct {
		name, raw, effective string
		want                 []string
	}{
		{
			name: "plugin and execution configuration",
			raw: pluginHead + `<properties><lombok.version>1.18.30</lombok.version></properties>
` + compiler(`
<executions><execution><id>extra</id><configuration><annotationProcessorPaths>
<path><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId><version>1.18.20</version></path>
</annotationProcessorPaths></configuration></execution></executions>
<configuration><annotationProcessorPaths>
<path><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId><version>${lombok.version}</version></path>
<annotationProcessorPath><groupId>org.mapstruct</groupId><artifactId>mapstruct-processor</artifactId><version>1.5.0.Final</version></annotationProcessorPath>
</annotationProcessorPaths></configuration>`) + `</project>`,
			effective: pluginHead + `<properties><lombok.version>1.18.30</lombok.version></properties>
` + compiler(`
<executions><execution><id>extra</id><configuration><annotationProcessorPaths>
<path><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId><version>1.18.20</version></path>
</annotationProcessorPaths></configuration></execution></executions>
<configuration><annotationProcessorPaths>
<path><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId><version>1.18.30</version></path>
<annotationProcessorPath><groupId>org.mapstruct</groupId><artifactId>mapstruct-processor</artifactId><version>1.5.0.Final</version></annotationProcessorPath>
</annotationProcessorPaths></configuration>`) + `</project>`,
			want: []string{
				"org.springframework.boot:spring-boot-starter-parent:3:bom:parent:::2",
				"org.apache.maven.plugins:maven-compiler-plugin:3.14.0:plugin::::5",
				"org.projectlombok:lombok:1.18.20:library:annotationProcessor:::7",
				"org.projectlombok:lombok:1.18.30:library:annotationProcessor:property lombok.version::4",
				"org.mapstruct:mapstruct-processor:1.5.0.Final:library:annotationProcessor:::11",
			},
		},
		{
			name: "versions from dependency management",
			raw: pluginHead + managed + compiler(`<configuration><annotationProcessorPaths>
<path><groupId>org.slf4j</groupId><artifactId>slf4j-simple</artifactId></path>
<path><groupId>org.example</groupId><artifactId>unmanaged</artifactId></path>
</annotationProcessorPaths></configuration>`) + `</project>`,
			effective: pluginHead + managed + compiler(`<configuration><annotationProcessorPaths>
<path><groupId>org.slf4j</groupId><artifactId>slf4j-simple</artifactId></path>
<path><groupId>org.example</groupId><artifactId>unmanaged</artifactId></path>
</annotationProcessorPaths></configuration>`) + `</project>`,
			want: []string{
				"org.springframework.boot:spring-boot-starter-parent:3:bom:parent:::2",
				"org.slf4j:slf4j-simple:2.0.0:library:compile:::5",
				"org.apache.maven.plugins:maven-compiler-plugin:3.14.0:plugin::::6",
				"org.slf4j:slf4j-simple:2.0.0:library:annotationProcessor:parent org.springframework.boot:spring-boot-starter-parent::7",
				"org.example:unmanaged::library:annotationProcessor::annotation processor path has no version and no dependencyManagement entry:8",
			},
		},
		{
			name: "only the compiler plugin",
			raw: pluginHead + `<build><plugins><plugin><groupId>org.jetbrains.kotlin</groupId><artifactId>kotlin-maven-plugin</artifactId><version>2.0.0</version>
<configuration><annotationProcessorPaths><path><groupId>g</groupId><artifactId>a</artifactId><version>1</version></path></annotationProcessorPaths></configuration>
</plugin></plugins></build></project>`,
			effective: pluginHead + `<build><plugins><plugin><groupId>org.jetbrains.kotlin</groupId><artifactId>kotlin-maven-plugin</artifactId><version>2.0.0</version>
<configuration><annotationProcessorPaths><path><groupId>g</groupId><artifactId>a</artifactId><version>1</version></path></annotationProcessorPaths></configuration>
</plugin></plugins></build></project>`,
			want: []string{
				"org.springframework.boot:spring-boot-starter-parent:3:bom:parent:::2",
				"org.jetbrains.kotlin:kotlin-maven-plugin:2.0.0:plugin::::4",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := exportRows(t, tc.raw, tc.effective); !slices.Equal(got, tc.want) {
				t.Errorf("rows\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}
