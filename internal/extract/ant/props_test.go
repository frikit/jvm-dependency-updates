package ant

import "testing"

// A key alone on its line of a property file defines the property with an
// empty value, as java.util.Properties (and so Ant) reads it; Ant
// properties are immutable, so a later definition does not replace it.
func TestPropertyFileKeyAlone(t *testing.T) {
	p := extractDir(t, map[string]string{
		"versions.properties": "lib.version\nother.version = 2\n",
		"build.xml": `<project xmlns:resolver="antlib:org.apache.maven.resolver.ant">
  <property file="versions.properties"/>
  <property name="lib.version" value="9"/>
  <resolver:dependencies id="compile">
    <resolver:dependency coords="a:b:${lib.version}"/>
    <resolver:dependency coords="a:c:${other.version}"/>
    <resolver:dependency coords="a:d:${unset.version}"/>
  </resolver:dependencies>
</project>`,
	})
	equal(t, "dependencies", summaries(module(t, p, "build.xml")), []string{
		"a:b:",
		"a:c:2",
		"a:d:${unset.version} unchecked=unresolved property ${unset.version}",
	})
}

// Ant's <property file> loads the file from an InputStream: ISO-8859-1, so
// a Latin-1 byte is that character and UTF-8 bytes are two (#14).
func TestPropertyFileLatin1(t *testing.T) {
	p := extractDir(t, map[string]string{
		"versions.properties": "a.version=1-\xe9\nb.version=2-\xc3\xa9\n",
		"build.xml": `<project xmlns:resolver="antlib:org.apache.maven.resolver.ant">
  <property file="versions.properties"/>
  <resolver:dependencies id="compile">
    <resolver:dependency coords="a:a:${a.version}"/>
    <resolver:dependency coords="a:b:${b.version}"/>
  </resolver:dependencies>
</project>`,
	})
	equal(t, "dependencies", summaries(module(t, p, "build.xml")), []string{"a:a:1-\u00e9", "a:b:2-\u00c3\u00a9"})
}
