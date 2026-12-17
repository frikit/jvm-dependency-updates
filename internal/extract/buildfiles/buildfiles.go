// Package buildfiles holds helpers shared by the static readers of
// Starlark build files (Bazel, Pants, Please, Buck2).
package buildfiles

import (
	"cmp"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

// Find returns the files below root whose base name matches, sorted. It
// skips dot directories, the directories in skip (relative slash paths) and
// symbolic links such as bazel-out.
func Find(root string, match func(name string) bool, skip ...string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains(skip, rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && match(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	slices.Sort(files)
	return files, err
}

// Rel returns path relative to root with forward slashes.
func Rel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

// Repository turns a repository URL from a build file into a model
// repository. Userinfo is dropped from both ID and URL, so credentials
// written into a build file never reach the model; they come from the
// sources in docs/repositories-and-credentials.md instead. The host is the
// one net/url reads; a URL whose host a password would give is refused
// with a *redact.RefusedError (see redact.Repository), and the repository
// must be left out. Maven Central's canonical URL maps to
// model.MavenCentral, so it is looked up only once.
func Repository(raw string) (model.Repository, error) {
	raw = strings.TrimSpace(raw)
	u, err := redact.Repository(raw)
	if _, refused := err.(*redact.RefusedError); refused {
		return model.Repository{}, err
	}
	central := ""
	if err == nil && u.Host != "" {
		raw, central = redact.RepositoryURL(raw, u), u.String()
	} else {
		// Not a URL with a host: there is no userinfo to keep, but text
		// shaped like one is still redacted.
		raw = redact.URL(raw)
	}
	if strings.TrimSuffix(cmp.Or(central, raw), "/") == strings.TrimSuffix(model.MavenCentral.URL, "/") {
		return model.MavenCentral, nil
	}
	return model.Repository{ID: strings.TrimSuffix(raw, "/"), URL: raw}, nil
}

// Userinfo returns the user and password written into the repository URL
// raw, percent-decoded, and its lower-cased host: rules_jvm_external takes
// repository credentials from there. A URL Repository refuses, or one
// without a user, gives none.
func Userinfo(raw string) (user, password, host string, ok bool) {
	raw = strings.TrimSpace(raw)
	if _, err := redact.Repository(raw); err != nil {
		return "", "", "", false
	}
	u, _ := url.Parse(raw) // redact.Repository has parsed it
	if u.User == nil || u.User.Username() == "" || u.Host == "" {
		return "", "", "", false
	}
	password, _ = u.User.Password()
	return u.User.Username(), password, strings.ToLower(u.Host), true
}

// RawUserinfo returns the user and password of an http(s) repository URL
// as coursier reads them (Mill, scala-cli): the raw user information, its
// percent escapes kept, before the only @ of the authority, split at the
// first colon. A URL Repository refuses gives none, and so does one
// without a user.
func RawUserinfo(raw string) (user, password string, u *url.URL, ok bool) {
	raw = strings.TrimSpace(raw)
	u, err := redact.Repository(raw)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", "", nil, false
	}
	_, rest, found := strings.Cut(raw, "://")
	if !found {
		return "", "", nil, false
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if strings.Count(authority, "@") != 1 {
		return "", "", nil, false
	}
	userinfo, _, _ := strings.Cut(authority, "@")
	user, password, _ = strings.Cut(userinfo, ":")
	if user == "" {
		return "", "", nil, false
	}
	return user, password, u, true
}

// Redact removes user information from every URL in s, for messages that
// quote build file text: everything from "://" to the last @ of the URL, so
// a password with an unencoded @, / or ? is removed whole.
func Redact(s string) string { return redact.Text(s) }

// Kind returns model.KindScala for the language libraries and
// model.KindLibrary otherwise.
func Kind(group, artifact string) string {
	switch group + ":" + artifact {
	case "org.scala-lang:scala-library", "org.scala-lang:scala3-library_3",
		"org.jetbrains.kotlin:kotlin-stdlib", "org.clojure:clojure":
		return model.KindScala
	}
	return model.KindLibrary
}

// SkippedWarnings warns about calls to any of funcs inside statements the
// Starlark reader did not evaluate, such as a macro body or an if block.
func SkippedWarnings(file string, f *starlark.File, funcs ...string) []string {
	var out []string
	for _, s := range f.Skipped {
		for _, c := range s.Calls {
			if slices.Contains(funcs, c) {
				out = append(out, fmt.Sprintf("%s:%d: %s in a %s was not read", file, s.Line, c, s.Reason))
				break
			}
		}
	}
	return out
}

// Fields builds a dependency from group, artifact and version arguments;
// arg is starlark.Call.Arg or a lookup in a dict.
func Fields(arg func(name string, pos int) (starlark.Value, bool), src *model.Source) model.Dependency {
	d := model.Dependency{Source: src}
	var reasons []string
	for i, f := range []*string{&d.Group, &d.Artifact, &d.Version} {
		name := []string{"group", "artifact", "version"}[i]
		v, ok := arg(name, i)
		if !ok {
			if name != "version" {
				reasons = append(reasons, "no "+name)
			}
			continue
		}
		s, unknown := Text(v)
		*f = s
		if unknown != "" {
			reasons = append(reasons, unknown)
		}
	}
	d.Kind = Kind(d.Group, d.Artifact)
	if len(reasons) > 0 {
		d.UncheckedReason = reasons[0]
	}
	return d
}

// Text returns the value of a string argument, or why it cannot be used.
func Text(v starlark.Value) (string, string) {
	switch {
	case v.Kind == starlark.String && v.Unknown == "":
		return v.Str, ""
	case v.Kind == starlark.String:
		return v.Str, v.Unknown
	case v.Kind == starlark.Unknown:
		return "${" + v.Expr + "}", v.Unknown
	}
	return "", "not a string"
}

// Setting is one key of an INI-style config file such as .plzconfig or
// .buckconfig.
type Setting struct {
	Section string // lower case; [Plugin "java"] becomes plugin "java"
	Key     string // lower case
	Value   string
	Line    int
}

// ReadINI parses the git-config-like format of .plzconfig and .buckconfig:
// [section] or [section "sub"] headers, key = value lines continued with a
// trailing backslash, ; and # comments. Keys may repeat; other lines are
// ignored.
func ReadINI(name string, data []byte) ([]Setting, error) {
	var out []Setting
	section := ""
	// Git, whose format this is, skips a UTF-8 byte order mark.
	lines := strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n")
	for i := 0; i < len(lines); i++ {
		n := i + 1
		line := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		// A trailing backslash continues the value on the next line.
		for strings.HasSuffix(line, `\`) && i+1 < len(lines) {
			i++
			line = strings.TrimSuffix(line, `\`) + strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		}
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				return nil, fmt.Errorf("%s:%d: unterminated section header", name, n)
			}
			head := strings.TrimSpace(line[1:end])
			if i := strings.IndexByte(head, '"'); i >= 0 {
				head = strings.ToLower(strings.TrimSpace(head[:i])) + ` "` + strings.ToLower(strings.Trim(head[i:], `"`)) + `"`
			} else {
				head = strings.ToLower(head)
			}
			section = head
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			// Bare boolean keys, <file:...> includes: nothing jvmup reads.
			continue
		}
		value = strings.TrimSpace(value)
		for _, c := range []string{" ;", " #", "\t;", "\t#"} {
			if i := strings.Index(value, c); i >= 0 {
				value = strings.TrimSpace(value[:i])
			}
		}
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		out = append(out, Setting{Section: section, Key: strings.ToLower(strings.TrimSpace(key)), Value: value, Line: n})
	}
	return out, nil
}

// Values returns every value of section.key in order.
func Values(settings []Setting, section, key string) []string {
	var out []string
	for _, s := range settings {
		if s.Section == section && s.Key == key {
			out = append(out, s.Value)
		}
	}
	return out
}
