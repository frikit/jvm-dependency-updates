package metadata

import (
	"archive/zip"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// writeJar writes a jar with these entries at file.
func writeJar(t *testing.T, file string, entries ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for _, e := range entries {
		if _, err := z.Create(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// fakeMavenHome is a Maven installation whose m2.conf is that of Maven 4
// (it reads ~/.m2/ext too), with a handler class in lib/ext.
func fakeMavenHome(t *testing.T) (home, userHome string) {
	t.Helper()
	home, userHome = t.TempDir(), t.TempDir()
	fakeMavenHomeAt(t, home, userHome)
	return home, userHome
}

// fakeMavenHomeAt writes fakeMavenHome's installation in home.
func fakeMavenHomeAt(t *testing.T, home, userHome string) {
	t.Helper()
	writeFiles(t, home, map[string]string{"bin/m2.conf": `
set maven.mainClass default org.apache.maven.cling.MavenCling

main is ${maven.mainClass} from plexus.core

set maven.conf default ${maven.home}/conf

[plexus.core]
load       ${maven.conf}/logging
optionally ${maven.home}/lib/ext/redisson/*.jar
optionally ${user.home}/.m2/ext/*.jar
optionally ${maven.home}/lib/ext/*.jar
load       ${maven.home}/lib/maven-*.jar
load       ${maven.home}/lib/*.jar
`, "conf/logging/com/example/Logged.class": "",
		// Files the JVM does not define (ClassFormatError), and one with a
		// constant pool entry jvmup does not know.
		"conf/logging/com/example/Broken.class":     "NOTACLASSFILE",
		"conf/logging/com/example/Cut.class":        "\xca\xfe\xba\xbe\x00\x00\x00\x34\x00\x10\x01",
		"conf/logging/com/example/LaterTag.class":   "\xca\xfe\xba\xbe\x00\x00\x00\x45\x00\x02\x63",
		"conf/logging/com/example/BrokenBase.class": "NOTACLASSFILE",
	})
	writeClassJar(t, filepath.Join(home, "lib", "httpclient-4.5.14.jar"),
		testClass{name: "org/apache/http/impl/client/DefaultHttpRequestRetryHandler", super: "java/lang/Object", flags: accPublic, publicNoArgs: true},
		testClass{name: "org/apache/http/NoHttpResponseException", super: "java/io/IOException", flags: accPublic, publicNoArgs: true})
	writeClassJar(t, filepath.Join(home, "lib", "ext", "handler.jar"),
		testClass{name: "com/example/Handler", super: "java/lang/Object", flags: accPublic,
			interfaces: []string{"org/apache/http/client/HttpRequestRetryHandler"}, publicNoArgs: true},
		testClass{name: "com/example/Strategy", super: "java/lang/Object", flags: accPublic,
			interfaces: []string{"org/apache/http/client/ServiceUnavailableRetryStrategy"}, publicNoArgs: true})
	writeClassJar(t, filepath.Join(home, "lib", "ext", "derived.jar"),
		testClass{name: "com/example/OnBrokenBase", super: "com/example/BrokenBase", flags: accPublic, publicNoArgs: true,
			interfaces: []string{"org/apache/http/client/HttpRequestRetryHandler"}})
	writeJar(t, filepath.Join(home, "lib", "ext", "redisson", "r.jar"), "org/example/Redis.class")
	writeJar(t, filepath.Join(userHome, ".m2", "ext", "user.jar"), "org/example/UserExt.class")
}

func TestMavenClassPath(t *testing.T) {
	home, userHome := fakeMavenHome(t)
	cp := newMavenClassPath(home, userHome, "", nil)
	for name, want := range map[string]bool{
		"com.example.Handler": true, "org.apache.http.NoHttpResponseException": true, "org.example.Redis": true,
		"org.example.UserExt": true, "com.example.Logged": true, "com.example.Missing": false, "java.lang.String": false,
	} {
		if found, known := cp.has(name); found != want || !known {
			t.Errorf("%s: found %v known %v, want %v", name, found, known, want)
		}
	}
	// -Dmaven.conf moves the configuration folder.
	if found, _ := newMavenClassPath(home, userHome, "", map[string]string{"maven.conf": filepath.Join(home, "elsewhere")}).has("com.example.Logged"); found {
		t.Error("maven.conf not followed")
	}
	// A value that names itself, or two that name each other, is put in
	// once and not expanded again (#125).
	for _, props := range []map[string]string{{"maven.conf": "${maven.conf}"}, {"maven.conf": "${user.home}", "user.home": "${maven.conf}"}} {
		done := make(chan bool)
		go func() { newMavenClassPath(home, userHome, "", props); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%v: expansion does not end", props)
		}
	}
	if cp := newMavenClassPath("", userHome, "", nil); cp != nil {
		t.Error("no home")
	}
	if cp := newMavenClassPath(t.TempDir(), userHome, "", nil); cp != nil {
		t.Error("no m2.conf")
	}
	if _, known := (*mavenClassPath)(nil).has("com.example.Handler"); known {
		t.Error("nil is not known")
	}
	for name, want := range map[string]bool{"com.example.Handler": true, "Handler": true, "a.b-c.D$E": true,
		"org/example/Handler": false, "com.example.": false, ".x": false, "a..b": false, " com.example.X": false, "[Lx;": false, "": false} {
		if got := javaBinaryName(name); got != want {
			t.Errorf("javaBinaryName(%q) = %v", name, got)
		}
	}
}

// Wagon fails to load when a class its options name is not on Maven's
// class path: the handler and the strategy must be there, a
// nonRetryableClasses entry may also be a JDK class; Maven 3.9 and 3.10
// then read with the native transport (observed with Maven 3.9.16 and a
// handler jar in lib/ext) (#125).
func TestMavenWagonClasses(t *testing.T) {
	home, userHome := fakeMavenHome(t)
	cp := newMavenClassPath(home, userHome, "", nil)
	const (
		handlerKey  = "maven.wagon.http.retryHandler.class"
		strategyKey = "maven.wagon.http.serviceUnavailableRetryStrategy.class"
		listKey     = "maven.wagon.http.retryHandler.nonRetryableClasses"
	)
	for _, tc := range []struct {
		name  string
		wagon map[string]string
		cp    *mavenClassPath
		kind  mavenTransportKind
	}{
		{"a handler in lib/ext", map[string]string{handlerKey: "com.example.Handler"}, cp, transportWagon},
		{"a handler that is not there", map[string]string{handlerKey: "com.example.Missing"}, cp, transportNative},
		{"a JDK class as the handler", map[string]string{handlerKey: "java.lang.String"}, cp, transportNative},
		{"a name with a slash", map[string]string{handlerKey: "com/example/Handler"}, cp, transportNative},
		{"a name with a slash, class path not known", map[string]string{handlerKey: "org/example/Handler"}, nil, transportNative},
		{"a missing handler, class path not known", map[string]string{handlerKey: "com.example.Missing"}, nil, transportWagon},
		{"a strategy in lib/ext", map[string]string{strategyKey: "com.example.Strategy"}, cp, transportWagon},
		{"a strategy that is not there", map[string]string{strategyKey: "com.example.Missing"}, cp, transportNative},
		{"JDK classes not to retry", map[string]string{handlerKey: "default", listKey: "java.io.IOException,java.net.http.HttpTimeoutException,java.sql.SQLException"}, cp, transportWagon},
		{"Maven's classes not to retry", map[string]string{handlerKey: "default", listKey: "org.apache.http.NoHttpResponseException,com.example.Handler"}, cp, transportWagon},
		{"a missing class not to retry", map[string]string{handlerKey: "default", listKey: "java.io.IOException,com.example.MissingException"}, cp, transportNative},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mavenTransportOf("3.9.16", map[string]string{"maven.resolver.transport": "wagon"}, tc.wagon, tc.cp)
			if got.kind != tc.kind || got.refuse != nil {
				t.Errorf("kind %d refuse %v, want %d", got.kind, got.refuse, tc.kind)
			}
		})
	}
	// Maven 3.8 reads no repository then.
	got := mavenTransportOf("3.8.8", nil, map[string]string{handlerKey: "com.example.Missing"}, cp)
	if got.refuse == nil || !strings.Contains(got.refuse.Error(), "-Dmaven.wagon.http.retryHandler.class names a class it cannot load") {
		t.Errorf("3.8.8: %v", got.refuse)
	}
}

// The class path is that of the Maven installation the build names
// (Build.MavenHome), from the client down: Maven 3.9 with Wagon and a
// handler class that is not there reads with the native transport, which
// sends a closed connection again 3 times (#125).
func TestMavenWagonClassesFromClient(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	home, _ := fakeMavenHome(t)
	const path = "/org/example/lib/maven-metadata.xml"
	for _, tc := range []struct {
		class    string
		requests int
	}{
		{"com.example.Handler", 1},
		{"com.example.Missing", 4},
	} {
		t.Run(tc.class, func(t *testing.T) {
			fakeRetryClock(t)
			srv, count := actionServer(t, []string{"close", "close", "close", "close", "close"})
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n",
				".mvn/jvm.config": "-Dmaven.wagon.http.retryHandler.class=" + tc.class + "\n"})
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: "3.9.16", Build: &model.BuildConfig{MavenHome: home}})
			if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib"); err == nil {
				t.Error("no error")
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// With the Maven wrapper, the class path is that of the wrapper's
// distribution in its cache (~/.m2/wrapper/dists or MAVEN_USER_HOME),
// which the export does not ask Maven for, as it knows the wrapper's
// version; also for a model checked without a Maven home (#139).
func TestMavenWagonClassesWithWrapper(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_USER_HOME", "MAVEN_HOME", "M2_HOME")
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("PATH", t.TempDir())
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	for _, tc := range []struct {
		name, class string
		userHome    bool // the distribution is in MAVEN_USER_HOME
		model       bool // a model checked without Build
		installed   bool
		requests    int
	}{
		{name: "a handler in the distribution", class: "com.example.Handler", installed: true, requests: 1},
		{name: "a handler that is not there", class: "com.example.Missing", installed: true, requests: 4},
		{name: "MAVEN_USER_HOME", class: "com.example.Missing", userHome: true, installed: true, requests: 4},
		{name: "a model", class: "com.example.Missing", model: true, installed: true, requests: 4},
		// Not installed: only the name is checked.
		{name: "no distribution", class: "com.example.Missing", requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.model && runtime.GOOS == "windows" {
				t.Skip("without --command jvmup finds mvnw.cmd only in the build's folder on Windows")
			}
			fakeRetryClock(t)
			srv, count := actionServer(t, []string{"close", "close", "close", "close", "close"})
			dir, home, userHome := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			cache := filepath.Join(home, ".m2")
			if tc.userHome {
				cache = filepath.Join(t.TempDir(), "wrapper-home")
				t.Setenv("MAVEN_USER_HOME", cache)
			}
			if tc.installed {
				dist := filepath.Join(cache, "wrapper", "dists", "apache-maven-3.9.16", "0a1b2c")
				fakeMavenHomeAt(t, dist, userHome)
				writeFiles(t, dist, map[string]string{"conf/settings.xml": "<settings/>", "bin/mvn": "#!/bin/sh\n"})
			}
			writeFiles(t, dir, map[string]string{"mvnw": "#!/bin/sh\n", "mvnw.cmd": "@echo off\n",
				".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.example/apache-maven-3.9.16-bin.zip\n",
				".mvn/maven.config":                     "-Dmaven.resolver.transport=wagon\n",
				".mvn/jvm.config":                       "-Dmaven.wagon.http.retryHandler.class=" + tc.class + "\n"})
			var build *model.BuildConfig
			if !tc.model {
				build = &model.BuildConfig{MavenCommand: filepath.Join(dir, "mvnw")}
			}
			c := NewClient(Options{HomeDir: home, ProjectDir: dir, Tool: "maven", ToolVersion: "3.9.16", Build: build})
			if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib"); err == nil {
				t.Error("no error")
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// Wagon creates its retry handler and status strategy with a public
// constructor without arguments and casts them, and loads the
// nonRetryableClasses from Maven's jars or the JDK: a class of Maven's
// jars that is not a handler, an abstract one, one without such a
// constructor, or a JDK class that is not there, make Maven 3.9 and later
// read with the native transport (observed with Maven 3.10.3) (#139).
func TestMavenWagonClassTypes(t *testing.T) {
	home, userHome := fakeMavenHome(t)
	const (
		handler  = "org/apache/http/client/HttpRequestRetryHandler"
		strategy = "org/apache/http/client/ServiceUnavailableRetryStrategy"
		shaded   = "org/apache/maven/wagon/providers/http/httpclient/client/HttpRequestRetryHandler"
		object   = "java/lang/Object"
	)
	writeClassJar(t, filepath.Join(home, "lib", "ext", "classes.jar"),
		testClass{name: "com/example/RealHandler", super: object, flags: accPublic, interfaces: []string{handler}, publicNoArgs: true},
		testClass{name: "com/example/NotHandler", super: object, flags: accPublic, publicNoArgs: true},
		testClass{name: "com/example/AbstractHandler", super: object, flags: accPublic | accAbstract, interfaces: []string{handler}, publicNoArgs: true},
		testClass{name: "com/example/NoArgsHandler", super: object, flags: accPublic, interfaces: []string{handler}, otherCtor: true},
		testClass{name: "com/example/PackageHandler", super: object, interfaces: []string{handler}, publicNoArgs: true},
		testClass{name: "com/example/Base", super: object, flags: accPublic | accAbstract, interfaces: []string{"com/example/Sub"}},
		testClass{name: "com/example/Sub", flags: accPublic | accInterface | accAbstract, super: object, interfaces: []string{handler}},
		testClass{name: "com/example/DerivedHandler", super: "com/example/Base", flags: accPublic, publicNoArgs: true},
		testClass{name: "com/example/OrphanHandler", super: "org/example/NotThere", flags: accPublic, publicNoArgs: true},
		testClass{name: "com/example/RealStrategy", super: object, flags: accPublic, interfaces: []string{strategy}, publicNoArgs: true},
		testClass{name: "com/example/ShadedHandler", super: object, flags: accPublic, interfaces: []string{shaded}, publicNoArgs: true},
		testClass{name: handler, super: object, flags: accPublic | accInterface | accAbstract},
		testClass{name: strategy, super: object, flags: accPublic | accInterface | accAbstract},
	)
	javaHome := t.TempDir()
	writeFiles(t, javaHome, map[string]string{"lib/modules": string(jimage(binary.LittleEndian,
		[4]string{"java.base", "javax/net/ssl", "SSLException", "class"},
		[4]string{"java.base", "java/lang", "String", "class"}))})
	const (
		handlerKey  = "maven.wagon.http.retryHandler.class"
		strategyKey = "maven.wagon.http.serviceUnavailableRetryStrategy.class"
		listKey     = "maven.wagon.http.retryHandler.nonRetryableClasses"
	)
	cp := newMavenClassPath(home, userHome, javaHome, nil)
	noJDK := newMavenClassPath(home, userHome, "", nil)
	// Java 8: the jars of jre/lib and jre/lib/ext (#153).
	java8 := t.TempDir()
	writeClassJar(t, filepath.Join(java8, "jre", "lib", "rt.jar"), testClass{name: "java/lang/Object", flags: accPublic},
		testClass{name: "javax/net/ssl/SSLException", super: "java/io/IOException", flags: accPublic})
	writeClassJar(t, filepath.Join(java8, "jre", "lib", "ext", "sunjce_provider.jar"), testClass{name: "com/sun/crypto/provider/AESCipher", super: "java/lang/Object"})
	onJava8 := newMavenClassPath(home, userHome, java8, nil)
	for _, tc := range []struct {
		name    string
		version string
		wagon   map[string]string
		cp      *mavenClassPath
		kind    mavenTransportKind
	}{
		{"a handler", "3.9.16", map[string]string{handlerKey: "com.example.RealHandler"}, cp, transportWagon},
		// A file that is not a class file does not load: Maven reads with
		// the native transport (observed with Maven 3.9.16 and 3.10.3, a
		// ClassFormatError for a file without the magic number and for
		// one cut short); a constant pool entry jvmup does not know is
		// taken as the user's class (#153).
		{"not a class file", "3.9.16", map[string]string{handlerKey: "com.example.Broken"}, cp, transportNative},
		{"a class file cut short", "3.10.3", map[string]string{handlerKey: "com.example.Cut"}, cp, transportNative},
		{"a class that extends a file that is not a class file", "3.10.3", map[string]string{handlerKey: "com.example.OnBrokenBase"}, cp, transportNative},
		{"a constant pool entry jvmup does not know", "3.10.3", map[string]string{handlerKey: "com.example.LaterTag"}, cp, transportWagon},
		{"not a class file not to retry", "3.10.3", map[string]string{handlerKey: "default", listKey: "com.example.Broken"}, cp, transportNative},
		{"a constant pool entry jvmup does not know, not to retry", "3.10.3", map[string]string{handlerKey: "default", listKey: "com.example.LaterTag"}, cp, transportWagon},
		{"a class that is not a handler", "3.9.16", map[string]string{handlerKey: "com.example.NotHandler"}, cp, transportNative},
		{"an abstract handler", "3.9.16", map[string]string{handlerKey: "com.example.AbstractHandler"}, cp, transportNative},
		{"a handler without a constructor without arguments", "3.9.16", map[string]string{handlerKey: "com.example.NoArgsHandler"}, cp, transportNative},
		{"a handler that is not public", "3.9.16", map[string]string{handlerKey: "com.example.PackageHandler"}, cp, transportNative},
		{"the interface", "3.9.16", map[string]string{handlerKey: "org.apache.http.client.HttpRequestRetryHandler"}, cp, transportNative},
		{"a handler through its superclass's interface", "3.9.16", map[string]string{handlerKey: "com.example.DerivedHandler"}, cp, transportWagon},
		{"a superclass that is not there: taken as the user's", "3.9.16", map[string]string{handlerKey: "com.example.OrphanHandler"}, cp, transportWagon},
		{"a strategy as the handler", "3.9.16", map[string]string{handlerKey: "com.example.RealStrategy"}, cp, transportNative},
		{"a strategy", "3.9.16", map[string]string{strategyKey: "com.example.RealStrategy"}, cp, transportWagon},
		{"a handler as the strategy", "3.9.16", map[string]string{strategyKey: "com.example.RealHandler"}, cp, transportNative},
		{"a JDK class not to retry", "3.9.16", map[string]string{handlerKey: "default", listKey: "javax.net.ssl.SSLException,java.lang.String"}, cp, transportWagon},
		{"a JDK class that is not there", "3.9.16", map[string]string{handlerKey: "default", listKey: "javax.net.ssl.Missing"}, cp, transportNative},
		{"Java 8: a JDK class not to retry", "3.9.16", map[string]string{handlerKey: "default", listKey: "javax.net.ssl.SSLException,com.sun.crypto.provider.AESCipher"}, onJava8, transportWagon},
		{"Java 8: a JDK class that is not there", "3.9.16", map[string]string{handlerKey: "default", listKey: "javax.net.ssl.Missing"}, onJava8, transportNative},
		// A class of Java 11 and later (observed with Maven 3.9.16 on
		// Zulu 8: HttpTransporter; on JDK 21 WagonTransporter) (#167).
		{"Java 8: a class of a later JDK", "3.9.16", map[string]string{handlerKey: "default", listKey: "java.net.http.HttpTimeoutException"}, onJava8, transportNative},
		{"a JDK class that is not there, JDK not known", "3.9.16", map[string]string{handlerKey: "default", listKey: "javax.net.ssl.Missing"}, noJDK, transportWagon},
		{"a class elsewhere, JDK not known", "3.9.16", map[string]string{handlerKey: "default", listKey: "org.example.Missing"}, noJDK, transportNative},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mavenTransportOf(tc.version, map[string]string{"maven.resolver.transport": "wagon"}, tc.wagon, tc.cp)
			if got.kind != tc.kind || got.refuse != nil {
				t.Errorf("kind %d refuse %v, want %d", got.kind, got.refuse, tc.kind)
			}
		})
	}
	// Maven 3.8's Wagon casts to its relocated HttpClient.
	for class, ok := range map[string]bool{"com.example.ShadedHandler": true, "com.example.RealHandler": false} {
		got := mavenTransportOf("3.8.8", nil, map[string]string{handlerKey: class}, cp)
		if (got.refuse == nil) != ok {
			t.Errorf("3.8.8 %s: %v", class, got.refuse)
		}
	}
	if ok, known := (*mavenClassPath)(nil).creates("com.example.RealHandler", "x"); ok || known {
		t.Error("nil class path")
	}
	if found, known := (*mavenClassPath)(nil).inJDK("java.lang.String"); found || known {
		t.Error("nil class path")
	}
}
