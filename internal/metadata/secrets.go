package metadata

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// RegisterSecrets makes jvmup mask, in all its output, the secrets that
// the settings and environment a build of opts.Tool in opts.ProjectDir
// reads hold: the passwords and headers of settings.xml servers and
// proxies (decrypted), coursier, sbt and netrc credentials, Gradle
// properties that look like passwords or tokens, JVMUP_REPO_<ID>_PASSWORD,
// the build's credentials (opts.Build), and the values of password-like -D
// options in the environment's *_OPTS and *_OPTIONS variables (MAVEN_OPTS,
// JAVA_TOOL_OPTIONS and the like), MAVEN_ARGS and the project's JVM option
// files. It reads files only, and is called before the build tool runs, so
// that its output is masked too. Before the Maven version is known, the
// settings every Maven reading of .mvn/maven.config selects are read;
// call it again once the version is known.
func RegisterSecrets(opts Options) {
	readSettings(opts)
	if opts.Tool == "maven" && opts.ToolVersion == "" {
		// Maven before 3.9 splits the file at white space, 3.9.0 to 3.9.2
		// read every line as an argument, later ones skip # comments ("").
		for _, v := range []string{"3.8.8", "3.9.0"} {
			o := opts
			o.ToolVersion = v
			readSettings(o)
		}
	}
	projectSecrets(opts.ProjectDir)
}

// registerSecrets takes the secrets s holds, and those of the environment
// and the project's option files, as redact.Secret values.
func (s *settings) registerSecrets() {
	for _, v := range s.Servers {
		if v.unresolved != "" {
			// Ignored, and named in messages as written.
			continue
		}
		if v.Password != "" {
			redact.Credentials(v.Username, v.Password)
		}
		for _, h := range [][]headerProperty{v.HTTPHeaders, v.WagonAll, v.WagonGet} {
			for _, p := range h {
				redact.Secret(p.Value)
			}
		}
		for _, h := range v.headers {
			redact.Secret(h)
		}
	}
	for _, p := range s.Proxies {
		if p.Password != "" {
			redact.Credentials(p.Username, p.Password)
		}
	}
	for _, c := range s.coursier {
		if c.password != "" {
			redact.Credentials(c.username, c.password)
		}
	}
	for _, h := range s.hosts {
		if h.Password != "" {
			redact.Credentials(h.Username, h.Password)
		}
	}
	for name, p := range s.gradle {
		redact.Property(name, p.value)
		if name == "org.gradle.jvmargs" {
			redact.JVMOptions(p.value)
		}
	}
	for _, c := range append(append([]model.Credential{}, s.build...), s.netrc...) {
		redact.Credential(c)
	}
	for _, p := range append(append([]proxyDef{}, s.proxies...), s.jvmProxies...) {
		if p.proxy != nil && p.proxy.User != nil {
			pass, _ := p.proxy.User.Password()
			redact.Credentials(p.proxy.User.Username(), pass)
		}
	}
	for _, kv := range os.Environ() {
		name, v, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "JVMUP_REPO_") && strings.HasSuffix(name, "_PASSWORD"):
			// With its user, when JVMUP_REPO_<ID>_USERNAME gives one: the
			// Basic authentication of the pair.
			user := os.Getenv(strings.TrimSuffix(name, "PASSWORD") + "USERNAME")
			redact.Credentials(user, v)
		case strings.HasSuffix(name, "_OPTS") || strings.HasSuffix(name, "_OPTIONS") || name == "MAVEN_ARGS":
			redact.JVMOptions(v)
		}
	}
}

// projectSecrets takes the values of password-like -D options in the JVM
// and tool option files of the project in dir (.mvn/jvm.config,
// .mvn/maven.config, .jvmopts, .sbtopts, .mill-jvm-opts), as redact.Secret
// values.
func projectSecrets(dir string) {
	if dir == "" {
		return
	}
	for _, f := range []string{".mvn/jvm.config", ".mvn/maven.config", ".jvmopts", ".sbtopts", ".mill-jvm-opts", ".mill-opts"} {
		if data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f))); err == nil {
			redact.JVMOptions(string(data))
		}
	}
}
