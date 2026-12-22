package infer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/chandanasrividya99/driftsieve/internal/eval"
	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

// boilerplateLeaves are structural manifest metadata keys skipped during starter rule generation
// so inferred suites stay focused on meaningful runtime configuration.
var boilerplateLeaves = map[string]struct{}{
	"apiversion": {},
	"kind":       {},
}

// InferDirs loads 2-N environment directories and generates a starter rule suite.
func InferDirs(dirs []string) (*spec.Suite, error) {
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
	return Infer(envs)
}

// Infer analyzes 2-N parsed environments and synthesizes starter declarative rules
// (uniqueness across envs, numeric/unit bounds, env-relative scaling, prod boolean invariants,
// and cross-env equality) that pass on the inspected baseline.
func Infer(envs []*parser.EnvConfig) (*spec.Suite, error) {
	if len(envs) < 2 {
		return nil, fmt.Errorf("at least 2 environments are required, got %d", len(envs))
	}
	for i, env := range envs {
		if env == nil {
			return nil, fmt.Errorf("environment at index %d is nil", i)
		}
	}

	// Collect all (file, key) pairs and track key ambiguity across files.
	fileSet := make(map[string]struct{})
	keyFiles := make(map[string]map[string]struct{})
	for _, env := range envs {
		for file, kv := range env.Files {
			fileSet[file] = struct{}{}
			for k := range kv {
				if keyFiles[k] == nil {
					keyFiles[k] = make(map[string]struct{})
				}
				keyFiles[k][file] = struct{}{}
			}
		}
	}

	files := sortedKeys(fileSet)
	prodIdx := findProdEnvIndex(envs)

	var rules []spec.Rule
	for _, file := range files {
		keySet := make(map[string]struct{})
		for _, env := range envs {
			for k := range env.Files[file] {
				keySet[k] = struct{}{}
			}
		}
		keys := sortedKeys(keySet)

		for _, key := range keys {
			if isBoilerplateKey(key) {
				continue
			}

			fileFilter := ""
			if len(keyFiles[key]) > 1 {
				fileFilter = file
			}

			vals := make([]string, 0, len(envs))
			presentAll := true
			for _, env := range envs {
				v, ok := env.Files[file][key]
				if !ok {
					presentAll = false
					break
				}
				vals = append(vals, v)
			}

			// If missing in some env, check if a prod boolean rule still applies.
			if !presentAll {
				if prodIdx >= 0 {
					if v, ok := envs[prodIdx].Files[file][key]; ok {
						if b, isBool := parseBool(v); isBool && b {
							rules = append(rules, spec.Rule{
								Name:   fmt.Sprintf("%s enabled in %s", key, envs[prodIdx].Name),
								File:   fileFilter,
								Where:  fmt.Sprintf("env == %q", envs[prodIdx].Name),
								Assert: fmt.Sprintf("%s == true", key),
							})
						}
					}
				}
				continue
			}

			// 1. Boolean keys.
			if bools, ok := allBools(vals); ok {
				allTrue := true
				for _, b := range bools {
					if !b {
						allTrue = false
						break
					}
				}
				if allTrue {
					rules = append(rules, spec.Rule{
						Name:   fmt.Sprintf("%s enabled across all envs", key),
						File:   fileFilter,
						Assert: fmt.Sprintf("%s == true", key),
					})
				} else if prodIdx >= 0 {
					prodName := envs[prodIdx].Name
					if bools[prodIdx] {
						rules = append(rules, spec.Rule{
							Name:   fmt.Sprintf("%s enabled in %s", key, prodName),
							File:   fileFilter,
							Where:  fmt.Sprintf("env == %q", prodName),
							Assert: fmt.Sprintf("%s == true", key),
						})
					} else if isDebugLikeKey(key) {
						rules = append(rules, spec.Rule{
							Name:   fmt.Sprintf("%s disabled in %s", key, prodName),
							File:   fileFilter,
							Where:  fmt.Sprintf("env == %q", prodName),
							Assert: fmt.Sprintf("%s == false", key),
						})
					}
				}
				continue
			}

			// 2. Numeric / duration / memory quantity keys.
			if quants, ok := allComparableQuantities(vals); ok {
				minQ, maxQ := quants[0], quants[0]
				allEqual := true
				for _, q := range quants[1:] {
					cmpMin, _ := eval.CompareQuantities(q, minQ)
					if cmpMin < 0 {
						minQ = q
					}
					cmpMax, _ := eval.CompareQuantities(q, maxQ)
					if cmpMax > 0 {
						maxQ = q
					}
					cmpFirst, _ := eval.CompareQuantities(q, quants[0])
					if cmpFirst != 0 {
						allEqual = false
					}
				}

				if allEqual {
					rules = append(rules, spec.Rule{
						Name:   fmt.Sprintf("consistent %s across envs", key),
						File:   fileFilter,
						Assert: fmt.Sprintf("same(%s) across envs", key),
					})
					continue
				}

				// Emit a lower bound rule when values vary across environments.
				rules = append(rules, spec.Rule{
					Name:   fmt.Sprintf("%s minimum bound", key),
					File:   fileFilter,
					Assert: fmt.Sprintf("%s >= %s", key, minQ.Raw),
				})

				// If monotonically non-decreasing with prod strictly above its predecessor,
				// add an env-relative rule (e.g. prod replicas >= staging replicas).
				if prodIdx > 0 && isMonotonicNonDecreasing(quants) {
					cmpProdPrev, _ := eval.CompareQuantities(quants[prodIdx], quants[prodIdx-1])
					if cmpProdPrev > 0 {
						prevName := envs[prodIdx-1].Name
						prodName := envs[prodIdx].Name
						rules = append(rules, spec.Rule{
							Name:   fmt.Sprintf("%s in %s at least %s", key, prodName, prevName),
							File:   fileFilter,
							Where:  fmt.Sprintf("env == %q", prodName),
							Assert: fmt.Sprintf("%s >= %s.%s", key, prevName, key),
						})
					}
				}
				continue
			}

			// 3. String keys: unique across all envs vs identical across all envs.
			if allDistinct(vals) {
				rules = append(rules, spec.Rule{
					Name:   fmt.Sprintf("unique %s across envs", key),
					File:   fileFilter,
					Assert: fmt.Sprintf("unique(%s) across envs", key),
				})
				continue
			}

			if allIdentical(vals) {
				rules = append(rules, spec.Rule{
					Name:   fmt.Sprintf("consistent %s across envs", key),
					File:   fileFilter,
					Assert: fmt.Sprintf("same(%s) across envs", key),
				})
			}
		}
	}

	return &spec.Suite{
		Version: 1,
		Rules:   rules,
	}, nil
}

func findProdEnvIndex(envs []*parser.EnvConfig) int {
	for i, e := range envs {
		lower := strings.ToLower(e.Name)
		if strings.Contains(lower, "prod") || lower == "prd" || strings.HasSuffix(lower, "-prd") {
			return i
		}
	}
	return -1
}

func isBoilerplateKey(key string) bool {
	parts := strings.Split(key, ".")
	leaf := strings.ToLower(parts[len(parts)-1])
	_, ok := boilerplateLeaves[leaf]
	return ok
}

func isDebugLikeKey(key string) bool {
	lower := strings.ToLower(key)
	return strings.Contains(lower, "debug") || strings.Contains(lower, "trace") || strings.Contains(lower, "insecure")
}

func parseBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func allBools(vals []string) ([]bool, bool) {
	out := make([]bool, len(vals))
	for i, v := range vals {
		b, ok := parseBool(v)
		if !ok {
			return nil, false
		}
		out[i] = b
	}
	return out, true
}

func allComparableQuantities(vals []string) ([]eval.Quantity, bool) {
	out := make([]eval.Quantity, len(vals))
	for i, v := range vals {
		q, ok := eval.ParseQuantity(v)
		if !ok {
			return nil, false
		}
		if i > 0 {
			if _, err := eval.CompareQuantities(out[0], q); err != nil {
				return nil, false
			}
		}
		out[i] = q
	}
	return out, true
}

func isMonotonicNonDecreasing(qs []eval.Quantity) bool {
	for i := 1; i < len(qs); i++ {
		cmp, err := eval.CompareQuantities(qs[i-1], qs[i])
		if err != nil || cmp > 0 {
			return false
		}
	}
	return true
}

func allDistinct(vals []string) bool {
	seen := make(map[string]struct{}, len(vals))
	for _, v := range vals {
		if _, exists := seen[v]; exists {
			return false
		}
		seen[v] = struct{}{}
	}
	return len(seen) == len(vals)
}

func allIdentical(vals []string) bool {
	for _, v := range vals[1:] {
		if v != vals[0] {
			return false
		}
	}
	return true
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
