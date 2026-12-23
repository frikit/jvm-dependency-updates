package metadata

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/netrc"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// RegisterSecrets makes jvmup mask, in all its output, the secrets that
// the settings and environment a build of opts.Tool in opts.ProjectDir
// reads hold: the passwords and headers of settings.xml servers and
// proxies (decrypted), coursier, sbt and netrc credentials, Gradle
// properties that look like passwords or tokens, JVMUP_REPO_<ID>_PASSWORD,
// the build's credentials (opts.Build), and the values of password-like -D
// options in the environment's *_OPTS and *_OPTIONS variables (MAVEN_OPTS,
// JAVA_TOOL_OPTIONS and the like), MAVEN_ARGS, MAVEN_CONFIG (which a
// JAR-based Maven wrapper passes to Maven) and the project's JVM option
// files, and of the environment variables whose names look like those of a
// password or a token (CORP_PASSWORD, NEXUS_TOKEN). It reads files only, and is called before the build tool runs, so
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
	if opts.Tool == "maven" {
		// The options Maven's rc files set reach Maven too: MAVEN_CONFIG
		// for a JAR-based wrapper (#54), MAVEN_ARGS and MAVEN_OPTS.
		env := defaultMavenEnv.forBuild(opts.ProjectDir, launcherOf(opts))
		for _, name := range []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_CONFIG"} {
			redact.JVMOptions(env.getenv(name))
		}
		// The eval of Maven 4.0.0-rc-4 and rc-5 gives MAVEN_ARGS the values
		// of the variables it names, also those the rc files set without
		// exporting them: the -D options as Maven gets them (#132).
		env.version = opts.ToolVersion
		if env.evals() {
			args := env.envArgValues(opts.ProjectDir)
			for i := 0; i < len(args); i++ {
				def, inline, ok := mavenOption(args[i], "D", "define")
				if !ok {
					continue
				}
				if !inline && i+1 < len(args) {
					i++
					def = args[i]
				}
				if k, v, found := strings.Cut(def, "="); found {
					redact.Property(k, v)
				}
			}
		}
		// Maven reads .mvn from the base folder, which may be above the
		// project folder (#97).
		if base := env.baseDir(opts.ProjectDir); opts.ProjectDir != "" && base != opts.ProjectDir {
			projectSecrets(base)
		}
	}
}

// registerSecrets takes the secrets s holds, and those of the environment
// and the project's option files, as redact.Secret values.
func (s *settings) registerSecrets() {
	for _, v := range s.Servers {
		if v.unresolved != "" {
			// Ignored, and named in messages as written.
			continue
		}
		// A user without a password, too: a token given as the user (#135).
		redact.Credentials(v.Username, v.Password)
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
		redact.Credentials(p.Username, p.Password)
	}
	s.registerHeldSecrets()
	for _, h := range slices.Concat(slices.Collect(maps.Values(s.hosts)), slices.Collect(maps.Values(s.hostsExact))) {
		redact.Credentials(h.Username, h.Password)
	}
	for name, p := range s.gradle {
		redact.Property(name, p.value)
		if name == "org.gradle.jvmargs" {
			redact.JVMOptions(p.value)
		}
	}
	for _, c := range s.build {
		redact.Credential(c)
	}
	for _, p := range slices.Concat(s.proxies, s.jvmProxies, s.ivyProxies) {
		// Ivy's answer to the proxy (ivyUser) too (#111).
		for _, u := range []*url.Userinfo{proxyUser(p), p.ivyUser} {
			if u != nil {
				pass, _ := u.Password()
				redact.Credentials(u.Username(), pass)
			}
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
		case strings.HasPrefix(name, "JVMUP_REPO_") && strings.HasSuffix(name, "_USERNAME"):
			// Alone, a token given as the user (#135).
			if _, ok := os.LookupEnv(strings.TrimSuffix(name, "USERNAME") + "PASSWORD"); !ok {
				redact.Credentials(v, "")
			}
		case slices.Contains(proxyEnvVars, name):
			// Go sends the userinfo of the environment's proxy itself
			// (Proxy-Authorization); a user alone too (#135).
			if user, pass, ok := proxyEnvUserinfo(v); ok {
				redact.Credentials(user, pass)
			}
			redact.Property(name, v)
		case strings.HasSuffix(name, "_OPTS") || strings.HasSuffix(name, "_OPTIONS") || name == "MAVEN_ARGS" || name == "MAVEN_CONFIG":
			redact.JVMOptions(v)
		default:
			// A variable that build code may read and print
			// (sys.env("CORP_PASSWORD"), System.getenv("NEXUS_TOKEN")):
			// masked even when the build fails before jvmup learns which
			// credentials it resolved.
			redact.Property(name, v)
		}
	}
}

// proxyUser is the credentials of p's proxy URL, nil for none.
func proxyUser(p proxyDef) *url.Userinfo {
	if p.proxy == nil {
		return nil
	}
	return p.proxy.User
}

// proxyEnvUserinfo is the user and password of the proxy URL v of
// HTTPS_PROXY or HTTP_PROXY, read as Go's http.ProxyFromEnvironment reads
// it: a value without a scheme is an http:// one.
func proxyEnvUserinfo(v string) (user, pass string, ok bool) {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if u, err = url.Parse("http://" + v); err != nil {
			return "", "", false
		}
	}
	if u.User == nil {
		return "", "", false
	}
	pass, _ = u.User.Password()
	return u.User.Username(), pass, true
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

// registerHeldSecrets takes coursier's credentials and those a Bazel build
// reads from ~/.netrc, also when jvmup withholds them (readSettings): the
// build tool may still send them, and print them.
func (s *settings) registerHeldSecrets() {
	// Also the entries the tool does not send: sbt's coursier entries, and
	// an inline value its coursier ignores (#104).
	// A user without a password too (host user: inline, an empty
	// .password, scala-cli's "value:"): a token given as the user (#135).
	for _, c := range slices.Concat(s.coursier, s.netrcCoursier, s.sbtCoursier, s.ignoredCoursier) {
		redact.Credentials(c.username, c.password)
	}
	for _, e := range s.netrcResolver {
		redact.Credentials(e.Login, e.Password)
		if e.Account != "" && e.Password != "" {
			redact.Credentials(e.Account, e.Password)
		}
	}
}

// registerNetrcSecrets takes the logins and passwords of a .netrc file,
// also one that its readers would reject.
func registerNetrcSecrets(path string) {
	text, err := netrc.Read(path)
	if err != nil {
		return
	}
	entries, _ := netrc.ParseStarlark(text)
	for _, e := range entries {
		redact.Credentials(e.Login, e.Password)
	}
	machines, _, _ := netrc.ParseJava(text)
	for _, e := range machines {
		redact.Credentials(e.Login, e.Password)
		if e.Account != "" && e.Password != "" {
			redact.Credentials(e.Account, e.Password)
		}
	}
	words := strings.Fields(text)
	for i, w := range words {
		if (w == "password" || w == "account") && i+1 < len(words) {
			redact.Secret(words[i+1])
		}
	}
}
