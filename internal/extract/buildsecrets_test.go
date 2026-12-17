package extract

import (
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The environment variables and system properties that build code reads
// by a literal name, in Scala, Groovy, Kotlin and Java (#61).
func TestReadNames(t *testing.T) {
	src := `ThisBuild / version := sys.env("A_PW") + sys.env.get("B") + sys.env.getOrElse("C", "x")
val d = scala.util.Properties.envOrElse("D", "") + Properties.envOrNone("E")
def f = System.getenv("F") + System.getenv().get("G") + System.getenv()['H'] + System.getenv( 'I' )
password = providers.environmentVariable("J").get()
val p = sys.props("corp.pw") + sys.props.get("p2") + System.getProperty("p3") + providers.systemProperty("p4").get() + Properties.propOrElse("p5", "")
val n = sys.env(name) // not literal
val m = mysys.env("NOT")`
	env, props := ReadNames([]byte(src + "\n" + src))
	if want := []string{"A_PW", "B", "C", "D", "E", "F", "G", "H", "I", "J"}; !reflect.DeepEqual(env, want) {
		t.Errorf("env %q, want %q", env, want)
	}
	if want := []string{"corp.pw", "p2", "p3", "p4", "p5"}; !reflect.DeepEqual(props, want) {
		t.Errorf("props %q, want %q", props, want)
	}
}

// What build code read is masked, but not an existing path, a URL without
// credentials, or a value too short to be one; a URL with a token in its
// query is (#61).
func TestMaskReadValues(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	t.Setenv("JVMUP_T_PW", "Read-Valu3-61")
	t.Setenv("JVMUP_T_DIR", dir)
	t.Setenv("JVMUP_T_URL", "https://repo.example/m2")
	t.Setenv("JVMUP_T_TOKEN_URL", "https://repo.example/m2?k=Qu3ry-Valu3")
	t.Setenv("JVMUP_T_SHORT", "abc")
	MaskReadValues([]string{"JVMUP_T_PW", "JVMUP_T_DIR", "JVMUP_T_URL", "JVMUP_T_TOKEN_URL", "JVMUP_T_SHORT", "JVMUP_T_UNSET"},
		[]string{"corp.pw", "corp.none"}, map[string]string{"corp.pw": "Prop-Valu3-61", "other": "Other-Valu3-61"})
	in := "Read-Valu3-61 Prop-Valu3-61 Other-Valu3-61 " + dir + " https://repo.example/m2 https://repo.example/m2?k=Qu3ry-Valu3 abc"
	want := "*** *** Other-Valu3-61 " + dir + " https://repo.example/m2 *** abc"
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestUnreportedNote(t *testing.T) {
	if n := UnreportedNote("sbt", false); !strings.HasPrefix(n, "jvmup: sbt failed before it reported") || !strings.HasSuffix(n, "secret\n") {
		t.Errorf("note %q", n)
	}
	if n := UnreportedNote("Gradle", true); !strings.HasPrefix(n, "jvmup: Gradle was stopped before it reported") {
		t.Errorf("note %q", n)
	}
}
