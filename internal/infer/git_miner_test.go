package infer

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

func runGitTest(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func writeGitFile(t *testing.T, repo, rel, content string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitGitAt(t *testing.T, repo, msg string, when time.Time) {
	t.Helper()
	runGitTest(t, repo, nil, "add", ".")
	ts := when.UTC().Format(time.RFC3339)
	runGitTest(t, repo, []string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts}, "commit", "-m", msg)
}

func TestInferFromGitSupportAndRevertCorrelation(t *testing.T) {
	repo := t.TempDir()
	runGitTest(t, repo, nil, "init", "-b", "main")
	runGitTest(t, repo, nil, "config", "user.name", "Test")
	runGitTest(t, repo, nil, "config", "user.email", "test@example.com")

	devDir := filepath.Join(repo, "envs", "dev")
	prodDir := filepath.Join(repo, "envs", "prod")
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	writeEnvs := func(prodTLS bool, prodPool int, devHost, prodHost string) {
		writeGitFile(t, repo, "envs/dev/app.yaml", fmt.Sprintf("security:\n  tls:\n    enabled: true\ndb:\n  host: %s\n  pool:\n    maxSize: 25\n", devHost))
		writeGitFile(t, repo, "envs/prod/app.yaml", fmt.Sprintf("security:\n  tls:\n    enabled: %t\ndb:\n  host: %s\n  pool:\n    maxSize: %d\n", prodTLS, prodHost, prodPool))
	}

	// Build 10 commits:
	// - db.host is unique in 10/10 commits (100% support, 0.00 revert correlation)
	// - security.tls.enabled == true in prod holds in 8/10 commits (80% support):
	//   violated at commit 3 (reverted at commit 4) and violated at commit 7 (hotfix at commit 8) -> 2/2 episodes = 1.00 revert correlation!
	// - db.pool.maxSize consistent (25) in 9/10 commits (90% support):
	//   violated at commit 5 and fixed by normal commit 6 (no revert keyword) -> 0/1 = 0.00 revert correlation!
	steps := []struct {
		tls  bool
		pool int
		msg  string
	}{
		{true, 25, "commit 1: baseline"},
		{true, 25, "commit 2: adjust dev host"},
		{false, 25, "commit 3: disable tls in prod"},
		{true, 25, `Revert "commit 3: disable tls in prod"`},
		{true, 5, "commit 5: shrink prod pool"},
		{true, 25, "commit 6: restore prod pool"},
		{false, 25, "commit 7: accidentally drop tls"},
		{true, 25, "hotfix: re-enable tls in prod"},
		{true, 25, "commit 9: steady state"},
		{true, 25, "commit 10: steady state"},
	}

	for i, st := range steps {
		writeEnvs(st.tls, st.pool, fmt.Sprintf("dev-db-%d.internal", i), fmt.Sprintf("prod-db-%d.internal", i))
		commitGitAt(t, repo, st.msg, base.Add(time.Duration(i)*24*time.Hour))
	}

	res, err := InferFromGit([]string{devDir, prodDir}, GitMineOptions{Commits: 50})
	if err != nil {
		t.Fatalf("InferFromGit error: %v", err)
	}
	if res.CommitsSampled != 10 {
		t.Fatalf("CommitsSampled = %d, want 10", res.CommitsSampled)
	}

	byAssert := make(map[string]MinedRule, len(res.Rules))
	for _, r := range res.Rules {
		byAssert[r.Rule.Assert] = r
	}

	tests := []struct {
		name               string
		wantAssert         string
		wantSupport        float64
		wantRevertCorr     float64
	}{
		{
			name:           "tls enabled has 80% support and 1.00 revert correlation",
			wantAssert:     "security.tls.enabled == true",
			wantSupport:    80.0,
			wantRevertCorr: 1.00,
		},
		{
			name:           "db.host unique has 100% support and 0.00 revert correlation",
			wantAssert:     "unique(db.host) across envs",
			wantSupport:    100.0,
			wantRevertCorr: 0.00,
		},
		{
			name:           "db.pool.maxSize same has 90% support and 0.00 revert correlation",
			wantAssert:     "same(db.pool.maxSize) across envs",
			wantSupport:    90.0,
			wantRevertCorr: 0.00,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := byAssert[tc.wantAssert]
			if !ok {
				t.Fatalf("missing mined rule %q; got: %#v", tc.wantAssert, res.Rules)
			}
			if math.Abs(got.Support-tc.wantSupport) > 0.1 {
				t.Errorf("Support = %.1f%%, want %.1f%%", got.Support, tc.wantSupport)
			}
			if math.Abs(got.RevertCorrelation-tc.wantRevertCorr) > 0.01 {
				t.Errorf("RevertCorrelation = %.2f, want %.2f (violations=%d, reverted=%d)",
					got.RevertCorrelation, tc.wantRevertCorr, got.Violations, got.RevertedEpisodes)
			}
		})
	}

	// Verify annotated YAML output includes `# support: ... | revert-correlation: ...` and parses cleanly.
	annotated, err := FormatAnnotatedYAML(res)
	if err != nil {
		t.Fatalf("FormatAnnotatedYAML error: %v", err)
	}
	yamlStr := string(annotated)
	if !strings.Contains(yamlStr, "# support: 80% | revert-correlation: 1.00") {
		t.Errorf("annotated YAML missing expected comment:\n%s", yamlStr)
	}
	if _, err := spec.ParseBytes(annotated); err != nil {
		t.Fatalf("annotated YAML failed spec.ParseBytes: %v\n%s", err, yamlStr)
	}

	// Verify --commits limit works.
	limited, err := InferFromGit([]string{devDir, prodDir}, GitMineOptions{Commits: 4})
	if err != nil {
		t.Fatalf("InferFromGit(limit=4) error: %v", err)
	}
	if limited.CommitsSampled != 4 {
		t.Errorf("CommitsSampled = %d, want 4", limited.CommitsSampled)
	}
}

func TestInferFromGitErrors(t *testing.T) {
	nonGit := t.TempDir()
	d1 := filepath.Join(nonGit, "dev")
	d2 := filepath.Join(nonGit, "prod")
	_ = os.MkdirAll(d1, 0o755)
	_ = os.MkdirAll(d2, 0o755)

	if _, err := InferFromGit([]string{d1, d2}, GitMineOptions{Commits: 10}); err == nil {
		t.Fatalf("expected error outside git repository, got nil")
	}
	if _, err := InferFromGit([]string{d1}, GitMineOptions{Commits: 10}); err == nil {
		t.Fatalf("expected error for <2 directories, got nil")
	}
}
