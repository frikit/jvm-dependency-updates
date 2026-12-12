package metadata

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// coursier's proxy setup, as Mill 1.4.1 and scala-cli 1.19.0 run it; the
// cases named M* and S* were checked with them through a logging proxy.
func TestCoursierProxySetup(t *testing.T) {
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	proxy := func(body string) string {
		return "<settings><proxies>" + body + "</proxies></settings>"
	}
	const plain = "<proxy><id>p</id><host>127.0.0.1</host><port>18080</port></proxy>"
	const user = "<host>127.0.0.1</host><port>18081</port><username>alice</username><password>s3cret</password>"
	const cli = `{"httpProxy": {"address": "http://127.0.0.1:18081", "user": "value:alice", "password": "value:s3cret"}}`
	for _, tc := range []struct {
		name   string
		files  map[string]string // under the root; ROOT in env and props is replaced by it
		env    map[string]string
		props  map[string]string
		cli    string // scala-cli configuration
		want   string // route to Maven Central
		noteOf string // a note that must be there
		err    string // the setup fails, as it stops Mill and scala-cli
	}{
		{name: "M1 settings.xml in CS_MAVEN_HOME", files: map[string]string{"m2/settings.xml": proxy(plain)}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, want: "http://127.0.0.1:18080"},
		{name: "M2 a user without protocol gets no credentials", files: map[string]string{"m2/settings.xml": proxy("<proxy>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, want: "http://127.0.0.1:18081"},
		{name: "M3 protocol http sends them", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>http</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "protocol https sends none", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>https</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, want: "http://127.0.0.1:18081"},
		{name: "protocol HTTP sends none", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>HTTP</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, want: "http://127.0.0.1:18081"},
		{name: "M4 settings.xml wins over -D", files: map[string]string{"m2/settings.xml": proxy(plain)}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, props: map[string]string{"https.proxyHost": "other.example", "https.proxyPort": "18081"}, want: "http://127.0.0.1:18080"},
		{name: "M7 -Dhttps.proxyUser alone sends none", env: map[string]string{"CS_MAVEN_HOME": "ROOT/none"}, props: map[string]string{"https.proxyHost": "127.0.0.1", "https.proxyPort": "18081", "https.proxyUser": "alice", "https.proxyPassword": "s3cret"}, want: "http://127.0.0.1:18081"},
		{name: "M6 -Dhttp.proxyUser for the same host and port", env: map[string]string{"CS_MAVEN_HOME": "ROOT/none"}, props: map[string]string{"https.proxyHost": "127.0.0.1", "https.proxyPort": "18081", "http.proxyHost": "127.0.0.1", "http.proxyPort": "18081", "http.proxyUser": "alice", "http.proxyPassword": "s3cret"}, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "-Dhttp.proxyUser for another port", env: map[string]string{"CS_MAVEN_HOME": "ROOT/none"}, props: map[string]string{"https.proxyHost": "127.0.0.1", "https.proxyPort": "18081", "http.proxyHost": "127.0.0.1", "http.proxyUser": "alice"}, want: "http://127.0.0.1:18081"},
		{name: "-Dhttp.proxyUser through the legacy proxyHost", env: map[string]string{"CS_MAVEN_HOME": "ROOT/none"}, props: map[string]string{"proxyHost": "127.0.0.1", "proxyPort": "18081", "http.proxyHost": "127.0.0.1", "http.proxyPort": "18081", "http.proxyUser": "alice", "http.proxyPassword": "s3cret"}, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "M8 CS_MAVEN_HOME without settings.xml: MAVEN_HOME is not read", files: map[string]string{"m2/settings.xml": proxy(plain)}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/none", "MAVEN_HOME": "ROOT/m2"}, want: ""},
		{name: "MAVEN_HOME/settings.xml", files: map[string]string{"m2/settings.xml": proxy(plain), "m2/conf/settings.xml": proxy("<proxy><host>conf.example</host></proxy>")}, env: map[string]string{"MAVEN_HOME": "ROOT/m2"}, want: "http://127.0.0.1:18080"},
		{name: "-Dcs.maven.home", files: map[string]string{"m2/settings.xml": proxy(plain)}, props: map[string]string{"cs.maven.home": "ROOT/m2", "maven.home": "ROOT/none"}, want: "http://127.0.0.1:18080"},
		{name: "-Dmaven.home", files: map[string]string{"m2/settings.xml": proxy(plain)}, props: map[string]string{"maven.home": "ROOT/m2"}, want: "http://127.0.0.1:18080"},
		{name: "a relative directory is the project's", files: map[string]string{"m2/settings.xml": proxy(plain)}, env: map[string]string{"CS_MAVEN_HOME": "m2"}, want: "http://127.0.0.1:18080"},
		{name: "~/.m2 by default", files: map[string]string{"home/.m2/settings.xml": proxy(plain)}, want: "http://127.0.0.1:18080"},
		{name: "the last active proxy wins and keeps the earlier user", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><protocol>http</protocol><host>a.example</host><port>1</port><username>alice</username><password>s3cret</password></proxy><proxy><host>b.example</host><port>2</port></proxy>")}, want: "http://b.example:2"},
		{name: "the kept user goes to the last proxy with protocol http", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><host>a.example</host><port>1</port><username>alice</username><password>s3cret</password></proxy><proxy><protocol>http</protocol><host>b.example</host><port>2</port></proxy>")}, want: "http://alice:s3cret@b.example:2"},
		{name: "inactive and host-less proxies are skipped", files: map[string]string{"home/.m2/settings.xml": proxy(plain + "<proxy><active>false</active><host>off.example</host></proxy><proxy><active>true </active><host>space.example</host></proxy><proxy><port>9</port></proxy>")}, want: "http://127.0.0.1:18080"},
		{name: "active TRUE", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><active>TRUE</active><host>on.example</host></proxy>")}, want: "http://on.example:443"},
		{name: "nonProxyHosts", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><host>p.example</host><nonProxyHosts>*.maven.org</nonProxyHosts></proxy>")}, want: ""},
		{name: "values are not trimmed: a spaced port is the default", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><host>p.example</host><port> 3128</port></proxy>")}, want: "http://p.example:443"},
		{name: "entities and CDATA", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><host>p&#46;example</host><port><![CDATA[3128]]></port></proxy>")}, want: "http://p.example:3128"},
		{name: "ISO-8859-1", files: map[string]string{"home/.m2/settings.xml": "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?>\n<!-- \xe9 -->" + proxy(plain)}, want: "http://127.0.0.1:18080"},
		{name: "prefixed names are not read", files: map[string]string{"home/.m2/settings.xml": `<s:settings xmlns:s="urn:x"><s:proxies><s:proxy><s:host>p.example</s:host></s:proxy></s:proxies></s:settings>`}, want: ""},
		{name: "a UTF-8 byte order mark", files: map[string]string{"home/.m2/settings.xml": "\ufeff" + proxy(plain)}, want: "http://127.0.0.1:18080"},
		{name: "an encoding jvmup does not read is skipped", files: map[string]string{"home/.m2/settings.xml": "<?xml version=\"1.0\" encoding=\"windows-1252\"?>" + proxy(plain)}, want: "", noteOf: "is in an encoding jvmup does not read"},
		{name: "UTF-16 is skipped", files: map[string]string{"home/.m2/settings.xml": "\xff\xfe<\x00"}, want: "", noteOf: "is in an encoding jvmup does not read"},
		{name: "an empty file stops the tool", files: map[string]string{"home/.m2/settings.xml": ""}, err: "is not valid XML"},
		{name: "an unclosed element stops the tool", files: map[string]string{"home/.m2/settings.xml": "<settings><proxies><proxy><host>p</host>"}, err: "is not valid XML"},
		{name: "a mismatched end tag stops the tool", files: map[string]string{"home/.m2/settings.xml": "<settings><proxies></proxy></settings>"}, err: "is not valid XML"},
		{name: "text before the root stops the tool", files: map[string]string{"home/.m2/settings.xml": "x" + proxy(plain)}, err: "is not valid XML"},
		{name: "two roots stop the tool", files: map[string]string{"home/.m2/settings.xml": proxy(plain) + "<settings/>"}, err: "is not valid XML"},
		{name: "B1 invalid XML stops the tool", files: map[string]string{"home/.m2/settings.xml": proxy(plain) + "<broken s3cret"}, err: "settings.xml, which coursier's proxy setup reads, is not valid XML or cannot be read"},
		{name: "S3 scala-cli configuration", cli: cli, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "S2 scala-cli configuration wins over a proxy without user", files: map[string]string{"home/.m2/settings.xml": proxy(plain)}, cli: cli, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "a settings.xml user keeps scala-cli's configuration out", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><protocol>http</protocol><host>a.example</host><port>1</port><username>u</username></proxy>")}, cli: cli, want: "http://u:@a.example:1"},
		{name: "scala-cli address clears nonProxyHosts", cli: `{"httpProxy": {"address": "http://p.example:3128"}}`, props: map[string]string{"http.nonProxyHosts": "*.maven.org"}, want: "http://p.example:3128"},
		{name: "scala-cli https address: port 443, no credentials", cli: `{"httpProxy": {"address": "https://p.example", "user": "value:alice", "password": "value:s3cret"}}`, want: "http://p.example:443"},
		{name: "scala-cli secrets from env and file", files: map[string]string{"pw.txt": "s3cret"}, env: map[string]string{"PROXY_USER": "alice"}, cli: `{"httpProxy": {"address": "http://p.example:1", "user": "env:PROXY_USER", "password": "file:pw.txt"}}`, want: "http://alice:s3cret@p.example:1"},
		{name: "scala-cli secret from a command", cli: `{"httpProxy": {"address": "http://p.example:1", "password": "command:echo s3cret"}}`, want: "", noteOf: "httpProxy.password comes from a command, which jvmup does not run"},
		// coursier's proxySetup throws on these, and Mill and scala-cli
		// stop (B2, B3 checked with both).
		{name: "scala-cli secret from a missing variable", cli: `{"httpProxy": {"address": "http://p.example:1", "user": "env:JVMUP_TEST_UNSET"}}`, err: "httpProxy.user names an environment variable that is not set"},
		{name: "scala-cli secret from a missing file", cli: `{"httpProxy": {"address": "http://p.example:1", "password": "file:none.txt"}}`, err: "httpProxy.password names a file that cannot be read"},
		{name: "scala-cli secret without a prefix", cli: `{"httpProxy": {"address": "http://p.example:1", "password": "s3cret"}}`, err: "httpProxy.password is not a scala-cli secret"},
		{name: "scala-cli secret without a prefix, without an address", cli: `{"httpProxy": {"user": "alice"}}`, err: "httpProxy.user is not a scala-cli secret"},
		{name: "a missing variable without an address is not read", cli: `{"httpProxy": {"user": "env:JVMUP_TEST_UNSET"}}`, want: ""},
		{name: "B2 scala-cli configuration that is not JSON", cli: `{"httpProxy": s3cret`, err: "config.json, which coursier's proxy setup reads: it is not valid JSON"},
		{name: "scala-cli address that is not a URL", cli: `{"httpProxy": {"address": "p.example:1"}}`, err: "httpProxy.address is not a URL with a host, and a scheme or a port"},
		{name: "scala-cli address without a scheme or a port", cli: `{"httpProxy": {"address": "//p.example"}}`, err: "httpProxy.address is not a URL with a host, and a scheme or a port"},
		{name: "scala-cli address without a scheme: protocol https, no credentials", cli: `{"httpProxy": {"address": "//p.example:1", "user": "value:alice"}}`, want: "http://p.example:1"},
		// The JDK refuses Basic proxy authentication on CONNECT when
		// jdk.http.auth.tunneling.disabledSchemes names it; coursier
		// removes Basic only when the property is not set (T1 to T4
		// checked with Mill 1.4.1).
		{name: "T2 -Djdk.http.auth.tunneling.disabledSchemes=Basic: no credentials", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>http</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, props: map[string]string{"jdk.http.auth.tunneling.disabledSchemes": "Basic"}, want: "http://127.0.0.1:18081"},
		{name: "T4 an empty disabledSchemes sends them", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>http</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, props: map[string]string{"jdk.http.auth.tunneling.disabledSchemes": ""}, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "disabledSchemes without Basic sends them", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>http</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, props: map[string]string{"jdk.http.auth.tunneling.disabledSchemes": "Digest,NTLM"}, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "disabledSchemes: case and spaces around commas ignored", env: map[string]string{"CS_MAVEN_HOME": "ROOT/none"}, props: map[string]string{"https.proxyHost": "127.0.0.1", "https.proxyPort": "18081", "http.proxyHost": "127.0.0.1", "http.proxyPort": "18081", "http.proxyUser": "alice", "http.proxyPassword": "s3cret", "jdk.http.auth.tunneling.disabledSchemes": "Digest , BASIC"}, want: "http://127.0.0.1:18081"},
		{name: "disabledSchemes: a leading space is kept, as in the JDK", env: map[string]string{"CS_MAVEN_HOME": "ROOT/none"}, props: map[string]string{"https.proxyHost": "127.0.0.1", "https.proxyPort": "18081", "http.proxyHost": "127.0.0.1", "http.proxyPort": "18081", "http.proxyUser": "alice", "http.proxyPassword": "s3cret", "jdk.http.auth.tunneling.disabledSchemes": " Basic"}, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "proxying.disabledSchemes does not touch tunnels", files: map[string]string{"m2/settings.xml": proxy("<proxy><protocol>http</protocol>" + user + "</proxy>")}, env: map[string]string{"CS_MAVEN_HOME": "ROOT/m2"}, props: map[string]string{"jdk.http.auth.proxying.disabledSchemes": "Basic"}, want: "http://alice:s3cret@127.0.0.1:18081"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fix := func(v string) string { return strings.ReplaceAll(v, "ROOT", root) }
			files := map[string]string{}
			for k, v := range tc.files {
				files[k] = v
			}
			cliFile := ""
			if tc.cli != "" {
				files["cli/config.json"] = tc.cli
				cliFile = filepath.Join(root, "cli", "config.json")
			}
			writeFiles(t, root, files)
			props := map[string]jvmProperty{}
			for k, v := range tc.props {
				props[k] = jvmProperty{fix(v), "X"}
			}
			lookup := func(k string) (string, bool) {
				v, ok := tc.env[k]
				return fix(v), ok
			}
			notes, err := coursierProxySetup(props, filepath.Join(root, "home"), root, lookup, cliFile)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), fix(tc.err)) || strings.Contains(err.Error(), "s3cret") {
					t.Errorf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s := settings{proxies: jvmProxies(props, "mill")}
			got := ""
			if r, err := s.route(central); err != nil {
				got = "error: " + err.Error()
			} else if r.http != nil {
				got = r.http.proxy.String()
			}
			if got != tc.want {
				t.Errorf("route %q, want %q (notes %q)", got, tc.want, notes)
			}
			joined := strings.Join(notes, "\n")
			if tc.noteOf != "" && !strings.Contains(joined, tc.noteOf) {
				t.Errorf("notes %q, want %q", notes, tc.noteOf)
			}
			if strings.Contains(joined, "s3cret") || strings.Contains(s.proxyHint(central), "s3cret") {
				t.Errorf("secret in notes %q or hint", notes)
			}
		})
	}
}

// readSettings applies coursier's proxy setup for Mill 1.1 and later and
// scala-cli only; sbt never calls it (sbt 1.13.2 with CS_MAVEN_HOME used no
// proxy), and the environment's proxy wins.
func TestCoursierProxySetupTools(t *testing.T) {
	clearProxyEnv(t)
	home, dir, m2 := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, m2, map[string]string{"settings.xml": "<settings><proxies><proxy><id>corp</id><host>127.0.0.1</host><port>18080</port><password>pw-secret</password></proxy></proxies></settings>"})
	t.Setenv("CS_MAVEN_HOME", m2)
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(dir, "missing.json"))
	u, _ := url.Parse("https://repo1.maven.org/maven2/x")
	for _, tc := range []struct{ tool, version, want string }{
		{"mill", "", " (through proxy 127.0.0.1:18080 from -Dhttps.proxyHost (coursier, from proxy corp in " + filepath.Join(m2, "settings.xml") + "))"},
		{"mill", "1.1.0", " (through proxy 127.0.0.1:18080 from -Dhttps.proxyHost (coursier, from proxy corp in " + filepath.Join(m2, "settings.xml") + "))"},
		{"mill", "1.0.6", ""},
		{"scala-cli", "", " (through proxy 127.0.0.1:18080 from -Dhttps.proxyHost (coursier, from proxy corp in " + filepath.Join(m2, "settings.xml") + "))"},
		{"sbt", "1.13.2", ""},
		{"bleep", "", ""},
	} {
		s, err := readSettings(Options{HomeDir: home, Tool: tc.tool, ToolVersion: tc.version, ProjectDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.proxyHint(u); got != tc.want {
			t.Errorf("%s: hint %q, want %q", tc.tool, got, tc.want)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://env.example:3128")
	if s, _ := readSettings(Options{HomeDir: home, Tool: "mill", ProjectDir: dir}); len(s.proxies) != 0 {
		t.Errorf("environment proxy set: %v", s.proxies)
	}
}

// unsetEnv removes variables for the test, restoring them after it.
func unsetEnv(t *testing.T, names ...string) {
	for _, n := range names {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

// rules_jvm_external's private/proxy.bzl (6.x and 7.x), parsed its own way.
func TestBazelProxyProperties(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"https_proxy with credentials", map[string]string{"https_proxy": "http://alice:s3cret@p.example:3128"},
			"https.proxyHost=p.example https.proxyPassword=s3cret https.proxyPort=3128 https.proxyProtocol=https https.proxyUser=alice"},
		{"http_proxy serves http only", map[string]string{"HTTP_PROXY": "http://p.example:3128/"},
			"http.proxyHost=p.example http.proxyPort=3128 http.proxyProtocol=http"},
		{"no port: the path stays in the host", map[string]string{"http_proxy": "http://p.example/"},
			"http.proxyHost=p.example/ http.proxyProtocol=http"},
		{"no scheme", map[string]string{"http_proxy": "p.example:8080"},
			"http.proxyHost=p.example http.proxyPort=8080 http.proxyProtocol=http"},
		{"a user without a password is also the password", map[string]string{"http_proxy": "http://alice@p.example:1"},
			"http.proxyHost=p.example http.proxyPassword=alice http.proxyPort=1 http.proxyProtocol=http http.proxyUser=alice"},
		{"@ and : in the password", map[string]string{"http_proxy": "http://alice:a:b@c@p.example:1"},
			"http.proxyHost=p.example http.proxyPassword=a:b@c http.proxyPort=1 http.proxyProtocol=http http.proxyUser=alice"},
		{"the lower-case variable wins, even empty", map[string]string{"https_proxy": "", "HTTPS_PROXY": "http://p.example:1"}, ""},
		{"no_proxy", map[string]string{"no_proxy": ".corp.example,localhost,.x"},
			"http.nonProxyHosts=*.corp.example|localhost|*.x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			props := map[string]jvmProperty{}
			bazelProxyProperties(props, func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok })
			var got []string
			for k, v := range props {
				got = append(got, k+"="+v.value)
			}
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Which tools run coursier's proxy setup, with which environment and JVM
// options, and how a file it cannot read stops them.
func TestProxySetupPerTool(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY", "no_proxy", "NO_PROXY", "CS_MAVEN_HOME", "MAVEN_HOME",
		"SCALA_CLI_CONFIG", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "COURSIER_OPTS", "XDG_DATA_HOME", "LOCALAPPDATA")
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	plain, _ := url.Parse("http://repo.example.com/x")
	settingsXML := func(host string) string {
		return "<settings><proxies><proxy><id>corp</id><host>" + host + "</host><port>3128</port></proxy></proxies></settings>"
	}
	for _, tc := range []struct {
		name  string
		tool  string
		env   map[string]string
		home  map[string]string // files in the home directory
		other map[string]string // files in another directory, OTHER in env and props
		props model.JVMProperties
		u     *url.URL
		want  string
	}{
		{name: "Bazel: https_proxy, whose credentials coursier never sends", tool: "bazel", env: map[string]string{"https_proxy": "http://alice:s3cret@127.0.0.1:3128"}, u: central,
			want: "http://127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "Bazel: http_proxy credentials for an http repository", tool: "bazel", env: map[string]string{"http_proxy": "http://alice:s3cret@127.0.0.1:3128"}, u: plain,
			want: "http://alice:s3cret@127.0.0.1:3128 from -Dhttp.proxyHost (http_proxy, through rules_jvm_external)"},
		// B1 to B6 checked with coursier.jar 2.1.24 run as coursier.bzl runs
		// it, through a logging proxy.
		{name: "Bazel B2: http_proxy credentials go to the same proxy for https", tool: "bazel", env: map[string]string{"http_proxy": "http://alice:s3cret@127.0.0.1:3128", "https_proxy": "http://alice:s3cret@127.0.0.1:3128"}, u: central,
			want: "http://alice:s3cret@127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "Bazel B6: Basic disabled for tunnels", tool: "bazel", env: map[string]string{"http_proxy": "http://alice:s3cret@127.0.0.1:3128", "https_proxy": "http://alice:s3cret@127.0.0.1:3128", "JDK_JAVA_OPTIONS": "-Djdk.http.auth.tunneling.disabledSchemes=Basic"}, u: central,
			want: "http://127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "Bazel B5: JDK_JAVA_OPTIONS", tool: "bazel", env: map[string]string{"JDK_JAVA_OPTIONS": "-Dhttps.proxyHost=127.0.0.1 -Dhttps.proxyPort=3128"}, u: central,
			want: "http://127.0.0.1:3128 from -Dhttps.proxyHost (JDK_JAVA_OPTIONS)"},
		{name: "Bazel: http_proxy does not serve https", tool: "bazel", env: map[string]string{"HTTP_PROXY": "http://127.0.0.1:3128"}, u: central, want: ""},
		{name: "Bazel: no_proxy", tool: "bazel", env: map[string]string{"https_proxy": "http://127.0.0.1:3128", "no_proxy": ".maven.org"}, u: central, want: ""},
		{name: "Bazel: https_proxy after COURSIER_OPTS", tool: "bazel", env: map[string]string{"https_proxy": "http://127.0.0.1:3128", "COURSIER_OPTS": "-Dhttps.proxyHost=other.example -Dhttps.proxyPort=1"}, u: central,
			want: "http://127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "Bazel: COURSIER_OPTS", tool: "bazel", env: map[string]string{"COURSIER_OPTS": "-Dhttps.proxyHost=o.example -Dhttps.proxyPort=1"}, u: central,
			want: "http://o.example:1 from -Dhttps.proxyHost (COURSIER_OPTS)"},
		{name: "Bazel: settings.xml wins over https_proxy", tool: "bazel", env: map[string]string{"https_proxy": "http://127.0.0.1:3128", "CS_MAVEN_HOME": "OTHER"}, other: map[string]string{"settings.xml": settingsXML("s.example")}, u: central,
			want: "http://s.example:3128 from -Dhttps.proxyHost (coursier, from proxy corp in OTHER/settings.xml)"},
		{name: "Pants: no environment, the home's settings.xml", tool: "pants", env: map[string]string{"CS_MAVEN_HOME": "OTHER", "JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example"}, other: map[string]string{"settings.xml": settingsXML("o.example")}, home: map[string]string{".m2/settings.xml": settingsXML("h.example")}, u: central,
			want: "http://h.example:3128 from -Dhttps.proxyHost (coursier, from proxy corp in HOME/.m2/settings.xml)"},
		{name: "Pants: [coursier].jvm_options", tool: "pants", props: model.JVMProperties{"cs.maven.home": "OTHER"}, other: map[string]string{"settings.xml": settingsXML("o.example")}, home: map[string]string{".m2/settings.xml": settingsXML("h.example")}, u: central,
			want: "http://o.example:3128 from -Dhttps.proxyHost (coursier, from proxy corp in OTHER/settings.xml)"},
		{name: "Pants: a proxy in [coursier].jvm_options", tool: "pants", props: model.JVMProperties{"https.proxyHost": "j.example"}, u: central,
			want: "http://j.example:443 from -Dhttps.proxyHost ([coursier].jvm_options in pants.toml)"},
		{name: "bleep: no setup, no JAVA_TOOL_OPTIONS", tool: "bleep", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example"}, home: map[string]string{".m2/settings.xml": settingsXML("h.example")}, u: central, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, other, dir := t.TempDir(), t.TempDir(), t.TempDir()
			writeFiles(t, home, tc.home)
			writeFiles(t, other, tc.other)
			fix := func(v string) string {
				return strings.NewReplacer("HOME/.m2/settings.xml", filepath.Join(home, ".m2", "settings.xml"), "OTHER/", other+string(filepath.Separator), "OTHER", other, "HOME/", home+string(filepath.Separator)).Replace(v)
			}
			for k, v := range tc.env {
				t.Setenv(k, fix(v))
			}
			var build *model.BuildConfig
			if tc.props != nil {
				build = &model.BuildConfig{ProxyProperties: model.JVMProperties{}}
				for k, v := range tc.props {
					build.ProxyProperties[k] = fix(v)
				}
			}
			s, err := readSettings(Options{HomeDir: home, Tool: tc.tool, ProjectDir: dir, Build: build})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if r, err := s.route(tc.u); err != nil {
				got = "error: " + err.Error()
			} else if r.http != nil {
				got = r.http.proxy.String() + " from " + r.http.source
			}
			if want := fix(tc.want); got != want {
				t.Errorf("route %q, want %q", got, want)
			}
			if strings.Contains(s.proxyHint(tc.u), "s3cret") {
				t.Error("password in the hint")
			}
		})
	}
}

// A settings.xml or scala-cli configuration coursier's proxy setup cannot
// read stops Mill and scala-cli when they start (checked with Mill 1.4.1
// and scala-cli 1.19.0), also with HTTPS_PROXY set; jvmup fails its lookups
// the same way, naming the file, as it does for a Maven settings file it
// cannot read.
func TestProxySetupFailure(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CS_MAVEN_HOME", "MAVEN_HOME", "SCALA_CLI_CONFIG", "JAVA_TOOL_OPTIONS")
	home, dir, m2 := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, m2, map[string]string{"settings.xml": "<settings><proxies><proxy><password>s3cret</password>"})
	writeFiles(t, dir, map[string]string{"config.json": `{"httpProxy": {"address": "http://p.example:1", "password": "s3cret"`})
	file := filepath.Join(m2, "settings.xml")
	for _, tc := range []struct {
		name, tool, version string
		env                 map[string]string
		want                string
	}{
		{"Mill", "mill", "1.4.1", map[string]string{"CS_MAVEN_HOME": m2}, "Mill stops when it starts: " + file + ", which coursier's proxy setup reads, is not valid XML or cannot be read"},
		{"Mill with HTTPS_PROXY", "mill", "", map[string]string{"CS_MAVEN_HOME": m2, "HTTPS_PROXY": "http://env.example:1"}, "Mill stops when it starts: " + file},
		{"scala-cli configuration", "scala-cli", "", map[string]string{"SCALA_CLI_CONFIG": filepath.Join(dir, "config.json")}, "scala-cli stops when it starts: scala-cli configuration " + filepath.Join(dir, "config.json") + ", which coursier's proxy setup reads: it is not valid JSON"},
		{"Mill 1.0 does not read it", "mill", "1.0.6", map[string]string{"CS_MAVEN_HOME": m2}, ""},
		{"sbt does not read it", "sbt", "1.13.2", map[string]string{"CS_MAVEN_HOME": m2}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			c := NewClient(Options{HomeDir: home, Tool: tc.tool, ToolVersion: tc.version, ProjectDir: dir})
			_, err := c.Versions(context.Background(), model.Repository{ID: "r", URL: "http://127.0.0.1:1/m2"}, "g", "a")
			if tc.want == "" {
				if err != nil && strings.Contains(err.Error(), "stops when it starts") {
					t.Errorf("error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "cannot read repository settings: "+tc.want) || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// A 407 through a proxy whose credentials the JDK withholds says why (T2,
// checked with Mill 1.4.1: no Proxy-Authorization on CONNECT).
func TestTunnellingHint(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CS_MAVEN_HOME", "MAVEN_HOME", "SCALA_CLI_CONFIG", "JAVA_TOOL_OPTIONS", "JAVA_OPTS")
	home, dir := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><proxies><proxy><id>corp</id><protocol>http</protocol><host>127.0.0.1</host><port>3128</port><username>alice</username><password>s3cret</password></proxy></proxies></settings>"})
	writeFiles(t, dir, map[string]string{".mill-jvm-opts": "-Djdk.http.auth.tunneling.disabledSchemes=Basic\n"})
	s, err := readSettings(Options{HomeDir: home, Tool: "mill", ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	want := " (through proxy 127.0.0.1:3128 from -Dhttps.proxyHost (coursier, from proxy corp in " + filepath.Join(home, ".m2", "settings.xml") + "); its credentials are not sent, as -Djdk.http.auth.tunneling.disabledSchemes (.mill-jvm-opts) disables Basic authentication)"
	if got := s.proxyHint(central); got != want {
		t.Errorf("hint %q, want %q", got, want)
	}
	plain, _ := url.Parse("http://repo.example.com/x")
	if r, _ := s.route(plain); r.http == nil || r.http.proxy.User == nil {
		t.Errorf("an http repository gets no credentials: %v", r.http)
	}
	// The native scala-cli 1.19.0 sends them anyway (S2 and S3, checked
	// through a logging proxy).
	writeFiles(t, dir, map[string]string{".scala-jvmopts": "-Djdk.http.auth.tunneling.disabledSchemes=Basic\n"})
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(dir, "none.json"))
	s, err = readSettings(Options{HomeDir: home, Tool: "scala-cli", ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.route(central); r.http == nil || r.http.proxy.User == nil {
		t.Errorf("scala-cli sends no credentials: %v", r.http)
	}
}
