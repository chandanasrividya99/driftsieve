package parser

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeTestRepoFile(t *testing.T, repo, rel, content string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %q: %v", full, err)
	}
}

func setupMultiBranchRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runTestGit(t, repo, "init", "-b", "dev")
	runTestGit(t, repo, "config", "user.name", "Test")
	runTestGit(t, repo, "config", "user.email", "test@example.com")

	// Branch: dev
	writeTestRepoFile(t, repo, "config/app.toml", "[http]\ntimeout = \"5s\"\n[database.pool]\nmax_size = 25\n")
	writeTestRepoFile(t, repo, "config/.env", "API_URL=https://dev.example.com\nLOG_LEVEL=debug\n")
	writeTestRepoFile(t, repo, "root.yaml", "replicas: 1\n")
	writeTestRepoFile(t, repo, ".github/workflows/ci.yml", "name: CI\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "dev config")

	// Branch: staging
	runTestGit(t, repo, "checkout", "-b", "staging")
	writeTestRepoFile(t, repo, "config/app.toml", "[http]\ntimeout = \"5s\"\n[database.pool]\nmax_size = 25\n")
	writeTestRepoFile(t, repo, "config/.env", "API_URL=https://staging.example.com\nLOG_LEVEL=info\n")
	writeTestRepoFile(t, repo, "root.yaml", "replicas: 2\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "staging config")

	// Branch: prod
	runTestGit(t, repo, "checkout", "-b", "prod")
	writeTestRepoFile(t, repo, "config/app.toml", "[http]\ntimeout = \"60s\"\n[database.pool]\nmax_size = 3\n")
	writeTestRepoFile(t, repo, "config/.env", "API_URL=https://api.example.com\nLOG_LEVEL=warn\n")
	writeTestRepoFile(t, repo, "root.yaml", "replicas: 5\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "prod config")

	// Switch back to dev and create an uncommitted dirty file to ensure LoadBranch doesn't touch working tree.
	runTestGit(t, repo, "checkout", "dev")
	writeTestRepoFile(t, repo, "UNTRACKED.txt", "keep me untouched")

	return repo
}

func TestLoadBranch(t *testing.T) {
	repo := setupMultiBranchRepo(t)

	tests := []struct {
		name      string
		workDir   string
		branch    string
		subdir    string
		wantFiles map[string]map[string]string
		wantErr   bool
	}{
		{
			name:    "load dev branch with subdir",
			workDir: repo,
			branch:  "dev",
			subdir:  "config",
			wantFiles: map[string]map[string]string{
				"app.toml": {"http.timeout": "5s", "database.pool.max_size": "25"},
				".env":     {"API_URL": "https://dev.example.com", "LOG_LEVEL": "debug"},
			},
		},
		{
			name:    "load prod branch with subdir while checked out on dev",
			workDir: repo,
			branch:  "prod",
			subdir:  "config",
			wantFiles: map[string]map[string]string{
				"app.toml": {"http.timeout": "60s", "database.pool.max_size": "3"},
				".env":     {"API_URL": "https://api.example.com", "LOG_LEVEL": "warn"},
			},
		},
		{
			name:    "load staging branch from repo root skips hidden dirs like .github",
			workDir: repo,
			branch:  "staging",
			subdir:  "",
			wantFiles: map[string]map[string]string{
				"config/app.toml": {"http.timeout": "5s", "database.pool.max_size": "25"},
				"config/.env":     {"API_URL": "https://staging.example.com", "LOG_LEVEL": "info"},
				"root.yaml":       {"replicas": "2"},
			},
		},
		{
			name:    "missing branch returns error",
			workDir: repo,
			branch:  "nonexistent",
			subdir:  "config",
			wantErr: true,
		},
		{
			name:    "escaping subdir returns error",
			workDir: repo,
			branch:  "dev",
			subdir:  "../outside",
			wantErr: true,
		},
		{
			name:    "non-git directory returns error",
			workDir: t.TempDir(),
			branch:  "dev",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadBranch(tc.workDir, tc.branch, tc.subdir)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (%#v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Name != tc.branch {
				t.Errorf("EnvConfig.Name = %q, want %q", got.Name, tc.branch)
			}
			if !reflect.DeepEqual(got.Files, tc.wantFiles) {
				t.Errorf("EnvConfig.Files\ngot:  %#v\nwant: %#v", got.Files, tc.wantFiles)
			}
		})
	}

	// Verify working tree and active branch were untouched.
	if active := runTestGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD"); active != "dev" {
		t.Errorf("active branch changed to %q, want dev", active)
	}
	if _, err := os.Stat(filepath.Join(repo, "UNTRACKED.txt")); err != nil {
		t.Errorf("untracked file should still exist: %v", err)
	}
}
