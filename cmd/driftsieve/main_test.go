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

func TestDiffCommandCodeRootFlag(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "envs", "dev")
	prodDir := filepath.Join(root, "envs", "prod")
	apiDir := filepath.Join(root, "services", "api")
	workerDir := filepath.Join(root, "services", "worker")

	for _, d := range []string{devDir, prodDir, apiDir, workerDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(devDir, "db.properties"), []byte("db.pool.maxSize=25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prodDir, "db.properties"), []byte("db.pool.maxSize=3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apiDir, "server.go"), []byte(`package api
const poolKey = "DB_POOL_MAX_SIZE"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workerDir, "jobs.py"), []byte(`MAX = config.get("db.pool.maxSize")
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := execute(
		[]string{"diff", devDir, prodDir, "--no-git", "--code-root", filepath.Join(root, "services"), "--format", "md"},
		&stdout,
		&stderr,
	)
	if err != nil {
		t.Fatalf("execute with --code-root error: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{
		"Blast Radius",
		"2 services (api, worker)",
		"referenced by 2 services (api, worker)",
		"<details>",
		"`api/server.go`",
		"`worker/jobs.py`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n--- output ---\n%s", want, out)
		}
	}

	// Non-existent --code-root returns an error.
	var badOut, badErr bytes.Buffer
	if err := execute([]string{"diff", devDir, prodDir, "--no-git", "--code-root", filepath.Join(root, "nope")}, &badOut, &badErr); err == nil {
		t.Fatalf("expected error for missing --code-root, got nil")
	}
}

func TestDiffCommandBranchesMode(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init", "-b", "dev")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")

	// Mock service code on current branch (for --code-root blast radius).
	write("services/api/db.go", `package api
const maxPool = "DATABASE_POOL_MAX_SIZE"
`)
	write("services/worker/db.py", `POOL = config.get("database.pool.max_size")
`)

	// Branch dev
	write("config/app.toml", "[database.pool]\nmax_size = 25\n[http]\ntimeout = \"5s\"\n")
	write("config/.env", "export API_URL=https://dev.example.com\n")
	runGit("add", ".")
	runGit("commit", "-m", "dev config")

	// Branch staging
	runGit("checkout", "-b", "staging")
	write("config/app.toml", "[database.pool]\nmax_size = 25\n[http]\ntimeout = \"5s\"\n")
	write("config/.env", "export API_URL=https://staging.example.com\n")
	runGit("add", ".")
	runGit("commit", "-m", "staging config")

	// Branch prod (accidental drift on database.pool.max_size and http.timeout)
	runGit("checkout", "-b", "prod")
	write("config/app.toml", "[database.pool]\nmax_size = 3\n[http]\ntimeout = \"60s\"\n")
	write("config/.env", "export API_URL=https://api.example.com\n")
	runGit("add", ".")
	runGit("commit", "-m", "prod config")

	// Return to dev to prove --branches never checks out staging/prod.
	runGit("checkout", "dev")

	servicesRoot := filepath.Join(repo, "services")

	tests := []struct {
		name            string
		args            []string
		wantErr         bool
		wantRiskErr     bool
		wantOutContains []string
	}{
		{
			name: "compare dev staging prod branches with path and code-root",
			args: []string{
				"diff",
				"--branches", "dev,staging,prod",
				"--path", "config",
				"--code-root", servicesRoot,
				"--format", "md",
			},
			wantOutContains: []string{
				"`dev`, `staging`, `prod`",
				"`database.pool.max_size`",
				"`http.timeout`",
				"`API_URL`",
				"2 services (api, worker)",
			},
		},
		{
			name: "branches mode respects fail-on-risk",
			args: []string{
				"diff",
				"--branches", "dev,staging,prod",
				"--path", "config",
				"--fail-on-risk", "70",
				"--format", "table",
			},
			wantErr:         true,
			wantRiskErr:     true,
			wantOutContains: []string{"database.pool.max_size"},
		},
		{
			name:    "single branch returns error",
			args:    []string{"diff", "--branches", "dev"},
			wantErr: true,
		},
		{
			name:    "mixing branches and positional dirs returns error",
			args:    []string{"diff", "--branches", "dev,prod", repo, repo},
			wantErr: true,
		},
		{
			name:    "path without branches returns error",
			args:    []string{"diff", "--path", "config", repo, repo},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := executeInDir(repo, tc.args, &stdout, &stderr)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (stdout: %s)", stdout.String())
				}
				var rErr *riskThresholdError
				if errors.As(err, &rErr) != tc.wantRiskErr {
					t.Errorf("isRiskErr = %v, want %v (err: %v)", errors.As(err, &rErr), tc.wantRiskErr, err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			for _, want := range tc.wantOutContains {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout missing %q\n--- stdout ---\n%s", want, stdout.String())
				}
			}
		})
	}

	if active := runGit("rev-parse", "--abbrev-ref", "HEAD"); active != "dev" {
		t.Errorf("active branch changed to %q, want dev", active)
	}
}

func TestTestInferMutateCommands(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	prodDir := filepath.Join(root, "prod")
	for _, d := range []string{devDir, prodDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(devDir, "app.json"), []byte(`{
		"db": {"host": "dev-db.internal", "sslMode": "require"},
		"http": {"timeout": "500ms"},
		"security": {"tls": {"enabled": true}}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prodDir, "app.json"), []byte(`{
		"db": {"host": "prod-db.internal", "sslMode": "require"},
		"http": {"timeout": "5s"},
		"security": {"tls": {"enabled": true}}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. `driftsieve infer` generates a valid starter YAML file.
	inferredPath := filepath.Join(root, ".driftsieve-tests.yaml")
	var inferOut, inferErr bytes.Buffer
	if err := execute([]string{"infer", devDir, prodDir, "--out", inferredPath}, &inferOut, &inferErr); err != nil {
		t.Fatalf("infer command error: %v", err)
	}
	if !strings.Contains(inferOut.String(), "Wrote") {
		t.Errorf("unexpected infer output: %s", inferOut.String())
	}

	// 2. `driftsieve test` passes on the inferred suite.
	var testOut, testErr bytes.Buffer
	if err := execute([]string{"test", devDir, prodDir, "--rules", inferredPath, "--format", "md"}, &testOut, &testErr); err != nil {
		t.Fatalf("test command error on inferred rules: %v\n%s", err, testOut.String())
	}
	if !strings.Contains(testOut.String(), "DriftSieve Config Test Report") || !strings.Contains(testOut.String(), "**Failed:** 0") {
		t.Errorf("unexpected test output:\n%s", testOut.String())
	}

	// 3. `driftsieve mutate` computes Mutation Score and reports surviving mutants.
	var mutOut, mutErr bytes.Buffer
	if err := execute([]string{"mutate", devDir, prodDir, "--rules", inferredPath, "--format", "table"}, &mutOut, &mutErr); err != nil {
		t.Fatalf("mutate command error: %v", err)
	}
	if !strings.Contains(mutOut.String(), "Mutation Score:") {
		t.Errorf("expected Mutation Score in output:\n%s", mutOut.String())
	}

	// 4. `driftsieve test` exits with checkFailedError when a rule fails.
	failingRules := filepath.Join(root, "failing.yaml")
	if err := os.WriteFile(failingRules, []byte("rules:\n  - name: impossible timeout\n    assert: http.timeout <= 100ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var failOut, failErr bytes.Buffer
	err := execute([]string{"test", devDir, prodDir, "--rules", failingRules}, &failOut, &failErr)
	var checkErr *checkFailedError
	if !errors.As(err, &checkErr) {
		t.Fatalf("expected checkFailedError, got %v", err)
	}

	// 5. `driftsieve mutate --min-score 100` fails when any mutant survives.
	var minOut, minErr bytes.Buffer
	err = execute([]string{"mutate", devDir, prodDir, "--rules", failingRules, "--min-score", "100"}, &minOut, &minErr)
	if !errors.As(err, &checkErr) {
		t.Fatalf("expected checkFailedError for --min-score 100, got %v", err)
	}
}

func TestInferFromGitAndMutateSuggestRulesCLI(t *testing.T) {
	repo := t.TempDir()
	runGit := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(nil, "init", "-b", "main")
	runGit(nil, "config", "user.name", "Test")
	runGit(nil, "config", "user.email", "test@example.com")

	devDir := filepath.Join(repo, "envs", "dev")
	prodDir := filepath.Join(repo, "envs", "prod")
	for _, d := range []string{devDir, prodDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	commits := []struct {
		tls bool
		msg string
	}{
		{true, "baseline"},
		{false, "break tls"},
		{true, `Revert "break tls"`},
		{true, "steady"},
	}
	for i, c := range commits {
		_ = os.WriteFile(filepath.Join(devDir, "app.json"), []byte(`{"security":{"tls":{"enabled":true}},"http":{"timeout":"5s"},"db":{"host":"dev-db-`+string(rune('0'+i))+`"}}`), 0o644)
		tlsStr := "true"
		if !c.tls {
			tlsStr = "false"
		}
		_ = os.WriteFile(filepath.Join(prodDir, "app.json"), []byte(`{"security":{"tls":{"enabled":`+tlsStr+`}},"http":{"timeout":"5s"},"db":{"host":"prod-db-`+string(rune('0'+i))+`"}}`), 0o644)
		runGit(nil, "add", ".")
		ts := base.Add(time.Duration(i) * 24 * time.Hour).Format(time.RFC3339)
		runGit([]string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts}, "commit", "-m", c.msg)
	}

	// 1. `driftsieve infer --from-git --commits 20` outputs annotated YAML.
	var inferOut, inferErr bytes.Buffer
	if err := execute([]string{"infer", devDir, prodDir, "--from-git", "--commits", "20"}, &inferOut, &inferErr); err != nil {
		t.Fatalf("infer --from-git error: %v", err)
	}
	if !strings.Contains(inferOut.String(), "# support:") || !strings.Contains(inferOut.String(), "revert-correlation:") {
		t.Errorf("infer --from-git output missing support/revert-correlation annotations:\n%s", inferOut.String())
	}

	// 2. `driftsieve mutate --suggest-rules` outputs ready-to-paste rules.
	weakRules := filepath.Join(repo, "weak.yaml")
	if err := os.WriteFile(weakRules, []byte("rules:\n  - name: timeout exists\n    assert: http.timeout exists\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mutOut, mutErr bytes.Buffer
	if err := execute([]string{"mutate", devDir, prodDir, "--rules", weakRules, "--suggest-rules", "--format", "md"}, &mutOut, &mutErr); err != nil {
		t.Fatalf("mutate --suggest-rules error: %v", err)
	}
	if !strings.Contains(mutOut.String(), "Suggested Rules to Kill Surviving Mutants") || !strings.Contains(mutOut.String(), "```yaml") {
		t.Errorf("mutate --suggest-rules output missing YAML suggestions:\n%s", mutOut.String())
	}

	// 3. Invalid --commits 0 returns error.
	var badOut, badErr bytes.Buffer
	if err := execute([]string{"infer", devDir, prodDir, "--from-git", "--commits", "0"}, &badOut, &badErr); err == nil {
		t.Fatalf("expected error for --commits 0, got nil")
	}
}
