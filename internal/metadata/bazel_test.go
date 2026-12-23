package metadata

import (
	"cmp"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// rjeProxyGolden is what Bazel 9.3.3 printed for get_java_proxy_args of
// rules_jvm_external's private/proxy.bzl at each version where it changed
// (2.9, 3.1, 4.1, 4.2, 4.3, 5.0, and 7.3 for the latest), for one
// variable at a time.
var rjeProxyGolden = []struct{ rje, name, value, want string }{
	{"2.9", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128"},
	{"2.9", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyUser=user"},
	{"2.9", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128/ http.proxyUser=user"},
	{"2.9", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128/path http.proxyUser=us"},
	{"2.9", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path"},
	{"2.9", "http_proxy", "http://[::1]:3128", "http.proxyHost=["},
	{"2.9", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyUser=u"},
	{"3.1", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128"},
	{"3.1", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyUser=user"},
	{"3.1", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128 http.proxyUser=user"},
	{"3.1", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128 http.proxyUser=us"},
	{"3.1", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path"},
	{"3.1", "http_proxy", "http://[::1]:3128", "http.proxyHost=["},
	{"3.1", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyUser=u"},
	{"4.1", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128"},
	{"4.1", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyUser=user"},
	{"4.1", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128 http.proxyUser=user"},
	{"4.1", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128 http.proxyUser=us"},
	{"4.1", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path"},
	{"4.1", "http_proxy", "http://[::1]:3128", "http.proxyHost=["},
	{"4.1", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyUser=u"},
	{"4.2", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128"},
	{"4.2", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyUser=user"},
	{"4.2", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128 http.proxyUser=user"},
	{"4.2", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128 http.proxyUser=us"},
	{"4.2", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path"},
	{"4.2", "http_proxy", "http://[::1]:3128", "http.proxyHost=["},
	{"4.2", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyUser=u"},
	{"4.3", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128"},
	{"4.3", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyUser=user"},
	{"4.3", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128 http.proxyUser=user"},
	{"4.3", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128 http.proxyUser=us"},
	{"4.3", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path"},
	{"4.3", "http_proxy", "http://[::1]:3128", "http.proxyHost=["},
	{"4.3", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyUser=u"},
	{"5.0", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128 http.proxyProtocol=http"},
	{"5.0", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyProtocol=http http.proxyUser=user"},
	{"5.0", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128 http.proxyProtocol=http http.proxyUser=user"},
	{"5.0", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128 http.proxyProtocol=http http.proxyUser=us"},
	{"5.0", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path http.proxyProtocol=http"},
	{"5.0", "http_proxy", "http://[::1]:3128", "http.proxyHost=[ http.proxyProtocol=http"},
	{"5.0", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyProtocol=http http.proxyUser=u"},
	{"7.3", "http_proxy", "http://proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128 http.proxyProtocol=http"},
	{"7.3", "http_proxy", "http://user:pass@proxy.example:3128", "http.proxyHost=proxy.example http.proxyPassword=pass http.proxyPort=3128 http.proxyProtocol=http http.proxyUser=user"},
	{"7.3", "http_proxy", "http://user@proxy.example:3128/", "http.proxyHost=proxy.example http.proxyPassword=user http.proxyPort=3128 http.proxyProtocol=http http.proxyUser=user"},
	{"7.3", "http_proxy", "http://us:er:pa@ss@proxy.example:3128/path", "http.proxyHost=proxy.example http.proxyPassword=er:pa@ss http.proxyPort=3128 http.proxyProtocol=http http.proxyUser=us"},
	{"7.3", "http_proxy", "http://proxy.example/path", "http.proxyHost=proxy.example/path http.proxyProtocol=http"},
	{"7.3", "http_proxy", "http://[::1]:3128", "http.proxyHost=[ http.proxyProtocol=http"},
	{"7.3", "http_proxy", "https://u:p@proxy.example", "http.proxyHost=proxy.example http.proxyPassword=p http.proxyProtocol=http http.proxyUser=u"},
	{"2.9", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128"},
	{"2.9", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyUser=user"},
	{"3.1", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128"},
	{"3.1", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyUser=user"},
	{"4.1", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128"},
	{"4.1", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyUser=user"},
	{"4.2", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128"},
	{"4.2", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyUser=user"},
	{"4.3", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128"},
	{"4.3", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyUser=user"},
	{"5.0", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128 https.proxyProtocol=https"},
	{"5.0", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyProtocol=https https.proxyUser=user"},
	{"7.3", "https_proxy", "http://proxy.example:3128", "https.proxyHost=proxy.example https.proxyPort=3128 https.proxyProtocol=https"},
	{"7.3", "https_proxy", "http://user:pass@proxy.example:3128", "https.proxyHost=proxy.example https.proxyPassword=pass https.proxyPort=3128 https.proxyProtocol=https https.proxyUser=user"},
	{"2.9", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts=localhost|*.example.com|foo.example"},
	{"2.9", "no_proxy", ".a.example,b", "http.nonProxyHosts=.a.example|b"},
	{"2.9", "no_proxy", "", ""},
	{"3.1", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts=localhost|*.example.com|foo.example"},
	{"3.1", "no_proxy", ".a.example,b", "http.nonProxyHosts=.a.example|b"},
	{"3.1", "no_proxy", "", ""},
	{"4.1", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts=localhost|*.example.com|foo.example"},
	{"4.1", "no_proxy", ".a.example,b", "http.nonProxyHosts=.a.example|b"},
	{"4.1", "no_proxy", "", ""},
	{"4.2", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts='localhost|*.example.com|foo.example'"},
	{"4.2", "no_proxy", ".a.example,b", "http.nonProxyHosts='.a.example|b'"},
	{"4.2", "no_proxy", "", ""},
	{"4.3", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts='localhost|*.example.com|foo.example'"},
	{"4.3", "no_proxy", ".a.example,b", "http.nonProxyHosts='*.a.example|b'"},
	{"4.3", "no_proxy", "", ""},
	{"5.0", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts=localhost|*.example.com|foo.example"},
	{"5.0", "no_proxy", ".a.example,b", "http.nonProxyHosts=*.a.example|b"},
	{"5.0", "no_proxy", "", ""},
	{"7.3", "no_proxy", "localhost,.example.com,foo.example", "http.nonProxyHosts=localhost|*.example.com|foo.example"},
	{"7.3", "no_proxy", ".a.example,b", "http.nonProxyHosts=*.a.example|b"},
	{"7.3", "no_proxy", "", ""},
	{"4.1", "http_proxy", "proxy.example:3128", "http.proxyHost=proxy.example http.proxyPort=3128"},
}

func TestRJEProxyProperties(t *testing.T) {
	render := func(props map[string]jvmProperty) string {
		var got []string
		for k, v := range props {
			got = append(got, k+"="+v.value)
		}
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	for _, tc := range rjeProxyGolden {
		props := map[string]jvmProperty{}
		env := map[string]string{tc.name: tc.value}
		if err := rjeProxyProperties(props, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, tc.rje); err != nil {
			t.Errorf("%s %s=%q: %v", tc.rje, tc.name, tc.value, err)
			continue
		}
		if got := render(props); got != tc.want {
			t.Errorf("%s %s=%q: got %q, want %q", tc.rje, tc.name, tc.value, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name, rje string
		env       map[string]string
		want, err string
	}{
		// Bazel 9.3.3: "index out of range" in 2.9 and 3.1.
		{"no scheme stops 3.1", "3.1", map[string]string{"https_proxy": "p.example:1"}, "", "rules_jvm_external 3.1 stops: https_proxy has no scheme"},
		{"no scheme stops 2.9", "2.9", map[string]string{"HTTP_PROXY": "p.example:1"}, "", "HTTP_PROXY has no scheme"},
		{"no scheme is fine in 5.0", "5.0", map[string]string{"https_proxy": "p.example:1"}, "https.proxyHost=p.example https.proxyPort=1 https.proxyProtocol=https", ""},
		// Before 2.9, coursier.bzl: host and port only, split at the first
		// ":"; an empty no_proxy is passed on (source).
		{"2.8 host and port", "2.8", map[string]string{"http_proxy": "http://u:p@p.example:3128/"}, "http.proxyHost=u http.proxyPort=p@p.example:3128/", ""},
		{"2.8 no port", "2.8", map[string]string{"http_proxy": "http://p.example"}, "", "has no port"},
		{"2.8 empty no_proxy", "2.8", map[string]string{"no_proxy": "", "NO_PROXY": "x"}, "http.nonProxyHosts=", ""},
		{"empty no_proxy in 5.0", "5.0", map[string]string{"no_proxy": "", "NO_PROXY": "x"}, "", ""},
		{"lower-case wins, even empty", "", map[string]string{"https_proxy": "", "HTTPS_PROXY": "http://p.example:1"}, "", ""},
		{"upper-case when lower-case is not set", "", map[string]string{"HTTPS_PROXY": "http://p.example:1"}, "https.proxyHost=p.example https.proxyPort=1 https.proxyProtocol=https", ""},
		{"unknown version is the latest", "", map[string]string{"no_proxy": ".a.example,b"}, "http.nonProxyHosts=*.a.example|b", ""},
		{"4.5 quotes", "4.5", map[string]string{"no_proxy": ".a.example"}, "http.nonProxyHosts='*.a.example'", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			props := map[string]jvmProperty{}
			err := rjeProxyProperties(props, func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok }, tc.rje)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := render(props); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBazelrcRepoEnv(t *testing.T) {
	ws, home := t.TempDir(), t.TempDir()
	client := map[string]string{"FOO": "client", "BAR": "clientbar", "PATH": "/bin"}
	lookup := func(k string) (string, bool) { v, ok := client[k]; return v, ok }
	for _, tc := range []struct {
		name      string
		workspace string
		home      string
		other     map[string]string
		major     int
		want      map[string]string // "" value: unset
	}{
		// Checked with Bazel 9.3.3 unless noted.
		{name: "build after common, across files", workspace: "build --repo_env=FOO=build1\ncommon --repo_env=FOO=common_later\n",
			home: "common --repo_env=FOO=homecommon\n", want: map[string]string{"FOO": "build1"}},
		{name: "always before common", workspace: "common --repo_env=FOO=common1\nalways --repo_env=FOO=always2\n",
			want: map[string]string{"FOO": "common1"}},
		{name: "home rc after workspace rc", workspace: "build --repo_env=FOO=ws\n", home: "build --repo_env=FOO=home\n",
			want: map[string]string{"FOO": "home"}},
		{name: "other commands and unused configs", workspace: "fetch --repo_env=FOO=fetch\nbuild:ci --repo_env=FOO=ci\ntest --repo_env=BAR=t\n",
			want: map[string]string{"FOO": "client", "BAR": "clientbar"}},
		{name: "--config in an rc file", workspace: "build --config=jdk\nbuild:jdk --repo_env=FOO=cfg\ncommon:jdk --repo_env=BAR=c\n",
			want: map[string]string{"FOO": "cfg", "BAR": "c"}},
		{name: "inherit and unset", workspace: "build --repo_env=QUX=1\nbuild --repo_env=QUX\nbuild --repo_env=FOO=a1\nbuild --repo_env=FOO\nbuild --repo_env==BAR\n",
			want: map[string]string{"QUX": "1", "FOO": "client", "BAR": ""}},
		{name: "quotes, separate value, continuation, comments", workspace: "build --repo_env=FOO=x # comment\nbuild --repo_env BAR=sep \"--repo_env=QUX=a b\" \\\n  --repo_env=ZED=cont\nbuild \"--repo_env=HASH=a#b\" --repo_env=CUT=a#b\n",
			want: map[string]string{"FOO": "x", "BAR": "sep", "QUX": "a b", "ZED": "cont", "HASH": "a#b", "CUT": "a"}},
		// rc_file.cc and Tokenize: a continuation joins the lines with
		// nothing in between, a backslash takes the next character in
		// quotes too, "" is no word, # ends the line even inside a word.
		{name: "Bazel's tokenizer", workspace: "build --repo_env=FOO=ab\\\ncd\nbuild '--repo_env=BAR=x\\y' \"--repo_env=QUX=p\\\"q\"\nbuild --repo_env=D=a\"\"b --repo_env=E=a#b\nbuild --repo_env=F=x\\ y \"\" ''\n",
			want: map[string]string{"FOO": "abcd", "BAR": "xy", "QUX": `p"q`, "D": "ab", "E": "a", "F": "x y"}},
		{name: "imports", workspace: "try-import %workspace%/missing.bazelrc\nimport %workspace%/sub/more.bazelrc\nbuild --repo_env=BAR=after\n",
			other: map[string]string{"sub/more.bazelrc": "common --repo_env=FOO=imported\nbuild --repo_env=BAR=imported\nimport rc/inner.bazelrc\n", "rc/inner.bazelrc": "build --repo_env=QUX=workspace-relative\n",
				"sub/rc/inner.bazelrc": "build --repo_env=QUX=file-relative\n"},
			want: map[string]string{"FOO": "imported", "BAR": "after", "QUX": "workspace-relative"}},
		// Bazel 7.7.3 and 8.9.0: --action_env reaches repository rules,
		// --repo_env wins whatever the order, --action_env=NAME changes
		// nothing.
		{name: "action_env before Bazel 9", major: 8, workspace: "build --repo_env=FOO=repo1\nbuild --action_env=FOO=action1\nbuild --action_env=BAR=action1\nbuild --action_env=BAR\nbuild --action_env=QUX=q\n",
			want: map[string]string{"FOO": "repo1", "BAR": "action1", "QUX": "q"}},
		{name: "action_env ignored from Bazel 9", major: 9, workspace: "build --action_env=FOO=action9\n", want: map[string]string{"FOO": "client"}},
		{name: "action_env ignored when the version is not known", workspace: "build --action_env=FOO=action\n", want: map[string]string{"FOO": "client"}},
		{name: "action_env with the opt-out in Bazel 9", major: 9, workspace: "build --action_env=FOO=action9\nbuild --noincompatible_repo_env_ignores_action_env\n",
			want: map[string]string{"FOO": "action9"}},
		{name: "action_env with the opt-in in Bazel 8", major: 8, workspace: "build --action_env=FOO=action1\nbuild --incompatible_repo_env_ignores_action_env\n",
			want: map[string]string{"FOO": "client"}},
		// --experimental_strict_repo_env (Bazel 8.6 and 9): only PATH
		// (and PATHEXT on Windows) and what --repo_env names, and
		// --action_env=NAME=VALUE unless it is ignored.
		{name: "strict repository environment", major: 9, workspace: "common --experimental_strict_repo_env\n",
			want: map[string]string{"FOO": "", "BAR": "", "PATH": "/bin"}},
		{name: "strict, with --repo_env", major: 9, workspace: "common --experimental_strict_repo_env=yes\ncommon --repo_env=FOO --repo_env=QUX=q --action_env=BAR=a\n",
			want: map[string]string{"FOO": "client", "QUX": "q", "BAR": ""}},
		{name: "strict, with --action_env honoured", major: 9, workspace: "common --experimental_strict_repo_env --noincompatible_repo_env_ignores_action_env\ncommon --action_env=QUX=a --action_env=FOO\n",
			want: map[string]string{"QUX": "a", "FOO": ""}},
		{name: "strict turned off again", major: 9, workspace: "common --experimental_strict_repo_env\ncommon --noexperimental_strict_repo_env\n",
			want: map[string]string{"FOO": "client"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, home := filepath.Join(ws, tc.name), filepath.Join(home, tc.name)
			files := map[string]string{".bazelrc": tc.workspace}
			for k, v := range tc.other {
				files[k] = v
			}
			writeFiles(t, ws, files)
			writeFiles(t, home, map[string]string{".bazelrc": tc.home})
			rc := readBazelrc([]string{filepath.Join(ws, "missing-system.bazelrc"), filepath.Join(ws, ".bazelrc"), filepath.Join(home, ".bazelrc")}, ws, "")
			if len(rc.warnings) > 0 {
				t.Errorf("warnings %q", rc.warnings)
			}
			env := rc.repoEnv(tc.major, lookup)
			for k, want := range tc.want {
				got, ok := env(k)
				if want == "" && ok || want != "" && got != want {
					t.Errorf("%s = %q (%v), want %q", k, got, ok, want)
				}
			}
		})
	}
}

// How Bazel expands configs and the platform's config, and where it stops
// (checked with a repository rule that prints its environment on Bazel
// 7.7.3, 8.9.0 and 9.3.3; the messages are Bazel's).
func TestBazelrcConfigs(t *testing.T) {
	lookup := func(string) (string, bool) { return "", false }
	for _, tc := range []struct {
		name, rc, platform string
		version            string // the Bazel version, "" when not known
		want               string // X, "" when unset
		stop, warning      string
	}{
		{name: "no platform config by default", rc: "build:macos --repo_env=X=mac\n"},
		{name: "platform config where the flag stands: before a later line", rc: "build:macos --repo_env=X=mac\nbuild --enable_platform_specific_config\nbuild --repo_env=X=plain\n", want: "plain"},
		{name: "platform config where the flag stands: after an earlier line", rc: "build --repo_env=X=plain\nbuild --enable_platform_specific_config\nbuild:macos --repo_env=X=mac\n", want: "mac"},
		{name: "common lines come first", rc: "common --enable_platform_specific_config\nbuild --repo_env=X=plain\ncommon:macos --repo_env=X=cmac\n", want: "plain"},
		{name: "common:macos alone", rc: "common --enable_platform_specific_config\ncommon:macos --repo_env=X=cmac\n", want: "cmac"},
		{name: "common:macos, then build:macos", rc: "common --enable_platform_specific_config\ncommon:macos --repo_env=X=cmac\nbuild:macos --repo_env=X=bmac\n", want: "bmac"},
		{name: "after the common line that enables it", rc: "build:macos --repo_env=X=bm\ncommon --repo_env=X=common --enable_platform_specific_config\n", want: "bm"},
		{name: "another OS's lines", rc: "build --enable_platform_specific_config\nbuild:linux --repo_env=X=lin\n"},
		{name: "on Linux", platform: "linux", rc: "build --enable_platform_specific_config\nbuild:linux --repo_env=X=lin\n", want: "lin"},
		{name: "turned off again", rc: "build --enable_platform_specific_config\nbuild --enable_platform_specific_config=false\nbuild:macos --repo_env=X=mac\n"},
		{name: "and on", rc: "build --noenable_platform_specific_config\nbuild --enable_platform_specific_config=yes\nbuild:macos --repo_env=X=mac\n", want: "mac"},
		{name: "an explicit --config=macos", rc: "build --enable_platform_specific_config --config=macos\nbuild:macos --repo_env=X=mac\nbuild --repo_env=X=plain\n", want: "plain"},
		{name: "nested config in the platform's", rc: "build --enable_platform_specific_config\nbuild:macos --config=inner\nbuild:inner --repo_env=X=inner\n", want: "inner"},
		{name: "a config named twice", rc: "build --config=a --config=a\nbuild:a --repo_env=X=dup\n", want: "dup"},
		{name: "--config name at the top level", rc: "build --config b\nbuild:b --repo_env=X=topb\n", want: "topb"},
		{name: "a cycle", rc: "build --config=a\nbuild:a --config=a --config=a\n",
			stop: "Bazel stops: Config expansion has a cycle: config value a expands to itself, see inheritance chain [a]"},
		{name: "a longer cycle", rc: "build --config=a\nbuild:a --config=b\nbuild:b --config=a\n",
			stop: "config value a expands to itself, see inheritance chain [a, b]"},
		{name: "an undefined config", rc: "build --config=nope\n", stop: "Bazel stops: Config value 'nope' is not defined in any .rc file"},
		{name: "an undefined config in the platform's", rc: "build --enable_platform_specific_config\nbuild:macos --config=nope\n",
			stop: "Config value 'nope' is not defined in any .rc file"},
		{name: "--config name inside a definition", rc: "build --config=a\nbuild:a --config b\nbuild:b --repo_env=X=b\n",
			stop: "the definition of config a expands to another config that either has no value or is not in the form --config=value"},
		{name: "a missing import", rc: "import %workspace%/nope.bazelrc\nbuild --repo_env=X=mi\n", stop: "Bazel stops: the .bazelrc import"},
		{name: "an import loop", rc: "import %workspace%/.bazelrc\nbuild --repo_env=X=si\n", stop: "Bazel stops: import loop detected"},
		// rc_file.cc: import and try-import take one path,
		// try-import-if-bazel-version a condition and a path.
		{name: "an import with two paths", rc: "import a b\n", stop: "Bazel stops: Invalid import declaration in config file"},
		{name: "a try-import without a path", rc: "try-import\n", stop: "Bazel stops: Invalid import declaration in config file"},
		{name: "a conditional import without a condition", rc: "try-import-if-bazel-version %workspace%/x.rc\n", stop: "Bazel stops: Invalid import declaration in config file"},
		{name: "a condition without an operator", rc: "try-import-if-bazel-version =9.0.0 x.rc\n", stop: "Bazel stops: Invalid version condition in config file"},
		{name: "a condition that is not a semantic version", rc: "try-import-if-bazel-version >=9 x.rc\n", stop: "Bazel stops: Invalid import declaration (not a semantic version)"},
		{name: "before Bazel 8.7.0 a line like any other", rc: "try-import-if-bazel-version >=9 x.rc\n", version: "7.1.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".bazelrc": tc.rc})
			rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, tc.version)
			rc.platform = cmp.Or(tc.platform, "macos")
			got, _ := rc.repoEnv(9, lookup)("X")
			if tc.stop == "" && got != tc.want {
				t.Errorf("X = %q, want %q", got, tc.want)
			}
			if !strings.Contains(rc.stop, tc.stop) || tc.stop == "" && rc.stop != "" {
				t.Errorf("stop %q, want %q", rc.stop, tc.stop)
			}
		})
	}
	t.Run("exponential expansion", func(t *testing.T) {
		// 40 configs, each naming the next twice: 2^40 expansions.
		expandsTooMuch(t, "build:c40 --repo_env=X=deep\n")
	})
	// A line without options records nothing (rc_file.cc; checked with
	// Bazel 9.3.3: build:corp alone leaves corp undefined), so bare lines
	// cost nothing either, however often their config is named.
	t.Run("bare config lines", func(t *testing.T) {
		dir := t.TempDir()
		var b strings.Builder
		b.WriteString("build --config=c0\n")
		for i := range 40 {
			fmt.Fprintf(&b, "build:c%d --config=c%d --config=c%d\n", i, i+1, i+1)
		}
		b.WriteString(strings.Repeat("build:c40\n", 10000))
		writeFiles(t, dir, map[string]string{".bazelrc": b.String()})
		rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "")
		rc.repoEnv(9, lookup)
		if rc.stop != "Bazel stops: Config value 'c40' is not defined in any .rc file" {
			t.Errorf("stop %q", rc.stop)
		}
	})
	t.Run("a config naming another three times", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".bazelrc": "build --config=a\nbuild:a --config=a --config=a --config=a\n"})
		rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "")
		rc.repoEnv(9, lookup)
		if !strings.Contains(rc.stop, "Config expansion has a cycle: config value a expands to itself, see inheritance chain [a]") {
			t.Errorf("stop %q", rc.stop)
		}
	})
	t.Run("the limit fails the lookups", func(t *testing.T) {
		dir := t.TempDir()
		var b strings.Builder
		b.WriteString("build --config=c0\n")
		for i := range 20 {
			fmt.Fprintf(&b, "build:c%d --config=c%d --config=c%d\n", i, i+1, i+1)
		}
		b.WriteString("build:c20 --repo_env=X=deep\n")
		writeFiles(t, dir, map[string]string{".bazelrc": b.String()})
		// Part of the options could hold other credentials or proxies than
		// all of them: no lookups.
		if _, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: dir, Build: &model.BuildConfig{}}); err == nil ||
			!strings.Contains(err.Error(), "jvmup stops: the .bazelrc configs expand to more than") {
			t.Errorf("error %v", err)
		}
		writeFiles(t, dir, map[string]string{".bazelrc": "build --config=a\nbuild:a --config=a\n"})
		if _, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: dir, Build: &model.BuildConfig{}}); err == nil ||
			!strings.Contains(err.Error(), "Config expansion has a cycle") {
			t.Errorf("error %v", err)
		}
	})
}

func TestBazelVersion(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	env := map[string]string{}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	version := func() string {
		t.Helper()
		v, stop, warning := bazelVersion(dir, home, lookup)
		if stop != "" || warning != "" {
			t.Errorf("stop %q, warning %q", stop, warning)
		}
		return v
	}
	if v := version(); v != "" {
		t.Errorf("none: %q", v)
	}
	writeFiles(t, dir, map[string]string{".bazelversion": "7.4.1\r\n8.0.0\n"})
	if v := version(); v != "7.4.1" {
		t.Errorf(".bazelversion: %q", v)
	}
	writeFiles(t, home, map[string]string{".bazeliskrc": "BAZELISK_BASE_URL=x\nUSE_BAZEL_VERSION=8.x\n"})
	if v := version(); v != "8.x" {
		t.Errorf("home .bazeliskrc: %q", v)
	}
	writeFiles(t, dir, map[string]string{".bazeliskrc": "USE_BAZEL_VERSION=6.5.0\n"})
	if v := version(); v != "6.5.0" {
		t.Errorf("workspace .bazeliskrc: %q", v)
	}
	// An empty environment value falls through.
	env["USE_BAZEL_VERSION"] = ""
	if v := version(); v != "6.5.0" {
		t.Errorf("empty USE_BAZEL_VERSION: %q", v)
	}
	env["USE_BAZEL_VERSION"] = "fork/9.1.0"
	if v := version(); v != "fork/9.1.0" {
		t.Errorf("USE_BAZEL_VERSION: %q", v)
	}
}

// Bazelisk 1.31.0 (core.go GetBazelVersion, config.go), checked by running
// it with a local Bazel binary as the version.
func TestBazelVersionBazelisk(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		env                  map[string]string
		files                map[string]string // ws/ is the workspace, home/ the home folder
		version, stopPattern string
		warning              string
	}{
		{name: "fallback in the workspace .bazeliskrc", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=silent:7.7.3\n"}, version: "7.7.3"},
		{name: "fallback in the home .bazeliskrc", files: map[string]string{"home/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=warn:7.7.3\n"}, version: "7.7.3",
			warning: `Bazelisk: used fallback version "7.7.3" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "the environment's fallback first", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "8.4.2"},
			files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=7.7.3\n"}, version: "8.4.2"},
		{name: "the workspace fallback before the home one", files: map[string]string{
			"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=7.7.3\n", "home/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=error:\n"}, version: "7.7.3"},
		{name: "a bare fallback", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=7.7.3\n"}, version: "7.7.3"},
		{name: "a fallback with no version", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=warn:\n"}, version: "latest",
			warning: `Bazelisk: used fallback version "latest" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "no warning past the fallback", files: map[string]string{"ws/.bazelversion": "8.4.2\n", "ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=warn:7.7.3\n"}, version: "8.4.2"},
		{name: "an error fallback with credentials", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "error:https://user:secret@bazel.example/bazel"},
			stopPattern: `not allowed to use fallback version "https://bazel.example/bazel"`},
		{name: "an unknown fallback mode with credentials", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "https://user:secret@bazel.example/bazel"},
			stopPattern: `invalid fallback version format "https://bazel.example/bazel" (effectively "https://bazel.example/bazel")`},
		// A scheme-relative URL too (#69).
		{name: "a scheme-relative error fallback with credentials", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "error://user:secret@bazel.example/bazel"},
			stopPattern: `not allowed to use fallback version "//bazel.example/bazel"`},
		// An absolute path to Bazelisk, so a local Bazel binary.
		{name: "a scheme-relative warn fallback with credentials", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "warn://user:secret@bazel.example/bazel"},
			version: "//user:secret@bazel.example/bazel", warning: `Bazelisk: used fallback version "//bazel.example/bazel" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		// A URL has more than one slash, which Bazelisk cannot parse (#94).
		{name: "a URL with credentials as the version", env: map[string]string{"USE_BAZEL_VERSION": "https://user:secret@bazel.example/bazel"},
			stopPattern: `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "https://bazel.example/bazel", could not parse version with more than one slash`},
		{name: "a .bazelversion with more than one slash", files: map[string]string{"ws/.bazelversion": "fork/sub/8.4.2\n"},
			stopPattern: `invalid version "fork/sub/8.4.2", could not parse version with more than one slash`},
		{name: "a fallback with more than one slash", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=silent:a/b/c\n"},
			stopPattern: `invalid version "a/b/c", could not parse version with more than one slash`},
		// Bazelisk warns before it stops at the fallback version (#106).
		{name: "a warn: fallback with more than one slash", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "warn:https://user:secret@bazel.example/bazel"},
			stopPattern: `invalid version "https://bazel.example/bazel", could not parse version with more than one slash`,
			warning:     `Bazelisk: used fallback version "https://bazel.example/bazel" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "a warn: fallback in another user's home folder", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "warn:~user/bin/bazel"},
			stopPattern: "Bazelisk stops: could not expand home directory in path: cannot expand user-specific home dir",
			warning:     `Bazelisk: used fallback version "~user/bin/bazel" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "another user's home folder", env: map[string]string{"USE_BAZEL_VERSION": "~user/bin/bazel"},
			stopPattern: "Bazelisk stops: could not expand home directory in path: cannot expand user-specific home dir"},
		{name: "an overlong .bazelversion line", files: map[string]string{"ws/.bazelversion": strings.Repeat("8", 70000) + "\n"},
			stopPattern: "Bazelisk stops: could not get Bazel version: could not read version from file"},
		{name: "an empty fallback", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=\n"}, version: ""},
		{name: "a fork fallback", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=silent:fork/7.7.3\n"}, version: "fork/7.7.3"},
		{name: "an error fallback", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=error:7.7.3\n"},
			stopPattern: `Bazelisk stops: could not get Bazel version: not allowed to use fallback version "7.7.3"`},
		{name: "an error fallback with no version", env: map[string]string{"USE_BAZEL_FALLBACK_VERSION": "error:"},
			stopPattern: `not allowed to use fallback version "latest"`},
		{name: "an unknown fallback mode", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=loud:7.7.3\n"},
			stopPattern: `Bazelisk stops: could not get Bazel version: invalid fallback version format "loud:7.7.3" (effectively "loud:7.7.3")`},
		{name: "an error fallback after a .bazelversion", files: map[string]string{"ws/.bazelversion": "8.4.2\n", "ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=error:\n"}, version: "8.4.2"},
		{name: "an empty .bazelversion line", files: map[string]string{"ws/.bazelversion": "\n8.4.2\n", "ws/.bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=7.7.3\n"}, version: "7.7.3"},
		{name: "an empty .bazelversion line and no fallback", files: map[string]string{"ws/.bazelversion": "\r\n8.4.2\n"}, version: ""},
		{name: "a .bazelversion line as it stands", files: map[string]string{"ws/.bazelversion": " 8.4.2\n"}, version: " 8.4.2"},
		{name: "a .bazelversion above the workspace", files: map[string]string{".bazelversion": "8.4.2\n"}, version: "8.4.2"},
		{name: "a .bazelversion folder", files: map[string]string{"ws/.bazelversion/x": "", ".bazelversion": "8.4.2\n"}, version: "8.4.2"},
		{name: "a .bazeliskrc above the workspace", files: map[string]string{".bazeliskrc": "USE_BAZEL_VERSION=8.4.2\n"}, version: "8.4.2"},
		{name: "the nearest .bazeliskrc only", files: map[string]string{".bazeliskrc": "USE_BAZEL_VERSION=8.4.2\n", "ws/.bazeliskrc": "X=1\n"}, version: ""},
		{name: "the last line of a key", files: map[string]string{"ws/.bazeliskrc": "USE_BAZEL_VERSION=6.5.0\nUSE_BAZEL_VERSION=7.7.3\n"}, version: "7.7.3"},
		{name: "an empty last line falls through to the home file", files: map[string]string{
			"ws/.bazeliskrc": "USE_BAZEL_VERSION=6.5.0\nUSE_BAZEL_VERSION=\n", "home/.bazeliskrc": "USE_BAZEL_VERSION=8.x\n"}, version: "8.x"},
		{name: "spaces, comments and CRLF", files: map[string]string{
			"ws/.bazeliskrc": "# USE_BAZEL_VERSION=1.0.0\r\nnot a setting\r\n USE_BAZEL_VERSION = 7.7.3 \r\n"}, version: "7.7.3"},
		{name: "an unreadable home .bazeliskrc", files: map[string]string{"home/.bazeliskrc/x": ""}, stopPattern: "Bazelisk stops: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{"ws/MODULE.bazel": "", "home/.keep": ""})
			writeFiles(t, root, tc.files)
			lookup := func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok }
			v, stop, warning := bazelVersion(filepath.Join(root, "ws"), filepath.Join(root, "home"), lookup)
			if strings.Contains(stop, "secret") || strings.Contains(warning, "secret") || warning != tc.warning {
				t.Errorf("stop %q, warning %q, want %q", stop, warning, tc.warning)
			}
			if v != tc.version {
				t.Errorf("version %q, want %q", v, tc.version)
			}
			if !strings.Contains(stop, tc.stopPattern) || (stop == "") != (tc.stopPattern == "") {
				t.Errorf("stop %q, want %q", stop, tc.stopPattern)
			}
		})
	}
}

// Which versions Bazelisk 1.31.0 runs (GetBazelInstallation, read in its
// source): a path in the home folder or an absolute one is a local Bazel
// binary, anything else [fork/]version (#94).
func TestBazeliskParseStop(t *testing.T) {
	home := t.TempDir()
	abs := filepath.ToSlash(filepath.Join(t.TempDir(), "bin", "bazel"))
	const slashes = `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version %q, could not parse version with more than one slash`
	for _, tc := range []struct {
		name, v, goos string
		env           map[string]string
		stop          string
	}{
		{name: "an exact version", v: "8.4.2", goos: runtime.GOOS},
		{name: "a fork", v: "fork/8.4.2", goos: runtime.GOOS},
		{name: "a fork's commit", v: "fork/7a3f0c1d2e4b5a6978897a6b5c4d3e2f1a0b9c8d", goos: runtime.GOOS},
		{name: "an absolute path", v: abs, goos: runtime.GOOS},
		{name: "a path in the home folder", v: "~/bin/bazel", goos: runtime.GOOS, env: map[string]string{"HOME": home}},
		{name: "the home folder", v: "~", goos: runtime.GOOS, env: map[string]string{"HOME": home}},
		{name: "a relative path", v: "bin/sub/bazel", goos: runtime.GOOS, stop: fmt.Sprintf(slashes, "bin/sub/bazel")},
		{name: "a relative home folder", v: "~/bin/bazel", goos: runtime.GOOS, env: map[string]string{"HOME": "home"}, stop: fmt.Sprintf(slashes, "~/bin/bazel")},
		{name: "another user's home folder", v: "~user/bin/bazel", goos: runtime.GOOS, env: map[string]string{"HOME": home},
			stop: "Bazelisk stops: could not expand home directory in path: cannot expand user-specific home dir"},
		{name: "no HOME outside Windows", v: "~/bin/bazel", goos: "linux"},
		{name: "USERPROFILE on Windows", v: "~/bin/bazel", goos: "windows", env: map[string]string{"USERPROFILE": home}},
		{name: "HOMEDRIVE and HOMEPATH on Windows", v: "~/bin/bazel", goos: "windows", env: map[string]string{"HOMEDRIVE": home, "HOMEPATH": string(filepath.Separator) + "u"}},
		{name: "no home folder on Windows", v: "~/bin/bazel", goos: "windows", env: map[string]string{"HOMEDRIVE": home},
			stop: "Bazelisk stops: could not expand home directory in path: HOMEDRIVE, HOMEPATH, or USERPROFILE are blank"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok }
			if got := bazeliskParseStop(tc.v, tc.goos, lookup); got != tc.stop {
				t.Errorf("stop %q, want %q", got, tc.stop)
			}
		})
	}
}

// Bazel reads its system rc file first, then the workspace's and the home
// folder's (#94).
func TestBazelrcSystemFiles(t *testing.T) {
	if got := bazelrcSystemFiles("linux", env(nil)); !slices.Equal(got, []string{"/etc/bazel.bazelrc"}) {
		t.Errorf("linux: %q", got)
	}
	pd := filepath.Join(t.TempDir(), "ProgramData")
	if got := bazelrcSystemFiles("windows", env(map[string]string{"ProgramData": pd})); !slices.Equal(got, []string{filepath.Join(pd, "bazel.bazelrc")}) {
		t.Errorf("windows: %q", got)
	}
	if got := bazelrcSystemFiles("windows", env(nil)); got != nil {
		t.Errorf("windows without ProgramData: %q", got)
	}
	sys, dir, home := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, sys, map[string]string{"bazel.bazelrc": "common --repo_env=A=system\n"})
	writeFiles(t, dir, map[string]string{".bazelrc": "common --repo_env=A=workspace\n"})
	writeFiles(t, home, map[string]string{".bazelrc": "common --repo_env=A=home\n"})
	old := BazelrcSystemFiles
	t.Cleanup(func() { BazelrcSystemFiles = old })
	BazelrcSystemFiles = func() []string { return []string{filepath.Join(sys, "bazel.bazelrc")} }
	if got, _, _ := BazelOptions(dir, home); !slices.Equal(got, []string{"--repo_env=A=system", "--repo_env=A=workspace", "--repo_env=A=home"}) {
		t.Errorf("options %q", got)
	}
}

// A .bazelversion Bazelisk cannot read stops it.
func TestBazelVersionUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("file modes")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelversion": "8.4.2\n"})
	if err := os.Chmod(filepath.Join(dir, ".bazelversion"), 0); err != nil {
		t.Fatal(err)
	}
	none := func(string) (string, bool) { return "", false }
	if _, stop, _ := bazelVersion(dir, "", none); !strings.Contains(stop, "Bazelisk stops: could not get Bazel version: could not read") {
		t.Errorf("stop %q", stop)
	}
}

// Bazelisk stops before Bazel reads the .bazelrc files.
func TestBazelVersionStop(t *testing.T) {
	t.Setenv("USE_BAZEL_VERSION", "")
	t.Setenv("USE_BAZEL_FALLBACK_VERSION", "")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelrc": "build --config=missing\n", ".bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=error:\n"})
	_, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: dir})
	if err == nil || !strings.Contains(err.Error(), `Bazelisk stops: could not get Bazel version: not allowed to use fallback version "latest"`) {
		t.Errorf("error %v", err)
	}
	if v, stop := BazelVersion(dir, ""); v != "" || stop == "" {
		t.Errorf("BazelVersion %q, %q", v, stop)
	}
	// A warn: fallback is a warning of the lookups.
	writeFiles(t, dir, map[string]string{".bazelrc": "", ".bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=warn:8.4.2\n"})
	s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: dir})
	if err != nil || !slices.Contains(s.warnings, `Bazelisk: used fallback version "8.4.2" (USE_BAZEL_FALLBACK_VERSION=warn:...)`) {
		t.Errorf("warnings %q, error %v", s.warnings, err)
	}
}

// Bazelisk 1.31.0 logs its warn: fallback warning before it stops at a
// fallback version it cannot parse or expand (GetBazelVersion, then
// GetBazelInstallation, read in its source), and its stop comes before
// the one a model keeps, of the lock file Bazel reads later (#106).
func TestBazeliskStopFirst(t *testing.T) {
	unsetEnv(t, "USE_BAZEL_VERSION", "USE_BAZEL_FALLBACK_VERSION")
	const lockStop = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel."
	const slashes = `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "https://bazel.example/bazel", could not parse version with more than one slash`
	const warning = `Bazelisk: used fallback version "https://bazel.example/bazel" (USE_BAZEL_FALLBACK_VERSION=warn:...)`
	for _, tc := range []struct {
		name, fallback string
		opts           Options
		stop, warning  string
	}{
		{name: "a saved model", fallback: "warn:https://user:secret@bazel.example/bazel", opts: Options{Stop: lockStop}, stop: slashes, warning: warning},
		{name: "jvmup check", fallback: "warn:https://user:secret@bazel.example/bazel", opts: Options{Build: &model.BuildConfig{Stop: slashes}}, stop: slashes, warning: warning},
		{name: "a saved model without a stop", fallback: "warn:https://user:secret@bazel.example/bazel", stop: slashes, warning: warning},
		{name: "another user's home folder", fallback: "warn:~user/bin/bazel", opts: Options{Stop: lockStop},
			stop: "Bazelisk stops: could not expand home directory in path: cannot expand user-specific home dir", warning: `Bazelisk: used fallback version "~user/bin/bazel" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "a silent fallback", fallback: "silent:a/b/c", opts: Options{Stop: lockStop},
			stop: `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "a/b/c", could not parse version with more than one slash`},
		// No warning with error:, which stops before it.
		{name: "an error fallback", fallback: "error:8.4.2", opts: Options{Stop: lockStop},
			stop: `Bazelisk stops: could not get Bazel version: not allowed to use fallback version "8.4.2" (USE_BAZEL_FALLBACK_VERSION, with no USE_BAZEL_VERSION or .bazelversion)`},
		// The lock file's stop once Bazelisk runs Bazel, its warning too.
		{name: "Bazelisk runs Bazel", fallback: "warn:8.4.2", opts: Options{Stop: lockStop}, stop: lockStop,
			warning: `Bazelisk: used fallback version "8.4.2" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "jvmup check, and Bazel stops", fallback: "warn:8.4.2", opts: Options{Build: &model.BuildConfig{Stop: lockStop}}, stop: lockStop,
			warning: `Bazelisk: used fallback version "8.4.2" (USE_BAZEL_FALLBACK_VERSION=warn:...)`},
		{name: "no warning", fallback: "8.4.2", opts: Options{Stop: lockStop}, stop: lockStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".bazeliskrc": "USE_BAZEL_FALLBACK_VERSION=" + tc.fallback + "\n"})
			opts := tc.opts
			opts.HomeDir, opts.Tool, opts.ProjectDir = t.TempDir(), "bazel", dir
			s, err := readSettings(opts)
			if err == nil || err.Error() != tc.stop || s.stop != tc.stop {
				t.Errorf("error %v, stop %q, want %q", err, s.stop, tc.stop)
			}
			var want []string
			if tc.warning != "" {
				want = []string{tc.warning}
			}
			if !slices.Equal(s.warnings, want) || strings.Contains(strings.Join(s.warnings, " "), "secret") {
				t.Errorf("warnings %q, want %q", s.warnings, want)
			}
		})
	}
	// The stop of a saved model needs no home folder (#90): without one,
	// Bazelisk's comes from the environment and the nearest .bazeliskrc.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("USE_BAZEL_FALLBACK_VERSION", "warn:a/b/c")
	for _, stop := range []string{lockStop, ""} {
		s, err := readSettings(Options{Tool: "bazel", ProjectDir: t.TempDir(), Stop: stop})
		if err == nil || !strings.Contains(err.Error(), `invalid version "a/b/c"`) || len(s.warnings) != 1 {
			t.Errorf("without a home folder, model stop %q: %v, warnings %q", stop, err, s.warnings)
		}
	}
}

// Bazel's client reads the .bazelrc files before it starts the server
// that reads the lock file (blaze.cc ParseOptionsOrDie, Bazel 9.3.3's
// source), and the server fetches after it: a .bazelrc stop comes before
// the lock file's that a model or a check keeps, and the archive
// downloads' .netrc stop after it (#118).
func TestBazelrcStopBeforeLockStop(t *testing.T) {
	unsetEnv(t, "USE_BAZEL_FALLBACK_VERSION", "BAZELRC", "NETRC")
	t.Setenv("USE_BAZEL_VERSION", "9.3.3")
	const lockStop = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel."
	for _, tc := range []struct {
		name, bazelrc, rc, netrc string
		opts                     Options
		stop, warning            string
	}{
		{name: "a saved model and BAZELRC", bazelrc: "missing.bazelrc", opts: Options{Stop: lockStop},
			stop: "Bazel stops: Unable to read .bazelrc file '%s' (BAZELRC)"},
		{name: "jvmup check and BAZELRC", bazelrc: "missing.bazelrc", opts: Options{Stop: lockStop, Build: &model.BuildConfig{Stop: lockStop}},
			stop: "Bazel stops: Unable to read .bazelrc file '%s' (BAZELRC)"},
		{name: "a missing import", rc: "import %workspace%/missing.bazelrc\n", opts: Options{Stop: lockStop},
			stop: "Bazel stops: the .bazelrc import %s cannot be read"},
		// A .bazelrc warning still shows with the lock file's stop.
		{name: "a .bazelrc warning", rc: "build --repo_env=COURSIER_URL=https://repo.example/coursier.jar --repo_env=COURSIER_SHA256=abc\n", opts: Options{Stop: lockStop}, stop: lockStop,
			warning: "COURSIER_URL names no coursier version jvmup can read"},
		{name: "the archive downloads' .netrc", netrc: "machine a.example\nport 443\n", opts: Options{Stop: lockStop}, stop: lockStop},
		{name: "no lock stop", netrc: "machine a.example\nport 443\n", stop: "Bazel stops: ~/.netrc has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			files := map[string]string{".bazelrc": tc.rc}
			writeFiles(t, dir, files)
			if tc.netrc != "" {
				writeFiles(t, home, map[string]string{".netrc": tc.netrc})
			}
			if tc.bazelrc != "" {
				t.Setenv("BAZELRC", tc.bazelrc)
			}
			opts := tc.opts
			opts.HomeDir, opts.Tool, opts.ProjectDir = home, "bazel", dir
			want := tc.stop
			if strings.Contains(want, "%s") {
				want = fmt.Sprintf(want, filepath.Join(dir, "missing.bazelrc"))
			}
			s, err := readSettings(opts)
			if err == nil || !strings.HasPrefix(err.Error(), want) || s.stop != err.Error() {
				t.Errorf("error %v, stop %q, want %q", err, s.stop, want)
			}
			if b := newBazelSetup(opts, home); !slices.Equal(s.warnings, b.warnings) || tc.warning != "" && (len(s.warnings) != 1 || !strings.HasPrefix(s.warnings[0], tc.warning)) {
				t.Errorf("warnings %q, want those of the .bazelrc files, %q", s.warnings, b.warnings)
			}
		})
	}
	// Without a home folder the stop of the files Bazel reads still comes
	// first, ~/.bazelrc left out.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelrc": "import %workspace%/missing.bazelrc\n"})
	if _, err := readSettings(Options{Tool: "bazel", ProjectDir: dir, Stop: lockStop}); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("without a home folder: %v", err)
	}
	if _, err := readSettings(Options{Tool: "bazel", ProjectDir: t.TempDir(), Stop: lockStop}); err == nil || err.Error() != lockStop {
		t.Errorf("without a home folder, no .bazelrc stop: %v", err)
	}
}

// After a Bazelisk stop the .bazelrc options are those of a Bazel version
// jvmup cannot tell, with no BAZELRC files, which Bazel reads from 9.0
// only; latest are the latest Bazel's, and uncertain says why still others
// may apply (#106).
func TestBazelOptionsAfterBazeliskStop(t *testing.T) {
	unsetEnv(t, "USE_BAZEL_FALLBACK_VERSION")
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelrc": "common --lockfile_mode=update\n", "extra.bazelrc": "common --lockfile_mode=error\n"})
	t.Setenv("BAZELRC", "extra.bazelrc")
	t.Setenv("USE_BAZEL_VERSION", "9.3.3")
	options, latest, uncertain := BazelOptions(dir, home)
	if !slices.Equal(options, []string{"--lockfile_mode=update", "--lockfile_mode=error"}) || latest != nil || uncertain != "" {
		t.Errorf("Bazel 9.3.3: %q, %q, %q", options, latest, uncertain)
	}
	t.Setenv("USE_BAZEL_VERSION", "a/b/c")
	options, latest, uncertain = BazelOptions(dir, home)
	if !slices.Equal(options, []string{"--lockfile_mode=update"}) || !slices.Equal(latest, []string{"--lockfile_mode=update", "--lockfile_mode=error"}) || uncertain != "" {
		t.Errorf("after a Bazelisk stop: %q, %q, %q", options, latest, uncertain)
	}
	// A conditional import that may apply.
	writeFiles(t, dir, map[string]string{".bazelrc": "try-import-if-bazel-version >=9.0.0 %workspace%/extra.bazelrc\n"})
	t.Setenv("BAZELRC", "")
	_, latest, uncertain = BazelOptions(dir, home)
	if !strings.HasPrefix(uncertain, filepath.Join(dir, ".bazelrc")+": try-import-if-bazel-version >=9.0.0") {
		t.Errorf("conditional import: %q", uncertain)
	}
	// With no option before the import, latest is empty but not nil, so the
	// caller still sees that Bazelisk stopped.
	if latest == nil {
		t.Errorf("conditional import first: latest is nil")
	}
}

func TestBazelMajor(t *testing.T) {
	// Only Bazelisk's version selectors tell the major version: a commit
	// that starts with a digit does not (-1), nor latest-N.
	for v, want := range map[string]int{"7.4.1": 7, "8.x": 8, "8.*": 8, "fork/7.1.0rc1": 7, "8.0.0rc3": 8, "latest": 0, "": 0, "last_green": 0, "rolling": 0,
		"latest-1": -1, "10.0.0-pre.20210317.1": 10, "7a3f0c1d2e4b5a6978897a6b5c4d3e2f1a0b9c8d": -1, "7": -1, "7.1": -1, "nightly": -1} {
		if got := bazelMajor(v); got != want {
			t.Errorf("bazelMajor(%q) = %d, want %d", v, got, want)
		}
	}
	// A local Bazel binary's file name tells nothing (#94).
	for _, v := range []string{filepath.Join(t.TempDir(), "8.4.2"), filepath.ToSlash(filepath.Join(t.TempDir(), "latest")), "~/bin/7.7.3", "~"} {
		if got := bazelMajor(v); got != -1 {
			t.Errorf("bazelMajor(%q) = %d, want -1", v, got)
		}
		if !bazelHasConditionalImport(v) {
			t.Errorf("bazelHasConditionalImport(%q) = false", v)
		}
	}
}

// Bazel before 8 passes a variable's UTF-8 bytes on as if they were
// ISO-8859-1 characters (observed with 6.5.0 and 7.7.3).
func TestBazelLatin1Env(t *testing.T) {
	env := bazelLatin1Env(func(k string) (string, bool) {
		return map[string]string{"A": "usér", "B": "plain"}[k], k != "C"
	})
	if v, _ := env("A"); v != "usÃ©r" {
		t.Errorf("A = %q", v)
	}
	if v, _ := env("B"); v != "plain" {
		t.Errorf("B = %q", v)
	}
	if _, ok := env("C"); ok {
		t.Error("C is set")
	}
}

// How a Bazel build's lookups find their proxy and mirrors, by
// rules_jvm_external version, resolver, Bazel version and .bazelrc
// (checked with rules_jvm_external 4.5, 5.0, 5.3, 6.0, 6.7 and 7.2 on
// Bazel 7.7.3, 8.9.0 and 9.3.3 through a logging proxy).
func TestBazelRoutes(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY", "no_proxy", "NO_PROXY", "CS_MAVEN_HOME", "MAVEN_HOME",
		"SCALA_CLI_CONFIG", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "COURSIER_OPTS", "COURSIER_MIRRORS", "COURSIER_EXTRA_MIRRORS",
		"COURSIER_CONFIG_DIR", "USE_BAZEL_VERSION", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "LOCALAPPDATA", "JAVA_HOME", "RJE_COURSIER_USE_JAVA_HOME", "JVM_FLAGS")
	t.Setenv("PATH", "")
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	plain, _ := url.Parse("http://repo.example.com/x")
	// A JDK whose net.properties names a proxy, and its java.
	jdk := map[string]string{"OTHER/conf/net.properties": "https.proxyHost=n.example\nhttps.proxyPort=3128\n", "OTHER/bin/java": "", "OTHER/bin/java.exe": ""}
	fromJDK := "http://n.example:3128 from -Dhttps.proxyHost (OTHER/" + filepath.Join("conf", "net.properties") + ", the net.properties of the JDK)"
	settingsXML := "<settings><proxies><proxy><id>corp</id><protocol>http</protocol><host>s.example</host><port>3128</port></proxy></proxies></settings>"
	for _, tc := range []struct {
		name          string
		rje, resolver string
		env           map[string]string
		files         map[string]string // in the project; OTHER/ is another folder
		u             *url.URL
		want          string
		unix          bool // only where files have executable bits
	}{
		{name: "coursier: https_proxy", env: map[string]string{"https_proxy": "http://127.0.0.1:3128"}, u: central,
			want: "http://127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "coursier: --repo_env in .bazelrc", files: map[string]string{".bazelrc": "build --repo_env=https_proxy=http://rc.example:1\n"}, u: central,
			want: "http://rc.example:1 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "coursier: --repo_env JAVA_TOOL_OPTIONS", files: map[string]string{".bazelrc": "common --repo_env=JAVA_TOOL_OPTIONS=-Dhttps.proxyHost=t.example\n"}, u: central,
			want: "http://t.example:443 from -Dhttps.proxyHost (JAVA_TOOL_OPTIONS)"},
		{name: "coursier: --action_env before Bazel 9", files: map[string]string{".bazelrc": "build --action_env=https_proxy=http://a.example:1\n", ".bazelversion": "8.4.2\n"}, u: central,
			want: "http://a.example:1 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "coursier: --action_env ignored by Bazel 9", files: map[string]string{".bazelrc": "build --action_env=https_proxy=http://a.example:1\n", ".bazelversion": "9.3.3\n"}, u: central, want: ""},
		{name: "coursier 5.0: settings.xml proxy", rje: "5.0", env: map[string]string{"CS_MAVEN_HOME": "OTHER"}, files: map[string]string{"OTHER/settings.xml": settingsXML}, u: central,
			want: "http://s.example:3128 from -Dhttps.proxyHost (coursier, from proxy corp in OTHER/settings.xml)"},
		{name: "coursier 4.5: no settings.xml proxy", rje: "4.5", env: map[string]string{"CS_MAVEN_HOME": "OTHER"}, files: map[string]string{"OTHER/settings.xml": settingsXML}, u: central, want: ""},
		{name: "coursier 4.5: http_proxy credentials on a tunnel", rje: "4.5", env: map[string]string{"http_proxy": "http://u2:p2@127.0.0.1:3128", "https_proxy": "http://127.0.0.1:3128"}, u: central,
			want: "http://u2:p2@127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "coursier 4.5: quoted no_proxy", rje: "4.5", env: map[string]string{"http_proxy": "http://127.0.0.1:3128", "no_proxy": "repo.example.com"}, u: plain,
			want: "http://127.0.0.1:3128 from -Dhttp.proxyHost (http_proxy, through rules_jvm_external)"},
		{name: "coursier 5.3: no_proxy", rje: "5.3", env: map[string]string{"http_proxy": "http://127.0.0.1:3128", "no_proxy": "repo.example.com"}, u: plain, want: ""},
		{name: "coursier 3.1: no scheme stops the rule", rje: "3.1", env: map[string]string{"https_proxy": "127.0.0.1:3128"}, u: central,
			want: "error: rules_jvm_external 3.1 stops: https_proxy has no scheme (://)"},
		{name: "coursier before 3.2: no COURSIER_OPTS", rje: "3.1", env: map[string]string{"COURSIER_OPTS": "-Dhttps.proxyHost=o.example"}, u: central, want: ""},
		// The JVM reads _JAVA_OPTIONS after its command line, and Bazel's
		// client passes it on (#158).
		{name: "coursier: _JAVA_OPTIONS wins over COURSIER_OPTS and https_proxy", env: map[string]string{"COURSIER_OPTS": "-Dhttps.proxyHost=o.example",
			"https_proxy": "http://127.0.0.1:3128", "_JAVA_OPTIONS": "-Dhttps.proxyHost=late.example -Dhttps.proxyPort=1"}, u: central,
			want: "http://late.example:1 from -Dhttps.proxyHost (_JAVA_OPTIONS)"},
		{name: "coursier: --repo_env _JAVA_OPTIONS", files: map[string]string{".bazelrc": "common --repo_env=_JAVA_OPTIONS=-Dhttps.proxyHost=r.example\n"}, u: central,
			want: "http://r.example:443 from -Dhttps.proxyHost (_JAVA_OPTIONS)"},
		{name: "coursier on Bazel 7: UTF-8 read as ISO-8859-1", files: map[string]string{".bazelversion": "7.7.3"}, env: map[string]string{"http_proxy": "http://usér:päss@127.0.0.1:3128"}, u: plain,
			want: "http://us%C3%83%C2%A9r:p%C3%83%C2%A4ss@127.0.0.1:3128 from -Dhttp.proxyHost (http_proxy, through rules_jvm_external)"},
		{name: "coursier on Bazel 8: unchanged", files: map[string]string{".bazelversion": "8.9.0"}, env: map[string]string{"http_proxy": "http://usér:päss@127.0.0.1:3128"}, u: plain,
			want: "http://us%C3%A9r:p%C3%A4ss@127.0.0.1:3128 from -Dhttp.proxyHost (http_proxy, through rules_jvm_external)"},
		// The JDK coursier runs in (_java_path in coursier.bzl of 6.7, 6.8
		// and 7.3) (#44).
		{name: "coursier 6.7: JAVA_HOME's net.properties", rje: "6.7", env: map[string]string{"JAVA_HOME": "OTHER"}, files: jdk, u: central, want: fromJDK},
		{name: "coursier 6.7: the java on PATH", rje: "6.7", env: map[string]string{"PATH": "OTHER/bin"}, files: jdk, u: central, want: fromJDK},
		// repository_ctx.which skips relative PATH entries and files that
		// are not executable (Bazel 8.0.0 StarlarkBaseExternalContext) (#50).
		{name: "coursier 6.7: no java in a relative PATH entry", rje: "6.7", env: map[string]string{"PATH": "bin"}, files: with(jdk, map[string]string{"bin/java": "", "conf/net.properties": "https.proxyHost=n.example\nhttps.proxyPort=3128\n"}), u: central, want: ""},
		{name: "coursier 6.7: no java that is not executable", rje: "6.7", env: map[string]string{"PATH": "OTHER/xbin"}, files: with(jdk, map[string]string{"OTHER/xbin/java": ""}), u: central, want: "", unix: true},
		{name: "coursier 6.8: Bazel's embedded JDK", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"}, files: withTest(jdk), u: central, want: ""},
		// rules_jvm_external looks for the embedded java with test (#44).
		{name: "coursier 6.8: no test on PATH, JAVA_HOME", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER"}, files: jdk, u: central, want: fromJDK},
		// ... and test -f ../bazel_tools/jdk/bin/java in the output base,
		// which a Bazel without a JDK (bazel_nojdk) lacks (6.8
		// coursier.bzl L243-256) (#44).
		{name: "coursier 6.8: no embedded java, JAVA_HOME", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"},
			files: with(withTest(jdk), map[string]string{".bazelrc": "startup \"--output_base=OTHER/ob\"\n", "OTHER/ob/external/bazel_tools/BUILD": ""}), u: central, want: fromJDK},
		{name: "coursier 6.8: an output base without bazel_tools yet", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"},
			files: with(withTest(jdk), map[string]string{".bazelrc": "startup \"--output_base=OTHER/ob\"\n", "OTHER/ob/server/x": ""}), u: central, want: ""},
		{name: "coursier 7.3: the embedded java in the output base", rje: "7.3", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"},
			files: with(withTest(jdk), map[string]string{".bazelrc": "startup --output_base OTHER/ob\n", "OTHER/ob/external/bazel_tools/jdk/bin/java": ""}), u: central, want: ""},
		{name: "coursier 7.3: RJE_COURSIER_USE_JAVA_HOME", rje: "7.3", env: map[string]string{"JAVA_HOME": "OTHER", "RJE_COURSIER_USE_JAVA_HOME": ""}, files: jdk, u: central, want: fromJDK},
		{name: "coursier: RJE_COURSIER_USE_JAVA_HOME in --repo_env", env: map[string]string{"JAVA_HOME": "OTHER"},
			files: map[string]string{".bazelrc": "common --repo_env=RJE_COURSIER_USE_JAVA_HOME=1\n", "OTHER/conf/net.properties": "https.proxyHost=n.example\nhttps.proxyPort=3128\n"}, u: central, want: fromJDK},
		{name: "coursier 6.7: a system property wins over net.properties", rje: "6.7", env: map[string]string{"JAVA_HOME": "OTHER", "https_proxy": "http://127.0.0.1:3128"}, files: jdk, u: central,
			want: "http://127.0.0.1:3128 from -Dhttps.proxyHost (https_proxy, through rules_jvm_external)"},
		{name: "maven 6.7: no proxy at all", rje: "6.7", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example", "https_proxy": "http://127.0.0.1:3128"}, u: central, want: ""},
		{name: "maven 7.2: JAVA_TOOL_OPTIONS, not https_proxy", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example -Dhttps.proxyPort=1", "https_proxy": "http://127.0.0.1:3128"}, u: central,
			want: "http://t.example:1 from -Dhttps.proxyHost (JAVA_TOOL_OPTIONS)"},
		{name: "maven 7.2: no proxy credentials", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyHost=t.example -Dhttp.proxyPort=1 -Dhttp.proxyUser=u -Dhttp.proxyPassword=p"}, u: plain,
			want: "http://t.example:1 from -Dhttp.proxyHost (JAVA_TOOL_OPTIONS)"},
		{name: "maven 7.2: proxy credentials from ~/.netrc", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyHost=t.example -Dhttp.proxyPort=1"},
			files: map[string]string{"HOME/.netrc": "machine t.example login pu password pé\n"}, u: plain,
			want: "http://pu:p%C3%A9@t.example:1 from -Dhttp.proxyHost (JAVA_TOOL_OPTIONS)"},
		{name: "maven 7.2: none through a tunnel", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example -Dhttps.proxyPort=1"},
			files: map[string]string{"HOME/.netrc": "machine t.example login pu password p\n"}, u: central,
			want: "http://t.example:1 from -Dhttps.proxyHost (JAVA_TOOL_OPTIONS)"},
		{name: "maven 7.2: through a tunnel when Basic is allowed", rje: "7.2", resolver: "maven",
			env:   map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example -Dhttps.proxyPort=1 -Djdk.http.auth.tunneling.disabledSchemes="},
			files: map[string]string{"HOME/.netrc": "machine t.example login pu password p account pa\n"}, u: central,
			want: "http://pa:p@t.example:1 from -Dhttps.proxyHost (JAVA_TOOL_OPTIONS)"},
		{name: "maven 7.2: no SOCKS", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-DsocksProxyHost=s.example"}, u: central, want: ""},
		{name: "maven 7.2: the repository rule's JDK_JAVA_OPTIONS, first word", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyPort=1"},
			files: map[string]string{".bazelrc": "build \"--repo_env=JDK_JAVA_OPTIONS=-Dhttps.proxyHost=r.example -Dhttps.proxyPort=2\"\n"}, u: central,
			want: "http://r.example:1 from -Dhttps.proxyHost (JDK_JAVA_OPTIONS of the repository rule)"},
		{name: "maven 6.7: the repository rule's JDK_JAVA_OPTIONS before 6.8", rje: "6.7", resolver: "gradle", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyPort=1"},
			files: map[string]string{".bazelrc": "build --repo_env=JDK_JAVA_OPTIONS=-Dhttps.proxyHost=r.example\n"}, u: central, want: ""},
		{name: "gradle 7.2: JDK_JAVA_OPTIONS", rje: "7.2", resolver: "gradle", env: map[string]string{"JDK_JAVA_OPTIONS": "-Dhttps.proxyHost=j.example", "https_proxy": "http://127.0.0.1:3128"}, u: central,
			want: "http://j.example:443 from -Dhttps.proxyHost (JDK_JAVA_OPTIONS of the repository rule)"},
		{name: "gradle 7.2: the shell's JDK_JAVA_OPTIONS", rje: "7.2", resolver: "gradle", env: map[string]string{"JDK_JAVA_OPTIONS": "-Dhttps.proxyHost=j.example"},
			files: map[string]string{".bazelrc": "build --repo_env=JDK_JAVA_OPTIONS=\n"}, u: central,
			want: "http://j.example:443 from -Dhttps.proxyHost (JDK_JAVA_OPTIONS)"},
		// The pin's JVM reads the shell's _JAVA_OPTIONS after its command
		// line (#158).
		{name: "maven 7.2: the shell's _JAVA_OPTIONS wins", rje: "7.2", resolver: "maven", env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyPort=1", "_JAVA_OPTIONS": "-Dhttps.proxyHost=late.example"},
			files: map[string]string{".bazelrc": "build --repo_env=JDK_JAVA_OPTIONS=-Dhttps.proxyHost=r.example\n"}, u: central,
			want: "http://late.example:1 from -Dhttps.proxyHost (_JAVA_OPTIONS)"},
		{name: "gradle 7.2: the shell's _JAVA_OPTIONS wins", rje: "7.2", resolver: "gradle", env: map[string]string{"JDK_JAVA_OPTIONS": "-Dhttps.proxyHost=j.example", "_JAVA_OPTIONS": "-Dhttps.proxyHost=late.example"}, u: central,
			want: "http://late.example:443 from -Dhttps.proxyHost (_JAVA_OPTIONS)"},
		// The java_binary launcher puts JVM_FLAGS first on the command
		// line, before the repository rule's JDK_JAVA_OPTIONS, and the
		// JVM applies _JAVA_OPTIONS last (rules_java 8.14.0's
		// java_stub_template.txt; the order checked with JDK 21 and 25,
		// #178).
		{name: "maven 7.2: JVM_FLAGS over JAVA_TOOL_OPTIONS", rje: "7.2", resolver: "maven",
			env: map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=t.example -Dhttps.proxyPort=1", "JVM_FLAGS": " -Dhttps.proxyHost=f.example\t-Dx=1 "}, u: central,
			want: "http://f.example:1 from -Dhttps.proxyHost (JVM_FLAGS)"},
		{name: "maven 7.2: the repository rule's JDK_JAVA_OPTIONS over JVM_FLAGS", rje: "7.2", resolver: "maven", env: map[string]string{"JVM_FLAGS": "-Dhttps.proxyHost=f.example -Dhttps.proxyPort=1"},
			files: map[string]string{".bazelrc": "build --repo_env=JDK_JAVA_OPTIONS=-Dhttps.proxyHost=r.example\n"}, u: central,
			want: "http://r.example:1 from -Dhttps.proxyHost (JDK_JAVA_OPTIONS of the repository rule)"},
		{name: "gradle 7.2: _JAVA_OPTIONS last", rje: "7.2", resolver: "gradle", env: map[string]string{"JVM_FLAGS": "-Dhttps.proxyHost=f.example", "_JAVA_OPTIONS": "-Dhttps.proxyHost=u.example"},
			files: map[string]string{".bazelrc": "build --repo_env=JDK_JAVA_OPTIONS=-Dhttps.proxyHost=r.example\n"}, u: central,
			want: "http://u.example:443 from -Dhttps.proxyHost (_JAVA_OPTIONS)"},
		{name: "coursier: _JAVA_OPTIONS, not JVM_FLAGS", env: map[string]string{"JVM_FLAGS": "-Dhttps.proxyHost=f.example -Dhttps.proxyPort=1", "_JAVA_OPTIONS": "-Dhttps.proxyHost=u.example"}, u: central,
			want: "http://u.example:443 from -Dhttps.proxyHost (_JAVA_OPTIONS)"},
		{name: "coursier: no JVM_FLAGS", env: map[string]string{"JVM_FLAGS": "-Dhttps.proxyHost=f.example"}, u: central, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unix && runtime.GOOS == "windows" {
				t.Skip("no executable bits")
			}
			home, dir, other := t.TempDir(), t.TempDir(), t.TempDir()
			// The java on PATH is followed to its JDK through links.
			other, _ = filepath.EvalSymlinks(other)
			fix := func(v string) string {
				return strings.NewReplacer("OTHER/", other+string(filepath.Separator), "OTHER", other).Replace(v)
			}
			for name, content := range tc.files {
				// Bazel reads a backslash in an rc file as an escape, so
				// a Windows .bazelrc names paths with forward slashes.
				content = strings.ReplaceAll(content, "OTHER", filepath.ToSlash(other))
				if rest, ok := strings.CutPrefix(name, "OTHER/"); ok {
					writeFiles(t, other, map[string]string{rest: content})
					if strings.HasPrefix(rest, "tbin/") || strings.HasPrefix(rest, "bin/") {
						os.Chmod(filepath.Join(other, rest), 0o755)
					}
				} else if rest, ok := strings.CutPrefix(name, "HOME/"); ok {
					writeFiles(t, home, map[string]string{rest: content})
				} else {
					writeFiles(t, dir, map[string]string{name: content})
				}
			}
			for k, v := range tc.env {
				t.Setenv(k, fix(v))
			}
			// A relative PATH entry names a folder of the project.
			t.Chdir(dir)
			resolver := tc.resolver
			if resolver == "" {
				resolver = "coursier"
			}
			s, err := readSettings(Options{HomeDir: home, Tool: "bazel", ProjectDir: dir,
				Build: &model.BuildConfig{RulesJVMExternal: tc.rje}, BazelResolver: resolver})
			got := ""
			if err != nil {
				got = "error: " + err.Error()
			} else if r, err := s.route(tc.u, ""); err != nil {
				got = "error: " + err.Error()
			} else if r.http != nil {
				got = r.http.proxy.String() + " from " + r.http.source
			}
			if want := fix(tc.want); got != want {
				t.Errorf("route %q, want %q", got, want)
			}
		})
	}
}

// A saved model carries the rules_jvm_external version (rulesJvmExternal):
// jvmup check --model of a 6.7 build reads JAVA_HOME's net.properties, as
// jvmup check does, rather than taking the latest version, whose coursier
// runs in Bazel's embedded JDK (#50). The build's own version wins.
func TestBazelSavedModelRulesJVMExternal(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY", "no_proxy", "NO_PROXY", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS",
		"COURSIER_OPTS", "USE_BAZEL_VERSION", "RJE_COURSIER_USE_JAVA_HOME")
	// A test command for rules_jvm_external to find the embedded java with.
	bin := t.TempDir()
	writeFiles(t, bin, map[string]string{"test": ""})
	os.Chmod(filepath.Join(bin, "test"), 0o755)
	t.Setenv("PATH", bin)
	jdk := t.TempDir()
	writeFiles(t, jdk, map[string]string{"conf/net.properties": "https.proxyHost=n.example\nhttps.proxyPort=3128\n"})
	t.Setenv("JAVA_HOME", jdk)
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	for _, tc := range []struct {
		name  string
		opts  Options
		proxy bool
	}{
		{"a saved model of a 6.7 build", Options{RulesJVMExternal: "6.7"}, true},
		{"a saved model without the version", Options{}, false},
		{"the build's version wins", Options{RulesJVMExternal: "7.3", Build: &model.BuildConfig{RulesJVMExternal: "6.7"}}, true},
		{"the model's when the build has none", Options{RulesJVMExternal: "6.7", Build: &model.BuildConfig{}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			opts.HomeDir, opts.Tool, opts.ProjectDir, opts.BazelResolver = t.TempDir(), "bazel", t.TempDir(), "coursier"
			s, err := readSettings(opts)
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.route(central, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := r.http != nil && r.http.proxy.Host == "n.example:3128"; got != tc.proxy {
				t.Errorf("JAVA_HOME's net.properties proxy: %v, want %v", got, tc.proxy)
			}
		})
	}
}

// rules_jvm_external's coursier reads coursier's mirror files with every
// version (2.0.16 in 4.5, 2.1.2 in 5.3, 2.1.24 in 6.7), named by
// COURSIER_MIRRORS or by -Dcoursier.mirrors in COURSIER_OPTS or
// JAVA_TOOL_OPTIONS, and scala-cli's repositories.mirrors from 5.0; the
// maven and gradle resolvers read none (checked through a logging
// repository).
func TestBazelMirrors(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_MIRRORS", "COURSIER_EXTRA_MIRRORS", "COURSIER_CONFIG_DIR", "SCALA_CLI_CONFIG", "JAVA_TOOL_OPTIONS",
		"JDK_JAVA_OPTIONS", "COURSIER_OPTS", "USE_BAZEL_VERSION", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "LOCALAPPDATA")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"mirror.properties": "corp.from=https://repo.example.com/m2\ncorp.to=https://file-mirror.example.com/m2\n",
		"cli.json":          `{"repositories": {"mirrors": ["https://cli-mirror.example.com/m2=https://repo.example.com/m2"]}}`,
	})
	files := filepath.Join(dir, "mirror.properties")
	for _, tc := range []struct {
		name, rje, resolver string
		env                 map[string]string
		want                string
	}{
		{"COURSIER_MIRRORS", "4.5", "coursier", map[string]string{"COURSIER_MIRRORS": files}, "https://file-mirror.example.com/m2"},
		{"COURSIER_OPTS", "5.3", "coursier", map[string]string{"COURSIER_OPTS": "-Dcoursier.mirrors=" + files}, "https://file-mirror.example.com/m2"},
		{"JAVA_TOOL_OPTIONS", "", "coursier", map[string]string{"JAVA_TOOL_OPTIONS": "-Dcoursier.mirrors=" + files}, "https://file-mirror.example.com/m2"},
		{"scala-cli from 5.0", "6.7", "coursier", map[string]string{"SCALA_CLI_CONFIG": filepath.Join(dir, "cli.json")}, "https://cli-mirror.example.com/m2"},
		{"no scala-cli before 5.0", "4.5", "coursier", map[string]string{"SCALA_CLI_CONFIG": filepath.Join(dir, "cli.json")}, ""},
		{"maven resolver", "7.2", "maven", map[string]string{"COURSIER_MIRRORS": files}, ""},
		{"gradle resolver", "7.2", "gradle", map[string]string{"COURSIER_MIRRORS": files}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: t.TempDir(),
				Build: &model.BuildConfig{RulesJVMExternal: tc.rje}, BazelResolver: tc.resolver})
			if err != nil {
				t.Fatal(err)
			}
			var to []string
			for _, m := range s.coursierMirrors {
				to = append(to, m.to)
			}
			if got := strings.Join(to, ","); got != tc.want {
				t.Errorf("mirrors %q, want %q", got, tc.want)
			}
		})
	}
}

// COURSIER_URL and, from rules_jvm_external 6.10, COURSIER_SHA256 put
// another coursier launcher in place of rules_jvm_external's (2.1.24):
// the lookups retry as that coursier does (from the sources of 6.7, 6.10
// and 7.3) (#44).
func TestBazelCoursierOverride(t *testing.T) {
	unsetEnv(t, "COURSIER_URL", "COURSIER_SHA256", "USE_BAZEL_VERSION")
	for _, tc := range []struct {
		name, rje, url, sum string
		want                coursierRetry
		name2, warning      string
	}{
		{name: "own launcher", rje: "7.3", want: csNone, name2: "rules_jvm_external 7.3"},
		{name: "a release", rje: "7.3", url: "https://github.com/coursier/coursier/releases/download/v2.1.26/coursier.jar", sum: "abc", want: cs226, name2: "rules_jvm_external 7.3 with coursier 2.1.26"},
		{name: "a milestone", rje: "6.10", url: "https://mirror.example/coursier/2.1.25-M23/coursier.jar", sum: "abc", want: csM24, name2: "rules_jvm_external 6.10 with coursier 2.1.25-M23"},
		{name: "an old one", rje: "7.3", url: "https://mirror.example/coursier-2.1.8.jar", sum: "abc", want: csSSL},
		{name: "without COURSIER_SHA256", rje: "7.3", url: "https://github.com/coursier/coursier/releases/download/v2.1.26/coursier.jar", want: csNone},
		{name: "before 6.10, the checksum is its own", rje: "6.9", url: "https://github.com/coursier/coursier/releases/download/v2.1.26/coursier.jar", sum: "abc", want: csNone},
		{name: "no version in the URL", rje: "7.3", url: "https://mirror.example/latest/coursier.jar", sum: "abc", want: csNone, warning: "COURSIER_URL names no coursier version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rc := ""
			if tc.url != "" {
				rc += "common --repo_env=COURSIER_URL=" + tc.url + "\n"
			}
			if tc.sum != "" {
				rc += "common --repo_env=COURSIER_SHA256=" + tc.sum + "\n"
			}
			writeFiles(t, dir, map[string]string{".bazelrc": rc, ".bazelversion": "8.4.2\n"})
			opts := Options{Tool: "bazel", ProjectDir: dir, HomeDir: t.TempDir(), Build: &model.BuildConfig{RulesJVMExternal: tc.rje}}
			b := newBazelSetup(opts, opts.HomeDir)
			s := &settings{bazel: b}
			cs, name, ok := coursierFor("bazel", toolCoursierVersion(opts, s), b.rje, true, "")
			if !ok || cs != tc.want || tc.name2 != "" && name != tc.name2 {
				t.Errorf("%v %q, want %v %q", cs, name, tc.want, tc.name2)
			}
			if got := strings.Join(b.warnings, "\n"); tc.warning == "" && got != "" || !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
	if !coursierHTTPSOnly("bazel", "2.1.27", "") || coursierHTTPSOnly("bazel", "2.1.26", "") || coursierHTTPSOnly("bazel", "", "") {
		t.Error("https-only default of an overriding coursier")
	}
}

// withTest is files with a test command in OTHER/tbin.
// with is files and more.
func with(files, more map[string]string) map[string]string {
	out := maps.Clone(files)
	maps.Copy(out, more)
	return out
}

func withTest(files map[string]string) map[string]string {
	out := maps.Clone(files)
	out["OTHER/tbin/test"], out["OTHER/tbin/test.exe"] = "", ""
	return out
}

// repository_ctx.which, as Bazel 8.0.0 implements it
// (StarlarkBaseExternalContext.which): absolute PATH entries only, an
// executable file of the bare name, then with OsUtils.executableExtension
// (".exe" on Windows, nothing else) (#44).
func TestBazelWhich(t *testing.T) {
	dir := t.TempDir()
	put := func(sub, name string, mode os.FileMode) string {
		d := filepath.Join(dir, sub)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name), nil, mode); err != nil {
			t.Fatal(err)
		}
		return d
	}
	exe := put("exe", "test", 0o755)
	plain := put("plain", "test", 0o644)
	// Only the owner's bit counts (Bazel 8.0.0 UnixFileSystem) (#50).
	group := put("group", "test", 0o654)
	if err := os.Chmod(filepath.Join(group, "test"), 0o654); err != nil {
		t.Fatal(err)
	}
	cmd := put("cmd", "test.cmd", 0o755)
	winExe := put("winexe", "test.exe", 0o755)
	put("rel", "test", 0o755)
	t.Chdir(dir)
	for _, tc := range []struct {
		goos, path string
		want       bool
	}{
		{"linux", exe, true},
		{"linux", plain, false},
		{"linux", group, false},
		{"linux", group + string(filepath.ListSeparator) + exe, true},
		{"linux", "rel", false},
		{"linux", winExe, false},
		{"windows", cmd, false},
		{"windows", winExe, true},
		{"windows", exe, true},
		{"windows", "rel", false},
	} {
		if tc.goos != "windows" && runtime.GOOS == "windows" {
			continue // no executable bits
		}
		sep := string(filepath.ListSeparator)
		if got := bazelWhich(tc.path+sep, "test", tc.goos); got != tc.want {
			t.Errorf("%s %s: %v", tc.goos, tc.path, got)
		}
	}
}

// Bazel's output base, where rules_jvm_external looks for the embedded
// java, as Bazel 8.0.0 finds it (blaze.cc, startup_options.cc,
// blaze_util_linux.cc, blaze_util_darwin.cc, GetHashedBaseDir) (#44).
func TestBazelOutputBase(t *testing.T) {
	ws := t.TempDir()
	real, _ := filepath.EvalSymlinks(ws)
	sum := md5.Sum([]byte(real))
	hash := hex.EncodeToString(sum[:])
	abs := func(p string) string { return filepath.Join(ws, p) }
	for _, tc := range []struct {
		name, goos string
		env        map[string]string
		lines      []bazelrcLine
		want       string
	}{
		{"Linux", "linux", map[string]string{"HOME": "/h", "USER": "u"}, nil, filepath.Join("/h", ".cache", "bazel", "_bazel_u", hash)},
		{"XDG_CACHE_HOME", "linux", map[string]string{"HOME": "/h", "USER": "u", "XDG_CACHE_HOME": "/x"}, nil, filepath.Join("/x", "bazel", "_bazel_u", hash)},
		{"macOS", "darwin", map[string]string{"HOME": "/h", "USER": "u"}, nil, filepath.Join("/var/tmp", "_bazel_u", hash)},
		{"TEST_TMPDIR", "darwin", map[string]string{"USER": "u", "TEST_TMPDIR": "/t"}, nil, filepath.Join("/t", "_bazel_u", hash)},
		{"--output_user_root", "linux", map[string]string{"HOME": "/h", "USER": "u"}, []bazelrcLine{{command: "startup", args: []string{"--output_user_root=r"}}}, filepath.Join(ws, "r", hash)},
		{"the last --output_base, relative to the workspace", "linux", map[string]string{"USER": "u"},
			[]bazelrcLine{{command: "startup", args: []string{"--output_base=/a"}}, {command: "build", args: []string{"--output_base=/b"}}, {command: "startup", args: []string{"--output_base", "ob"}}}, abs("ob")},
		{"Windows: not known", "windows", map[string]string{"HOME": "/h", "USER": "u"}, nil, ""},
		{"Windows: --output_base", "windows", nil, []bazelrcLine{{command: "startup", args: []string{"--output_base=o"}}}, abs("o")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bazelOutputBase(ws, &bazelrc{lines: tc.lines}, func(n string) string { return tc.env[n] }, tc.goos)
			if got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}

func expandsTooMuch(t *testing.T, last string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("build --config=c0\n")
	for i := range 40 {
		fmt.Fprintf(&b, "build:c%d --config=c%d --config=c%d\n", i, i+1, i+1)
	}
	b.WriteString(last)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelrc": b.String()})
	rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "")
	done := make(chan struct{})
	go func() {
		rc.repoEnv(9, func(string) (string, bool) { return "", false })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the expansion does not end")
	}
	if !strings.Contains(rc.stop, "jvmup stops: the .bazelrc configs expand to more than 65536 options") {
		t.Errorf("stop %q", rc.stop)
	}
}

// try-import-if-bazel-version imports where it stands when the Bazel
// version meets the condition (checked with a repository rule that prints
// its environment on Bazel 9.3.3: >=9.0.0 and ~9.3 import, ~8, !=9.3.3
// and <9.3.3-rc1 do not; Bazel 8.9.0 has it too, 7.0.2 and 7.1.2 ignore
// the line, even with a condition they cannot read).
func TestBazelrcConditionalImport(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".bazelrc": "build --config=corp\nbuild:corp --repo_env=K=k\n" +
			"try-import-if-bazel-version >=9.0.0 %workspace%/sub/ge9.rc\n" +
			"try-import-if-bazel-version ~8 %workspace%/sub/eq8.rc\n" +
			"try-import-if-bazel-version ~9.3 %workspace%/sub/t93.rc\n" +
			"try-import-if-bazel-version !=9.3.3 %workspace%/sub/ne.rc\n" +
			"try-import-if-bazel-version <9.3.3-rc1 %workspace%/sub/pre.rc\n" +
			"try-import-if-bazel-version >=9.0.0 %workspace%/sub/missing.rc\n",
		"sub/ge9.rc": "build:corp --repo_env=G=ge9\n",
		"sub/eq8.rc": "build --repo_env=H=eq8\n",
		"sub/t93.rc": "build --repo_env=I=t93\n",
		"sub/ne.rc":  "build --repo_env=J=ne\n",
		"sub/pre.rc": "build --repo_env=J=pre\n",
	})
	lookup := func(string) (string, bool) { return "", false }
	for version, want := range map[string]map[string]string{
		"9.3.3": {"G": "ge9", "I": "t93"},
		"8.9.0": {"H": "eq8", "J": "pre"},
		// Before 8.7.0 Bazel ignores the lines (checked with 7.1.2).
		"8.6.0": {},
		"7.1.2": {},
	} {
		rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, version)
		env := rc.repoEnv(9, lookup)
		if rc.stop != "" {
			t.Errorf("%s: stop %q", version, rc.stop)
		}
		for _, k := range []string{"G", "H", "I", "J"} {
			if got, _ := env(k); got != want[k] {
				t.Errorf("%s: %s = %q, want %q", version, k, got, want[k])
			}
		}
	}
	// Not exact (Bazelisk's 8.x, latest, or none set): the imported file
	// could set HOME, a proxy or credentials, so jvmup stops when it
	// exists, and goes on when it does not (a try-import).
	// A commit (whose first digit is no major version) too.
	for _, version := range []string{"", "8.x", "latest", "7a3f0c1d2e4b5a6978897a6b5c4d3e2f1a0b9c8d", "fork/8.x"} {
		rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, version)
		rc.repoEnv(9, lookup)
		if !strings.HasPrefix(rc.stop, "jvmup stops: ") || !strings.Contains(rc.stop, "try-import-if-bazel-version >=9.0.0 %workspace%/sub/ge9.rc may apply, and the exact Bazel version is not known") {
			t.Errorf("%q: stop %q", version, rc.stop)
		}
	}
	writeFiles(t, dir, map[string]string{".bazelrc": "build --repo_env=K=k\ntry-import-if-bazel-version >=9.0.0 %workspace%/sub/missing.rc\n"})
	rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "8.x")
	if got, _ := rc.repoEnv(9, lookup)("K"); got != "k" || rc.stop != "" || len(rc.warnings) > 0 {
		t.Errorf("missing file: K = %q, stop %q, warnings %q", got, rc.stop, rc.warnings)
	}
	// A Bazel 7 series has no conditional import at all (checked with
	// 7.0.2, 7.1.2 and 7.7.3, the latest 7).
	writeFiles(t, dir, map[string]string{".bazelrc": "build --config=corp\ntry-import-if-bazel-version >=9.0.0 %workspace%/sub/ge9.rc\n"})
	rc = readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "7.x")
	rc.repoEnv(9, lookup)
	if rc.stop != "Bazel stops: Config value 'corp' is not defined in any .rc file" {
		t.Errorf("7.x: stop %q", rc.stop)
	}
	rc = readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "9.3.3")
	if got, _ := rc.repoEnv(9, lookup)("G"); got != "ge9" || rc.stop != "" {
		t.Errorf("9.3.3: G = %q, stop %q", got, rc.stop)
	}
}

// Bazel reads a file each time an import names it; jvmup reads at most
// maxBazelrcFiles files and maxBazelrcBytes bytes, and a long chain of
// configs takes linear time (40,000 configs took 27 s when each step
// copied its ancestors and scanned every line).
func TestBazelrcBudgets(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for range 2000 {
		b.WriteString("import %workspace%/big.rc\n")
	}
	writeFiles(t, dir, map[string]string{".bazelrc": b.String(), "big.rc": "build --repo_env=X=1\n"})
	rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "")
	if !strings.Contains(rc.stop, "jvmup stops: the .bazelrc files import more than 1000 files") {
		t.Errorf("stop %q", rc.stop)
	}
	writeFiles(t, dir, map[string]string{".bazelrc": strings.Repeat("import %workspace%/big.rc\n", 100), "big.rc": "# " + strings.Repeat("x", 1<<20) + "\n"})
	rc = readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "")
	if !strings.Contains(rc.stop, "jvmup stops: the .bazelrc files hold more than 64 MiB") {
		t.Errorf("stop %q", rc.stop)
	}
	b.Reset()
	b.WriteString("build --config=c0\n")
	const n = 40000
	for i := range n {
		fmt.Fprintf(&b, "build:c%d --config=c%d\n", i, i+1)
	}
	fmt.Fprintf(&b, "build:c%d --repo_env=X=deep\n", n)
	writeFiles(t, dir, map[string]string{".bazelrc": b.String()})
	start := time.Now()
	rc = readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir, "")
	got, _ := rc.repoEnv(9, func(string) (string, bool) { return "", false })("X")
	if got != "deep" || rc.stop != "" {
		t.Errorf("X = %q, stop %q", got, rc.stop)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("a chain of %d configs took %v", n, d)
	}
}

// A Bazelisk commit (or latest-N) does not tell the Bazel major version,
// which decides whether --action_env reaches the repository rule (before
// 9) and how non-ASCII values and ~/.netrc pass (before 8): jvmup stops
// where that changes what the lookups would read.
func TestBazelUnknownVersion(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC", "COURSIER_OPTS")
	const commit = "7a3f0c1d2e4b5a6978897a6b5c4d3e2f1a0b9c8d"
	for _, tc := range []struct {
		name, version, rc, netrc, proxy, stop string
	}{
		{name: "--action_env and a commit", version: commit, rc: "build --action_env=HOME=/legacy\n",
			stop: "jvmup stops: --action_env sets the repository environment before Bazel 9 only, and the Bazel version \"" + commit + "\" is not known"},
		{name: "--action_env and latest-1", version: "latest-1", rc: "build --action_env=HOME=/legacy\n", stop: "jvmup stops: --action_env"},
		{name: "--action_env with the flag that decides it", version: commit, rc: "build --action_env=HOME=/legacy --incompatible_repo_env_ignores_action_env\n"},
		{name: "--action_env and 8.x", version: "8.x", rc: "build --action_env=HOME=/legacy\n"},
		{name: "no --action_env", version: commit, rc: "build --repo_env=X=1\n"},
		{name: "a non-ASCII proxy", version: commit, proxy: "http://usér:p@proxy.example:3128",
			stop: "jvmup stops: http_proxy is not ASCII"},
		{name: "a non-ASCII proxy on 8.x", version: "8.x", proxy: "http://usér:p@proxy.example:3128"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			if tc.proxy != "" {
				t.Setenv("http_proxy", tc.proxy)
			} else {
				unsetEnv(t, "http_proxy")
			}
			writeFiles(t, dir, map[string]string{".bazelversion": tc.version + "\n", ".bazelrc": tc.rc})
			b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
			if !strings.HasPrefix(b.stop, tc.stop) || tc.stop == "" && b.stop != "" {
				t.Errorf("stop %q, want %q", b.stop, tc.stop)
			}
		})
	}
	// A non-ASCII ~/.netrc: Bazel 7 reads it as ISO-8859-1.
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	unsetEnv(t, "http_proxy")
	writeFiles(t, home, map[string]string{".netrc": "machine a.example login u password pé\n"})
	writeFiles(t, dir, map[string]string{".bazelversion": commit + "\n"})
	b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
	if _, stop := b.coursierNetrc(); !strings.HasPrefix(stop, "jvmup stops: ~/.netrc is not ASCII") {
		t.Errorf("netrc stop %q", stop)
	}
}

// A version selector jvmup cannot read is shown without the user
// information of a URL in it, in each message that names it (#69).
func TestBazelUnknownVersionRedacted(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC", "COURSIER_OPTS", "BAZELRC")
	// A scheme-relative URL is an absolute path to Bazelisk, a local Bazel
	// binary of a version jvmup cannot tell.
	testBazelUnknownVersionRedacted(t, "//user:Secr3tPw69@repo.example/bazel", `"//repo.example/bazel"`)
	// Any other URL has more than one slash: Bazelisk stops (#94).
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelversion": "https://user:Secr3tPw69@repo.example/bazel\n"})
	b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, t.TempDir())
	if want := `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "https://repo.example/bazel", ` +
		"could not parse version with more than one slash"; b.stop != want {
		t.Errorf("stop %q, want %q", b.stop, want)
	}
}

func testBazelUnknownVersionRedacted(t *testing.T, version, shown string) {
	check := func(what, msg, prefix string) {
		t.Helper()
		if !strings.HasPrefix(msg, prefix) || strings.Contains(msg, "Secr3tPw69") || !strings.Contains(msg, shown) {
			t.Errorf("%s: %q, want %q... with %s", what, msg, prefix, shown)
		}
	}
	setup := func(t *testing.T, files map[string]string) (home, dir string) {
		home, dir = t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		files[".bazelversion"] = version + "\n"
		writeFiles(t, dir, files)
		return home, dir
	}

	t.Run("a non-ASCII variable", func(t *testing.T) {
		t.Setenv("http_proxy", "http://usér:p@proxy.example:3128")
		home, dir := setup(t, map[string]string{})
		b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
		check("stop", b.stop, "jvmup stops: http_proxy is not ASCII")
	})
	t.Run("a non-ASCII ~/.netrc", func(t *testing.T) {
		home, dir := setup(t, map[string]string{})
		writeFiles(t, home, map[string]string{".netrc": "machine a.example login u password pé\n"})
		b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
		_, stop := b.coursierNetrc()
		check("netrc stop", stop, "jvmup stops: ~/.netrc is not ASCII")
	})
	t.Run("--action_env", func(t *testing.T) {
		home, dir := setup(t, map[string]string{".bazelrc": "build --action_env=HOME=/legacy\n"})
		b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
		check("stop", b.stop, "jvmup stops: --action_env")
	})
	t.Run("try-import-if-bazel-version", func(t *testing.T) {
		home, dir := setup(t, map[string]string{".bazelrc": "try-import-if-bazel-version >=9.0.0 %workspace%/ge9.rc\n", "ge9.rc": "build --repo_env=G=g\n"})
		b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
		check("stop", b.stop, "jvmup stops: ")
	})
	t.Run("BAZELRC", func(t *testing.T) {
		home, dir := setup(t, map[string]string{"env.bazelrc": "build --repo_env=E=e\n"})
		t.Setenv("BAZELRC", "env.bazelrc")
		b := newBazelSetup(Options{ProjectDir: dir, Tool: "bazel"}, home)
		check("uncertain", strings.Join(b.uncertain, "\n"), "BAZELRC is set")
	})
}

// Bazelisk 1.31.0 reads the nearest .bazelversion and .bazeliskrc only,
// and an empty .bazelversion falls through to USE_BAZEL_FALLBACK_VERSION.
// TestMain therefore puts empty ones at the top of the temporary folder:
// files of the developer's above it stay out of every test (#69).
func TestBazelVersionStopsAtTheTempRoot(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	for _, name := range []string{".bazelversion", ".bazeliskrc"} {
		file := findUp(dir, name)
		if data, err := os.ReadFile(file); file == "" || err != nil || len(data) != 0 || filepath.Dir(file) != os.TempDir() {
			t.Errorf("%s: %q (%q, %v), want an empty file in %q", name, file, data, err, os.TempDir())
		}
	}
	none := func(string) (string, bool) { return "", false }
	writeFiles(t, dir, map[string]string{".bazelversion": "7.4.1\n", ".bazeliskrc": "USE_BAZEL_VERSION=8.x\n",
		"sub/.bazelversion": "\n", "sub/.bazeliskrc": "# none\n"})
	if v, stop, warning := bazelVersion(filepath.Join(dir, "sub"), home, none); v != "" || stop != "" || warning != "" {
		t.Errorf("version %q, stop %q, warning %q", v, stop, warning)
	}
}

// Bazel reads always lines from 6.3; older releases skip them (checked
// with Bazel 5.4.1, 6.0.0, 6.1.2 and 6.2.0, which run with an option they
// do not know in an always line, and 6.5.0 and 7.0.2, which stop at it;
// #171).
func TestBazelOptionsAlwaysLines(t *testing.T) {
	unsetEnv(t, "USE_BAZEL_FALLBACK_VERSION")
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{".bazelrc": "always --lockfile_mode=error\ncommon --enable_bzlmod\n"})
	for v, always := range map[string]bool{
		"5.4.1": false, "5.x": false, "6.0.0": false, "6.2.1": false, "6.2.0rc1": false, "fork/6.1.0": false,
		"6.3.0": true, "6.x": true, "7.0.2": true, "9.3.3": true, "latest": true, "a/b/c": true,
		"0.29.1": false, "0.x": false, "": true,
	} {
		t.Setenv("USE_BAZEL_VERSION", v)
		options, _, _ := BazelOptions(dir, home)
		want := []string{"--enable_bzlmod"}
		if always {
			want = []string{"--lockfile_mode=error", "--enable_bzlmod"}
		}
		if !slices.Equal(options, want) {
			t.Errorf("Bazel %s: %q, want %q", v, options, want)
		}
	}
}

// What rules_jvm_external takes from the user or password is hidden, for
// both variables; what is written after the last @ is kept (#115, #158).
func TestHideRJEProxyHost(t *testing.T) {
	for _, tc := range []struct{ rje, value, host, port string }{
		{"6.7", "http://proxy.example:3128", "proxy.example", "3128"},
		{"6.7", "http://u:p@proxy.example:3128", "proxy.example", "3128"},
		{"6.7", "http://u:p@proxy.example:0xC38", "proxy.example", "0xC38"},
		{"6.7", "http://u:p@proxy.example:3128/", "proxy.example", "3128"},
		// The JVM reads #BEEF as a hexadecimal number (#216).
		{"6.7", "http://u:p@proxy.example:#BEEF", "proxy.example", "#BEEF"},
		{"6.7", "http://u:#BEEF/x@proxy.example:3128", "proxy.example", cutProxyPort},
		{"6.7", "http://u:#BEEF/x@proxy.example#y", "proxy.example#y", cutProxyPort},
		{"6.7", "http://u:p@proxy.example", "proxy.example", ""},
		{"6.7", "http://u:40417/x@proxy.example:3128", "proxy.example", cutProxyPort},
		{"6.7", "http://proxy.example:0xBEEF/x@proxy.example:3128", "proxy.example", cutProxyPort},
		{"6.7", "http://u:#BEEF/x@proxy.example", "proxy.example", cutProxyPort},
		{"6.7", "http://u:40417/x@", "", cutProxyPort},
		// Before 2.9 the port is all that follows the first colon: no number.
		{"2.8", "http://u:p@proxy.example:3128", "http://u:p@proxy.example:3128", "p@proxy.example:3128"},
	} {
		for _, scheme := range []string{"http", "https"} {
			env := func(k string) (string, bool) { return tc.value, k == scheme+"_proxy" }
			props := map[string]jvmProperty{}
			if err := rjeProxyProperties(props, env, tc.rje); err != nil {
				t.Fatal(err)
			}
			hideRJEProxyHost(props, env)
			if h, p := props[scheme+".proxyHost"].value, props[scheme+".proxyPort"].value; h != tc.host || p != tc.port {
				t.Errorf("%s %s_proxy=%s: host %q port %q, want %q and %q", tc.rje, scheme, tc.value, h, p, tc.host, tc.port)
			}
		}
	}
}
