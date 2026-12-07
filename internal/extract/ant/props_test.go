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
