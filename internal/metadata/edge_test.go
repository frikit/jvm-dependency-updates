package metadata

import (
	"reflect"
	"strings"
	"testing"
)

func TestParsePropertiesEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     map[string]string
	}{
		{"continuation at end of file", "a=x\\", map[string]string{"a": "x"}},
		{"escapes", `a=\t\n\r\fA\u00\q\\`, map[string]string{"a": "\t\n\r\fAu00q\\"}},
		{"bad unicode escape", `a=\uZZZZ`, map[string]string{"a": "uZZZZ"}},
		{"escaped separator in key", `a\=b\ c=d`, map[string]string{"a=b c": "d"}},
		{"key alone", "a\n", map[string]string{"a": ""}},
		{"old mac line endings", "a=1\rb=2\r", map[string]string{"a": "1", "b": "2"}},
		{"crlf continuation", "a=1\\\r\n   2\r\n", map[string]string{"a": "12"}},
		{"form feed separator", "a\fb", map[string]string{"a": "b"}},
		{"colon then equals", "a := b", map[string]string{"a": "= b"}},
		{"unicode", "名=値", map[string]string{"名": "値"}},
		{"comments and blank lines", "# x=1\n! y=2\n\n   \n", map[string]string{}},
		// Java does not skip a byte order mark: it is part of the first key.
		{"byte order mark", "\ufeffa=1", map[string]string{"\ufeffa": "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseProperties(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLowerBoundEdgeCases(t *testing.T) {
	for in, want := range map[string]string{
		"":             "",
		" 3.6.3 ":      "3.6.3",
		"(3.6,4)":      "3.6",
		"[ 3.9.0 ,)":   "3.9.0",
		"[,3)":         "",
		"[3.9.0":       "3.9.0",
		"${maven}":     "",
		"3.6.3, 3.9.0": "",
		"v3":           "",
	} {
		if got := lowerBound(in); got != want {
			t.Errorf("lowerBound(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecodeEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []string
		err      string
	}{
		{"latin-1", `<?xml version="1.0" encoding="ISO-8859-1"?><metadata><versioning><versions><version>1</version></versions></versioning></metadata>`, []string{"1"}, ""},
		{"blank versions dropped", `<metadata><versioning><versions><version> </version><version>2 </version></versions></versioning></metadata>`, []string{"2"}, ""},
		{"no versions", `<metadata/>`, []string{}, ""},
		{"unsupported charset", `<?xml version="1.0" encoding="EBCDIC"?><metadata/>`, nil, "invalid Maven metadata XML"},
		{"wrong root", `<project/>`, nil, "invalid Maven metadata XML"},
		{"truncated", `<metadata><versioning>`, nil, "invalid Maven metadata XML"},
		{"html error page", "<html><body>Not found</body></html>", nil, "invalid Maven metadata XML"},
		{"empty", "", nil, "invalid Maven metadata XML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decode(strings.NewReader(tc.in))
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("got %v, %v", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestDecodePOMEdgeCases(t *testing.T) {
	p, err := decodePOM(strings.NewReader(`<?xml version="1.0" encoding="windows-1252"?>
<project><description>a&nbsp;b</description><properties><a> 1 </a><b/></properties>
<distributionManagement><relocation><artifactId>new</artifactId></relocation></distributionManagement></project>`))
	if err != nil {
		t.Fatal(err)
	}
	if p.properties["a"] != "1" || p.properties["b"] != "" || p.relocation == nil || p.relocation.Artifact != "new" || p.relocation.Group != "" {
		t.Errorf("got %+v %+v", p, p.relocation)
	}
	for _, bad := range []string{"", "<metadata/>", "<project><properties>"} {
		if _, err := decodePOM(strings.NewReader(bad)); err == nil || err.Error() != "invalid POM XML" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
