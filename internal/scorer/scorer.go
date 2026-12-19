package scorer

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
	"github.com/chandanasrividya99/driftsieve/internal/graph"
	"github.com/chandanasrividya99/driftsieve/internal/learner"
)

// Severity represents a human-readable risk tier derived from a 0-100 score.
type Severity string

const (
	SeverityLow      Severity = "LOW"
	SeverityMedium   Severity = "MEDIUM"
	SeverityHigh     Severity = "HIGH"
	SeverityCritical Severity = "CRITICAL"
)

// Classification represents whether a diff looks like expected variance or drift.
type Classification = learner.Classification

const (
	ClassExpected        = learner.ClassExpected
	ClassSuspicious      = learner.ClassSuspicious
	ClassAccidentalDrift = learner.ClassAccidentalDrift
)

// ScoredDiff pairs a semantic diff with its computed 0-100 risk score and rationale.
type ScoredDiff struct {
	differ.Diff
	Score          int                 `json:"score"`
	Severity       Severity            `json:"severity"`
	Classification Classification      `json:"classification"`
	Reason         string              `json:"reason"`
	History        *learner.KeyHistory `json:"history,omitempty"`
	BlastRadius    *graph.BlastRadius  `json:"blastRadius,omitempty"`
}

// Result holds ordered environment names and diffs sorted from highest risk to lowest.
type Result struct {
	Environments   []string     `json:"environments"`
	HasBlastRadius bool         `json:"hasBlastRadius,omitempty"`
	Diffs          []ScoredDiff `json:"diffs"`
}

type priorRule struct {
	tokens   []string
	score    int
	category string
	expected bool
	security bool
	resource bool
	debug    bool
}

var builtInPriors = []priorRule{
	{
		tokens:   []string{"secret", "secrets", "password", "passwd", "token", "apikey", "credential", "credentials", "privatekey", "kms", "encryption"},
		score:    85,
		category: "security/credential key",
		security: true,
	},
	{
		tokens:   []string{"tls", "ssl", "mtls", "auth", "oauth", "jwt", "rbac", "cert", "certificate", "cipher", "cors", "insecure", "skipverify"},
		score:    80,
		category: "security/TLS/auth key",
		security: true,
	},
	{
		tokens:   []string{"timeout", "timeouts", "deadline", "readtimeout", "writetimeout", "idletimeout", "connecttimeout"},
		score:    75,
		category: "timeout/resilience key",
		resource: true,
	},
	{
		tokens:   []string{"pool", "maxsize", "maxconn", "maxconnections", "maxidle", "maxopen", "connection", "connections", "keepalive"},
		score:    72,
		category: "connection/pool sizing key",
		resource: true,
	},
	{
		tokens:   []string{"limit", "limits", "memory", "cpu", "oom", "heap", "quota"},
		score:    70,
		category: "resource limit key",
		resource: true,
	},
	{
		tokens:   []string{"retry", "retries", "backoff", "circuit", "breaker", "ratelimit", "throttle", "concurrency", "threads", "workers", "queue"},
		score:    65,
		category: "resilience/concurrency key",
		resource: true,
	},
	{
		tokens:   []string{"debug", "trace", "pprof", "profiler"},
		score:    55,
		category: "debug/diagnostics setting",
		debug:    true,
	},
	{
		tokens:   []string{"cache", "ttl", "batch", "port", "feature", "flag", "flags", "enabled", "disabled", "sample", "sampling", "cron", "schedule", "storage", "bucket", "region", "metrics"},
		score:    40,
		category: "runtime operational key",
	},
	{
		tokens:   []string{"replicas", "replica", "minreplicas", "maxreplicas"},
		score:    15,
		category: "expected environment variance (scaling)",
		expected: true,
	},
	{
		tokens:   []string{"url", "uri", "host", "hostname", "endpoint", "domain", "fqdn", "ingress", "baseurl"},
		score:    12,
		category: "expected environment variance (endpoint/host)",
		expected: true,
	},
	{
		tokens:   []string{"env", "environment", "stage", "namespace", "cluster", "label", "labels", "tag", "tags", "banner", "title", "loglevel"},
		score:    10,
		category: "expected environment variance (environment metadata)",
		expected: true,
	},
}

// ScoreAll evaluates every diff in res using built-in risk priors (v1 mode, without git history)
// and returns them sorted by Score descending, then File and Key ascending.
func ScoreAll(res *differ.Result) *Result {
	return ScoreAllWithSignals(res, nil, nil)
}

// ScoreAllWithHistory evaluates every diff in res combining built-in priors with learned git history.
// When history is nil or unavailable, it degrades cleanly to v1 heuristic scoring.
func ScoreAllWithHistory(res *differ.Result, history *learner.Result) *Result {
	return ScoreAllWithSignals(res, history, nil)
}

// ScoreAllWithSignals evaluates every diff in res combining built-in priors, learned git history,
// and static config-to-code blast radius signals.
func ScoreAllWithSignals(res *differ.Result, history *learner.Result, depGraph *graph.Result) *Result {
	if res == nil {
		return &Result{}
	}
	hasBlastRadius := depGraph != nil && depGraph.Scanned
	scored := make([]ScoredDiff, 0, len(res.Diffs))
	for _, d := range res.Diffs {
		var keyHist *learner.KeyHistory
		if history != nil && history.Available {
			keyHist = history.Lookup(d.File, d.Key)
		}
		var br *graph.BlastRadius
		if hasBlastRadius {
			br = depGraph.Lookup(d.File, d.Key)
		}
		scored = append(scored, ScoreDiffWithSignals(d, res.Environments, keyHist, br))
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		if scored[i].File != scored[j].File {
			return scored[i].File < scored[j].File
		}
		return scored[i].Key < scored[j].Key
	})
	return &Result{
		Environments:   append([]string(nil), res.Environments...),
		HasBlastRadius: hasBlastRadius,
		Diffs:          scored,
	}
}

// ScoreDiff computes a v1 0-100 risk score, severity, classification, and explanation for a single diff.
func ScoreDiff(d differ.Diff, envs []string) ScoredDiff {
	return ScoreDiffWithSignals(d, envs, nil, nil)
}

// ScoreDiffWithHistory computes a 0-100 risk score combining built-in priors, v1 semantic signals,
// classification multipliers, and git history signals (variance ratio, reverts, hotfixes, rapid churn).
func ScoreDiffWithHistory(d differ.Diff, envs []string, hist *learner.KeyHistory) ScoredDiff {
	return ScoreDiffWithSignals(d, envs, hist, nil)
}

// ScoreDiffWithSignals computes a 0-100 risk score combining all 3 signals:
// built-in priors, learned git history, and static config-to-code blast radius.
func ScoreDiffWithSignals(d differ.Diff, envs []string, hist *learner.KeyHistory, br *graph.BlastRadius) ScoredDiff {
	tokens := tokenizeKey(d.Key)
	rule, matchedToken := matchPrior(tokens)

	score := 30
	reasons := []string{"general configuration difference"}
	if rule != nil {
		score = rule.score
		reasons = []string{fmt.Sprintf("%s (%s)", rule.category, matchedToken)}
	}

	isExpected := rule != nil && rule.expected
	isSecurity := rule != nil && rule.security
	isResource := rule != nil && rule.resource
	isDebug := rule != nil && rule.debug

	// Signal 1: Single-environment outlier across 3+ environments for non-expected keys.
	if !isExpected && len(envs) >= 3 {
		if outlierEnv, ok := detectSingleOutlier(d, envs); ok {
			if isProdLike(outlierEnv) || outlierEnv == envs[len(envs)-1] {
				score += 15
			} else {
				score += 8
			}
			reasons = append(reasons, fmt.Sprintf("diverges only in %s", outlierEnv))
		}
	}

	// Signal 2: Missing key in downstream environment on high-risk prior.
	if d.Type == differ.DiffRemoved && score >= 65 {
		score += 10
		reasons = append(reasons, "missing in downstream environment")
	}

	// Signal 3: Security control weakened (e.g., tls enabled -> false, or insecure -> true).
	weakenedSecurity := isSecurity && securityWeakened(d, envs, tokens)
	if weakenedSecurity {
		score += 15
		reasons = append(reasons, "security control weakened")
	}

	// Signal 4: Debug/trace enabled in a prod-like environment.
	if isDebug && enabledInProd(d, envs) {
		score += 20
		reasons = append(reasons, "enabled in production environment")
	}

	// Signal 5: Large numeric change (>=5x or zeroed) on reliability/resource keys.
	if isResource && hasLargeMagnitudeChange(d, envs) {
		score += 10
		reasons = append(reasons, "large magnitude change")
	}

	// Phase 2: Combine learned git history classification + multipliers + churn/revert boosts.
	var classification Classification
	if hist != nil && hist.HasSufficientHistory() {
		histClass := learner.Classify(hist, isExpected, score)
		reasons = append(reasons, formatVarianceEvidence(hist, histClass))
		classification = histClass
		// Never down-weight weakened security controls (e.g., tls.enabled=false in prod) as EXPECTED.
		if weakenedSecurity && classification == ClassExpected {
			classification = ClassSuspicious
		} else {
			score = applyClassificationMultiplier(score, classification)
		}
	} else {
		classification = learner.Classify(nil, isExpected, score)
	}

	if hist != nil {
		boost, churnReasons := computeChurnBoost(hist)
		score += boost
		reasons = append(reasons, churnReasons...)
	}

	// Phase 3: Apply static config-to-code blast radius boost.
	var attachedBR *graph.BlastRadius
	if br != nil && len(br.AffectedServices) > 0 {
		brBoost, brReason := computeBlastRadiusBoost(br, classification)
		score += brBoost
		if brReason != "" {
			reasons = append(reasons, brReason)
		}
		brCopy := *br
		brCopy.AffectedServices = append([]string(nil), br.AffectedServices...)
		brCopy.AffectedFiles = append([]string(nil), br.AffectedFiles...)
		attachedBR = &brCopy
	}

	score = clampScore(score)
	severity := severityForScore(score)

	var attachedHist *learner.KeyHistory
	if hist != nil && (hist.TotalSamples > 0 || hist.TouchCount > 0) {
		hCopy := *hist
		attachedHist = &hCopy
	}

	return ScoredDiff{
		Diff:           d,
		Score:          score,
		Severity:       severity,
		Classification: classification,
		Reason:         strings.Join(reasons, "; "),
		History:        attachedHist,
		BlastRadius:    attachedBR,
	}
}

func computeBlastRadiusBoost(br *graph.BlastRadius, cls Classification) (int, string) {
	if br == nil || len(br.AffectedServices) == 0 {
		return 0, ""
	}
	svcCount := len(br.AffectedServices)
	fileCount := len(br.AffectedFiles)

	var boost int
	switch {
	case svcCount == 1 && fileCount <= 1:
		boost = 4
	case svcCount == 1:
		boost = 8
	case svcCount == 2:
		boost = 12
	case svcCount == 3:
		boost = 20
	default:
		boost = 25
	}

	if cls == ClassExpected {
		boost = int(math.Round(float64(boost) * 0.25))
	}

	svcList := formatServiceList(br.AffectedServices, 5)
	var reason string
	if svcCount == 1 {
		if fileCount > 1 {
			reason = fmt.Sprintf("referenced by 1 service (%s) across %d files", svcList, fileCount)
		} else {
			reason = fmt.Sprintf("referenced by 1 service (%s)", svcList)
		}
	} else {
		reason = fmt.Sprintf("referenced by %d services (%s)", svcCount, svcList)
	}
	return boost, reason
}

func formatServiceList(services []string, maxShow int) string {
	if len(services) <= maxShow {
		return strings.Join(services, ", ")
	}
	return fmt.Sprintf("%s, +%d more", strings.Join(services[:maxShow], ", "), len(services)-maxShow)
}

func applyClassificationMultiplier(score int, cls Classification) int {
	switch cls {
	case ClassExpected:
		return int(math.Round(float64(score) * 0.45))
	case ClassAccidentalDrift:
		return int(math.Round(float64(score) * 1.30))
	default:
		return score
	}
}

func formatVarianceEvidence(hist *learner.KeyHistory, cls Classification) string {
	switch {
	case hist.DifferedSamples == 0:
		return fmt.Sprintf("historically identical across envs (0/%d commits)", hist.TotalSamples)
	case cls == ClassAccidentalDrift:
		return fmt.Sprintf("rarely differs across envs (%d/%d commits)", hist.DifferedSamples, hist.TotalSamples)
	case cls == ClassExpected:
		return fmt.Sprintf("historically differs across envs (%d/%d commits)", hist.DifferedSamples, hist.TotalSamples)
	default:
		return fmt.Sprintf("intermittently differs across envs (%d/%d commits)", hist.DifferedSamples, hist.TotalSamples)
	}
}

func computeChurnBoost(hist *learner.KeyHistory) (int, []string) {
	var reasons []string
	boost := 0

	if hist.RevertCount > 0 {
		b := hist.RevertCount * 15
		if b > 30 {
			b = 30
		}
		boost += b
		if hist.RevertCount == 1 {
			reasons = append(reasons, "touched in 1 revert")
		} else {
			reasons = append(reasons, fmt.Sprintf("touched in %d reverts", hist.RevertCount))
		}
	}

	if hist.HotfixCount > 0 {
		b := hist.HotfixCount * 10
		if b > 20 {
			b = 20
		}
		boost += b
		if hist.HotfixCount == 1 {
			reasons = append(reasons, "touched in 1 hotfix")
		} else {
			reasons = append(reasons, fmt.Sprintf("touched in %d hotfixes", hist.HotfixCount))
		}
	}

	if hist.RapidFollowUpCount > 0 {
		b := hist.RapidFollowUpCount * 8
		if b > 16 {
			b = 16
		}
		boost += b
		if hist.RapidFollowUpCount == 1 {
			reasons = append(reasons, "1 rapid follow-up edit within 48h")
		} else {
			reasons = append(reasons, fmt.Sprintf("%d rapid follow-up edits within 48h", hist.RapidFollowUpCount))
		}
	}

	if boost > 35 {
		boost = 35
	}
	return boost, reasons
}

func matchPrior(tokens []string) (*priorRule, string) {
	tokenSet := make(map[string]struct{}, len(tokens)*2)
	for i, tok := range tokens {
		tokenSet[tok] = struct{}{}
		// Also form adjacent bigrams (e.g. "max"+"size" -> "maxsize", "log"+"level" -> "loglevel").
		if i+1 < len(tokens) {
			tokenSet[tok+tokens[i+1]] = struct{}{}
		}
	}

	// Check high-risk security & reliability priors first (highest score wins).
	var bestHigh *priorRule
	var bestHighToken string
	for i := range builtInPriors {
		r := &builtInPriors[i]
		if !r.security && !r.resource {
			continue
		}
		for _, tok := range r.tokens {
			if _, ok := tokenSet[tok]; ok {
				if bestHigh == nil || r.score > bestHigh.score {
					bestHigh = r
					bestHighToken = tok
				}
				break
			}
		}
	}
	if bestHigh != nil {
		return bestHigh, bestHighToken
	}

	// Check debug priors before expected/operational.
	for i := range builtInPriors {
		r := &builtInPriors[i]
		if !r.debug {
			continue
		}
		for _, tok := range r.tokens {
			if _, ok := tokenSet[tok]; ok {
				return r, tok
			}
		}
	}

	// Check expected environment variance priors (e.g., replicas, url, host, log.level).
	// Special case: "logging.level" or "log.level" -> treat as loglevel.
	if hasAny(tokenSet, "log", "logging", "logger") && hasAny(tokenSet, "level") {
		for i := range builtInPriors {
			if builtInPriors[i].expected && hasSlice(builtInPriors[i].tokens, "loglevel") {
				return &builtInPriors[i], "log.level"
			}
		}
	}
	for i := range builtInPriors {
		r := &builtInPriors[i]
		if !r.expected {
			continue
		}
		for _, tok := range r.tokens {
			if _, ok := tokenSet[tok]; ok {
				return r, tok
			}
		}
	}

	// Check general operational priors.
	for i := range builtInPriors {
		r := &builtInPriors[i]
		if r.security || r.resource || r.debug || r.expected {
			continue
		}
		for _, tok := range r.tokens {
			if _, ok := tokenSet[tok]; ok {
				return r, tok
			}
		}
	}

	return nil, ""
}

// tokenizeKey splits a flattened config key into lowercase words, splitting on punctuation
// and camelCase boundaries (e.g. "db.pool.maxSize" -> ["db", "pool", "max", "size"]).
func tokenizeKey(key string) []string {
	var tokens []string
	var cur []rune
	runes := []rune(key)

	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}

	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := runes[i-1]
			nextIsLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextIsLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return tokens
}

func detectSingleOutlier(d differ.Diff, envs []string) (string, bool) {
	if len(envs) < 3 {
		return "", false
	}
	counts := make(map[string]int, len(envs))
	envKey := make(map[string]string, len(envs))
	for _, env := range envs {
		val := d.Values[env]
		encoded := "<missing>"
		if val != nil {
			encoded = "v:" + *val
		}
		counts[encoded]++
		envKey[env] = encoded
	}
	if len(counts) != 2 {
		return "", false
	}
	for _, env := range envs {
		if counts[envKey[env]] == 1 {
			return env, true
		}
	}
	return "", false
}

func securityWeakened(d differ.Diff, envs []string, tokens []string) bool {
	isInsecureFlag := false
	for _, t := range tokens {
		if t == "insecure" || t == "skipverify" {
			isInsecureFlag = true
			break
		}
	}
	if !isInsecureFlag {
		for i := 0; i+1 < len(tokens); i++ {
			if tokens[i]+tokens[i+1] == "skipverify" {
				isInsecureFlag = true
				break
			}
		}
	}

	hasTrue := false
	hasFalse := false
	for _, env := range envs {
		v := d.Values[env]
		if v == nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(*v)) {
		case "true", "1", "yes", "enabled", "on":
			hasTrue = true
		case "false", "0", "no", "disabled", "off", "none":
			hasFalse = true
		}
	}
	if !hasTrue || !hasFalse {
		return false
	}
	// If it's an insecure/skipVerify flag, flipping to true weakens security;
	// otherwise flipping from true to false weakens security.
	if isInsecureFlag {
		for _, env := range envs[1:] {
			if v := d.Values[env]; v != nil && isTruthy(*v) {
				return true
			}
		}
		return false
	}
	for _, env := range envs[1:] {
		if v := d.Values[env]; v != nil && isFalsy(*v) {
			return true
		}
	}
	return false
}

func enabledInProd(d differ.Diff, envs []string) bool {
	for _, env := range envs {
		if !isProdLike(env) {
			continue
		}
		if v := d.Values[env]; v != nil && isTruthy(*v) {
			return true
		}
	}
	return false
}

func hasLargeMagnitudeChange(d differ.Diff, envs []string) bool {
	var nums []float64
	for _, env := range envs {
		v := d.Values[env]
		if v == nil {
			continue
		}
		n, ok := parseQuantity(*v)
		if !ok {
			return false
		}
		nums = append(nums, n)
	}
	if len(nums) < 2 {
		return false
	}
	minVal, maxVal := nums[0], nums[0]
	for _, n := range nums[1:] {
		if n < minVal {
			minVal = n
		}
		if n > maxVal {
			maxVal = n
		}
	}
	if minVal == 0 && maxVal > 0 {
		return true
	}
	if minVal > 0 && maxVal/minVal >= 5.0 {
		return true
	}
	return false
}

// parseQuantity parses plain numbers as well as common duration and Kubernetes resource units.
func parseQuantity(s string) (float64, bool) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return 0, false
	}

	unitMultipliers := []struct {
		suffix string
		mult   float64
	}{
		{"ms", 0.001},
		{"us", 0.000001},
		{"µs", 0.000001},
		{"ns", 1e-9},
		{"Ki", 1024},
		{"Mi", 1024 * 1024},
		{"Gi", 1024 * 1024 * 1024},
		{"Ti", 1024 * 1024 * 1024 * 1024},
		{"K", 1e3},
		{"M", 1e6},
		{"G", 1e9},
		{"T", 1e12},
		{"m", 0.001}, // millicores or minutes? Works consistently when comparing same-unit quantities.
		{"s", 1},
		{"h", 3600},
	}

	mult := 1.0
	numStr := raw
	for _, u := range unitMultipliers {
		if strings.HasSuffix(raw, u.suffix) && len(raw) > len(u.suffix) {
			candidate := strings.TrimSuffix(raw, u.suffix)
			if v, err := strconv.ParseFloat(candidate, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
				return v * u.mult, true
			}
		}
	}

	v, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v * mult, true
}

func isProdLike(env string) bool {
	lower := strings.ToLower(env)
	return strings.Contains(lower, "prod") || lower == "prd" || strings.HasSuffix(lower, "-prd") || strings.HasPrefix(lower, "prd-")
}

func isTruthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "enabled", "on":
		return true
	default:
		return false
	}
}

func isFalsy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "false", "0", "no", "disabled", "off", "none":
		return true
	default:
		return false
	}
}

func clampScore(s int) int {
	if s < 0 {
		return 0
	}
	if s > 100 {
		return 100
	}
	return s
}

func severityForScore(score int) Severity {
	switch {
	case score >= 75:
		return SeverityCritical
	case score >= 50:
		return SeverityHigh
	case score >= 25:
		return SeverityMedium
	default:
		return SeverityLow
	}
}

func hasAny(set map[string]struct{}, keys ...string) bool {
	for _, k := range keys {
		if _, ok := set[k]; ok {
			return true
		}
	}
	return false
}

func hasSlice(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}
