package learner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
	"github.com/chandanasrividya99/driftsieve/internal/parser"
)

const (
	// DefaultHistoryLimit is the default maximum number of commits inspected.
	DefaultHistoryLimit = 100
	// RapidFollowUpWindow is the duration within which consecutive edits to the same key count as rapid churn.
	RapidFollowUpWindow = 48 * time.Hour
	// MinHistorySamples is the minimum number of sampled commits required before trusting historical variance ratios.
	MinHistorySamples = 2
	// HighVarianceThreshold is the minimum variance ratio for classifying a key as EXPECTED.
	HighVarianceThreshold = 0.70
	// LowVarianceThreshold is the maximum variance ratio for classifying a key as ACCIDENTAL_DRIFT.
	LowVarianceThreshold = 0.25
)

// Classification separates expected environment variance from accidental drift.
type Classification string

const (
	ClassExpected        Classification = "EXPECTED"
	ClassSuspicious      Classification = "SUSPICIOUS"
	ClassAccidentalDrift Classification = "ACCIDENTAL_DRIFT"
)

// Classify assigns a Classification for a diff key using its learned git history combined with
// whether built-in priors treat the key as expected environment variance.
// When history is unavailable or insufficient, it falls back cleanly to prior-based classification.
func Classify(hist *KeyHistory, expectedPrior bool, baseScore int) Classification {
	if hist != nil && hist.HasSufficientHistory() {
		switch {
		case hist.VarianceRatio >= HighVarianceThreshold:
			return ClassExpected
		case hist.VarianceRatio <= LowVarianceThreshold:
			return ClassAccidentalDrift
		default:
			return ClassSuspicious
		}
	}
	if expectedPrior && baseScore < 25 {
		return ClassExpected
	}
	if baseScore >= 65 {
		return ClassAccidentalDrift
	}
	return ClassSuspicious
}

// Options controls git history learning behavior.
type Options struct {
	// WorkDir optionally overrides the working directory used to locate the git repository.
	// When empty, the first target environment directory is used.
	WorkDir string
	// HistoryLimit caps the number of git commits touching the target directories to inspect.
	// Defaults to DefaultHistoryLimit when <= 0.
	HistoryLimit int
}

// KeyID uniquely identifies a configuration key within a relative file path.
type KeyID struct {
	File string
	Key  string
}

// KeyHistory captures learned git history statistics for a single (file, key).
type KeyHistory struct {
	// TotalSamples is the number of sampled commits where this key existed in at least one environment.
	TotalSamples int `json:"totalSamples"`
	// DifferedSamples is the number of sampled commits where this key differed across environments.
	DifferedSamples int `json:"differedSamples"`
	// VarianceRatio is DifferedSamples / TotalSamples (0..1) when TotalSamples > 0.
	VarianceRatio float64 `json:"varianceRatio"`
	// RevertCount is the number of commits modifying this key whose message indicates a revert/rollback.
	RevertCount int `json:"revertCount"`
	// HotfixCount is the number of commits modifying this key whose message indicates a hotfix.
	HotfixCount int `json:"hotfixCount"`
	// RapidFollowUpCount is the number of consecutive modifications to this key within 48 hours.
	RapidFollowUpCount int `json:"rapidFollowUpCount"`
	// TouchCount is the number of sampled commits that modified this key.
	TouchCount int `json:"touchCount"`
}

// HasSufficientHistory reports whether enough commits were observed to make history-based variance decisions.
func (k *KeyHistory) HasSufficientHistory() bool {
	return k != nil && k.TotalSamples >= MinHistorySamples
}

// Result holds the git learning outcome across all requested diffs.
type Result struct {
	// Available is true when git history was successfully mined from a repository.
	Available bool
	// Shallow is true when git reported a shallow repository or too few commits were present.
	Shallow bool
	// CommitsSampled is the total number of commits inspected.
	CommitsSampled int
	// Keys maps each (file, key) to its learned historical statistics.
	Keys map[KeyID]*KeyHistory
}

// Lookup returns the KeyHistory for a (file, key) pair, or nil if unavailable.
func (r *Result) Lookup(file, key string) *KeyHistory {
	if r == nil || !r.Available {
		return nil
	}
	return r.Keys[KeyID{File: file, Key: key}]
}

type commitEntry struct {
	Hash         string
	Timestamp    time.Time
	Subject      string
	ChangedFiles map[string]struct{}
}

// Learn mines git history for the given environment directories and diffs.
// If the target directories are not in a git repository, git is unavailable, or no commits exist,
// Learn degrades gracefully and returns Result{Available: false} with a nil error.
func Learn(dirs []string, diffs []differ.Diff, opts Options) (*Result, error) {
	if len(dirs) < 2 || len(diffs) == 0 {
		return &Result{Available: false}, nil
	}

	limit := opts.HistoryLimit
	if limit <= 0 {
		limit = DefaultHistoryLimit
	}

	probeDir := opts.WorkDir
	if probeDir == "" {
		probeDir = dirs[0]
	}
	absProbe, err := filepath.Abs(probeDir)
	if err != nil {
		return &Result{Available: false}, nil
	}

	repoRoot, ok := findRepoRoot(absProbe)
	if !ok {
		return &Result{Available: false}, nil
	}

	// Resolve every environment directory relative to repoRoot.
	envRelDirs := make([]string, len(dirs))
	for i, d := range dirs {
		absDir, err := filepath.Abs(d)
		if err != nil {
			return &Result{Available: false}, nil
		}
		// Resolve symlinks to match git's canonical toplevel path (important on macOS /var -> /private/var).
		if resolved, err := filepath.EvalSymlinks(absDir); err == nil {
			absDir = resolved
		}
		rel, err := filepath.Rel(repoRoot, absDir)
		if err != nil || strings.HasPrefix(rel, "..") {
			return &Result{Available: false}, nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			relSlash = ""
		}
		envRelDirs[i] = relSlash
	}

	isShallow := checkShallowRepo(repoRoot)

	commits, err := listCommits(repoRoot, envRelDirs, limit)
	if err != nil || len(commits) == 0 {
		return &Result{Available: false, Shallow: isShallow}, nil
	}

	// Collect unique relative config files referenced by the current diffs.
	diffFiles := make(map[string]struct{})
	keysByFile := make(map[string][]string)
	seenKey := make(map[KeyID]struct{})
	for _, d := range diffs {
		diffFiles[d.File] = struct{}{}
		id := KeyID{File: d.File, Key: d.Key}
		if _, ok := seenKey[id]; !ok {
			seenKey[id] = struct{}{}
			keysByFile[d.File] = append(keysByFile[d.File], d.Key)
		}
	}

	// Reverse commits so we walk chronologically from oldest -> newest.
	for i, j := 0, len(commits)-1; i < j; i, j = i+1, j-1 {
		commits[i], commits[j] = commits[j], commits[i]
	}

	// Track per-env, per-file parsed key-value maps across the chronological walk.
	// state[envIdx][relFile] = map[key]val (nil if file does not exist at this commit).
	state := make([]map[string]map[string]string, len(envRelDirs))
	for i := range state {
		state[i] = make(map[string]map[string]string, len(diffFiles))
	}

	// Load parent of oldest commit (if any) so we can detect changes introduced by commits[0].
	parentState := make([]map[string]map[string]string, len(envRelDirs))
	for i := range parentState {
		parentState[i] = make(map[string]map[string]string, len(diffFiles))
	}
	hasParent := commitExists(repoRoot, commits[0].Hash+"^")
	if hasParent {
		for envIdx, envRel := range envRelDirs {
			for file := range diffFiles {
				repoPath := joinRepoPath(envRel, file)
				if _, touched := commits[0].ChangedFiles[repoPath]; touched {
					parentState[envIdx][file] = loadFileAtCommit(repoRoot, commits[0].Hash+"^", repoPath, file)
				}
			}
		}
	}

	// Initialize state at commits[0] for all relevant (env, file) pairs.
	for envIdx, envRel := range envRelDirs {
		for file := range diffFiles {
			repoPath := joinRepoPath(envRel, file)
			state[envIdx][file] = loadFileAtCommit(repoRoot, commits[0].Hash, repoPath, file)
		}
	}

	keyStats := make(map[KeyID]*KeyHistory, len(seenKey))
	for id := range seenKey {
		keyStats[id] = &KeyHistory{}
	}
	lastTouchTime := make(map[KeyID]time.Time, len(seenKey))

	// Process commit 0 first, comparing against parentState (if available) to record churn/revert signals.
	recordCommitSample(commits[0], envRelDirs, keysByFile, state, parentState, hasParent, keyStats, lastTouchTime)

	// Walk remaining commits chronologically, reloading only files actually modified in each commit.
	for idx := 1; idx < len(commits); idx++ {
		c := commits[idx]

		// Keep a lightweight snapshot of only the files about to be updated in this commit.
		prevForTouched := make([]map[string]map[string]string, len(envRelDirs))
		for envIdx, envRel := range envRelDirs {
			for file := range diffFiles {
				repoPath := joinRepoPath(envRel, file)
				if _, touched := c.ChangedFiles[repoPath]; !touched {
					continue
				}
				if prevForTouched[envIdx] == nil {
					prevForTouched[envIdx] = make(map[string]map[string]string)
				}
				prevForTouched[envIdx][file] = state[envIdx][file]
				state[envIdx][file] = loadFileAtCommit(repoRoot, c.Hash, repoPath, file)
			}
		}

		recordCommitSample(c, envRelDirs, keysByFile, state, prevForTouched, true, keyStats, lastTouchTime)
	}

	// Finalize variance ratios.
	for _, h := range keyStats {
		if h.TotalSamples > 0 {
			h.VarianceRatio = float64(h.DifferedSamples) / float64(h.TotalSamples)
		}
	}

	return &Result{
		Available:      true,
		Shallow:        isShallow || len(commits) < MinHistorySamples,
		CommitsSampled: len(commits),
		Keys:           keyStats,
	}, nil
}

func recordCommitSample(
	c commitEntry,
	envRelDirs []string,
	keysByFile map[string][]string,
	currState []map[string]map[string]string,
	prevState []map[string]map[string]string,
	comparePrev bool,
	stats map[KeyID]*KeyHistory,
	lastTouchTime map[KeyID]time.Time,
) {
	isRevert := isRevertMessage(c.Subject)
	isHotfix := isHotfixMessage(c.Subject)

	for file, keys := range keysByFile {
		// Check which environments had this file touched by commit c.
		fileTouchedInAnyEnv := false
		for _, envRel := range envRelDirs {
			if _, ok := c.ChangedFiles[joinRepoPath(envRel, file)]; ok {
				fileTouchedInAnyEnv = true
				break
			}
		}

		for _, key := range keys {
			id := KeyID{File: file, Key: key}
			h := stats[id]

			// 1. Variance sampling: check presence and equality across all environments at commit c.
			presentCount := 0
			var firstVal string
			allEqual := true
			for envIdx := range envRelDirs {
				kv := currState[envIdx][file]
				if kv == nil {
					continue
				}
				val, ok := kv[key]
				if !ok {
					continue
				}
				if presentCount == 0 {
					firstVal = val
				} else if val != firstVal {
					allEqual = false
				}
				presentCount++
			}
			if presentCount > 0 {
				h.TotalSamples++
				if presentCount < len(envRelDirs) || !allEqual {
					h.DifferedSamples++
				}
			}

			// 2. Key-level churn & revert/hotfix detection.
			if !fileTouchedInAnyEnv {
				continue
			}
			keyChanged := false
			for envIdx, envRel := range envRelDirs {
				if _, touched := c.ChangedFiles[joinRepoPath(envRel, file)]; !touched {
					continue
				}
				currVal, currOK := lookupVal(currState[envIdx][file], key)
				if !comparePrev {
					// Initial commit with no parent: any present key in a touched file was introduced here.
					if currOK {
						keyChanged = true
						break
					}
					continue
				}
				prevVal, prevOK := lookupVal(prevState[envIdx][file], key)
				if currOK != prevOK || currVal != prevVal {
					keyChanged = true
					break
				}
			}

			if !keyChanged {
				continue
			}

			h.TouchCount++
			if isRevert {
				h.RevertCount++
			} else if isHotfix {
				h.HotfixCount++
			}

			if prevTime, ok := lastTouchTime[id]; ok {
				delta := c.Timestamp.Sub(prevTime)
				if delta >= 0 && delta <= RapidFollowUpWindow {
					h.RapidFollowUpCount++
				}
			}
			lastTouchTime[id] = c.Timestamp
		}
	}
}

func lookupVal(m map[string]string, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	v, ok := m[key]
	return v, ok
}

func findRepoRoot(workDir string) (string, bool) {
	out, err := runGit(workDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	return root, true
}

func checkShallowRepo(repoRoot string) bool {
	out, err := runGit(repoRoot, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "true"
}

func commitExists(repoRoot, rev string) bool {
	_, err := runGit(repoRoot, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	return err == nil
}

func listCommits(repoRoot string, envRelDirs []string, limit int) ([]commitEntry, error) {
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
		return nil, fmt.Errorf("git log: %w", err)
	}

	lines := strings.Split(string(out), "\n")
	var commits []commitEntry
	var current *commitEntry

	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		if strings.HasPrefix(line, marker) {
			if current != nil {
				commits = append(commits, *current)
			}
			payload := strings.TrimPrefix(line, marker)
			parts := strings.SplitN(payload, "\x1f", 3)
			if len(parts) < 3 {
				current = nil
				continue
			}
			unixSec, err := strconv.ParseInt(parts[1], 10, 64)
			if err != nil {
				unixSec = 0
			}
			current = &commitEntry{
				Hash:         parts[0],
				Timestamp:    time.Unix(unixSec, 0).UTC(),
				Subject:      parts[2],
				ChangedFiles: make(map[string]struct{}),
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if current != nil && trimmed != "" {
			current.ChangedFiles[filepath.ToSlash(trimmed)] = struct{}{}
		}
	}
	if current != nil {
		commits = append(commits, *current)
	}
	return commits, nil
}

func loadFileAtCommit(repoRoot, commitRev, repoPath, relFile string) map[string]string {
	out, err := runGit(repoRoot, "show", commitRev+":"+repoPath)
	if err != nil {
		return nil
	}
	kv, err := parser.ParseBytes(relFile, out)
	if err != nil {
		return nil
	}
	return kv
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

func joinRepoPath(envRelDir, relFile string) string {
	if envRelDir == "" {
		return filepath.ToSlash(relFile)
	}
	return filepath.ToSlash(envRelDir + "/" + relFile)
}

func isRevertMessage(subject string) bool {
	lower := strings.ToLower(subject)
	return strings.Contains(lower, "revert") ||
		strings.Contains(lower, "rollback") ||
		strings.Contains(lower, "roll back") ||
		strings.Contains(lower, "backout") ||
		strings.Contains(lower, "back out")
}

func isHotfixMessage(subject string) bool {
	lower := strings.ToLower(subject)
	return strings.Contains(lower, "hotfix") || strings.Contains(lower, "hot-fix") || strings.Contains(lower, "hot fix")
}
