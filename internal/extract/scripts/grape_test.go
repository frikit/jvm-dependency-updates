package scripts

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Tests never read the real ~/.groovy or JAVA_OPTS.
func TestMain(m *testing.M) {
	noGrapeConfig()
	os.Exit(m.Run())
}

func noGrapeConfig() {
	lookupEnv = func(string) (string, bool) { return "", false }
	userHome = func() (string, error) { return "", errors.New("no home") }
}

const grapeSecret = "s3cret-grape-5e1"

// Grape reads ~/.groovy/grapeConfig.xml (or grapeConfig.xml in grape.root
// or groovy.root, or the file grape.config names) in place of Groovy's
// default settings: its resolvers replace Maven Central, and its
// <credentials> go to its host after a 401 for exactly their realm (#43;
// observed with Groovy 6.0.1).
func TestGrapeConfig(t *testing.T) {
	t.Cleanup(noGrapeConfig)
	const script = "@GrabResolver(name='corp', root='https://corp.example.com/m2/')\n@Grab('com.example:lib:1.0.0')\nimport x\n"
	config := `<ivysettings>
  <settings defaultResolver="downloadGrapes"/>
  <credentials host="repo.example.com" realm="r" username="u" passwd="` + grapeSecret + `"/>
  <resolvers>
    <chain name="downloadGrapes" returnFirst="true">
      <ibiblio name="localm2" root="${user.home.url}/.m2/repository/" m2compatible="true"/>
      <ibiblio name="mine" m2compatible="true" root="https://repo.example.com/m2/"/>
    </chain>
  </resolvers>
</ivysettings>`
	mine := []string{"https://repo.example.com/m2/", "https://corp.example.com/m2/"}
	// Grape asks only the resolver named downloadGrapes, whatever
	// defaultResolver says, and Ivy's <modules> may send some modules to
	// another resolver (observed with Groovy 6.0.1).
	outside := strings.Replace(config, "<resolvers>", `<resolvers><ibiblio name="outside" m2compatible="true" root="https://outside.example.com/m2/"/>`, 1)
	outside = strings.Replace(outside, `defaultResolver="downloadGrapes"`, `defaultResolver="outside"`, 1)
	ref := strings.Replace(outside, `<ibiblio name="mine" m2compatible="true" root="https://repo.example.com/m2/"/>`, `<resolver ref="outside"/>`, 1)
	routed := strings.Replace(outside, "</resolvers>", `</resolvers><modules><module organisation="com.example" resolver="outside"/></modules>`, 1)
	noChain := `<ivysettings><resolvers><ibiblio name="outside" m2compatible="true" root="https://outside.example.com/m2/"/></resolvers></ivysettings>`
	central := []string{"https://repo1.maven.org/maven2/", "https://corp.example.com/m2/"}
	cred := model.Credential{Host: "repo.example.com", Realm: "r", Username: "u", Password: grapeSecret, Ivy: true,
		Source: `grapeConfig.xml credentials for host repo.example.com and realm "r"`}
	for _, tc := range []struct {
		name       string
		files      map[string]string // under the temporary folder: home/, other/, project/
		env        map[string]string // %s is the temporary folder
		repos      []string
		creds      bool
		incomplete bool
		warning    string
	}{
		{"none", nil, nil, central, false, false, ""},
		{"~/.groovy", map[string]string{"home/.groovy/grapeConfig.xml": config}, nil, mine, true, false, ""},
		{"user.home in JAVA_OPTS", map[string]string{"other/.groovy/grapeConfig.xml": config}, map[string]string{"JAVA_OPTS": "-Xmx1g -Duser.home=%s/other"}, mine, true, false, ""},
		{"grape.root", map[string]string{"home/.groovy/grapeConfig.xml": "<ivysettings/>", "other/grapeConfig.xml": config},
			map[string]string{"JAVA_OPTS": "-Dgrape.root=%s/other"}, mine, true, false, ""},
		{"groovy.root", map[string]string{"other/grapeConfig.xml": config}, map[string]string{"JAVA_TOOL_OPTIONS": "-Dgroovy.root=%s/other"}, mine, true, false, ""},
		{"grape.config", map[string]string{"other/g/grapeConfig.xml": config}, map[string]string{"JDK_JAVA_OPTIONS": "-Dgrape.config=%s/other/g/grapeConfig.xml"}, mine, true, false, ""},
		{"grape.config relative to the scripts", map[string]string{"project/conf/grapeConfig.xml": config}, map[string]string{"JAVA_OPTS": "-Dgrape.config=conf/grapeConfig.xml"}, mine, true, false, ""},
		// The launcher sources ~/.groovy/startup, which sets JAVA_OPTS here
		// (#115).
		{"JAVA_OPTS from ~/.groovy/startup", map[string]string{"home/.groovy/startup": "JAVA_OPTS=\"$JAVA_OPTS -Dgrape.config=conf/grapeConfig.xml\"\n", "project/conf/grapeConfig.xml": config},
			map[string]string{"HOME": "%s/home", "JAVA_OPTS": "-Xmx1g"}, mine, true, false, ""},
		// A line it cannot follow may name other settings: jvmup asks only
		// the script's own resolvers rather than Central (#115).
		{"~/.groovy/startup jvmup cannot follow", map[string]string{"home/.groovy/startup": "if [ -d /x ]; then JAVA_OPTS=-Dgrape.config=x.xml; fi\n"},
			map[string]string{"HOME": "%s/home"}, []string{"https://corp.example.com/m2/"}, false, true, "~/.groovy/startup"},
		{"JAVA_OPTS wins", map[string]string{"other/g/grapeConfig.xml": config}, map[string]string{"JAVA_TOOL_OPTIONS": "-Dgrape.config=%s/none.xml", "JAVA_OPTS": "-Dgrape.config=%s/other/g/grapeConfig.xml"}, mine, true, false, ""},
		// The JVM reads _JAVA_OPTIONS after its command line (#158).
		{"_JAVA_OPTIONS wins", map[string]string{"other/grapeConfig.xml": config}, map[string]string{"JAVA_OPTS": "-Dgrape.root=%s/none", "_JAVA_OPTIONS": "-Dgrape.root=%s/other"}, mine, true, false, ""},
		// startGroovy sources ~/.groovy/startup, startGroovy.bat
		// %USERPROFILE%\.groovy\init.bat, which may set JAVA_OPTS (#158).
		{"JAVA_OPTS from ~/.groovy/startup", map[string]string{"other/grapeConfig.xml": config,
			"home/.groovy/startup": `JAVA_OPTS="$JAVA_OPTS -Dgrape.root=../other"` + "\n", "home/.groovy/init.bat": `set JAVA_OPTS=%JAVA_OPTS% -Dgrape.root=..\other` + "\r\n"},
			map[string]string{"HOME": "%s/home", "USERPROFILE": "%s/home"}, mine, true, false, ""},
		// A grape.config Groovy cannot find gives its default settings, not ~/.groovy's.
		{"a missing grape.config", map[string]string{"home/.groovy/grapeConfig.xml": config}, map[string]string{"JAVA_OPTS": "-Dgrape.config=%s/none.xml"}, central, false, false, ""},
		{"grape.config=default", map[string]string{"home/.groovy/grapeConfig.xml": config}, map[string]string{"JAVA_OPTS": "-Dgrape.config=default"}, central, false, false, ""},
		// Settings on the class path replace Maven Central too: jvmup asks
		// only the script's own resolvers, rather than send its
		// coordinates to Central (#43).
		{"grape.config on the class path", nil, map[string]string{"JAVA_OPTS": "-Dgrape.config=classpath:corp/grape.xml"}, []string{"https://corp.example.com/m2/"}, false, true, "which jvmup cannot read"},
		{"a resolver outside the chain", map[string]string{"home/.groovy/grapeConfig.xml": outside}, nil, mine, true, false, ""},
		{"a resolver reference in the chain", map[string]string{"home/.groovy/grapeConfig.xml": ref}, nil, []string{"https://outside.example.com/m2/", "https://corp.example.com/m2/"}, true, false, ""},
		// The routed grab is unchecked (TestGrapeModuleRoute); the
		// repositories are complete.
		{"modules routed to another resolver", map[string]string{"home/.groovy/grapeConfig.xml": routed}, nil, mine, true, false, ""},
		{"no downloadGrapes", map[string]string{"home/.groovy/grapeConfig.xml": noChain}, nil, []string{"https://corp.example.com/m2/"}, false, true, "no resolver named downloadGrapes"},
		{"a corrupt file", map[string]string{"home/.groovy/grapeConfig.xml": "<ivysettings>"}, nil, central, false, false, "so Groovy's default settings are used"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.name, "~/.groovy/startup") && runtime.GOOS == "windows" {
				t.Skip("the Unix launcher's file")
			}
			tmp := t.TempDir()
			files := map[string]string{"project/app.groovy": script}
			for k, v := range tc.files {
				files[k] = v
			}
			write(t, tmp, files)
			lookupEnv = func(name string) (string, bool) {
				v, ok := tc.env[name]
				return strings.ReplaceAll(v, "%s", tmp), ok
			}
			userHome = func() (string, error) { return filepath.Join(tmp, "home"), nil }
			dir := filepath.Join(tmp, "project")
			for _, skip := range []bool{false, true} {
				p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: skip})
				if err != nil {
					t.Fatal(err)
				}
				m := module(t, p, "app.groovy")
				equal(t, "repositories", urls(m.Repositories), tc.repos)
				for _, r := range m.Repositories {
					if r.Client != model.ClientIvy {
						t.Errorf("%s: client %q", r.URL, r.Client)
					}
				}
				var got []model.Credential
				if p.Build != nil {
					got = p.Build.Credentials
				}
				if want := map[bool][]model.Credential{true: {cred}}[tc.creds && !skip]; !reflect.DeepEqual(got, want) {
					t.Errorf("skip %v: credentials %+v, want %+v", skip, got, want)
				}
				if (m.RepositoriesIncomplete != "") != tc.incomplete {
					t.Errorf("repositoriesIncomplete %q", m.RepositoriesIncomplete)
				}
				warnings := strings.Join(p.Warnings, "\n")
				if tc.warning != "" && !strings.Contains(warnings, tc.warning) || tc.warning == "" && warnings != "" {
					t.Errorf("warnings %q", p.Warnings)
				}
				if strings.Contains(warnings+m.RepositoriesIncomplete, grapeSecret) {
					t.Errorf("the password is in a warning")
				}
			}
		})
	}
}

// A grab that the settings' <modules> send to a resolver of their own is
// not looked up in the downloadGrapes chain: Ivy asks that resolver
// (IvySettings.getResolverName in Ivy 2.5.3), which jvmup does not follow,
// so it is unchecked; other grabs are looked up as before (#43).
func TestGrapeModuleRoute(t *testing.T) {
	t.Cleanup(noGrapeConfig)
	tmp := t.TempDir()
	write(t, tmp, map[string]string{
		"home/.groovy/grapeConfig.xml": `<ivysettings><resolvers><ibiblio name="private" m2compatible="true" root="https://private.example.com/m2/"/>
<chain name="downloadGrapes"><ibiblio name="central" m2compatible="true"/></chain></resolvers>
<modules><module organisation="com.example" resolver="private"/></modules></ivysettings>`,
		"project/app.groovy": "@Grab('com.example:secret:1.0.0')\n@Grab('org.example:open:1.0.0')\nimport x\n",
	})
	userHome = func() (string, error) { return filepath.Join(tmp, "home"), nil }
	p, err := Extractor{}.Extract(t.Context(), filepath.Join(tmp, "project"), extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := module(t, p, "app.groovy")
	for _, d := range m.Dependencies {
		routed := d.Group == "com.example"
		if routed != strings.Contains(d.UncheckedReason, `resolver "private"`) {
			t.Errorf("%s:%s unchecked %q", d.Group, d.Artifact, d.UncheckedReason)
		}
	}
	if m.RepositoriesIncomplete != "" {
		t.Errorf("repositoriesIncomplete %q", m.RepositoriesIncomplete)
	}
}

// A <modules> rule with a property that is not defined, or settings that
// include a file jvmup cannot read, may send any grab elsewhere: such grabs
// are unchecked, not looked up in the downloadGrapes chain (#43).
func TestGrapeModuleRouteUnknown(t *testing.T) {
	for _, tc := range []struct{ name, settings, reason string }{
		{"property", `<modules><module organisation="${private.org}" resolver="private"/></modules>`, "${private.org}"},
		{"defined property", `<property name="private.org" value="com.private"/><modules><module organisation="${private.org}" resolver="private"/></modules>`, ""},
		{"include", `<include url="https://settings.example.com/ivysettings.xml"/>`, "https://settings.example.com/ivysettings.xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(noGrapeConfig)
			tmp := t.TempDir()
			write(t, tmp, map[string]string{
				"home/.groovy/grapeConfig.xml": `<ivysettings>` + tc.settings + `<resolvers><ibiblio name="private" m2compatible="true" root="https://private.example.com/m2/"/>
<chain name="downloadGrapes"><ibiblio name="central" m2compatible="true"/></chain></resolvers></ivysettings>`,
				"project/app.groovy": "@Grab('org.example:open:1.0.0')\nimport x\n",
			})
			userHome = func() (string, error) { return filepath.Join(tmp, "home"), nil }
			p, err := Extractor{}.Extract(t.Context(), filepath.Join(tmp, "project"), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			d := module(t, p, "app.groovy").Dependencies[0]
			if tc.reason == "" && d.UncheckedReason != "" || tc.reason != "" && !strings.Contains(d.UncheckedReason, tc.reason) {
				t.Errorf("unchecked %q, want %q", d.UncheckedReason, tc.reason)
			}
		})
	}
}

// Groovy grabs with the engine groovy.grape.impl names, GrapeIvy by
// default (Grape.getInstance); with another engine, or with grapes turned
// off (groovy.grape.enable=false), jvmup cannot tell what a grab asks, so
// every grab is unchecked and no settings are read (#43).
func TestGrapeEngine(t *testing.T) {
	for _, tc := range []struct{ opts, reason string }{
		{"-Dgroovy.grape.impl=groovy.grape.maven.GrapeMaven", "groovy.grape.maven.GrapeMaven"},
		{"-Dgroovy.grape.enable=false", "groovy.grape.enable"},
		{"-Dgroovy.grape.impl=groovy.grape.ivy.GrapeIvy", ""},
		{"-Dgroovy.grape.impl=groovy.grape.GrapeIvy", ""},
		{"", ""},
	} {
		t.Run(tc.opts, func(t *testing.T) {
			t.Cleanup(noGrapeConfig)
			tmp := t.TempDir()
			write(t, tmp, map[string]string{
				"home/.groovy/grapeConfig.xml": `<ivysettings><resolvers><chain name="downloadGrapes"><ibiblio name="corp" m2compatible="true" root="https://corp.example.com/m2/"/></chain></resolvers></ivysettings>`,
				"project/app.groovy":           "@Grab('org.example:open:1.0.0')\nimport x\n",
			})
			lookupEnv = func(name string) (string, bool) {
				if name == "JAVA_OPTS" && tc.opts != "" {
					return tc.opts, true
				}
				return "", false
			}
			userHome = func() (string, error) { return filepath.Join(tmp, "home"), nil }
			p, err := Extractor{}.Extract(t.Context(), filepath.Join(tmp, "project"), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			m := module(t, p, "app.groovy")
			d := m.Dependencies[0]
			if tc.reason == "" && d.UncheckedReason != "" || tc.reason != "" && !strings.Contains(d.UncheckedReason, tc.reason) {
				t.Errorf("unchecked %q, want %q", d.UncheckedReason, tc.reason)
			}
			if asksCorp := slices.ContainsFunc(m.Repositories, func(r model.Repository) bool { return strings.Contains(r.URL, "corp.example.com") }); asksCorp == (tc.reason != "") {
				t.Errorf("repositories %+v", m.Repositories)
			}
		})
	}
}
