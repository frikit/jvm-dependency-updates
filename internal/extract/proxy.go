package extract

import (
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// ProxyFile is the file, next to the model, where the Gradle and sbt
// exporters write the proxy system properties of the build tool's JVM. It
// may hold a proxy password, so only the user can read it.
const ProxyFile = "proxy.json"

// ProxyKeys are the JVM system properties that choose a proxy: those the
// JDK's default ProxySelector reads (which Gradle and coursier use), the
// proxy credentials Gradle reads, user.name, the JDK's SOCKS user, and
// java.home, whose conf/net.properties holds the JDK's defaults for them.
var ProxyKeys = []string{
	"https.proxyHost", "https.proxyPort", "http.proxyHost", "http.proxyPort", "http.nonProxyHosts",
	"https.proxyUser", "https.proxyPassword", "http.proxyUser", "http.proxyPassword",
	"proxyHost", "proxyPort", "socksProxyHost", "socksProxyPort", "socksNonProxyHosts", "socksProxyVersion",
	"user.name", "java.home",
}

// ReadProxyProperties reads the proxy file the exporter wrote. ok is false
// when there is none, or it is empty or cannot be decoded: jvmup then reads
// the files and variables it knows instead. Keys other than ProxyKeys are
// dropped.
func ReadProxyProperties(file string) (props model.JVMProperties, ok bool) {
	data, err := os.ReadFile(file)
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
		if slices.Contains(ProxyKeys, k) {
			props[k] = v
		}
	}
	return props, true
}
