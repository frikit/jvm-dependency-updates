// Package netrc reads a .netrc file, as Bazel does, for the credentials of
// the hosts it names.
package netrc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Path is the .netrc file Bazel reads for Maven downloads: .netrc in the
// home directory, also on Windows (%USERPROFILE%\.netrc). rules_jvm_external
// reads neither $NETRC nor _netrc.
func Path(home string) string { return filepath.Join(home, ".netrc") }

// Read returns the credentials of each machine entry of the file at path,
// keyed by host name. The default entry, which Bazel sends to any other
// host, is left out: jvmup sends credentials only to a host named for them.
// A missing file has none.
func Read(path, source string) ([]model.Credential, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return Parse(string(data), source), nil
}

// Parse reads the machine, login and password tokens of a .netrc. A macdef
// runs to the next blank line and is skipped.
func Parse(text, source string) []model.Credential {
	var out []model.Credential
	var cur *model.Credential
	flush := func() {
		if cur != nil && cur.Host != "" && cur.Username != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if j := strings.Index(line, "#"); j >= 0 && (j == 0 || line[j-1] == ' ' || line[j-1] == '\t') {
			line = line[:j]
		}
		tok := strings.Fields(line)
		for k := 0; k < len(tok); k++ {
			next := func() string {
				if k+1 < len(tok) {
					k++
					return tok[k]
				}
				return ""
			}
			switch tok[k] {
			case "machine":
				flush()
				cur = &model.Credential{Host: strings.ToLower(next()), Source: source}
			case "default":
				flush()
				// Its login and password are read and dropped.
				cur = &model.Credential{}
			case "login":
				if v := next(); cur != nil {
					cur.Username = v
				}
			case "password":
				if v := next(); cur != nil {
					cur.Password = v
				}
			case "account":
				next()
			case "macdef":
				flush()
				// The macro's body runs to the next empty line.
				for i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" {
					i++
				}
				k = len(tok)
			}
		}
	}
	flush()
	return out
}
