package amper

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// render lists dependencies as "g:a:v kind scope file@line [managed|unchecked]".
func render(root string, m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		s := fmt.Sprintf("%s:%s:%s", d.Group, d.Artifact, d.Version)
		for _, extra := range []string{d.Kind, d.Scope} {
			if extra != "" {
				s += " " + extra
			}
		}
		if d.Source != nil {
			rel, _ := filepath.Rel(root, d.Source.File)
			s += fmt.Sprintf(" %s@%d", filepath.ToSlash(rel), d.Source.Line)
		}
		if d.ManagedBy != "" {
			s += " managed(" + d.ManagedBy + ")"
		}
		if d.UncheckedReason != "" {
			s += " unchecked(" + d.UncheckedReason + ")"
		}
		out = append(out, s)
	}
	return out
}

func extractFiles(t *testing.T, files map[string]string) (*model.Project, map[string][]string) {
	t.Helper()
	dir := write(t, files)
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, m := range p.Modules {
		got[m.Name] = render(p.Root, m)
	}
	return p, got
}

func TestDependencies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  map[string][]string
	}{
		{
			name: "notations",
			files: map[string]string{
				"project.yaml": "modules:\n  - app\n",
				"app/module.yaml": `product: jvm/app

dependencies:
  - io.ktor:ktor-client-core:2.2.0      # plain
  - org.postgresql:postgresql:42.3.3: runtime-only
  - io.ktor:ktor-server-core:2.2.0: exported
  - "org.slf4j:slf4j-api:2.0.17"
  - io.ktor:ktor-client-cio:2.2.0:
      exported: true
      scope: compile-only
  - org.lwjgl:lwjgl:3.3.6:natives-linux@jar
  - //lib
  - ../shared: exported
  - ./nested

test-dependencies:
- org.junit.jupiter:junit-jupiter:5.12.2

dependencies@jvm:
  - io.ktor:ktor-client-java:2.2.0
test-dependencies@jvm:
  - io.mockk:mockk:1.14.2: runtime-only
`,
			},
			want: map[string][]string{"app": {
				"io.ktor:ktor-client-core:2.2.0 dependencies app/module.yaml@4",
				"org.postgresql:postgresql:42.3.3 dependencies:runtime-only app/module.yaml@5",
				"io.ktor:ktor-server-core:2.2.0 dependencies app/module.yaml@6",
				"org.slf4j:slf4j-api:2.0.17 dependencies app/module.yaml@7",
				"io.ktor:ktor-client-cio:2.2.0 dependencies:compile-only app/module.yaml@8",
				"org.lwjgl:lwjgl:3.3.6 dependencies app/module.yaml@11",
				"://lib: dependencies app/module.yaml@12 unchecked(module dependency)",
				":../shared: dependencies app/module.yaml@13 unchecked(module dependency)",
				":./nested: dependencies app/module.yaml@14 unchecked(module dependency)",
				"org.junit.jupiter:junit-jupiter:5.12.2 test-dependencies app/module.yaml@17",
				"io.ktor:ktor-client-java:2.2.0 dependencies@jvm app/module.yaml@20",
				"io.mockk:mockk:1.14.2 test-dependencies@jvm:runtime-only app/module.yaml@22",
			}},
		},
		{
			name: "boms, catalogs and swift",
			files: map[string]string{
				"module.yaml": `dependencies:
  - bom: io.ktor:ktor-bom:3.2.0
  - io.ktor:ktor-client-core
  - $libs.ktor.client.auth
  - $libs.ktor.client.contentNegotiation: exported
  - $libs.commons.lang3
  - $libs.managed
  - $libs.missing
  - $compose.material3
  - $kotlin.reflect
dependencies@ios:
  - swiftPackage:
      repository: "https://github.com/firebase/firebase-ios-sdk.git"
      version: "12.17.0"
`,
				"gradle/libs.versions.toml": `[versions]
ktor = "3.3.2"

[libraries]
ktor-client-auth = { module = "io.ktor:ktor-client-auth", version.ref = "ktor" }
ktor-client-contentNegotiation = { module = "io.ktor:ktor-client-content-negotiation", version.ref = "ktor" }
commons_lang3 = "org.apache.commons:commons-lang3:3.17.0"
managed = "io.ktor:ktor-client-cio"

[plugins]
ignored = { id = "x", version = "1" }
`,
			},
			want: nil, // filled below: the root module is named after the temp dir
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, got := extractFiles(t, tc.files)
			want := tc.want
			if want == nil {
				want = map[string][]string{filepath.Base(p.Root): {
					"io.ktor:ktor-bom:3.2.0 bom dependencies module.yaml@2",
					"io.ktor:ktor-client-core: dependencies module.yaml@3 managed(bom io.ktor:ktor-bom)",
					"io.ktor:ktor-client-auth:3.3.2 dependencies gradle/libs.versions.toml@2",
					"io.ktor:ktor-client-content-negotiation:3.3.2 dependencies gradle/libs.versions.toml@2",
					"org.apache.commons:commons-lang3:3.17.0 dependencies gradle/libs.versions.toml@7",
					"io.ktor:ktor-client-cio: dependencies gradle/libs.versions.toml@8 managed(bom io.ktor:ktor-bom)",
					":$libs.missing: dependencies module.yaml@8 unchecked(not in the project catalog libs.versions.toml)",
					":$compose.material3: dependencies module.yaml@9 unchecked(built-in $compose catalog; its version comes from the toolchain settings)",
					":$kotlin.reflect: dependencies module.yaml@10 unchecked(built-in $kotlin catalog; its version comes from the toolchain settings)",
					":https://github.com/firebase/firebase-ios-sdk.git: dependencies@ios module.yaml@12 unchecked(Swift package, not a Maven dependency)",
				}}
			}
			if !reflect.DeepEqual(got, want) {
				for name, deps := range got {
					t.Logf("%s:\n  %s", name, strings.Join(deps, "\n  "))
				}
				t.Fatal("mismatch")
			}
		})
	}
}

func TestVersionlessWithoutBOM(t *testing.T) {
	p, _ := extractFiles(t, map[string]string{"module.yaml": "dependencies:\n  - io.ktor:ktor-client-core\n"})
	if d := p.Modules[0].Dependencies[0]; d.UncheckedReason != "no version and no BOM" || d.ManagedBy != "" {
		t.Fatal(d)
	}
}

func TestSettingsBOMs(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"project.yaml":       "modules: [spring, ktor, off]\n",
		"spring/module.yaml": "settings:\n  springBoot: enabled\ndependencies:\n  - com.h2database:h2: runtime-only\n",
		"ktor/module.yaml":   "settings:\n  ktor:\n    enabled: true\n    version: 3.3.2\ndependencies:\n  - io.ktor:ktor-server-core\n",
		"off/module.yaml":    "settings:\n  springBoot:\n    enabled: true\n    applyBom: false\ndependencies:\n  - com.h2database:h2\n",
	})
	want := map[string][]string{
		"spring": {"com.h2database:h2: dependencies:runtime-only spring/module.yaml@4 managed(bom org.springframework.boot:spring-boot-dependencies)"},
		"ktor":   {"io.ktor:ktor-bom:3.3.2 bom settings.ktor ktor/module.yaml@4", "io.ktor:ktor-server-core: dependencies ktor/module.yaml@6 managed(bom io.ktor:ktor-bom)"},
		"off":    {"com.h2database:h2: dependencies off/module.yaml@6 unchecked(no version and no BOM)"},
	}
	if !reflect.DeepEqual(got, want) || len(p.Modules) != 3 {
		t.Fatal(got)
	}
}

func TestModulesAndTemplates(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"module.yaml":  "dependencies:\n  - a:root:1\n",
		"project.yaml": "# all of them\nmodules:\n  - libs/*\n  - '{app,tools}'\n  - missing\n",
		"libs/one/module.yaml": `apply:
  - //common.module-template.yaml
dependencies:
  - a:one:1
`,
		"libs/two/module.yaml":                "apply: [ ../../templates/test.module-template.yaml ]\n",
		"libs/not-a-module/README.md":         "x\n",
		"app/module.yaml":                     "product: jvm/app\n",
		"tools/module.yaml":                   "dependencies:\n  - a:tools:1\n",
		"common.module-template.yaml":         "apply:\n  - //templates/test.module-template.yaml\nrepositories:\n  - https://my.company/maven\ndependencies:\n  - a:common:1\n",
		"templates/test.module-template.yaml": "test-dependencies:\n  - a:test:1\n",
	})
	rootName := filepath.Base(p.Root)
	want := map[string][]string{
		rootName:   {"a:root:1 dependencies module.yaml@2"},
		"libs/one": {"a:test:1 test-dependencies templates/test.module-template.yaml@2", "a:common:1 dependencies common.module-template.yaml@6", "a:one:1 dependencies libs/one/module.yaml@4"},
		"libs/two": {"a:test:1 test-dependencies templates/test.module-template.yaml@2"},
		"app":      nil,
		"tools":    {"a:tools:1 dependencies tools/module.yaml@2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	if !reflect.DeepEqual(names, []string{rootName, "libs/one", "libs/two", "app", "tools"}) {
		t.Fatal(names)
	}
	if got := p.Modules[1].Repositories; !reflect.DeepEqual(got, []model.Repository{mavenCentral, mavenGoogle, {ID: "https://my.company/maven", URL: "https://my.company/maven"}}) {
		t.Fatal(got)
	}
	if p.Modules[3].Dependencies == nil || p.Tool != "amper" {
		t.Fatal(p)
	}
}

func TestRepositories(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       []model.Repository
	}{
		{"defaults", "product: jvm/app\n", []model.Repository{mavenCentral, mavenGoogle}},
		{"added", `repositories:
  - https://repo.spring.io/release
  - url: https://dl.google.com/dl/android/maven2/
  - id: jitpack
    url: https://jitpack.io
  - url: https://user:pass@repo.company.com/maven
    credentials:
      file: ../local.properties
      usernameKey: u
      passwordKey: p
  - mavenLocal
`, []model.Repository{mavenCentral, mavenGoogle,
			{ID: "https://repo.spring.io/release", URL: "https://repo.spring.io/release"},
			{ID: "https://dl.google.com/dl/android/maven2/", URL: "https://dl.google.com/dl/android/maven2/"},
			{ID: "jitpack", URL: "https://jitpack.io"},
			{ID: "https://repo.company.com/maven", URL: "https://repo.company.com/maven", URLUserinfo: true},
		}},
		{"override and disable defaults", `repositories:
  - id: mavenCentral
    url: https://mirror.company.com/central
  - id: mavenGoogle
    url: https://maven.google.com
    resolve: false
  - id: off
    url: https://off.example.com
    resolve: false
`, []model.Repository{{ID: "mavenCentral", URL: "https://mirror.company.com/central"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := extractFiles(t, map[string]string{"module.yaml": tc.yaml})
			extract.MoveUserinfo(p)
			if got := p.Modules[0].Repositories; !reflect.DeepEqual(got, tc.want) {
				t.Fatal(got)
			}
		})
	}
}

func TestWrappers(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"module.yaml": "product: jvm/app\n",
		"kotlin":      "#!/bin/sh\r\n# The version\r\nkotlin_cli_version=0.14.1\r\nKOTLIN_CLI_DOWNLOAD_ROOT=\"${KOTLIN_CLI_DOWNLOAD_ROOT:-https://mirror.example.com/amper}\"\r\n",
		"amper":       "#!/bin/sh\namper_version=$1\n",
	})
	if !reflect.DeepEqual(got["kotlin wrapper"], []string{"org.jetbrains.kotlin:kotlin-cli:0.14.1 build kotlin@3"}) ||
		!reflect.DeepEqual(got["amper wrapper"], []string{"org.jetbrains.amper:amper-cli: build amper@1 unchecked(wrapper script pins no amper_version)"}) {
		t.Fatal(got)
	}
	for _, m := range p.Modules[1:] {
		want := toolchainRepository
		if m.Name == "kotlin wrapper" {
			want = "https://mirror.example.com/amper"
		}
		if len(m.Repositories) != 1 || m.Repositories[0].URL != want {
			t.Fatal(m.Repositories)
		}
	}
}

func TestWrapperNameIsADirectory(t *testing.T) {
	p, _ := extractFiles(t, map[string]string{
		"project.yaml":       "modules: [amper, kotlin]\n",
		"amper/module.yaml":  "dependencies:\n  - a:b:1\n",
		"kotlin/module.yaml": "dependencies:\n  - a:c:1\n",
	})
	if len(p.Modules) != 2 || p.Modules[0].Name != "amper" || p.Modules[1].Name != "kotlin" {
		t.Fatal(p.Modules)
	}
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
		data string
	}{{"project.yaml", true, "modules:\n  - app\n"}, {"project.yaml", false, "name: other-tool\n"}, {"module.yaml", true, "x: 1\n"},
		{"sub/module.yaml", false, "x: 1\n"}, {"bleep.yaml", false, "x: 1\n"}} {
		if got := (Extractor{}).Detect(write(t, map[string]string{tc.file: tc.data})); got != tc.want {
			t.Errorf("%s: %v", tc.file, got)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"malformed", map[string]string{"module.yaml": "dependencies:\n  - a:b:1\n  bad\n"}, "module.yaml: line 3"},
		{"anchor", map[string]string{"module.yaml": "dependencies: &d\n  - a:b:1\n"}, "module.yaml: line 1: anchors are not supported"},
		{"no modules", map[string]string{"project.yaml": "modules:\n  - nothing/*\n"}, "no module.yaml found"},
		{"bad item", map[string]string{"module.yaml": "dependencies:\n  - a: 1\n    b: 2\n"}, "line 2: expected a dependency"},
		{"missing template", map[string]string{"module.yaml": "apply:\n  - //nope.module-template.yaml\n"}, "nope.module-template.yaml"},
		{"bad project", map[string]string{"project.yaml": "modules: app\n"}, "modules must be a list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extractor{}.Extract(t.Context(), write(t, tc.files), extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

type versions map[string][]string

func (v versions) Versions(_ context.Context, r model.Repository, g, a string) ([]string, error) {
	return v[g+":"+a], nil
}

func TestEndToEnd(t *testing.T) {
	dir := write(t, map[string]string{
		"project.yaml":       "modules:\n  - app\n",
		"app/module.yaml":    "dependencies:\n  - io.ktor:ktor-client-core:3.2.0\n  - $libs.commons\n  - //lib\ntest-dependencies:\n  - org.junit.jupiter:junit-jupiter:5.12.2\n",
		"libs.versions.toml": "[libraries]\ncommons = \"org.apache.commons:commons-lang3:3.17.0\"\n",
		"kotlin":             "kotlin_cli_version=0.14.0\n",
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	report := check.Run(t.Context(), p, check.Options{MetadataClient: versions{
		"io.ktor:ktor-client-core":         {"3.2.0", "3.3.2"},
		"org.apache.commons:commons-lang3": {"3.17.0"},
		"org.junit.jupiter:junit-jupiter":  {"5.12.2", "5.13.0"},
		"org.jetbrains.kotlin:kotlin-cli":  {"0.14.0", "0.14.1"},
	}})
	if len(report.Errors) > 0 {
		t.Fatal(report.Errors)
	}
	got := map[string]string{}
	for _, r := range report.Results {
		got[r.Module+" "+r.Dependency.Group+":"+r.Dependency.Artifact] = r.Status + " " + r.Latest + r.Reason
	}
	want := map[string]string{
		"app io.ktor:ktor-client-core":                   "outdated 3.3.2",
		"app org.apache.commons:commons-lang3":           "current ",
		"app ://lib":                                     "unchecked module dependency",
		"app org.junit.jupiter:junit-jupiter":            "outdated 5.13.0",
		"kotlin wrapper org.jetbrains.kotlin:kotlin-cli": "outdated 0.14.1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestProcessors(t *testing.T) {
	_, got := extractFiles(t, map[string]string{
		"module.yaml": `product: jvm/app
settings:
  kotlin:
    ksp:
      version: 2.3.6
      processors:
        - androidx.room:room-compiler:2.7.0
        - ../my-processor
settings@jvm:
  java:
    annotationProcessing:
      processors:
        - $libs.auto.service
`,
		"libs.versions.toml": "[libraries]\nauto-service = \"com.google.auto.service:auto-service:1.1.1\"\n",
	})
	want := []string{
		"androidx.room:room-compiler:2.7.0 settings.kotlin.ksp module.yaml@7",
		":../my-processor: settings.kotlin.ksp module.yaml@8 unchecked(module dependency)",
		"com.google.auto.service:auto-service:1.1.1 settings@jvm.java.annotationProcessing libs.versions.toml@2",
	}
	for name, deps := range got {
		if !reflect.DeepEqual(deps, want) {
			t.Errorf("%s: got %q, want %q", name, deps, want)
		}
	}
	dir := write(t, map[string]string{"module.yaml": "settings:\n  kotlin:\n    ksp:\n      processors: a:b:1\n"})
	if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), "line 4: kotlin.ksp.processors must be a list") {
		t.Errorf("error %v", err)
	}
}
