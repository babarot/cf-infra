package infra

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// WriteMarkdown renders a plan as a comment for a pull request: the
// summary, one collapsed block per target with a table of its changes,
// then warnings, notes and errors. The shape follows gh-infra's.
func (d Document) WriteMarkdown(w io.Writer) error {
	var b strings.Builder
	if len(d.Changes) == 0 && len(d.Errors) == 0 {
		b.WriteString("### Plan: no changes\n")
	} else {
		fmt.Fprintf(&b, "### Plan: %d to create, %d to update, %d to destroy\n", d.Summary.Create, d.Summary.Update, d.Summary.Delete)
	}
	if len(d.Errors) > 0 {
		b.WriteString("\nThis plan is incomplete: some targets could not be planned (see Errors).\n")
	}
	var targets []string
	seen := map[string]bool{}
	for _, c := range d.Changes {
		if !seen[c.Target] {
			seen[c.Target] = true
			targets = append(targets, c.Target)
		}
	}
	for _, t := range targets {
		writeTargetMarkdown(&b, t, d.Changes)
	}
	writeMessagesMarkdown(&b, "Warnings", d.Warnings)
	writeMessagesMarkdown(&b, "Notes", d.Notes)
	writeMessagesMarkdown(&b, "Errors", d.Errors)
	_, err := io.WriteString(w, b.String())
	return err
}

func writeTargetMarkdown(b *strings.Builder, target string, changes []ChangeEntry) {
	type row struct {
		action, resource, name, field string
		before, after                 any
	}
	var rows []row
	counts := map[string]int{}
	for _, c := range changes {
		if c.Target != target {
			continue
		}
		if len(c.Details) == 0 {
			rows = append(rows, row{c.Action, c.Resource, c.Name, c.Field, c.Before, c.After})
			counts[c.Action]++
			continue
		}
		flat := flattenDetails(c.Field, c.Details)
		// Details the API does all on its own count nothing, so the change
		// keeps a row of its own, counted, above them.
		if !slices.ContainsFunc(flat, func(f flatDetail) bool { return f.Action != "implied" }) {
			rows = append(rows, row{c.Action, c.Resource, c.Name, c.Field, c.Before, c.After})
			counts[c.Action]++
		}
		for _, f := range flat {
			rows = append(rows, row{f.Action, c.Resource, c.Name, f.Field, f.Before, f.After})
			// A row with details under it is counted through them.
			if f.leaf {
				counts[f.Action]++
			}
		}
	}
	var parts []string
	for _, a := range []struct{ action, label string }{{"create", "to create"}, {"update", "to update"}, {"reorder", "reordered"}, {"delete", "to destroy"}} {
		if n := counts[a.action]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, a.label))
		}
	}
	fmt.Fprintf(b, "\n<details><summary>%s: %s</summary>\n\n", code(target), strings.Join(parts, ", "))
	b.WriteString("| | Resource | Name | Change | Before | After |\n|---|---|---|---|---|---|\n")
	for _, r := range rows {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n", actionSymbol(r.action), cell(r.resource), codeOrEmpty(r.name), codeOrEmpty(r.field), valueCell(r.before), valueCell(r.after))
	}
	for _, c := range changes {
		if c.Target != target || len(c.UsedBy) == 0 {
			continue
		}
		names := make([]string, len(c.UsedBy))
		for i, u := range c.UsedBy {
			names[i] = code(u.Name)
			if !u.InManifests {
				names[i] += " (not in manifests)"
			} else if u.Note != "" {
				names[i] += " (" + cell(u.Note) + ")"
			}
		}
		fmt.Fprintf(b, "\n%s is used by %d applications: %s\n", code(c.Name), len(names), strings.Join(names, ", "))
	}
	b.WriteString("\n</details>\n")
}

type flatDetail struct {
	Field, Action string
	Before, After any
	leaf          bool
}

// flattenDetails lists every detail with its field path. A row is counted
// once: a record with the fields that go with it, or else the leaves.
func flattenDetails(prefix string, details []Detail) []flatDetail {
	return flatten(prefix, details, true)
}

func flatten(prefix string, details []Detail, count bool) []flatDetail {
	var out []flatDetail
	for _, d := range details {
		field := joinField(prefix, d.Field)
		record := d.Field == "record"
		out = append(out, flatDetail{Field: field, Action: d.Action, Before: d.Before, After: d.After, leaf: count && (len(d.Details) == 0 || record)})
		if len(d.Details) > 0 {
			out = append(out, flatten(field, d.Details, count && !record)...)
		}
	}
	return out
}

func joinField(prefix, field string) string {
	switch {
	case prefix == "":
		return field
	case field == "":
		return prefix
	}
	return prefix + "." + field
}

func writeMessagesMarkdown(b *strings.Builder, title string, msgs []Message) {
	if len(msgs) == 0 {
		return
	}
	fmt.Fprintf(b, "\n#### %s\n\n", title)
	for _, m := range msgs {
		if m.Target != "" {
			fmt.Fprintf(b, "- %s: %s\n", code(m.Target), cell(m.Message))
		} else {
			fmt.Fprintf(b, "- %s\n", cell(m.Message))
		}
	}
}

func actionSymbol(action string) string {
	switch action {
	case "create":
		return "+"
	case "delete":
		return "-"
	case "implied":
		return "↳"
	case "keep":
		return ""
	}
	return "~"
}

// valueCell renders a value: strings as they are, others as JSON.
func valueCell(v any) string {
	if v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			s = fmt.Sprint(v)
		} else {
			s = string(raw)
		}
	}
	if s == "" {
		return ""
	}
	return code(s)
}

func codeOrEmpty(s string) string {
	if s == "" {
		return ""
	}
	return code(s)
}

// code wraps an escaped value in <code>. Markdown is still read inside an
// HTML tag, so cell escapes its punctuation too.
func code(s string) string { return "<code>" + cell(s) + "</code>" }

// cell escapes s for a Markdown table cell or list item: HTML special
// characters, Markdown punctuation, pipes and newlines, each as a
// character reference, so the value shows as it is (a path /api/.*/x/.*
// keeps its asterisks). Values are never cut, since the part cut could be
// the one that matters (everyone: true at the end of a list).
// escaped are the characters cell writes as character references: HTML's
// and Markdown's.
const escaped = "&<>\"'|\\`*_[]~!#"

func cell(s string) string {
	var b strings.Builder
	s = strings.ReplaceAll(s, "\r\n", "\n")
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteString("<br>")
		case strings.ContainsRune(escaped, r):
			fmt.Fprintf(&b, "&#%d;", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
