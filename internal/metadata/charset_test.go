package metadata

import (
	"os"
	"path/filepath"
	"testing"
)

// Each .properties file is decoded as its tool reads it (#14): Gradle, sbt
// and coursier's mirror.properties from an InputStream (ISO-8859-1), so the
// UTF-8 bytes of "é" are the two characters "Ã©" and a Latin-1 "é" byte is
// "é"; coursier's credentials with the platform charset (UTF-8 on JDK 18
// and later), where a lone Latin-1 byte is U+FFFD.
func TestPropertiesCharset(t *testing.T) {
	const utf8E, latin1E = "\xc3\xa9", "\xe9"
	write := func(t *testing.T, path, content string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Run("gradle.properties", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "gradle.properties"), "corpUsername=u"+utf8E+"\ncorpPassword=p"+latin1E+"\n")
		props, _ := readGradleProperties(dir, t.TempDir(), func(string) string { return "" }, nil)
		if got := props["corpUsername"].value + " " + props["corpPassword"].value; got != "uÃ© pé" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("sbt credentials", func(t *testing.T) {
		path := write(t, filepath.Join(t.TempDir(), ".credentials"), "host=h\nuser=u"+utf8E+"\npassword=p"+latin1E+"\n")
		_, c, err := readProperties(path)
		if err != nil || c.Username != "uÃ©" || c.Password != "pé" {
			t.Errorf("got %q %q %v", c.Username, c.Password, err)
		}
	})
	t.Run("coursier credentials", func(t *testing.T) {
		path := write(t, filepath.Join(t.TempDir(), "credentials.properties"), "a.host=h\na.username=u"+utf8E+"\na.password=p"+latin1E+"\n")
		creds, _, err := readCoursierFile(path, "f")
		if err != nil || len(creds) != 1 || creds[0].username != "ué" || creds[0].password != "p�" {
			t.Errorf("got %+v %v", creds, err)
		}
	})
	t.Run("coursier mirror.properties", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "mirror.properties"), "m.from=https://repo1.maven.org/maven2\nm.to=https://mirror.example.com/"+latin1E+"\n")
		mirrors, _ := readCoursierMirrors("linux", t.TempDir(), func(name string) string {
			if name == "COURSIER_CONFIG_DIR" {
				return dir
			}
			return ""
		})
		if len(mirrors) != 1 || mirrors[0].to != "https://mirror.example.com/é" {
			t.Errorf("got %+v", mirrors)
		}
	})
}
