package metadata

import (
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
	writeFiles(t, project, map[string]string{".mvn/jvm.config": "-Dhttps.proxyPassword=jvmConfigPw1\n", ".jvmopts": "-J-Drepo.secret=jvmoptsPw1\n"})
	t.Setenv("COURSIER_CREDENTIALS", "repo.example u:coursierPw1")
	t.Setenv("GRADLE_USER_HOME", home+"/.gradle")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "envRepoPw1")
	t.Setenv("JAVA_TOOL_OPTIONS", `-"D"x.password="tool opts1"`)
	for _, tool := range []string{"maven", "gradle", "bazel"} {
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: tool,
			Build: &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "b", Username: "u", Password: "buildPw1"}}}})
	}
	all := "serverPw1 headerTok1 proxyPw1 sbtCredPw1 gradlePw1 jvmArgTok1 netrcPw1 jvmConfigPw1 jvmoptsPw1 coursierPw1 envRepoPw1 tool opts1 buildPw1"
	if got := redact.Text(all); strings.Trim(strings.ReplaceAll(got, "***", ""), " ") != "" {
		t.Errorf("%q", got)
	}
	for _, kept := range []string{"someone1", "${env.JVMUP_UNSET_VARIABLE}"} {
		if got := redact.Text(kept); got != kept {
			t.Errorf("%q", got)
		}
	}
}
