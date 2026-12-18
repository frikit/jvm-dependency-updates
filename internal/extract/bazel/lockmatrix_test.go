package bazel

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// matrixSeries are the Bazel releases the lock files of
// TestLockFileProblemMatrix were run with, each with a lock file of its
// own schema, bazel query in update mode and a local empty registry: OK
// (Bazel goes on to resolve), B (it stops: "Failed to read and parse the
// MODULE.bazel.lock file") or C (it crashes), - for a case the release has
// no field for (#171).
var matrixSeries = []string{"7.2", "7.7", "8.0", "8.4", "8.7", "9.1", "8.9", "9.3"}

// matrixResults are the results of Bazel 7.2.1, 7.7.3, 8.0.0, 8.4.2,
// 8.7.0, 9.1.0, 8.9.0 and 9.3.3, in matrixSeries order.
var matrixResults = map[string]string{
	"base":           "OOOOOOOO",
	"d_missing":      "BBBBBBBB",
	"d_nob64":        "BBBBBBBB",
	"d_num":          "OOOOOOOO",
	"d_true":         "BBBBBBBB",
	"e_factors_null": "BBBBBBBB",
	"e_null":         "BBBBBBBB",
	"e_num":          "BBBBBBBB",
	"f_dup_equiv":    "BBBBBBBB",
	"f_dup_osarch":   "BBBBBBBB",
	"g_missing":      "BBBBBBBB",
	"g_null":         "BBBBBBBB",
	"g_num":          "BBBBBBBB",
	"g_spec_null":    "BBBBBBBB",
	"g_spec_num":     "BBBBBBBB",
	"i_dir_missing":  "BBBBB---",
	"i_dir_num":      "BBBBB---",
	"i_env_missing":  "BBBBB---",
	"i_env_num":      "BBBBB---",
	"i_env_valnull":  "OOOOO---",
	"i_env_valtrue":  "OOOOO---",
	"i_file_missing": "BBBBB---",
	"i_file_null":    "BBBBB---",
	"i_file_num":     "BBBBB---",
	"i_file_valnull": "BBBBB---",
	"i_file_valtrue": "OOOOO---",
	"i_map_dup":      "BBBBB---",
	"i_map_missing":  "OOOOO---",
	"i_map_nullcell": "BBBBB---",
	"i_map_num":      "BBBBB---",
	"i_map_obj":      "BBBBB---",
	"i_map_short":    "BBBBB---",
	"i_rec_missing":  "-----BBB",
	"i_rec_num":      "-----BBB",
	"i_rec_true":     "-----BBB",
	"k_badpkg":       "CCCCCCCC",
	"k_badtarget":    "CCCCCCCC",
	"k_colonpkg":     "CCCCCCCC",
	"k_dotpkg":       "CCCCCCCC",
	"k_dotrepo":      "CCCCCCCC",
	"k_dup_equiv":    "BBBBBBBB",
	"k_emptyname":    "OOOOOOOO",
	"k_emptytarget":  "CCCCCCCC",
	"k_four":         "OOOOOOOO",
	"k_iso_badver":   "CCCCCCCC",
	"k_iso_good":     "OOOOOOOO",
	"k_iso_noat":     "CCCCCCCC",
	"k_iso_nosep":    "CCCCCCCC",
	"k_iso_other":    "CCCCCCCC",
	"k_nopct":        "CCCCCCCC",
	"k_plus":         "COOOOOOO",
	"k_relative":     "CCCCCCCC",
	"k_tilde_first":  "CCCCCCCC",
	"k_tilde_mid":    "OOCCCCCC",
	"k_triple":       "CCCCCCCC",
	"m_null":         "OOOOOOOO",
	"m_num":          "BBBBBBBB",
	"s_attr_missing": "BBOOOOOO",
	"s_attr_num":     "BBBBBBBB",
	"s_bzl_missing":  "OO------",
	"s_bzl_true":     "OO------",
	"s_id_badlabel":  "--BBBBBB",
	"s_id_missing":   "--OOOOOO",
	"s_id_nopct":     "--OOOOOO",
	"s_id_null":      "--BBBBBB",
	"s_id_true":      "--BBBBBB",
	"s_rule_missing": "BB------",
	"s_rule_null":    "BB------",
	"s_rule_true":    "OO------",
	"t_badkey":       "----CCCC",
	"t_nopct":        "----CCCC",
	"t_num":          "----BBBB",
	"t_val_num":      "----BBBB",
	"t_valnull":      "----BBBB",
	"u_missing":      "BBBBBBBB",
	"v_badkey":       "------CC",
	"v_nopct":        "------CC",
	"x_null":         "OOOOOOOO",
	"x_num":          "BBBBBBBB",
	"y_badver":       "CCCCCCCC",
	"y_big":          "BOBOOOOO",
	"y_dup_equiv":    "OBBBBBBB",
	"y_empty":        "OOOOOOOO",
	"y_huge":         "BCBCCCCC",
	"y_noat":         "CCCCCCCC",
	"y_null":         "BBBBBBBB",
	"y_num":          "BBBBBBBB",
	"y_regex":        "CCCCCCCC",
	"y_root":         "OOOOOOOO",
	"y_twoat":        "OOOOOOOO",
	"y_underscore":   "OOOOOOOO",
	"y_val_num":      "OOOOOOOO",
	"y_val_obj":      "BBBBBBBB",
	"y_val_true":     "OOOOOBBB",
	// Not checked: Bazel 7.2.1 to 8.7.0 stop at a recorded file input that
	// is no absolute path or label ("x"), which jvmup does not read.
}

// matrixLock is the lock file of the case name for the shape sh: one
// module extension as Bazel writes it, with one field changed.
func matrixLock(name string, sh lockShape, schema int) (map[string]any, bool) {
	spec := func() map[string]any {
		if sh.ruleClass {
			return map[string]any{"bzlFile": "@@//:ext.bzl", "ruleClassName": "_r", "attributes": map[string]any{"a": 1}}
		}
		return map[string]any{"repoRuleId": "@@//:ext.bzl%_r", "attributes": map[string]any{"a": 1}}
	}
	ext := func() map[string]any {
		e := map[string]any{"bzlTransitiveDigest": "eA==", "usagesDigest": "eQ==", "generatedRepoSpecs": map[string]any{"r": spec()}}
		if sh.oldInputs {
			e["recordedFileInputs"] = map[string]any{"@@//:x.json": "ab"}
			e["recordedDirentsInputs"] = map[string]any{}
			e["envVariables"] = map[string]any{"X": "1"}
			e["recordedRepoMappingEntries"] = []any{[]any{"", "bazel_tools", "bazel_tools"}}
		} else {
			e["recordedInputs"] = []any{"FILE:@@//:x.json ab"}
		}
		return e
	}
	lock := func(exts any, top ...any) map[string]any {
		d := map[string]any{"lockFileVersion": schema, "registryFileHashes": map[string]any{}, "selectedYankedVersions": map[string]any{},
			"moduleExtensions": exts}
		if exts == nil {
			d["moduleExtensions"] = map[string]any{"//:ext.bzl%ext": map[string]any{"general": ext()}}
		}
		if sh.facts {
			d["facts"] = map[string]any{}
		}
		if sh.factsVersions {
			d["factsVersions"] = map[string]any{}
		}
		for i := 0; i < len(top); i += 2 {
			d[top[i].(string)] = top[i+1]
		}
		return d
	}
	withExt := func(field string, value any) map[string]any {
		e := ext()
		e[field] = value
		return lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": e}})
	}
	without := func(field string) map[string]any {
		e := ext()
		delete(e, field)
		return lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": e}})
	}
	withSpec := func(field string, value any, drop bool) map[string]any {
		s, e := spec(), ext()
		if drop {
			delete(s, field)
		} else {
			s[field] = value
		}
		e["generatedRepoSpecs"] = map[string]any{"r": s}
		return lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": e}})
	}
	key := func(k string) map[string]any { return lock(map[string]any{k: map[string]any{"general": ext()}}) }
	yanked := func(v any) map[string]any { return lock(nil, "selectedYankedVersions", v) }
	other := "~"
	if sh.isolationSep == "~" {
		other = "+"
	}
	iso := sh.isolationSep
	cases := map[string]map[string]any{
		"base":           lock(nil),
		"k_nopct":        key("//:ext.bzl"),
		"k_relative":     key("foo%ext"),
		"k_triple":       key("//a/...%ext"),
		"k_tilde_mid":    key("@@a~b//:ext.bzl%ext"),
		"k_tilde_first":  key("@@~a//:ext.bzl%ext"),
		"k_plus":         key("@@a+b//:ext.bzl%ext"),
		"k_dotrepo":      key("@@..//:ext.bzl%ext"),
		"k_badpkg":       key("//a//b:ext.bzl%ext"),
		"k_dotpkg":       key("//a/./b:ext.bzl%ext"),
		"k_emptytarget":  key("//:%ext"),
		"k_badtarget":    key("//:a/../b%ext"),
		"k_colonpkg":     key("//a:b:c%ext"),
		"k_emptyname":    key("//:ext.bzl%"),
		"k_iso_nosep":    key("//:ext.bzl%ext%abc"),
		"k_iso_good":     key("//:ext.bzl%ext%<root>" + iso + "x"),
		"k_iso_other":    key("//:ext.bzl%ext%<root>" + other + "x"),
		"k_iso_noat":     key("//:ext.bzl%ext%a" + iso + "x"),
		"k_iso_badver":   key("//:ext.bzl%ext%a@1..0" + iso + "x"),
		"k_four":         key("//:ext.bzl%ext%<root>" + iso + "x%junk"),
		"k_dup_equiv":    lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": ext()}, "@@//:ext.bzl%ext": map[string]any{"general": ext()}}),
		"f_dup_equiv":    lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": ext(), "x": ext()}}),
		"f_dup_osarch":   lock(map[string]any{"//:ext.bzl%ext": map[string]any{"os:linux": ext(), "os:linux,arch:": ext()}}),
		"y_noat":         yanked(map[string]any{"a": "r"}),
		"y_root":         yanked(map[string]any{"<root>": "r"}),
		"y_underscore":   yanked(map[string]any{"a@_": "r"}),
		"y_empty":        yanked(map[string]any{"a@": "r"}),
		"y_badver":       yanked(map[string]any{"a@1..0": "r"}),
		"y_regex":        yanked(map[string]any{"a@1.0!": "r"}),
		"y_big":          yanked(map[string]any{"a@99999999999": "r"}),
		"y_huge":         yanked(map[string]any{"a@999999999999999999999": "r"}),
		"y_twoat":        yanked(map[string]any{"a@1.0@2": "r"}),
		"y_val_true":     yanked(map[string]any{"a@1.0": true}),
		"y_val_num":      yanked(map[string]any{"a@1.0": 1}),
		"y_val_obj":      yanked(map[string]any{"a@1.0": map[string]any{}}),
		"y_null":         yanked(map[string]any{"a@1.0": nil}),
		"y_dup_equiv":    yanked(map[string]any{"a@1.0+b": "r", "a@1.0+c": "r"}),
		"y_num":          yanked(1),
		"e_null":         lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": nil}}),
		"e_factors_null": lock(map[string]any{"//:ext.bzl%ext": nil}),
		"e_num":          lock(map[string]any{"//:ext.bzl%ext": map[string]any{"general": 1}}),
		"x_null":         lock(json.RawMessage("null")),
		"x_num":          lock(1),
		"d_missing":      without("bzlTransitiveDigest"),
		"d_true":         withExt("bzlTransitiveDigest", true),
		"d_nob64":        withExt("bzlTransitiveDigest", "!!"),
		"d_num":          withExt("bzlTransitiveDigest", 123),
		"u_missing":      without("usagesDigest"),
		"g_missing":      without("generatedRepoSpecs"),
		"g_null":         withExt("generatedRepoSpecs", nil),
		"g_num":          withExt("generatedRepoSpecs", 1),
		"g_spec_null":    withExt("generatedRepoSpecs", map[string]any{"r": nil}),
		"g_spec_num":     withExt("generatedRepoSpecs", map[string]any{"r": 1}),
		"s_attr_num":     withSpec("attributes", 1, false),
		"s_attr_missing": withSpec("attributes", nil, true),
		"m_num":          withExt("moduleExtensionMetadata", 1),
		"m_null":         withExt("moduleExtensionMetadata", nil),
	}
	if sh.ruleClass {
		cases["s_rule_missing"] = withSpec("ruleClassName", nil, true)
		cases["s_rule_null"] = withSpec("ruleClassName", nil, false)
		cases["s_rule_true"] = withSpec("ruleClassName", true, false)
		cases["s_bzl_missing"] = withSpec("bzlFile", nil, true)
		cases["s_bzl_true"] = withSpec("bzlFile", true, false)
	} else {
		cases["s_id_missing"] = withSpec("repoRuleId", nil, true)
		cases["s_id_null"] = withSpec("repoRuleId", nil, false)
		cases["s_id_true"] = withSpec("repoRuleId", true, false)
		cases["s_id_badlabel"] = withSpec("repoRuleId", "foo%_r", false)
		cases["s_id_nopct"] = withSpec("repoRuleId", "_r", false)
	}
	if sh.oldInputs {
		cases["i_file_missing"] = without("recordedFileInputs")
		cases["i_file_num"] = withExt("recordedFileInputs", 1)
		cases["i_file_null"] = withExt("recordedFileInputs", nil)
		cases["i_file_valnull"] = withExt("recordedFileInputs", map[string]any{"@@//:x.json": nil})
		cases["i_file_valtrue"] = withExt("recordedFileInputs", map[string]any{"@@//:x.json": true})
		cases["i_dir_missing"] = without("recordedDirentsInputs")
		cases["i_dir_num"] = withExt("recordedDirentsInputs", 1)
		cases["i_env_missing"] = without("envVariables")
		cases["i_env_num"] = withExt("envVariables", 1)
		cases["i_env_valnull"] = withExt("envVariables", map[string]any{"X": nil})
		cases["i_env_valtrue"] = withExt("envVariables", map[string]any{"X": true})
		cases["i_map_missing"] = without("recordedRepoMappingEntries")
		cases["i_map_num"] = withExt("recordedRepoMappingEntries", 1)
		cases["i_map_short"] = withExt("recordedRepoMappingEntries", []any{[]any{"", "a"}})
		cases["i_map_nullcell"] = withExt("recordedRepoMappingEntries", []any{[]any{nil, "a", "b"}})
		cases["i_map_dup"] = withExt("recordedRepoMappingEntries", []any{[]any{"", "a", "b"}, []any{"", "a", "c"}})
		cases["i_map_obj"] = withExt("recordedRepoMappingEntries", map[string]any{})
	} else {
		cases["i_rec_missing"] = without("recordedInputs")
		cases["i_rec_num"] = withExt("recordedInputs", 1)
		cases["i_rec_true"] = withExt("recordedInputs", []any{true})
	}
	if sh.facts {
		cases["t_num"] = lock(nil, "facts", 1)
		cases["t_valnull"] = lock(nil, "facts", map[string]any{"//:ext.bzl%ext": nil})
		cases["t_badkey"] = lock(nil, "facts", map[string]any{"foo%ext": map[string]any{}})
		cases["t_nopct"] = lock(nil, "facts", map[string]any{"//:ext.bzl": map[string]any{}})
		cases["t_val_num"] = lock(nil, "facts", map[string]any{"//:ext.bzl%ext": 1})
	}
	if sh.factsVersions {
		cases["v_badkey"] = lock(nil, "factsVersions", map[string]any{"foo%ext": 1})
		cases["v_nopct"] = lock(nil, "factsVersions", map[string]any{"//:ext.bzl": 1})
	}
	c, ok := cases[name]
	return c, ok
}

// The fields Bazel 7.2.1 to 9.3.3 read in a lock file of their own schema,
// each case run with each release (#171).
func TestLockFileProblemMatrix(t *testing.T) {
	for i, series := range matrixSeries {
		sh, ok := shapeOf(series)
		if !ok {
			t.Fatalf("no shape for %s", series)
		}
		schema := lockFileVersions[series]
		for _, name := range slices.Sorted(maps.Keys(matrixResults)) {
			want := matrixResults[name][i]
			lock, ok := matrixLock(name, sh, schema)
			if ok != (want != '-') {
				t.Fatalf("%s %s: case %v, want %c", series, name, ok, want)
			}
			if !ok {
				continue
			}
			var fields []lockField
			for _, k := range slices.Sorted(maps.Keys(lock)) {
				b, err := json.Marshal(lock[k])
				if err != nil {
					t.Fatal(err)
				}
				fields = append(fields, lockField{k, b})
			}
			p := lockFileProblem(fields, schema, sh, true)
			got := byte('O')
			switch {
			case p.crash != "":
				got = 'C'
			case p.broken != "":
				got = 'B'
			}
			if got != want {
				t.Errorf("%s %s: %c (%q, %q), want %c", series, name, got, p.broken, p.crash, want)
			}
		}
	}
}

// More lock files, each run with Bazel 7.7.3, 8.7.0 and 9.3.3 (#171): a
// key named twice after null, a value Gson cannot read as a String, a
// table row of the wrong length or a cell of the wrong kind, and a
// repository that names a .bzl file in a repository Bazel 8 and later
// cannot name.
func TestLockFileProblemMore(t *testing.T) {
	series := []string{"7.7", "8.7", "9.3"}
	edit := func(name string, change func(lock, ext, spec map[string]any)) func(lockShape, int) string {
		return func(sh lockShape, schema int) string {
			lock, _ := matrixLock("base", sh, schema)
			ext := lock["moduleExtensions"].(map[string]any)["//:ext.bzl%ext"].(map[string]any)["general"].(map[string]any)
			spec := ext["generatedRepoSpecs"].(map[string]any)["r"].(map[string]any)
			change(lock, ext, spec)
			b, err := json.Marshal(lock)
			if err != nil {
				t.Fatal(name, err)
			}
			return string(b)
		}
	}
	set := func(field string, v any) func(lock, ext, spec map[string]any) {
		return func(_, ext, _ map[string]any) { ext[field] = v }
	}
	setSpec := func(field string, v any) func(lock, ext, spec map[string]any) {
		return func(_, _, spec map[string]any) { spec[field] = v }
	}
	setTop := func(field string, v any) func(lock, ext, spec map[string]any) {
		return func(lock, _, _ map[string]any) { lock[field] = v }
	}
	yanked := func(entries string) func(lockShape, int) string {
		base := edit("yanked", func(map[string]any, map[string]any, map[string]any) {})
		return func(sh lockShape, schema int) string {
			return strings.Replace(base(sh, schema), `"selectedYankedVersions":{}`, `"selectedYankedVersions":{`+entries+`}`, 1)
		}
	}
	for _, tc := range []struct {
		name, want string
		lock       func(lockShape, int) string
	}{
		{"y_val_arr", "BBB", edit("y_val_arr", setTop("selectedYankedVersions", map[string]any{"a@1.0": []any{}}))},
		{"y_dup_firstnull", "OOB", yanked(`"a@1.0":null,"a@1.0":"r"`)},
		{"y_dup_secondnull", "BBB", yanked(`"a@1.0":"r","a@1.0":null`)},
		{"d_neg", "BBB", edit("d_neg", set("bzlTransitiveDigest", -1))},
		{"s_spec_attr_null", "BBB", edit("s_spec_attr_null", setSpec("attributes", nil))},
		{"i_map_null", "OO-", edit("i_map_null", set("recordedRepoMappingEntries", nil))},
		{"i_map_four", "BB-", edit("i_map_four", set("recordedRepoMappingEntries", []any{[]any{"", "a", "b", "c"}}))},
		{"i_map_boolrow", "BB-", edit("i_map_boolrow", set("recordedRepoMappingEntries", []any{[]any{true, "a", "b"}}))},
		{"i_map_boolcol", "OO-", edit("i_map_boolcol", set("recordedRepoMappingEntries", []any{[]any{"", true, "b"}}))},
		{"i_map_numcell", "OO-", edit("i_map_numcell", set("recordedRepoMappingEntries", []any{[]any{1, "a", "b"}}))},
		{"i_map_rownotarr", "BB-", edit("i_map_rownotarr", set("recordedRepoMappingEntries", []any{"x"}))},
		{"i_env_valobj", "BB-", edit("i_env_valobj", set("envVariables", map[string]any{"X": map[string]any{}}))},
		{"i_file_valarr", "BB-", edit("i_file_valarr", set("recordedFileInputs", map[string]any{"@@//:x.json": []any{}}))},
		{"i_rec_numitem", "--O", edit("i_rec_numitem", set("recordedInputs", []any{1}))},
		{"i_rec_objitem", "--B", edit("i_rec_objitem", set("recordedInputs", []any{map[string]any{}}))},
		{"s_bzl_obj", "B--", edit("s_bzl_obj", setSpec("bzlFile", map[string]any{}))},
		{"s_bzl_null", "O--", edit("s_bzl_null", setSpec("bzlFile", nil))},
		{"s_rule_obj", "B--", edit("s_rule_obj", setSpec("ruleClassName", map[string]any{}))},
		{"s_id_obj", "-BB", edit("s_id_obj", setSpec("repoRuleId", map[string]any{}))},
		{"s_id_num", "-OO", edit("s_id_num", setSpec("repoRuleId", 1))},
		{"s_id_badlabel2", "-BB", edit("s_id_badlabel2", setSpec("repoRuleId", "@@a~b//:x.bzl%_r"))},
		{"t_val_arr", "-BB", edit("t_val_arr", setTop("facts", map[string]any{"//:ext.bzl%ext": []any{}}))},
		{"t_val_str", "-BB", edit("t_val_str", setTop("facts", map[string]any{"//:ext.bzl%ext": "x"}))},
		{"v_val_str", "--O", edit("v_val_str", setTop("factsVersions", map[string]any{"//:ext.bzl%ext": "1"}))},
		{"v_val_big", "--B", edit("v_val_big", setTop("factsVersions", map[string]any{"//:ext.bzl%ext": 99999999999}))},
		{"v_val_frac", "--B", edit("v_val_frac", setTop("factsVersions", map[string]any{"//:ext.bzl%ext": 1.5}))},
		{"v_valnull", "--B", edit("v_valnull", setTop("factsVersions", map[string]any{"//:ext.bzl%ext": nil}))},
		{"y_val_bool", "OOB", edit("y_val_bool", setTop("selectedYankedVersions", map[string]any{"a@1.0": false}))},
	} {
		for i, s := range series {
			if tc.want[i] == '-' {
				continue
			}
			sh, _ := shapeOf(s)
			schema := lockFileVersions[s]
			norm, _, err := gsonJSON([]byte(tc.lock(sh, schema)))
			if err != nil {
				t.Fatal(tc.name, err)
			}
			_, fields, _, err := topLevel(norm)
			if err != nil {
				t.Fatal(tc.name, err)
			}
			p := lockFileProblem(fields, schema, sh, true)
			got := byte('O')
			switch {
			case p.crash != "":
				got = 'C'
			case p.broken != "":
				got = 'B'
			}
			if got != tc.want[i] {
				t.Errorf("%s %s: %c (%q, %q), want %c", s, tc.name, got, p.broken, p.crash, tc.want[i])
			}
		}
	}
}
