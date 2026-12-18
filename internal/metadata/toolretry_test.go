package metadata

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Gradle asks a repository again as ErrorHandlingModuleComponentRepository
// does: 3 attempts after 1 and 2 s for a 5xx, 408, 429 or a connection
// that fails, each with its HttpClient's 3 re-sends at once; the chain
// starts over at the repository (observed with Gradle 9.9.4) (#93).
func TestGradleRetries(t *testing.T) {
	unsetEnv(t, "GRADLE_OPTS", "JAVA_OPTS", "JAVA_TOOL_OPTIONS", "GRADLE_USER_HOME")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	s := time.Second
	for _, tc := range []struct {
		name     string
		props    string
		actions  []string
		requests int
		slept    []time.Duration
		err      string
	}{
		{"503", "", []string{"503", "503", "503", "503"}, 3, []time.Duration{s, 2 * s}, "HTTP 503 (after 3 attempts, as Gradle 9.9.4 makes)"},
		{"429 once", "", []string{"429"}, 2, []time.Duration{s}, ""},
		{"408, then 502", "", []string{"408", "502"}, 3, []time.Duration{s, 2 * s}, ""},
		{"closed 4 times, then 503", "", []string{"close", "close", "close", "close", "503"}, 6, []time.Duration{s, 2 * s}, ""},
		{"404 is the answer", "", []string{"404"}, 1, nil, ""},
		{"401 is the answer", "", []string{"401"}, 1, nil, "HTTP 401"},
		{"max.tentatives 1", "systemProp.org.gradle.internal.repository.max.tentatives=1\n", []string{"503"}, 1, nil, "HTTP 503"},
		{"max.tentatives 4, backoff 0x64", "systemProp.org.gradle.internal.repository.max.tentatives=4\nsystemProp.org.gradle.internal.repository.initial.backoff=0x64\n",
			[]string{"503", "503", "503", "503"}, 4, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond}, "(after 4 attempts"},
		{"max.tentatives 0", "systemProp.org.gradle.internal.repository.max.tentatives=0\n", nil, 0, nil,
			"not sent: Gradle 9.9.4 sends no request, as org.gradle.internal.repository.max.tentatives is not above 0"},
		{"a negative backoff fails the retry", "systemProp.org.gradle.internal.repository.initial.backoff=-1\n", []string{"503", "503"}, 1, nil, "HTTP 503"},
		{"max.tentatives not a number", "systemProp.org.gradle.internal.repository.max.tentatives=two\n", []string{"503", "503", "503", "503"}, 3, []time.Duration{s, 2 * s}, "(after 3 attempts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			srv, count := actionServer(t, tc.actions)
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"gradle.properties": tc.props})
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "gradle", ToolVersion: "9.9.4"})
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
			if got := slept(); !reflect.DeepEqual(got, tc.slept) {
				t.Errorf("waited %v, want %v", got, tc.slept)
			}
		})
	}
	t.Run("redirect: the chain starts over", func(t *testing.T) {
		fakeRetryClock(t)
		hop, hopCount := actionServer(t, []string{"503", "close", "close", "close", "close"})
		first, firstCount := redirectServer(t, hop.URL)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4"})
		if _, err := c.Versions(t.Context(), repo(first.URL), "org.example", "lib"); err != nil {
			t.Error(err)
		}
		if a, b := firstCount(path), hopCount(path); a != 3 || b != 6 {
			t.Errorf("%d requests to the repository, %d to the hop; want 3 and 6", a, b)
		}
	})
	t.Run("a refused connection: no re-send at once", func(t *testing.T) {
		slept := fakeRetryClock(t)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4"})
		_, err = c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib")
		if err == nil || !strings.Contains(err.Error(), "(after 3 attempts, as Gradle 9.9.4 makes)") {
			t.Errorf("got %v", err)
		}
		if got := slept(); !reflect.DeepEqual(got, []time.Duration{s, 2 * s}) {
			t.Errorf("waited %v", got)
		}
	})
}

// Leiningen, the Clojure CLI, JBang and Kotlin scripts and the Maven
// Resolver Ant Tasks resolve with maven-resolver's Apache transport and
// its defaults: 3 re-sends at once, and the statuses of their resolver
// asked again of the hop that answered, after 5, 10 and 15 s without a
// Retry-After (observed with Leiningen 2.13.1 and JBang 0.145.0); a
// repository read through Ivy is asked once (#93, #110).
func TestResolverToolRetries(t *testing.T) {
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	close5 := []string{"close", "close", "close", "close", "close"}
	s := 5 * time.Second
	for _, tc := range []struct {
		tool     string
		actions  []string
		ivy      bool
		requests int
		slept    []time.Duration
		err      string
	}{
		{"leiningen", close5, false, 4, nil, "(after 4 attempts, as Leiningen makes)"},
		{"leiningen", []string{"503"}, false, 2, []time.Duration{s}, ""},
		{"leiningen", []string{"502"}, false, 1, nil, "HTTP 502"},
		// Without a Retry-After, 5 s times the attempt (observed with
		// Leiningen 2.13.1 and JBang 0.145.0: 5, 10 and 15 s); jvmup stops
		// within its 15 s (#110).
		{"leiningen", []string{"503", "429", "503", "503"}, false, 3, []time.Duration{s, 2 * s}, "HTTP 503 (jvmup stops retrying after 15s; Leiningen would wait longer)"},
		{"scripts", []string{"504", "503"}, false, 3, []time.Duration{s, 2 * s}, ""},
		{"clojure", []string{"429"}, false, 2, []time.Duration{s}, ""},
		{"scripts", []string{"502"}, false, 2, []time.Duration{s}, ""},
		{"scripts", close5, false, 4, nil, "(after 4 attempts, as the script runner makes)"},
		{"scripts", close5, true, 1, nil, "metadata request failed"},
		{"ant", []string{"504"}, false, 1, nil, "HTTP 504"},
		{"ant", close5, false, 4, nil, "(after 4 attempts, as the Maven Resolver Ant Tasks make"},
		{"ant", []string{"503"}, true, 1, nil, "HTTP 503"},
	} {
		t.Run(strings.Join(append([]string{tc.tool}, tc.actions[0]), " "), func(t *testing.T) {
			slept := fakeRetryClock(t)
			srv, count := actionServer(t, tc.actions)
			r := repo(srv.URL)
			if tc.ivy {
				r.Client = model.ClientIvyHTTPClient
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool})
			_, err := c.Versions(t.Context(), r, "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
			if got := slept(); !reflect.DeepEqual(got, tc.slept) {
				t.Errorf("waited %v, want %v", got, tc.slept)
			}
		})
	}
	t.Run("a status at the hop", func(t *testing.T) {
		fakeRetryClock(t)
		hop, hopCount := actionServer(t, []string{"503"})
		first, firstCount := redirectServer(t, hop.URL)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
		if _, err := c.Versions(t.Context(), repo(first.URL), "org.example", "lib"); err != nil {
			t.Error(err)
		}
		if a, b := firstCount(path), hopCount(path); a != 1 || b != 2 {
			t.Errorf("%d requests to the repository, %d to the hop; want 1 and 2", a, b)
		}
	})
}

// Bazel's maven and gradle resolvers ask again as rules_jvm_external does
// (from its sources, 6.1 to 7.3): from 7.1 the maven resolver's
// HttpDownloader asks a 500, 502, 503 or 504 again without end and a
// request without an answer up to 4 attempts in all, 0.5 s times the
// attempts made apart, each with the JDK's one re-send at once; before
// 7.1 it retries as maven-resolver 1.9's native transport, with the
// options of the pin's JVM; the gradle resolver as Gradle (#110).
func TestBazelResolverRetries(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	const path = "/org/example/lib/maven-metadata.xml"
	ms := time.Millisecond
	s := time.Second
	n := func(a string, k int) []string { return slices.Repeat([]string{a}, k) }
	for _, tc := range []struct {
		name, resolver, rje string
		opts                string // JAVA_TOOL_OPTIONS
		actions             []string
		requests            int
		slept               []time.Duration
		err                 string
	}{
		{"503, then the answer", "maven", "7.2", "", n("503", 3), 4, []time.Duration{500 * ms, s, 1500 * ms}, ""},
		{"503 without end", "maven", "7.2", "", n("503", 12), 8, []time.Duration{500 * ms, s, 1500 * ms, 2 * s, 2500 * ms, 3 * s, 3500 * ms},
			"HTTP 503 (jvmup stops retrying after 15s; rules_jvm_external 7.2's maven resolver would wait longer)"},
		// Not asked again, and "not found" (#181).
		{"429 is the answer", "maven", "7.2", "", []string{"429"}, 1, nil, ""},
		{"unknown version: the latest", "maven", "", "", []string{"502", "504", "500"}, 4, []time.Duration{500 * ms, s, 1500 * ms}, ""},
		{"closed: 4 attempts, each sent twice", "maven", "7.2", "", n("close", 10), 8, []time.Duration{500 * ms, s, 1500 * ms},
			"(after 4 attempts, as rules_jvm_external 7.2's maven resolver makes)"},
		{"a status and failures count together", "maven", "7.2", "", []string{"503", "503", "close", "close", "close", "close", "close"}, 6, []time.Duration{500 * ms, s, 1500 * ms},
			"(after 4 attempts"},
		{"7.0: maven-resolver 1.9", "maven", "7.0", "", []string{"503"}, 2, []time.Duration{5 * s}, ""},
		{"7.0: closed", "maven", "7.0", "", n("close", 5), 4, nil, "(after 4 attempts, as rules_jvm_external 7.0's maven resolver makes)"},
		{"7.0: the pin's JVM options", "maven", "7.0", "-Daether.connector.http.retryHandler.count=0", n("close", 5), 1, nil, "metadata request failed"},
		{"7.0: an option it refuses", "maven", "7.0", "-Daether.connector.http.retryHandler.interval=-1", nil, 0, nil,
			"not sent: rules_jvm_external 7.0's maven resolver refuses the repository, as aether.connector.http.retryHandler.interval is below 0"},
		{"gradle", "gradle", "7.2", "", n("503", 4), 3, []time.Duration{s, 2 * s}, "(after 3 attempts, as rules_jvm_external 7.2's gradle resolver (Gradle 9.5.0) makes)"},
		{"gradle 7.0", "gradle", "7.0", "", n("close", 12), 12, []time.Duration{s, 2 * s}, "(after 3 attempts, as rules_jvm_external 7.0's gradle resolver (Gradle 8.13) makes)"},
		{"gradle: the pin's JVM options", "gradle", "7.2", "-Dorg.gradle.internal.repository.max.tentatives=1", n("503", 4), 1, nil, "HTTP 503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			if tc.opts != "" {
				t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			}
			srv, count := actionServer(t, tc.actions)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: tc.resolver,
				Build: &model.BuildConfig{RulesJVMExternal: tc.rje}})
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if got := count(path); got != tc.requests {
				t.Errorf("%d requests, want %d", got, tc.requests)
			}
			if got := slept(); !reflect.DeepEqual(got, tc.slept) {
				t.Errorf("waited %v, want %v", got, tc.slept)
			}
		})
	}
	t.Run("a redirect: each attempt starts at the repository", func(t *testing.T) {
		fakeRetryClock(t)
		hop, hopCount := actionServer(t, []string{"503", "503"})
		first, firstCount := redirectServer(t, hop.URL)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2"}})
		if _, err := c.Versions(t.Context(), repo(first.URL), "org.example", "lib"); err != nil {
			t.Error(err)
		}
		if a, b := firstCount(path), hopCount(path); a != 3 || b != 3 {
			t.Errorf("%d requests to the repository, %d to the hop; want 3 and 3", a, b)
		}
	})
	t.Run("a refused connection: once more at once, then not again", func(t *testing.T) {
		slept := fakeRetryClock(t)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2"}})
		if _, err := c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib"); err == nil {
			t.Error("no error")
		}
		if got := slept(); len(got) != 0 {
			t.Errorf("waited %v", got)
		}
		// The JDK's re-send of a refused connection, which the pin JVM's
		// jdk.httpclient.disableRetryConnect turns off when empty or true.
		_, refused := net.Dial("tcp", addr)
		if refused == nil || classifyFailure(refused) != connectFail {
			t.Fatalf("%v is not a refused connection", refused)
		}
		for _, tc := range []struct {
			props map[string]string
			again bool
		}{
			{nil, true},
			{map[string]string{"jdk.httpclient.disableRetryConnect": "false"}, true},
			{map[string]string{"jdk.httpclient.disableRetryConnect": ""}, false},
			{map[string]string{"jdk.httpclient.disableRetryConnect": "TRUE"}, false},
		} {
			if got := rjeDownloaderPolicy("rje", tc.props).immediateOn(refused); got != tc.again {
				t.Errorf("%v: sent again %v, want %v", tc.props, got, tc.again)
			}
		}
	})
	// The maven resolver before 7.1 names a repository by its URL as the
	// build writes it, so a retry option for one repository ends with that
	// URL (from the sources of 6.1 to 7.0) (#125).
	// A URL written without the trailing slash, as rules_jvm_external's
	// default Maven Central, keeps it so (#139).
	for _, tc := range []struct {
		name, suffix, url string
		requests          int
	}{
		{"the repository's URL", "@URL@/m2/", "/m2/", 1},
		{"another URL", "http://other.example/m2/", "/m2/", 4},
		{"the repository's ID", "central", "/m2/", 4},
		{"the URL without a slash", "@URL@/m2", "/m2", 1},
		{"a slash the URL does not have", "@URL@/m2/", "/m2", 4},
		{"no slash where the URL has one", "@URL@/m2", "/m2/", 4},
	} {
		t.Run("an option for one repository: "+tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			srv, count := actionServer(t, n("close", 5))
			u := srv.URL + tc.url
			t.Setenv("JAVA_TOOL_OPTIONS", "-Daether.connector.http.retryHandler.count."+strings.ReplaceAll(tc.suffix, "@URL@", srv.URL)+"=0")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.0"}})
			if _, err := c.Versions(t.Context(), repo(u), "org.example", "lib"); err == nil {
				t.Error("no error")
			}
			if got := count("/m2" + path); got != tc.requests {
				t.Errorf("%d requests, want %d", got, tc.requests)
			}
		})
	}
}

// JeKa asks a failure without an answer or a 5xx again until 5 attempts,
// a 429 until 8, counted together, after 0.5 s, twice as long each time,
// or a longer Retry-After in seconds after a 429; each attempt starts at
// the repository, and the JDK's HttpClient sends a closed connection
// once more at once (from the sources of JeKa 0.11.79) (#139). JeKa
// 0.11.73 and 0.11.74 make 3 attempts, a 429 too, without Retry-After; a
// 410 is not found, as a 404 (from the sources of 0.11.73 to 0.11.79)
// (#153).
func TestJeKaRetries(t *testing.T) {
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "JEKA_OPTS")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	n := func(a string, k int) []string { return slices.Repeat([]string{a}, k) }
	ms := time.Millisecond
	backoffs := []time.Duration{500 * ms, time.Second, 2 * time.Second, 4 * time.Second}
	for _, tc := range []struct {
		name     string
		actions  []string
		requests int
		slept    []time.Duration
		err      string
		version  string
	}{
		{"503", n("503", 6), 5, backoffs, "HTTP 503 (after 5 attempts, as JeKa makes)", ""},
		{"503, JeKa 0.11.75", n("503", 6), 5, backoffs, "HTTP 503 (after 5 attempts, as JeKa makes)", "0.11.75"},
		{"503, JeKa 0.11.74", n("503", 6), 3, backoffs[:2], "HTTP 503 (after 3 attempts, as JeKa makes)", "0.11.74"},
		{"429, JeKa 0.11.73", n("429", 6), 3, backoffs[:2], "HTTP 429 (after 3 attempts, as JeKa makes)", "0.11.73"},
		{"Retry-After not read, JeKa 0.11.73", []string{"429:3"}, 2, backoffs[:1], "", "0.11.73"},
		{"closed, JeKa 0.11.73", n("close", 10), 6, backoffs[:2], "(after 3 attempts, as JeKa makes)", "0.11.73"},
		{"410 is the answer", []string{"410"}, 1, nil, "", ""},
		{"410 is the answer, JeKa 0.11.73", []string{"410"}, 1, nil, "", "0.11.73"},
		{"500, then the answer", []string{"500"}, 2, backoffs[:1], "", ""},
		{"404 is the answer", []string{"404"}, 1, nil, "", ""},
		{"401", []string{"401"}, 1, nil, "HTTP 401", ""},
		{"a longer Retry-After", []string{"429:3"}, 2, []time.Duration{3 * time.Second}, "", ""},
		{"a shorter Retry-After", []string{"429:1", "429:1"}, 3, []time.Duration{time.Second, time.Second}, "", ""},
		{"Retry-After 0 and a date are not read", []string{"429:0", "429:Tue, 01 Dec 2026 00:01:00 GMT"}, 3, backoffs[:2], "", ""},
		// 8 attempts would wait 63.5 s; jvmup stops at its 15 s.
		{"429", n("429", 9), 5, backoffs, "HTTP 429 (jvmup stops retrying after 15s; JeKa would wait longer)", ""},
		{"429, then 503", append(n("429", 4), n("503", 2)...), 5, backoffs, "HTTP 503 (after 5 attempts, as JeKa makes)", ""},
		// Each attempt: the JDK sends again once at once.
		{"closed", n("close", 10), 10, backoffs, "(after 5 attempts, as JeKa makes)", ""},
		{"closed, then a 503", []string{"close", "close", "503"}, 4, backoffs[:2], "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			srv, count := actionServer(t, tc.actions)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if got := count(path); got != tc.requests {
				t.Errorf("%d requests, want %d", got, tc.requests)
			}
			if got := slept(); !reflect.DeepEqual(got, tc.slept) {
				t.Errorf("waited %v, want %v", got, tc.slept)
			}
		})
	}
	// Apache Ivy, JeKa's engine before 0.11.75, asks once (observed with
	// JeKa 0.11.73 and a 503) (#153).
	t.Run("the Ivy engine", func(t *testing.T) {
		slept := fakeRetryClock(t)
		srv, count := actionServer(t, n("503", 3))
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: "0.11.73", JekaEngine: "ivy"})
		if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib"); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Errorf("error %v", err)
		}
		if got := count(path); got != 1 || len(slept()) != 0 {
			t.Errorf("%d requests, waited %v; want 1", got, slept())
		}
		// Ivy takes a 5xx, a 429 and a 403 as a file that is not there
		// (observed with 0.11.76); jvmup reports the status (#167).
		for _, status := range []string{"500", "429", "403"} {
			srv, _ := actionServer(t, n(status, 3))
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: "0.11.76", JekaEngine: "ivy"})
			if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib"); err == nil || !strings.Contains(err.Error(), "HTTP "+status) {
				t.Errorf("%s: error %v", status, err)
			}
		}
	})
	t.Run("redirect: the chain starts over", func(t *testing.T) {
		fakeRetryClock(t)
		hop, hopCount := actionServer(t, []string{"503", "503"})
		first, firstCount := redirectServer(t, hop.URL)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka"})
		if _, err := c.Versions(t.Context(), repo(first.URL), "org.example", "lib"); err != nil {
			t.Error(err)
		}
		if a, b := firstCount(path), hopCount(path); a != 3 || b != 3 {
			t.Errorf("%d requests to the repository, %d to the hop; want 3 and 3", a, b)
		}
	})
	// The limits by status, counted together; an unknown host is not
	// tried again.
	p := jekaRetryPolicy("", nil)
	if p.statusAttempts(429) != 8 || p.statusAttempts(503) != 5 || p.attempts != 5 {
		t.Errorf("attempts: 429 %d, 503 %d, failures %d", p.statusAttempts(429), p.statusAttempts(503), p.attempts)
	}
	for f, want := range map[netFailure]bool{connectFail: true, resetFail: true, timeoutFail: true, tlsFail: true, hostFail: false, notNetwork: false} {
		if got := p.errKind(f); got != want {
			t.Errorf("failure %d retried %v, want %v", f, got, want)
		}
	}
}

// JeKa from 0.11.76 asks a host once after a 429 when its 429s used up an
// earlier request's attempts, until it answers 200, 404 or 410; a 403
// leaves that, and a 5xx is still retried (THROTTLED_HOSTS; observed with
// 0.11.79 through a logging server: the jar after a pom that got 429s to
// the end, "HTTP 429 (1 attempt); the server has been rate-limiting
// requests in this run, not retried") (#167).
func TestJeKaThrottledHosts(t *testing.T) {
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "JEKA_OPTS")
	clearProxyEnv(t)
	var mu sync.Mutex
	// answers holds each artifact's status, asked holds its requests.
	answers, asked := map[string]int{}, map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := strings.Split(r.URL.Path, "/")[3]
		mu.Lock()
		asked[a]++
		status := answers[a]
		mu.Unlock()
		if status == http.StatusOK {
			fmt.Fprint(w, fixture)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		version string
		// want is the requests for each artifact, asked in this order.
		want []int
	}{
		// 429 to the end; a 403 (after which jvmup's own bound, one
		// attempt for a host after a request that used up its retries,
		// is over); a 503 retried; a 403; a 429 asked once; a 200 clears;
		// a 429 retried.
		{"0.11.79", []int{5, 1, 5, 1, 1, 1, 5}},
		{"", []int{5, 1, 5, 1, 1, 1, 5}},
		{"0.11.75", []int{5, 1, 5, 1, 5, 1, 5}},
	} {
		t.Run(tc.version, func(t *testing.T) {
			fakeRetryClock(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: tc.version})
			steps := []int{http.StatusTooManyRequests, http.StatusForbidden, http.StatusServiceUnavailable, http.StatusForbidden, http.StatusTooManyRequests, http.StatusOK, http.StatusTooManyRequests}
			for i, status := range steps {
				a := fmt.Sprintf("a%d", i)
				mu.Lock()
				answers[a], asked[a] = status, 0
				mu.Unlock()
				_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/m2/"}, "g", a)
				mu.Lock()
				n := asked[a]
				mu.Unlock()
				if n != tc.want[i] || (status == http.StatusOK) != (err == nil) {
					t.Errorf("step %d (%d): %d requests, error %v; want %d", i, status, n, err, tc.want[i])
				}
				if i == 4 && tc.version != "0.11.75" && (err == nil || !strings.Contains(err.Error(), "kept answering 429")) {
					t.Errorf("step 2: error %v", err)
				}
			}
		})
	}
	// Right after a request whose 429s went to the end, a 5xx and a
	// failure still get their 5 attempts: JeKa's state of the host takes
	// the place of jvmup's own bound, which stays for 0.11.75 (#181).
	for _, tc := range []struct {
		version string
		want    int
	}{{"0.11.79", 5}, {"0.11.75", 1}} {
		t.Run("a 503 after "+tc.version, func(t *testing.T) {
			fakeRetryClock(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: tc.version})
			for i, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
				a := fmt.Sprintf("b%d", i)
				mu.Lock()
				answers[a], asked[a] = status, 0
				mu.Unlock()
				_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/m2/"}, "g", a)
				mu.Lock()
				n := asked[a]
				mu.Unlock()
				if want := []int{5, tc.want}[i]; n != want || err == nil {
					t.Errorf("step %d (%d): %d requests, error %v; want %d", i, status, n, err, want)
				}
			}
		})
	}
}
