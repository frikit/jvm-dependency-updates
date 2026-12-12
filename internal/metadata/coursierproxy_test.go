package metadata

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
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
		{name: "invalid XML: nothing used", files: map[string]string{"home/.m2/settings.xml": proxy(plain) + "<broken"}, want: "", noteOf: "is not valid XML"},
		{name: "S3 scala-cli configuration", cli: cli, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "S2 scala-cli configuration wins over a proxy without user", files: map[string]string{"home/.m2/settings.xml": proxy(plain)}, cli: cli, want: "http://alice:s3cret@127.0.0.1:18081"},
		{name: "a settings.xml user keeps scala-cli's configuration out", files: map[string]string{"home/.m2/settings.xml": proxy("<proxy><protocol>http</protocol><host>a.example</host><port>1</port><username>u</username></proxy>")}, cli: cli, want: "http://u:@a.example:1"},
		{name: "scala-cli address clears nonProxyHosts", cli: `{"httpProxy": {"address": "http://p.example:3128"}}`, props: map[string]string{"http.nonProxyHosts": "*.maven.org"}, want: "http://p.example:3128"},
		{name: "scala-cli https address: port 443, no credentials", cli: `{"httpProxy": {"address": "https://p.example", "user": "value:alice", "password": "value:s3cret"}}`, want: "http://p.example:443"},
		{name: "scala-cli secrets from env and file", files: map[string]string{"pw.txt": "s3cret"}, env: map[string]string{"PROXY_USER": "alice"}, cli: `{"httpProxy": {"address": "http://p.example:1", "user": "env:PROXY_USER", "password": "file:pw.txt"}}`, want: "http://alice:s3cret@p.example:1"},
		{name: "scala-cli secret from a command", cli: `{"httpProxy": {"address": "http://p.example:1", "password": "command:echo s3cret"}}`, want: "", noteOf: "httpProxy.password comes from a command, which jvmup does not run"},
		{name: "scala-cli secret from a missing variable", cli: `{"httpProxy": {"address": "http://p.example:1", "user": "env:JVMUP_TEST_UNSET"}}`, want: "", noteOf: "httpProxy.user names an environment variable that is not set"},
		{name: "scala-cli secret without a prefix", cli: `{"httpProxy": {"address": "http://p.example:1", "password": "s3cret"}}`, want: "", noteOf: "httpProxy.password is not a scala-cli secret"},
		{name: "scala-cli configuration that is not JSON", cli: `{"httpProxy": s3cret`, want: "", noteOf: "is not valid JSON"},
		{name: "scala-cli address that is not a URL", cli: `{"httpProxy": {"address": "p.example:1"}}`, want: "", noteOf: "httpProxy.address is not a URL"},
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
			notes := coursierProxySetup(props, filepath.Join(root, "home"), root, lookup, cliFile)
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
