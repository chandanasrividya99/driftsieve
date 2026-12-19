package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiffCommand(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	prodDir := filepath.Join(root, "prod")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(devDir, "app.json"), []byte(`{"http":{"timeout":"5s"},"api":{"url":"https://dev.example.com"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prodDir, "app.json"), []byte(`{"http":{"timeout":"60s"},"api":{"url":"https://prod.example.com"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name            string
		args            []string
		wantErr         bool
		wantRiskErr     bool
		wantOutContains []string
	}{
		{
			name:            "table format succeeds",
			args:            []string{"diff", devDir, prodDir, "--format", "table"},
			wantOutContains: []string{"DriftSieve Report", "http.timeout", "api.url"},
		},
		{
			name:            "md format succeeds",
			args:            []string{"diff", devDir, prodDir, "--format", "md"},
			wantOutContains: []string{"## DriftSieve Configuration Drift Report", "`http.timeout`"},
		},
		{
			name:            "json format succeeds",
			args:            []string{"diff", devDir, prodDir, "--format", "json"},
			wantOutContains: []string{`"totalDiffs": 2`, `"http.timeout"`},
		},
		{
			name:            "fail-on-risk triggers when exceeded",
			args:            []string{"diff", devDir, prodDir, "--format", "table", "--fail-on-risk", "70"},
			wantErr:         true,
			wantRiskErr:     true,
			wantOutContains: []string{"http.timeout"},
		},
		{
			name:            "fail-on-risk passes when below threshold",
			args:            []string{"diff", devDir, prodDir, "--format", "table", "--fail-on-risk", "100"},
			wantOutContains: []string{"http.timeout"},
		},
		{
			name:    "invalid fail-on-risk range returns error",
			args:    []string{"diff", devDir, prodDir, "--fail-on-risk", "150"},
			wantErr: true,
		},
		{
			name:    "invalid format returns error",
			args:    []string{"diff", devDir, prodDir, "--format", "csv"},
			wantErr: true,
		},
		{
			name:    "fewer than 2 dirs returns error",
			args:    []string{"diff", devDir},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := execute(tc.args, &stdout, &stderr)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (stdout: %s)", stdout.String())
				}
				var rErr *riskThresholdError
				isRiskErr := errors.As(err, &rErr)
				if tc.wantRiskErr != isRiskErr {
					t.Errorf("isRiskErr = %v, want %v (err: %v)", isRiskErr, tc.wantRiskErr, err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			out := stdout.String()
			for _, sub := range tc.wantOutContains {
				if !strings.Contains(out, sub) {
					t.Errorf("stdout missing %q\n--- stdout ---\n%s", sub, out)
				}
			}
		})
	}
}
