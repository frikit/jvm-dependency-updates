package extract

import (
	"reflect"
	"testing"
)

func TestJVMOptions(t *testing.T) {
	for in, want := range map[string][]string{
		"":                                nil,
		"  -Xmx1g\t-Da=1 ":                {"-Xmx1g", "-Da=1"},
		`"-Dy=a b" -Dz='c d' -Dq="" x`:    {"-Dy=a b", "-Dz=c d", "-Dq=", "x"},
		`-Dw="it's" -Dv='say "hi"'`:       {"-Dw=it's", `-Dv=say "hi"`},
		`-Dunterminated="a b`:             {"-Dunterminated=a b"},
		"-Dempty='' \n-Dnext=1\r\n-Dl=\f": {"-Dempty=", "-Dnext=1", "-Dl="},
	} {
		if got := JVMOptions(in); !reflect.DeepEqual(got, want) {
			t.Errorf("JVMOptions(%q) = %q, want %q", in, got, want)
		}
	}
}

// java -Dx=cmd with JAVA_TOOL_OPTIONS=-Dx=tool and JDK_JAVA_OPTIONS=-Dx=jdk
// prints cmd; without -Dx=cmd, jdk (JDK 21).
func TestLauncherProperties(t *testing.T) {
	env := map[string]string{
		"JAVA_TOOL_OPTIONS": `-Dx=tool -Dtool.only=1 "-Dspaced=a b" -D=bad -Dflag -Xmx1g`,
		"JDK_JAVA_OPTIONS":  "-Dx=jdk -Dx=jdk2",
	}
	props, sources := LauncherProperties(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	want := map[string]string{"x": "jdk2", "tool.only": "1", "spaced": "a b", "flag": ""}
	if !reflect.DeepEqual(props, want) {
		t.Errorf("props %q", props)
	}
	if sources["x"] != "JDK_JAVA_OPTIONS" || sources["tool.only"] != "JAVA_TOOL_OPTIONS" {
		t.Errorf("sources %q", sources)
	}
	if props, _ := LauncherProperties(nil); len(props) != 0 {
		t.Errorf("nil environment: %q", props)
	}
}
