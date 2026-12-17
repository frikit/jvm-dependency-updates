package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadProxyProperties(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		ok            bool
		want          string
	}{
		{"none reported", `{}`, true, "JVMProperties[]"},
		{"proxy with password, other keys dropped", `{"https.proxyHost":"p","https.proxyPassword":"pw-secret","java.version":"21","java.home":"/x","socksProxyHost":"s"}`, true,
			"JVMProperties[https.proxyHost https.proxyPassword java.home socksProxyHost]"},
		{"coursier's retry settings are kept", `{"coursier.max-http-retry-after":"30s","coursier.exception-retry":"2","coursier.ttl":"1h","lmcoursier.internal.shaded.coursier.exception-retry":"3"}`, true,
			"JVMProperties[coursier.exception-retry coursier.max-http-retry-after lmcoursier.internal.shaded.coursier.exception-retry]"},
		{"Gradle's retry settings are kept", `{"org.gradle.internal.repository.max.tentatives":"5","org.gradle.internal.repository.initial.backoff":"10","org.gradle.internal.network.retry.max.attempts":"2"}`, true,
			"JVMProperties[org.gradle.internal.repository.initial.backoff org.gradle.internal.repository.max.tentatives]"},
		// The JDK's redirect limit, for sbt's Ivy (#97).
		{"the JDK's redirect limit is kept", `{"http.maxRedirects":"3","http.keepAlive":"false"}`, true, "JVMProperties[http.maxRedirects]"},
		{"the JDK's authentication settings are kept", `{"http.auth.preference":"basic","jdk.http.auth.tunneling.disabledSchemes":"","jdk.http.auth.proxying.disabledSchemes":"Digest","http.auth.digest.reEnabledAlgorithms":"MD5"}`, true,
			"JVMProperties[http.auth.preference jdk.http.auth.proxying.disabledSchemes jdk.http.auth.tunneling.disabledSchemes]"},
		{"empty file: the exporter wrote nothing", "", false, "JVMProperties[]"},
		{"broken", `{"https.proxyPassword":"pw-secret"`, false, "JVMProperties[]"},
		{"not an object", `null`, false, "JVMProperties[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), ProxyFile)
			if err := os.WriteFile(file, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			props, ok := ReadProxyProperties(file)
			if ok != tc.ok || props.String() != tc.want || ok != (props != nil) {
				t.Errorf("props %v, ok %v", props, ok)
			}
			if strings.Contains(fmt.Sprintf("%v %+v %#v", props, props, props), "pw-secret") {
				t.Error("printed the password")
			}
		})
	}
	if _, ok := ReadProxyProperties(filepath.Join(t.TempDir(), "missing.json")); ok {
		t.Error("missing file")
	}
}
