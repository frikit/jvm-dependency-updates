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

	"github.com/frikit/jvmup/internal/check"
	"github.com/frikit/jvmup/internal/model"
)

type Options struct {
	ShowCurrent bool
	Color       bool // Enable terminal colors for text output.
}

// Write writes a report in declaration order. The empty format selects text.
func Write(w io.Writer, r *check.Report, format string, opts Options) error {
	visible := make([]check.Result, 0, len(r.Results))
	for _, v := range r.Results {
		if opts.ShowCurrent || v.Status != "current" {
			visible = append(visible, v)
		}
	}
	if format == "json" {
		output := *r
		output.Results = visible
		output.Project = publicProject(r.Project)
		if output.Errors == nil {
			output.Errors = []string{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(output)
	}
	if format != "" && format != "text" && format != "markdown" {
		return fmt.Errorf("unknown report format %q", format)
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
		if format == "markdown" {
			markdown(&buf, name, groups[name])
		} else {
			textModule(&buf, name, groups[name], opts.Color)
		}
		fmt.Fprintln(&buf)
	}
	note := func(label, message string) {
		if format == "markdown" {
			message = escape(message)
		}
		fmt.Fprintf(&buf, "%s: %s\n", label, message)
		if format == "markdown" {
			fmt.Fprintln(&buf)
		}
	}
	if r.Project != nil {
		for _, warning := range r.Project.Warnings {
			note("Warning", warning)
		}
	}
	for _, message := range r.Errors {
		note("Error", message)
	}
	n, u := r.Outdated(), r.Unchecked()
	fmt.Fprintf(&buf, "%d outdated, %d current, %d unchecked", n, len(r.Results)-n-u, u)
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

func publicProject(p *model.Project) *model.Project {
	if p == nil {
		return nil
	}
	out := *p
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
		u, err := url.Parse(r.URL)
		if err != nil || u.Opaque != "" {
			out[i].URL = "[invalid repository URL]"
			continue
		}
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		out[i].URL = u.String()
	}
	return out
}

func coordinate(d model.Dependency) string {
	name := d.Name
	if name == "" {
		name = d.Artifact
	}
	return d.Group + ":" + name
}

func heading(name string, color bool) string {
	if color {
		return "\x1b[1m" + name + "\x1b[0m"
	}
	return name
}

func textModule(b *bytes.Buffer, name string, rows []check.Result, color bool) {
	fmt.Fprintln(b, heading(name, color))
	var libs, plugins, unchecked []check.Result
	for _, r := range rows {
		switch {
		case r.Status == "unchecked" || r.Status == "missing":
			unchecked = append(unchecked, r)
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
	if len(unchecked) > 0 {
		if len(libs)+len(plugins) > 0 {
			fmt.Fprintln(b)
		}
		fmt.Fprintln(b, "  "+heading("Unchecked", color))
		tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
		for _, r := range unchecked {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", coordinate(r.Dependency), r.Dependency.Version, r.Reason)
		}
		tw.Flush()
	}
}

func arrow(v string) string {
	if v == "" {
		return "-"
	}
	return "-> " + v
}

func textRows(b *bytes.Buffer, rows []check.Result) {
	tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  Dependency\tCurrent\tPatch\tMinor\tMajor")
	for _, r := range rows {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", coordinate(r.Dependency), r.Dependency.Version, arrow(r.Patch), arrow(r.Minor), arrow(r.Major))
	}
	tw.Flush()
}

var markdownEscapes = strings.NewReplacer("\\", "\\\\", "|", "\\|", "\r\n", " ", "\n", " ", "\r", " ", "<", "&lt;", ">", "&gt;")

func escape(s string) string { return markdownEscapes.Replace(s) }

func markdown(b *bytes.Buffer, name string, rows []check.Result) {
	fmt.Fprintf(b, "## %s\n\n", escape(name))
	fmt.Fprintln(b, "| Dependency | Kind | Current | Patch | Minor | Major | Status |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range rows {
		kind := r.Dependency.Kind
		if kind == "" {
			kind = model.KindLibrary
		}
		status := r.Status
		if r.Reason != "" {
			status = r.Reason
		}
		for _, cell := range []string{coordinate(r.Dependency), kind, r.Dependency.Version, r.Patch, r.Minor, r.Major, status} {
			fmt.Fprint(b, "| ")
			if cell != "" {
				fmt.Fprint(b, escape(cell), " ")
			}
		}
		fmt.Fprintln(b, "|")
	}
}
