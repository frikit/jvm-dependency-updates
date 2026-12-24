package maven

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

type fakeRun struct {
	Args      []string `json:"args"`
	MavenArgs string   `json:"mavenArgs"`
	Mode      string   `json:"mode"`
}

// fakeMavenBuild writes a one-module build in a new folder and makes the
// test binary its Maven, recording every run. It isolates the home folder.
func fakeMavenBuild(t *testing.T, files map[string]string) (root, command string, runs func() []fakeRun) {
	t.Helper()
	root = t.TempDir()
	pom := `<project><groupId>demo</groupId><artifactId>app</artifactId><version>1</version></project>`
	writeFile(t, filepath.Join(root, "pom.xml"), pom, 0600)
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, content, 0600)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	record := filepath.Join(t.TempDir(), "runs.jsonl")
	t.Setenv("JVMUP_FAKE_RECORD", record)
	t.Setenv("JVMUP_FAKE_SETTINGS", "")
	t.Setenv("JVMUP_FAKE_SETTINGS_FAIL", "")
	t.Setenv("JVMUP_FAKE_FAIL", "")
	t.Setenv("JVMUP_FAKE_VERSION", "3.10.3")
	command = fakeTool(t, "maven", "", pom)
	return root, command, func() []fakeRun {
		f, err := os.Open(record)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var runs []fakeRun
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var r fakeRun
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			runs = append(runs, r)
		}
		return runs
	}
}

// withoutOutput replaces the -Doutput= value, a temporary file.
func withoutOutput(args []string) []string {
	out := slices.Clone(args)
	for i, a := range out {
		if strings.HasPrefix(a, "-Doutput=") {
			out[i] = "-Doutput=<tmp>"
		}
	}
	return out
}

// The flags jvmup gives Maven: mvn -v for the version, which picks the help
// plugin; -s and -gs from MAVEN_ARGS on the command line and out of
// MAVEN_ARGS, nothing for .mvn/maven.config or the defaults; then the
// effective-settings run, with the same settings.
func TestMavenFlags(t *testing.T) {
	fast := filepath.Join(t.TempDir(), "corp-settings.xml")
	writeFile(t, fast, "<settings/>", 0600)
	pomGoal := []string{helpPlugin + ":effective-pom", "-Doutput=<tmp>", "-Dverbose"}
	settingsRun := []string{"-N", "-o", helpPlugin + ":effective-settings", "-DshowPasswords=true", "-Doutput=<tmp>"}
	for _, tc := range []struct {
		name      string
		files     map[string]string
		mavenArgs *string
		flags     []string // between -q -B and the goal
		env       string   // MAVEN_ARGS that Maven sees
	}{
		{name: "defaults", flags: nil, env: "<unset>"},
		{name: "maven.config is left to Maven", files: map[string]string{".mvn/maven.config": "-s ci.xml\n"}, env: "<unset>"},
		{name: "MAVEN_ARGS without settings is left alone", mavenArgs: ptr("-ntp -Pci"), env: "-ntp -Pci"},
		{name: "-s from MAVEN_ARGS", mavenArgs: ptr("-ntp -s " + fast + " -Pci"), flags: []string{"-s", fast}, env: "-ntp -Pci"},
		{name: "-gs from MAVEN_ARGS", mavenArgs: ptr("--global-settings=" + fast), flags: []string{"-gs", fast}, env: " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, runs := fakeMavenBuild(t, tc.files)
			if tc.mavenArgs != nil {
				t.Setenv("MAVEN_ARGS", *tc.mavenArgs)
			} else {
				t.Setenv("MAVEN_ARGS", "")
				os.Unsetenv("MAVEN_ARGS")
			}
			t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
			if _, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command}); err != nil {
				t.Fatal(err)
			}
			got := runs()
			want := [][]string{
				{"-v", "-B"},
				append(append([]string{"-q", "-B"}, tc.flags...), pomGoal...),
				append(append([]string{"-q", "-B"}, tc.flags...), settingsRun...),
			}
			if len(got) != 3 {
				t.Fatalf("runs %+v", got)
			}
			// mvn -v keeps MAVEN_ARGS but -q.
			wantV := "<unset>"
			if tc.mavenArgs != nil {
				wantV = *tc.mavenArgs
			}
			if got[0].MavenArgs != wantV {
				t.Errorf("mvn -v: MAVEN_ARGS %q, want %q", got[0].MavenArgs, wantV)
			}
			got[0].MavenArgs = tc.env
			for i, r := range got {
				if !slices.Equal(withoutOutput(r.Args), want[i]) || r.MavenArgs != tc.env {
					t.Errorf("run %d: args %q MAVEN_ARGS %q, want %q %q", i, withoutOutput(r.Args), r.MavenArgs, want[i], tc.env)
				}
			}
		})
	}
}

func ptr(s string) *string { return &s }

// The Maven that jvmup runs finds MAVEN_ARGS empty in an rc file only when
// the user's own does. Set to only the settings options that jvmup takes out
// of it, the variable is still set: an rc file's default does not apply, which
// may hold a password. Not set, or set to nothing, with the settings from
// the rc file, it is so where the file tests it too (#216, #223). The
// launchers of Maven 3.9.16 and 3.10.3 gave Maven the same arguments under
// jvmup as from the user for rc lines of each kind.
func TestMavenArgsEmptyAsForTheUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell rc file")
	}
	root := t.TempDir()
	script := filepath.Join(root, "mvn")
	writeFile(t, script, `#!/bin/sh
if [ -z "$MAVEN_ARGS" ]; then echo "empty${MAVEN_ARGS-,not-set}"; fi
: ${MAVEN_ARGS:=-Drepo.password=dummy-216}
for a in $MAVEN_ARGS "$@"; do echo "$a"; done
`, 0700)
	const flags = "-q -B -s ci.xml GOAL"
	for _, tc := range []struct{ env, rest, want string }{
		{"-s ci.xml", "", flags},
		{"-s ci.xml -Pci", "-Pci", "-Pci " + flags},
		{"", "", "empty -Drepo.password=dummy-216 " + flags},
		{"<unset>", "", "empty,not-set -Drepo.password=dummy-216 " + flags},
	} {
		t.Setenv("MAVEN_ARGS", tc.env)
		if tc.env == "<unset>" {
			os.Unsetenv("MAVEN_ARGS")
		}
		out, err := mavenCmd(t.Context(), root, script, metadata.MavenSettings{Args: []string{"-s", "ci.xml"}, MavenArgs: tc.rest}, "GOAL").Output()
		if got := strings.Join(strings.Fields(string(out)), " "); err != nil || got != tc.want {
			t.Errorf("MAVEN_ARGS %q: %q, %v; want %q", tc.env, got, err, tc.want)
		}
	}
}

// Maven's effective settings go into Build, never into the model or the
// log; the file is 0600 before Maven writes it.
func TestEffectiveSettingsInBuild(t *testing.T) {
	const settings = `<?xml version="1.0"?><settings><servers><server><id>corp</id><password>s3cret-pass</password></server></servers></settings>`
	root, command, runs := fakeMavenBuild(t, nil)
	t.Setenv("JVMUP_FAKE_SETTINGS", settings)
	var log bytes.Buffer
	p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	if p.Build == nil || string(p.Build.MavenSettings) != settings {
		t.Fatalf("Build = %v", p.Build)
	}
	model, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(model), "s3cret") || strings.Contains(log.String(), "s3cret") {
		t.Errorf("secret in the model or the log:\n%s\n%s", model, log.String())
	}
	if r := runs(); runtime.GOOS != "windows" && (len(r) != 3 || r[2].Mode != "-rw-------") {
		t.Errorf("settings file mode before Maven wrote it: %+v", r)
	}
}

// When Maven cannot give its effective settings, the export is the same and
// jvmup reads the settings files; -v says so once, without Maven's output.
func TestEffectiveSettingsFallBack(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		fail          bool
		note          string
	}{
		{"Maven fails", "[ERROR] password s3cret-pass", true, "exit status 1"},
		{"not a settings document", "<project/>", false, "not a settings document"},
		{"empty", "", false, "not a settings document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, _ := fakeMavenBuild(t, nil)
			t.Setenv("JVMUP_FAKE_SETTINGS", tc.content)
			if tc.fail {
				t.Setenv("JVMUP_FAKE_SETTINGS_FAIL", "1")
			}
			var log bytes.Buffer
			p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, Log: &log})
			if err != nil {
				t.Fatal(err)
			}
			if (p.Build != nil && p.Build.MavenSettings != nil) || len(p.Modules) != 1 {
				t.Errorf("project %+v", p)
			}
			want := "jvmup: Maven's effective settings are not available (" + tc.note + "); reading the settings files instead\n"
			if log.String() != want {
				t.Errorf("log %q, want %q", log.String(), want)
			}
		})
	}
}

// The lookups read the global settings of the Maven that ran, which
// --command may name, when Maven's effective settings are not available:
// the export names its Maven home, from mvn -v, also when Maven cannot
// build the model (#35).
func TestMavenHomeOfCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail string // what effective-pom prints when it fails
	}{
		{name: "effective settings fail"},
		{name: "effective POM fails", fail: "[ERROR] [ERROR] Some problems were encountered while processing the POMs:\n[FATAL] Non-parseable POM\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, _ := fakeMavenBuild(t, map[string]string{"mvnw": "#!/bin/sh\n", ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.example/apache-maven-3.9.11-bin.zip\n"})
			home := t.TempDir()
			t.Setenv("JVMUP_FAKE_HOME", home)
			t.Setenv("JVMUP_FAKE_SETTINGS_FAIL", "1")
			t.Setenv("JVMUP_FAKE_FAIL", tc.fail)
			p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
			if partial, ok := err.(*extract.PartialError); ok {
				p, err = partial.Project, nil
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.Build == nil || p.Build.MavenHome != home || p.Build.MavenSettings != nil {
				t.Errorf("build %#v", p.Build)
			}
			p, err = (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: true})
			if partial, ok := err.(*extract.PartialError); ok {
				p = partial.Project
			}
			if p == nil || p.Build != nil {
				t.Errorf("export: build %#v", p)
			}
		})
	}
}

func TestMavenHome(t *testing.T) {
	// The installation as EvalSymlinks gives it (/private/var on macOS).
	dist, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, dist, map[string]string{"bin/mvn": "#!/bin/sh\n", "bin/mvn.cmd": "", "bin/other": "", "conf/settings.xml": "<settings/>"})
	bare := t.TempDir()
	writeTree(t, bare, map[string]string{"bin/mvn": "#!/bin/sh\n"})
	for _, tc := range []struct {
		name, command, want string
		rt                  *mavenRuntime
	}{
		{name: "mvn -v wins", rt: &mavenRuntime{home: "/opt/maven"}, command: filepath.Join(dist, "bin", "mvn"), want: "/opt/maven"},
		{name: "bin/mvn of an installation", command: filepath.Join(dist, "bin", "mvn"), want: dist},
		{name: "bin/mvn.cmd", command: filepath.Join(dist, "bin", "mvn.cmd"), want: dist},
		{name: "relative to the build", command: filepath.Join("..", filepath.Base(dist), "bin", "mvn"), want: dist},
		{name: "another command", command: filepath.Join(dist, "bin", "other")},
		{name: "no conf/settings.xml", command: filepath.Join(bare, "bin", "mvn")},
		{name: "no command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(filepath.Dir(dist), "build")
			if got := mavenHome(tc.rt, root, tc.command); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Real -q output of Maven 3.10 when it cannot read a build.
const (
	parentOutput = `[ERROR] [ERROR] Some problems were encountered while processing the POMs:
[FATAL] Non-resolvable parent POM for com.example:child:1.0: The following artifacts could not be resolved: com.example:corp-parent:pom:1.0 (absent): Could not transfer artifact com.example:corp-parent:pom:1.0 from/to corp (https://deploy:s3cret-pass@repo.example/m2/): status code: 401 @ line 2, column 9
 @
[ERROR] The build could not read 1 project -> [Help 1]
[ERROR]
[ERROR]   The project com.example:child:1.0 (/build/pom.xml) has 1 error
[ERROR]     Non-resolvable parent POM for com.example:child:1.0: The following artifacts could not be resolved: com.example:corp-parent:pom:1.0 (absent) -> [Help 2]
[ERROR]
[ERROR] To see the full stack trace of the errors, re-run Maven with the -e switch.
[ERROR] Re-run Maven using the -X switch to enable full debug logging.
[ERROR]
[ERROR] For more information about the errors and possible solutions, please read the following articles:
[ERROR] [Help 1] http://cwiki.apache.org/confluence/display/MAVEN/ProjectBuildingException
[ERROR] [Help 2] http://cwiki.apache.org/confluence/display/MAVEN/UnresolvableModelException
`
	bomOutput = `[ERROR] [ERROR] Some problems were encountered while processing the POMs:
[ERROR] Non-resolvable import POM: The following artifacts could not be resolved: com.example:bom:pom:1.0 (absent): prefixes: Path com/example/bom/1.0/bom-1.0.pom NOT allowed from central @ line 2, column 49
 @
[ERROR] The build could not read 1 project -> [Help 1]
`
	extensionOutput = "[ERROR] Error executing Maven.\r\n" +
		"[ERROR] Extension com.example:ext:1.0 or one of its dependencies could not be resolved: Plugin com.example:ext:1.0 or one of its dependencies could not be resolved:\r\n" +
		"\tprefixes: Path com/example/ext/1.0/ext-1.0.jar NOT allowed from central\r\n"
	pomOutput = `[ERROR] [ERROR] Some problems were encountered while processing the POMs:
[FATAL] Non-parseable POM /build/pom.xml: end tag name </project> must match start tag name <dependency> @ line 9, column 11
`
)

func TestKeyLine(t *testing.T) {
	for _, tc := range []struct{ output, want string }{
		{parentOutput, "Non-resolvable parent POM for com.example:child:1.0: The following artifacts could not be resolved: com.example:corp-parent:pom:1.0 (absent): Could not transfer artifact com.example:corp-parent:pom:1.0 from/to corp (https://repo.example/m2/): status code: 401 @ line 2, column 9"},
		{bomOutput, "Non-resolvable import POM: The following artifacts could not be resolved: com.example:bom:pom:1.0 (absent): prefixes: Path com/example/bom/1.0/bom-1.0.pom NOT allowed from central @ line 2, column 49"},
		{extensionOutput, "Extension com.example:ext:1.0 or one of its dependencies could not be resolved: Plugin com.example:ext:1.0 or one of its dependencies could not be resolved:"},
		{"wrapper-output\n", ""},
		{"[ERROR] [Help 1] http://x\n[ERROR] last line without newline", "last line without newline"},
	} {
		// Written in small pieces, as a pipe delivers it.
		var k keyLine
		for chunk := range slices.Chunk([]byte(tc.output), 7) {
			k.Write(chunk)
		}
		if got := k.line(); got != tc.want {
			t.Errorf("key line %q, want %q", got, tc.want)
		}
	}
}

func TestBuildError(t *testing.T) {
	home := t.TempDir()
	def := filepath.Join(home, ".m2", "settings.xml")
	fast := filepath.Join(home, ".m2", "corp-settings.xml")
	writeFile(t, filepath.Join(home, "exists.xml"), "<settings/>", 0600)
	exists := filepath.Join(home, "exists.xml")
	hint := `run jvmup with MAVEN_ARGS="-s <file>", or add the lines "-s" and "<file>" to .mvn/maven.config.`
	for _, tc := range []struct {
		name     string
		output   string
		settings metadata.MavenSettings
		want     []string
		not      []string
	}{
		{"default settings missing", parentOutput, metadata.MavenSettings{User: def},
			[]string{"Maven effective-pom in /build failed: Non-resolvable parent POM for com.example:child:1.0",
				"Maven settings: no -s option in MAVEN_ARGS or .mvn/maven.config, and " + def + " does not exist, so Maven read no user settings.\n", hint,
				"Command mvn: exit status 1. Last lines of Maven's output:\n[ERROR] [ERROR] Some problems",
				"https://repo.example/m2/"},
			[]string{"s3cret", "re-run Maven with the -e switch", "[Help 2] http"}},
		{"default settings exist", bomOutput, metadata.MavenSettings{User: exists},
			[]string{"failed: Non-resolvable import POM", "Maven settings: no -s option in MAVEN_ARGS or .mvn/maven.config, so Maven read " + exists + ".\n", hint}, nil},
		{"-s from MAVEN_ARGS", extensionOutput, metadata.MavenSettings{User: fast, UserFrom: "MAVEN_ARGS", Args: []string{"-s", fast}},
			[]string{"failed: Extension com.example:ext:1.0", "Maven settings: jvmup passed -s " + fast + " from MAVEN_ARGS, which does not exist.\n",
				"Check that " + fast + " declares the repository or a mirror of it, and its credentials."}, []string{hint}},
		{"-s and -gs from maven.config", parentOutput, metadata.MavenSettings{User: exists, UserFrom: ".mvn/maven.config", Global: fast, GlobalFrom: ".mvn/maven.config"},
			[]string{"Maven settings: Maven read -s " + exists + " from .mvn/maven.config; -gs " + fast + " from .mvn/maven.config, which does not exist.\n"}, []string{hint}},
		// A JAR-based Maven wrapper passes MAVEN_CONFIG, never MAVEN_ARGS (#54).
		{"JAR wrapper, default settings", bomOutput, metadata.MavenSettings{User: exists, EnvArgs: "MAVEN_CONFIG"},
			[]string{"Maven settings: no -s option in MAVEN_CONFIG or .mvn/maven.config, so Maven read " + exists + ".\n",
				`run jvmup with MAVEN_CONFIG="-s <file>", or add the lines "-s" and "<file>" to .mvn/maven.config.`}, []string{"MAVEN_ARGS"}},
		{"-s from MAVEN_CONFIG", extensionOutput, metadata.MavenSettings{User: exists, UserFrom: "MAVEN_CONFIG", EnvArgs: "MAVEN_CONFIG"},
			[]string{"Maven settings: Maven read -s " + exists + " from MAVEN_CONFIG.\n"}, []string{"jvmup passed", "MAVEN_ARGS"}},
		{"not about downloads", pomOutput, metadata.MavenSettings{User: def},
			[]string{"failed: Non-parseable POM /build/pom.xml"}, []string{"Maven settings:", hint}},
		{"no key line", "wrapper-output\n", metadata.MavenSettings{User: def},
			[]string{"Maven effective-pom in /build (mvn): exit status 1\nwrapper-output"}, []string{"Maven settings:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var k keyLine
			k.Write([]byte(tc.output))
			cause := errors.New("exit status 1")
			err := buildError("/build", "mvn", cause, k.line(), lastLines(tc.output, tailLines), tc.settings)
			if !errors.Is(err, cause) {
				t.Errorf("does not wrap the cause: %v", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not contain %q:\n%s", w, err)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(err.Error(), n) {
					t.Errorf("error contains %q:\n%s", n, err)
				}
			}
		})
	}
}

// The error of a real export: key line first, the log tail after it, no
// secret; the output still streams to the log, redacted.
func TestExportFailureLeadsWithKeyLine(t *testing.T) {
	root, command, _ := fakeMavenBuild(t, nil)
	t.Setenv("JVMUP_FAKE_FAIL", parentOutput)
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, Log: &log})
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "Maven effective-pom in "+root+" failed: Non-resolvable parent POM") || strings.Contains(msg, "s3cret") ||
		!strings.Contains(msg, filepath.Join(os.Getenv("HOME"), ".m2", "settings.xml")+" does not exist") {
		t.Errorf("error:\n%s", msg)
	}
	if log.String() != redact.Text(parentOutput) || strings.Contains(log.String(), "s3cret") {
		t.Errorf("log %q", log.String())
	}
}

// A token is redacted before the key line is cut short, and a line longer
// than the capture limit, whose @ may lie beyond it, is not a key line.
func TestKeyLineRedactsBeforeCutting(t *testing.T) {
	token := strings.Repeat("T0K", 40)
	long := strings.Repeat("T0K", 3000)
	for _, tc := range []struct{ output, want string }{
		{"[ERROR] " + strings.Repeat("a", 960) + " https://user:" + token + "@repo.example/m2\n",
			strings.Repeat("a", 960) + " https://repo.example/m2"},
		{"[ERROR] Could not transfer from https://user:" + long + "@repo.example/m2: status code: 401\n[ERROR] other\n", "other"},
		{"[FATAL] https://user:" + long + "@repo.example/m2", ""},
	} {
		var k keyLine
		for chunk := range slices.Chunk([]byte(tc.output), 100) {
			k.Write(chunk)
		}
		if got := k.line(); got != tc.want {
			t.Errorf("key line %.80q, want %.80q", got, tc.want)
		}
	}
	// Cut at 1,000 bytes after redaction, at the start of a character.
	var k keyLine
	k.Write([]byte("[ERROR] " + strings.Repeat("a", 999) + "é and more\n"))
	if got := k.line(); got != strings.Repeat("a", 999)+"..." {
		t.Errorf("key line %q", got)
	}
}

// The tail of Maven's output in an export error keeps no part of a token
// whose URL the tail cut.
func TestExportFailureCutsTokenFromTail(t *testing.T) {
	root, command, _ := fakeMavenBuild(t, nil)
	t.Setenv("JVMUP_FAKE_FAIL", "[INFO] Scanning\n[INFO] Downloading from corp: https://user:"+strings.Repeat("T0K", 3000)+
		"@repo.example/m2/a.pom\n"+parentOutput)
	_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
	if err == nil {
		t.Fatal("no error")
	}
	if msg := err.Error(); strings.Contains(msg, "T0K") || !strings.Contains(msg, "Non-resolvable parent POM") {
		t.Errorf("error:\n%.2000s", msg)
	}
}

func TestLastLines(t *testing.T) {
	var out strings.Builder
	for i := range 30 {
		out.WriteString("line " + string(rune('a'+i%26)) + "\n")
	}
	got := lastLines(out.String()+"[ERROR] \n[ERROR] Re-run Maven using the -X switch\n", 3)
	if got != "line b\nline c\nline d" {
		t.Errorf("got %q", got)
	}
}

// jvmup export looks nothing up: no effective-settings run, no Build.
func TestSkipBuildConfig(t *testing.T) {
	root, command, runs := fakeMavenBuild(t, nil)
	t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
	p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := runs(); len(got) != 2 || p.Build != nil {
		t.Errorf("runs %+v, build %v", got, p.Build)
	}
}

// The help plugin follows the Maven version (#19, #23): 3.6.0 needs Maven
// 3.9.0, 3.5.2 runs on 3.6.3 and later, 3.3.0 on 3.2.5 and later. An
// unknown version gets 3.6.0.
func TestHelpPluginFor(t *testing.T) {
	for v, want := range map[string]string{
		"": helpPlugin, "3.10.3": helpPlugin, "3.9.0": helpPlugin, "4.0.0-rc-5": helpPlugin,
		"3.8.8": helpPluginOld, "3.6.3": helpPluginOld, "3.9.0-alpha-1": helpPluginOld,
		"3.6.2": helpPluginOldest, "3.6.3-SNAPSHOT": helpPluginOldest, "3.5.4": helpPluginOldest, "3.2.5": helpPluginOldest,
	} {
		if got := helpPluginFor(v); got != want {
			t.Errorf("%q: got %s, want %s", v, got, want)
		}
	}
}

// Which Maven runs decides the help plugin and how .mvn/maven.config is
// read: the wrapper's version when mvnw runs, else what mvn -v says.
func TestHelpPluginForTheRunningMaven(t *testing.T) {
	goals := func(plugin string) [][]string {
		return [][]string{{plugin + ":effective-pom", "-Doutput=<tmp>", "-Dverbose"}, {"-N", "-o", plugin + ":effective-settings", "-DshowPasswords=true", "-Doutput=<tmp>"}}
	}
	for _, tc := range []struct {
		name, version string
		want          [][]string
	}{
		{"Maven 3.10", "3.10.3", append([][]string{{"-v"}}, goals(helpPlugin)...)},
		{"Maven 3.8", "3.8.8", append([][]string{{"-v"}}, goals(helpPluginOld)...)},
		{"Maven 3.6.3", "3.6.3", append([][]string{{"-v"}}, goals(helpPluginOld)...)},
		{"Maven 3.6.2", "3.6.2", append([][]string{{"-v"}}, goals(helpPluginOldest)...)},
		{"Maven 3.2.5", "3.2.5", append([][]string{{"-v"}}, goals(helpPluginOldest)...)},
		{"mvn -v fails", "fail", append([][]string{{"-v"}}, goals(helpPlugin)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, runs := fakeMavenBuild(t, nil)
			t.Setenv("JVMUP_FAKE_VERSION", tc.version)
			t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
			if _, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command}); err != nil {
				t.Fatal(err)
			}
			var got [][]string
			for _, r := range runs() {
				got = append(got, slices.DeleteFunc(withoutOutput(r.Args), func(a string) bool { return a == "-q" || a == "-B" }))
			}
			if !slices.EqualFunc(got, tc.want, slices.Equal) {
				t.Errorf("runs %q, want %q", got, tc.want)
			}
		})
	}
}

// Maven before 3.2.5 runs no help plugin that jvmup can use: jvmup reads
// the POM files and says why, without starting Maven for the model.
func TestMavenTooOld(t *testing.T) {
	root, command, runs := fakeMavenBuild(t, nil)
	t.Setenv("JVMUP_FAKE_VERSION", "3.2.3")
	_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
	var partial *extract.PartialError
	if !errors.As(err, &partial) || len(partial.Project.Modules) != 1 {
		t.Fatalf("error %v", err)
	}
	if want := "Maven 3.2.3 in " + root + " (" + command + ") is older than 3.2.5"; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error %q, want %q", err, want)
	}
	if got := runs(); len(got) != 1 || !slices.Equal(got[0].Args, []string{"-v", "-B"}) {
		t.Errorf("runs %+v", got)
	}
	if partial.Project.ToolVersion != "3.2.3" {
		t.Errorf("toolVersion %q", partial.Project.ToolVersion)
	}
}

// A failure message names the settings file as the Maven that runs reads
// .mvn/maven.config: Maven 3.8 splits the line "-s ci.xml" at white space,
// Maven 3.9 gives -s the value " ci.xml".
func TestSettingsFollowTheRunningMaven(t *testing.T) {
	for _, tc := range []struct{ version, want string }{
		{"3.8.8", "Maven read -s ci.xml from"},
		{"3.10.3", "Maven read -s  ci.xml from"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			root, command, _ := fakeMavenBuild(t, map[string]string{".mvn/maven.config": "-s ci.xml\n"})
			t.Setenv("JVMUP_FAKE_VERSION", tc.version)
			t.Setenv("JVMUP_FAKE_FAIL", parentOutput)
			_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
			if err == nil {
				t.Fatal("no error")
			}
			if got := strings.ReplaceAll(err.Error(), root+string(filepath.Separator), ""); !strings.Contains(got, tc.want) {
				t.Errorf("error %q, want %q", got, tc.want)
			}
		})
	}
}

// When mvnw runs, its distribution's version picks the help plugin: no
// mvn -v run.
func TestHelpPluginForTheWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mvnw.cmd cannot be the test binary")
	}
	root, command, runs := fakeMavenBuild(t, map[string]string{
		".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.example/apache-maven-3.8.8-bin.zip\n",
	})
	data, err := os.ReadFile(command)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "mvnw"), string(data), 0o700)
	t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
	jdk := t.TempDir()
	writeFile(t, filepath.Join(jdk, "release"), "JAVA_VERSION=\"17.0.9\"\n", 0o600)
	t.Setenv("JAVA_HOME", jdk)
	p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := runs()
	if len(got) != 2 || !slices.Contains(got[0].Args, helpPluginOld+":effective-pom") || !slices.Contains(got[1].Args, helpPluginOld+":effective-settings") {
		t.Errorf("runs %+v", got)
	}
	if p.ToolVersion != "3.8.8" {
		t.Errorf("toolVersion %q", p.ToolVersion)
	}
	// mvn -v did not run: a dependency POM's ${maven.version} and
	// ${java.version} come from the wrapper and JAVA_HOME.
	if props := p.Build.MavenSystemProperties; props["maven.version"] != "3.8.8" || props["java.version"] != "17.0.9" {
		t.Errorf("system properties %v", props)
	}
}

// --command runs the Maven it names, not the build's wrapper: mvn -v gives
// the version for the help plugin and toolVersion, also when Maven cannot
// build the model and jvmup reads the POM files (#23).
func TestCommandOverridesTheWrapper(t *testing.T) {
	for _, tc := range []struct {
		name, version, fail, plugin, want string
	}{
		{"model", "3.10.3", "", helpPlugin, "3.10.3"},
		{"older Maven", "3.6.2", "", helpPluginOldest, "3.6.2"},
		{"POM files", "3.10.3", parentOutput, helpPlugin, "3.10.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, command, runs := fakeMavenBuild(t, map[string]string{
				".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.example/apache-maven-3.8.8-bin.zip\n",
				"mvnw":                                  "#!/bin/sh\nexit 3\n",
				"mvnw.cmd":                              "@exit /b 3\r\n",
			})
			t.Setenv("JVMUP_FAKE_VERSION", tc.version)
			t.Setenv("JVMUP_FAKE_FAIL", tc.fail)
			t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
			p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
			var partial *extract.PartialError
			switch {
			case tc.fail == "" && err != nil:
				t.Fatal(err)
			case tc.fail != "":
				if !errors.As(err, &partial) {
					t.Fatalf("error %v", err)
				}
				p = partial.Project
			}
			got := runs()
			if len(got) < 2 || !slices.Equal(got[0].Args, []string{"-v", "-B"}) || !slices.Contains(got[1].Args, tc.plugin+":effective-pom") {
				t.Errorf("runs %+v", got)
			}
			if p.ToolVersion != tc.want {
				t.Errorf("toolVersion %q, want %q", p.ToolVersion, tc.want)
			}
		})
	}
}
