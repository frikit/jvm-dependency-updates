package sbt

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The build definition sbt loads before jvmup's plugin can run: the .sbt
// files of the build, project/ (also its project/), and the global
// settings and plugins of sbt.global.base; not the sources of the build,
// nor target/ (#61). The .sbt files of subprojects are read too, but not
// their project/ folders, node_modules/ or hidden folders (#76).
func TestReadBuild(t *testing.T) {
	dir, home, global := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"SBT_CONFIG_HOME", "XDG_CONFIG_HOME", "LOCALAPPDATA"} {
		t.Setenv(name, "")
	}
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("JAVA_OPTS", "-Dfrom.java.opts=1 -Dfrom.late=0")
	t.Setenv("SBT_OPTS", `-Dsbt.global.base="`+global+`"`)
	// The JVM reads _JAVA_OPTIONS after its command line (#158).
	t.Setenv("_JAVA_OPTIONS", "-Dfrom.late=4")
	writeTree(t, dir, map[string]string{
		"build.sbt": `credentials += Credentials(Path.userHome / ".ivy2" / ".credentials")
credentials += Credentials(file("creds/corp.properties"))
ThisBuild / version := sys.env("ROOT_ENV") + sys.props("root.prop")`,
		"Main.scala":                     `object Main { sys.env("APP_ENV") }`,
		".sbtopts":                       "-J-Dfrom.sbtopts=2\n# -Dfrom.sbtopts=commented\n",
		".jvmopts":                       "-Dfrom.jvmopts=3 # -Dfrom.jvmopts=trailing\r\n#-Dfrom.jvmopts=commented\n",
		"project/Deps.scala":             `object Deps { System.getenv("META_ENV") }`,
		"project/project/plugins.sbt":    `val x = sys.env.get("META_META_ENV")`,
		"project/target/Generated.scala": `object G { sys.env("TARGET_ENV") }`,
		"core/build.sbt":                 `credentials += Credentials(file("creds/core.properties")); name := sys.env("CORE_ENV")`,
		"modules/web/settings.sbt":       `version := sys.props("web.prop")`,
		"core/Core.scala":                `object Core { sys.env("CORE_SOURCE_ENV") }`,
		"core/project/plugins.sbt":       `val x = sys.env("SUBPROJECT_META_ENV")`,
		"core/target/streams.sbt":        `val x = sys.env("CORE_TARGET_ENV")`,
		"node_modules/x/build.sbt":       `val x = sys.env("NODE_ENV")`,
		".bsp/x.sbt":                     `val x = sys.env("HIDDEN_ENV")`,
	})
	writeTree(t, global, map[string]string{
		"global.sbt":         `credentials += Credentials(new File("` + filepath.ToSlash(filepath.Join(global, "g.credentials")) + `"))`,
		"plugins/Glob.scala": `object Glob { System.getProperty("global.prop") }`,
		"other/Skip.scala":   `object Skip { sys.env("SKIPPED_ENV") }`,
	})
	// sbt.bat takes SBT_OPTS, which names sbt.global.base here, only when
	// .sbtopts gives no option ("if not defined _SBT_OPTS if defined
	// SBT_OPTS"), so on Windows sbt.global.base's files are read without the
	// .sbtopts only (from the scripts of 1.9.7, 1.12.0 and 2.1.3) (#158).
	check := func(name string, withGlobal bool, fromSbtopts string) {
		t.Helper()
		r := readBuild(dir)
		slices.Sort(r.env)
		if want := []string{"CORE_ENV", "META_ENV", "META_META_ENV", "ROOT_ENV"}; !reflect.DeepEqual(r.env, want) {
			t.Errorf("%s: env %q, want %q", name, r.env, want)
		}
		props := []string{"root.prop", "web.prop"}
		credentials := []string{filepath.Join(dir, "creds", "corp.properties"), filepath.Join(dir, "creds", "core.properties"), filepath.Join(home, ".ivy2", ".credentials")}
		base := ""
		if withGlobal {
			props = append(props, "global.prop")
			credentials = append(credentials, filepath.Join(global, "g.credentials"))
			base = global
		}
		slices.Sort(props)
		slices.Sort(r.props)
		if !reflect.DeepEqual(r.props, props) {
			t.Errorf("%s: props %q, want %q", name, r.props, props)
		}
		slices.Sort(credentials)
		slices.Sort(r.credentials)
		if !reflect.DeepEqual(r.credentials, credentials) {
			t.Errorf("%s: credentials %q, want %q", name, r.credentials, credentials)
		}
		for k, v := range map[string]string{"from.java.opts": "1", "from.sbtopts": fromSbtopts, "from.jvmopts": "3", "from.late": "4", "sbt.global.base": base} {
			if r.sysProps[k] != v {
				t.Errorf("%s: system property %s = %q, want %q", name, k, r.sysProps[k], v)
			}
		}
	}
	check("with .sbtopts", runtime.GOOS != "windows", "2")
	if err := os.Remove(filepath.Join(dir, ".sbtopts")); err != nil {
		t.Fatal(err)
	}
	check("without .sbtopts", true, "")
}

// The folders of sbt's global settings, as sbt 2.0.0 and 2.1.4 choose them;
// ~/.sbt/1.0 is sbt 1's (#294).
func TestGlobalBases(t *testing.T) {
	home := filepath.Join("h", "me")
	sbt1 := []string{filepath.Join(home, ".sbt", "1.0"), filepath.Join(home, ".sbt", "2")}
	config := filepath.Join(home, ".config", "sbt", "2")
	all := map[string]string{"SBT_CONFIG_HOME": "cfg", "XDG_CONFIG_HOME": "xdg", "LOCALAPPDATA": "local"}
	without := func(names ...string) map[string]string {
		env := maps.Clone(all)
		for _, n := range names {
			delete(env, n)
		}
		return env
	}
	for _, tc := range []struct {
		name, base, goos string
		env              map[string]string
		want             []string
	}{
		{"default", "", "darwin", nil, append(slices.Clone(sbt1), config)},
		{"XDG_CONFIG_HOME", "", "linux", without("SBT_CONFIG_HOME"), append(slices.Clone(sbt1), filepath.Join("xdg", "sbt", "2"))},
		{"LOCALAPPDATA is for Windows", "", "darwin", without("SBT_CONFIG_HOME", "XDG_CONFIG_HOME"), append(slices.Clone(sbt1), config)},
		{"Windows", "", "windows", without("SBT_CONFIG_HOME"), append(slices.Clone(sbt1), filepath.Join("local", "sbt", "2"))},
		{"Windows without LOCALAPPDATA", "", "windows", without("SBT_CONFIG_HOME", "LOCALAPPDATA"), append(slices.Clone(sbt1), config)},
		{"SBT_CONFIG_HOME", "", "linux", all, append(slices.Clone(sbt1), filepath.Join("cfg", "2"))},
		{"sbt.global.base", "base", "linux", all, []string{"base"}},
	} {
		if got := globalBases(tc.base, home, tc.goos, func(n string) string { return tc.env[n] }); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// What the global settings and plugins of sbt 2 read is masked when sbt
// fails before it reports its credentials (#294).
func TestReadBuildGlobalSbt2(t *testing.T) {
	home := t.TempDir()
	for name, value := range map[string]string{"HOME": home, "USERPROFILE": home, "SBT_CONFIG_HOME": "", "XDG_CONFIG_HOME": "", "LOCALAPPDATA": "",
		"SBT_OPTS": "", "JAVA_OPTS": "", "JAVA_TOOL_OPTIONS": "", "JDK_JAVA_OPTIONS": "", "_JAVA_OPTIONS": ""} {
		t.Setenv(name, value)
	}
	writeTree(t, home, map[string]string{
		".config/sbt/2/global.sbt":         `val x = sys.env("GLOBAL_ENV")`,
		".config/sbt/2/plugins/Glob.scala": `object Glob { sys.env("PLUGIN_ENV") }`,
		".sbt/1.0/global.sbt":              `val x = sys.env("SBT1_ENV")`,
	})
	r := readBuild(t.TempDir())
	slices.Sort(r.env)
	if want := []string{"GLOBAL_ENV", "PLUGIN_ENV", "SBT1_ENV"}; !slices.Equal(r.env, want) {
		t.Errorf("env %q, want %q", r.env, want)
	}
}

// The passwords of the credentials files SBT_CREDENTIALS and the build
// name are masked before sbt runs, under each key sbt reads, trimmed as sbt
// trims them, with their Basic authentication; a relative SBT_CREDENTIALS
// is read from the build directory, where sbt runs, and only regular files
// are read (#61).
func TestRegisterCredentialsFiles(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"conf/env.properties": "realm=Env\nhost=env.example\nuser=envuser\npassword=Env-Passw0rd-61\n",
		"build.properties":    "realm=Corp\nhost=repo.example\nusername=deployer \npwd=Build-Passw0rd-61  \n",
		"big.properties":      "password=Big-Passw0rd-61\n" + strings.Repeat("#\n", maxBuildFile/2),
	})
	if err := os.Mkdir(filepath.Join(dir, "a-directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("SBT_CREDENTIALS", filepath.Join("conf", "env.properties"))
	registerCredentialsFiles(dir, []string{filepath.Join(dir, "build.properties"), filepath.Join(dir, "missing"),
		filepath.Join(dir, "a-directory"), filepath.Join(dir, "big.properties")})
	basic := base64.StdEncoding.EncodeToString([]byte("deployer:Build-Passw0rd-61"))
	if got := redact.Values("Env-Passw0rd-61 Build-Passw0rd-61 " + basic + " Big-Passw0rd-61"); got != "*** *** *** Big-Passw0rd-61" {
		t.Errorf("got %q", got)
	}
}

// sbt failed to load the build (a setting that throws), or was stopped
// while loading it, before the plugin reported the credentials: what the
// build definition reads from the environment or a system property is
// masked in the log and the error, which say that the output may still
// show a secret (#61); also what a subproject's .sbt file reads, and a
// stopped run reports the context's error, not the signal that ended sbt
// (#76). Before, a password from a variable such as CORP_PW was printed.
func TestUnreportedRunMasksWhatTheBuildReads(t *testing.T) {
	const env, prop, core = "Env-Valu3-61", "Prop-Valu3-61", "Core-Valu3-76"
	for _, stopped := range []bool{false, true} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"build.sbt":      `ThisBuild / version := { sys.error("bad: " + sys.env("JVMUP_T_CORP_PW") + sys.props("corp.pw")) }` + "\nlazy val core = project",
			"core/build.sbt": `name := sys.env("JVMUP_T_CORE_PW")`,
		})
		command := fakeTool(t, "credentials", "[error] bad: "+env+" "+prop+" "+core+"\n", "")
		t.Setenv("JVMUP_T_CORP_PW", env)
		t.Setenv("JVMUP_T_CORE_PW", core)
		t.Setenv("SBT_OPTS", "-Dcorp.pw="+prop)
		t.Setenv("JVMUP_FAKE_EXIT", "1")
		ctx := t.Context()
		if stopped {
			t.Setenv("JVMUP_FAKE_SLEEP", "1")
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
		}
		var log bytes.Buffer
		_, err := Extractor{}.Extract(ctx, dir, extract.Options{Command: command, Log: &log})
		note := "jvmup: sbt failed before it reported the repository credentials it resolved;"
		if stopped {
			note = "jvmup: sbt was stopped before it reported the repository credentials it resolved;"
		}
		const masked = "[error] bad: *** *** ***\n"
		if err == nil || !strings.Contains(err.Error(), masked) || !strings.Contains(err.Error(), note) {
			t.Errorf("stopped %v: error %v", stopped, err)
		}
		if stopped && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("stopped: error %v, want the context's", err)
		}
		if l := log.String(); l != masked+extract.UnreportedNote("sbt", stopped) {
			t.Errorf("stopped %v: log %q", stopped, l)
		}
	}
}

// The system properties a build reads are masked as the JVM holds them:
// sbt's runner puts JAVA_TOOL_OPTIONS after SBT_OPTS from 1.9.7, and
// before it earlier; without a runner on PATH jvmup takes the latest
// (#158).
func TestSbtSystemPropertiesRunnerOrder(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("JAVA_TOOL_OPTIONS", "-Dcorp.pw=Tool-Valu3")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("_JAVA_OPTIONS", "")
	t.Setenv("JAVA_OPTS", "")
	t.Setenv("SBT_OPTS", "-Dcorp.pw=Opts-Valu3")
	dir := t.TempDir()
	if got := sbtSystemProperties(dir)["corp.pw"]; got != "Tool-Valu3" {
		t.Errorf("no runner: %q, want Tool-Valu3", got)
	}
	writeTree(t, bin, map[string]string{
		"sbt":     "#!/bin/sh\ndeclare init_sbt_version=1.9.6\n",
		"sbt.bat": "set init_sbt_version=1.9.6\r\n",
	})
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(bin, "sbt"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := sbtSystemProperties(dir)["corp.pw"]; got != "Opts-Valu3" {
		t.Errorf("runner 1.9.6: %q, want Opts-Valu3", got)
	}
}
