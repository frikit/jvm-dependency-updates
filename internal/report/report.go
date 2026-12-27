// Package report renders dependency check results for people and machines.
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

type Options struct {
	// ShowCurrent also lists current and managed rows in text and markdown.
	// JSON always lists every row.
	ShowCurrent bool
	Color       bool // Enable terminal colors for text output.
}

// Write writes a report in declaration order. The empty format selects text.

// ReportSchemaVersion is the version of the JSON report (`check --format
// json`). Fields are only added within a version; a breaking change
// increments it. It is independent of the model's schemaVersion.
const ReportSchemaVersion = 1

func Write(w io.Writer, r *check.Report, format string, opts Options) error {
	counts, distinct := summarize(r)
	visible := make([]check.Result, 0, len(r.Results))
	for _, v := range r.Results {
		if format == "json" || opts.ShowCurrent || (v.Status != "current" && v.Status != "managed") {
			visible = append(visible, v)
		}
	}
	if format == "json" {
		output := struct {
			SchemaVersion int            `json:"schemaVersion"`
			Project       *jsonProject   `json:"project"`
			Results       []check.Result `json:"results"`
			Errors        []string       `json:"errors"`
			Summary       summary        `json:"summary"`
		}{SchemaVersion: ReportSchemaVersion, Results: visible, Errors: r.Errors, Summary: counts}
		if p := publicProject(r.Project); p != nil {
			output.Project = &jsonProject{Project: p, Warnings: p.Warnings}
			if output.Project.Warnings == nil {
				output.Project.Warnings = []string{}
			}
		}
		if output.Errors == nil {
			output.Errors = []string{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(output)
	}
	if err := CheckFormat(format); err != nil {
		return err
	}
	if opts.Color && format != "markdown" {
		opts.Color = colorSupported(w)
	}
	var buf bytes.Buffer
	var names []string
	groups := make(map[string][]check.Result)
	for _, v := range visible {
		if _, ok := groups[v.Module]; !ok {
			names = append(names, v.Module)
		}
		groups[v.Module] = append(groups[v.Module], v)
	}
	for _, name := range names {
		rows := collapse(groups[name])
		if format == "markdown" {
			markdown(&buf, name, rows)
		} else {
			textModule(&buf, name, rows, opts.Color)
		}
		fmt.Fprintln(&buf)
	}
	note := func(label, message string) {
		fmt.Fprintf(&buf, "%s: %s\n", label, message)
		if format == "markdown" {
			fmt.Fprintln(&buf)
		}
	}
	line, lines := Visible, Message
	if format == "markdown" {
		line, lines = escape, markdownMessage
	}
	var exporter []string
	if r.Project != nil {
		for _, warning := range r.Project.Warnings {
			note("Warning", line(warning))
		}
		exporter = r.Project.Errors
	}
	for _, message := range r.Errors {
		// The exporter's may quote the build tool's output.
		if slices.Contains(exporter, message) {
			note("Error", lines(message))
		} else {
			note("Error", line(message))
		}
	}
	fmt.Fprintf(&buf, "%d outdated", counts.Outdated)
	if format != "markdown" && distinct < counts.Outdated {
		fmt.Fprintf(&buf, " (%d distinct)", distinct)
	}
	fmt.Fprintf(&buf, ", %d current, %d unchecked, %d missing", counts.Current, counts.Unchecked, counts.Missing)
	if counts.Managed > 0 {
		fmt.Fprintf(&buf, ", %d managed", counts.Managed)
	}
	if n := len(r.Errors); n > 0 {
		suffix := "s"
		if n == 1 {
			suffix = ""
		}
		fmt.Fprintf(&buf, ", %d error%s", n, suffix)
	}
	fmt.Fprintln(&buf)
	_, err := buf.WriteTo(w)
	return err
}

// ColorSupported reports whether ANSI colours can be written to w, and on
// a Windows console turns their processing on. A caller that renders into a
// buffer first asks it of the real destination.
func ColorSupported(w io.Writer) bool { return colorSupported(w) }

// CheckFormat reports an error for a format Write does not know. The empty
// format is text.
func CheckFormat(format string) error {
	switch format {
	case "", "text", "markdown", "json":
		return nil
	}
	return fmt.Errorf("unknown report format %q (choose text, json or markdown)", format)
}

type summary struct {
	Outdated  int `json:"outdated"`
	Current   int `json:"current"`
	Unchecked int `json:"unchecked"`
	Missing   int `json:"missing"`
	Managed   int `json:"managed"`
	Errors    int `json:"errors"`
}

func summarize(r *check.Report) (summary, int) {
	counts := summary{Outdated: r.Outdated(), Unchecked: r.Unchecked(), Missing: r.Missing(), Errors: len(r.Errors)}
	type update struct{ group, artifact, from, to string }
	distinct := make(map[update]struct{})
	for _, row := range r.Results {
		switch row.Status {
		case "current":
			counts.Current++
		case "managed":
			counts.Managed++
		case "outdated":
			d := row.Dependency
			distinct[update{d.Group, d.Artifact, d.Version, row.Latest}] = struct{}{}
		}
	}
	return counts, len(distinct)
}

// collapse merges declarations for a module only in the human-readable view.
func collapse(rows []check.Result) []check.Result {
	// Result holds a slice and a pointer, so the map key carries the one
	// joined and what the other points to.
	type rowKey struct {
		row        check.Result
		incomplete string
		relocation metadata.Relocation
	}
	var merged []check.Result
	indices := make(map[string]int)
	var scopes [][]string
	for _, row := range rows {
		d := row.Dependency
		key := row
		key.Dependency = model.Dependency{Group: d.Group, Artifact: d.Artifact, Version: d.Version, Kind: d.Kind}
		if key.Dependency.Kind == "" {
			key.Dependency.Kind = model.KindLibrary
		}
		if row.Status == "managed" {
			key.Dependency.ManagedBy = d.ManagedBy
		}
		id := rowKey{incomplete: strings.Join(row.FailedRepositories, "\x00")}
		if row.Relocation != nil {
			id.relocation = *row.Relocation
		}
		key.FailedRepositories, key.Relocation = nil, nil
		id.row = key
		k := fmt.Sprintf("%#v", id)
		i, ok := indices[k]
		if !ok {
			i = len(merged)
			indices[k] = i
			merged = append(merged, row)
			scopes = append(scopes, nil)
		}
		if d.Scope != "" && !slices.Contains(scopes[i], d.Scope) {
			scopes[i] = append(scopes[i], d.Scope)
		}
	}
	for i := range merged {
		merged[i].Dependency.Scope = strings.Join(scopes[i], ", ")
	}
	return merged
}

// jsonProject is the model in the JSON report: project.warnings is always a
// list, like errors, where the model leaves it out when empty.
type jsonProject struct {
	*model.Project
	Warnings []string `json:"warnings"`
}

func publicProject(p *model.Project) *model.Project {
	if p == nil {
		return nil
	}
	out := *p
	// A partial model's errors are the report's errors, listed once.
	out.Errors = nil
	out.Modules = slices.Clone(p.Modules)
	for i, m := range out.Modules {
		out.Modules[i].Repositories = publicRepos(m.Repositories)
		out.Modules[i].PluginRepositories = publicRepos(m.PluginRepositories)
	}
	return &out
}

func publicRepos(repos []model.Repository) []model.Repository {
	out := slices.Clone(repos)
	for i, r := range out {
		// An ID that is a URL, as messages name it, loses its userinfo too.
		out[i].ID = redact.URL(r.ID)
		u, err := url.Parse(r.URL)
		if err != nil || u.Opaque != "" {
			out[i].URL = "[invalid repository URL]"
			continue
		}
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		// A password with an unencoded / or @ is not userinfo for net/url.
		out[i].URL = redact.Text(u.String())
	}
	return out
}

// dependency names a row: its coordinate, plus the Scala versions it belongs
// to when its module is cross-built and not every Scala version declares it.
// Its values go through show (Visible, escape); the brackets of the scope do
// not.
func dependency(r check.Result, show func(string) string) string {
	s := coordinate(r.Dependency, show)
	if len(r.ScalaVersions) > 0 {
		s += " (Scala " + show(strings.Join(r.ScalaVersions, ", ")) + ")"
	}
	return s
}

func coordinate(d model.Dependency, show func(string) string) string {
	name := d.Name
	if name == "" {
		name = d.Artifact
	}
	scope := ""
	if d.Scope != "" {
		scope = " [" + show(d.Scope) + "]"
	}
	// Gradle plugin markers (<id>:<id>.gradle.plugin) read better as the plugin id.
	// Either may be marked (MarkCoordinates) on its own.
	if redact.Shown(d.Artifact) == redact.Shown(d.Group)+".gradle.plugin" {
		return show(d.Group) + scope
	}
	return show(d.Group+":"+name) + scope
}

func heading(name string, color bool) string {
	if color {
		return "\x1b[1m" + name + "\x1b[0m"
	}
	return name
}

func textModule(b *bytes.Buffer, name string, rows []check.Result, color bool) {
	fmt.Fprintln(b, heading(Visible(name), color))
	var libs, plugins, unchecked, missing, managed []check.Result
	for _, r := range rows {
		switch {
		case r.Status == "managed":
			managed = append(managed, r)
		case r.Status == "unchecked":
			unchecked = append(unchecked, r)
		case r.Status == "missing":
			missing = append(missing, r)
		case r.Dependency.Kind == model.KindPlugin || r.Dependency.Kind == model.KindBuildDep:
			plugins = append(plugins, r)
		default:
			libs = append(libs, r)
		}
	}
	if len(libs) > 0 {
		textRows(b, libs)
	}
	if len(plugins) > 0 {
		if len(libs) > 0 {
			fmt.Fprintln(b)
		}
		fmt.Fprintln(b, "  "+heading("Plugins", color))
		textRows(b, plugins)
	}
	if len(managed) > 0 {
		if len(libs)+len(plugins) > 0 {
			fmt.Fprintln(b)
		}
		fmt.Fprintln(b, "  "+heading("Managed", color))
		tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  Dependency\tCurrent\tOwner")
		for _, r := range managed {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", dependency(r, Visible), Visible(r.Dependency.Version), Visible(r.Dependency.ManagedBy))
		}
		tw.Flush()
	}
	before := len(libs) + len(plugins) + len(managed)
	for _, group := range []struct {
		title string
		rows  []check.Result
	}{{"Unchecked", unchecked}, {"Missing", missing}} {
		if len(group.rows) == 0 {
			continue
		}
		if before > 0 {
			fmt.Fprintln(b)
		}
		before += len(group.rows)
		fmt.Fprintln(b, "  "+heading(group.title, color))
		tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
		for _, r := range group.rows {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", dependency(r, Visible), Visible(r.Dependency.Version), Visible(withIncomplete(r.Reason, r)))
		}
		tw.Flush()
	}
}

// incomplete names the repositories a row was decided without.
func incomplete(r check.Result) string {
	if len(r.FailedRepositories) == 0 {
		return ""
	}
	return "(" + strings.Join(r.FailedRepositories, ", ") + " failed)"
}

func withIncomplete(s string, r check.Result) string {
	if note := incomplete(r); note != "" {
		return s + " " + note
	}
	return s
}

func arrow(v string) string {
	if v == "" {
		return "-"
	}
	return "-> " + Visible(v)
}

// moved notes the new coordinates next to the version that is a relocation.
func moved(r check.Result, v string) string {
	rel := r.Relocation
	if rel == nil || v == "" || v != r.Latest {
		return v
	}
	to := rel.Group + ":" + rel.Artifact
	if rel.Version != v {
		to += ":" + rel.Version
	}
	return v + " (moved to " + to + ")"
}

// offered is a version cell: the version with its relocation, the Maven
// version it needs when that is newer than the build's, and the Scala
// versions it was built with when the build's Scala cannot use them.
func offered(r check.Result, v string) string {
	s := moved(r, v)
	if maven := r.RequiresMaven[v]; v != "" && maven != "" {
		s += " (needs Maven " + maven + ")"
	}
	if scala := r.RequiresScala[v]; v != "" && len(scala) > 0 {
		s += " (needs Scala " + strings.Join(scala, ", ") + ")"
	}
	return s
}

func textRows(b *bytes.Buffer, rows []check.Result) {
	tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  Dependency\tCurrent\tPatch\tMinor\tMajor")
	for _, r := range rows {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s", dependency(r, Visible), Visible(r.Dependency.Version),
			arrow(offered(r, r.Patch)), arrow(offered(r, r.Minor)), arrow(offered(r, r.Major)))
		if note := incomplete(r); note != "" {
			fmt.Fprintf(tw, "\t%s", Visible(note))
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
}

func markdown(b *bytes.Buffer, name string, rows []check.Result) {
	fmt.Fprintf(b, "## %s\n\n", escape(name))
	var standard, managed []check.Result
	for _, row := range rows {
		if row.Status == "managed" {
			managed = append(managed, row)
		} else {
			standard = append(standard, row)
		}
	}
	if len(standard) > 0 {
		markdownRows(b, standard)
	}
	if len(managed) > 0 {
		if len(standard) > 0 {
			fmt.Fprintln(b)
		}
		fmt.Fprintln(b, "### Managed")
		fmt.Fprintln(b)
		fmt.Fprintln(b, "| Dependency | Current | Owner |")
		fmt.Fprintln(b, "| --- | --- | --- |")
		for _, r := range managed {
			markdownRow(b, dependency(r, escape), r.Dependency.Version, r.Dependency.ManagedBy)
		}
	}
}

func markdownRows(b *bytes.Buffer, rows []check.Result) {
	fmt.Fprintln(b, "| Dependency | Kind | Current | Patch | Minor | Major | Status |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range rows {
		kind := r.Dependency.Kind
		if kind == "" {
			kind = model.KindLibrary
		}
		// The status word, then the reason, as the text report's groups do.
		status := r.Status
		if r.Reason != "" {
			status += ": " + r.Reason
		}
		markdownRow(b, dependency(r, escape), kind, r.Dependency.Version, offered(r, r.Patch), offered(r, r.Minor), offered(r, r.Major), withIncomplete(status, r))
	}
}

// markdownRow writes the row of a dependency, which is escaped already, and
// the other cells.
func markdownRow(b *bytes.Buffer, dependency string, cells ...string) {
	fmt.Fprint(b, "| ", dependency, " ")
	for _, cell := range cells {
		fmt.Fprint(b, "| ")
		if cell != "" {
			fmt.Fprint(b, escape(cell), " ")
		}
	}
	fmt.Fprintln(b, "|")
}
