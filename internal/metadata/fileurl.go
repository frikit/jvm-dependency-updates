package metadata

import (
	"errors"
	"net/url"
	"path"
	"strings"
)

var errNotLocal = errors.New("expected a local absolute file repository path")

func isFileURL(raw string) bool { return len(raw) >= 5 && strings.EqualFold(raw[:5], "file:") }

// localPath returns the directory a file: repository URL names, using the
// path syntax of goos. Besides file:/path and file:///path (host empty or
// localhost) it accepts the forms Windows tools write: file:/C:/repo,
// file:///C:/repo, file://localhost/C:/repo, file:C:/repo, file://C:/repo and
// file://C:\repo (which is not a valid URL).
func localPath(raw, goos string) (string, error) {
	windows := goos == "windows"
	u, err := url.Parse(raw)
	if err != nil || (windows && (u.Opaque != "" || isDriveHost(u.Host))) {
		if windows {
			if p, ok := drivePath(raw); ok {
				return p, nil
			}
		}
		if err != nil {
			return "", errors.New("invalid repository URL")
		}
		return "", errNotLocal
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", errNotLocal
	}
	p := u.Path
	if !windows {
		if !path.IsAbs(p) {
			return "", errNotLocal
		}
		return p, nil
	}
	if strings.HasPrefix(p, "/") && hasDrive(p[1:]) {
		p = p[1:]
	}
	p = strings.ReplaceAll(p, "/", `\`)
	if !hasDrive(p) && !strings.HasPrefix(p, `\\`) {
		return "", errNotLocal
	}
	return p, nil
}

// drivePath reads a Windows drive path that follows the scheme directly, as
// in file:C:\repo or file://C:\repo.
func drivePath(raw string) (string, bool) {
	rest := strings.TrimLeft(raw[len("file:"):], "/")
	if unescaped, err := url.PathUnescape(rest); err == nil {
		rest = unescaped
	}
	if !hasDrive(rest) {
		return "", false
	}
	return strings.ReplaceAll(rest, "/", `\`), true
}

func isDriveLetter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

// hasDrive reports whether s starts with an absolute drive path (C:\ or C:/).
func hasDrive(s string) bool {
	return len(s) >= 3 && isDriveLetter(s[0]) && s[1] == ':' && (s[2] == '/' || s[2] == '\\')
}

func isDriveHost(host string) bool { return len(host) == 2 && isDriveLetter(host[0]) && host[1] == ':' }
