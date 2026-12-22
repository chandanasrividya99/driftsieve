package infer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/chandanasrividya99/driftsieve/internal/eval"
	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

const (
	// DefaultGitCommits is the default number of historical git commits inspected by --from-git.
	DefaultGitCommits = 100
	// DefaultMinSupport is the minimum historical support percentage (0..100) for a mined rule.
	DefaultMinSupport = 70.0
)

// GitMineOptions configures Daikon-style git history invariant mining.
type GitMineOptions struct {
	// WorkDir optionally overrides the working directory used to locate the git repo.
	// Defaults to dirs[0] when empty.
	WorkDir string
	// Commits caps the number of commits touching the target env dirs to inspect.
	// Defaults to DefaultGitCommits when <= 0.
	Commits int
	// MinSupport filters out candidate invariants below this historical support percentage.
	// Defaults to DefaultMinSupport when <= 0.
	MinSupport float64
}

// MinedRule pairs an inferred rule with its historical support and revert correlation metrics.
type MinedRule struct {
	Rule              spec.Rule `json:"rule"`
	Support           float64   `json:"support"`           // 0..100 percentage
	HeldCommits       int       `json:"heldCommits"`
	TotalCommits      int       `json:"totalCommits"`
	RevertCorrelation float64   `json:"revertCorrelation"` // 0..1 fraction of violation episodes linked to reverts/hotfixes
	Violations        int       `json:"violations"`
	RevertedEpisodes  int       `json:"revertedEpisodes"`
}

// GitMineResult holds all invariants mined across historical commits.
type GitMineResult struct {
	CommitsSampled int         `json:"commitsSampled"`
	Rules          []MinedRule `json:"rules"`
}

type gitCommit struct {
	Hash         string
	Timestamp    time.Time
	Subject      string
	ChangedFiles map[string]struct{}
}

// InferFromGit walks git history across the target environment directories, generates candidate
// invariants, evaluates them at every sampled commit, and computes Support (%) and Revert Correlation.
func InferFromGit(dirs []string, opts GitMineOptions) (*GitMineResult, error) {
	if len(dirs) < 2 {
		return nil, fmt.Errorf("at least 2 environment directories are required, got %d", len(dirs))
	}

	limit := opts.Commits
	if limit <= 0 {
		limit = DefaultGitCommits
	}
	minSupport := opts.MinSupport
	if minSupport <= 0 {
		minSupport = DefaultMinSupport
	}

	probeDir := opts.WorkDir
	if probeDir == "" {
		probeDir = dirs[0]
	}
	absProbe, err := filepath.Abs(probeDir)
	if err != nil {
		return nil, fmt.Errorf("resolve working directory %q: %w", probeDir, err)
	}
	repoRoot, err := findGitRepoRoot(absProbe)
	if err != nil {
		return nil, fmt.Errorf("locate git repository from %q: %w", probeDir, err)
	}

	envRelDirs := make([]string, len(dirs))
	envNames := make([]string, len(dirs))
	for i, d := range dirs {
		absDir, err := filepath.Abs(d)
		if err != nil {
			return nil, fmt.Errorf("resolve environment directory %q: %w", d, err)
		}
		if resolved, err := filepath.EvalSymlinks(absDir); err == nil {
			absDir = resolved
		}
		rel, err := filepath.Rel(repoRoot, absDir)
		if err != nil || strings.HasPrefix(rel, "..") {
			return nil, fmt.Errorf("environment directory %q is outside git repository %q", d, repoRoot)
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			relSlash = ""
		}
		envRelDirs[i] = relSlash
		envNames[i] = filepath.Base(filepath.Clean(d))
	}

	commits, err := listGitCommits(repoRoot, envRelDirs, limit)
	if err != nil {
		return nil, fmt.Errorf("list git history: %w", err)
	}
	if len(commits) == 0 {
		return nil, fmt.Errorf("no git commits found touching target directories")
	}

	// Reverse into chronological order (oldest -> newest).
	for i, j := 0, len(commits)-1; i < j; i, j = i+1, j-1 {
		commits[i], commits[j] = commits[j], commits[i]
	}

	// Reconstruct EnvConfig snapshots at each commit incrementally.
	snapshots, err := buildSnapshots(repoRoot, envNames, envRelDirs, commits)
	if err != nil {
		return nil, err
	}

	// Collect candidate invariants across all historical snapshots.
	candidates := collectCandidates(snapshots)

	mined := make([]MinedRule, 0, len(candidates))
	for _, cand := range candidates {
		m, ok := scoreCandidateOverHistory(cand, snapshots, commits)
		if !ok {
			continue
		}
		if m.Support < minSupport && !(m.RevertCorrelation > 0 && m.Support >= 50.0) {
			continue
		}
		mined = append(mined, m)
	}

	mined = deduplicateMinedRules(mined)

	sort.Slice(mined, func(i, j int) bool {
		if mined[i].RevertCorrelation != mined[j].RevertCorrelation {
			return mined[i].RevertCorrelation > mined[j].RevertCorrelation
		}
		if mined[i].Support != mined[j].Support {
			return mined[i].Support > mined[j].Support
		}
		return mined[i].Rule.Name < mined[j].Rule.Name
	})

	return &GitMineResult{
		CommitsSampled: len(commits),
		Rules:          mined,
	}, nil
}

// FormatAnnotatedYAML renders a GitMineResult as valid YAML with support and revert-correlation comments.
func FormatAnnotatedYAML(res *GitMineResult) ([]byte, error) {
	if res == nil {
		return nil, fmt.Errorf("cannot format nil git mine result")
	}

	var buf bytes.Buffer
	buf.WriteString("version: 1\n")
	if len(res.Rules) == 0 {
		buf.WriteString("rules: []\n")
		return buf.Bytes(), nil
	}

	buf.WriteString("rules:\n")
	for _, m := range res.Rules {
		fmt.Fprintf(&buf, "  # support: %.0f%% | revert-correlation: %.2f\n",
			math.Round(m.Support), m.RevertCorrelation)
		fmt.Fprintf(&buf, "  - name: %s\n", yamlScalar(m.Rule.Name))
		if m.Rule.File != "" {
			fmt.Fprintf(&buf, "    file: %s\n", yamlScalar(m.Rule.File))
		}
		if m.Rule.Where != "" {
			fmt.Fprintf(&buf, "    where: %s\n", yamlScalar(m.Rule.Where))
		}
		fmt.Fprintf(&buf, "    assert: %s\n", yamlScalar(m.Rule.Assert))
	}
	return buf.Bytes(), nil
}

func yamlScalar(s string) string {
	node := &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: s,
	}
	out, err := yaml.Marshal(node)
	if err != nil {
		return strconv.Quote(s)
	}
	return strings.TrimSpace(string(out))
}

func buildSnapshots(repoRoot string, envNames, envRelDirs []string, commits []gitCommit) ([][]*parser.EnvConfig, error) {
	snapshots := make([][]*parser.EnvConfig, len(commits))

	// Initialize snapshot 0 using git ls-tree for each env directory at commits[0].
	snap0 := make([]*parser.EnvConfig, len(envRelDirs))
	for envIdx, relDir := range envRelDirs {
		files, err := loadEnvAtCommit(repoRoot, commits[0].Hash, relDir)
		if err != nil {
			return nil, fmt.Errorf("load env %q at commit %s: %w", envNames[envIdx], commits[0].Hash, err)
		}
		snap0[envIdx] = &parser.EnvConfig{
			Name:  envNames[envIdx],
			Dir:   relDir,
			Files: files,
		}
	}
	snapshots[0] = snap0

	// Incrementally update only changed files for commits 1..M-1.
	for i := 1; i < len(commits); i++ {
		prev := snapshots[i-1]
		curr := make([]*parser.EnvConfig, len(envRelDirs))
		for envIdx, relDir := range envRelDirs {
			filesCopy := make(map[string]map[string]string, len(prev[envIdx].Files))
			for f, kv := range prev[envIdx].Files {
				filesCopy[f] = kv
			}

			prefix := ""
			if relDir != "" {
				prefix = relDir + "/"
			}
			for changedPath := range commits[i].ChangedFiles {
				relFile := changedPath
				if prefix != "" {
					if !strings.HasPrefix(changedPath, prefix) {
						continue
					}
					relFile = strings.TrimPrefix(changedPath, prefix)
				}
				if hasHiddenDir(relFile) || !parser.SupportedExtension(relFile) {
					continue
				}
				kv := loadParsedFileAtCommit(repoRoot, commits[i].Hash, changedPath, relFile)
				if kv == nil {
					delete(filesCopy, relFile)
				} else {
					filesCopy[relFile] = kv
				}
			}

			curr[envIdx] = &parser.EnvConfig{
				Name:  envNames[envIdx],
				Dir:   relDir,
				Files: filesCopy,
			}
		}
		snapshots[i] = curr
	}

	return snapshots, nil
}

func collectCandidates(snapshots [][]*parser.EnvConfig) []spec.Rule {
	type ruleKey struct {
		file   string
		where  string
		assert string
	}
	seen := make(map[ruleKey]struct{})
	var candidates []spec.Rule

	add := func(r spec.Rule) {
		k := ruleKey{file: r.File, where: r.Where, assert: r.Assert}
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		candidates = append(candidates, r)
	}

	// Track keys observed across history to also propose existence invariants for keys that ever go missing.
	keyPresentCommits := make(map[string]int)
	keyMissingCommits := make(map[string]int)

	for _, snap := range snapshots {
		suite, err := Infer(snap)
		if err == nil {
			for _, r := range suite.Rules {
				add(r)
			}
		}

		// Track per-key presence across all envs in this snapshot.
		snapKeys := make(map[string]int)
		for _, env := range snap {
			envKeys := make(map[string]struct{})
			for _, kv := range env.Files {
				for k := range kv {
					if isBoilerplateKey(k) {
						continue
					}
					envKeys[k] = struct{}{}
				}
			}
			for k := range envKeys {
				snapKeys[k]++
			}
		}
		for k, count := range snapKeys {
			if count == len(snap) {
				keyPresentCommits[k]++
			} else {
				keyMissingCommits[k]++
			}
		}
	}

	// Propose `<key> exists` for keys that existed in all envs in some commits and went missing in others.
	var existKeys []string
	for k := range keyMissingCommits {
		if keyPresentCommits[k] > 0 {
			existKeys = append(existKeys, k)
		}
	}
	sort.Strings(existKeys)
	for _, k := range existKeys {
		add(spec.Rule{
			Name:   fmt.Sprintf("%s exists across envs", k),
			Assert: fmt.Sprintf("%s exists", k),
		})
	}

	return candidates
}

func scoreCandidateOverHistory(rule spec.Rule, snapshots [][]*parser.EnvConfig, commits []gitCommit) (MinedRule, bool) {
	n := len(snapshots)
	applicable := make([]bool, n)
	held := make([]bool, n)
	totalApplicable := 0
	totalHeld := 0

	suite := &spec.Suite{Rules: []spec.Rule{rule}}
	for i, snap := range snapshots {
		res, err := eval.EvaluateSuite(suite, snap)
		if err != nil || res.Total == 0 {
			continue
		}
		applicable[i] = true
		totalApplicable++
		if res.Failed == 0 {
			held[i] = true
			totalHeld++
		}
	}

	if totalApplicable == 0 {
		return MinedRule{}, false
	}

	support := (float64(totalHeld) / float64(totalApplicable)) * 100.0

	// Identify contiguous violation episodes and measure how often they coincide with revert/hotfix commits.
	violations := 0
	revertedEpisodes := 0
	for i := 0; i < n; i++ {
		if !applicable[i] || held[i] {
			continue
		}
		// Start of a violation episode.
		start := i
		end := i
		for end+1 < n && (!applicable[end+1] || !held[end+1]) {
			if applicable[end+1] && !held[end+1] {
				end++
			} else {
				break
			}
		}
		violations++

		correlated := false
		// Check commits inside the violation episode itself (e.g. a hotfix commit).
		for j := start; j <= end; j++ {
			if isRevertOrHotfix(commits[j].Subject) {
				correlated = true
				break
			}
		}
		// Check restoring/subsequent commits immediately following the violation episode.
		if !correlated {
			lookaheadEnd := end + 2
			if lookaheadEnd >= n {
				lookaheadEnd = n - 1
			}
			for j := end + 1; j <= lookaheadEnd; j++ {
				if isRevertOrHotfix(commits[j].Subject) {
					correlated = true
					break
				}
			}
		}
		if correlated {
			revertedEpisodes++
		}
		i = end
	}

	revertCorr := 0.0
	if violations > 0 {
		revertCorr = float64(revertedEpisodes) / float64(violations)
	}

	return MinedRule{
		Rule:              rule,
		Support:           support,
		HeldCommits:       totalHeld,
		TotalCommits:      totalApplicable,
		RevertCorrelation: revertCorr,
		Violations:        violations,
		RevertedEpisodes:  revertedEpisodes,
	}, true
}

// deduplicateMinedRules keeps the highest-value invariant per (file, where, targetKey)
// so a single key doesn't emit both `same(k)` and redundant weaker `k >= min` / `k exists` rules.
func deduplicateMinedRules(rules []MinedRule) []MinedRule {
	type groupKey struct {
		file  string
		where string
		key   string
	}

	best := make(map[groupKey]MinedRule, len(rules))
	var order []groupKey

	for _, m := range rules {
		gk := groupKey{
			file:  m.Rule.File,
			where: m.Rule.Where,
			key:   extractAssertKey(m.Rule.Assert),
		}
		cur, exists := best[gk]
		if !exists {
			best[gk] = m
			order = append(order, gk)
			continue
		}
		if isBetterMinedRule(m, cur) {
			best[gk] = m
		}
	}

	out := make([]MinedRule, 0, len(order))
	for _, gk := range order {
		out = append(out, best[gk])
	}
	return out
}

func isBetterMinedRule(a, b MinedRule) bool {
	if a.RevertCorrelation != b.RevertCorrelation {
		return a.RevertCorrelation > b.RevertCorrelation
	}
	specA := assertSpecificity(a.Rule.Assert)
	specB := assertSpecificity(b.Rule.Assert)
	// Prefer a stronger/more specific invariant (e.g. same(k) at 90% over loosened k >= outlier at 100%)
	// whenever both achieve strong historical support (>= 80%).
	if specA != specB && a.Support >= 80.0 && b.Support >= 80.0 {
		return specA > specB
	}
	if math.Abs(a.Support-b.Support) > 0.5 {
		return a.Support > b.Support
	}
	return specA > specB
}

func assertSpecificity(assert string) int {
	lower := strings.ToLower(assert)
	switch {
	case strings.Contains(lower, "=="):
		return 5
	case strings.HasPrefix(lower, "same("):
		return 4
	case strings.HasPrefix(lower, "unique("):
		return 4
	case strings.Contains(lower, "between"):
		return 4
	case strings.Contains(lower, ">=") || strings.Contains(lower, "<="):
		return 3
	case strings.HasSuffix(lower, " exists"):
		return 2
	default:
		return 1
	}
}

func extractAssertKey(assert string) string {
	trimmed := strings.TrimSpace(assert)
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"unique(", "same("} {
		if strings.HasPrefix(lower, prefix) {
			if end := strings.IndexByte(trimmed, ')'); end > len(prefix) {
				return strings.TrimSpace(trimmed[len(prefix):end])
			}
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) > 0 {
		return fields[0]
	}
	return trimmed
}

func loadEnvAtCommit(repoRoot, commitHash, relDir string) (map[string]map[string]string, error) {
	args := []string{"-c", "core.quotePath=false", "ls-tree", "-r", "--name-only", commitHash}
	if relDir != "" {
		args = append(args, "--", relDir)
	}
	out, err := runGit(repoRoot, args...)
	if err != nil {
		return nil, err
	}

	files := make(map[string]map[string]string)
	prefix := ""
	if relDir != "" {
		prefix = relDir + "/"
	}
	for _, rawLine := range strings.Split(string(out), "\n") {
		repoPath := filepath.ToSlash(strings.TrimSpace(rawLine))
		if repoPath == "" {
			continue
		}
		relFile := repoPath
		if prefix != "" {
			if !strings.HasPrefix(repoPath, prefix) {
				continue
			}
			relFile = strings.TrimPrefix(repoPath, prefix)
		}
		if hasHiddenDir(relFile) || !parser.SupportedExtension(relFile) {
			continue
		}
		if kv := loadParsedFileAtCommit(repoRoot, commitHash, repoPath, relFile); kv != nil {
			files[relFile] = kv
		}
	}
	return files, nil
}

func loadParsedFileAtCommit(repoRoot, commitHash, repoPath, relFile string) map[string]string {
	out, err := runGit(repoRoot, "show", commitHash+":"+repoPath)
	if err != nil {
		return nil
	}
	kv, err := parser.ParseBytes(relFile, out)
	if err != nil {
		return nil
	}
	return kv
}

func listGitCommits(repoRoot string, envRelDirs []string, limit int) ([]gitCommit, error) {
	const marker = "DRIFTSIEVE_COMMIT\x1f"
	args := []string{
		"-c", "core.quotePath=false",
		"log",
		"-m", "--first-parent",
		"-n", strconv.Itoa(limit),
		"--name-only",
		"--format=" + marker + "%H%x1f%ct%x1f%s",
		"--",
	}
	for _, d := range envRelDirs {
		if d == "" {
			args = append(args, ".")
		} else {
			args = append(args, d)
		}
	}

	out, err := runGit(repoRoot, args...)
	if err != nil {
		return nil, err
	}

	var commits []gitCommit
	var cur *gitCommit
	for _, rawLine := range strings.Split(string(out), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.HasPrefix(line, marker) {
			if cur != nil {
				commits = append(commits, *cur)
			}
			parts := strings.SplitN(strings.TrimPrefix(line, marker), "\x1f", 3)
			if len(parts) < 3 {
				cur = nil
				continue
			}
			ts, _ := strconv.ParseInt(parts[1], 10, 64)
			cur = &gitCommit{
				Hash:         parts[0],
				Timestamp:    time.Unix(ts, 0).UTC(),
				Subject:      parts[2],
				ChangedFiles: make(map[string]struct{}),
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if cur != nil && trimmed != "" {
			cur.ChangedFiles[filepath.ToSlash(trimmed)] = struct{}{}
		}
	}
	if cur != nil {
		commits = append(commits, *cur)
	}
	return commits, nil
}

func findGitRepoRoot(workDir string) (string, error) {
	out, err := runGit(workDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", fmt.Errorf("empty git repository root")
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	return root, nil
}

func runGit(workDir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	fullArgs := make([]string, 0, len(args)+2)
	fullArgs = append(fullArgs, "-C", workDir)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("git %s timed out: %w", strings.Join(args, " "), ctx.Err())
		}
		return nil, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func hasHiddenDir(relSlash string) bool {
	parts := strings.Split(relSlash, "/")
	if len(parts) <= 1 {
		return false
	}
	for _, seg := range parts[:len(parts)-1] {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func isRevertOrHotfix(subject string) bool {
	lower := strings.ToLower(subject)
	return strings.Contains(lower, "revert") ||
		strings.Contains(lower, "rollback") ||
		strings.Contains(lower, "roll back") ||
		strings.Contains(lower, "backout") ||
		strings.Contains(lower, "back out") ||
		strings.Contains(lower, "hotfix") ||
		strings.Contains(lower, "hot-fix") ||
		strings.Contains(lower, "hot fix")
}
