package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
	"github.com/chandanasrividya99/driftsieve/internal/graph"
	"github.com/chandanasrividya99/driftsieve/internal/scorer"
)

func strPtr(s string) *string {
	return &s
}

func sampleResult() *scorer.Result {
	return &scorer.Result{
		Environments: []string{"dev", "staging", "prod"},
		Diffs: []scorer.ScoredDiff{
			{
				Diff: differ.Diff{
					File: "database.properties",
					Key:  "db.pool.maxSize",
					Type: differ.DiffChanged,
					Values: map[string]*string{
						"dev":     strPtr("25"),
						"staging": strPtr("25"),
						"prod":    strPtr("3"),
					},
				},
				Score:          97,
				Severity:       scorer.SeverityCritical,
				Classification: scorer.ClassAccidentalDrift,
				Reason:         "connection/pool sizing key (pool); diverges only in prod; large magnitude change",
			},
			{
				Diff: differ.Diff{
					File: "k8s/deployment.yaml",
					Key:  "spec.replicas",
					Type: differ.DiffChanged,
					Values: map[string]*string{
						"dev":     strPtr("1"),
						"staging": strPtr("2"),
						"prod":    nil,
					},
				},
				Score:          15,
				Severity:       scorer.SeverityLow,
				Classification: scorer.ClassExpected,
				Reason:         "expected environment variance (scaling) (replicas)",
			},
		},
	}
}

func TestParseFormat(t *testing.T) {
	tests := []struct {
		input   string
		want    Format
		wantErr bool
	}{
		{input: "table", want: FormatTable},
		{input: "TABLE", want: FormatTable},
		{input: "md", want: FormatMarkdown},
		{input: "markdown", want: FormatMarkdown},
		{input: "json", want: FormatJSON},
		{input: "xml", wantErr: true},
		{input: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			got, err := ParseFormat(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseFormat(%q) expected error, got %q", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseFormat(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Errorf("ParseFormat(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestRenderFormats(t *testing.T) {
	res := sampleResult()

	tests := []struct {
		name         string
		format       Format
		res          *scorer.Result
		wantContains []string
		wantErr      bool
	}{
		{
			name:   "table with diffs",
			format: FormatTable,
			res:    res,
			wantContains: []string{
				"DriftSieve Report",
				"Max Risk: 97/100",
				"db.pool.maxSize",
				"97 (CRITICAL)",
				"<missing>",
			},
		},
		{
			name:   "table empty",
			format: FormatTable,
			res:    &scorer.Result{Environments: []string{"dev", "prod"}},
			wantContains: []string{
				"Diffs: 0",
				"No configuration drift detected.",
			},
		},
		{
			name:   "markdown with diffs",
			format: FormatMarkdown,
			res:    res,
			wantContains: []string{
				"## DriftSieve Configuration Drift Report",
				"| Risk | Class | File | Key | Type | dev | staging | prod | Reason |",
				"**97** (CRITICAL)",
				"`db.pool.maxSize`",
				"_missing_",
			},
		},
		{
			name:   "markdown empty",
			format: FormatMarkdown,
			res:    &scorer.Result{Environments: []string{"dev", "prod"}},
			wantContains: []string{
				"No configuration drift detected across environments.",
			},
		},
		{
			name:   "json with diffs",
			format: FormatJSON,
			res:    res,
			wantContains: []string{
				`"totalDiffs": 2`,
				`"maxRisk": 97`,
				`"db.pool.maxSize"`,
			},
		},
		{
			name:    "unsupported format returns error",
			format:  Format("yaml"),
			res:     res,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := Render(&buf, tc.res, tc.format)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("Render error: %v", err)
			}
			out := buf.String()
			for _, sub := range tc.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\n--- output ---\n%s", sub, out)
				}
			}
			if tc.format == FormatJSON {
				var parsed JSONReport
				if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
					t.Fatalf("rendered JSON is invalid: %v\n%s", err, out)
				}
				if parsed.Summary.TotalDiffs != len(tc.res.Diffs) {
					t.Errorf("JSON Summary.TotalDiffs = %d, want %d", parsed.Summary.TotalDiffs, len(tc.res.Diffs))
				}
			}
		})
	}
}

func TestRenderWithBlastRadius(t *testing.T) {
	res := sampleResult()
	res.HasBlastRadius = true
	res.Diffs[0].BlastRadius = &graph.BlastRadius{
		AffectedServices: []string{"api", "billing", "worker"},
		AffectedFiles:    []string{"api/server.go", "billing/database.ts", "worker/consumer.py"},
		ReferenceCount:   4,
		FanOutScore:      80,
	}

	tests := []struct {
		name         string
		format       Format
		wantContains []string
	}{
		{
			name:   "markdown includes Blast Radius column and details section",
			format: FormatMarkdown,
			wantContains: []string{
				"| Risk | Class | File | Key | Type | dev | staging | prod | Blast Radius | Reason |",
				"3 services (api, billing, worker)",
				"<details>",
				"Blast Radius Details",
				"`api/server.go`",
				"`billing/database.ts`",
			},
		},
		{
			name:   "table includes BLAST RADIUS column",
			format: FormatTable,
			wantContains: []string{
				"BLAST RADIUS",
				"3 services (api, billing, worker)",
			},
		},
		{
			name:   "json includes blastRadius and summary affectedServices",
			format: FormatJSON,
			wantContains: []string{
				`"affectedServices"`,
				`"fanOutScore": 80`,
				`"api/server.go"`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := Render(&buf, res, tc.format); err != nil {
				t.Fatalf("Render error: %v", err)
			}
			out := buf.String()
			for _, sub := range tc.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\n--- output ---\n%s", sub, out)
				}
			}
		})
	}
}
