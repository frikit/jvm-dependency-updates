package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// proxyLeakEnv are the variables that may give a lookup of
// checkProxyLeak a proxy, unset in each case.
var proxyLeakEnv = []string{
	"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "no_proxy", "NO_PROXY", "http_no_proxy",
	"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "JAVA_OPTS", "ANT_OPTS", "SBT_OPTS", "GRADLE_OPTS", "MAVEN_OPTS", "MAVEN_ARGS",
	"COURSIER_OPTS", "LEIN_JVM_OPTS", "CLJ_JVM_OPTS", "JBANG_JAVA_OPTIONS", "JBANG_USE_NATIVE", "JAVA_HOME", "LEIN_HOME", "SCALA_CLI_CONFIG",
	"CS_MAVEN_HOME", "MAVEN_HOME", "ANT_HOME", "BAZELISK_HOME",
}

// checkModel runs jvmup check for one library of a saved model of tool, in
// each output format, and returns what it writes.
func checkModel(t *testing.T, tool, client, repoURL string) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "model.json")
	model := fmt.Sprintf(`{"schemaVersion": 1, "tool": %q, "root": "/build", "modules": [{"name": "app",
		"dependencies": [{"group": "org.e2e", "artifact": "lib", "version": "1.0", "kind": "library"}],
		"repositories": [{"id": "corp", "url": %q, "client": %q}]}]}`, tool, repoURL, client)
	if err := os.WriteFile(file, []byte(model), 0o600); err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	for _, format := range []string{"text", "json", "markdown"} {
		var stdout, stderr bytes.Buffer
		run([]string{"check", "--model", file, "--format", format}, &stdout, &stderr)
		outputs[format] = stdout.String() + stderr.String()
	}
	return outputs
}

// A proxy's host that holds a user and password, or a part of them, is never
// shown, whatever sets it: the lookups fail with a message that names the
// setting. The parts of the credentials here all hold Zq9, 99917171 or
// 40417 (#115, #142, #158, #173, #183).
func TestProxyCredentialsNotShown(t *testing.T) {
	// The settings of an installed Maven block external http:// repositories.
	t.Setenv("PATH", "")
	hosts := []string{
		"puser:Zq9secret@proxy.example",
		"Zq9secret@proxy.example",
		"http://puser:Zq9secret@proxy.example",
		"Zq9/secret:x@proxy.example",
		"puser:Zq9secret",
		"puser%3AZq9secret%40proxy.example",
	}
	type testCase struct {
		name, tool, client string
		env, files         map[string]string
		want               string
	}
	var cases []testCase
	for _, v := range []struct{ tool, client, variable string }{
		{"sbt", "", "SBT_OPTS"}, {"sbt", "", "JAVA_OPTS"},
		{"gradle", "", "GRADLE_OPTS"}, {"gradle", "", "JAVA_TOOL_OPTIONS"},
		{"mill", "", "JAVA_OPTS"},
		{"ant", "ivy", "ANT_OPTS"}, {"ant", "ivy", "JDK_JAVA_OPTIONS"}, {"ant", "ivy-httpclient", "ANT_OPTS"},
		{"scripts", "ivy", "JAVA_OPTS"}, {"scripts", "ivy", "JDK_JAVA_OPTIONS"},
		{"bazel", "", "COURSIER_OPTS"},
		// JDK_JAVA_OPTIONS for sbt and Gradle, and _JAVA_OPTIONS (#142, #158).
		{"sbt", "", "JDK_JAVA_OPTIONS"}, {"sbt", "", "_JAVA_OPTIONS"},
		{"gradle", "", "JDK_JAVA_OPTIONS"}, {"gradle", "", "_JAVA_OPTIONS"},
		{"mill", "", "_JAVA_OPTIONS"},
		{"ant", "ivy", "_JAVA_OPTIONS"}, {"ant", "ivy-httpclient", "_JAVA_OPTIONS"},
		{"scripts", "ivy", "_JAVA_OPTIONS"},
		{"bazel", "", "_JAVA_OPTIONS"},
	} {
		for _, h := range hosts {
			cases = append(cases, testCase{name: v.tool + " " + v.client + " " + v.variable + " " + h, tool: v.tool, client: v.client,
				env:  map[string]string{v.variable: "-Dhttp.proxyHost=" + h + " -Dhttp.proxyPort=3128"},
				want: "the proxy's host from -Dhttp.proxyHost (" + v.variable + ")"})
		}
		cases = append(cases, testCase{name: v.tool + " " + v.client + " " + v.variable + " white space", tool: v.tool, client: v.client,
			env:  map[string]string{v.variable: "-Dhttp.proxyHost=Zq9user:pa ss@proxy.example -Dhttp.proxyPort=3128"},
			want: "the proxy's host from -Dhttp.proxyHost (" + v.variable + ")"},
			testCase{name: v.tool + " " + v.client + " " + v.variable + " white space in a user", tool: v.tool, client: v.client,
				env:  map[string]string{v.variable: "-Dhttp.proxyHost=Zq9user first name:pass@proxy.example -Dhttp.proxyPort=3128"},
				want: "the proxy's host from -Dhttp.proxyHost (" + v.variable + ")"})
	}
	for _, h := range hosts {
		cases = append(cases,
			testCase{name: "SOCKS " + h, tool: "sbt", env: map[string]string{"SBT_OPTS": "-DsocksProxyHost=" + h}, want: "the proxy's host from -DsocksProxyHost (SBT_OPTS)"},
			testCase{name: "~/.antrc " + h, tool: "ant", client: "ivy", files: map[string]string{".antrc": "ANT_OPTS='-Dhttp.proxyHost=" + h + "'\n"}, want: "the proxy's host from -Dhttp.proxyHost (ANT_OPTS"},
			testCase{name: "~/.ant/ant.conf " + h, tool: "ant", client: "ivy", files: map[string]string{".ant/ant.conf": "ANT_OPTS='-Dhttp.proxyHost=" + h + "'\n"}, want: "the proxy's host from -Dhttp.proxyHost (ANT_OPTS"},
			testCase{name: "~/.groovy/startup " + h, tool: "scripts", client: "ivy", files: map[string]string{".groovy/startup": "JAVA_OPTS='-Dhttp.proxyHost=" + h + "'\n"}, want: "the proxy's host from -Dhttp.proxyHost (JAVA_OPTS"},
			testCase{name: "Leiningen SOCKS " + h, tool: "leiningen", env: map[string]string{"LEIN_JVM_OPTS": "-DsocksProxyHost=" + h}, want: "the proxy's host from -DsocksProxyHost (LEIN_JVM_OPTS)"},
			testCase{name: "~/.antrc, _JAVA_OPTIONS " + h, tool: "ant", client: "ivy", files: map[string]string{".antrc": "export _JAVA_OPTIONS='-Dhttp.proxyHost=" + h + "'\n"}, want: "the proxy's host from -Dhttp.proxyHost (_JAVA_OPTIONS"},
			testCase{name: "~/.groovy/startup, _JAVA_OPTIONS " + h, tool: "scripts", client: "ivy", files: map[string]string{".groovy/startup": "export _JAVA_OPTIONS='-Dhttp.proxyHost=" + h + "'\n"}, want: "the proxy's host from -Dhttp.proxyHost (_JAVA_OPTIONS"},
			testCase{name: "settings.xml " + h, tool: "maven", files: map[string]string{".m2/settings.xml": "<settings><proxies><proxy><id>corp</id><host>" + h + "</host><port>3128</port></proxy></proxies></settings>"},
				want: "the proxy's host from settings.xml proxy corp"},
			testCase{name: "coursier's settings.xml " + h, tool: "mill", files: map[string]string{".m2/settings.xml": "<settings><proxies><proxy><id>corp</id><host>" + h + "</host><port>3128</port></proxy></proxies></settings>"},
				want: "the proxy's host from -Dhttp.proxyHost (coursier, from proxy corp in "})
	}
	// The start of the user or password, read as the host, or a password's
	// first digits, read as the port.
	for _, u := range []string{
		"http://Zq9Secret17/x:y@proxy.example:3128", "http://Zq9Secret17?x:y@proxy.example:3128", "http://Zq9Secret17#x:y@proxy.example:3128",
		"http://puser:99917171/x@proxy.example:3128", "http://puser:99917171?x@proxy.example:3128", "http://puser:99917171#x@proxy.example:3128",
		"http://puser:40417/x@proxy.example:3128", "http://puser:40417?x@proxy.example:3128", "http://puser:40417#x@proxy.example:3128",
		"http://proxy.example:40417/x@proxy.example:3128", "http://a@Zq9Secret17/x@proxy.example:3128",
		"Zq9Secret17/x:y@proxy.example:3128", "Zq9Secret17//x:y@proxy.example:3128",
	} {
		cases = append(cases,
			testCase{name: "Leiningen http_proxy " + u, tool: "leiningen", env: map[string]string{"http_proxy": u}, want: "http_proxy's host is not a host name, or"},
			testCase{name: "Bazel http_proxy " + u, tool: "bazel", env: map[string]string{"http_proxy": u}},
			testCase{name: "scala-cli httpProxy.address " + u, tool: "scala-cli", files: map[string]string{"scala-cli.json": `{"httpProxy": {"address": "` + u + `"}}`},
				env: map[string]string{"SCALA_CLI_CONFIG": "scala-cli.json"}, want: "httpProxy.address "},
			testCase{name: "environment " + u, tool: "sbt", env: map[string]string{"HTTP_PROXY": u}, want: "from HTTPS_PROXY / HTTP_PROXY"})
	}
	// The port of a cut variable stays when another setting gives the
	// proxy's host (#158).
	for _, name := range []string{"http_proxy", "HTTP_PROXY"} {
		for _, u := range []string{"http://puser:40417/x@proxy.example:3128", "http://puser:99917171/x@proxy.example:3128", "http://puser:40417/x@", "http://puser:40417/x@:3128",
			// Hexadecimal, as the JVM reads it too: 48879 is 0xBEEF.
			"http://puser:0xBEEF/x@proxy.example:3128", "http://puser:#BEEF/x@proxy.example:3128", "http://puser:#c0ffee1/x@proxy.example:3128", "http://puser:-0x1F5/x@proxy.example:3128", "http://puser:+40417/x@proxy.example:3128"} {
			const want = "the proxy's port from -Dhttp.proxyPort ("
			cases = append(cases,
				testCase{name: "Bazel " + name + " alone " + u, tool: "bazel", env: map[string]string{name: u}},
				testCase{name: "Bazel " + name + " and _JAVA_OPTIONS " + u, tool: "bazel", env: map[string]string{name: u, "_JAVA_OPTIONS": "-Dhttp.proxyHost=good.example.invalid"}, want: want},
				testCase{name: "Bazel " + name + " and settings.xml " + u, tool: "bazel", env: map[string]string{name: u},
					files: map[string]string{".m2/settings.xml": "<settings><proxies><proxy><id>corp</id><host>good.example.invalid</host></proxy></proxies></settings>"}, want: want})
		}
	}
	for _, h := range hosts {
		cases = append(cases, testCase{name: "environment " + h, tool: "sbt", env: map[string]string{"HTTP_PROXY": "http://" + strings.TrimPrefix(h, "http://") + "/x@y:3128"}, want: "from HTTPS_PROXY / HTTP_PROXY"})
	}
	// The entries of the hosts that go direct which stop Leiningen, or
	// which jvmup cannot read.
	for _, e := range []string{
		"puser:pa(Zq9word@proxy.example:3128", "nuser:Zq9pa++word@h++", "nuser:Zq9pw@h(?<=x)", `nuser:Zq9(a)\1@h`,
		"http:/user:Zq9pw@host(", "//user:Zq9pw@host(", "http://user:Zq9pw@host(", "Zq9token@host(", "h(?token=Zq9secret",
		"localhost,user:Zq9pw@h(?<=x)", "user:pa(Zq9,w0rd@h", "user:pa(Zq9|w0rd@h", "user:pa,Zq9++,rd@h", "localhost|user:Zq9pw(@h",
		"user%3AZq9pw%40h(",
	} {
		for _, name := range []string{"no_proxy", "http_no_proxy"} {
			cases = append(cases, testCase{name: "Leiningen " + name + " " + e, tool: "leiningen", env: map[string]string{"http_proxy": "http://127.0.0.1:1", name: e}, want: name})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.HasPrefix(tc.name, "~/") {
				t.Skip("the Unix launchers read this file")
			}
			// net/http reads HTTP_PROXY once: a process of its own.
			if tc.env["HTTP_PROXY"] != "" && os.Getenv("JVMUP_TEST_PROXY_HOST") == "" {
				cmd := exec.Command(os.Args[0], "-test.run=^TestProxyCredentialsNotShown$/^"+strings.NewReplacer(" ", "_", "/", "$/^").Replace(regexpQuote(t.Name()[strings.Index(t.Name(), "/")+1:]))+"$", "-test.v")
				cmd.Env = append(os.Environ(), "JVMUP_TEST_PROXY_HOST=1", "HTTP_PROXY="+tc.env["HTTP_PROXY"])
				out, err := cmd.CombinedOutput()
				if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
					t.Errorf("%v\n%s", err, out)
				}
				return
			}
			home := e2eHome(t, tc.files)
			for _, k := range proxyLeakEnv {
				if k != "HTTP_PROXY" || tc.env[k] == "" {
					unsetenv(t, k)
				}
			}
			for k, v := range tc.env {
				if k == "SCALA_CLI_CONFIG" {
					v = filepath.Join(home, v)
				}
				t.Setenv(k, v)
			}
			for format, out := range checkModel(t, tc.tool, tc.client, "http://repo.example.invalid/m2") {
				// The temporary folder has the test's name.
				out = strings.ReplaceAll(out, filepath.Base(filepath.Dir(home)), "home")
				for _, secret := range []string{"Zq9", "99917171", "40417", "48879", "BEEF", "c0ffee1", "0x1F5"} {
					if strings.Contains(out, secret) {
						t.Errorf("%s shows %s:\n%s", format, secret, out)
					}
				}
				out = strings.ReplaceAll(out, `\_`, "_") // Markdown
				if format != "json" && !strings.Contains(out, tc.want) || !strings.Contains(out, "org.e2e") {
					t.Errorf("%s does not say %q:\n%s", format, tc.want, out)
				}
			}
		})
	}
}

// regexpQuote is name for -test.run, whose test names have their white
// space replaced already.
func regexpQuote(name string) string {
	var b strings.Builder
	for _, r := range name {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
