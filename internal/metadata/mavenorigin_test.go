package metadata

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// mavenRequest makes one metadata request to repository id at the header
// server with the settings files and options given, and returns the headers
// of the first request and the error.
func mavenRequest(t *testing.T, s *headerServer, id string, files map[string]string, opts Options) (http.Header, error) {
	t.Helper()
	return mavenRequestIn(t, s, id, files, opts, false)
}

// mavenRequestIn is mavenRequest, with an mvnw in the project when wrapper
// is true (files under .mvn/ go to the project).
func mavenRequestIn(t *testing.T, s *headerServer, id string, files map[string]string, opts Options, wrapper bool) (http.Header, error) {
	t.Helper()
	home := t.TempDir()
	dir := t.TempDir()
	if wrapper {
		writeFiles(t, dir, map[string]string{"mvnw": "#!/bin/sh\n"})
	}
	for name, content := range files {
		root := home
		if strings.HasPrefix(name, ".mvn/") {
			root = dir
		}
		writeFiles(t, root, map[string]string{name: strings.ReplaceAll(content, "@URL@", s.URL)})
	}
	opts.HomeDir, opts.Tool, opts.ProjectDir = home, "maven", dir
	_, err := NewClient(opts).Versions(t.Context(), model.Repository{ID: id, URL: s.URL + "/m2"}, "g", "a")
	reqs := s.requests()
	if len(reqs) == 0 {
		t.Fatal("no request")
	}
	// The last: Maven 3.9 and 3.10 send a server's username and password
	// after a 401 that asks for Basic authentication (#175).
	return reqs[len(reqs)-1], err
}

// A server whose password cannot be decrypted still sends its headers, as
// Maven 3.8.8 and 3.10.3 do; jvmup never sends the ciphertext, which Maven
// sends as the password, and the 401 says why (#23).
func TestUndecryptablePasswordKeepsHeaders(t *testing.T) {
	isolateMaven(t)
	server := `<server><id>corp</id><username>u</username><password>` + testSecretEncrypted + `</password>
<configuration><httpHeaders><property><name>Private-Token</name><value>s3cret-t</value></property></httpHeaders></configuration></server>`
	for _, tc := range []struct {
		name     string
		files    map[string]string
		build    string
		accepted bool
	}{
		{name: "settings.xml", files: map[string]string{".m2/settings.xml": "<settings><servers>" + server + "</servers></settings>"}, accepted: true},
		{name: "effective settings", build: "<settings><servers>" + server + "</servers></settings>", accepted: true},
		{name: "rejected", files: map[string]string{".m2/settings.xml": "<settings><servers>" + server + "</servers></settings>"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHeaderServer(t, func(h http.Header) bool { return tc.accepted && h.Get("Private-Token") == "s3cret-t" })
			opts := Options{ToolVersion: "3.10.3"}
			if tc.build != "" {
				opts.Build = &model.BuildConfig{MavenSettings: []byte(tc.build)}
			}
			got, err := mavenRequest(t, s, "corp", tc.files, opts)
			if got.Get("Private-Token") != "s3cret-t" || got.Get("Authorization") != "" {
				t.Errorf("headers %v", got)
			}
			if tc.accepted && err != nil {
				t.Fatal(err)
			}
			if !tc.accepted && (err == nil || !strings.Contains(err.Error(), "(settings.xml server corp sent its headers only: its password is encrypted and cannot be decrypted: ") ||
				strings.Contains(err.Error(), "4BZF22") || strings.Contains(err.Error(), "s3cret")) {
				t.Errorf("error %v", err)
			}
		})
	}
}

// Wagon's legacy <httpConfiguration> headers of all and GET requests go
// with <httpHeaders> when Wagon is the transport: Maven before 3.9, or
// maven.resolver.transport=wagon. They win over <httpHeaders>, and GET's
// over all's; Maven 3.9 and later send only <httpHeaders> otherwise, also
// when Wagon cannot load (observed with 3.5.4, 3.6.0, 3.6.2, 3.8.8, 3.9.16
// and 3.10.3) (#23, #110).
func TestWagonHTTPConfigurationHeaders(t *testing.T) {
	isolateMaven(t)
	server := `<server><id>corp</id><configuration>
<httpHeaders><property><name>X-New</name><value>n</value></property><property><name>X-Both</name><value>from-httpHeaders</value></property></httpHeaders>
<httpConfiguration>
<all><headers><property><name>X-All</name><value>a</value></property><property><name>X-Both</name><value>from-all</value></property><property><name>X-AllGet</name><value>all</value></property></headers></all>
<get><headers><property><name>X-Get</name><value>g</value></property><property><name>X-AllGet</name><value>get</value></property></headers></get>
<head><headers><property><name>X-Head</name><value>h</value></property></headers></head>
<put><headers><property><name>X-Put</name><value>p</value></property></headers></put>
</httpConfiguration></configuration></server>`
	settingsXML := "<settings><servers>" + server + "</servers>%s</settings>"
	wagon := map[string]string{"X-New": "n", "X-Both": "from-all", "X-All": "a", "X-AllGet": "get", "X-Get": "g", "X-Head": "", "X-Put": ""}
	native := map[string]string{"X-New": "n", "X-Both": "from-httpHeaders", "X-All": "", "X-AllGet": "", "X-Get": "", "X-Head": "", "X-Put": ""}
	for _, tc := range []struct {
		name, version, profiles string
		files                   map[string]string
		env                     map[string]string
		effective               bool
		want                    map[string]string
	}{
		{name: "Maven 3.8", version: "3.8.8", want: wagon},
		{name: "Maven 3.8, effective settings", version: "3.8.8", effective: true, want: wagon},
		{name: "Maven 3.10", version: "3.10.3", want: native},
		{name: "Maven 3.9", version: "3.9.16", want: native},
		{name: "unknown version", want: native},
		{name: "maven.config", version: "3.10.3", files: map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n"}, want: wagon},
		{name: "MAVEN_ARGS", version: "3.10.3", env: map[string]string{"MAVEN_ARGS": "-Dmaven.resolver.transport=wagon"}, want: wagon},
		{name: "MAVEN_OPTS", version: "3.10.3", env: map[string]string{"MAVEN_OPTS": "-Dmaven.resolver.transport=wagon"}, want: wagon},
		{name: "MAVEN_ARGS wins", version: "3.10.3", env: map[string]string{"MAVEN_OPTS": "-Dmaven.resolver.transport=wagon", "MAVEN_ARGS": "-Dmaven.resolver.transport=native"}, want: native},
		{name: "settings profile", version: "3.10.3", profiles: `<profiles><profile><id>w</id><properties><maven.resolver.transport>wagon</maven.resolver.transport></properties></profile></profiles><activeProfiles><activeProfile>w</activeProfile></activeProfiles>`, want: wagon},
		{name: "inactive settings profile", version: "3.10.3", profiles: `<profiles><profile><id>w</id><properties><maven.resolver.transport>wagon</maven.resolver.transport></properties></profile></profiles>`, want: native},
		// Wagon that cannot load leaves the native transport (observed
		// with 3.9.16 and 3.10.3) (#110).
		{name: "Wagon that cannot load, 3.10", version: "3.10.3", files: map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=\n"}, want: native},
		{name: "Wagon that cannot load, 3.9", version: "3.9.16", env: map[string]string{"MAVEN_OPTS": "-Dmaven.resolver.transport=wagon -Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=standard -Dmaven.wagon.http.serviceUnavailableRetryStrategy.maxRetries=0"}, want: native},
		{name: "JAVA_TOOL_OPTIONS", version: "3.10.3", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dmaven.resolver.transport=wagon"}, want: wagon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s := newHeaderServer(t, func(http.Header) bool { return true })
			files := map[string]string{}
			for k, v := range tc.files {
				files[k] = v
			}
			text := strings.Replace(settingsXML, "%s", tc.profiles, 1)
			opts := Options{ToolVersion: tc.version}
			if tc.effective {
				opts.Build = &model.BuildConfig{MavenSettings: []byte(text)}
			} else {
				files[".m2/settings.xml"] = text
			}
			got, err := mavenRequest(t, s, "corp", files, opts)
			if err != nil {
				t.Fatal(err)
			}
			for name, v := range tc.want {
				if got.Get(name) != v {
					t.Errorf("%s: got %q, want %q", name, got.Get(name), v)
				}
			}
		})
	}
}

// Maven 3.10 sends a server's username and password only to the origins
// declared for its ID (mirrors, repositories of <activeProfiles> profiles,
// central, <repositoryOrigins>), and with
// maven.repository.credentialScope=strict only when some origin is
// declared; its headers go either way (observed with Maven 3.10.3) (#23).
func TestMavenCredentialScope(t *testing.T) {
	isolateMaven(t)
	const basic = "Basic dTpzM2NyZXQtcA=="
	server := func(id, extra string) string {
		return `<server><id>` + id + `</id><username>u</username><password>s3cret-p</password>` + extra + `
<configuration><httpHeaders><property><name>X-Team</name><value>t</value></property></httpHeaders></configuration></server>`
	}
	settingsXML := func(servers, rest string) string {
		return "<settings><servers>" + servers + "</servers>" + rest + "</settings>"
	}
	origins := func(list ...string) string {
		var b strings.Builder
		for _, o := range list {
			b.WriteString("<repositoryOrigin>" + o + "</repositoryOrigin>")
		}
		return "<repositoryOrigins>" + b.String() + "</repositoryOrigins>"
	}
	activeRepo := `<profiles><profile><id>p</id><repositories><repository><id>corp</id><url>@URL@/m2</url></repository></repositories></profile></profiles>`
	for _, tc := range []struct {
		name, version, id, settings string
		files                       map[string]string
		env                         map[string]string
		effective                   bool
		auth                        string // the Authorization sent
		err                         string // in the 401 error
	}{
		{name: "no origin declared", settings: settingsXML(server("corp", ""), ""), auth: basic},
		{name: "strict", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("corp", ""), ""),
			err:      "settings.xml server corp: Maven does not send its username and password to http://127.0.0.1:"},
		{name: "strict in MAVEN_OPTS", env: map[string]string{"MAVEN_OPTS": "-Dmaven.repository.credentialScope=strict"},
			settings: settingsXML(server("corp", ""), ""), err: "with maven.repository.credentialScope=strict"},
		// The JVM's own variables (#142).
		{name: "strict in JDK_JAVA_OPTIONS", env: map[string]string{"JDK_JAVA_OPTIONS": "-Dmaven.repository.credentialScope=strict"},
			settings: settingsXML(server("corp", ""), ""), err: "with maven.repository.credentialScope=strict"},
		{name: "_JAVA_OPTIONS over MAVEN_OPTS", env: map[string]string{"MAVEN_OPTS": "-Dmaven.repository.credentialScope=id", "_JAVA_OPTIONS": "-Dmaven.repository.credentialScope=strict"},
			settings: settingsXML(server("corp", ""), ""), err: "with maven.repository.credentialScope=strict"},
		{name: "maven.config over _JAVA_OPTIONS", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=id\n"},
			env: map[string]string{"_JAVA_OPTIONS": "-Dmaven.repository.credentialScope=strict"}, settings: settingsXML(server("corp", ""), ""), auth: basic},
		// _JAVA_OPTIONS comes after .mvn/jvm.config, JDK_JAVA_OPTIONS before.
		{name: "strict in _JAVA_OPTIONS over jvm.config", files: map[string]string{".mvn/jvm.config": "-Dmaven.repository.credentialScope=id\n"},
			env:      map[string]string{"_JAVA_OPTIONS": "-Dmaven.repository.credentialScope=strict"},
			settings: settingsXML(server("corp", origins("https://other.example")), ""), err: "Maven does not send"},
		{name: "jvm.config over JDK_JAVA_OPTIONS", files: map[string]string{".mvn/jvm.config": "-Dmaven.repository.credentialScope=id\n"},
			env:      map[string]string{"JDK_JAVA_OPTIONS": "-Dmaven.repository.credentialScope=strict"},
			settings: settingsXML(server("corp", origins("https://other.example")), ""), auth: basic},
		// The JVM's own options are system properties of the session too
		// (observed with Maven 3.10.3) (#125).
		{name: "strict in JAVA_TOOL_OPTIONS", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dmaven.repository.credentialScope=strict"},
			settings: settingsXML(server("corp", ""), ""), err: "with maven.repository.credentialScope=strict"},
		{name: "MAVEN_OPTS over JAVA_TOOL_OPTIONS", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dmaven.repository.credentialScope=strict",
			"MAVEN_OPTS": "-Dmaven.repository.credentialScope=id"}, settings: settingsXML(server("corp", ""), ""), auth: basic},
		{name: "strict in an active profile", settings: settingsXML(server("corp", ""),
			`<profiles><profile><id>p</id><properties><maven.repository.credentialScope>strict</maven.repository.credentialScope></properties></profile></profiles><activeProfiles><activeProfile>p</activeProfile></activeProfiles>`),
			err: "with maven.repository.credentialScope=strict"},
		{name: "strict in a default profile", settings: settingsXML(server("corp", ""),
			`<profiles><profile><id>p</id><activation><activeByDefault>true</activeByDefault></activation><properties><maven.repository.credentialScope>strict</maven.repository.credentialScope></properties></profile></profiles>`),
			err: "with maven.repository.credentialScope=strict"},
		{name: "default profile turned off", files: map[string]string{".mvn/maven.config": "-P\n!p\n"}, settings: settingsXML(server("corp", ""),
			`<profiles><profile><id>p</id><activation><activeByDefault>true</activeByDefault></activation><properties><maven.repository.credentialScope>strict</maven.repository.credentialScope></properties></profile></profiles>`),
			auth: basic},
		{name: "strict on Maven 3.9", version: "3.9.16", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("corp", origins("https://other.example")), ""), auth: basic},
		{name: "other origin", settings: settingsXML(server("corp", origins("https://other.example", "http://127.0.0.1:1")), ""),
			err: ", as the origins declared for this ID are https://other.example, http://127.0.0.1:1; add http://127.0.0.1:"},
		{name: "other origin, effective settings", effective: true, settings: settingsXML(server("corp", origins("https://other.example")), ""),
			err: "settings.xml server corp (Maven's effective settings): Maven does not send"},
		{name: "other origin, id scope", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=id\n"},
			settings: settingsXML(server("corp", origins("https://other.example")), ""), auth: basic},
		{name: "declared origin", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("corp", origins("HTTP://@HOST@/some/path")), ""), auth: basic},
		{name: "repository of an active profile", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("corp", ""), activeRepo+`<activeProfiles><activeProfile>p</activeProfile></activeProfiles>`), auth: basic},
		{name: "repository of a profile named with -P", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n-Pp\n"},
			settings: settingsXML(server("corp", ""), activeRepo), err: "with maven.repository.credentialScope=strict"},
		{name: "mirror", id: "corp", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("mir", ""), `<mirrors><mirror><id>mir</id><mirrorOf>corp</mirrorOf><url>@URL@/m2</url></mirror></mirrors>`), auth: basic},
		{name: "central", id: "central", settings: settingsXML(server("central", ""), ""),
			err: "settings.xml server central: Maven does not send its username and password to http://127.0.0.1:"},
		{name: "central redefined in an active profile", id: "central", settings: settingsXML(server("central", ""),
			`<profiles><profile><id>p</id><repositories><repository><id>central</id><url>@URL@/m2</url></repository></repositories></profile></profiles><activeProfiles><activeProfile>p</activeProfile></activeProfiles>`),
			auth: basic},
		// Maven 4.0.0-rc-7 scopes credentials as 3.10 does, but has no
		// <repositoryOrigins> (observed) (#35).
		{name: "Maven 4: <repositoryOrigins> is not read", version: "4.0.0-rc-7", settings: settingsXML(server("corp", origins("https://other.example")), ""), auth: basic},
		{name: "Maven 4: strict", version: "4.0.0-rc-7", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("corp", origins("HTTP://@HOST@")), ""),
			err:      "with maven.repository.credentialScope=strict, as no origin is declared for this ID; declare a repository or mirror with this ID in the settings (Maven 4 does not read <repositoryOrigins>)"},
		{name: "Maven 4: other origin of a mirror", version: "4.0.0", id: "corp",
			settings: settingsXML(server("corp", ""), `<mirrors><mirror><id>corp</id><mirrorOf>none</mirrorOf><url>https://other.example/m2</url></mirror></mirrors>`),
			err:      ", as the origins declared for this ID are https://other.example; set maven.repository.credentialScope=id (Maven 4 does not read <repositoryOrigins>)"},
		{name: "Maven 4.0.0-rc-6 does not scope", version: "4.0.0-rc-6", files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"},
			settings: settingsXML(server("corp", ""), ""), auth: basic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s := newHeaderServer(t, func(h http.Header) bool { return h.Get("Authorization") != "" })
			u, _ := url.Parse(s.URL)
			text := strings.ReplaceAll(tc.settings, "@HOST@", u.Host)
			files := map[string]string{}
			for k, v := range tc.files {
				files[k] = v
			}
			version := tc.version
			if version == "" {
				version = "3.10.3"
			}
			opts := Options{ToolVersion: version}
			if tc.effective {
				opts.Build = &model.BuildConfig{MavenSettings: []byte(strings.ReplaceAll(text, "@URL@", s.URL))}
			} else {
				files[".m2/settings.xml"] = text
			}
			id := tc.id
			if id == "" {
				id = "corp"
			}
			got, err := mavenRequest(t, s, id, files, opts)
			if got.Get("Authorization") != tc.auth || got.Get("X-Team") != "t" {
				t.Errorf("Authorization %q, X-Team %q", got.Get("Authorization"), got.Get("X-Team"))
			}
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), "s3cret") {
				t.Errorf("secret in error %q", err)
			}
		})
	}
}

func TestMavenOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Repo.Example:443/m2": "https://repo.example",
		"http://repo.example:80":      "http://repo.example",
		"https://repo.example:80/x":   "https://repo.example:80",
		"HTTP://127.0.0.1:8081/a/b":   "http://127.0.0.1:8081",
		"https://u:p@repo.example/m2": "https://repo.example",
		"https://[::1]:8443/m2":       "https://[::1]:8443",
		"repo.example":                "",
		"file:///tmp/repo":            "",
		"${env.UNSET}":                "",
	} {
		if got := mavenOrigin(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for v, want := range map[string]bool{"": true, "3.10.0": true, "3.10.3": true, "3.10.0-rc-1": true, "3.9.16": false, "3.8.8": false,
		"4.0.0": true, "4.0.0-rc-7": true, "4.0.0-rc-10": true, "4.1.0": true, "4.0.0-rc-6": false, "4.0.0-rc-5": false, "4.0.0-beta-5": false} {
		if got := originScoped(v); got != want {
			t.Errorf("originScoped(%q) = %v", v, got)
		}
	}
	active, inactive := profileOptions([]string{"-Pa,!b", "--activate-profiles", "+c,-d,?e"})
	if want := []string{"a", "c", "e"}; !slices.Equal(sortedKeys(active), want) || !slices.Equal(sortedKeys(inactive), []string{"b", "d"}) {
		t.Errorf("active %v, inactive %v", active, inactive)
	}
}

// In its default origin scope, Maven 3.10 sends a server's credentials to
// a repository with its ID when no origin is declared for the ID, and
// warns, once per ID and origin; Maven 4.0.0-rc-7 does the same without
// naming <repositoryOrigins> (observed with 3.10.3 and 4.0.0-rc-7). jvmup
// sends them too, and warns the same way (#35).
func TestMavenOriginWarning(t *testing.T) {
	isolateMaven(t)
	const corp = `<server><id>corp</id><username>u</username><password>s3cret-p</password>%s</server>`
	settingsXML := func(server, rest string) string {
		return "<settings><servers>" + server + "</servers>" + rest + "</settings>"
	}
	undeclared := settingsXML(strings.Replace(corp, "%s", "", 1), "")
	for _, tc := range []struct {
		name, version, settings string
		files, env              map[string]string
		want                    string // the warning, "" for none
	}{
		{name: "Maven 3.10", version: "3.10.3", settings: undeclared,
			want: "settings.xml server corp: Maven sends its username and password to http://@HOST@ and warns, as no repository or mirror with this ID is declared in the settings and the server declares no <repositoryOrigins>; jvmup sends them too; add http://@HOST@ to the server's <repositoryOrigins> to bind them there, or set maven.repository.credentialScope=strict to refuse them"},
		{name: "unknown version", settings: undeclared, want: "settings.xml server corp: Maven sends its username and password to http://@HOST@ and warns"},
		{name: "Maven 4", version: "4.0.0-rc-7", settings: undeclared,
			want: "settings.xml server corp: Maven sends its username and password to http://@HOST@ and warns, as no repository or mirror with this ID is declared in the settings; jvmup sends them too; set maven.repository.credentialScope=strict to refuse them"},
		{name: "Maven 4 ignores <repositoryOrigins>", version: "4.0.0-rc-7", settings: settingsXML(strings.Replace(corp, "%s", "<repositoryOrigins><repositoryOrigin>http://@HOST@</repositoryOrigin></repositoryOrigins>", 1), ""),
			want: "settings.xml server corp: Maven sends its username and password to http://@HOST@ and warns, as no repository or mirror with this ID is declared in the settings;"},
		{name: "declared origin", version: "3.10.3", settings: settingsXML(strings.Replace(corp, "%s", "<repositoryOrigins><repositoryOrigin>http://@HOST@</repositoryOrigin></repositoryOrigins>", 1), "")},
		{name: "repository of an active profile", version: "3.10.3", settings: settingsXML(strings.Replace(corp, "%s", "", 1),
			`<profiles><profile><id>p</id><repositories><repository><id>corp</id><url>http://@HOST@/m2</url></repository></repositories></profile></profiles><activeProfiles><activeProfile>p</activeProfile></activeProfiles>`)},
		{name: "id scope", version: "3.10.3", settings: undeclared, files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=id\n"}},
		{name: "strict scope refuses", version: "3.10.3", settings: undeclared, files: map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=strict\n"}},
		{name: "Maven 3.9", version: "3.9.16", settings: undeclared},
		{name: "JVMUP_REPO_CORP_* replace them", version: "3.10.3", settings: undeclared, env: map[string]string{"JVMUP_REPO_CORP_USERNAME": "e", "JVMUP_REPO_CORP_PASSWORD": "s3cret-e"}},
		{name: "headers only", version: "3.10.3", settings: settingsXML(`<server><id>corp</id><configuration><httpHeaders><property><name>X-Team</name><value>t</value></property></httpHeaders></configuration></server>`, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s := newHeaderServer(t, func(http.Header) bool { return true })
			u, _ := url.Parse(s.URL)
			home, dir := t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": strings.ReplaceAll(tc.settings, "@HOST@", u.Host)})
			writeFiles(t, dir, tc.files)
			c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: tc.version, ProjectDir: dir})
			// Two lookups, one warning.
			for _, a := range []string{"a", "b"} {
				if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/m2"}, "g", a); err != nil {
					t.Fatal(err)
				}
			}
			got := c.Warnings()
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("warnings %q", got)
				}
				return
			}
			if want := strings.ReplaceAll(tc.want, "@HOST@", u.Host); len(got) != 1 || !strings.HasPrefix(got[0], want) || strings.Contains(got[0], "s3cret") {
				t.Errorf("warnings %q, want one starting with %q", got, want)
			}
		})
	}
}

func sortedKeys(m map[string]bool) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// An undefined variable in the name of a Wagon header makes the server
// entry ignored only when Wagon sends those headers; JVMUP_REPO_<ID>_*
// replace credentials that are held back, and a 401 then names them.
func TestHeldBackCredentialsAndOverrides(t *testing.T) {
	isolateMaven(t)
	unsetenv(t, "JVMUP_TEST_UNSET")
	wagonName := `<settings><servers><server><id>corp</id><username>u</username><password>s3cret-p</password><configuration>
<httpConfiguration><all><headers><property><name>X-${env.JVMUP_TEST_UNSET}</name><value>v</value></property></headers></all></httpConfiguration>
</configuration></server></servers></settings>`
	undecryptable := `<settings><servers><server><id>corp</id><username>u</username><password>` + testSecretEncrypted + `</password>
<configuration><httpHeaders><property><name>X-Team</name><value>t</value></property></httpHeaders></configuration></server></servers></settings>`
	otherOrigin := `<settings><servers><server><id>corp</id><username>u</username><password>s3cret-p</password>
<repositoryOrigins><repositoryOrigin>https://other.example</repositoryOrigin></repositoryOrigins></server></servers></settings>`
	for _, tc := range []struct {
		name, version, settings, auth, err string
		env                                map[string]string
	}{
		{name: "Wagon name, native transport", version: "3.10.3", settings: wagonName, auth: "Basic dTpzM2NyZXQtcA==", err: "(credentials from settings.xml server corp were rejected)"},
		{name: "Wagon name, Wagon", version: "3.8.8", settings: wagonName, err: "(settings.xml server corp ignored: ${env.JVMUP_TEST_UNSET} is not defined)"},
		{name: "undecryptable, variables", version: "3.10.3", settings: undecryptable, env: map[string]string{"JVMUP_REPO_CORP_USERNAME": "e", "JVMUP_REPO_CORP_PASSWORD": "s3cret-e"},
			auth: "Basic ZTpzM2NyZXQtZQ==", err: "(credentials from JVMUP_REPO_CORP_PASSWORD were rejected)"},
		{name: "other origin, variables", version: "3.10.3", settings: otherOrigin, env: map[string]string{"JVMUP_REPO_CORP_USERNAME": "e", "JVMUP_REPO_CORP_PASSWORD": "s3cret-e"},
			auth: "Basic ZTpzM2NyZXQtZQ==", err: "(credentials from JVMUP_REPO_CORP_PASSWORD were rejected)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s := newHeaderServer(t, func(http.Header) bool { return false })
			got, err := mavenRequest(t, s, "corp", map[string]string{".m2/settings.xml": tc.settings}, Options{ToolVersion: tc.version})
			if got.Get("Authorization") != tc.auth {
				t.Errorf("Authorization %q, want %q", got.Get("Authorization"), tc.auth)
			}
			if err == nil || !strings.HasSuffix(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
		})
	}
}

// The credential scope comes from the rc files of the Maven that runs the
// build: bin/mvn of its installation, or for a build that runs its Maven
// wrapper Apache Maven's own, not those of the mvn on PATH (#44).
func TestMavenCredentialScopeOfLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Unix mvn script")
	}
	isolateMaven(t)
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(script string) []string {
		switch script {
		case wrapperLauncher:
			return nil // Apache Maven's, absent here
		case "":
			script, _ = exec.LookPath("mvn")
		}
		return mavenrcFilesOf(script)
	}
	const basic = "Basic dTpzM2NyZXQtcA=="
	etc, onPath, selected := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MAVEN_SKIP_RC", "")
	strict, none := filepath.Join(etc, "strict-mavenrc"), filepath.Join(etc, "none")
	writeFiles(t, etc, map[string]string{"strict-mavenrc": "MAVEN_OPTS=-Dmaven.repository.credentialScope=strict\n"})
	launcher := func(home, rc string) {
		writeFiles(t, home, map[string]string{"bin/mvn": "#!/bin/sh\n. " + rc + "\n", "conf/settings.xml": "<settings/>"})
		if err := os.Chmod(filepath.Join(home, "bin", "mvn"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	settings := "<settings><servers><server><id>corp</id><username>u</username><password>s3cret-p</password></server></servers></settings>"
	for _, tc := range []struct {
		name, pathRC, selectedRC string
		home, wrapper, command   bool
		auth                     string
	}{
		{"the selected installation's rc files", none, strict, true, false, false, ""},
		{"not those of the mvn on PATH", strict, none, true, false, false, basic},
		{"a wrapper's: Apache Maven's", strict, none, false, true, false, basic},
		{"no wrapper: the mvn on PATH", strict, none, false, false, false, ""},
		{"the command that ran, in a wrapper project", none, strict, false, true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcher(onPath, tc.pathRC)
			launcher(selected, tc.selectedRC)
			t.Setenv("PATH", filepath.Join(onPath, "bin"))
			s := newHeaderServer(t, func(h http.Header) bool { return h.Get("Authorization") != "" })
			files := map[string]string{".m2/settings.xml": settings}
			opts := Options{ToolVersion: "3.10.3"}
			if tc.home {
				opts.Build = &model.BuildConfig{MavenHome: selected}
			}
			if tc.command {
				opts.Build = &model.BuildConfig{MavenCommand: filepath.Join(selected, "bin", "mvn")}
			}
			if tc.wrapper {
				files[".mvn/wrapper/maven-wrapper.properties"] = "distributionUrl=https://repo.example/apache-maven-3.10.3-bin.zip\n"
			}
			got, _ := mavenRequestIn(t, s, "corp", files, opts, tc.wrapper)
			if got.Get("Authorization") != tc.auth {
				t.Errorf("Authorization %q, want %q", got.Get("Authorization"), tc.auth)
			}
		})
	}
}

// A ~/.mavenrc jvmup cannot follow may set any credential scope, so the
// lookups take the safe side, strict: settings.xml credentials do not go
// to a repository without a declared origin. A return in a function that
// is never called does not end the file: its later strict scope holds
// (#44).
func TestMavenCredentialScopeUnknownRC(t *testing.T) {
	isolateMaven(t)
	const basic = "Basic dTpzM2NyZXQtcA=="
	settings := "<settings><servers><server><id>corp</id><username>u</username><password>s3cret-p</password></server></servers></settings>"
	// mvn sources ~/.mavenrc (shell); mvn.cmd calls
	// %USERPROFILE%\mavenrc_pre.bat (batch), so each case has both.
	for _, tc := range []struct{ name, rc, bat, version, auth string }{
		{"a strict scope after a function's return", "f() {\n  return 0\n}\nMAVEN_OPTS=-Dmaven.repository.credentialScope=strict\n",
			"call :corp\r\nset MAVEN_OPTS=-Dmaven.repository.credentialScope=strict\r\n", "3.10.3", ""},
		{"a scope set in a condition", "[ -n \"$CORP\" ] && MAVEN_OPTS=-Dmaven.repository.credentialScope=id\nMAVEN_ARGS=-q\n",
			"if defined CORP set MAVEN_OPTS=-Dmaven.repository.credentialScope=id\r\nset MAVEN_ARGS=-q\r\n", "3.10.3", ""},
		{"source", ". ~/.corp-maven\n", "call %USERPROFILE%\\corp-maven.bat\r\n", "3.10.3", ""},
		{"plain assignments", "MAVEN_ARGS=-q\n", "set MAVEN_ARGS=-q\r\n", "3.10.3", basic},
		{"Maven 3.9 has no credential scope", ". ~/.corp-maven\n", "call %USERPROFILE%\\corp-maven.bat\r\n", "3.9.11", basic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("MAVEN_SKIP_RC", "")
			writeFiles(t, home, map[string]string{".mavenrc": tc.rc, "mavenrc_pre.bat": tc.bat})
			if rc := readMavenrcOf(os.Getenv, "windows", ""); (rc.unknown != "") != (tc.auth == "") && tc.version != "3.9.11" {
				t.Errorf("mavenrc_pre.bat unknown %q", rc.unknown)
			}
			s := newHeaderServer(t, func(h http.Header) bool { return h.Get("Authorization") != "" })
			got, _ := mavenRequest(t, s, "corp", map[string]string{".m2/settings.xml": settings}, Options{ToolVersion: tc.version})
			if got.Get("Authorization") != tc.auth {
				t.Errorf("Authorization %q, want %q", got.Get("Authorization"), tc.auth)
			}
		})
	}
}

// Without a project folder (a saved model without its root), the
// environment's options still count for the session (#125).
func TestMavenPropertiesWithoutProject(t *testing.T) {
	env := mavenEnv{version: "3.10.3", java: "21", goos: runtime.GOOS, getenv: func(k string) string {
		return map[string]string{"JAVA_TOOL_OPTIONS": "-Dmaven.repository.credentialScope=strict",
			"MAVEN_ARGS": "-Dmaven.resolver.transport=wagon"}[k]
	}}
	got := (&settings{}).mavenProperties("", env)
	if got["maven.repository.credentialScope"] != "strict" || got["maven.resolver.transport"] != "wagon" {
		t.Errorf("properties %v", got)
	}
}
