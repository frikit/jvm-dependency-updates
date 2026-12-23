package bazel

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// lockShape is how the Bazel releases of a series read a lock file of
// their own schema: the fields of their lock file classes and how their
// Gson adapters read keys and strings (BazelLockFileValue,
// LockFileModuleExtension, RepoSpec, GsonTypeAdapterUtil and
// DelegateTypeAdapterFactory, read at 7.2.1, 7.3.1, 7.4.1, 7.5.0, 7.6.0,
// 7.7.3, 8.0.0, 8.1.0, 8.2.0, 8.3.0, 8.4.0, 8.5.0, 8.6.0, 8.7.0, 8.8.0,
// 8.9.0, 9.0.0, 9.1.0, 9.2.0 and 9.3.3; checked with Bazel 7.2.1, 7.7.3,
// 8.0.0, 8.4.2, 8.7.0, 8.9.0, 9.1.0 and 9.3.3; #157, #171).
type lockShape struct {
	// oldInputs: a module extension records recordedFileInputs,
	// recordedDirentsInputs, envVariables and recordedRepoMappingEntries
	// (7.2 to 8.7), not recordedInputs (8.8 and later, 9.0 and later).
	oldInputs bool
	// ruleClass: a repository is bzlFile and ruleClassName (7.x), not
	// repoRuleId.
	ruleClass bool
	// facts (8.5 and later, 9.0 and later) and factsVersions (8.8, 8.9,
	// 9.2 and later) are read.
	facts, factsVersions bool
	// strictStrings: Bazel's own String adapter (8.8 and later, 9.0 and
	// later) refuses a boolean and null, which Gson's takes.
	strictStrings bool
	// repoNames, isolationSep (~ in 7.x, + from 8.0), longSegments and
	// keepBuild: how the keys are read (lockkeys.go).
	repoNames               repoNames
	isolationSep            string
	longSegments, keepBuild bool
}

// shapeOf is the lock file shape of a Bazel release series (7.2 to 9.3);
// ok is false for a series that reads none of these.
func shapeOf(series string) (s lockShape, ok bool) {
	if _, known := lockFileVersions[series]; !known {
		return s, false
	}
	major, minor := bazelMajor(series + ".0")
	switch {
	case major == 7 && minor >= 2:
		s = lockShape{oldInputs: true, ruleClass: true, repoNames: repoNamesTildePlus, isolationSep: "~", longSegments: minor >= 6}
		if minor == 2 {
			s.repoNames, s.keepBuild = repoNamesTilde, true
		}
		return s, true
	case major == 8 || major == 9:
		eight := func(from int) bool { return major == 8 && minor >= from }
		return lockShape{
			oldInputs:     major == 8 && minor <= 7,
			facts:         major == 9 || eight(5),
			factsVersions: eight(8) || major == 9 && minor >= 2,
			strictStrings: major == 9 || eight(8),
			repoNames:     repoNamesPlus,
			isolationSep:  "+",
			longSegments:  major == 9 || eight(2),
		}, true
	}
	return s, false
}

// lockShapeFor is the shape of the Bazel release that parses a lock file
// of schema have: the exact release v when it reads that schema (want,
// known), or for a track N.x or N.*, latest and no version, the newest
// release of it that jvmup knows, when that reads the schema (plus: with
// --incompatible_use_plus_in_repo_names, at which 7.3.1 to 7.7 read the
// schema after their own). ok is false when jvmup cannot tell.
func lockShapeFor(v string, have, want int, known, plus bool) (lockShape, bool) {
	if known {
		if have != want {
			return lockShape{}, false
		}
		return shapeOf(exactBazelVersion.FindStringSubmatch(v)[1])
	}
	track := -1
	if v == "" || v == "latest" {
		track = latestMajor()
	} else if m := bazelTrack.FindStringSubmatch(v); m != nil {
		track = atoi(m[1])
	}
	newest, minor := "", -1
	for series := range lockFileVersions {
		if a, b := bazelMajor(series + ".0"); a == track && b > minor {
			newest, minor = series, b
		}
	}
	schema, ok := lockFileVersions[newest]
	if plus {
		schema++
	}
	if !ok || schema != have {
		return lockShape{}, false
	}
	return shapeOf(newest)
}

// lockProblem says why Bazel fails at a lock file: broken why it stops
// ("Failed to read and parse"), crash, with broken, the exception at
// which it crashes instead, which BazelLockFileFunction does not catch,
// and invalid why isValidLockfile takes the file for another schema (a
// repository without repoRuleId).
type lockProblem struct {
	broken, crash, invalid string
}

func brokenAt(msg string) lockProblem { return lockProblem{broken: msg} }

// lockField is a top-level field of a lock file, as written.
type lockField struct {
	name  string
	value json.RawMessage
}

// lockFileProblem checks the top-level fields of a lock file of schema
// have, in the order Gson reads them: registryFileHashes (from schema 11,
// registryHashes), and with a shape (shaped) the fields jvmup does not
// read itself, as Bazel's Gson reads them (#145, #157, #171):
//
//   - a map (moduleExtensions, its eval factors and generatedRepoSpecs,
//     selectedYankedVersions, facts, factsVersions, and in 7.2 to 8.7
//     recordedFileInputs, recordedDirentsInputs and envVariables) that
//     names a key twice, as Bazel compares its keys, unless the first
//     value is null (Gson's "duplicate key"), or holds a null value (not
//     envVariables);
//   - a key Bazel cannot read: an extension ID (in moduleExtensions,
//     facts and factsVersions) without %, whose .bzl file is no canonical
//     label or whose isolation key is no module key and usage, and a
//     module key (in selectedYankedVersions) without @ or with a version
//     Bazel cannot parse. Bazel crashes at these (JsonParseException,
//     IndexOutOfBoundsException), but stops at a version number beyond
//     Java's int, which Bazel before 7.6, 8.0 and 8.1 read as an int;
//   - an extension, repository or map that is null or no object (a map
//     may be an array, of pairs, which is not checked), a field a class
//     needs that is missing or null: an extension's bzlTransitiveDigest,
//     usagesDigest, generatedRepoSpecs, recordedInputs or in 7.2 to 8.7
//     recordedFileInputs, recordedDirentsInputs and envVariables, a 7.x
//     repository's ruleClassName and attributes;
//   - a digest that is no string (a number is its text) or no Base64 that
//     Java decodes, a recordedInputs that is no array or holds no string,
//     a recordedRepoMappingEntries that is no array of rows, columns and
//     values or names a row and column twice, a moduleExtensionMetadata
//     that is no object or null, a repoRuleId that is null or no string,
//     or whose .bzl file is no canonical label, attributes that are no
//     object, a string that is an object or array (or a boolean, in 8.8
//     and later), facts that are no object, a factsVersions value that is
//     no int.
//
// Not checked: the syntax of recorded inputs, the attribute and facts
// values, a non-ASCII character in a label's target name (Bazel before 9
// refuses some), and a map given as an array of pairs, which Gson takes
// too. A top-level field named twice is checked each time, as Gson reads
// each.
func lockFileProblem(fields []lockField, have int, sh lockShape, shaped bool) (p lockProblem) {
	for _, f := range fields {
		var q lockProblem
		switch {
		case f.name == "registryFileHashes" && have >= registryHashSchema:
			_, broken, crash := registryHashes(f.value)
			q.broken = broken
			if crash {
				q.crash = "JsonParseException: Invalid checksum"
			}
		case !shaped || isNull(f.value):
			// Gson's generated adapters skip a null field.
			continue
		case f.name == "moduleExtensions":
			q = extensionsProblem(f.value, sh)
		case f.name == "selectedYankedVersions":
			q = walkMap(f.value, mapNames{twice: "its selectedYankedVersions name a key twice", value: "its selectedYankedVersions value", null: "its selectedYankedVersions holds null"},
				stringNulls(sh),
				func(k string) (string, lockProblem) {
					key, crash, broken := moduleKey(k, sh.longSegments, sh.keepBuild)
					switch {
					case crash != "":
						return "", lockProblem{broken: "its selectedYankedVersions name a module Bazel cannot read", crash: crash}
					case broken:
						return "", brokenAt("its selectedYankedVersions name a module whose version has a number too large for Bazel to read")
					}
					return key, lockProblem{}
				},
				func(v json.RawMessage) lockProblem { return stringProblem("its selectedYankedVersions", v, sh) })
		case f.name == "facts" && sh.facts:
			q = walkMap(f.value, mapNames{twice: "its facts name a key twice", value: "its facts value", null: "its facts holds null"}, nullNow,
				extensionKey("its facts", sh),
				func(v json.RawMessage) lockProblem {
					if v[0] != '{' {
						return brokenAt("its facts hold " + jsonKind(v) + ", not an object")
					}
					return lockProblem{}
				})
		case f.name == "factsVersions" && sh.factsVersions:
			q = walkMap(f.value, mapNames{twice: "its factsVersions name a key twice", value: "its factsVersions value", null: "its factsVersions holds null"}, nullLater,
				extensionKey("its factsVersions", sh),
				func(v json.RawMessage) lockProblem {
					if !javaInt(v) {
						return brokenAt("its factsVersions holds " + jsonKind(v) + ", not an int")
					}
					return lockProblem{}
				})
		}
		if q.broken != "" {
			return q
		}
		p.invalid = cmp.Or(p.invalid, q.invalid)
	}
	return p
}

// extensionKey reads a map key that is an extension ID (extensionID).
func extensionKey(holder string, sh lockShape) func(string) (string, lockProblem) {
	return func(k string) (string, lockProblem) {
		key, crash, broken := extensionID(k, sh)
		switch {
		case crash != "":
			return "", lockProblem{broken: holder + " name an extension ID Bazel cannot read", crash: crash}
		case broken:
			return "", brokenAt(holder + " name an extension ID whose isolation key has a version number too large for Bazel to read")
		}
		return key, lockProblem{}
	}
}

// stringKey is a map key read as it is.
func stringKey(k string) (string, lockProblem) { return k, lockProblem{} }

// stringNulls is what a null does where a String is read: Bazel's own
// String adapter fails at once, Gson's reads null.
func stringNulls(sh lockShape) nullValue {
	if sh.strictStrings {
		return nullNow
	}
	return nullLater
}

// stringProblem says why Bazel cannot read v, which is not null, as a
// String: an object or array, and with Bazel's own adapter a boolean.
func stringProblem(what string, v json.RawMessage, sh lockShape) lockProblem {
	if v[0] == '{' || v[0] == '[' || sh.strictStrings && (v[0] == 't' || v[0] == 'f') {
		return brokenAt(what + " holds " + jsonKind(v) + ", not a string")
	}
	return lockProblem{}
}

// extensionsProblem checks moduleExtensions (lockFileProblem).
func extensionsProblem(raw json.RawMessage, sh lockShape) lockProblem {
	return walkMap(raw, mapNames{twice: "its moduleExtensions name a key twice", value: "its moduleExtensions value", null: "its moduleExtensions hold null for an extension"}, nullNow,
		extensionKey("its moduleExtensions", sh),
		func(byFactors json.RawMessage) lockProblem {
			return walkMap(byFactors, mapNames{twice: "an extension in its moduleExtensions names a key twice", value: "an extension in its moduleExtensions",
				null: "its moduleExtensions hold null for an extension"}, nullLater,
				func(k string) (string, lockProblem) { return evalFactors(k), lockProblem{} },
				func(ext json.RawMessage) lockProblem { return extensionProblem(ext, sh) })
		})
}

// extensionProblem checks one LockFileModuleExtension, whose adapter skips
// a null field: one the class needs is then missing.
func extensionProblem(raw json.RawMessage, sh lockShape) lockProblem {
	if raw[0] != '{' {
		return brokenAt("a module extension in it is " + jsonKind(raw) + ", not an object")
	}
	// The generated adapter takes the last value of a field.
	var f map[string]json.RawMessage
	if json.Unmarshal(raw, &f) != nil {
		return lockProblem{}
	}
	field := func(name string) (json.RawMessage, bool) {
		v, ok := f[name]
		return v, ok && !isNull(v)
	}
	for _, name := range []string{"bzlTransitiveDigest", "usagesDigest"} {
		v, ok := field(name)
		switch {
		case !ok:
			return brokenAt("a module extension in it has no " + name)
		case v[0] == '"':
			var s string
			_ = json.Unmarshal(v, &s)
			if !javaBase64(s) {
				return brokenAt("the " + name + " of a module extension in it is no Base64")
			}
		case v[0] == '-' || v[0] >= '0' && v[0] <= '9':
			if !javaBase64(string(v)) {
				return brokenAt("the " + name + " of a module extension in it is no Base64")
			}
		default:
			return brokenAt("the " + name + " of a module extension in it is " + jsonKind(v) + ", not a string")
		}
	}
	if sh.oldInputs {
		if p := oldInputsProblem(field, sh); p.broken != "" {
			return p
		}
	} else {
		inputs, ok := field("recordedInputs")
		switch {
		case !ok:
			return brokenAt("a module extension in it has no recordedInputs")
		case inputs[0] != '[':
			return brokenAt("the recordedInputs of a module extension in it are " + jsonKind(inputs) + ", not an array")
		}
		var items []json.RawMessage
		_ = json.Unmarshal(inputs, &items)
		for _, it := range items {
			if it[0] != '"' && it[0] != '-' && (it[0] < '0' || it[0] > '9') {
				return brokenAt("the recordedInputs of a module extension in it hold " + jsonKind(it) + ", not a string")
			}
		}
	}
	if meta, ok := field("moduleExtensionMetadata"); ok && meta[0] != '{' {
		return brokenAt("the moduleExtensionMetadata of a module extension in it is " + jsonKind(meta) + ", not an object")
	}
	specs, ok := field("generatedRepoSpecs")
	if !ok {
		return brokenAt("a module extension in it has no generatedRepoSpecs")
	}
	return walkMap(specs, mapNames{twice: "the generatedRepoSpecs of a module extension in it name a key twice", value: "the generatedRepoSpecs of a module extension in it",
		null: "a repository its module extensions generate is null"}, nullLater, stringKey,
		func(spec json.RawMessage) lockProblem { return repoSpecProblem(spec, sh) })
}

// oldInputsProblem checks the recorded inputs of a 7.2 to 8.7 module
// extension: three maps from an input to its value, and a table of
// repository mapping entries, each an array of a row, a column and a
// value (the row and value repository names), which may be left out.
func oldInputsProblem(field func(string) (json.RawMessage, bool), sh lockShape) lockProblem {
	for _, name := range []string{"recordedFileInputs", "recordedDirentsInputs", "envVariables"} {
		v, ok := field(name)
		if !ok {
			return brokenAt("a module extension in it has no " + name)
		}
		what := "the " + name + " of a module extension in it"
		// envVariables hold an Optional: null is none.
		nulls := nullLater
		if name == "envVariables" {
			nulls = nullOK
		}
		p := walkMap(v, mapNames{twice: what + " name a key twice", value: what, null: what + " hold null"}, nulls, stringKey,
			func(v json.RawMessage) lockProblem { return stringProblem(what, v, sh) })
		if p.broken != "" {
			return p
		}
	}
	rows, ok := field("recordedRepoMappingEntries")
	if !ok {
		return lockProblem{}
	}
	const what = "the recordedRepoMappingEntries of a module extension in it"
	const notRow = what + " hold an entry that is no array of a row, a column and a value"
	if rows[0] != '[' {
		return brokenAt(what + " are " + jsonKind(rows) + ", not an array")
	}
	var entries []json.RawMessage
	_ = json.Unmarshal(rows, &entries)
	seen := map[[2]string]bool{}
	for _, e := range entries {
		var cells []json.RawMessage
		if e[0] != '[' || json.Unmarshal(e, &cells) != nil || len(cells) != 3 {
			return brokenAt(notRow)
		}
		for i, v := range cells {
			// The row and value are read with nextString, the column as a
			// String, which takes a boolean; ImmutableTable takes no null.
			if v[0] == '{' || v[0] == '[' || v[0] == 'n' || i != 1 && (v[0] == 't' || v[0] == 'f') {
				return brokenAt(what + " hold " + jsonKind(v) + " in an entry, not a string")
			}
		}
		k := [2]string{jsonText(cells[0]), jsonText(cells[1])}
		if seen[k] {
			return brokenAt(what + " name a row and column twice")
		}
		seen[k] = true
	}
	return lockProblem{}
}

// jsonText is the text Gson's nextString reads from a JSON string, number
// or boolean.
func jsonText(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return string(v)
}

// repoSpecProblem checks one repository a module extension generates.
func repoSpecProblem(spec json.RawMessage, sh lockShape) lockProblem {
	if spec[0] != '{' {
		return brokenAt("a repository its module extensions generate is " + jsonKind(spec) + ", not an object")
	}
	var s map[string]json.RawMessage
	_ = json.Unmarshal(spec, &s)
	const repo = "a repository its module extensions generate"
	attrs, hasAttrs := s["attributes"]
	if sh.ruleClass {
		// An AutoValue class: its adapter skips a null field, and needs
		// ruleClassName and attributes.
		if v, ok := s["bzlFile"]; ok && (v[0] == '{' || v[0] == '[') {
			return brokenAt(repo + " has a bzlFile that is " + jsonKind(v) + ", not a string")
		}
		switch v, ok := s["ruleClassName"]; {
		case !ok || isNull(v):
			return brokenAt(repo + " has no ruleClassName")
		case v[0] == '{' || v[0] == '[':
			return brokenAt(repo + " has a ruleClassName that is " + jsonKind(v) + ", not a string")
		}
		if !hasAttrs || isNull(attrs) {
			return brokenAt(repo + " has no attributes")
		}
	} else {
		// A record: its adapter reads a null field, and leaves a missing
		// one null.
		id, ok := s["repoRuleId"]
		switch {
		case ok && isNull(id):
			return brokenAt(repo + " has a null repoRuleId")
		case ok && (id[0] == '{' || id[0] == '[' || id[0] == 't' || id[0] == 'f'):
			return brokenAt(repo + " has a repoRuleId that is " + jsonKind(id) + ", not a string")
		case !ok:
			return lockProblem{invalid: repo + " has no repoRuleId"}
		case id[0] == '"':
			// The label before the first % (Label.parseCanonicalUnchecked).
			if file, _, found := strings.Cut(jsonText(id), "%"); found {
				if _, ok := canonicalLabel(file, sh.repoNames); !ok {
					return brokenAt(repo + " has a repoRuleId whose .bzl file is no label")
				}
			}
		}
	}
	if hasAttrs && attrs[0] != '{' {
		return brokenAt(repo + " has attributes that are " + jsonKind(attrs) + ", not an object")
	}
	return lockProblem{}
}

// nullValue is what Bazel does at a null map value.
type nullValue int

const (
	// nullLater: the map holds it, and ImmutableMap.copyOf fails once the
	// map is read (NullPointerException).
	nullLater nullValue = iota
	// nullNow: the value's adapter fails at once.
	nullNow
	// nullOK: an Optional, none.
	nullOK
)

// mapNames are the words of walkMap's problems: twice for a key named
// twice, value for a map that is no object, null for a null value.
type mapNames struct {
	twice, value, null string
}

// walkMap reads raw as Gson's map adapter does, through Bazel's
// ImmutableMap adapter: entry by entry, the key (key gives how Bazel
// compares it, or why it cannot read it), then the value, which fails as
// nulls says when it is null; a key named again after a value that is
// not null fails ("duplicate key"). A map that is no object or array
// fails; an array (of pairs) is not checked.
func walkMap(raw json.RawMessage, names mapNames, nulls nullValue, key func(string) (string, lockProblem), value func(json.RawMessage) lockProblem) lockProblem {
	if raw[0] != '{' {
		if b := notObject(names.value, raw); b != "" {
			return brokenAt(b)
		}
		return lockProblem{}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return lockProblem{}
	}
	// null holds each key read, and whether its value is a null the map
	// holds.
	null := map[string]bool{}
	var p lockProblem
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return lockProblem{}
		}
		name, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return lockProblem{}
		}
		k, q := key(name)
		if q.broken != "" {
			return q
		}
		switch {
		case isNull(v) && nulls == nullNow:
			return brokenAt(names.null)
		case isNull(v):
		default:
			if q = value(v); q.broken != "" {
				return q
			}
			p.invalid = cmp.Or(p.invalid, q.invalid)
		}
		if wasNull, seen := null[k]; seen && !wasNull {
			return brokenAt(names.twice)
		}
		null[k] = isNull(v) && nulls == nullLater
	}
	for _, isNullValue := range null {
		if isNullValue {
			return brokenAt(names.null)
		}
	}
	return p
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
