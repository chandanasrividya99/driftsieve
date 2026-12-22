package mutate

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/chandanasrividya99/driftsieve/internal/eval"
	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

// MutantStatus indicates whether the config test suite caught a synthetic mutation.
type MutantStatus string

const (
	StatusKilled   MutantStatus = "KILLED"
	StatusSurvived MutantStatus = "SURVIVED"
)

// Operator names the mutation strategy applied to produce a mutant.
type Operator string

const (
	OpFlipBool      Operator = "flip_bool"
	OpZeroNumber    Operator = "zero_number"
	OpScale10x      Operator = "scale_10x"
	OpDeleteKey     Operator = "delete_key"
	OpCopyDevToProd Operator = "copy_dev_to_prod"
)

// Mutant describes a single synthetic mutation applied to one key in one environment.
type Mutant struct {
	ID       int      `json:"id"`
	Operator Operator `json:"operator"`
	Env      string   `json:"env"`
	File     string   `json:"file"`
	Key      string   `json:"key"`
	Original string   `json:"original"`
	Mutated  string   `json:"mutated"`
	Delete   bool     `json:"-"`
}

// MutantResult pairs a Mutant with whether the test suite killed it or let it survive.
type MutantResult struct {
	Mutant
	Status   MutantStatus `json:"status"`
	KilledBy []string     `json:"killedBy,omitempty"`
}

// Options configures mutation testing execution.
type Options struct {
	// SuggestRules enables "Kill This Mutant" rule synthesis for high-risk surviving mutants.
	SuggestRules bool
	// MaxSuggestions limits how many suggested rules are returned (defaults to DefaultMaxSuggestedRules).
	MaxSuggestions int
}

// Result summarizes a full mutation testing run.
type Result struct {
	Environments   []string        `json:"environments"`
	TotalMutants   int             `json:"totalMutants"`
	Killed         int             `json:"killed"`
	Survived       int             `json:"survived"`
	MutationScore  float64         `json:"mutationScore"`
	BaselineFailed int             `json:"baselineFailed"`
	Mutants        []MutantResult  `json:"mutants"`
	SuggestedRules []SuggestedRule `json:"suggestedRules,omitempty"`
}

// RunDirs loads 2-N environment directories and executes mutation testing against suite.
func RunDirs(suite *spec.Suite, dirs []string) (*Result, error) {
	return RunDirsWithOptions(suite, dirs, Options{})
}

// RunDirsWithOptions loads 2-N environment directories and runs mutation testing with opts.
func RunDirsWithOptions(suite *spec.Suite, dirs []string, opts Options) (*Result, error) {
	if len(dirs) == 0 {
		return nil, fmt.Errorf("at least 1 environment directory is required")
	}
	envs := make([]*parser.EnvConfig, 0, len(dirs))
	for _, dir := range dirs {
		env, err := parser.LoadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("load environment %q: %w", dir, err)
		}
		envs = append(envs, env)
	}
	return RunWithOptions(suite, envs, opts)
}

// Run generates targeted config mutants across envs, evaluates suite against each mutant,
// and computes the overall Mutation Score (%).
func Run(suite *spec.Suite, envs []*parser.EnvConfig) (*Result, error) {
	return RunWithOptions(suite, envs, Options{})
}

// RunWithOptions runs mutation testing and optionally synthesizes ready-to-paste rules to kill surviving mutants.
func RunWithOptions(suite *spec.Suite, envs []*parser.EnvConfig, opts Options) (*Result, error) {
	baseline, err := eval.EvaluateSuite(suite, envs)
	if err != nil {
		return nil, fmt.Errorf("evaluate baseline: %w", err)
	}

	baselinePassKey := make(map[string]bool, len(baseline.Checks))
	for _, c := range baseline.Checks {
		baselinePassKey[checkKey(c)] = c.Passed
	}

	mutants := GenerateMutants(envs)
	results := make([]MutantResult, 0, len(mutants))
	killedCount := 0

	for _, m := range mutants {
		mutatedEnvs := cloneEnvs(envs)
		applyMutant(mutatedEnvs, m)

		evalRes, evalErr := eval.EvaluateSuite(suite, mutatedEnvs)
		var killedBy []string
		if evalErr != nil {
			killedBy = []string{"eval-error: " + evalErr.Error()}
		} else {
			seenRules := make(map[string]struct{})
			for _, c := range evalRes.Checks {
				if c.Passed {
					continue
				}
				// Count a check as killing the mutant if it passed on baseline (or wasn't present on baseline).
				if wasPassing, existed := baselinePassKey[checkKey(c)]; !existed || wasPassing {
					if _, dup := seenRules[c.RuleName]; !dup {
						seenRules[c.RuleName] = struct{}{}
						killedBy = append(killedBy, c.RuleName)
					}
				}
			}
			sort.Strings(killedBy)
		}

		status := StatusSurvived
		if len(killedBy) > 0 {
			status = StatusKilled
			killedCount++
		}
		results = append(results, MutantResult{
			Mutant:   m,
			Status:   status,
			KilledBy: killedBy,
		})
	}

	total := len(results)
	survived := total - killedCount
	score := 0.0
	if total > 0 {
		score = math.Round((float64(killedCount)/float64(total))*1000) / 10
	}

	envNames := make([]string, len(envs))
	for i, e := range envs {
		envNames[i] = e.Name
	}

	res := &Result{
		Environments:   envNames,
		TotalMutants:   total,
		Killed:         killedCount,
		Survived:       survived,
		MutationScore:  score,
		BaselineFailed: baseline.Failed,
		Mutants:        results,
	}
	if opts.SuggestRules && survived > 0 {
		res.SuggestedRules = suggestRulesExcludingBaselineFailures(res, envs, baseline, opts.MaxSuggestions)
	}
	return res, nil
}

// GenerateMutants creates deterministic, targeted config mutants for envs:
// flip booleans, zero numbers/quantities, 10x numbers/quantities, delete keys, and copy dev values into prod.
func GenerateMutants(envs []*parser.EnvConfig) []Mutant {
	var mutants []Mutant
	nextID := 1
	add := func(op Operator, envName, file, key, orig, mut string, del bool) {
		mutants = append(mutants, Mutant{
			ID:       nextID,
			Operator: op,
			Env:      envName,
			File:     file,
			Key:      key,
			Original: orig,
			Mutated:  mut,
			Delete:   del,
		})
		nextID++
	}

	// Per-environment mutations (sorted by env order, file, key).
	for _, env := range envs {
		files := sortedMapKeys(env.Files)
		for _, file := range files {
			kv := env.Files[file]
			keys := sortedStringKeys(kv)
			for _, key := range keys {
				val := kv[key]

				// 1. Flip booleans.
				if b, ok := parseBool(val); ok {
					flipped := "true"
					if b {
						flipped = "false"
					}
					add(OpFlipBool, env.Name, file, key, val, flipped, false)
				} else if q, ok := eval.ParseQuantity(val); ok {
					// 2. Zero positive numbers/quantities and 3. Scale by 10x.
					if q.Value != 0 {
						zeroed := q.FormatScaled(0)
						if zeroed != val {
							add(OpZeroNumber, env.Name, file, key, val, zeroed, false)
						}
						scaled := q.FormatScaled(10)
						if scaled != val {
							add(OpScale10x, env.Name, file, key, val, scaled, false)
						}
					}
				}

				// 4. Delete key.
				add(OpDeleteKey, env.Name, file, key, val, "<deleted>", true)
			}
		}
	}

	// 5. Copy dev values into prod whenever a dev-like env and prod-like env differ.
	devEnv, prodEnv := findDevAndProdEnvs(envs)
	if devEnv != nil && prodEnv != nil && devEnv != prodEnv {
		files := sortedMapKeys(devEnv.Files)
		for _, file := range files {
			devKV := devEnv.Files[file]
			prodKV := prodEnv.Files[file]
			if prodKV == nil {
				continue
			}
			keys := sortedStringKeys(devKV)
			for _, key := range keys {
				devVal := devKV[key]
				prodVal, ok := prodKV[key]
				if !ok || devVal == prodVal {
					continue
				}
				add(OpCopyDevToProd, prodEnv.Name, file, key, prodVal, devVal, false)
			}
		}
	}

	return mutants
}

func applyMutant(envs []*parser.EnvConfig, m Mutant) {
	for _, env := range envs {
		if env.Name != m.Env {
			continue
		}
		kv := env.Files[m.File]
		if kv == nil {
			return
		}
		if m.Delete {
			delete(kv, m.Key)
		} else {
			kv[m.Key] = m.Mutated
		}
		return
	}
}

func cloneEnvs(envs []*parser.EnvConfig) []*parser.EnvConfig {
	out := make([]*parser.EnvConfig, len(envs))
	for i, env := range envs {
		files := make(map[string]map[string]string, len(env.Files))
		for f, kv := range env.Files {
			kvCopy := make(map[string]string, len(kv))
			for k, v := range kv {
				kvCopy[k] = v
			}
			files[f] = kvCopy
		}
		out[i] = &parser.EnvConfig{
			Name:  env.Name,
			Dir:   env.Dir,
			Files: files,
		}
	}
	return out
}

func findDevAndProdEnvs(envs []*parser.EnvConfig) (dev, prod *parser.EnvConfig) {
	if len(envs) < 2 {
		return nil, nil
	}
	for _, e := range envs {
		lower := strings.ToLower(e.Name)
		if dev == nil && (strings.Contains(lower, "dev") || lower == "local") {
			dev = e
		}
		if strings.Contains(lower, "prod") || lower == "prd" || strings.HasSuffix(lower, "-prd") {
			prod = e
		}
	}
	if dev == nil {
		dev = envs[0]
	}
	if prod == nil {
		prod = envs[len(envs)-1]
	}
	return dev, prod
}

func checkKey(c eval.CheckResult) string {
	return c.RuleName + "\x00" + c.Env + "\x00" + c.Assert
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

func sortedMapKeys(m map[string]map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedStringKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RenderReport formats a mutation testing Result as table, md, or json, highlighting surviving mutants.
func RenderReport(w io.Writer, res *Result, format string) error {
	if res == nil {
		res = &Result{}
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "table":
		return renderMutateTable(w, res)
	case "md", "markdown":
		return renderMutateMarkdown(w, res)
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	default:
		return fmt.Errorf("unsupported format %q (supported: table, md, json)", format)
	}
}

func renderMutateTable(w io.Writer, res *Result) error {
	if _, err := fmt.Fprintf(w, "DriftSieve Mutation Report | Environments: %s | Mutation Score: %.1f%% (%d/%d killed, %d survived)\n",
		strings.Join(res.Environments, ", "), res.MutationScore, res.Killed, res.TotalMutants, res.Survived); err != nil {
		return err
	}
	if res.BaselineFailed > 0 {
		if _, err := fmt.Fprintf(w, "Note: %d baseline check(s) already failed before mutation.\n", res.BaselineFailed); err != nil {
			return err
		}
	}

	var survivors []MutantResult
	for _, m := range res.Mutants {
		if m.Status == StatusSurvived {
			survivors = append(survivors, m)
		}
	}
	if len(survivors) == 0 {
		_, err := fmt.Fprintln(w, "All mutants were killed!")
		return err
	}

	if _, err := fmt.Fprintf(w, "\nSurviving Mutants (%d):\n", len(survivors)); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "ID\tOPERATOR\tENV\tFILE\tKEY\tMUTATION"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(tw, "--\t--------\t---\t----\t---\t--------"); err != nil {
		return err
	}
	for _, m := range survivors {
		if _, err := fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s -> %s\n",
			m.ID, m.Operator, m.Env, m.File, m.Key, m.Original, m.Mutated); err != nil {
			return err
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(res.SuggestedRules) > 0 {
		rawYAML, err := FormatSuggestedRulesYAML(res.SuggestedRules)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "\nSuggested Rules (.driftsieve-tests.yaml) to Kill Surviving Mutants:\n\n%s", string(rawYAML)); err != nil {
			return err
		}
	}
	return nil
}

func renderMutateMarkdown(w io.Writer, res *Result) error {
	if _, err := fmt.Fprintf(w, "## DriftSieve Mutation Testing Report\n\n**Environments:** `%s` | **Mutation Score:** `%.1f%%` (%d/%d killed, %d survived)\n\n",
		strings.Join(res.Environments, "`, `"), res.MutationScore, res.Killed, res.TotalMutants, res.Survived); err != nil {
		return err
	}

	var survivors []MutantResult
	for _, m := range res.Mutants {
		if m.Status == StatusSurvived {
			survivors = append(survivors, m)
		}
	}
	if len(survivors) == 0 {
		_, err := fmt.Fprintln(w, "All mutants were killed by the rule suite.")
		return err
	}

	if _, err := fmt.Fprintf(w, "### Surviving Mutants (%d)\n\n", len(survivors)); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "| ID | Operator | Env | File | Key | Mutation |"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "| --- | --- | --- | --- | --- | --- |"); err != nil {
		return err
	}
	for _, m := range survivors {
		if _, err := fmt.Fprintf(w, "| %d | `%s` | `%s` | `%s` | `%s` | `%s` -> `%s` |\n",
			m.ID, m.Operator, m.Env, m.File, m.Key, m.Original, m.Mutated); err != nil {
			return err
		}
	}

	if len(res.SuggestedRules) > 0 {
		rawYAML, err := FormatSuggestedRulesYAML(res.SuggestedRules)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "\n### Suggested Rules to Kill Surviving Mutants\n\n```yaml\n%s```\n", string(rawYAML)); err != nil {
			return err
		}
	}
	return nil
}
