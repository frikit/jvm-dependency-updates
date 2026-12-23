package gradle

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// repoCredential is one entry of the credentials files the init script
// writes next to the exports (credentials.json for the main build,
// credentials-<hash>.json for a nested build): the username and password
// Gradle resolved for one of the build's Maven repositories, or the HTTP
// header it sends to one with an HttpHeaderAuthentication. Unsent marks HTTP
// header credentials it holds but does not send (model.Credential's Unsent).
type repoCredential struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	HeaderName  string `json:"headerName"`
	HeaderValue string `json:"headerValue"`
	Unsent      bool   `json:"unsent"`
}

// readCredentials reads every credentials file in dir. A file that cannot
// be read or decoded is skipped; ok is false when that happened.
func readCredentials(dir string) (entries []repoCredential, ok bool) {
	return readEntries(dir, "credentials*.json")
}

// readSecrets reads the files the init script writes, in the same form,
// for a build that failed before it was exported (secrets.json,
// secrets-<hash>.json): their credentials are only masked in Gradle's
// output, never matched to the model's repositories.
func readSecrets(dir string) []repoCredential {
	entries, _ := readEntries(dir, "secrets*.json")
	return entries
}

// maskedValue is one entry of the files the init script writes for the
// other credentials Gradle sends to the repositories (masked.json,
// masked-<hash>.json): the value of an HTTP header, an AWS secret key or
// session token, or the password credentials of an Ivy repository. They are
// only masked in Gradle's output, never put in the model.
type maskedValue struct {
	Header   string `json:"header"`
	Secret   string `json:"secret"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// readMasked reads the masked files in dir; a file that cannot be read or
// decoded is skipped.
func readMasked(dir string) []maskedValue {
	entries, _ := readFiles[maskedValue](dir, "masked*.json")
	return entries
}

// readEntries reads the files in dir that match pattern.
func readEntries(dir, pattern string) (entries []repoCredential, ok bool) {
	return readFiles[repoCredential](dir, pattern)
}

// readFiles reads the files in dir that match pattern, each a JSON list of
// T. ok is false when one could not be read or decoded.
func readFiles[T any](dir, pattern string) (entries []T, ok bool) {
	ok = true
	for _, file := range matchingFiles(dir, pattern) {
		data, err := os.ReadFile(file)
		if err != nil {
			ok = false
			continue
		}
		var list []T
		// The error is not shown: it could quote a secret.
		if json.Unmarshal(data, &list) != nil {
			ok = false
			continue
		}
		entries = append(entries, list...)
	}
	return entries, ok
}

// userPass is what Gradle sends to a repository: a username and password,
// or an HTTP header; or that it sends nothing it holds (unsent).
type userPass struct {
	username, password, headerName, headerValue string
	unsent                                      bool
}

// credential is c as a credential of the model, for jvmup to send as Gradle
// does: the header with every request to the repository's host and port,
// as the username and password are.
func (c userPass) credential(source string) model.Credential {
	cred := model.Credential{Username: c.username, Password: c.password, Source: source, Unsent: c.unsent}
	if c.headerName != "" {
		cred.Headers = map[string]string{c.headerName: c.headerValue}
	}
	return cred
}

// buildCredentials matches the credentials Gradle resolved to the
// repositories of the merged model p. Gradle names repositories per
// repository handler, and unnamed ones are all "maven", so two repositories
// of the build tree can share a name. A credential is keyed by repository
// ID only when every repository with that ID gets the same one; otherwise it
// is keyed by host when every repository on that host gets the same one, and
// else it is not used, with a warning. An HTTP header (or unsent ones) is
// keyed by the ID and URL of each repository that gets it instead of by host.
func buildCredentials(p *model.Project, entries []repoCredential) ([]model.Credential, []string) {
	byURL := map[string]userPass{}
	conflict := map[string]bool{}
	for _, e := range entries {
		if e.Username == "" && e.HeaderName == "" && !e.Unsent || e.URL == "" {
			continue
		}
		k := normURL(e.URL)
		c := userPass{e.Username, e.Password, e.HeaderName, e.HeaderValue, e.Unsent}
		if old, ok := byURL[k]; ok && old != c {
			conflict[k] = true
		}
		byURL[k] = c
	}
	credentialFor := func(u string) (userPass, bool) {
		k := normURL(u)
		c, ok := byURL[k]
		return c, ok && !conflict[k]
	}
	// The model's repositories: the URLs of each ID and of each host.
	var ids []string
	urlsOf := map[string][]string{}
	urlsAt := map[string][]string{}
	add := func(r model.Repository) {
		u := normURL(r.URL)
		if _, ok := urlsOf[r.ID]; !ok {
			ids = append(ids, r.ID)
		}
		if !slices.Contains(urlsOf[r.ID], u) {
			urlsOf[r.ID] = append(urlsOf[r.ID], u)
		}
		if h := host(u); h != "" && !slices.Contains(urlsAt[h], u) {
			urlsAt[h] = append(urlsAt[h], u)
		}
	}
	for _, m := range p.Modules {
		for _, r := range m.Repositories {
			add(r)
		}
		for _, r := range m.PluginRepositories {
			add(r)
		}
	}
	// same returns the credential every URL gets, if they all get one.
	same := func(urls []string) (userPass, bool) {
		var first userPass
		for i, u := range urls {
			c, ok := credentialFor(u)
			if !ok || i > 0 && c != first {
				return userPass{}, false
			}
			first = c
		}
		return first, len(urls) > 0
	}
	var creds []model.Credential
	var warnings []string
	usedHost := map[string]bool{}
	for _, id := range ids {
		urls := urlsOf[id]
		if c, ok := same(urls); ok && id != "" {
			cred := c.credential("Gradle's credentials for repository " + id)
			cred.RepositoryID = id
			if hosts := distinctHosts(urls); len(hosts) == 1 {
				cred.Host = hosts[0]
			}
			creds = append(creds, cred)
			continue
		}
		for _, u := range urls {
			c, ok := credentialFor(u)
			if !ok && !conflict[normURL(u)] {
				continue
			}
			// An HTTP header goes to this repository alone: Gradle binds it
			// to the repository's host and port, and the host of another
			// repository may be the same with another port.
			if ok && id != "" && (c.headerName != "" || c.unsent) {
				cred := c.credential("Gradle's credentials for repository " + id)
				cred.RepositoryID, cred.RepositoryURL, cred.Host = id, u, host(u)
				creds = append(creds, cred)
				continue
			}
			h := host(u)
			if usedHost[h] {
				continue
			}
			if c, ok := same(urlsAt[h]); ok && h != "" {
				usedHost[h] = true
				cred := c.credential("Gradle's credentials for repository " + id)
				cred.Host = h
				creds = append(creds, cred)
				continue
			}
			warnings = append(warnings, fmt.Sprintf("Gradle's credentials for repository %s are not used: other repositories named %s or on the same host get other credentials; give the repository a name of its own", id, id))
		}
	}
	return creds, slices.Compact(warnings)
}

func normURL(u string) string { return strings.TrimRight(u, "/") }

// host returns the host and port of a repository URL, or "".
func host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "file" {
		return ""
	}
	return strings.ToLower(u.Host)
}

func distinctHosts(urls []string) []string {
	var hosts []string
	for _, u := range urls {
		if h := host(u); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// credentialProblem is one entry of the problems files the init script
// writes next to the exports (problems.json, problems-<hash>.json): a
// repository whose credentials it could not read on this Gradle version.
// It holds class names only, never a message or a value.
type credentialProblem struct {
	Repository string `json:"repository"`
	Provider   string `json:"provider"` // a credentials provider of a kind the script does not know
	Error      string `json:"error"`    // the class of the exception the script caught
}

// problemWarnings reads the problems files in dir and turns them into
// warnings for the Gradle version that wrote them.
func problemWarnings(dir, gradleVersion string) []string {
	files := matchingFiles(dir, "problems*.json")
	what := "Gradle"
	if gradleVersion != "" {
		what += " " + gradleVersion
	}
	var warnings []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		var list []credentialProblem
		if err != nil || json.Unmarshal(data, &list) != nil {
			warnings = append(warnings, "the problems "+what+" had reading repository credentials could not be read")
			continue
		}
		for _, e := range list {
			repo := "the repositories"
			if e.Repository != "" {
				repo = "repository " + e.Repository
			}
			var w string
			switch {
			case e.Provider != "":
				w = fmt.Sprintf("%s keeps the credentials of %s in a way jvmup does not know (%s), so they were not read", what, repo, e.Provider)
			default:
				w = fmt.Sprintf("reading the credentials of %s failed on %s (%s)", repo, what, e.Error)
			}
			warnings = append(warnings, w+"; jvmup uses the credential files it reads itself")
		}
	}
	slices.Sort(warnings)
	return slices.Compact(warnings)
}

// addBuildCredentials reads the credentials files in dir and puts what
// Gradle resolved into p.Build. Nothing here fails the export.
func addBuildCredentials(p *model.Project, dir string) {
	entries, ok := readCredentials(dir)
	if !ok {
		p.Warnings = append(p.Warnings, "Gradle's repository credentials could not be read; jvmup uses the credential files it reads itself")
	}
	p.Warnings = append(p.Warnings, problemWarnings(dir, p.ToolVersion)...)
	creds, warnings := buildCredentials(p, entries)
	p.Warnings = append(p.Warnings, warnings...)
	if len(creds) > 0 {
		if p.Build == nil {
			p.Build = &model.BuildConfig{}
		}
		p.Build.Credentials = append(p.Build.Credentials, creds...)
	}
}
