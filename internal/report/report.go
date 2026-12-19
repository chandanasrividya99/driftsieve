package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/chandanasrividya99/driftsieve/internal/scorer"
)

// Format specifies the output rendering format.
type Format string

const (
	FormatTable    Format = "table"
	FormatMarkdown Format = "md"
	FormatJSON     Format = "json"
)

// ParseFormat validates and normalizes a format flag value.
func ParseFormat(raw string) (Format, error) {
	switch Format(strings.ToLower(strings.TrimSpace(raw))) {
	case FormatTable:
		return FormatTable, nil
	case FormatMarkdown, "markdown":
		return FormatMarkdown, nil
	case FormatJSON:
		return FormatJSON, nil
	default:
		return "", fmt.Errorf("unsupported output format %q (supported: table, md, json)", raw)
	}
}

// Summary aggregates top-level risk metrics for a report.
type Summary struct {
	TotalDiffs int `json:"totalDiffs"`
	MaxRisk    int `json:"maxRisk"`
	Critical   int `json:"critical"`
	High       int `json:"high"`
	Medium     int `json:"medium"`
	Low        int `json:"low"`
}

// JSONReport is the serialized payload emitted for --format json.
type JSONReport struct {
	Environments []string            `json:"environments"`
	Summary      Summary             `json:"summary"`
	Diffs        []scorer.ScoredDiff `json:"diffs"`
}

// Summarize computes aggregate risk counts from a scored diff result.
func Summarize(res *scorer.Result) Summary {
	var s Summary
	if res == nil {
		return s
	}
	s.TotalDiffs = len(res.Diffs)
	for _, d := range res.Diffs {
		if d.Score > s.MaxRisk {
			s.MaxRisk = d.Score
		}
		switch d.Severity {
		case scorer.SeverityCritical:
			s.Critical++
		case scorer.SeverityHigh:
			s.High++
		case scorer.SeverityMedium:
			s.Medium++
		default:
			s.Low++
		}
	}
	return s
}

// Render writes the scored diff result in the requested format.
func Render(w io.Writer, res *scorer.Result, format Format) error {
	if res == nil {
		res = &scorer.Result{}
	}
	switch format {
	case FormatTable:
		return renderTable(w, res)
	case FormatMarkdown:
		return renderMarkdown(w, res)
	case FormatJSON:
		return renderJSON(w, res)
	default:
		return fmt.Errorf("unsupported output format %q", format)
	}
}

func renderTable(w io.Writer, res *scorer.Result) error {
	summary := Summarize(res)
	if _, err := fmt.Fprintf(w, "DriftSieve Report | Environments: %s | Diffs: %d | Max Risk: %d/100 (Critical: %d, High: %d, Medium: %d, Low: %d)\n",
		strings.Join(res.Environments, ", "),
		summary.TotalDiffs,
		summary.MaxRisk,
		summary.Critical,
		summary.High,
		summary.Medium,
		summary.Low,
	); err != nil {
		return fmt.Errorf("write table header: %w", err)
	}

	if len(res.Diffs) == 0 {
		if _, err := fmt.Fprintln(w, "No configuration drift detected."); err != nil {
			return fmt.Errorf("write empty table message: %w", err)
		}
		return nil
	}

	if _, err := fmt.Fprintln(w); err != nil {
		return fmt.Errorf("write table spacer: %w", err)
	}

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	headers := []string{"RISK", "CLASS", "FILE", "KEY", "TYPE"}
	for _, env := range res.Environments {
		headers = append(headers, strings.ToUpper(env))
	}
	headers = append(headers, "REASON")
	if _, err := fmt.Fprintln(tw, strings.Join(headers, "\t")); err != nil {
		return fmt.Errorf("write table columns: %w", err)
	}

	seps := make([]string, len(headers))
	for i, h := range headers {
		seps[i] = strings.Repeat("-", len(h))
	}
	if _, err := fmt.Fprintln(tw, strings.Join(seps, "\t")); err != nil {
		return fmt.Errorf("write table separator: %w", err)
	}

	for _, d := range res.Diffs {
		row := []string{
			fmt.Sprintf("%d (%s)", d.Score, d.Severity),
			string(d.Classification),
			d.File,
			d.Key,
			string(d.Type),
		}
		for _, env := range res.Environments {
			row = append(row, formatTableValue(d.Values[env]))
		}
		row = append(row, d.Reason)
		if _, err := fmt.Fprintln(tw, strings.Join(row, "\t")); err != nil {
			return fmt.Errorf("write table row: %w", err)
		}
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush table writer: %w", err)
	}
	return nil
}

func renderMarkdown(w io.Writer, res *scorer.Result) error {
	summary := Summarize(res)
	if _, err := fmt.Fprintln(w, "## DriftSieve Configuration Drift Report"); err != nil {
		return fmt.Errorf("write markdown title: %w", err)
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return fmt.Errorf("write markdown spacer: %w", err)
	}

	envLabels := make([]string, len(res.Environments))
	for i, env := range res.Environments {
		envLabels[i] = formatMarkdownCode(env)
	}
	if _, err := fmt.Fprintf(w, "**Environments:** %s | **Diffs:** %d | **Max Risk:** `%d/100` | **Severity:** %d Critical, %d High, %d Medium, %d Low\n\n",
		strings.Join(envLabels, ", "),
		summary.TotalDiffs,
		summary.MaxRisk,
		summary.Critical,
		summary.High,
		summary.Medium,
		summary.Low,
	); err != nil {
		return fmt.Errorf("write markdown summary: %w", err)
	}

	if len(res.Diffs) == 0 {
		if _, err := fmt.Fprintln(w, "No configuration drift detected across environments."); err != nil {
			return fmt.Errorf("write empty markdown message: %w", err)
		}
		return nil
	}

	headers := []string{"Risk", "Class", "File", "Key", "Type"}
	for _, env := range res.Environments {
		headers = append(headers, escapeMarkdownCell(env))
	}
	headers = append(headers, "Reason")

	aligns := make([]string, len(headers))
	for i := range aligns {
		aligns[i] = "---"
	}

	if _, err := fmt.Fprintf(w, "| %s |\n", strings.Join(headers, " | ")); err != nil {
		return fmt.Errorf("write markdown table header: %w", err)
	}
	if _, err := fmt.Fprintf(w, "| %s |\n", strings.Join(aligns, " | ")); err != nil {
		return fmt.Errorf("write markdown table separator: %w", err)
	}

	for _, d := range res.Diffs {
		row := []string{
			fmt.Sprintf("**%d** (%s)", d.Score, d.Severity),
			formatMarkdownCode(string(d.Classification)),
			formatMarkdownCode(d.File),
			formatMarkdownCode(d.Key),
			formatMarkdownCode(string(d.Type)),
		}
		for _, env := range res.Environments {
			row = append(row, formatMarkdownValue(d.Values[env]))
		}
		row = append(row, escapeMarkdownCell(d.Reason))
		if _, err := fmt.Fprintf(w, "| %s |\n", strings.Join(row, " | ")); err != nil {
			return fmt.Errorf("write markdown table row: %w", err)
		}
	}

	return nil
}

func renderJSON(w io.Writer, res *scorer.Result) error {
	diffs := res.Diffs
	if diffs == nil {
		diffs = []scorer.ScoredDiff{}
	}
	envs := res.Environments
	if envs == nil {
		envs = []string{}
	}

	payload := JSONReport{
		Environments: envs,
		Summary:      Summarize(res),
		Diffs:        diffs,
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return fmt.Errorf("encode json report: %w", err)
	}
	return nil
}

func formatTableValue(v *string) string {
	if v == nil {
		return "<missing>"
	}
	if *v == "" {
		return `""`
	}
	return strings.ReplaceAll(strings.ReplaceAll(*v, "\r", ""), "\n", `\n`)
}

func formatMarkdownValue(v *string) string {
	if v == nil {
		return "_missing_"
	}
	if *v == "" {
		return "`\"\"`"
	}
	return formatMarkdownCode(*v)
}

func formatMarkdownCode(s string) string {
	clean := escapeMarkdownCell(s)
	if !strings.Contains(clean, "`") {
		return "`" + clean + "`"
	}
	return "`` " + clean + " ``"
}

func escapeMarkdownCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	return s
}
