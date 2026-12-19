package learner

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
)

func gitExec(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	gitExec(t, repo, nil, "init", "-b", "main")
	gitExec(t, repo, nil, "config", "user.name", "Test User")
	gitExec(t, repo, nil, "config", "user.email", "test@example.com")
	return repo
}

func writeRepoFile(t *testing.T, repo, relPath, content string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %q: %v", full, err)
	}
}

func commitAt(t *testing.T, repo, message string, when time.Time) {
	t.Helper()
	gitExec(t, repo, nil, "add", ".")
	ts := when.UTC().Format(time.RFC3339)
	env := []string{
		"GIT_AUTHOR_DATE=" + ts,
		"GIT_COMMITTER_DATE=" + ts,
	}
	gitExec(t, repo, env, "commit", "-m", message)
}

func TestLearnHistoricalVarianceAndChurn(t *testing.T) {
	repo := initTestRepo(t)
	devDir := filepath.Join(repo, "envs", "dev")
	prodDir := filepath.Join(repo, "envs", "prod")

	baseTime := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	// Commit 1: baseline
	// - replicas differs (1 vs 3)
	// - db.pool.maxSize identical (20 vs 20)
	// - cache.ttl identical (60s vs 60s)
	writeRepoFile(t, repo, "envs/dev/app.yaml", "replicas: 1\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 60s\n")
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 3\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 60s\n")
	commitAt(t, repo, "initial configs", baseTime)

	// Commit 2 (+5 days): scale prod replicas, tweak cache.ttl in prod only
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 4\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 120s\n")
	commitAt(t, repo, "scale prod and adjust cache ttl", baseTime.Add(5*24*time.Hour))

	// Commit 3 (+10 days): attempt db.pool.maxSize change in prod -> then quickly reverted
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 4\ndb:\n  pool:\n    maxSize: 5\ncache:\n  ttl: 120s\n")
	commitAt(t, repo, "reduce db pool maxSize in prod", baseTime.Add(10*24*time.Hour))

	// Commit 4 (+10 days + 2 hours -> rapid follow-up + revert): revert db.pool.maxSize back to 20
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 4\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 120s\n")
	commitAt(t, repo, `Revert "reduce db pool maxSize in prod"`, baseTime.Add(10*24*time.Hour+2*time.Hour))

	// Commit 5 (+15 days): align cache.ttl across envs
	writeRepoFile(t, repo, "envs/dev/app.yaml", "replicas: 1\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 120s\n")
	commitAt(t, repo, "align dev cache ttl", baseTime.Add(15*24*time.Hour))

	// Commit 6 (+15 days + 6 hours -> rapid follow-up + hotfix): hotfix db.pool.maxSize in both envs to 25
	writeRepoFile(t, repo, "envs/dev/app.yaml", "replicas: 1\ndb:\n  pool:\n    maxSize: 25\ncache:\n  ttl: 120s\n")
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 4\ndb:\n  pool:\n    maxSize: 25\ncache:\n  ttl: 120s\n")
	commitAt(t, repo, "hotfix: bump db pool maxSize to 25", baseTime.Add(15*24*time.Hour+6*time.Hour))

	// Commit 7 (+15 days + 12 hours -> rapid follow-up after commit 6): revert hotfix back to 20
	writeRepoFile(t, repo, "envs/dev/app.yaml", "replicas: 1\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 120s\n")
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 4\ndb:\n  pool:\n    maxSize: 20\ncache:\n  ttl: 120s\n")
	commitAt(t, repo, "rollback db pool hotfix", baseTime.Add(15*24*time.Hour+12*time.Hour))

	// Now introduce uncommitted drift in prod for db.pool.maxSize and cache.ttl.
	writeRepoFile(t, repo, "envs/prod/app.yaml", "replicas: 5\ndb:\n  pool:\n    maxSize: 3\ncache:\n  ttl: 300s\n")

	diffRes, err := differ.CompareDirs([]string{devDir, prodDir})
	if err != nil {
		t.Fatalf("CompareDirs error: %v", err)
	}

	got, err := Learn([]string{devDir, prodDir}, diffRes.Diffs, Options{HistoryLimit: 50})
	if err != nil {
		t.Fatalf("Learn error: %v", err)
	}
	if !got.Available {
		t.Fatalf("expected Learn result to be Available=true")
	}
	if got.CommitsSampled != 7 {
		t.Fatalf("CommitsSampled = %d, want 7", got.CommitsSampled)
	}

	tests := []struct {
		key               string
		wantTotal         int
		wantDiffered      int
		wantVariance      float64
		wantReverts       int
		wantHotfixes      int
		wantRapidMin      int
		wantClass         Classification
		expectedPriorFlag bool
	}{
		{
			key:               "replicas",
			wantTotal:         7,
			wantDiffered:      7,
			wantVariance:      1.0,
			wantReverts:       0,
			wantHotfixes:      0,
			wantRapidMin:      0,
			wantClass:         ClassExpected,
			expectedPriorFlag: true,
		},
		{
			key:               "db.pool.maxSize",
			wantTotal:         7,
			wantDiffered:      1, // only commit 3 differed; commits 1,2,4,5,6,7 matched
			wantVariance:      1.0 / 7.0,
			wantReverts:       2, // commit 4 (Revert) + commit 7 (rollback)
			wantHotfixes:      1, // commit 6 (hotfix)
			wantRapidMin:      2, // commit 3->4 (2h) and commit 6->7 (6h)
			wantClass:         ClassAccidentalDrift,
			expectedPriorFlag: false,
		},
		{
			key:               "cache.ttl",
			wantTotal:         7,
			wantDiffered:      3, // commits 2,3,4 differed; commits 1,5,6,7 matched
			wantVariance:      3.0 / 7.0,
			wantReverts:       0,
			wantHotfixes:      0,
			wantRapidMin:      0,
			wantClass:         ClassSuspicious,
			expectedPriorFlag: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			h := got.Lookup("app.yaml", tc.key)
			if h == nil {
				t.Fatalf("missing history for %q", tc.key)
			}
			if h.TotalSamples != tc.wantTotal {
				t.Errorf("TotalSamples = %d, want %d", h.TotalSamples, tc.wantTotal)
			}
			if h.DifferedSamples != tc.wantDiffered {
				t.Errorf("DifferedSamples = %d, want %d", h.DifferedSamples, tc.wantDiffered)
			}
			if math.Abs(h.VarianceRatio-tc.wantVariance) > 0.001 {
				t.Errorf("VarianceRatio = %.4f, want %.4f", h.VarianceRatio, tc.wantVariance)
			}
			if h.RevertCount != tc.wantReverts {
				t.Errorf("RevertCount = %d, want %d", h.RevertCount, tc.wantReverts)
			}
			if h.HotfixCount != tc.wantHotfixes {
				t.Errorf("HotfixCount = %d, want %d", h.HotfixCount, tc.wantHotfixes)
			}
			if h.RapidFollowUpCount < tc.wantRapidMin {
				t.Errorf("RapidFollowUpCount = %d, want >= %d", h.RapidFollowUpCount, tc.wantRapidMin)
			}
			cls := Classify(h, tc.expectedPriorFlag, 40)
			if cls != tc.wantClass {
				t.Errorf("Classify = %q, want %q", cls, tc.wantClass)
			}
		})
	}
}

func TestLearnHistoryLimit(t *testing.T) {
	repo := initTestRepo(t)
	devDir := filepath.Join(repo, "envs", "dev")
	prodDir := filepath.Join(repo, "envs", "prod")
	baseTime := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)

	for i := 1; i <= 6; i++ {
		writeRepoFile(t, repo, "envs/dev/app.yaml", fmt.Sprintf("replicas: %d\n", i))
		writeRepoFile(t, repo, "envs/prod/app.yaml", fmt.Sprintf("replicas: %d\n", i+10))
		commitAt(t, repo, fmt.Sprintf("commit %d", i), baseTime.Add(time.Duration(i)*72*time.Hour))
	}

	diffRes, err := differ.CompareDirs([]string{devDir, prodDir})
	if err != nil {
		t.Fatal(err)
	}

	got, err := Learn([]string{devDir, prodDir}, diffRes.Diffs, Options{HistoryLimit: 3})
	if err != nil {
		t.Fatalf("Learn error: %v", err)
	}
	if !got.Available {
		t.Fatalf("expected Available=true")
	}
	if got.CommitsSampled != 3 {
		t.Errorf("CommitsSampled = %d, want 3", got.CommitsSampled)
	}
	h := got.Lookup("app.yaml", "replicas")
	if h == nil || h.TotalSamples != 3 || h.DifferedSamples != 3 {
		t.Errorf("unexpected KeyHistory for replicas: %#v", h)
	}
}

func TestLearnGracefulDegradation(t *testing.T) {
	tests := []struct {
		name           string
		setup          func(t *testing.T) (dirs []string, diffs []differ.Diff)
		wantAvailable  bool
		wantShallow    bool
		wantSufficient bool
	}{
		{
			name: "non-git directory degrades gracefully",
			setup: func(t *testing.T) ([]string, []differ.Diff) {
				root := t.TempDir()
				devDir := filepath.Join(root, "dev")
				prodDir := filepath.Join(root, "prod")
				writeRepoFile(t, root, "dev/app.yaml", "timeout: 5s\n")
				writeRepoFile(t, root, "prod/app.yaml", "timeout: 60s\n")
				res, err := differ.CompareDirs([]string{devDir, prodDir})
				if err != nil {
					t.Fatal(err)
				}
				return []string{devDir, prodDir}, res.Diffs
			},
			wantAvailable:  false,
			wantShallow:    false,
			wantSufficient: false,
		},
		{
			name: "single commit repo marks shallow and insufficient history",
			setup: func(t *testing.T) ([]string, []differ.Diff) {
				repo := initTestRepo(t)
				devDir := filepath.Join(repo, "envs", "dev")
				prodDir := filepath.Join(repo, "envs", "prod")
				writeRepoFile(t, repo, "envs/dev/app.yaml", "timeout: 5s\n")
				writeRepoFile(t, repo, "envs/prod/app.yaml", "timeout: 60s\n")
				commitAt(t, repo, "only commit", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
				res, err := differ.CompareDirs([]string{devDir, prodDir})
				if err != nil {
					t.Fatal(err)
				}
				return []string{devDir, prodDir}, res.Diffs
			},
			wantAvailable:  true,
			wantShallow:    true,
			wantSufficient: false,
		},
		{
			name: "two commit repo still has insufficient history (requires at least 3)",
			setup: func(t *testing.T) ([]string, []differ.Diff) {
				repo := initTestRepo(t)
				devDir := filepath.Join(repo, "envs", "dev")
				prodDir := filepath.Join(repo, "envs", "prod")
				writeRepoFile(t, repo, "envs/dev/app.yaml", "timeout: 5s\n")
				writeRepoFile(t, repo, "envs/prod/app.yaml", "timeout: 60s\n")
				commitAt(t, repo, "commit 1", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
				writeRepoFile(t, repo, "envs/prod/app.yaml", "timeout: 30s\n")
				commitAt(t, repo, "commit 2", time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC))
				res, err := differ.CompareDirs([]string{devDir, prodDir})
				if err != nil {
					t.Fatal(err)
				}
				return []string{devDir, prodDir}, res.Diffs
			},
			wantAvailable:  true,
			wantShallow:    true,
			wantSufficient: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dirs, diffs := tc.setup(t)
			got, err := Learn(dirs, diffs, Options{HistoryLimit: 100})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Available != tc.wantAvailable {
				t.Errorf("Available = %v, want %v", got.Available, tc.wantAvailable)
			}
			if got.Shallow != tc.wantShallow {
				t.Errorf("Shallow = %v, want %v", got.Shallow, tc.wantShallow)
			}
			h := got.Lookup("app.yaml", "timeout")
			if h.HasSufficientHistory() != tc.wantSufficient {
				t.Errorf("HasSufficientHistory() = %v, want %v", h.HasSufficientHistory(), tc.wantSufficient)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	tests := []struct {
		name          string
		hist          *KeyHistory
		expectedPrior bool
		baseScore     int
		want          Classification
	}{
		{
			name:          "high historical variance overrides non-expected prior",
			hist:          &KeyHistory{TotalSamples: 10, DifferedSamples: 9, VarianceRatio: 0.9},
			expectedPrior: false,
			baseScore:     70,
			want:          ClassExpected,
		},
		{
			name:          "low historical variance flags accidental drift even on low prior",
			hist:          &KeyHistory{TotalSamples: 12, DifferedSamples: 0, VarianceRatio: 0.0},
			expectedPrior: false,
			baseScore:     30,
			want:          ClassAccidentalDrift,
		},
		{
			name:          "moderate historical variance flags suspicious",
			hist:          &KeyHistory{TotalSamples: 10, DifferedSamples: 5, VarianceRatio: 0.5},
			expectedPrior: false,
			baseScore:     40,
			want:          ClassSuspicious,
		},
		{
			name:          "insufficient history (2 samples) does not override high-risk key to EXPECTED",
			hist:          &KeyHistory{TotalSamples: 2, DifferedSamples: 2, VarianceRatio: 1.0},
			expectedPrior: false,
			baseScore:     80,
			want:          ClassAccidentalDrift,
		},
		{
			name:          "insufficient history (1 sample) falls back to v1 expected prior",
			hist:          &KeyHistory{TotalSamples: 1, DifferedSamples: 0, VarianceRatio: 0.0},
			expectedPrior: true,
			baseScore:     12,
			want:          ClassExpected,
		},
		{
			name:          "nil history falls back to v1 high score drift",
			hist:          nil,
			expectedPrior: false,
			baseScore:     80,
			want:          ClassAccidentalDrift,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.hist, tc.expectedPrior, tc.baseScore)
			if got != tc.want {
				t.Errorf("Classify = %q, want %q", got, tc.want)
			}
		})
	}
}
