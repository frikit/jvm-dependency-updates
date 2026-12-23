package bazel

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// What Bazel's Gson parses in MODULE.bazel.lock, each case a change to a
// lock file of the running Bazel's schema: the same results with Bazel
// 7.7.3 (Gson 2.9.0), 8.9.0 and 9.3.3 (Gson 2.11.0), bazel mod graph
// --lockfile_mode=error (#145).
func TestGsonJSON(t *testing.T) {
	const head = "{\n  \"lockFileVersion\": 28,\n"
	const tail = "  \"selectedYankedVersions\": {}\n}\n"
	for _, tc := range []struct {
		name, text string
		err        string // "" when Gson reads the file
	}{
		{name: "plain", text: head + tail},
		{name: "a // comment", text: head + "  // a comment\n" + tail},
		{name: "a # comment", text: head + "  # a comment\n" + tail},
		{name: "a /* */ comment", text: head + "  /* a\n comment */\n" + tail},
		{name: "an unterminated comment after the value", text: head + tail + "/* x", err: "setLenient"},
		{name: "an unterminated comment", text: head + "/* x", err: "Unterminated comment"},
		{name: "an unquoted name", text: head + "  selectedYankedVersions: {}\n}\n"},
		{name: "a single-quoted name", text: head + "  'selectedYankedVersions': {}\n}\n"},
		{name: "= after a name", text: head + "  \"selectedYankedVersions\" = {}\n}\n"},
		{name: "=> after a name", text: head + "  \"selectedYankedVersions\" => {}\n}\n"},
		{name: "; between members", text: head + "  \"zz\": 1;\n" + tail},
		{name: "\\v after the colon", text: "{\n  \"lockFileVersion\":\x0b28,\n" + tail},
		{name: "\\f after the colon", text: "{\n  \"lockFileVersion\":\x0c28,\n" + tail, err: "Expected value at line 2 column 21"},
		{name: "\\f between members", text: head + "  \"zz\": 1,\x0c\n" + tail, err: "Expected name"},
		{name: "a raw tab in a string", text: head + "  \"zz\": \"a\tb\",\n" + tail},
		{name: "a raw newline in a string", text: head + "  \"zz\": \"a\nb\",\n" + tail},
		{name: "a raw NUL in a string", text: head + "  \"zz\": \"a\x00b\",\n" + tail},
		{name: "a trailing comma in an object", text: head + "  \"zz\": {\"a\": 1,},\n" + tail, err: "Expected name"},
		{name: "a missing array element", text: head + "  \"zz\": [1,,2],\n" + tail},
		{name: "a trailing array separator", text: head + "  \"zz\": [1,],\n" + tail},
		{name: "; between elements", text: head + "  \"zz\": [1;2],\n" + tail},
		{name: "a comment after the value", text: head + tail + "// end\n", err: "setLenient"},
		{name: "a # comment after the value", text: head + tail + "# end\n", err: "setLenient"},
		{name: "text after the value", text: head + tail + "x\n", err: "setLenient"},
		{name: "whitespace after the value", text: head + tail + " \t\r\n"},
		{name: "a form feed after the value", text: head + tail + "\x0c", err: "setLenient"},
		{name: "the non-execute prefix", text: ")]}'\n" + head + tail},
		{name: "the non-execute prefix after spaces", text: "  )]}'\n" + head + tail},
		{name: "an escaped apostrophe", text: head + "  \"zz\": \"a\\'b\",\n" + tail},
		{name: "an escaped newline", text: head + "  \"zz\": \"a\\\nb\",\n" + tail},
		{name: "an invalid escape", text: head + "  \"zz\": \"a\\xb\",\n" + tail, err: "Invalid escape sequence"},
		{name: "a malformed unicode escape", text: head + "  \"zz\": \"a\\u12g4\",\n" + tail, err: "Malformed Unicode escape"},
		{name: "an unquoted value", text: head + "  \"zz\": abc,\n" + tail},
		{name: "an unquoted value with a quote", text: head + "  \"zz\": a\"b,\n" + tail},
		{name: "NaN", text: head + "  \"zz\": NaN,\n" + tail},
		{name: "TRUE", text: head + "  \"zz\": TRUE,\n" + tail},
		{name: "nULl", text: head + "  \"zz\": nULl,\n" + tail},
		{name: "a single-quoted value", text: head + "  \"zz\": 'a\"b',\n" + tail},
		{name: "a slash", text: head + "  \"zz\": /,\n" + tail, err: "Expected value"},
		{name: "a leading zero", text: head + "  \"zz\": 007,\n" + tail},
		{name: "a truncated file", text: head + "  \"registryFileHashes\": {\n", err: "End of input at line 4 column 1"},
		{name: "a merge conflict", text: head + "<<<<<<< ours\n" + tail, err: "Expected ':' at line 3 column 10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, null, err := gsonJSON([]byte(tc.text))
			switch {
			case tc.err == "" && err != nil:
				t.Fatalf("error %v", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Fatalf("error %v, want %q", err, tc.err)
			case err == nil && (null || !json.Valid(out)):
				t.Fatalf("null %v, output %q", null, out)
			}
		})
	}
}

// What the lenient forms become in strict JSON.
func TestGsonJSONValues(t *testing.T) {
	for in, want := range map[string]string{
		`{a: abc, 'b': 'c"d', "e" => [1,,2,], f = TRUE; g: nULl, h: 007, i: -0.5e3}`: `{"a":"abc","b":"c\"d","e":[1,null,2,null],"f":true,"g":null,"h":"007","i":-0.5e3}`,
		`{"a": [,]}`:                            `{"a":[null,null]}`,
		`{"a": []}`:                             `{"a":[]}`,
		`{}`:                                    `{}`,
		"{\"a\": \"\\ud83d\\ude00\\u0041\\/\"}": `{"a":"😀A/"}`,
		"{\"a\": \"\\ud83d x\"}":                `{"a":"� x"}`,
		`{"a": truex}`:                          `{"a":"truex"}`,
		`{"a": 1.}`:                             `{"a":"1."}`,
		"\xEF\xBB\xBF{\"a\": 1}":                `{"a":1}`,
	} {
		out, _, err := gsonJSON([]byte(in))
		if err != nil || string(out) != want {
			t.Errorf("gsonJSON(%q) = %s, %v, want %s", in, out, err, want)
		}
	}
	// Gson reads no value: Bazel 7.7.3 crashes, 8.9.0 and 9.3.3 take the
	// file for another schema.
	for _, in := range []string{"", "  // \"lockFileVersion\": 28\n", "null // \"lockFileVersion\": 28\n", ")]}'\n", "NULL x"} {
		if out, null, err := gsonJSON([]byte(in)); err != nil || !null || string(out) != "null" {
			t.Errorf("gsonJSON(%q) = %s, %v, %v, want null", in, out, null, err)
		}
	}
	// Bazel's adapter wants an object first.
	for _, in := range []string{"[", "[]", `"x"`, "1", "true"} {
		if _, _, err := gsonJSON([]byte(in)); !errors.Is(err, errNoObject) {
			t.Errorf("gsonJSON(%q): %v", in, err)
		}
	}
	for _, in := range []string{"{", `{"a"`, `{"a":`, `{"a": 1`, `{"a": "abc`, `{"a": "\u12`, `{"a": "\`, "{\"a\"\n1}", `{,}`, `{"a":}`, `{"a": ]}`, `{"a": [1 2]}`, `{"a": {"b" 1}}`} {
		if _, _, err := gsonJSON([]byte(in)); err == nil {
			t.Errorf("gsonJSON(%q) passes", in)
		}
	}
	// A number of Gson's buffer size or more is an unquoted string.
	long := strings.Repeat("1", gsonNumberMax)
	if out, _, err := gsonJSON([]byte(`{"a": ` + long + `}`)); err != nil || string(out) != `{"a":"`+long+`"}` {
		t.Errorf("long number: %.40s, %v", out, err)
	}
	if _, _, err := gsonJSON([]byte(`{"a": ` + strings.Repeat("[", maxDepth+2))); err == nil || errors.Is(err, errNoObject) {
		t.Error("deep nesting passes")
	}
}

// Gson's JsonReader.nextInt, for BazelLockFileValue's lockFileVersion:
// checked with Bazel 7.7.3, 8.9.0 and 9.3.3 for "28", "28.0d", " 28 ",
// "abc", null and true (#145).
func TestJavaInt(t *testing.T) {
	for raw, want := range map[string]bool{
		"28": true, "-1": true, "2147483647": true, "-2147483648": true, "28.0": true, "2.8e1": true,
		"2147483648": false, "28.5": false, "1e10": false, "": true, "null": true,
		`"28"`: true, `"28.0d"`: true, `" 28 "`: true, `"\u000b28"`: true, `"+28"`: true, `"0x1Cp0"`: true, `"2.8E1F"`: true,
		`"abc"`: false, `"28.5"`: false, `"NaN"`: false, `"Infinity"`: false, `"inf"`: false, `"1_0"`: false, `"28dd"`: false, `""`: false,
		"true": false, "false": false, "{}": false, "[]": false,
		// Integer.parseInt takes the decimal digits of any script in the
		// Basic Multilingual Plane, not beyond it (checked with Bazel 7.7.3
		// and 9.3.3; #157).
		`"٢٨"`: true, `"\u0662\u0668"`: true, `"２８"`: true, `"+٢٨"`: true, `"1٢"`: true, `"-٢١٤٧٤٨٣٦٤٨"`: true,
		`"٢١٤٧٤٨٣٦٤٨"`: false, `"𝟐𝟖"`: false, `"²⁸"`: false, `"٢.٨"`: false, `"-"`: false, `"\ufffd"`: false,
	} {
		if got := javaInt(json.RawMessage(raw)); got != want {
			t.Errorf("javaInt(%q) = %v", raw, got)
		}
	}
}
