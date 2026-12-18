package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The coursier version of each tool (toolCoursier) gives the same 408 and
// 429 answer as its retry behaviour (coursierFor): coursier before 2.1.26
// sends held-back credentials after them, and retries neither (#104).
func TestToolCoursierMatchesRetryClass(t *testing.T) {
	for _, tc := range []struct{ tool, version, rje, pinned string }{
		{"mill", "0.12.17", "", ""}, {"mill", "1.0.6", "", ""}, {"mill", "1.1.0-native", "", ""}, {"mill", "1.1.10-jvm", "", ""},
		{"mill", "1.3.0-M1", "", ""}, {"mill", "1.3.1", "", ""}, {"mill", "1.4.1", "", ""}, {"mill", "", "", ""},
		{"sbt", "1.9.9", "", ""}, {"sbt", "1.11.7", "", ""}, {"sbt", "1.13.1", "", ""}, {"sbt", "1.13.2", "", ""}, {"sbt", "1.14.0", "", ""},
		{"sbt", "2.0.0-M5", "", ""}, {"sbt", "2.0.0", "", ""}, {"sbt", "2.0.9", "", ""}, {"sbt", "2.0.10", "", ""}, {"sbt", "2.1.3", "", ""}, {"sbt", "", "", ""},
		{"scala-cli", "1.4.3", "", ""}, {"scala-cli", "1.10.1", "", ""}, {"scala-cli", "1.14.0", "", ""}, {"scala-cli", "1.17.1", "", ""},
		{"scala-cli", "1.18.0", "", ""}, {"scala-cli", "1.19.0", "", ""}, {"scala-cli", "1.20.0", "", ""}, {"scala-cli", "", "", ""},
		{"bleep", "", "", ""},
		{"pants", "2.30.0", "", ""}, {"pants", "2.31.0", "", ""}, {"pants", "2.31.0", "", "2.1.27"}, {"pants", "2.31.0", "", "2.1.25-M26"}, {"pants", "", "", ""},
		{"bazel", "", "6.6", ""}, {"bazel", "", "7.2", ""}, {"bazel", "", "", ""}, {"bazel", "2.1.27", "7.2", ""}, {"bazel", "2.1.25-M24", "7.2", ""},
	} {
		v, ok := toolCoursier(tc.tool, tc.version, tc.rje, true, tc.pinned)
		cs, _, csOK := coursierFor(tc.tool, tc.version, tc.rje, true, tc.pinned)
		if !ok || !csOK || coursierBefore(v, "2.1.26") != (cs != cs226) {
			t.Errorf("%s %s (%s %s): coursier %q (%v), retry class %v", tc.tool, tc.version, tc.rje, tc.pinned, v, ok, cs)
		}
	}
	if _, ok := toolCoursier("bazel", "", "7.2", false, ""); ok {
		t.Error("Bazel's maven resolver: a coursier")
	}
	if _, ok := toolCoursier("gradle", "9.9.4", "", true, ""); ok {
		t.Error("Gradle: a coursier")
	}
	// The thresholds of the credentials: 2.1.26 for the hops and 408/429,
	// 2.1.27 for the host match and the inline grammar.
	for _, tc := range []struct {
		tool, version string
		hops, host    bool
	}{
		{"mill", "1.1.10", true, true}, {"mill", "1.3.1", false, true}, {"mill", "1.4.1", false, false},
		{"scala-cli", "1.17.1", true, true}, {"scala-cli", "1.19.0", false, true}, {"scala-cli", "1.20.0", false, false},
		{"bleep", "", false, true}, {"sbt", "1.13.1", true, true}, {"sbt", "1.13.2", false, false}, {"sbt", "2.1.0", false, true},
	} {
		v, _ := toolCoursier(tc.tool, tc.version, "", true, "")
		if coursierBefore(v, "2.1.26") != tc.hops || coursierBefore(v, "2.1.27") != tc.host {
			t.Errorf("%s %s: coursier %q", tc.tool, tc.version, v)
		}
	}
}

// Every coursier tool's coursier before 2.1.26 holds an entry it picks at
// a 4xx back for one more request, and asks once more when a 4xx names a
// realm it had not seen; every coursier compares the host in the same
// case and, before 2.1.27, as written, and reads no inline line with a
// scheme or a port (observed with Mill 1.1.10 and 1.4.1 against a logging
// repository) (#104).
func TestCoursierToolsByVersion(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	const auth = "Basic dTpw"
	for _, tc := range []struct {
		name, tool, version string
		coursier            string // {host} is 127.0.0.1:<port>, {port} the port
		props               string // the host of an entry of credentials.properties
		localhost           bool   // the repository's URL names localhost
		status              int
		want                []string
		err                 string
	}{
		{"Mill 1.1.10: a realm's entry after one more request", "mill", "1.1.10", "127.0.0.1(Realm) u:p", "", false, 401, []string{"", "", auth}, ""},
		{"Mill 1.4.1: a realm's entry at once", "mill", "1.4.1", "http://{host}(Realm) u:p", "", false, 401, []string{"", auth}, ""},
		{"Mill 1.1.10: a 408 releases it", "mill", "1.1.10", "127.0.0.1 u:p", "", false, 408, []string{"", auth}, ""},
		{"Mill 1.1.10: nothing to send, one more request", "mill", "1.1.10", "x.example a:b", "", false, 401, []string{"", ""}, ""},
		{"Mill 1.1.10: host:port in credentials.properties never matches", "mill", "1.1.10", "", "{host}", false, 404, []string{"", ""}, ""},
		{"Mill 1.4.1: host:port in credentials.properties matches", "mill", "1.4.1", "", "http://{host}", false, 404, []string{"", auth}, ""},
		{"Mill 1.1.10: a line with a port drops the value", "mill", "1.1.10", "{host} x:y\n127.0.0.1 u:p", "", false, 401, []string{"", ""},
			"COURSIER_CREDENTIALS ignored: an entry has a scheme or a port, which coursier before 2.1.27 does not read"},
		{"Mill 1.1.10: a line with a scheme drops the value", "mill", "1.1.10", "http://localhost x:y\n127.0.0.1 u:p", "", false, 401, []string{"", ""},
			"COURSIER_CREDENTIALS ignored"},
		{"Mill 1.1.10: the host in another case", "mill", "1.1.10", "LOCALHOST u:p", "", true, 401, []string{"", ""}, ""},
		{"Mill 1.1.10: the host in the same case", "mill", "1.1.10", "localhost u:p", "", true, 401, []string{"", auth}, ""},
		{"Mill 1.4.1: the host in another case", "mill", "1.4.1", "http://LOCALHOST:{port} u:p", "", true, 401, []string{""}, ""},
		{"Mill 1.4.1: the host in the same case", "mill", "1.4.1", "http://localhost:{port} u:p", "", true, 401, []string{"", auth}, ""},
		{"scala-cli 1.19.0: host:port never matches", "scala-cli", "1.19.0", "127.0.0.1:{port} u:p", "", false, 404, []string{"", ""}, ""},
		{"scala-cli 1.19.0: a bare host does", "scala-cli", "1.19.0", "127.0.0.1 u:p", "", false, 404, []string{"", auth}, ""},
		{"bleep: host:port never matches", "bleep", "", "", "{host}", false, 404, []string{"", ""}, ""},
		{"bleep: a bare host does, over http", "bleep", "", "", "127.0.0.1", false, 404, []string{"", auth}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			s, seen := heldServer(t, tc.status)
			hostPort := strings.TrimPrefix(s.URL, "http://")
			_, port, _ := strings.Cut(hostPort, ":")
			r := strings.NewReplacer("{host}", hostPort, "{port}", port)
			if tc.props != "" {
				unsetEnv(t, "COURSIER_CREDENTIALS")
				dir := t.TempDir()
				writeFiles(t, dir, map[string]string{"credentials.properties": "r.host=" + r.Replace(tc.props) + "\nr.username=u\nr.password=p\n"})
				t.Setenv("COURSIER_CONFIG_DIR", dir)
			} else {
				t.Setenv("COURSIER_CREDENTIALS", r.Replace(tc.coursier))
			}
			repoURL := s.URL
			if tc.localhost {
				repoURL = strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Concurrency: 1})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repoURL}, "org.example", "lib")
			var got []string
			for _, a := range seen() {
				if strings.Contains(a, "dTpw") {
					a = auth
				}
				got = append(got, a)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
		})
	}
}

// sbt 1.13.2 retries a 408 or 429 without its credentials (coursier
// 2.1.26's retries in lm-coursier-shaded 2.1.16), 1.13.1 sends them after
// it; scalafmt-dynamic's coursier (2.1.24) sends coursier's own after a 429
// under any sbt (observed with sbt 1.13.1 and 1.13.2 against a logging
// repository; scalafmt-dynamic from its coursier's sources) (#104).
func TestRetryableReleaseByReader(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	const auth = "Basic dTpw"
	sbtCred := []model.Credential{{Host: "127.0.0.1", Username: "u", Password: "p", Source: "sbt's credentials", Optional: true}}
	for _, tc := range []struct {
		name, version, client string
		status                int
		want                  []string
	}{
		{"sbt 1.13.1: after a 429", "1.13.1", "", 429, []string{"", auth}},
		{"sbt 1.13.2: a 408 is retried without them", "1.13.2", "", 408, []string{"", "", "", "", ""}},
		{"sbt 1.14.0: a 408 is retried without them", "1.14.0", "", 408, []string{"", "", "", "", ""}},
		{"scalafmt-dynamic under sbt 2.1.3: after a 429", "2.1.3", model.ClientScalafmtDynamic, 429, []string{"", auth}},
		{"scalafmt-dynamic under sbt 1.13.2: after a 408", "1.13.2", model.ClientScalafmtDynamic, 408, []string{"", auth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			t.Setenv("COURSIER_CREDENTIALS", "127.0.0.1 u:p")
			s, seen := heldServer(t, tc.status)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: tc.version, Concurrency: 1,
				Build: &model.BuildConfig{Credentials: sbtCred}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL, Client: tc.client}, "org.example", "lib")
			var got []string
			for _, a := range seen() {
				if strings.Contains(a, "dTpw") {
					a = auth
				}
				got = append(got, a)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// sbt's coursier and Ivy compare the host of sbt's credentials in the
// same case, which the export keeps: an entry for LOCALHOST does not go to
// localhost, from a credentials file of ~/.sbt either, and a 401 says why
// (observed with sbt 1.13.1 and 1.13.2, coursier and Ivy, against a
// logging repository) (#104).
func TestSbtHostCase(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	for _, version := range []string{"1.13.1", "1.13.2"} {
		for _, client := range []string{"", model.ClientIvy} {
			for _, host := range []string{"LOCALHOST", "localhost"} {
				for _, file := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s %s %s file=%v", version, client, host, file), func(t *testing.T) {
						fakeRetryClock(t)
						s, seen := heldServer(t, 401)
						repoURL := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
						home := t.TempDir()
						var creds []model.Credential
						if file {
							writeFile(t, filepath.Join(home, ".sbt", ".credentials"), "realm=Realm\nhost="+host+"\nuser=u\npassword=p\n")
						} else {
							creds = []model.Credential{{Host: host, Realm: "Realm", Username: "u", Password: "p", Source: "sbt's credentials for host " + host, Optional: true}}
						}
						c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: version, Concurrency: 1,
							Build: &model.BuildConfig{Credentials: creds}})
						_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repoURL, Client: client}, "org.example", "lib")
						sent := false
						for _, a := range seen() {
							sent = sent || a != ""
						}
						if sent != (host == "localhost") {
							t.Errorf("requests %q, error %v", seen(), err)
						}
						source := "sbt's credentials for host LOCALHOST"
						if file {
							source = "sbt credentials file .credentials"
						}
						if host == "LOCALHOST" && (err == nil || !strings.Contains(err.Error(), "LOCALHOST ("+source+") not sent: ") ||
							!strings.Contains(err.Error(), "compares the host in the same case")) {
							t.Errorf("error %v", err)
						}
					})
				}
			}
		}
	}
}

// A 401 of a repository of sbt-scalafmt's scalafmt-dynamic names coursier's
// credentials, which it reads, and the entries its coursier (2.1.24) skips,
// not sbt's (#104).
func TestScalafmtAuthHint(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		name, coursier, props string
		sbtHost               string // an sbt credential for this host, {host} is 127.0.0.1:<port>
		want, not             []string
	}{
		{"none", "", "", "", []string{"scalafmt-dynamic reads coursier's credentials (COURSIER_CREDENTIALS or credentials.properties, and scala-cli's repositories.credentials), not sbt's",
			"or set JVMUP_REPO_CORP_USERNAME"}, []string{"sbt does not send coursier's credentials", "add them to sbt's `credentials`"}},
		{"an inline value with a port", "{host} u:p", "", "", []string{"COURSIER_CREDENTIALS ignored: an entry has a scheme or a port"},
			[]string{"sbt does not send coursier's credentials"}},
		{"an entry with a port", "", "{host}", "", []string{"the entry for {host} in coursier credentials.properties is not used: scalafmt-dynamic's coursier (2.1.24) compares the host as written"},
			[]string{"sbt does not send coursier's credentials"}},
		{"an entry in another case", "", "LOCALHOST", "", []string{"the entry for LOCALHOST in coursier credentials.properties is not used"}, nil},
		{"no port note of sbt's credentials", "", "", "{host}", []string{"scalafmt-dynamic reads coursier's credentials"},
			[]string{"matches credentials by host name alone", "sbt's credentials for host"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			s, _ := heldServer(t, 401)
			repoURL := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
			hostPort := strings.TrimPrefix(repoURL, "http://")
			r := strings.NewReplacer("{host}", hostPort)
			if tc.coursier != "" {
				t.Setenv("COURSIER_CREDENTIALS", r.Replace(tc.coursier))
			}
			if tc.props != "" {
				dir := t.TempDir()
				writeFiles(t, dir, map[string]string{"credentials.properties": "r.host=" + r.Replace(tc.props) + "\nr.username=u\nr.password=p\n"})
				t.Setenv("COURSIER_CONFIG_DIR", dir)
			}
			var creds []model.Credential
			if tc.sbtHost != "" {
				h := r.Replace(tc.sbtHost)
				creds = append(creds, model.Credential{Host: h, Username: "u", Password: "p", Source: "sbt's credentials for host " + h, Optional: true})
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.13.1", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repoURL, Client: model.ClientScalafmtDynamic}, "org.example", "lib")
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), r.Replace(w)) {
					t.Errorf("error %v, want %q", err, r.Replace(w))
				}
			}
			for _, w := range tc.not {
				if strings.Contains(err.Error(), w) {
					t.Errorf("error %v has %q", err, w)
				}
			}
		})
	}
}

// An empty COURSIER_CREDENTIALS replaces coursier's credential files for
// scalafmt-dynamic too, as in every coursier (CacheDefaults in 2.1.24:
// credentials.properties is read only when the variable is not set; seen
// with sbt-scalafmt 2.5.6) (#104).
func TestScalafmtEmptyCoursierCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty=%v", empty), func(t *testing.T) {
			fakeRetryClock(t)
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"credentials.properties": "r.host=127.0.0.1\nr.username=u\nr.password=p\n"})
			t.Setenv("COURSIER_CONFIG_DIR", dir)
			if empty {
				t.Setenv("COURSIER_CREDENTIALS", "")
			}
			s, seen := heldServer(t, 404)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "2.1.3", Concurrency: 1})
			repo := model.Repository{ID: "corp", URL: s.URL, Client: model.ClientScalafmtDynamic}
			if got := c.SendsCredentials(repo); got == empty {
				t.Errorf("SendsCredentials %v", got)
			}
			c.Versions(t.Context(), repo, "org.example", "lib")
			sent := false
			for _, a := range seen() {
				sent = sent || a != ""
			}
			if sent == empty {
				t.Errorf("requests %q", seen())
			}
		})
	}
}

// rules_jvm_external passes each ~/.netrc entry to its coursier as
// --credentials (coursier.bzl in 6.7): coursier before 2.1.27 cannot read a
// machine with a port, and stops; it compares the machine in the same
// case (from coursier's sources) (#104).
func TestBazelNetrcOldCoursier(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		machine string
		latest  bool // a coursier 2.1.27 in its place (COURSIER_URL)
		sent    bool
		err     string
	}{
		{"{host}", false, false, "rules_jvm_external's coursier stops: it cannot read the ~/.netrc entry for machine {host} as credentials"},
		{"LOCALHOST", false, false, ""},
		{"localhost", false, true, ""},
		// coursier 2.1.27 reads the port, and sends an entry without a
		// scheme over HTTPS only: no stop, nothing over http.
		{"{host}", true, false, ""},
		{"localhost", true, false, ""},
	} {
		t.Run(fmt.Sprintf("%s latest=%v", tc.machine, tc.latest), func(t *testing.T) {
			fakeRetryClock(t)
			s, seen := heldServer(t, 401)
			repoURL := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
			r := strings.NewReplacer("{host}", strings.TrimPrefix(repoURL, "http://"))
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			writeFiles(t, home, map[string]string{".netrc": "machine " + r.Replace(tc.machine) + " login nu password np\n"})
			dir := t.TempDir()
			if tc.latest {
				writeFiles(t, dir, map[string]string{".bazelrc": "common --repo_env=COURSIER_URL=https://github.com/coursier/coursier/releases/download/v2.1.27/coursier.jar\n" +
					"common --repo_env=COURSIER_SHA256=abc\n"})
			}
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: dir, BazelResolver: "coursier",
				Build: &model.BuildConfig{RulesJVMExternal: "7.2", BazelNetrc: map[string]string{"corp": "coursier"}}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repoURL}, "g", "a")
			sent := false
			for _, a := range seen() {
				sent = sent || a != ""
			}
			if sent != tc.sent {
				t.Errorf("requests %q, error %v", seen(), err)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), r.Replace(tc.err))) {
				t.Errorf("error %v, want %q", err, r.Replace(tc.err))
			}
		})
	}
}

// A Bazel model that does not say which resolver is read with
// rules_jvm_external's coursier (2.1.24) rules, but for its https-only
// default: an inline value with a scheme or a port is ignored whole
// (#104).
func TestBazelUnknownResolverOldGrammar(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	unsetRepoEnv(t, "corp")
	fakeRetryClock(t)
	s, seen := heldServer(t, 404)
	t.Setenv("COURSIER_CREDENTIALS", s.URL+" u:p")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", Concurrency: 1})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "org.example", "lib")
	for _, a := range seen() {
		if a != "" {
			t.Errorf("requests %q", seen())
		}
	}
}

// Two credentials files of ~/.sbt for one host in two cases: each goes to
// the URL in its case, for sbt (#104).
func TestSbtCredentialFilesBothCases(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".sbt", ".credentials"), "realm=Realm\nhost=LOCALHOST\nuser=upper\npassword=p\n")
	writeFile(t, filepath.Join(home, ".sbt", "b.credentials"), "realm=Realm\nhost=localhost\nuser=lower\npassword=p\n")
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.13.2", Concurrency: 1})
	for host, want := range map[string]string{"LOCALHOST": "upper", "localhost": "lower"} {
		cred, _ := c.settings0(t).repoCredentials(model.Repository{ID: "corp"}, credScope{}, &url.URL{Scheme: "http", Host: host + ":8080"}, true)
		if cred.Username != want {
			t.Errorf("%s: %q, want %q", host, cred.Username, want)
		}
	}
	// A 401 names the entry in the other case.
	fakeRetryClock(t)
	srv, _ := heldServer(t, 401)
	home2 := t.TempDir()
	writeFile(t, filepath.Join(home2, ".sbt", ".credentials"), "realm=Realm\nhost=LOCALHOST\nuser=upper\npassword=p\n")
	c = NewClient(Options{HomeDir: home2, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.13.2", Concurrency: 1})
	_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)}, "org.example", "lib")
	if err == nil || !strings.Contains(err.Error(), "LOCALHOST (sbt credentials file .credentials) not sent: sbt compares the host in the same case") {
		t.Errorf("error %v", err)
	}
}

// sbt-scalafmt's scalafmt-dynamic retries no HTTP answer, as its coursier
// 2.1.24, whatever the sbt version: a 408 that stays is asked once without
// and once with coursier's entry (#104).
func TestScalafmtRetries(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	t.Setenv("COURSIER_CREDENTIALS", "127.0.0.1 u:p")
	for _, version := range []string{"1.13.2", "2.1.3"} {
		t.Run(version, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Header.Get("Authorization"))
				mu.Unlock()
				w.WriteHeader(http.StatusRequestTimeout)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: version, Concurrency: 1})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL, Client: model.ClientScalafmtDynamic}, "org.example", "lib")
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 2 || seen[0] != "" || seen[1] == "" {
				t.Errorf("requests %q", seen)
			}
		})
	}
}

// settings0 is the client's settings, once read.
func (c *Client) settings0(t *testing.T) *settings {
	t.Helper()
	c.once.Do(c.init)
	if c.initErr != nil {
		t.Fatal(c.initErr)
	}
	return &c.settings
}

// Coursier before 2.1.27 sends an entry only to a URL whose scheme is
// written http or https, in lower case (java.net.URI's getScheme, as
// written); 2.1.27 takes it in any case. After a redirect, the scheme is
// the Location's, or the same for one without a scheme (observed with
// sbt 1.9.9 and 1.13.2, sbt's credentials, against a logging repository
// declared HTTP://127.0.0.1:<port>/; Mill and scala-cli from the bytecode of
// DirectCredentials 2.1.24, 2.1.26 and 2.1.27) (#120).
func TestCoursierSchemeCase(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	// No scala-cli configuration of the developer's.
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
	const auth = "Basic dTpw"
	sbtCred := []model.Credential{{Host: "127.0.0.1", Username: "u", Password: "p", Source: "sbt's credentials", Optional: true}}
	note := "coursier before 2.1.27 sends credentials only to a URL whose scheme is written http or https, in lower case; write the repository's URL with http://"
	for _, tc := range []struct {
		name, tool, version string
		coursier            string // COURSIER_CREDENTIALS; {host} is 127.0.0.1:<port>
		upper               bool   // the repository's URL is written HTTP://
		redirect            string // the first request redirects here; {url} is the server's
		want                []string
		err                 string
	}{
		{"sbt 1.9.9, HTTP", "sbt", "1.9.9", "", true, "", []string{"", ""}, "credentials from sbt's credentials not sent: " + note},
		{"sbt 1.9.9, http", "sbt", "1.9.9", "", false, "", []string{"", auth}, ""},
		{"sbt 1.13.2, HTTP", "sbt", "1.13.2", "", true, "", []string{"", auth}, ""},
		{"Mill 1.1.10, HTTP", "mill", "1.1.10", "127.0.0.1 u:p", true, "", []string{"", ""}, "credentials from COURSIER_CREDENTIALS not sent: coursier before 2.1.27"},
		{"Mill 1.1.10, http", "mill", "1.1.10", "127.0.0.1 u:p", false, "", []string{"", auth}, ""},
		{"Mill 1.4.1, HTTP", "mill", "1.4.1", "http://{host} u:p", true, "", []string{"", auth}, ""},
		{"scala-cli 1.19.0, HTTP", "scala-cli", "1.19.0", "127.0.0.1 u:p", true, "", []string{""}, "credentials from COURSIER_CREDENTIALS not sent: coursier before 2.1.27"},
		// coursier follows no redirect to a Location, or from a URL, whose
		// scheme is not written in lower case: the 302 is the answer
		// (observed with Mill 1.1.10 and scala-cli 1.20.0) (#135).
		{"Mill 1.1.10, redirected to HTTP", "mill", "1.1.10", "127.0.0.1 u:p", false, "HTTP://{host}/to", []string{""}, "HTTP 302"},
		{"Mill 1.1.10, HTTP redirected without a scheme", "mill", "1.1.10", "127.0.0.1 u:p", true, "/to", []string{""}, "HTTP 302"},
		{"Mill 1.1.10, HTTP redirected to http", "mill", "1.1.10", "127.0.0.1 u:p", true, "http://{host}/to", []string{""}, "HTTP 302"},
		{"Mill 1.1.10, redirected to http", "mill", "1.1.10", "127.0.0.1 u:p", false, "http://{host}/to", []string{"", "", auth}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			var seen []string
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Header.Get("Authorization"))
				mu.Unlock()
				if tc.redirect != "" && !strings.HasPrefix(r.URL.Path, "/to") {
					w.Header().Set("Location", strings.ReplaceAll(tc.redirect, "{host}", strings.TrimPrefix(srv.URL, "http://"))+r.URL.Path)
					w.WriteHeader(http.StatusFound)
					return
				}
				if r.Header.Get("Authorization") == "" {
					w.Header().Set("WWW-Authenticate", `Basic realm="Realm"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, fixture)
			}))
			t.Cleanup(srv.Close)
			if tc.coursier != "" {
				t.Setenv("COURSIER_CREDENTIALS", strings.ReplaceAll(tc.coursier, "{host}", strings.TrimPrefix(srv.URL, "http://")))
			}
			opts := Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Concurrency: 1}
			if tc.tool == "sbt" {
				opts.Build = &model.BuildConfig{Credentials: sbtCred}
			}
			repoURL := srv.URL + "/"
			if tc.upper {
				repoURL = "HTTP" + strings.TrimPrefix(repoURL, "http")
			}
			c := NewClient(opts)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repoURL}, "org.example", "lib")
			mu.Lock()
			var got []string
			for _, a := range seen {
				switch {
				case strings.Contains(a, "dTpw"):
					a = auth
				case a != "":
					a = "other credentials"
				}
				got = append(got, a)
			}
			mu.Unlock()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
		})
	}
}

func TestWrittenScheme(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"HTTP://h/", "HTTP"}, {"  Http://h/", "Http"}, {"http://h/", "http"}, {"ftp://h/", "http"}, {"", "http"},
	} {
		if got := writtenScheme(tc.raw, &url.URL{Scheme: "http", Host: "h"}); got != tc.want {
			t.Errorf("writtenScheme(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, tc := range []struct {
		ref, want string
		ok        bool
	}{{"HTTPS://h/x", "HTTPS", true}, {"/x", "", false}, {"//h/x", "", false}, {"x/y:z", "", false}} {
		if got, ok := uriScheme(tc.ref); got != tc.want || ok != tc.ok {
			t.Errorf("uriScheme(%q) = %q, %v", tc.ref, got, ok)
		}
	}
}

// sbt's credentials files, read for an sbt model without credentials, go
// to sbt's coursier too: before 2.1.27 none to a URL whose scheme is not
// written in lower case (observed with sbt 1.9.9), and Ivy takes them
// whatever the case (#120).
func TestCoursierSchemeCaseSbtFile(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS", "SBT_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
	for _, tc := range []struct {
		name, version string
		upper, ivy    bool
		sent          bool
	}{
		{"sbt 1.9.9, HTTP", "1.9.9", true, false, false},
		{"sbt 1.9.9, http", "1.9.9", false, false, true},
		{"sbt 1.13.2, HTTP", "1.13.2", true, false, true},
		{"sbt 1.9.9, HTTP through Ivy", "1.9.9", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			sent := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "" {
					w.Header().Set("WWW-Authenticate", `Basic realm="Realm"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				mu.Lock()
				sent = true
				mu.Unlock()
				fmt.Fprint(w, fixture)
			}))
			t.Cleanup(srv.Close)
			home := t.TempDir()
			writeFile(t, filepath.Join(home, ".sbt", ".credentials"), "host=127.0.0.1\nuser=u\npassword=p\n")
			repoURL := srv.URL + "/"
			if tc.upper {
				repoURL = "HTTP" + strings.TrimPrefix(repoURL, "http")
			}
			repo := model.Repository{ID: "corp", URL: repoURL}
			if tc.ivy {
				repo.Client = model.ClientIvy
			}
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: tc.version, Concurrency: 1})
			_, err := c.Versions(t.Context(), repo, "org.example", "lib")
			if sent != tc.sent {
				t.Errorf("sent %v, want %v (%v)", sent, tc.sent, err)
			}
			if !tc.sent && (err == nil || !strings.Contains(err.Error(), "not sent: coursier before 2.1.27")) {
				t.Errorf("error %v", err)
			}
		})
	}
}
