package metadata

import (
	"encoding/base64"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The secrets of the settings, credential files, properties, option files
// and environment a build reads are masked in all output, before the
// build tool runs (#46).
func TestRegisterSecrets(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	home, project := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{
		".m2/settings.xml": `<settings><servers>
  <server><id>corp</id><username>u</username><password>serverPw1</password>
    <configuration><httpHeaders><property><name>Private-Token</name><value>headerTok1</value></property></httpHeaders></configuration></server>
  <server><id>gone</id><username>u</username><password>${env.JVMUP_UNSET_VARIABLE}</password></server>
</servers><proxies><proxy><id>p</id><host>proxy.example</host><port>3128</port><username>u</username><password>proxyPw1</password></proxy></proxies></settings>`,
		".sbt/.credentials":         "realm=r\nhost=repo.example\nuser=u\npassword=sbtCredPw1\n",
		".gradle/gradle.properties": "corpPassword=gradlePw1\ncorpUsername=someone1\norg.gradle.jvmargs=-Dp.token=jvmArgTok1\n",
		".netrc":                    "machine repo.example login u password netrcPw1\n",
	})
	// Mill 1.1.7 and later read .config/mill-jvm-opts and .config/mill-opts
	// too (#169).
	writeFiles(t, project, map[string]string{".mvn/jvm.config": "-Dhttps.proxyPassword=jvmConfigPw1\n", ".jvmopts": "-J-Drepo.secret=jvmoptsPw1\n",
		".config/mill-jvm-opts": "-Dcorp.password=millConfigPw169\n", ".config/mill-opts": "-Dcorp.token=millOptsTok169\n"})
	t.Setenv("COURSIER_CREDENTIALS", "repo.example u:coursierPw1")
	t.Setenv("GRADLE_USER_HOME", home+"/.gradle")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "envRepoPw1")
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "envUser")
	t.Setenv("JAVA_TOOL_OPTIONS", `-"D"x.password="tool opts1"`)
	// Variables that build code may read: masked even when the build
	// fails before its credentials are known (#52); others are not.
	t.Setenv("CORP_DEPLOY_PASSWORD", "envVarPw52")
	t.Setenv("NEXUS_API_TOKEN", "envVarTok52")
	t.Setenv("JVMUP_TEST_PLAIN_52", "plainValue52")
	// A JAR-based Maven wrapper passes MAVEN_CONFIG to Maven (#54).
	t.Setenv("MAVEN_CONFIG", "-Dhttp.proxyPassword=mavenConfigPw1")
	for _, tool := range []string{"maven", "gradle", "bazel"} {
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: tool,
			Build: &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "b", Username: "u", Password: "buildPw1"}}}})
	}
	all := "serverPw1 headerTok1 proxyPw1 sbtCredPw1 gradlePw1 jvmArgTok1 netrcPw1 jvmConfigPw1 jvmoptsPw1 millConfigPw169 millOptsTok169 coursierPw1 envRepoPw1 tool opts1 buildPw1 envVarPw52 envVarTok52 mavenConfigPw1"
	if got := redact.Text(all); strings.Trim(strings.ReplaceAll(got, "***", ""), " ") != "" {
		t.Errorf("%q", got)
	}
	// The Basic authentication of the variables' user and password.
	if got := redact.Text(base64.StdEncoding.EncodeToString([]byte("envUser:envRepoPw1"))); got != "***" {
		t.Errorf("Basic of JVMUP_REPO_CORP_*: %q", got)
	}
	for _, kept := range []string{"someone1", "${env.JVMUP_UNSET_VARIABLE}", "plainValue52"} {
		if got := redact.Text(kept); got != kept {
			t.Errorf("%q", got)
		}
	}
}

// Mill takes each line of mill-jvm-opts and mill-opts as one option, with
// its variables put in, and Maven 3.9 and later each line of
// .mvn/maven.config, also a parent's .mvn for a module run alone: a
// password-like value is masked whole, also when it holds a space or comes
// from a variable (#169). Before, only its first word was.
func TestRegisterSecretsOptionLines(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("MILL_VERSION", "")
	t.Setenv("RV_NEXUS_PW", "EnvNexus169")
	home, dir := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mill-version":     "1.4.1",
		".config/mill-opts": "-Dother.secret=FirstWord169 SecondWord169\n-Dnexus.token=$RV_NEXUS_PW\n",
		"build.mill":        "package build\n",
		".mvn/maven.config": "-Dcorp.password=ParentCfg169 TailWord169\n",
		"module/pom.xml":    "<project/>",
	})
	RegisterSecrets(Options{HomeDir: home, ProjectDir: dir, Tool: "mill"})
	for _, v := range []string{"FirstWord169 SecondWord169", "EnvNexus169"} {
		if got := redact.Text("-D" + "x=" + v); got != "-Dx=***" {
			t.Errorf("mill: %q", got)
		}
	}
	redact.ForgetSecrets()
	RegisterSecrets(Options{HomeDir: home, ProjectDir: filepath.Join(dir, "module"), Tool: "maven", ToolVersion: "3.9.11"})
	if got := redact.Text("-Dx=ParentCfg169 TailWord169"); got != "-Dx=***" {
		t.Errorf("parent .mvn: %q", got)
	}
}

// The pair a lookup sends is known as Basic authentication too, also when
// JVMUP_REPO_<ID>_PASSWORD gives the password alone and another source the
// user (#46).
func TestEffectivePairIsSecret(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>settingsUser</username><password>settingsPw1</password></server></servers></settings>`})
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "envOnlyPw1")
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://127.0.0.1:1/m2"}, "g", "a")
	if got := redact.Text(base64.StdEncoding.EncodeToString([]byte("settingsUser:envOnlyPw1"))); got != "***" {
		t.Errorf("effective pair: %q", got)
	}
}

// Before the Maven version is known, the settings both readings of
// .mvn/maven.config select are read: Maven before 3.9 splits it at white
// space, so "-s ci.xml" on one line names ci.xml there alone (#46). With
// the version known, the settings it selects.
func TestRegisterSecretsMavenConfigReadings(t *testing.T) {
	for _, tc := range []struct{ version, config string }{
		{"", "-s ci.xml\n"},
		{"", "-s\nci.xml\n"},
		{"3.8.8", "-s ci.xml\n"},
		{"3.9.11", "-s\nci.xml\n"},
	} {
		redact.ForgetSecrets()
		home, dir := t.TempDir(), t.TempDir()
		writeFiles(t, dir, map[string]string{
			".mvn/maven.config": tc.config,
			"ci.xml":            `<settings><servers><server><id>corp</id><username>ci</username><password>CiSettingsPw1</password></server></servers></settings>`,
		})
		RegisterSecrets(Options{Tool: "maven", ToolVersion: tc.version, HomeDir: home, ProjectDir: dir})
		if got := redact.Text("x CiSettingsPw1 y"); got != "x *** y" {
			t.Errorf("Maven %q, maven.config %q: %q", tc.version, tc.config, got)
		}
	}
	redact.ForgetSecrets()
}

// Ivy's answer to a proxy (-Dhttp.proxyUser, -Dhttp.proxyPassword) is
// masked in the forms it goes on the wire, as a proxy may echo it (#111).
func TestRegisterSecretsIvyProxy(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	RegisterSecrets(Options{Tool: "sbt", HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Build: &model.BuildConfig{ProxyProperties: model.JVMProperties{
		"http.proxyHost": "proxy.example.invalid", "http.proxyPort": "3128", "http.proxyUser": "ivyuser", "http.proxyPassword": "IvyProxyPw1"}}})
	basic := base64.StdEncoding.EncodeToString([]byte("ivyuser:IvyProxyPw1"))
	if got := redact.Text("Proxy-Authorization: Basic " + basic); strings.Contains(got, basic) {
		t.Errorf("%q", got)
	}
}

// The answer Ivy gives a proxy from ANT_OPTS, or for Grape from
// JAVA_OPTS, is masked in the forms it goes on the wire too, and Grape's
// -Dhttp.auth.preference comes from JAVA_OPTS (#127).
func TestRegisterSecretsLauncherProxy(t *testing.T) {
	for _, tc := range []struct{ tool, env string }{{"ant", "ANT_OPTS"}, {"scripts", "JAVA_OPTS"}} {
		t.Run(tc.tool, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			clearProxyEnv(t)
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			t.Setenv(tc.env, "-Dhttp.proxyHost=proxy.example.invalid -Dhttp.proxyPort=3128 -Dhttp.proxyUser=launcheruser -Dhttp.proxyPassword=LauncherProxyPw1 -Dhttp.auth.preference=basic")
			opts := Options{Tool: tc.tool, HomeDir: t.TempDir(), ProjectDir: t.TempDir()}
			RegisterSecrets(opts)
			basic := base64.StdEncoding.EncodeToString([]byte("launcheruser:LauncherProxyPw1"))
			if got := redact.Text("Proxy-Authorization: Basic " + basic); strings.Contains(got, basic) {
				t.Errorf("%q", got)
			}
			if s, _ := readSettings(opts); s.authPref != "basic" {
				t.Errorf("authPref %q, want basic", s.authPref)
			}
		})
	}
}

// The settings that the rc files of the Maven --command names select
// (MAVEN_ARGS=-s ...) are those whose secrets are masked (#44).
func TestRegisterSecretsOfLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Unix mvn script")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_ARGS", "")
	home, dir, selected := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	ci := filepath.Join(selected, "ci.xml")
	writeFiles(t, selected, map[string]string{
		"bin/mvn":           "#!/bin/sh\n. " + filepath.Join(selected, "mavenrc") + "\n",
		"conf/settings.xml": "<settings/>",
		"mavenrc":           "MAVEN_ARGS=\"-s " + ci + "\"\n",
		"ci.xml":            `<settings><servers><server><id>corp</id><username>ci</username><password>LauncherPw1</password></server></servers></settings>`,
	})
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(script string) []string {
		if script == filepath.Join(selected, "bin", "mvn") {
			return []string{filepath.Join(selected, "mavenrc")}
		}
		return nil
	}
	RegisterSecrets(Options{Tool: "maven", ToolVersion: "3.9.11", HomeDir: home, ProjectDir: dir,
		Build: &model.BuildConfig{MavenCommand: filepath.Join(selected, "bin", "mvn")}})
	if got := redact.Text("x LauncherPw1 y"); got != "x *** y" {
		t.Errorf("%q", got)
	}
}

// Password-like -D values that Maven's rc files put in MAVEN_CONFIG (for a
// JAR-based wrapper), MAVEN_ARGS or MAVEN_OPTS reach Maven, so they are
// masked too (#54).
func TestRegisterMavenrcSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	home, project := t.TempDir(), t.TempDir()
	writeFiles(t, project, map[string]string{"mvnw": "#!/bin/sh\nexec java org.apache.maven.wrapper.MavenWrapperMain $MAVEN_CONFIG \"$@\"\n"})
	writeFiles(t, home, map[string]string{".mavenrc": "MAVEN_CONFIG=-Dhttp.proxyPassword=rcConfigPw1\nMAVEN_OPTS=-Dhttps.proxyPassword=rcOptsPw1\n"})
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_CONFIG", "")
	t.Setenv("MAVEN_OPTS", "")
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.11"})
	if got := redact.Text("rcConfigPw1 rcOptsPw1"); got != "*** ***" {
		t.Errorf("%q", got)
	}
}

// Run in a module, Maven reads the parent's .mvn (the base folder), so the
// password-like -D options there are masked too (#97).
func TestRegisterSecretsOfBaseFolder(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	home, root := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{
		".mvn/maven.config": "-Drepo.password=ParentPw1\n",
		".mvn/jvm.config":   "-Dproxy.password=ParentPw2\n",
		"mod/pom.xml":       "<project/>",
	})
	RegisterSecrets(Options{Tool: "maven", ToolVersion: "3.9.9", HomeDir: home, ProjectDir: filepath.Join(root, "mod")})
	if got := redact.Text("ParentPw1 ParentPw2"); got != "*** ***" {
		t.Errorf("got %q", got)
	}
}

// In a module of a reactor the password-like -D options of the root's
// .mvn/jvm.config and .mvn/maven.config, which Maven reads, are masked too
// (#155).
func TestRegisterReactorRootSecrets(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	isolateMaven(t)
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("MAVEN_BASEDIR", "")
	home, root := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{
		".mvn/jvm.config":   "-Dhttp.proxyPassword=rootJvmPw1",
		".mvn/maven.config": "-Dhttps.proxyPassword=rootCfgPw1\n",
		"module/pom.xml":    "<project/>",
	})
	RegisterSecrets(Options{HomeDir: home, ProjectDir: filepath.Join(root, "module"), Tool: "maven", ToolVersion: "3.9.11"})
	if got := redact.Text("rootJvmPw1 rootCfgPw1"); got != "*** ***" {
		t.Errorf("%q", got)
	}

	// Maven 4 ignores MAVEN_BASEDIR: the reactor root's files are scanned,
	// also before the version is known. A value with a space is one
	// argument from Maven 3.9, and --define takes the next line.
	other := t.TempDir()
	writeFiles(t, other, map[string]string{".mvn/maven.config": "-Dcorp.password=otherPw1\n"})
	t.Setenv("MAVEN_BASEDIR", other)
	writeFiles(t, root, map[string]string{".mvn/maven.config": "-Dcorp.password=first second\n--define\nnexus.token=tokenPw1\n"})
	for _, v := range []string{"4.0.0-rc-7", ""} {
		redact.ForgetSecrets()
		RegisterSecrets(Options{HomeDir: home, ProjectDir: filepath.Join(root, "module"), Tool: "maven", ToolVersion: v})
		want := "*** *** otherPw1"
		if v == "" {
			want = "*** *** ***" // MAVEN_BASEDIR's too, for Maven 3
		}
		if got := redact.Text("first second tokenPw1 otherPw1"); got != want {
			t.Errorf("%q: %q", v, got)
		}
	}
}

// Under the eval of Maven 4.0.0-rc-4 and rc-5, a -D option of MAVEN_ARGS
// takes the value of a variable the rc files set without exporting it:
// that value is masked too (#132).
func TestRegisterEvalSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	home, project := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".mavenrc": "P=evalPw75\nMAVEN_ARGS='-Drepo.password=$P -D other.token=$P'\n"})
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_ARGS", "")
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "4.0.0-rc-5"})
	if got := redact.Text("x evalPw75 y"); got != "x *** y" {
		t.Errorf("%q", got)
	}
}
