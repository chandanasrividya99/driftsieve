package eval

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

// CheckResult records the outcome of evaluating one rule on one environment (or across all envs).
type CheckResult struct {
	RuleName string `json:"ruleName"`
	Assert   string `json:"assert"`
	Env      string `json:"env"`
	Passed   bool   `json:"passed"`
	Message  string `json:"message"`
}

// SuiteResult aggregates all rule evaluation results across the target environments.
type SuiteResult struct {
	Environments []string      `json:"environments"`
	Passed       int           `json:"passed"`
	Failed       int           `json:"failed"`
	Total        int           `json:"total"`
	Checks       []CheckResult `json:"checks"`
}

// EvaluateDirs loads 2-N environment directories and evaluates suite against them.
func EvaluateDirs(suite *spec.Suite, dirs []string) (*SuiteResult, error) {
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
	return EvaluateSuite(suite, envs)
}

// EvaluateSuite evaluates every rule in suite against envs.
func EvaluateSuite(suite *spec.Suite, envs []*parser.EnvConfig) (*SuiteResult, error) {
	if err := spec.Validate(suite); err != nil {
		return nil, fmt.Errorf("invalid rule suite: %w", err)
	}
	if len(envs) == 0 {
		return nil, fmt.Errorf("at least 1 environment is required")
	}

	envNames := make([]string, len(envs))
	envByName := make(map[string]*parser.EnvConfig, len(envs))
	for i, e := range envs {
		if e == nil {
			return nil, fmt.Errorf("environment at index %d is nil", i)
		}
		envNames[i] = e.Name
		envByName[e.Name] = e
	}

	res := &SuiteResult{
		Environments: envNames,
		Checks:       make([]CheckResult, 0, len(suite.Rules)*len(envs)),
	}

	for _, rule := range suite.Rules {
		matchedEnvs, err := filterEnvs(rule.Where, envs)
		if err != nil {
			return nil, fmt.Errorf("rule %q: invalid where filter %q: %w", rule.Name, rule.Where, err)
		}
		if len(matchedEnvs) == 0 {
			continue
		}

		// Cross-env aggregate assertions: unique(<key>) across envs | same(<key>) across envs.
		if kind, key, ok := parseAcrossEnvsAssertion(rule.Assert); ok {
			passed, msg := evalAcrossEnvs(kind, key, rule.File, matchedEnvs)
			res.addCheck(CheckResult{
				RuleName: rule.Name,
				Assert:   rule.Assert,
				Env:      formatEnvScope(matchedEnvs, len(envs)),
				Passed:   passed,
				Message:  msg,
			})
			continue
		}

		// Per-environment assertions (including env-relative references like staging.<key>).
		for _, env := range matchedEnvs {
			passed, msg, err := evalAssertion(rule.Assert, rule.File, env, envByName)
			if err != nil {
				return nil, fmt.Errorf("rule %q (env %q): %w", rule.Name, env.Name, err)
			}
			res.addCheck(CheckResult{
				RuleName: rule.Name,
				Assert:   rule.Assert,
				Env:      env.Name,
				Passed:   passed,
				Message:  msg,
			})
		}
	}

	return res, nil
}

func (r *SuiteResult) addCheck(c CheckResult) {
	r.Checks = append(r.Checks, c)
	r.Total++
	if c.Passed {
		r.Passed++
	} else {
		r.Failed++
	}
}

func formatEnvScope(matched []*parser.EnvConfig, totalEnvs int) string {
	if len(matched) == totalEnvs {
		return "all"
	}
	names := make([]string, len(matched))
	for i, e := range matched {
		names[i] = e.Name
	}
	return strings.Join(names, ",")
}

// filterEnvs evaluates a `where` filter expression (e.g. `env == "prod"`, `env != "dev"`,
// `env in ["staging", "prod"]`, combined with `and`/`&&` or `or`/`||`).
func filterEnvs(where string, envs []*parser.EnvConfig) ([]*parser.EnvConfig, error) {
	w := strings.TrimSpace(where)
	if w == "" {
		return envs, nil
	}
	var matched []*parser.EnvConfig
	for _, env := range envs {
		ok, err := evalWhere(w, env.Name)
		if err != nil {
			return nil, err
		}
		if ok {
			matched = append(matched, env)
		}
	}
	return matched, nil
}

func evalWhere(expr, envName string) (bool, error) {
	// Split on OR first (lowest precedence).
	orParts := splitLogical(expr, "or", "||")
	if len(orParts) > 1 {
		for _, part := range orParts {
			ok, err := evalWhere(part, envName)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	}

	andParts := splitLogical(expr, "and", "&&")
	if len(andParts) > 1 {
		for _, part := range andParts {
			ok, err := evalWhere(part, envName)
			if err != nil {
				return false, err
			}
			if !ok {
				return false, nil
			}
		}
		return true, nil
	}

	atom := strings.TrimSpace(expr)
	if strings.HasPrefix(atom, "(") && strings.HasSuffix(atom, ")") {
		return evalWhere(atom[1:len(atom)-1], envName)
	}

	// env not in [...]
	if lhs, rhs, ok := splitKeywordOp(atom, "not in"); ok {
		if strings.TrimSpace(lhs) != "env" {
			return false, fmt.Errorf("expected 'env' on left-hand side of 'not in', got %q", lhs)
		}
		list, err := parseStringList(rhs)
		if err != nil {
			return false, err
		}
		for _, item := range list {
			if item == envName {
				return false, nil
			}
		}
		return true, nil
	}

	// env in [...]
	if lhs, rhs, ok := splitKeywordOp(atom, "in"); ok {
		if strings.TrimSpace(lhs) != "env" {
			return false, fmt.Errorf("expected 'env' on left-hand side of 'in', got %q", lhs)
		}
		list, err := parseStringList(rhs)
		if err != nil {
			return false, err
		}
		for _, item := range list {
			if item == envName {
				return true, nil
			}
		}
		return false, nil
	}

	if lhs, rhs, ok := splitOutsideQuotes(atom, "=="); ok {
		if strings.TrimSpace(lhs) != "env" {
			return false, fmt.Errorf("expected 'env' on left-hand side of '==', got %q", lhs)
		}
		return envName == unquoteLiteral(strings.TrimSpace(rhs)), nil
	}

	if lhs, rhs, ok := splitOutsideQuotes(atom, "!="); ok {
		if strings.TrimSpace(lhs) != "env" {
			return false, fmt.Errorf("expected 'env' on left-hand side of '!=', got %q", lhs)
		}
		return envName != unquoteLiteral(strings.TrimSpace(rhs)), nil
	}

	return false, fmt.Errorf("unsupported where expression %q", expr)
}

func parseAcrossEnvsAssertion(assert string) (kind string, key string, ok bool) {
	trimmed := strings.TrimSpace(assert)
	lower := strings.ToLower(trimmed)
	if !strings.HasSuffix(lower, " across envs") {
		return "", "", false
	}
	head := strings.TrimSpace(trimmed[:len(trimmed)-len(" across envs")])
	headLower := strings.ToLower(head)

	for _, fn := range []string{"unique", "same"} {
		prefix := fn + "("
		if strings.HasPrefix(headLower, prefix) && strings.HasSuffix(head, ")") {
			inner := strings.TrimSpace(head[len(prefix) : len(head)-1])
			if inner != "" {
				return fn, inner, true
			}
		}
	}
	return "", "", false
}

func evalAcrossEnvs(kind, key, fileFilter string, envs []*parser.EnvConfig) (bool, string) {
	if len(envs) < 2 {
		return true, fmt.Sprintf("only %d environment matched; skipped cross-env check", len(envs))
	}

	values := make(map[string]string, len(envs))
	var missing []string
	for _, env := range envs {
		val, found := LookupKey(env, fileFilter, key)
		if !found {
			missing = append(missing, env.Name)
			continue
		}
		values[env.Name] = val
	}

	if len(missing) > 0 {
		return false, fmt.Sprintf("key %q missing in %s", key, strings.Join(missing, ", "))
	}

	switch kind {
	case "unique":
		seen := make(map[string][]string, len(envs))
		for _, env := range envs {
			v := values[env.Name]
			seen[v] = append(seen[v], env.Name)
		}
		var collisions []string
		for val, envList := range seen {
			if len(envList) > 1 {
				collisions = append(collisions, fmt.Sprintf("%s share %q", strings.Join(envList, " & "), val))
			}
		}
		if len(collisions) > 0 {
			sort.Strings(collisions)
			return false, fmt.Sprintf("duplicate values for %q: %s", key, strings.Join(collisions, "; "))
		}
		return true, fmt.Sprintf("all %d environments have unique values for %q", len(envs), key)

	case "same":
		baseEnv := envs[0].Name
		baseVal := values[baseEnv]
		var diffs []string
		for _, env := range envs[1:] {
			curVal := values[env.Name]
			if !valuesEqual(baseVal, curVal) {
				diffs = append(diffs, fmt.Sprintf("%s=%q", env.Name, curVal))
			}
		}
		if len(diffs) > 0 {
			return false, fmt.Sprintf("values for %q differ: %s=%q vs %s", key, baseEnv, baseVal, strings.Join(diffs, ", "))
		}
		return true, fmt.Sprintf("all %d environments match (%s=%q)", len(envs), key, baseVal)
	}

	return false, fmt.Sprintf("unknown cross-env operator %q", kind)
}

func evalAssertion(expr, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) (bool, string, error) {
	trimmed := strings.TrimSpace(expr)

	// 1. Logical implies: "<lhs> implies <rhs>"
	if lhs, rhs, ok := splitKeywordOp(trimmed, "implies"); ok {
		lhsTrue, lhsMsg, err := evalCondition(lhs, fileFilter, env, allEnvs)
		if err != nil {
			return false, "", fmt.Errorf("implies left-hand side: %w", err)
		}
		if !lhsTrue {
			return true, fmt.Sprintf("premise false (%s); implication holds", lhsMsg), nil
		}
		rhsTrue, rhsMsg, err := evalCondition(rhs, fileFilter, env, allEnvs)
		if err != nil {
			return false, "", fmt.Errorf("implies right-hand side: %w", err)
		}
		if rhsTrue {
			return true, fmt.Sprintf("premise true (%s) and consequent true (%s)", lhsMsg, rhsMsg), nil
		}
		return false, fmt.Sprintf("premise true (%s) but consequent failed (%s)", lhsMsg, rhsMsg), nil
	}

	return evalAtomic(trimmed, fileFilter, env, allEnvs)
}

// evalCondition evaluates either an atomic assertion or a bare boolean key (truthy check)
// used on either side of `implies`.
func evalCondition(expr, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) (bool, string, error) {
	trimmed := strings.TrimSpace(expr)
	if isAtomicExpr(trimmed) {
		return evalAtomic(trimmed, fileFilter, env, allEnvs)
	}
	// Bare key truthy evaluation (missing or falsy -> false; true/1/yes/on -> true).
	val, ok := resolveKeyRef(trimmed, fileFilter, env, allEnvs)
	if !ok {
		return false, fmt.Sprintf("%s=<missing>", trimmed), nil
	}
	return isTruthy(val), fmt.Sprintf("%s=%q", trimmed, val), nil
}

func isAtomicExpr(expr string) bool {
	lower := strings.ToLower(strings.TrimSpace(expr))
	if strings.HasSuffix(lower, " not exists") || strings.HasSuffix(lower, " exists") ||
		strings.HasPrefix(lower, "exists(") || strings.HasPrefix(lower, "not exists(") {
		return true
	}
	if _, _, ok := splitKeywordOp(expr, "between"); ok {
		return true
	}
	for _, op := range []string{"==", "!=", "<=", ">=", "<", ">"} {
		if _, _, ok := splitOutsideQuotes(expr, op); ok {
			return true
		}
	}
	return false
}

func evalAtomic(expr, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) (bool, string, error) {
	trimmed := strings.TrimSpace(expr)
	lower := strings.ToLower(trimmed)

	// 1. "not exists" / "exists"
	if strings.HasPrefix(lower, "not exists(") && strings.HasSuffix(trimmed, ")") {
		key := strings.TrimSpace(trimmed[len("not exists(") : len(trimmed)-1])
		return evalNotExists(key, fileFilter, env, allEnvs), formatExistsMsg(key, fileFilter, env, allEnvs, false), nil
	}
	if strings.HasPrefix(lower, "exists(") && strings.HasSuffix(trimmed, ")") {
		key := strings.TrimSpace(trimmed[len("exists(") : len(trimmed)-1])
		return evalExists(key, fileFilter, env, allEnvs), formatExistsMsg(key, fileFilter, env, allEnvs, true), nil
	}
	if strings.HasSuffix(lower, " not exists") {
		key := strings.TrimSpace(trimmed[:len(trimmed)-len(" not exists")])
		return evalNotExists(key, fileFilter, env, allEnvs), formatExistsMsg(key, fileFilter, env, allEnvs, false), nil
	}
	if strings.HasSuffix(lower, " exists") {
		key := strings.TrimSpace(trimmed[:len(trimmed)-len(" exists")])
		return evalExists(key, fileFilter, env, allEnvs), formatExistsMsg(key, fileFilter, env, allEnvs, true), nil
	}

	// 2. "<key> between <min> and <max>"
	if lhs, rest, ok := splitKeywordOp(trimmed, "between"); ok {
		minExpr, maxExpr, okAnd := splitKeywordOp(rest, "and")
		if !okAnd {
			return false, "", fmt.Errorf("invalid between expression %q: expected '<key> between <min> and <max>'", trimmed)
		}
		lhsVal, found := resolveKeyRef(lhs, fileFilter, env, allEnvs)
		if !found {
			return false, fmt.Sprintf("key %q is missing", lhs), nil
		}
		minVal, err := resolveOperandValue(minExpr, fileFilter, env, allEnvs)
		if err != nil {
			return false, err.Error(), nil
		}
		maxVal, err := resolveOperandValue(maxExpr, fileFilter, env, allEnvs)
		if err != nil {
			return false, err.Error(), nil
		}
		qVal, okVal := ParseQuantity(lhsVal)
		qMin, okMin := ParseQuantity(minVal)
		qMax, okMax := ParseQuantity(maxVal)
		if !okVal || !okMin || !okMax {
			return false, fmt.Sprintf("cannot parse quantities for between: %s=%q, bounds=[%q, %q]", lhs, lhsVal, minVal, maxVal), nil
		}
		cmpMin, err := CompareQuantities(qVal, qMin)
		if err != nil {
			return false, err.Error(), nil
		}
		cmpMax, err := CompareQuantities(qVal, qMax)
		if err != nil {
			return false, err.Error(), nil
		}
		if cmpMin >= 0 && cmpMax <= 0 {
			return true, fmt.Sprintf("%s=%s is within [%s, %s]", lhs, lhsVal, minVal, maxVal), nil
		}
		return false, fmt.Sprintf("%s=%s is outside [%s, %s]", lhs, lhsVal, minVal, maxVal), nil
	}

	// 3. Binary comparison: ==, !=, <=, >=, <, >
	for _, op := range []string{"==", "!=", "<=", ">=", "<", ">"} {
		if lhsRaw, rhsRaw, ok := splitOutsideQuotes(trimmed, op); ok {
			lhsKey := strings.TrimSpace(lhsRaw)
			rhsExpr := strings.TrimSpace(rhsRaw)
			if lhsKey == "" || rhsExpr == "" {
				return false, "", fmt.Errorf("incomplete comparison %q", trimmed)
			}

			lhsVal, found := resolveKeyRef(lhsKey, fileFilter, env, allEnvs)
			if !found {
				return false, fmt.Sprintf("key %q is missing", lhsKey), nil
			}

			rhsVal, err := resolveOperandValue(rhsExpr, fileFilter, env, allEnvs)
			if err != nil {
				return false, err.Error(), nil
			}

			passed, msg, cmpErr := compareValues(lhsKey, lhsVal, op, rhsExpr, rhsVal)
			if cmpErr != nil {
				return false, cmpErr.Error(), nil
			}
			return passed, msg, nil
		}
	}

	return false, "", fmt.Errorf("unsupported assertion syntax %q", expr)
}

func evalExists(key, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) bool {
	_, ok := resolveKeyRef(key, fileFilter, env, allEnvs)
	return ok
}

func evalNotExists(key, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) bool {
	_, ok := resolveKeyRef(key, fileFilter, env, allEnvs)
	return !ok
}

func formatExistsMsg(key, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig, wantExists bool) string {
	val, ok := resolveKeyRef(key, fileFilter, env, allEnvs)
	if wantExists {
		if ok {
			return fmt.Sprintf("%s exists (%q)", key, val)
		}
		return fmt.Sprintf("%s does not exist", key)
	}
	if !ok {
		return fmt.Sprintf("%s is absent", key)
	}
	return fmt.Sprintf("%s unexpectedly exists (%q)", key, val)
}

func compareValues(lhsKey, lhsVal, op, rhsExpr, rhsVal string) (bool, string, error) {
	switch op {
	case "==":
		if valuesEqual(lhsVal, rhsVal) {
			return true, fmt.Sprintf("%s=%q == %q", lhsKey, lhsVal, rhsVal), nil
		}
		return false, fmt.Sprintf("%s=%q != expected %q", lhsKey, lhsVal, rhsVal), nil
	case "!=":
		if !valuesEqual(lhsVal, rhsVal) {
			return true, fmt.Sprintf("%s=%q != %q", lhsKey, lhsVal, rhsVal), nil
		}
		return false, fmt.Sprintf("%s=%q unexpectedly equals %q", lhsKey, lhsVal, rhsVal), nil
	}

	qLhs, okL := ParseQuantity(lhsVal)
	qRhs, okR := ParseQuantity(rhsVal)
	if !okL || !okR {
		return false, "", fmt.Errorf("cannot order-compare non-numeric values: %s=%q %s %s (%q)", lhsKey, lhsVal, op, rhsExpr, rhsVal)
	}
	cmp, err := CompareQuantities(qLhs, qRhs)
	if err != nil {
		return false, "", err
	}

	var passed bool
	switch op {
	case "<":
		passed = cmp < 0
	case "<=":
		passed = cmp <= 0
	case ">":
		passed = cmp > 0
	case ">=":
		passed = cmp >= 0
	}

	if passed {
		return true, fmt.Sprintf("%s=%s %s %s", lhsKey, lhsVal, op, rhsVal), nil
	}
	return false, fmt.Sprintf("%s=%s failed %s %s (%s)", lhsKey, lhsVal, op, rhsVal, rhsExpr), nil
}

func valuesEqual(a, b string) bool {
	if a == b {
		return true
	}
	// Canonical boolean equality.
	if ba, okA := parseBool(a); okA {
		if bb, okB := parseBool(b); okB {
			return ba == bb
		}
	}
	// Unit-aware quantity equality (e.g. 1000ms == 1s, 1024Mi == 1Gi).
	if qa, okA := ParseQuantity(a); okA {
		if qb, okB := ParseQuantity(b); okB {
			if cmp, err := CompareQuantities(qa, qb); err == nil {
				return cmp == 0
			}
		}
	}
	return false
}

// resolveOperandValue resolves the right-hand side of a comparison or bound:
// quoted literal -> env-qualified reference (<env>.<key>) -> quantity/bool literal -> same-env key -> bare literal.
func resolveOperandValue(raw, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("empty operand")
	}
	if isQuoted(trimmed) {
		return unquoteLiteral(trimmed), nil
	}

	// Check env-qualified reference (e.g. staging.http.timeout or dev.db.pool.maxSize).
	if targetEnv, subKey, ok := splitEnvPrefix(trimmed, allEnvs); ok {
		val, found := LookupKey(targetEnv, fileFilter, subKey)
		if !found {
			return "", fmt.Errorf("referenced key %q not found in env %q", subKey, targetEnv.Name)
		}
		return val, nil
	}

	// Numeric, duration, size, or boolean literal.
	if _, ok := parseBool(trimmed); ok {
		return trimmed, nil
	}
	if _, ok := ParseQuantity(trimmed); ok {
		return trimmed, nil
	}

	// Same-env key reference (e.g. requests.memory <= limits.memory).
	if val, found := LookupKey(env, fileFilter, trimmed); found {
		return val, nil
	}

	// Fall back to bare string literal (e.g. db.sslMode == require).
	return trimmed, nil
}

func resolveKeyRef(raw, fileFilter string, env *parser.EnvConfig, allEnvs map[string]*parser.EnvConfig) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if targetEnv, subKey, ok := splitEnvPrefix(trimmed, allEnvs); ok {
		return LookupKey(targetEnv, fileFilter, subKey)
	}
	return LookupKey(env, fileFilter, trimmed)
}

func splitEnvPrefix(expr string, allEnvs map[string]*parser.EnvConfig) (*parser.EnvConfig, string, bool) {
	if _, _, isFileKey := splitFileKey(expr); isFileKey {
		// Check if an explicit env prefix precedes the file:key (e.g. "staging.config/app.json:key").
		if dot := strings.IndexByte(expr, '.'); dot > 0 && dot < len(expr)-1 {
			if target, ok := allEnvs[expr[:dot]]; ok {
				rest := expr[dot+1:]
				if _, _, restIsFileKey := splitFileKey(rest); restIsFileKey {
					return target, rest, true
				}
			}
		}
		return nil, "", false
	}
	dot := strings.IndexByte(expr, '.')
	if dot <= 0 || dot == len(expr)-1 {
		return nil, "", false
	}
	envName := expr[:dot]
	if target, ok := allEnvs[envName]; ok {
		return target, expr[dot+1:], true
	}
	return nil, "", false
}

// LookupKey finds key within an environment's parsed config files.
// Supports inline "<relative-file>:<key>" cross-file syntax, explicit fileFilter,
// direct key match, and fallback to "doc[0].<key>" for multi-document YAML convenience.
func LookupKey(env *parser.EnvConfig, fileFilter, key string) (string, bool) {
	if env == nil {
		return "", false
	}

	// Support explicit "<relative-file>:<key>" syntax (takes precedence over rule-level fileFilter
	// so cross-file assertions like `config/app.json:a implies k8s/deployment.yaml:b` work cleanly).
	if candidateFile, candidateKey, ok := splitFileKey(key); ok {
		kv, exists := env.Files[candidateFile]
		if !exists {
			return "", false
		}
		return lookupInFileMap(kv, candidateKey)
	}

	if fileFilter != "" {
		kv := env.Files[normalizeFilePath(fileFilter)]
		if kv == nil {
			return "", false
		}
		return lookupInFileMap(kv, key)
	}

	files := make([]string, 0, len(env.Files))
	for f := range env.Files {
		files = append(files, f)
	}
	sort.Strings(files)

	for _, f := range files {
		if v, ok := env.Files[f][key]; ok {
			return v, true
		}
	}

	// Convenience fallback for multi-doc YAML: allow "spec.replicas" to match "doc[0].spec.replicas".
	if !strings.HasPrefix(key, "doc[") {
		docKey := "doc[0]." + key
		for _, f := range files {
			if v, ok := env.Files[f][docKey]; ok {
				return v, true
			}
		}
	}

	return "", false
}

func lookupInFileMap(kv map[string]string, key string) (string, bool) {
	if kv == nil {
		return "", false
	}
	if v, ok := kv[key]; ok {
		return v, true
	}
	if !strings.HasPrefix(key, "doc[") {
		if v, ok := kv["doc[0]."+key]; ok {
			return v, true
		}
	}
	return "", false
}

// splitFileKey parses optional "<relative-file>:<key>" references (e.g. "config/app.json:http.timeout"
// or "k8s/deployment.yaml:doc[0].spec.ports[0].port").
func splitFileKey(expr string) (file, key string, ok bool) {
	colon := strings.IndexByte(expr, ':')
	if colon <= 0 || colon >= len(expr)-1 {
		return "", "", false
	}
	rawFile := strings.TrimSpace(expr[:colon])
	rawKey := strings.TrimSpace(expr[colon+1:])
	if rawFile == "" || rawKey == "" {
		return "", "", false
	}
	// Ensure the left side looks like a supported config filename or slash path,
	// avoiding confusion with URL schemes like "https://...".
	if strings.HasPrefix(rawKey, "//") {
		return "", "", false
	}
	normFile := normalizeFilePath(rawFile)
	if !parser.SupportedExtension(normFile) && !strings.Contains(normFile, "/") {
		return "", "", false
	}
	return normFile, rawKey, true
}

func normalizeFilePath(p string) string {
	cleaned := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p)))
	return strings.TrimPrefix(cleaned, "./")
}

// RenderReport formats a SuiteResult as table, md, or json.
func RenderReport(w io.Writer, res *SuiteResult, format string) error {
	if res == nil {
		res = &SuiteResult{}
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "table":
		return renderEvalTable(w, res)
	case "md", "markdown":
		return renderEvalMarkdown(w, res)
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	default:
		return fmt.Errorf("unsupported format %q (supported: table, md, json)", format)
	}
}

func renderEvalTable(w io.Writer, res *SuiteResult) error {
	if _, err := fmt.Fprintf(w, "DriftSieve Test Report | Environments: %s | Passed: %d/%d | Failed: %d\n\n",
		strings.Join(res.Environments, ", "), res.Passed, res.Total, res.Failed); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "STATUS\tENV\tRULE\tASSERT\tDETAILS"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(tw, "------\t---\t----\t------\t-------"); err != nil {
		return err
	}
	for _, c := range res.Checks {
		status := "PASS"
		if !c.Passed {
			status = "FAIL"
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", status, c.Env, c.RuleName, c.Assert, c.Message); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func renderEvalMarkdown(w io.Writer, res *SuiteResult) error {
	if _, err := fmt.Fprintf(w, "## DriftSieve Config Test Report\n\n**Environments:** `%s` | **Passed:** %d/%d | **Failed:** %d\n\n",
		strings.Join(res.Environments, "`, `"), res.Passed, res.Total, res.Failed); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "| Status | Env | Rule | Assert | Details |"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "| --- | --- | --- | --- | --- |"); err != nil {
		return err
	}
	for _, c := range res.Checks {
		status := "PASS"
		if !c.Passed {
			status = "**FAIL**"
		}
		if _, err := fmt.Fprintf(w, "| %s | `%s` | %s | `%s` | %s |\n",
			status,
			escapeMD(c.Env),
			escapeMD(c.RuleName),
			escapeMD(c.Assert),
			escapeMD(c.Message),
		); err != nil {
			return err
		}
	}
	return nil
}

func escapeMD(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "|", `\|`)
}

// --- Parsing helpers ---

func splitOutsideQuotes(s, sep string) (string, string, bool) {
	inSingle, inDouble := false, false
	depth := 0
	for i := 0; i <= len(s)-len(sep); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		if ch == '(' || ch == '[' {
			depth++
			continue
		}
		if ch == ')' || ch == ']' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && strings.HasPrefix(s[i:], sep) {
			// Avoid matching '<' or '>' when part of '<=' or '>='.
			if (sep == "<" || sep == ">") && i+1 < len(s) && s[i+1] == '=' {
				continue
			}
			return s[:i], s[i+len(sep):], true
		}
	}
	return "", "", false
}

func splitKeywordOp(s, kw string) (string, string, bool) {
	lower := strings.ToLower(s)
	kwLower := strings.ToLower(kw)
	inSingle, inDouble := false, false
	depth := 0
	for i := 0; i <= len(lower)-len(kwLower); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		if ch == '(' || ch == '[' {
			depth++
			continue
		}
		if ch == ')' || ch == ']' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && strings.HasPrefix(lower[i:], kwLower) {
			prevOK := i > 0 && (s[i-1] == ' ' || s[i-1] == '\t')
			nextIdx := i + len(kwLower)
			nextOK := nextIdx < len(s) && (s[nextIdx] == ' ' || s[nextIdx] == '\t')
			if prevOK && nextOK {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[nextIdx:]), true
			}
		}
	}
	return "", "", false
}

func splitLogical(s, wordOp, symOp string) []string {
	var parts []string
	inSingle, inDouble := false, false
	depth := 0
	last := 0
	lower := strings.ToLower(s)

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		if ch == '(' || ch == '[' {
			depth++
			continue
		}
		if ch == ')' || ch == ']' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 {
			continue
		}
		if strings.HasPrefix(s[i:], symOp) {
			parts = append(parts, strings.TrimSpace(s[last:i]))
			i += len(symOp) - 1
			last = i + 1
			continue
		}
		if strings.HasPrefix(lower[i:], wordOp) {
			prevOK := i > 0 && (s[i-1] == ' ' || s[i-1] == '\t')
			nextIdx := i + len(wordOp)
			nextOK := nextIdx < len(s) && (s[nextIdx] == ' ' || s[nextIdx] == '\t')
			if prevOK && nextOK {
				parts = append(parts, strings.TrimSpace(s[last:i]))
				i = nextIdx - 1
				last = nextIdx
			}
		}
	}
	if len(parts) > 0 {
		parts = append(parts, strings.TrimSpace(s[last:]))
	}
	return parts
}

func parseStringList(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
		return nil, fmt.Errorf("expected bracketed list [...], got %q", raw)
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	if inner == "" {
		return nil, nil
	}
	rawItems := strings.Split(inner, ",")
	out := make([]string, 0, len(rawItems))
	for _, item := range rawItems {
		val := unquoteLiteral(strings.TrimSpace(item))
		if val != "" {
			out = append(out, val)
		}
	}
	return out, nil
}

func isQuoted(s string) bool {
	return len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\''))
}

func unquoteLiteral(s string) string {
	if isQuoted(s) {
		return s[1 : len(s)-1]
	}
	return s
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

func isTruthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on", "enabled":
		return true
	default:
		return false
	}
}
