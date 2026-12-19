package differ

import (
	"fmt"
	"sort"

	"github.com/chandanasrividya99/driftsieve/internal/parser"
)

// DiffType classifies the structural nature of a configuration difference relative to the baseline environment.
type DiffType string

const (
	// DiffAdded indicates a key is absent in the baseline (first) environment and present in at least one other environment.
	DiffAdded DiffType = "added"
	// DiffRemoved indicates a key is present in the baseline environment and missing in at least one other environment.
	DiffRemoved DiffType = "removed"
	// DiffChanged indicates a key is present in all environments but has differing values.
	DiffChanged DiffType = "changed"
)

// Diff represents a semantic configuration difference for one key in one file across environments.
type Diff struct {
	File   string             `json:"file"`
	Key    string             `json:"key"`
	Type   DiffType           `json:"type"`
	Values map[string]*string `json:"values"`
}

// Result contains the ordered environment names and all semantic differences found across them.
type Result struct {
	Environments []string `json:"environments"`
	Diffs        []Diff   `json:"diffs"`
}

// CompareDirs loads 2-N environment directories via internal/parser and computes their semantic diffs.
func CompareDirs(dirs []string) (*Result, error) {
	if len(dirs) < 2 {
		return nil, fmt.Errorf("at least 2 environment directories are required, got %d", len(dirs))
	}
	envs := make([]*parser.EnvConfig, 0, len(dirs))
	for _, dir := range dirs {
		env, err := parser.LoadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("load environment %q: %w", dir, err)
		}
		envs = append(envs, env)
	}
	return Compare(envs)
}

// CompareBranches loads 2-N git branches (optionally scoped to subdir) without modifying the
// working tree and computes their semantic diffs.
func CompareBranches(workDir string, branches []string, subdir string) (*Result, error) {
	if len(branches) < 2 {
		return nil, fmt.Errorf("at least 2 branches are required, got %d", len(branches))
	}
	envs := make([]*parser.EnvConfig, 0, len(branches))
	for _, branch := range branches {
		env, err := parser.LoadBranch(workDir, branch, subdir)
		if err != nil {
			return nil, fmt.Errorf("load branch %q: %w", branch, err)
		}
		envs = append(envs, env)
	}
	return Compare(envs)
}

// Compare computes semantic differences across 2-N parsed environments.
// The first environment acts as the baseline for classifying added vs removed keys.
func Compare(envs []*parser.EnvConfig) (*Result, error) {
	if len(envs) < 2 {
		return nil, fmt.Errorf("at least 2 environments are required, got %d", len(envs))
	}
	for i, env := range envs {
		if env == nil {
			return nil, fmt.Errorf("environment at index %d is nil", i)
		}
	}

	envNames := resolveEnvNames(envs)

	// Collect all unique relative file paths across all environments.
	fileSet := make(map[string]struct{})
	for _, env := range envs {
		for file := range env.Files {
			fileSet[file] = struct{}{}
		}
	}
	files := sortedKeys(fileSet)

	var diffs []Diff
	for _, file := range files {
		keySet := make(map[string]struct{})
		for _, env := range envs {
			for k := range env.Files[file] {
				keySet[k] = struct{}{}
			}
		}
		keys := sortedKeys(keySet)

		for _, key := range keys {
			diff, hasDiff := diffKey(file, key, envNames, envs)
			if hasDiff {
				diffs = append(diffs, diff)
			}
		}
	}

	return &Result{
		Environments: envNames,
		Diffs:        diffs,
	}, nil
}

func diffKey(file, key string, envNames []string, envs []*parser.EnvConfig) (Diff, bool) {
	values := make(map[string]*string, len(envs))
	presentCount := 0
	var firstVal string
	allEqual := true

	for i, env := range envs {
		fileMap := env.Files[file]
		val, ok := fileMap[key]
		if !ok {
			values[envNames[i]] = nil
			continue
		}
		valCopy := val
		values[envNames[i]] = &valCopy
		if presentCount == 0 {
			firstVal = val
		} else if val != firstVal {
			allEqual = false
		}
		presentCount++
	}

	if presentCount == len(envs) && allEqual {
		return Diff{}, false
	}

	var diffType DiffType
	switch {
	case presentCount == len(envs):
		diffType = DiffChanged
	case values[envNames[0]] == nil:
		diffType = DiffAdded
	default:
		diffType = DiffRemoved
	}

	return Diff{
		File:   file,
		Key:    key,
		Type:   diffType,
		Values: values,
	}, true
}

func resolveEnvNames(envs []*parser.EnvConfig) []string {
	baseCounts := make(map[string]int, len(envs))
	dirCounts := make(map[string]int, len(envs))
	for _, env := range envs {
		name := env.Name
		if name == "" {
			name = env.Dir
		}
		baseCounts[name]++
		if env.Dir != "" {
			dirCounts[env.Dir]++
		}
	}

	used := make(map[string]int, len(envs))
	names := make([]string, len(envs))
	for i, env := range envs {
		name := env.Name
		if name == "" {
			name = env.Dir
		}
		if baseCounts[name] > 1 && env.Dir != "" && dirCounts[env.Dir] == 1 {
			name = env.Dir
		}
		used[name]++
		if used[name] > 1 {
			name = fmt.Sprintf("%s#%d", name, used[name])
		}
		names[i] = name
	}
	return names
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
