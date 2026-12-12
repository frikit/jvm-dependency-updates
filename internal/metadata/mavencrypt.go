package metadata

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"
)

// Maven 3 encrypts settings.xml passwords with plexus-cipher and
// plexus-sec-dispatcher (2.0 in Maven 3.10.3): the master password in
// settings-security.xml is encrypted with a fixed passphrase, and server and
// proxy passwords with the master password. See
// https://maven.apache.org/guides/mini/guide-encryption.html.

// lineChar is Java's "." without DOTALL: anything but a line terminator.
const lineChar = `[^\n\r\x{85}\x{2028}\x{2029}]`

// encryptedValue is plexus-cipher's ENCRYPTED_STRING_PATTERN,
// .*?[^\\]?\{(.*?[^\\])\}.*: the encrypted part is the text after a { up to
// the next } that does not follow a backslash, so text may surround it
// ("reset on 2026-01-02 {...}") and \} does not end it. Maven tries
// matches() and then find(), whose start depends on the failed match for
// values with line breaks; a plain search is used here, so such a value
// may count as encrypted where Maven sends it as written. It is then
// skipped, never sent.
var encryptedValue = regexp.MustCompile(lineChar + `*?[^\\]?\{(` + lineChar + `*?[^\\])\}`)

// encryptedPart returns the encrypted part of a settings.xml password, as
// plexus-cipher's unDecorate does; ok is false for a plain password. Maven
// trims the value first.
func encryptedPart(password string) (string, bool) {
	m := encryptedValue.FindStringSubmatch(strings.TrimSpace(password))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// masterPassphrase encrypts the master password in settings-security.xml.
const masterPassphrase = "settings.security"

// decryptPBE is plexus-cipher's PBECipher.decrypt64. The text is base64
// (characters outside the alphabet are dropped, as plexus's decoder does)
// of an 8-byte salt, a byte giving the length of random padding at the
// end, and AES-128-CBC ciphertext with PKCS#5 padding. Key and IV are the
// two halves of SHA-256(password, salt).
func decryptPBE(text, password string) (string, error) {
	data, err := decodeBase64(text)
	if err != nil {
		return "", err
	}
	const saltSize = 8
	if len(data) < saltSize+1 {
		return "", errors.New("too short")
	}
	salt := data[:saltSize]
	// Java reads the pad length as a signed byte.
	padLen := int(int8(data[saltSize]))
	end := len(data) - padLen
	if padLen < 0 || end < saltSize+1 {
		return "", errors.New("bad padding length")
	}
	enc := data[saltSize+1 : end]
	if len(enc) == 0 || len(enc)%aes.BlockSize != 0 {
		return "", errors.New("bad ciphertext length")
	}
	sum := sha256.Sum256(append([]byte(password), salt...))
	block, err := aes.NewCipher(sum[:16])
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(enc))
	cipher.NewCBCDecrypter(block, sum[16:]).CryptBlocks(plain, enc)
	n := int(plain[len(plain)-1])
	if n == 0 || n > aes.BlockSize {
		return "", errors.New("bad padding")
	}
	for _, b := range plain[len(plain)-n:] {
		if int(b) != n {
			return "", errors.New("bad padding")
		}
	}
	plain = plain[:len(plain)-n]
	if !utf8.Valid(plain) {
		return strings.ToValidUTF8(string(plain), "�"), nil
	}
	return string(plain), nil
}

// decodeBase64 decodes as plexus-cipher's Base64.decodeBase64: characters
// outside the alphabet are dropped and an incomplete last group ignored.
func decodeBase64(text string) ([]byte, error) {
	clean := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=' {
			return r
		}
		return -1
	}, text)
	clean = clean[:len(clean)/4*4]
	return base64.StdEncoding.DecodeString(clean)
}

// mavenMaster is the master password of settings-security.xml, read once
// when a password needs it.
type mavenMaster struct {
	file     string // the settings-security.xml Maven reads first
	dir      string // relative relocations are resolved from here
	goos     string // for file: URLs; runtime.GOOS when empty
	read     bool
	password string
	source   string // the file the master password came from
	problem  string // why it cannot be used, naming the file; "" if it can
}

// maxRelocations stops a settings-security.xml that relocates to itself;
// plexus-sec-dispatcher would loop.
const maxRelocations = 8

// get reads the master password, following <relocation> as
// plexus-sec-dispatcher does: a relocation replaces the file, even one with
// a <master>; a relative path is relative to the directory Maven runs in;
// a file: URL is a file; ~ is not expanded. Other URLs are not fetched.
func (m *mavenMaster) get() (string, string) {
	if m.read {
		return m.password, m.problem
	}
	m.read = true
	location := m.file
	if location == "" {
		m.problem = "-Dsettings.security is empty"
		return "", m.problem
	}
	for range maxRelocations {
		file, err := securityPath(location, m.dir, m.goos)
		if err != nil {
			m.problem = err.Error()
			return "", m.problem
		}
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			m.problem = file + " does not exist"
			return "", m.problem
		}
		if err != nil {
			m.problem = file + " cannot be read"
			return "", m.problem
		}
		var doc struct {
			Master     *string `xml:"master"`
			Relocation string  `xml:"relocation"`
		}
		if err := xml.Unmarshal(data, &doc); err != nil {
			m.problem = file + " is not valid XML"
			return "", m.problem
		}
		if r := strings.TrimSpace(doc.Relocation); r != "" {
			location = r
			continue
		}
		if doc.Master == nil {
			m.problem = file + " has no master password"
			return "", m.problem
		}
		master := strings.TrimSpace(*doc.Master)
		if master == "" {
			// plexus-cipher decrypts nothing and keeps the empty value.
			m.password, m.source = "", file
			return m.password, ""
		}
		// The master password is decrypted even without braces.
		if part, ok := encryptedPart(master); ok {
			master = part
		}
		plain, err := decryptPBE(master, masterPassphrase)
		if err != nil {
			m.problem = "the master password in " + file + " cannot be decrypted"
			return "", m.problem
		}
		m.password, m.source = plain, file
		return m.password, ""
	}
	m.problem = m.file + " relocates more than " + fmt.Sprint(maxRelocations) + " times"
	return "", m.problem
}

// securityPath turns a settings-security.xml location into a file path, as
// plexus-sec-dispatcher's SecUtil opens it: a file: URL or a path, relative
// to dir.
func securityPath(location, dir, goos string) (string, error) {
	if i := strings.Index(location, "://"); i > 1 {
		if !strings.EqualFold(location[:i], "file") {
			return "", fmt.Errorf("settings-security.xml relocates to a %s URL, which jvmup does not read", location[:i])
		}
		if goos == "" {
			goos = runtime.GOOS
		}
		p, err := localPath(location, goos)
		if err != nil {
			return "", errors.New("settings-security.xml relocates to an invalid file URL")
		}
		return p, nil
	}
	if !filepath.IsAbs(location) && dir != "" {
		return filepath.Join(dir, location), nil
	}
	return location, nil
}

// decrypt returns the plain text of a settings.xml password. encrypted is
// false for a plain password, which is returned trimmed, as Maven's
// settings reader trims element text; problem says why
// an encrypted one cannot be decrypted, never with the password.
func (m *mavenMaster) decrypt(password string) (plain string, encrypted bool, problem string) {
	part, ok := encryptedPart(password)
	if !ok {
		return strings.TrimSpace(password), false, ""
	}
	// [attributes] select another decryptor (plexus-sec-dispatcher's
	// type=...), or Maven 4's format ({[name=master,cipher=...]...}).
	// Maven 3 has no such decryptors.
	if start, stop := strings.IndexByte(part, '['), strings.IndexByte(part, ']'); start >= 0 && stop > start+1 && strings.TrimSpace(part[start+1:stop]) != "" {
		return "", true, "it is in Maven 4's format (or names a decryptor), which jvmup does not decrypt"
	}
	master, problem := m.get()
	if problem != "" {
		return "", true, problem
	}
	plain, err := decryptPBE(part, master)
	if err != nil {
		return "", true, "it does not decrypt with the master password of " + m.source
	}
	return plain, true, ""
}
