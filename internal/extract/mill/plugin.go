package mill

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// pluginJar is jvmup's Mill plugin, built from assets/MillRepositories.scala
// by scripts/build-mill-plugin.sh. Mill cannot show a module's
// repositoriesTask (an anonymous task), so the plugin evaluates it inside
// the build and writes the result to a file.
//
//go:embed assets/jvmup-mill.jar
var pluginJar []byte

// pluginCoordinates is the plugin's Maven module. The group is not on any public
// repository, so the import can only come from jvmup's own.
const pluginCoordinates = "jvmup:jvmup-mill"

// pluginVersion names the jar by its content, so that Mill never reuses a
// resolution of another build of it.
func pluginVersion() string {
	sum := sha256.Sum256(pluginJar)
	return "0.0.0-" + hex.EncodeToString(sum[:6])
}

// The environment the plugin reads (see MillRepositories.scala).
const (
	envOutput       = "JVMUP_MILL_OUTPUT"
	envCredentials  = "JVMUP_MILL_CREDENTIALS"
	envRepository   = "JVMUP_MILL_REPOSITORY"
	envOriginal     = "JVMUP_MILL_COURSIER_REPOSITORIES"
	envCoursierRepo = "COURSIER_REPOSITORIES"
	envMeta         = "JVMUP_MILL_META"
	envMetaRepos    = "JVMUP_MILL_META_REPOSITORIES"
	envProperties   = "JVMUP_MILL_PROPERTIES"
)

// pluginOutput mirrors the JSON the plugin writes.
type pluginOutput struct {
	DefaultsError string         `json:"defaultsError"`
	Modules       []pluginModule `json:"modules"`
	// Meta is the meta-build, when jvmup asked for it.
	Meta *pluginModule `json:"meta"`
	// Defaults is Mill's default repositories, the list of a module that
	// adds none.
	Defaults *pluginModule `json:"defaults"`
	// Properties are the proxy system properties (extract.ProxyKeys) of
	// the JVM Mill resolves in, java.home included; only with credentials.
	Properties map[string]string `json:"properties"`
}

type pluginModule struct {
	Name         string       `json:"name"` // "" for the root module
	Exact        bool         `json:"exact"`
	Error        string       `json:"error"`
	Repositories []pluginRepo `json:"repositories"`
	// BOMModules are the names of its bomModuleDeps.
	BOMModules []string `json:"bomModules"`
}

type pluginRepo struct {
	Type    string `json:"type"` // maven | ivy | other
	Root    string `json:"root"`
	Pattern string `json:"pattern"`
	// Listing is the folder coursier lists for an Ivy module's revisions,
	// with markers for the organisation and module (see markOrg); "" when
	// it lists none.
	Listing string      `json:"listing"`
	Class   string      `json:"class"`
	Auth    *pluginAuth `json:"auth"`
}

type pluginAuth struct {
	User     string      `json:"user"`
	Password string      `json:"password"`
	Headers  [][2]string `json:"headers"`
	Realm    string      `json:"realm"`
	Optional bool        `json:"optional"`
	// PassOnRedirect and HTTPSOnly are the Authentication's options of
	// those names: whether coursier passes it on a redirect, and only to an
	// https:// location.
	PassOnRedirect bool `json:"passOnRedirect"`
	HTTPSOnly      bool `json:"httpsOnly"`
}

// resolvedRepositories runs jvmup's plugin in the build and returns the
// repositories each module resolves with, their credentials and the JVM's
// proxy properties, which it takes as secrets to mask (registerSecrets),
// also for jvmup export, which keeps none of them. With meta, it also
// returns those of the meta-build, whose repositories task (read with
// --meta-level 1) is metaRepos. version is the Mill version that runs, ""
// when it is not known (see noDaemon); s is the export's session. When
// Mill fails after the plugin reported, the report comes with the error.
//
// --import resolves the plugin from the meta-build's repositories, so a
// temporary Maven repository holding it goes in front of the coursier
// default repositories (COURSIER_REPOSITORIES), for this one run only. The
// plugin takes it out of every module's list again. Mill runs without its
// daemon: the import changes the build's class path, and a daemon would
// keep that class loader (and the temporary jar open) until the user's next
// run, which would then reload the build.
func resolvedRepositories(ctx context.Context, dir, bin, version string, log *heldLog, s *session, meta bool, metaRepos []string) (*pluginOutput, error) {
	tmp, err := extract.TempDir("jvmup-mill-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	repo := filepath.Join(tmp, "repo")
	if err := writePluginRepository(repo); err != nil {
		return nil, err
	}
	// Created here, readable only by the user: the plugin writes
	// credentials into it.
	output := filepath.Join(tmp, "repositories.json")
	if err := os.WriteFile(output, nil, 0o600); err != nil {
		return nil, err
	}
	ours := fileURL(repo, runtime.GOOS)
	original := os.Getenv(envCoursierRepo)
	env := []string{
		envCoursierRepo + "=" + coursierRepositories(ours, original),
		envOriginal + "=" + original,
		envRepository + "=" + ours,
		envOutput + "=" + output,
		envCredentials + "=1",
		envMeta + "=" + flag(meta),
		// One per line: a repository string holds no line break.
		envMetaRepos + "=" + strings.Join(metaRepos, "\n"),
	}
	env = append(env, envProperties+"="+strings.Join(propertyKeys, ","))
	// The arguments the run gets, also in an error.
	args := s.args(dir, []string{noDaemon(dir, version), "--ticker", "false", "--import", "mvn:" + pluginCoordinates + ":" + pluginVersion(), "jvmup.MillRepositories/write"})
	_, stderr, runErr := runMillEnv(ctx, dir, bin, log, s, withEnv(os.Environ(), env), args...)
	// What the plugin wrote is masked even when Mill failed after it; the
	// report is then returned with the error, so that the caller knows the
	// plugin reported.
	data, err := os.ReadFile(output)
	var out pluginOutput
	var reported *pluginOutput
	if err == nil && json.Unmarshal(data, &out) == nil {
		registerSecrets(&out)
		reported = &out
	}
	if runErr != nil {
		return reported, fmt.Errorf("mill %s: %v\n%s", strings.Join(args, " "), runErr, redact.Text(stderr.Tail(30)))
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("jvmup's Mill plugin wrote no repositories: %v", err)
	}
	return &out, nil
}

// registerSecrets takes the credentials the plugin reported, of every
// repository of every module (also those that do not agree, which the
// model leaves out), and the proxy passwords of Mill's JVM as values to
// mask in all output (redact.Secret).
func registerSecrets(out *pluginOutput) {
	modules := slices.Clone(out.Modules)
	for _, m := range []*pluginModule{out.Meta, out.Defaults} {
		if m != nil {
			modules = append(modules, *m)
		}
	}
	for _, m := range modules {
		for _, r := range m.Repositories {
			a := r.Auth
			if a == nil {
				continue
			}
			if a.User != "" || a.Password != "" {
				redact.Credentials(a.User, a.Password)
			}
			for _, h := range a.Headers {
				redact.Credential(model.Credential{Headers: map[string]string{h[0]: h[1]}})
			}
		}
	}
	for k, v := range out.Properties {
		redact.Property(k, v)
	}
}

func flag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// writePluginRepository lays the plugin out as a Maven repository at root.
// Its POM declares no dependencies: everything it uses is in Mill.
func writePluginRepository(root string) error {
	group, artifact, _ := strings.Cut(pluginCoordinates, ":")
	version := pluginVersion()
	dir := filepath.Join(root, filepath.FromSlash(strings.ReplaceAll(group, ".", "/")), artifact, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	pom := `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>` + group + `</groupId>
  <artifactId>` + artifact + `</artifactId>
  <version>` + version + `</version>
</project>
`
	base := filepath.Join(dir, artifact+"-"+version)
	if err := os.WriteFile(base+".pom", []byte(pom), 0o600); err != nil {
		return err
	}
	return os.WriteFile(base+".jar", pluginJar, 0o600)
}

// fileURL is the file: URL of an absolute path, percent-encoded so that it
// holds no whitespace (coursier splits COURSIER_REPOSITORIES at whitespace
// when there is any). goos says how to read the path.
func fileURL(path, goos string) string {
	p := path
	if goos == "windows" {
		p = "/" + strings.ReplaceAll(p, `\`, "/")
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

var whitespace = regexp.MustCompile(`\s`)

// coursierRepositories is COURSIER_REPOSITORIES with ours in front of the
// user's value, or of coursier's own defaults when there is none. Coursier
// splits the value at whitespace when it has any, and at | otherwise.
func coursierRepositories(ours, original string) string {
	switch {
	case strings.TrimSpace(original) == "":
		return ours + "|ivy2Local|central"
	case whitespace.MatchString(original):
		return ours + " " + original
	}
	return ours + "|" + original
}

// withEnv returns environ with the variables of set replacing any of the
// same name. Names are compared without case on Windows, as it does.
func withEnv(environ, set []string) []string {
	name := func(kv string) string {
		k, _, _ := strings.Cut(kv, "=")
		if runtime.GOOS == "windows" {
			k = strings.ToUpper(k)
		}
		return k
	}
	replaced := map[string]bool{}
	for _, kv := range set {
		replaced[name(kv)] = true
	}
	var out []string
	for _, kv := range environ {
		if !replaced[name(kv)] {
			out = append(out, kv)
		}
	}
	return append(out, set...)
}
