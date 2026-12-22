package mutate

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/chandanasrividya99/driftsieve/internal/eval"
	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

// DefaultMaxSuggestedRules caps how many auto-hardening rules SuggestRules returns by default.
const DefaultMaxSuggestedRules = 10

// SuggestedRule is a verified ready-to-paste rule synthesized to kill one or more surviving mutants.
type SuggestedRule struct {
	Rule            spec.Rule `json:"rule"`
	Priority        int       `json:"priority"`
	KilledMutantIDs []int     `json:"killedMutantIds"`
	Rationale       string    `json:"rationale"`
}

// SuggestRules prioritizes high-risk surviving mutants (e.g. prod boolean flips, copy_dev_to_prod,
// zero_number on timeouts/pools/limits) and synthesizes verified ready-to-paste rules that pass on
// baseline configs and kill those mutants.
func SuggestRules(res *Result, envs []*parser.EnvConfig, maxRules int) []SuggestedRule {
	return suggestRulesExcludingBaselineFailures(res, envs, nil, maxRules)
}

func suggestRulesExcludingBaselineFailures(res *Result, envs []*parser.EnvConfig, baseline *eval.SuiteResult, maxRules int) []SuggestedRule {
	if res == nil || len(envs) == 0 {
		return nil
	}
	if maxRules <= 0 {
		maxRules = DefaultMaxSuggestedRules
	}

	// Skip mutants targeting a (env, key) that already has a failing baseline test so we never
	// suggest locking in a broken baseline value that contradicts the user's existing test suite.
	failingBaseline := make(map[string]struct{})
	if baseline != nil {
		for _, c := range baseline.Checks {
			if c.Passed {
				continue
			}
			for _, tok := range strings.Fields(c.Assert) {
				failingBaseline[c.Env+"\x00"+tok] = struct{}{}
				failingBaseline["all\x00"+tok] = struct{}{}
			}
		}
	}

	var survivors []MutantResult
	for _, m := range res.Mutants {
		if m.Status != StatusSurvived {
			continue
		}
		if _, skip := failingBaseline[m.Env+"\x00"+m.Key]; skip {
			continue
		}
		if _, skip := failingBaseline["all\x00"+m.Key]; skip {
			continue
		}
		survivors = append(survivors, m)
	}
	if len(survivors) == 0 {
		return nil
	}

	type scoredSurvivor struct {
		mr       MutantResult
		priority int
	}
	ranked := make([]scoredSurvivor, len(survivors))
	for i, s := range survivors {
		ranked[i] = scoredSurvivor{mr: s, priority: mutantPriority(s.Mutant)}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].priority != ranked[j].priority {
			return ranked[i].priority > ranked[j].priority
		}
		return ranked[i].mr.ID < ranked[j].mr.ID
	})

	// Track key ambiguity across files so synthesized rules add `file:` only when needed.
	keyFiles := make(map[string]map[string]struct{})
	for _, env := range envs {
		for f, kv := range env.Files {
			for k := range kv {
				if keyFiles[k] == nil {
					keyFiles[k] = make(map[string]struct{})
				}
				keyFiles[k][f] = struct{}{}
			}
		}
	}

	covered := make(map[int]bool, len(survivors))
	var suggestions []SuggestedRule

	for _, item := range ranked {
		if len(suggestions) >= maxRules {
			break
		}
		m := item.mr.Mutant
		if covered[m.ID] {
			continue
		}

		fileFilter := ""
		if len(keyFiles[m.Key]) > 1 {
			fileFilter = m.File
		}

		candidates := synthesizeCandidatesForMutant(m, fileFilter, envs)
		var chosen *spec.Rule
		for i := range candidates {
			cand := candidates[i]
			if verifiesOnBaselineAndKills(cand, envs, m) {
				chosen = &cand
				break
			}
		}
		if chosen == nil {
			continue
		}

		// Greedy set cover: find all uncovered surviving mutants killed by this single rule.
		killedIDs := []int{m.ID}
		covered[m.ID] = true
		for _, other := range ranked {
			om := other.mr.Mutant
			if covered[om.ID] {
				continue
			}
			// Only check mutants touching the same key for fast evaluation.
			if om.Key != m.Key {
				continue
			}
			if ruleKillsMutant(*chosen, envs, om) {
				covered[om.ID] = true
				killedIDs = append(killedIDs, om.ID)
			}
		}
		sort.Ints(killedIDs)

		suggestions = append(suggestions, SuggestedRule{
			Rule:            *chosen,
			Priority:        item.priority,
			KilledMutantIDs: killedIDs,
			Rationale:       fmt.Sprintf("kills %s on %s (%s: %s -> %s)", m.Operator, m.Key, m.Env, m.Original, m.Mutated),
		})
	}

	return suggestions
}

// FormatSuggestedRulesYAML renders ready-to-paste YAML rules with explanatory comments.
func FormatSuggestedRulesYAML(suggestions []SuggestedRule) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("rules:\n")
	for _, s := range suggestions {
		fmt.Fprintf(&buf, "  # kills %d surviving mutant(s) [priority %d]: %s\n",
			len(s.KilledMutantIDs), s.Priority, s.Rationale)
		fmt.Fprintf(&buf, "  - name: %s\n", yamlStr(s.Rule.Name))
		if s.Rule.File != "" {
			fmt.Fprintf(&buf, "    file: %s\n", yamlStr(s.Rule.File))
		}
		if s.Rule.Where != "" {
			fmt.Fprintf(&buf, "    where: %s\n", yamlStr(s.Rule.Where))
		}
		fmt.Fprintf(&buf, "    assert: %s\n", yamlStr(s.Rule.Assert))
	}
	return buf.Bytes(), nil
}

func synthesizeCandidatesForMutant(m Mutant, fileFilter string, envs []*parser.EnvConfig) []spec.Rule {
	var out []spec.Rule

	allVals := make([]string, 0, len(envs))
	presentAll := true
	for _, env := range envs {
		v, ok := env.Files[m.File][m.Key]
		if !ok {
			presentAll = false
			break
		}
		allVals = append(allVals, v)
	}

	switch m.Operator {
	case OpFlipBool:
		if presentAll && allSameVal(allVals) {
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("lock %s to %s across envs", m.Key, m.Original),
				File:   fileFilter,
				Assert: fmt.Sprintf("%s == %s", m.Key, m.Original),
			})
		}
		out = append(out, spec.Rule{
			Name:   fmt.Sprintf("lock %s to %s in %s", m.Key, m.Original, m.Env),
			File:   fileFilter,
			Where:  fmt.Sprintf("env == %q", m.Env),
			Assert: fmt.Sprintf("%s == %s", m.Key, m.Original),
		})

	case OpCopyDevToProd:
		if presentAll && allDistinctVals(allVals) {
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("prevent shared %s across envs", m.Key),
				File:   fileFilter,
				Assert: fmt.Sprintf("unique(%s) across envs", m.Key),
			})
		}
		devEnv, _ := findDevAndProdEnvs(envs)
		if devEnv != nil && devEnv.Name != m.Env {
			if qOrig, ok1 := eval.ParseQuantity(m.Original); ok1 {
				if qDev, ok2 := eval.ParseQuantity(m.Mutated); ok2 {
					if cmp, err := eval.CompareQuantities(qOrig, qDev); err == nil {
						if cmp > 0 {
							out = append(out, spec.Rule{
								Name:   fmt.Sprintf("%s in %s must exceed %s", m.Key, m.Env, devEnv.Name),
								File:   fileFilter,
								Where:  fmt.Sprintf("env == %q", m.Env),
								Assert: fmt.Sprintf("%s > %s.%s", m.Key, devEnv.Name, m.Key),
							})
						} else if cmp < 0 {
							out = append(out, spec.Rule{
								Name:   fmt.Sprintf("%s in %s must stay below %s", m.Key, m.Env, devEnv.Name),
								File:   fileFilter,
								Where:  fmt.Sprintf("env == %q", m.Env),
								Assert: fmt.Sprintf("%s < %s.%s", m.Key, devEnv.Name, m.Key),
							})
						}
					}
				}
			}
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("%s in %s must not match %s", m.Key, m.Env, devEnv.Name),
				File:   fileFilter,
				Where:  fmt.Sprintf("env == %q", m.Env),
				Assert: fmt.Sprintf("%s != %s.%s", m.Key, devEnv.Name, m.Key),
			})
		}

	case OpZeroNumber, OpScale10x:
		if presentAll {
			if minQ, maxQ, ok := quantityRange(allVals); ok {
				if allSameVal(allVals) {
					out = append(out, spec.Rule{
						Name:   fmt.Sprintf("keep %s consistent across envs", m.Key),
						File:   fileFilter,
						Assert: fmt.Sprintf("same(%s) across envs", m.Key),
					})
				}
				out = append(out, spec.Rule{
					Name:   fmt.Sprintf("bound %s within safe range", m.Key),
					File:   fileFilter,
					Assert: fmt.Sprintf("%s between %s and %s", m.Key, minQ.Raw, maxQ.Raw),
				})
				if m.Operator == OpZeroNumber {
					out = append(out, spec.Rule{
						Name:   fmt.Sprintf("enforce minimum %s", m.Key),
						File:   fileFilter,
						Assert: fmt.Sprintf("%s >= %s", m.Key, minQ.Raw),
					})
				} else {
					out = append(out, spec.Rule{
						Name:   fmt.Sprintf("cap maximum %s", m.Key),
						File:   fileFilter,
						Assert: fmt.Sprintf("%s <= %s", m.Key, maxQ.Raw),
					})
				}
			}
		}
		if m.Operator == OpZeroNumber {
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("enforce minimum %s in %s", m.Key, m.Env),
				File:   fileFilter,
				Where:  fmt.Sprintf("env == %q", m.Env),
				Assert: fmt.Sprintf("%s >= %s", m.Key, m.Original),
			})
		} else {
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("cap maximum %s in %s", m.Key, m.Env),
				File:   fileFilter,
				Where:  fmt.Sprintf("env == %q", m.Env),
				Assert: fmt.Sprintf("%s <= %s", m.Key, m.Original),
			})
		}

	case OpDeleteKey:
		if presentAll && allSameVal(allVals) {
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("keep %s present and consistent", m.Key),
				File:   fileFilter,
				Assert: fmt.Sprintf("same(%s) across envs", m.Key),
			})
		}
		if presentAll {
			out = append(out, spec.Rule{
				Name:   fmt.Sprintf("require %s across all envs", m.Key),
				File:   fileFilter,
				Assert: fmt.Sprintf("%s exists", m.Key),
			})
		}
		out = append(out, spec.Rule{
			Name:   fmt.Sprintf("require %s in %s", m.Key, m.Env),
			File:   fileFilter,
			Where:  fmt.Sprintf("env == %q", m.Env),
			Assert: fmt.Sprintf("%s exists", m.Key),
		})
	}

	return out
}

func verifiesOnBaselineAndKills(rule spec.Rule, envs []*parser.EnvConfig, m Mutant) bool {
	suite := &spec.Suite{Rules: []spec.Rule{rule}}
	baseRes, err := eval.EvaluateSuite(suite, envs)
	if err != nil || baseRes.Total == 0 || baseRes.Failed > 0 {
		return false
	}
	return ruleKillsMutant(rule, envs, m)
}

func ruleKillsMutant(rule spec.Rule, envs []*parser.EnvConfig, m Mutant) bool {
	mutated := cloneEnvs(envs)
	applyMutant(mutated, m)
	res, err := eval.EvaluateSuite(&spec.Suite{Rules: []spec.Rule{rule}}, mutated)
	if err != nil {
		return true
	}
	return res.Failed > 0
}

func mutantPriority(m Mutant) int {
	lowerKey := strings.ToLower(m.Key)
	isProd := isProdEnvName(m.Env)
	isSec := containsAny(lowerKey, "tls", "ssl", "auth", "secret", "password", "token", "insecure", "debug", "rbac", "cors")
	isRes := containsAny(lowerKey, "timeout", "pool", "maxsize", "max_size", "limit", "limits", "memory", "cpu", "retry", "retries", "replicas", "replica")
	isEndpoint := containsAny(lowerKey, "host", "url", "uri", "endpoint", "domain", "namespace")
	isBoilerplate := isBoilerplateLeaf(lowerKey)

	if isBoilerplate {
		return 15
	}

	switch m.Operator {
	case OpFlipBool:
		if isProd && isSec {
			return 100
		}
		if isProd {
			return 82
		}
		if isSec {
			return 75
		}
		return 55
	case OpCopyDevToProd:
		if isSec || isEndpoint || isRes {
			return 96
		}
		return 80
	case OpZeroNumber:
		if isProd && isRes {
			return 94
		}
		if isRes {
			return 84
		}
		if isProd {
			return 72
		}
		return 55
	case OpScale10x:
		if isProd && isRes {
			return 86
		}
		if isRes {
			return 74
		}
		return 52
	case OpDeleteKey:
		if isProd && (isSec || isRes) {
			return 88
		}
		if isSec || isRes {
			return 70
		}
		return 45
	default:
		return 40
	}
}

func isProdEnvName(env string) bool {
	lower := strings.ToLower(env)
	return strings.Contains(lower, "prod") || lower == "prd" || strings.HasSuffix(lower, "-prd")
}

func isBoilerplateLeaf(lowerKey string) bool {
	parts := strings.Split(lowerKey, ".")
	leaf := parts[len(parts)-1]
	switch leaf {
	case "apiversion", "kind", "name":
		return true
	default:
		return false
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func quantityRange(vals []string) (minQ, maxQ eval.Quantity, ok bool) {
	if len(vals) == 0 {
		return eval.Quantity{}, eval.Quantity{}, false
	}
	first, ok := eval.ParseQuantity(vals[0])
	if !ok {
		return eval.Quantity{}, eval.Quantity{}, false
	}
	minQ, maxQ = first, first
	for _, v := range vals[1:] {
		q, ok := eval.ParseQuantity(v)
		if !ok {
			return eval.Quantity{}, eval.Quantity{}, false
		}
		cMin, err := eval.CompareQuantities(q, minQ)
		if err != nil {
			return eval.Quantity{}, eval.Quantity{}, false
		}
		if cMin < 0 {
			minQ = q
		}
		cMax, err := eval.CompareQuantities(q, maxQ)
		if err != nil {
			return eval.Quantity{}, eval.Quantity{}, false
		}
		if cMax > 0 {
			maxQ = q
		}
	}
	return minQ, maxQ, true
}

func allSameVal(vals []string) bool {
	for _, v := range vals[1:] {
		if v != vals[0] {
			return false
		}
	}
	return true
}

func allDistinctVals(vals []string) bool {
	seen := make(map[string]struct{}, len(vals))
	for _, v := range vals {
		if _, dup := seen[v]; dup {
			return false
		}
		seen[v] = struct{}{}
	}
	return len(seen) == len(vals)
}

func yamlStr(s string) string {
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
