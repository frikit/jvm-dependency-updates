package sbt

import (
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// credentialsFile is the file, next to the model, that the injected plugin
// writes the credentials sbt resolved to. jvmup creates it (empty, readable
// only by the user) before sbt runs; the plugin only fills it.
const credentialsFile = "credentials.json"

// projectCredentialsFile is the file, next to the model, that the injected
// plugin writes each project's own credentials to, in order, as
// sbt-scalafmt before 2.6 hands them to scalafmt-dynamic. Created as
// credentialsFile is.
const projectCredentialsFile = "project-credentials.json"

// readProjectCredentials returns each project's own credentials by
// projectKey; nil when the file cannot be read or decoded.
func readProjectCredentials(file string) map[string][]sbtCredential {
	data, err := os.ReadFile(file)
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var list []struct {
		Build       string          `json:"build"`
		Project     string          `json:"project"`
		Credentials []sbtCredential `json:"credentials"`
	}
	// The error is not shown: it could quote a secret.
	if json.Unmarshal(data, &list) != nil {
		return nil
	}
	out := map[string][]sbtCredential{}
	for _, e := range list {
		out[projectKey(e.Build, e.Project)] = e.Credentials
	}
	return out
}

func projectKey(build, project string) string { return build + "\x00" + project }

// sbtCredential is one entry of the credentials file: a DirectCredentials
// of sbt's allCredentials.
type sbtCredential struct {
	Host     string `json:"host"`
	Realm    string `json:"realm"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// readCredentials returns the credentials in the file, matched by host as
// sbt matches them. The realm only goes into the source text: jvmup sends
// them with the first request. ok is false when the file exists but cannot
// be read or decoded; an empty or missing file means none.
func readCredentials(file string) (creds []model.Credential, ok bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, os.IsNotExist(err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, true
	}
	var list []sbtCredential
	// The error is not shown: it could quote a secret.
	if json.Unmarshal(data, &list) != nil {
		return nil, false
	}
	for i := range list {
		list[i].Host = strings.ToLower(strings.TrimSpace(list[i].Host))
	}
	// sbt keeps them in a hash map: sort them, so the entry used for a host
	// with several (the first) is the same every run.
	slices.SortFunc(list, func(a, b sbtCredential) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(a.Realm, b.Realm),
			strings.Compare(a.Username, b.Username), strings.Compare(a.Password, b.Password))
	})
	for _, c := range list {
		h := c.Host
		if h == "" || c.Username == "" {
			continue
		}
		source := "sbt's credentials for host " + h
		if c.Realm != "" {
			source += " (realm " + c.Realm + ")"
		}
		cred := model.Credential{Host: h, Username: c.Username, Password: c.Password, Source: source}
		if !slices.ContainsFunc(creds, func(o model.Credential) bool {
			return o.Host == cred.Host && o.Username == cred.Username && o.Password == cred.Password
		}) {
			creds = append(creds, cred)
		}
	}
	return creds, true
}
