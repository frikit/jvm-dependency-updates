package metadata

import (
	"net"
	"reflect"
	"strings"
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
