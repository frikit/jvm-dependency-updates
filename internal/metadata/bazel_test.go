package metadata

import (
	"crypto/md5"
	"encoding/hex"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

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
	client := map[string]string{"FOO": "client", "BAR": "clientbar"}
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, home := filepath.Join(ws, tc.name), filepath.Join(home, tc.name)
			files := map[string]string{".bazelrc": tc.workspace}
			for k, v := range tc.other {
				files[k] = v
			}
			writeFiles(t, ws, files)
			writeFiles(t, home, map[string]string{".bazelrc": tc.home})
			rc := readBazelrc([]string{filepath.Join(ws, "missing-system.bazelrc"), filepath.Join(ws, ".bazelrc"), filepath.Join(home, ".bazelrc")}, ws)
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
	t.Run("missing import and cycles", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".bazelrc": "import %workspace%/nope.bazelrc\nimport %workspace%/.bazelrc\nbuild --config=a\nbuild:a --config=a\n"})
		rc := readBazelrc([]string{filepath.Join(dir, ".bazelrc")}, dir)
		rc.repoEnv(9, lookup)
		got := strings.Join(rc.warnings, "\n")
		for _, want := range []string{"nope.bazelrc cannot be read", "imports itself", "--config=a expands itself"} {
			if !strings.Contains(got, want) {
				t.Errorf("warnings %q, want %q", got, want)
			}
		}
	})
}

func TestBazelVersion(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	env := map[string]string{}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	if v := bazelVersion(dir, home, lookup); v != "" {
		t.Errorf("none: %q", v)
	}
	writeFiles(t, dir, map[string]string{".bazelversion": " 7.4.1 \n8.0.0\n"})
	if v := bazelVersion(dir, home, lookup); v != "7.4.1" {
		t.Errorf(".bazelversion: %q", v)
	}
	writeFiles(t, home, map[string]string{".bazeliskrc": "BAZELISK_BASE_URL=x\nUSE_BAZEL_VERSION=8.x\n"})
	if v := bazelVersion(dir, home, lookup); v != "8.x" {
		t.Errorf("home .bazeliskrc: %q", v)
	}
	writeFiles(t, dir, map[string]string{".bazeliskrc": "USE_BAZEL_VERSION=6.5.0\n"})
	if v := bazelVersion(dir, home, lookup); v != "6.5.0" {
		t.Errorf("workspace .bazeliskrc: %q", v)
	}
	env["USE_BAZEL_VERSION"] = "fork/9.1.0"
	if v := bazelVersion(dir, home, lookup); v != "fork/9.1.0" {
		t.Errorf("USE_BAZEL_VERSION: %q", v)
	}
	for v, want := range map[string]int{"7.4.1": 7, "8.x": 8, "fork/7.1.0rc1": 7, "latest": 0, "": 0, "latest-1": 0, "10.0.0-pre.1": 10} {
		if got := bazelMajor(v); got != want {
			t.Errorf("bazelMajor(%q) = %d, want %d", v, got, want)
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
		"SCALA_CLI_CONFIG", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "COURSIER_OPTS", "COURSIER_MIRRORS", "COURSIER_EXTRA_MIRRORS",
		"COURSIER_CONFIG_DIR", "USE_BAZEL_VERSION", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "LOCALAPPDATA", "JAVA_HOME", "RJE_COURSIER_USE_JAVA_HOME")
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
		{name: "coursier on Bazel 7: UTF-8 read as ISO-8859-1", files: map[string]string{".bazelversion": "7.7.3"}, env: map[string]string{"http_proxy": "http://usér:päss@127.0.0.1:3128"}, u: plain,
			want: "http://us%C3%83%C2%A9r:p%C3%83%C2%A4ss@127.0.0.1:3128 from -Dhttp.proxyHost (http_proxy, through rules_jvm_external)"},
		{name: "coursier on Bazel 8: unchanged", files: map[string]string{".bazelversion": "8.9.0"}, env: map[string]string{"http_proxy": "http://usér:päss@127.0.0.1:3128"}, u: plain,
			want: "http://us%C3%A9r:p%C3%A4ss@127.0.0.1:3128 from -Dhttp.proxyHost (http_proxy, through rules_jvm_external)"},
		// The JDK coursier runs in (_java_path in coursier.bzl of 6.7, 6.8
		// and 7.3) (#44).
		{name: "coursier 6.7: JAVA_HOME's net.properties", rje: "6.7", env: map[string]string{"JAVA_HOME": "OTHER"}, files: jdk, u: central, want: fromJDK},
		{name: "coursier 6.7: the java on PATH", rje: "6.7", env: map[string]string{"PATH": "OTHER/bin"}, files: jdk, u: central, want: fromJDK},
		{name: "coursier 6.8: Bazel's embedded JDK", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"}, files: withTest(jdk), u: central, want: ""},
		// rules_jvm_external looks for the embedded java with test (#44).
		{name: "coursier 6.8: no test on PATH, JAVA_HOME", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER"}, files: jdk, u: central, want: fromJDK},
		// ... and test -f ../bazel_tools/jdk/bin/java in the output base,
		// which a Bazel without a JDK (bazel_nojdk) lacks (6.8
		// coursier.bzl L243-256) (#44).
		{name: "coursier 6.8: no embedded java, JAVA_HOME", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"},
			files: with(withTest(jdk), map[string]string{".bazelrc": "startup --output_base=OTHER/ob\n", "OTHER/ob/external/bazel_tools/BUILD": ""}), u: central, want: fromJDK},
		{name: "coursier 6.8: an output base without bazel_tools yet", rje: "6.8", env: map[string]string{"JAVA_HOME": "OTHER", "PATH": "OTHER/tbin"},
			files: with(withTest(jdk), map[string]string{".bazelrc": "startup --output_base=OTHER/ob\n", "OTHER/ob/server/x": ""}), u: central, want: ""},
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
	} {
		t.Run(tc.name, func(t *testing.T) {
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
					if strings.HasPrefix(rest, "tbin/") {
						os.Chmod(filepath.Join(other, rest), 0o755)
					}
				} else {
					writeFiles(t, dir, map[string]string{name: content})
				}
			}
			for k, v := range tc.env {
				t.Setenv(k, fix(v))
			}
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
