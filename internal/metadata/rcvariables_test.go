package metadata

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// A password that an rc file gives another variable than MAVEN_OPTS and the
// like is masked as one of the environment is, where its name looks like that
// of a password or the JVM reads options from it, and gets no warning. Each
// file but those that say so gave a program that macOS's sh, dash or bash 5
// started after it the value (#227).
func TestMavenrcVariablesMasked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	t.Cleanup(redact.ForgetSecrets)
	for _, rc := range []string{
		"export REPO_PASSWORD=s3cret-227\n",
		"REPO_PASSWORD='s3cret-227'\nexport REPO_PASSWORD\n",
		"export JAVA_TOOL_OPTIONS=-Drepo.password=s3cret-227\n",
		"export JDK_JAVA_OPTIONS=\"-Xmx1g '-Drepo.password=s3cret-227'\"\n",
		"export _JAVA_OPTIONS=-Drepo.password=s3cret-227\n",
		"export GRADLE_OPTS=-Drepo.password=s3cret-227\n",
		"export HTTPS_PROXY=http://user:s3cret-227@proxy.example:8080\n",
		"PW=s3cret-227\nexport NEXUS_TOKEN=$PW\nPW=other\n",
		": ${REPO_PASSWORD:=s3cret-227}\nexport REPO_PASSWORD\n",
		// Set again, but a program or MAVEN_OPTS may have had it before.
		"export REPO_PASSWORD=s3cret-227\nMAVEN_OPTS=-Dcorp.value=$REPO_PASSWORD\nREPO_PASSWORD=other\n",
		// Not exported: MAVEN_OPTS gives it to Maven.
		"REPO_PASSWORD=s3cret-227\nMAVEN_OPTS=-Dcorp.value=$REPO_PASSWORD\n",
		// Lines jvmup does not read as a whole.
		"if true; then export REPO_PASSWORD=s3cret-227; fi\n",
		"[ -n \"$CI\" ] || export JAVA_TOOL_OPTIONS=\"$JAVA_TOOL_OPTIONS -Drepo.password=s3cret-227\"\n",
		"PW=s3cret-227\nif true; then\n  export \"REPO_PASSWORD=$PW\"\nfi\nPW=other\n",
		"declare -x REPO_PASSWORD=s3cret-227\n",
		"export REPO_PASSWORD=s3cret-\nREPO_PASSWORD+=227\n",
		"export REPO_PASSWORD=s3cret-227 JAVA_HOME=$(/usr/libexec/java_home)\n",
		"f() { export REPO_PASSWORD=s3cret-227; }\n",
		"if true; then : ${REPO_PASSWORD:=s3cret-227}; export REPO_PASSWORD; fi\n",
		// Never run: masked all the same.
		"exit 0\nexport REPO_PASSWORD=s3cret-227\n",
		"exit 0\nif true; then export REPO_PASSWORD=s3cret-227; fi\n",
	} {
		redact.ForgetSecrets()
		_, home, project := rcEvalEnv(t, "3.9.9", rc, nil)
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-227"); got != "the value is ***" {
			t.Errorf("%q: %q", rc, got)
		}
		if got := MavenUnmaskedSecrets(project, "3.9.9", MavenLauncher{}); len(got) != 0 {
			t.Errorf("%q: %q", rc, got)
		}
	}
}

// Such a variable that gets a value jvmup does not read has the cannot-mask
// warning, once it may reach Maven; the lines of ordinary rc files have none
// (#227).
func TestMavenrcVariablesUnmasked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	for _, tc := range []struct{ rc, want string }{
		{"export REPO_PASSWORD=$(cat pw)\n", "1 may set REPO_PASSWORD in a way jvmup does not read (a command substitution): if that gives it a password"},
		{"REPO_PASSWORD=`cat pw`\nexport REPO_PASSWORD\n", "1 may set REPO_PASSWORD in a way jvmup does not read (a command substitution)"},
		{"set -ea\nREPO_PASSWORD=$(cat pw)\n", "2 may set REPO_PASSWORD"},
		{"read -r REPO_PASSWORD <pw\nexport REPO_PASSWORD\n", "1 may set REPO_PASSWORD in a way jvmup does not read (read)"},
		{"PW=$(cat pw)\nexport REPO_PASSWORD=$PW\n", "2 may set REPO_PASSWORD in a way jvmup does not read (from a variable jvmup does not know)"},
		{"PW=$(cat pw)\nif true; then export REPO_PASSWORD=$PW; fi\n", "2 may set REPO_PASSWORD in a way jvmup does not read (a line jvmup does not read)"},
		{"for i in a b; do export REPO_PASSWORD=$PW; PW=$i; done\n", "1 may set REPO_PASSWORD"},
		{"export REPO_\"PASSWORD=s3cret\"\n", "1 may set REPO_PASSWORD in a way jvmup does not read (export with a name jvmup does not read)"},
		{"printf -v REPO_PASSWORD %s s3cret\nexport REPO_PASSWORD\n", "1 may set REPO_PASSWORD in a way jvmup does not read (printf -v)"},
		{"export JAVA_TOOL_OPTIONS=\"-Drepo.password=$(cat pw)\"\n", "1 may set JAVA_TOOL_OPTIONS in a way jvmup does not read (a command substitution): if that gives a -D option there a password"},
		// The environment holds it: the assignment alone reaches Maven.
		{"HELD_TOKEN=$(cat pw)\n", "1 may set HELD_TOKEN"},
		{"command export MAVEN_OPTS=-Drepo.password=s3cret\n", "1 may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (command): if that gives a -D option there, or a variable of another name that the build prints, a password"},
		{"command -p -- export MAVEN_OPTS=-Drepo.password=s3cret\n", "1 may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (command)"},
		{"command $V export MAVEN_OPTS=-Drepo.password=s3cret\n", "1 may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (command)"},
		// It does not reach Maven, or not with that value.
		{"REPO_PASSWORD=$(cat pw)\n", ""},
		{"export REPO_PASSWORD=$(cat pw)\nREPO_PASSWORD=s3cret\n", ""},
		{": ${HELD_TOKEN:=$(cat pw)}\n", ""},
		{"unset REPO_PASSWORD\n[ -n \"$CI\" ] && export REPO_PASSWORD\n", ""},
		{"if [ \"$(uname)\" = Darwin ]; then export REPO_PASSWORD; fi\n", ""},
		{"exit 0\nexport REPO_PASSWORD=$(cat pw)\n", ""},
		{"command -v export MAVEN_OPTS=-Drepo.password=s3cret\n", ""},
		// Ordinary lines.
		{"export JAVA_HOME=$(/usr/libexec/java_home)\n", ""},
		{"export JAVA_HOME=`/usr/libexec/java_home -v 21`\nexport PATH=\"$JAVA_HOME/bin:$(brew --prefix)/bin:$PATH\"\n", ""},
		{"if [ -d \"$HOME/.jenv/bin\" ]; then PATH=\"$HOME/.jenv/bin:$PATH\"; export JAVA_HOME=\"$(jenv javahome)\"; fi\n", ""},
		{"export ASDF_DIR=\"$(brew --prefix asdf)/libexec\"\nJAVA_HOME=\"$(asdf where java)\"\n", ""},
		{"export SDKMAN_DIR=\"$HOME/.sdkman\"\nexport JAVA_HOME=\"$SDKMAN_DIR/candidates/java/current\"\n", ""},
		{"export JAVA_TOOL_OPTIONS=\"$JAVA_TOOL_OPTIONS -Dfile.encoding=UTF-8\"\nunset _JAVA_OPTIONS\nJAVA_TOOL_OPTIONS= java -version\n", ""},
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", tc.rc, nil)
		t.Setenv("HELD_TOKEN", "held-227")
		got := env.unmaskedSecrets(project)
		if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "~/.mavenrc line "+tc.want) || strings.Contains(got[0], "s3cret")) {
			t.Errorf("%q: %q, want %q", tc.rc, got, tc.want)
		}
	}
	// The eval of the mvn script of Maven 4.0.0-rc-7 reads one not exported.
	env, _, project := rcEvalEnv(t, "4.0.0-rc-7", "REPO_PASSWORD=$(cat pw)\nMAVEN_OPTS='-Dcorp.value=$REPO_PASSWORD'\n", nil)
	if got := env.unmaskedSecrets(project); !slices.ContainsFunc(got, func(w string) bool { return strings.HasPrefix(w, "~/.mavenrc line 1 may set REPO_PASSWORD ") }) {
		t.Errorf("%q", got)
	}
}

// command -v, command -V and type tell what a name is, and set nothing: they
// give no warning of any kind, in the forms macOS's sh, dash and bash 5 read
// so (#227).
func TestMavenrcCommandQuery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	for _, rc := range []string{
		"command -v java\n",
		"command -V java >/dev/null 2>&1\n",
		"type java\n",
		"command -p -v java; command -pv java; command \"-v\" java\n",
		"if command -v java >/dev/null 2>&1; then :; fi\n",
		"! command -v java || true\n",
		"JAVA=$(command -v java)\n",
		"JAVA=\"$(dirname \"$(command -v java)\")\"\n",
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, nil)
		if got := append(env.unmaskedSecrets(project), readMavenrcOf(os.LookupEnv, runtime.GOOS, "").warnings...); len(got) != 0 {
			t.Errorf("%q: %q", rc, got)
		}
	}
}

// The batch rc files too: a plain set, and one in a line jvmup does not read
// for certain, whose warning says that it may be a variable of any name. From
// the batch language's rules; not run on Windows (#227).
func TestMavenrcBatchVariables(t *testing.T) {
	t.Cleanup(redact.ForgetSecrets)
	old := defaultMavenEnv
	t.Cleanup(func() { defaultMavenEnv = old })
	for bat, warned := range map[string]bool{
		"set REPO_PASSWORD=s3cret-227\r\n":                         false,
		"set \"JAVA_TOOL_OPTIONS=-Drepo.password=s3cret-227\"\r\n": false,
		"if defined CI set \"REPO_PASSWORD=s3cret-227\"\r\n":       true,
		"call other.cmd\r\nset \"repo_password=s3cret-227\"\r\n":   true,
		"if defined CI (\r\n  set NEXUS_TOKEN=s3cret-227\r\n)\r\n": true,
	} {
		redact.ForgetSecrets()
		env, profile, project := batchEnv(t, bat, nil)
		get := map[string]string{"USERPROFILE": profile}
		defaultMavenEnv = mavenEnv{getenv: env.getenv, base: func(k string) string { return get[k] }, goos: "windows", lookPath: env.lookPath}
		RegisterSecrets(Options{HomeDir: profile, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-227"); got != "the value is ***" {
			t.Errorf("%q: %q", bat, got)
		}
		got := env.unmaskedSecrets(project)
		if (len(got) == 1 && strings.Contains(got[0], "or a variable of another name that the build prints, a password")) != warned || len(got) > 1 {
			t.Errorf("%q: %q", bat, got)
		}
	}
}
