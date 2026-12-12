package extract

import "testing"

func TestProperty(t *testing.T) {
	for _, tc := range []struct {
		name, data, value string
		line              int
		found             bool
	}{
		{"equals", "a=1\nkey=value\n", "value", 2, true},
		{"colon and spaces", "key : https\\://host/x\r\n", "https://host/x", 1, true},
		{"whitespace separator", "key   value  \n", "value", 1, true},
		{"continuation", "# c\nkey=one\\\n    two\n", "onetwo", 2, true},
		{"escaped backslash is not a continuation", "key=a\\\\\nother=b\n", `a\`, 1, true},
		{"last wins", "key=1\n!key=2\nkey=3\n", "3", 3, true},
		{"comment only", "# key=1\n", "", 0, false},
		{"prefix of another key", "keys=1\n", "", 0, false},
		{"empty value", "key=\n", "", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, line, found := Property([]byte(tc.data), "key")
			if value != tc.value || line != tc.line || found != tc.found {
				t.Fatalf("got %q line %d found %v", value, line, found)
			}
		})
	}
}

// Property trims trailing white space for versions and URLs; PropertyExact
// keeps it, as java.util.Properties does, for credentials (#10).
func TestPropertyExact(t *testing.T) {
	data := []byte("key=p\\u0040ss \t\n")
	if v, _, _ := Property(data, "key"); v != "p@ss" {
		t.Errorf("Property = %q", v)
	}
	if v, line, ok := PropertyExact(data, "key"); v != "p@ss \t" || line != 1 || !ok {
		t.Errorf("PropertyExact = %q %d %v", v, line, ok)
	}
	if _, _, ok := PropertyExact(data, "other"); ok {
		t.Error("found a missing key")
	}
}
