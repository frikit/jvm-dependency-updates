package metadata

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"net/url"
	"slices"
	"strings"
)

// wrapperFolders are the names of the folder that each kind of Maven
// wrapper unpacks the distribution named by .mvn/wrapper/maven-wrapper.properties
// (data) to, below its folder in ~/.m2/wrapper/dists: script, for the
// script-only wrapper (<name>/<hash>/), and jar, for the wrapper that runs
// maven-wrapper.jar (<name>-bin/<hash>/<name>/). getenv reads MVNW_REPOURL,
// which each rewrites the URL with before it hashes it (#153):
//
//   - mvnw of Maven Wrapper 3.3: the URL as the script reads it (the text
//     after "distributionUrl=", white space removed; shellDistributionURL),
//     hashed as Java's String.hashCode over its bytes, in hex
//     (hash_string; byteHash);
//   - mvnw.cmd: the URL as PowerShell's ConvertFrom-StringData reads it,
//     its MD5 (3.3.2) or SHA-256 (3.3.4) in hex;
//   - maven-wrapper.jar 3.x: the java.net.URI, hashed as URI.hashCode, in
//     hex (PathAssembler.getHash; uriHash); 3.1 hashes the URL as written, as
//     MVNW_REPOURL changes only where it downloads from;
//   - the earlier io.takari maven-wrapper (0.5.6): the MD5 of the URL as
//     written, as a number in base 32 (PathAssembler.getMd5Hash).
//
// From the sources of Maven Wrapper 3.1.1, 3.2.0, 3.3.2 and 3.3.4 and of
// io.takari maven-wrapper 0.5.6; the three folders of one 3.9.9
// distribution URL a wrapper cache held, 3477a4f1, 33b4b2b4 and
// 4nf9hui3q3djbarqar9g711ggc, are those of mvnw, the 3.x JAR and the
// takari JAR.
//
// cmd is mvnw.cmd when it runs the build (on Windows), nil for mvnw: the
// script's own hash comes first, SHA-256 or MD5 as cmd computes it, then
// the others.
func wrapperFolders(data []byte, props map[string]string, getenv func(string) string, cmd []byte) (script, jar []string) {
	repoURL := getenv("MVNW_REPOURL")
	if raw := shellDistributionURL(data); raw != "" {
		script = append(script, byteHash(mvnwRepoURL(raw, repoURL)))
	}
	if dist := props["distributionUrl"]; dist != "" {
		win := dist
		if repoURL != "" {
			const pattern = "/org/apache/maven/"
			if i := strings.LastIndex(win, pattern); i >= 0 {
				win = win[i+len(pattern):]
			}
			win = repoURL + pattern + win
		}
		m, s := md5.Sum([]byte(win)), sha256.Sum256([]byte(win))
		hashes := []string{hex.EncodeToString(m[:]), hex.EncodeToString(s[:])}
		if cmd != nil && !bytes.Contains(cmd, []byte("Cryptography.MD5]")) {
			// mvnw.cmd 3.3.4 and later: SHA-256.
			hashes[0], hashes[1] = hashes[1], hashes[0]
		}
		if cmd != nil {
			script = append(hashes, script...)
		} else {
			script = append(script, hashes...)
		}
		u := dist
		if repoURL != "" {
			if p, err := url.Parse(dist); err == nil && p.Scheme != "" {
				path := p.Path
				if i := strings.Index(path, "org/apache/maven"); i > 1 {
					path = "/" + path[i:]
				}
				u = strings.TrimSuffix(repoURL, "/") + path
			}
		}
		for _, v := range []string{u, dist} {
			if h := uriHash(v); h != "" && !slices.Contains(jar, h) {
				jar = append(jar, h)
			}
		}
		sum := md5.Sum([]byte(dist))
		jar = append(jar, new(big.Int).SetBytes(sum[:]).Text(32))
	}
	return script, jar
}
