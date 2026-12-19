package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestDiffCommandGitAndNoGitFlags(t *testing.T) {
	repo := t.TempDir()
	runGitCmd := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGitCmd(nil, "init", "-b", "main")
	runGitCmd(nil, "config", "user.name", "Test")
	runGitCmd(nil, "config", "user.email", "test@example.com")

	devDir := filepath.Join(repo, "envs", "dev")
	prodDir := filepath.Join(repo, "envs", "prod")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(filepath.Join(devDir, "app.json"), []byte(`{"custom":{"setting":"same"},"replicas":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(prodDir, "app.json"), []byte(`{"custom":{"setting":"same"},"replicas":`+string(rune('2'+i))+`}`), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitCmd(nil, "add", ".")
		ts := baseTime.Add(time.Duration(i) * 72 * time.Hour).Format(time.RFC3339)
		runGitCmd([]string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts}, "commit", "-m", "update replicas")
	}

	// Introduce working-tree drift on custom.setting in prod.
	if err := os.WriteFile(filepath.Join(prodDir, "app.json"), []byte(`{"custom":{"setting":"drifted"},"replicas":5}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// With git enabled: should cite historical evidence.
	var withGitOut, withGitErr bytes.Buffer
	if err := execute([]string{"diff", devDir, prodDir, "--format", "md", "--history-limit", "50"}, &withGitOut, &withGitErr); err != nil {
		t.Fatalf("execute with git error: %v", err)
	}
	if !strings.Contains(withGitOut.String(), "historically identical across envs (0/3 commits)") {
		t.Errorf("expected git history evidence in output:\n%s", withGitOut.String())
	}

	// With --no-git: should omit git history evidence.
	var noGitOut, noGitErr bytes.Buffer
	if err := execute([]string{"diff", devDir, prodDir, "--format", "md", "--no-git"}, &noGitOut, &noGitErr); err != nil {
		t.Fatalf("execute with --no-git error: %v", err)
	}
	if strings.Contains(noGitOut.String(), "historically identical") {
		t.Errorf("did not expect git history evidence with --no-git:\n%s", noGitOut.String())
	}

	// Invalid --history-limit should fail when git is enabled.
	var badOut, badErr bytes.Buffer
	if err := execute([]string{"diff", devDir, prodDir, "--history-limit", "0"}, &badOut, &badErr); err == nil {
		t.Fatalf("expected error for --history-limit 0, got nil")
	}
}
