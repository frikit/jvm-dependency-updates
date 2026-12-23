package bazel

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Bazel 8.9.0 and 9.3.3 read the fields of a schema 28 lock file that
// jvmup does not use as below (bazel mod graph with a lock file Bazel
// wrote, one field changed; the cases marked 9.3.3 were checked with that
// release only; #157).
func TestLockFileProblemSchema28(t *testing.T) {
	const ext = `{"bzlTransitiveDigest": "eA==", "usagesDigest": "eQ==", "recordedInputs": ["FILE:x 00"], ` +
		`"generatedRepoSpecs": {"r": {"repoRuleId": "@@//:ext.bzl%_r", "attributes": {"a": 1}}}}`
	lock := func(ext string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"//:ext.bzl%ext": {"general": ` + ext + `}}`)}
	}
	with := func(field, value string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(ext), &m); err != nil {
			t.Fatal(err)
		}
		if value == "" {
			delete(m, field)
		} else {
			m[field] = json.RawMessage(value)
		}
		b, _ := json.Marshal(m)
		return lock(string(b))
	}
	spec := func(s string) map[string]json.RawMessage {
		return lock(strings.Replace(ext, `{"repoRuleId": "@@//:ext.bzl%_r", "attributes": {"a": 1}}`, s, 1))
	}
	top := func(name, value string) map[string]json.RawMessage {
		m := lock(ext)
		m[name] = json.RawMessage(value)
		return m
	}
	const noBase64 = "the bzlTransitiveDigest of a module extension in it is no Base64"
	for _, tc := range []struct {
		name            string
		fields          map[string]json.RawMessage
		broken, invalid string
	}{
		{"as Bazel writes it", lock(ext), "", ""},
		// An entry Bazel 9.3.3 wrote (a pybind11_bazel extension).
		{"an entry Bazel wrote", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"@@pybind11_bazel+//:internal_configure.bzl%internal_configure_extension": {"general": {` +
			`"bzlTransitiveDigest": "BsgERqYptkJeeC8wFaLj251IoTZTSy/58WA6kVp0q8I=", "usagesDigest": "D1r3lfzMuUBFxgG8V6o0bQTLMk3GkaGOaPzw53wrwyw=", ` +
			`"recordedInputs": ["REPO_MAPPING:pybind11_bazel+,bazel_tools bazel_tools", "FILE:@@pybind11_bazel+//MODULE.bazel e6f4c20442eaa7c90d7190d8dc539d0ab422f95c65a57cc59562170c58ae3d34"], ` +
			`"generatedRepoSpecs": {"pybind11": {"repoRuleId": "@@bazel_tools//tools/build_defs/repo:http.bzl%http_archive", "attributes": {"build_file": "@@pybind11_bazel+//:pybind11-BUILD.bazel", ` +
			`"strip_prefix": "pybind11-2.12.0", "urls": ["https://github.com/pybind/pybind11/archive/v2.12.0.zip"]}}}}}}`)}, "", ""},
		{"a digest of true", with("bzlTransitiveDigest", "true"), "the bzlTransitiveDigest of a module extension in it is a boolean, not a string", ""},
		{"a digest that is a number", with("bzlTransitiveDigest", "123"), "", ""},
		{"a digest that is no Base64", with("bzlTransitiveDigest", `"!!"`), noBase64, ""},
		{"a null digest", with("bzlTransitiveDigest", "null"), "a module extension in it has no bzlTransitiveDigest", ""},
		{"no usagesDigest (9.3.3)", with("usagesDigest", ""), "a module extension in it has no usagesDigest", ""},
		{"a usagesDigest that is an object", with("usagesDigest", "{}"), "the usagesDigest of a module extension in it is an object, not a string", ""},
		{"one Base64 character (9.3.3)", with("bzlTransitiveDigest", `"a"`), noBase64, ""},
		{"a line break (9.3.3)", with("bzlTransitiveDigest", `"ab\ncd"`), noBase64, ""},
		{"wrong padding (9.3.3)", with("bzlTransitiveDigest", `"ab="`), noBase64, ""},
		{"data after padding (9.3.3)", with("bzlTransitiveDigest", `"ab==cd"`), noBase64, ""},
		{"no padding (9.3.3)", with("bzlTransitiveDigest", `"abc"`), "", ""},
		{"recordedInputs that are a string", with("recordedInputs", `"x"`), "the recordedInputs of a module extension in it are a string, not an array", ""},
		{"recordedInputs with a number", with("recordedInputs", `[1]`), "", ""},
		{"recordedInputs with an object", with("recordedInputs", `[{}]`), "the recordedInputs of a module extension in it hold an object, not a string", ""},
		{"recordedInputs with null (9.3.3)", with("recordedInputs", `[null]`), "the recordedInputs of a module extension in it hold null, not a string", ""},
		{"no recordedInputs (9.3.3)", with("recordedInputs", ""), "a module extension in it has no recordedInputs", ""},
		{"metadata that is a string", with("moduleExtensionMetadata", `"x"`), "the moduleExtensionMetadata of a module extension in it is a string, not an object", ""},
		{"metadata that is an array", with("moduleExtensionMetadata", `[]`), "the moduleExtensionMetadata of a module extension in it is an array, not an object", ""},
		{"null metadata (9.3.3)", with("moduleExtensionMetadata", `null`), "", ""},
		{"a field Bazel does not know", with("someNewField", `[1, {"a": true}]`), "", ""},
		{"a repoRuleId that is a number", spec(`{"repoRuleId": 5, "attributes": {}}`), "", ""},
		{"a repoRuleId that is no label", spec(`{"repoRuleId": "garbage", "attributes": {}}`), "", ""},
		{"a repoRuleId that is an object", spec(`{"repoRuleId": {}, "attributes": {}}`), "a repository its module extensions generate has a repoRuleId that is an object, not a string", ""},
		{"attributes that are an array", spec(`{"repoRuleId": "@@//:ext.bzl%_r", "attributes": []}`), "a repository its module extensions generate has attributes that are an array, not an object", ""},
		{"null attributes", spec(`{"repoRuleId": "@@//:ext.bzl%_r", "attributes": null}`), "a repository its module extensions generate has attributes that are null, not an object", ""},
		{"no attributes (9.3.3)", spec(`{"repoRuleId": "@@//:ext.bzl%_r"}`), "", ""},
		{"no repoRuleId", spec(`{"attributes": {}}`), "", "a repository its module extensions generate has no repoRuleId"},
		{"an extension twice", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"//:ext.bzl%ext": {"general": ` + ext + `}, "//:ext.bzl%ext": {}}`)},
			"its moduleExtensions name a key twice", ""},
		{"eval factors twice", lock(ext + `, "general": ` + ext), "an extension in its moduleExtensions names a key twice", ""},
		{"a repository twice", spec(`{"repoRuleId": "@@//:ext.bzl%_r", "attributes": {}}, "r": {"repoRuleId": "@@//:ext.bzl%_r", "attributes": {}}`),
			"the generatedRepoSpecs of a module extension in it name a key twice", ""},
		{"a repository twice, the first null (9.3.3)", spec(`null, "r": {"repoRuleId": "@@//:ext.bzl%_r", "attributes": {}}`), "", ""},
		{"an attribute twice", spec(`{"repoRuleId": "@@//:ext.bzl%_r", "attributes": {"a": 1, "a": 2}}`), "", ""},
		{"eval factors Bazel cannot parse", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"//:ext.bzl%ext": {"not:valid:factors": ` + ext + `}}`)}, "", ""},
		{"moduleExtensions as an empty array", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`[]`)}, "", ""},
		{"selectedYankedVersions as an empty array", top("selectedYankedVersions", `[]`), "", ""},
		{"a yanked version twice", top("selectedYankedVersions", `{"a@1.0": "x", "a@1.0": "y"}`), "its selectedYankedVersions name a key twice", ""},
		{"facts that are a string", top("facts", `"x"`), "its facts value is a string, not an object", ""},
		{"facts twice", top("facts", `{"//:ext.bzl%ext": {}, "//:ext.bzl%ext": {}}`), "its facts name a key twice", ""},
		{"a factsVersions value that is no int", top("factsVersions", `{"//:ext.bzl%ext": "x"}`), "its factsVersions holds a string, not an int", ""},
		{"a quoted factsVersions value (9.3.3)", top("factsVersions", `{"//:ext.bzl%ext": "28"}`), "", ""},
		{"factsVersions twice", top("factsVersions", `{"//:ext.bzl%ext": 1, "//:ext.bzl%ext": 2}`), "its factsVersions name a key twice", ""},
		// Shapes that are no object, and a number that is no Base64.
		{"an extension that is a string (9.3.3)", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"//:ext.bzl%ext": {"general": "x"}}`)},
			"a module extension in it is a string, not an object", ""},
		{"eval factors that are a string (9.3.3)", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"//:ext.bzl%ext": "x"}`)},
			"an extension in its moduleExtensions is a string, not an object", ""},
		{"moduleExtensions that are a string (9.3.3)", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`"x"`)}, "its moduleExtensions value is a string, not an object", ""},
		{"generatedRepoSpecs as an array, which Bazel reads as pairs", with("generatedRepoSpecs", `[]`), "", ""},
		{"generatedRepoSpecs that are a number", with("generatedRepoSpecs", `1`), "the generatedRepoSpecs of a module extension in it is 1, not an object", ""},
		{"a repository that is a string (9.3.3)", spec(`"x"`), "a repository its module extensions generate is a string, not an object", ""},
		{"a digest that is a one-digit number", with("usagesDigest", "1"), "the usagesDigest of a module extension in it is no Base64", ""},
		{"selectedYankedVersions that are a string", top("selectedYankedVersions", `"x"`), "its selectedYankedVersions value is a string, not an object", ""},
		{"a null yanked version (9.3.3)", top("selectedYankedVersions", `{"a@1.0": null}`), "its selectedYankedVersions holds null", ""},
		{"null facts (9.3.3)", top("facts", `null`), "", ""},
		{"null moduleExtensions (8.9.0, 9.2.0, 9.3.3)", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`null`)}, "", ""},
		// From #145: Gson fails at these before isValidLockfile.
		{"a null extension", map[string]json.RawMessage{"moduleExtensions": json.RawMessage(`{"//:ext.bzl%ext": null}`)}, "its moduleExtensions hold null for an extension", ""},
		{"a null repository", spec(`null`), "a repository its module extensions generate is null", ""},
		{"no generatedRepoSpecs", with("generatedRepoSpecs", ""), "a module extension in it has no generatedRepoSpecs", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sh, _ := shapeOf("9.3")
			p := lockFileProblem(fieldsOf(tc.fields), 28, sh, true)
			if p.broken != tc.broken || p.invalid != tc.invalid {
				t.Errorf("got %q, %q, want %q, %q", p.broken, p.invalid, tc.broken, tc.invalid)
			}
		})
	}
}

// fieldsOf is the top-level fields m, by name.
func fieldsOf(m map[string]json.RawMessage) []lockField {
	var fields []lockField
	for _, name := range slices.Sorted(maps.Keys(m)) {
		fields = append(fields, lockField{name, m[name]})
	}
	return fields
}

// A schema 28 lock file that names a repository twice stops Bazel 9.3.3,
// which reads it, not 7.7.3, which reads schema 13 only (#157).
func TestLockedVersionSchema28Shapes(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	const spec = `{"repoRuleId": "@@//:ext.bzl%_r", "attributes": {}}`
	const lock = `{"lockFileVersion": 28, "moduleExtensions": {"//:ext.bzl%ext": {"general": {"bzlTransitiveDigest": "eA==", "usagesDigest": "eQ==", ` +
		`"recordedInputs": [], "generatedRepoSpecs": {"r": ` + spec + `, "r": ` + spec + `}}}}}`
	t.Setenv("USE_BAZEL_VERSION", "9.3.3")
	p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": lock})
	const want = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: the generatedRepoSpecs of a module extension in it name a key twice. Try deleting it and rerun the build."
	if p.Build.Stop != want || p.Stop != want {
		t.Errorf("stop %q, model stop %q", p.Build.Stop, p.Stop)
	}
	t.Setenv("USE_BAZEL_VERSION", "7.7.3")
	p, _ = run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": lock})
	if p.Build.Stop != "" {
		t.Errorf("stop %q", p.Build.Stop)
	}
}
