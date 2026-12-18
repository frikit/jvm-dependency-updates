package bazel

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// schema28Problem checks the fields of a schema 28 lock file (Bazel 8.8,
// 8.9, 9.2 and 9.3) that jvmup does not read itself, as Bazel's Gson reads
// them: broken says why Bazel stops ("Failed to read and parse"), invalid
// why isValidLockfile takes the file for another schema (a repository
// without repoRuleId). Checked with Bazel 8.8.0, 8.9.0, 9.2.0 and 9.3.3
// (#145), and the shapes and duplicate keys with 8.9.0 and 9.3.3, whose
// lock file classes 8.8.0 and 9.2.0 share (#157):
//
//   - a map (moduleExtensions, its eval factors and generatedRepoSpecs,
//     selectedYankedVersions, facts, factsVersions) that names a key twice,
//     unless the first value is null (Gson's "duplicate key"), or holds a
//     null value;
//   - an extension, repository or map that is null or no object (a map
//     may be an array, of pairs, which is not checked), an extension without
//     bzlTransitiveDigest, usagesDigest, recordedInputs or
//     generatedRepoSpecs (null counts as missing), a digest that is no
//     string (a number is its text) or no Base64 that Java decodes, a
//     recordedInputs that is no array or holds no string, a
//     moduleExtensionMetadata that is no object or null, a repoRuleId
//     that is null or no string, attributes that are no object;
//   - facts that are no object, a factsVersions value that is no int.
//
// Not checked, so neither broken nor invalid: the syntax of keys (an
// extension ID that is no label crashes Bazel, a module key without @ too,
// bad eval factors pass), of repoRuleId, the attribute and facts values,
// and a map given as an array of pairs, which Gson takes too.
func schema28Problem(fields map[string]json.RawMessage) (broken, invalid string) {
	// A null moduleExtensions is none (checked with 8.9.0, 9.2.0 and 9.3.3).
	if raw, ok := fields["moduleExtensions"]; ok && !isNull(raw) {
		if broken, invalid = extensionsProblem(raw); broken != "" {
			return broken, ""
		}
	}
	for _, name := range []string{"selectedYankedVersions", "facts", "factsVersions"} {
		raw, ok := fields[name]
		if !ok || isNull(raw) {
			continue
		}
		m, isMap, problem := gsonMap(raw)
		switch {
		case problem != "":
			return "its " + name + " name " + problem, ""
		case !isMap:
			if b := notObject("its "+name+" value", raw); b != "" {
				return b, ""
			}
		}
		for _, v := range m.values {
			switch {
			case isNull(v):
				return "its " + name + " holds null", ""
			case name == "factsVersions" && !javaInt(v):
				return "its factsVersions holds " + jsonKind(v) + ", not an int", ""
			}
		}
	}
	return "", invalid
}

// extensionsProblem checks moduleExtensions (schema28Problem).
func extensionsProblem(raw json.RawMessage) (broken, invalid string) {
	exts, isMap, problem := gsonMap(raw)
	if problem != "" {
		return "its moduleExtensions name " + problem, ""
	}
	if !isMap {
		return notObject("its moduleExtensions value", raw), ""
	}
	for _, byFactors := range exts.values {
		if isNull(byFactors) {
			return "its moduleExtensions hold null for an extension", ""
		}
		factors, isMap, problem := gsonMap(byFactors)
		if problem != "" {
			return "an extension in its moduleExtensions names " + problem, ""
		}
		if !isMap {
			if b := notObject("an extension in its moduleExtensions", byFactors); b != "" {
				return b, ""
			}
			continue
		}
		for _, ext := range factors.values {
			if isNull(ext) {
				return "its moduleExtensions hold null for an extension", ""
			}
			b, i := extensionProblem(ext)
			if b != "" {
				return b, ""
			}
			invalid = cmp.Or(invalid, i)
		}
	}
	return "", invalid
}

// extensionProblem checks one LockFileModuleExtension.
func extensionProblem(raw json.RawMessage) (broken, invalid string) {
	if raw[0] != '{' {
		return "a module extension in it is " + jsonKind(raw) + ", not an object", ""
	}
	// The generated adapter takes the last value of a field.
	var f map[string]json.RawMessage
	if json.Unmarshal(raw, &f) != nil {
		return "", ""
	}
	for _, name := range []string{"bzlTransitiveDigest", "usagesDigest"} {
		v, ok := f[name]
		switch {
		case !ok || isNull(v):
			return "a module extension in it has no " + name, ""
		case v[0] == '"':
			var s string
			_ = json.Unmarshal(v, &s)
			if !javaBase64(s) {
				return "the " + name + " of a module extension in it is no Base64", ""
			}
		case v[0] == '-' || v[0] >= '0' && v[0] <= '9':
			if !javaBase64(string(v)) {
				return "the " + name + " of a module extension in it is no Base64", ""
			}
		default:
			return "the " + name + " of a module extension in it is " + jsonKind(v) + ", not a string", ""
		}
	}
	inputs, ok := f["recordedInputs"]
	switch {
	case !ok || isNull(inputs):
		return "a module extension in it has no recordedInputs", ""
	case inputs[0] != '[':
		return "the recordedInputs of a module extension in it are " + jsonKind(inputs) + ", not an array", ""
	}
	var items []json.RawMessage
	_ = json.Unmarshal(inputs, &items)
	for _, it := range items {
		if it[0] != '"' && it[0] != '-' && (it[0] < '0' || it[0] > '9') {
			return "the recordedInputs of a module extension in it hold " + jsonKind(it) + ", not a string", ""
		}
	}
	if meta, ok := f["moduleExtensionMetadata"]; ok && !isNull(meta) && meta[0] != '{' {
		return "the moduleExtensionMetadata of a module extension in it is " + jsonKind(meta) + ", not an object", ""
	}
	specsRaw, ok := f["generatedRepoSpecs"]
	if !ok || isNull(specsRaw) {
		return "a module extension in it has no generatedRepoSpecs", ""
	}
	specs, isMap, problem := gsonMap(specsRaw)
	if problem != "" {
		return "the generatedRepoSpecs of a module extension in it name " + problem, ""
	}
	if !isMap {
		return notObject("the generatedRepoSpecs of a module extension in it", specsRaw), ""
	}
	for _, spec := range specs.values {
		if isNull(spec) {
			return "a repository its module extensions generate is null", ""
		}
		var s map[string]json.RawMessage
		if spec[0] != '{' {
			return "a repository its module extensions generate is " + jsonKind(spec) + ", not an object", ""
		}
		_ = json.Unmarshal(spec, &s)
		id, ok := s["repoRuleId"]
		switch {
		case ok && isNull(id):
			return "a repository its module extensions generate has a null repoRuleId", ""
		case ok && (id[0] == '{' || id[0] == '[' || id[0] == 't' || id[0] == 'f'):
			return "a repository its module extensions generate has a repoRuleId that is " + jsonKind(id) + ", not a string", ""
		case !ok:
			invalid = cmp.Or(invalid, "a repository its module extensions generate has no repoRuleId")
		}
		if attrs, ok := s["attributes"]; ok && attrs[0] != '{' {
			return "a repository its module extensions generate has attributes that are " + jsonKind(attrs) + ", not an object", ""
		}
	}
	return "", invalid
}

// mapEntries is a JSON object as Gson's map adapter reads it: each key
// once, in the order of its first entry, with its last value.
type mapEntries struct {
	keys   []string
	values []json.RawMessage
}

// gsonMap reads raw as Gson's map adapter does. isMap is false for a value
// that is no object; problem says why Gson fails ("duplicate key": a key
// named again after a value that is not null).
func gsonMap(raw json.RawMessage) (m mapEntries, isMap bool, problem string) {
	if len(raw) == 0 || raw[0] != '{' {
		return m, false, ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return m, false, ""
	}
	at := map[string]int{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return mapEntries{}, false, ""
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return mapEntries{}, false, ""
		}
		if i, ok := at[key]; ok {
			if !isNull(m.values[i]) {
				return mapEntries{}, true, "a key twice"
			}
			m.values[i] = v
			continue
		}
		at[key] = len(m.keys)
		m.keys = append(m.keys, key)
		m.values = append(m.values, v)
	}
	return m, true, ""
}

func isNull(v json.RawMessage) bool { return string(v) == "null" }

// notObject says why Gson's map adapter fails at raw, which is no object:
// "" for an array, which it reads as pairs, here not checked.
func notObject(what string, raw json.RawMessage) string {
	if raw[0] == '[' {
		return ""
	}
	return what + " is " + jsonKind(raw) + ", not an object"
}

// javaBase64 says whether Java's Base64.getDecoder() decodes s: the
// standard alphabet with no line breaks, padding optional, but if present
// correct and last (checked with Bazel 9.3.3, #157).
func javaBase64(s string) bool {
	if strings.ContainsAny(s, "\r\n") {
		return false
	}
	enc := base64.RawStdEncoding
	if strings.Contains(s, "=") {
		enc = base64.StdEncoding
	}
	_, err := enc.DecodeString(s)
	return err == nil
}
