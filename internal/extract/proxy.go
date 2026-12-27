package extract

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// ProxyFile is the file, next to the model, where the Gradle and sbt
// exporters write the proxy system properties of the build tool's JVM. It
// may hold a proxy password, so only the user can read it.
const ProxyFile = "proxy.json"

// ProxyKeys are the JVM system properties that choose a proxy: those the
// JDK's default ProxySelector reads (which Gradle and coursier use), the
// proxy credentials Gradle reads, user.name, the JDK's SOCKS user, and
// java.home, whose conf/net.properties holds the JDK's defaults for them;
// and http.maxRedirects, the redirect limit of the JDK's HTTP client, over
// which sbt's Ivy reads (useCoursier := false) (#97).
var ProxyKeys = []string{
	"https.proxyHost", "https.proxyPort", "http.proxyHost", "http.proxyPort", "http.nonProxyHosts",
	"https.proxyUser", "https.proxyPassword", "http.proxyUser", "http.proxyPassword",
	"proxyHost", "proxyPort", "socksProxyHost", "socksProxyPort", "socksNonProxyHosts", "socksProxyVersion",
	"user.name", "java.home", "http.maxRedirects",
}

// JDKAuthKeys are the system properties with which the JDK's
// HttpURLConnection chooses the challenge it answers: the schemes it does
// not use with a proxy, and the scheme it answers first. The exporters of
// tools that read through it (sbt's Ivy, coursier's proxy Authenticator in
// Mill) write them with ProxyKeys.
var JDKAuthKeys = []string{"jdk.http.auth.tunneling.disabledSchemes", "jdk.http.auth.proxying.disabledSchemes", "http.auth.preference"}

// CoursierRetryKeys are the system properties that tune coursier's retries
// (coursier 2.1.25 and later), which the exporters of tools that resolve
// with coursier write with ProxyKeys; sbt's shaded coursier reads them
// prefixed with lmcoursier.internal.shaded.
var CoursierRetryKeys = func() []string {
	keys := []string{
		"coursier.max-http-retry-after", "coursier.max-throttle-wait", "coursier.exception-retry",
		"coursier.exception-retry-backoff-initial-delay", "coursier.exception-retry-backoff-multiplier",
		"coursier.exception-retry-backoff-max-delay", "coursier.http-retry-backoff-initial-delay",
		"coursier.http-retry-backoff-max-delay", "coursier.retry-throttle-initial-delay", "coursier.retry-throttle-max-delay",
	}
	for _, k := range keys[:len(keys):len(keys)] {
		keys = append(keys, "lmcoursier.internal.shaded."+k)
	}
	return keys
}()

// GradleRetryKeys are the system properties that tune Gradle's retries,
// which the Gradle exporter writes with ProxyKeys.
var GradleRetryKeys = []string{"org.gradle.internal.repository.max.tentatives", "org.gradle.internal.repository.initial.backoff"}

// ReadProxyProperties reads the proxy file the exporter wrote. ok is false
// when there is none, or it is empty or cannot be decoded: jvmup then reads
// the files and variables it knows instead. Keys other than ProxyKeys,
// JDKAuthKeys, CoursierRetryKeys and GradleRetryKeys are dropped.
func ReadProxyProperties(file string) (props model.JVMProperties, ok bool) {
	data, err := readfile.Read(file)
	if err != nil || strings.TrimSpace(string(data)) == "" {
		return nil, false
	}
	var all map[string]string
	// The error is not shown: it could quote a password.
	if json.Unmarshal(data, &all) != nil || all == nil {
		return nil, false
	}
	props = model.JVMProperties{}
	for k, v := range all {
		if slices.Contains(ProxyKeys, k) || slices.Contains(JDKAuthKeys, k) || slices.Contains(CoursierRetryKeys, k) || slices.Contains(GradleRetryKeys, k) {
			props[k] = v
		}
	}
	return props, true
}
