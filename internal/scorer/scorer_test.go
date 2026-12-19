package scorer

import (
	"strings"
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
	"github.com/chandanasrividya99/driftsieve/internal/graph"
	"github.com/chandanasrividya99/driftsieve/internal/learner"
)

func strPtr(s string) *string {
	return &s
}

func TestScoreDiff(t *testing.T) {
	envs := []string{"dev", "staging", "prod"}

	tests := []struct {
		name            string
		diff            differ.Diff
		wantMinScore    int
		wantMaxScore    int
		wantSeverity    Severity
		wantClass       Classification
		wantReasonParts []string
	}{
		{
			name: "expected replicas variance stays low risk",
			diff: differ.Diff{
				File: "k8s/deployment.yaml",
				Key:  "spec.replicas",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("1"),
					"staging": strPtr("2"),
					"prod":    strPtr("5"),
				},
			},
			wantMinScore:    10,
			wantMaxScore:    20,
			wantSeverity:    SeverityLow,
			wantClass:       ClassExpected,
			wantReasonParts: []string{"expected environment variance", "replicas"},
		},
		{
			name: "expected url variance stays low risk",
			diff: differ.Diff{
				File: "app.json",
				Key:  "api.baseUrl",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("https://dev.example.com"),
					"staging": strPtr("https://staging.example.com"),
					"prod":    strPtr("https://api.example.com"),
				},
			},
			wantMinScore:    10,
			wantMaxScore:    20,
			wantSeverity:    SeverityLow,
			wantClass:       ClassExpected,
			wantReasonParts: []string{"expected environment variance"},
		},
		{
			name: "db pool maxSize outlier and large drop in prod is critical",
			diff: differ.Diff{
				File: "database.properties",
				Key:  "db.pool.maxSize",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("25"),
					"staging": strPtr("25"),
					"prod":    strPtr("3"),
				},
			},
			wantMinScore:    90,
			wantMaxScore:    100,
			wantSeverity:    SeverityCritical,
			wantClass:       ClassAccidentalDrift,
			wantReasonParts: []string{"pool", "diverges only in prod", "large magnitude change"},
		},
		{
			name: "http timeout outlier in prod is critical",
			diff: differ.Diff{
				File: "app.json",
				Key:  "http.timeout",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("5s"),
					"staging": strPtr("5s"),
					"prod":    strPtr("60s"),
				},
			},
			wantMinScore:    90,
			wantMaxScore:    100,
			wantSeverity:    SeverityCritical,
			wantClass:       ClassAccidentalDrift,
			wantReasonParts: []string{"timeout", "diverges only in prod", "large magnitude change"},
		},
		{
			name: "tls disabled in prod hits critical security score",
			diff: differ.Diff{
				File: "app.json",
				Key:  "security.tls.enabled",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("true"),
					"staging": strPtr("true"),
					"prod":    strPtr("false"),
				},
			},
			wantMinScore:    95,
			wantMaxScore:    100,
			wantSeverity:    SeverityCritical,
			wantClass:       ClassAccidentalDrift,
			wantReasonParts: []string{"tls", "security control weakened"},
		},
		{
			name: "debug enabled in prod is high/critical",
			diff: differ.Diff{
				File: "app.json",
				Key:  "server.debug",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("false"),
					"staging": strPtr("false"),
					"prod":    strPtr("true"),
				},
			},
			wantMinScore:    85,
			wantMaxScore:    100,
			wantSeverity:    SeverityCritical,
			wantClass:       ClassAccidentalDrift,
			wantReasonParts: []string{"debug", "enabled in production"},
		},
		{
			name: "missing resource limit in prod increases score",
			diff: differ.Diff{
				File: "k8s/deployment.yaml",
				Key:  "spec.template.spec.containers[0].resources.limits.memory",
				Type: differ.DiffRemoved,
				Values: map[string]*string{
					"dev":     strPtr("512Mi"),
					"staging": strPtr("512Mi"),
					"prod":    nil,
				},
			},
			wantMinScore:    90,
			wantMaxScore:    100,
			wantSeverity:    SeverityCritical,
			wantClass:       ClassAccidentalDrift,
			wantReasonParts: []string{"missing in downstream environment"},
		},
		{
			name: "unrecognized key gets default moderate score",
			diff: differ.Diff{
				File: "app.json",
				Key:  "ui.themeColor",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("blue"),
					"staging": strPtr("green"),
					"prod":    strPtr("navy"),
				},
			},
			wantMinScore:    25,
			wantMaxScore:    35,
			wantSeverity:    SeverityMedium,
			wantClass:       ClassSuspicious,
			wantReasonParts: []string{"general configuration difference"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ScoreDiff(tc.diff, envs)
			if got.Score < tc.wantMinScore || got.Score > tc.wantMaxScore {
				t.Errorf("Score = %d, want in [%d, %d] (reason: %q)", got.Score, tc.wantMinScore, tc.wantMaxScore, got.Reason)
			}
			if got.Severity != tc.wantSeverity {
				t.Errorf("Severity = %q, want %q", got.Severity, tc.wantSeverity)
			}
			if got.Classification != tc.wantClass {
				t.Errorf("Classification = %q, want %q", got.Classification, tc.wantClass)
			}
			for _, part := range tc.wantReasonParts {
				if !strings.Contains(strings.ToLower(got.Reason), strings.ToLower(part)) {
					t.Errorf("Reason %q does not contain %q", got.Reason, part)
				}
			}
		})
	}
}

func TestScoreAllSorting(t *testing.T) {
	res := &differ.Result{
		Environments: []string{"dev", "prod"},
		Diffs: []differ.Diff{
			{
				File:   "a.yaml",
				Key:    "spec.replicas",
				Type:   differ.DiffChanged,
				Values: map[string]*string{"dev": strPtr("1"), "prod": strPtr("3")},
			},
			{
				File:   "b.yaml",
				Key:    "http.timeout",
				Type:   differ.DiffChanged,
				Values: map[string]*string{"dev": strPtr("5s"), "prod": strPtr("30s")},
			},
			{
				File:   "c.yaml",
				Key:    "auth.secret",
				Type:   differ.DiffChanged,
				Values: map[string]*string{"dev": strPtr("a"), "prod": strPtr("b")},
			},
		},
	}

	scored := ScoreAll(res)
	if len(scored.Diffs) != 3 {
		t.Fatalf("got %d diffs, want 3", len(scored.Diffs))
	}
	for i := 1; i < len(scored.Diffs); i++ {
		if scored.Diffs[i-1].Score < scored.Diffs[i].Score {
			t.Errorf("diffs not sorted descending by score: [%d]=%d < [%d]=%d",
				i-1, scored.Diffs[i-1].Score, i, scored.Diffs[i].Score)
		}
	}
	if scored.Diffs[len(scored.Diffs)-1].Key != "spec.replicas" {
		t.Errorf("expected lowest-risk key spec.replicas last, got %q", scored.Diffs[len(scored.Diffs)-1].Key)
	}
}

func TestTokenizeKey(t *testing.T) {
	tests := []struct {
		key  string
		want []string
	}{
		{key: "db.pool.maxSize", want: []string{"db", "pool", "max", "size"}},
		{key: "http.readTimeoutMs", want: []string{"http", "read", "timeout", "ms"}},
		{key: "spec.containers[0].resources.limits.memory", want: []string{"spec", "containers", "0", "resources", "limits", "memory"}},
		{key: "HTTPServerURL", want: []string{"http", "server", "url"}},
	}

	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			got := tokenizeKey(tc.key)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("tokenizeKey(%q) = %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}

func TestScoreDiffWithHistory(t *testing.T) {
	envs := []string{"dev", "staging", "prod"}

	tests := []struct {
		name            string
		diff            differ.Diff
		hist            *learner.KeyHistory
		wantClass       Classification
		wantScoreRel    string // "lower", "higher", or "equal" compared to v1 score without history
		wantReasonParts []string
	}{
		{
			name: "historically differing resource limit is down-weighted as EXPECTED",
			diff: differ.Diff{
				File: "k8s/deployment.yaml",
				Key:  "spec.template.spec.containers[0].resources.limits.cpu",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("250m"),
					"staging": strPtr("500m"),
					"prod":    strPtr("1000m"),
				},
			},
			hist: &learner.KeyHistory{
				TotalSamples:    12,
				DifferedSamples: 12,
				VarianceRatio:   1.0,
			},
			wantClass:       ClassExpected,
			wantScoreRel:    "lower",
			wantReasonParts: []string{"historically differs across envs (12/12 commits)"},
		},
		{
			name: "historically identical general key is amplified as ACCIDENTAL_DRIFT",
			diff: differ.Diff{
				File: "app.json",
				Key:  "checkout.currencyRounding",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("half_even"),
					"staging": strPtr("half_even"),
					"prod":    strPtr("floor"),
				},
			},
			hist: &learner.KeyHistory{
				TotalSamples:    12,
				DifferedSamples: 0,
				VarianceRatio:   0.0,
			},
			wantClass:       ClassAccidentalDrift,
			wantScoreRel:    "higher",
			wantReasonParts: []string{"historically identical across envs (0/12 commits)"},
		},
		{
			name: "revert hotfix and rapid follow-up boosts score with explicit evidence",
			diff: differ.Diff{
				File: "app.json",
				Key:  "cache.ttl",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("60s"),
					"staging": strPtr("120s"),
					"prod":    strPtr("300s"),
				},
			},
			hist: &learner.KeyHistory{
				TotalSamples:       10,
				DifferedSamples:    5,
				VarianceRatio:      0.5,
				RevertCount:        2,
				HotfixCount:        1,
				RapidFollowUpCount: 2,
				TouchCount:         5,
			},
			wantClass:    ClassSuspicious,
			wantScoreRel: "higher",
			wantReasonParts: []string{
				"intermittently differs across envs (5/10 commits)",
				"touched in 2 reverts",
				"touched in 1 hotfix",
				"2 rapid follow-up edits within 48h",
			},
		},
		{
			name: "insufficient history (2 samples) does not override high-risk key to EXPECTED",
			diff: differ.Diff{
				File: "app.json",
				Key:  "http.timeout",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("5s"),
					"staging": strPtr("5s"),
					"prod":    strPtr("60s"),
				},
			},
			hist: &learner.KeyHistory{
				TotalSamples:    2,
				DifferedSamples: 2,
				VarianceRatio:   1.0,
			},
			wantClass:    ClassAccidentalDrift,
			wantScoreRel: "equal",
		},
		{
			name: "security control weakening never receives EXPECTED 0.45x down-weight",
			diff: differ.Diff{
				File: "app.json",
				Key:  "security.tls.enabled",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("true"),
					"staging": strPtr("true"),
					"prod":    strPtr("false"),
				},
			},
			hist: &learner.KeyHistory{
				TotalSamples:    10,
				DifferedSamples: 10,
				VarianceRatio:   1.0,
			},
			wantClass:    ClassSuspicious,
			wantScoreRel: "equal",
			wantReasonParts: []string{
				"security control weakened",
				"historically differs across envs (10/10 commits)",
			},
		},
		{
			name: "insufficient history (1 sample) falls back to v1 score",
			diff: differ.Diff{
				File: "app.json",
				Key:  "cache.ttl",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("60s"),
					"staging": strPtr("120s"),
					"prod":    strPtr("300s"),
				},
			},
			hist: &learner.KeyHistory{
				TotalSamples:    1,
				DifferedSamples: 1,
				VarianceRatio:   1.0,
			},
			wantClass:    ClassSuspicious,
			wantScoreRel: "equal",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v1 := ScoreDiff(tc.diff, envs)
			got := ScoreDiffWithHistory(tc.diff, envs, tc.hist)

			if got.Classification != tc.wantClass {
				t.Errorf("Classification = %q, want %q", got.Classification, tc.wantClass)
			}
			switch tc.wantScoreRel {
			case "lower":
				if got.Score >= v1.Score {
					t.Errorf("expected history-adjusted score (%d) < v1 score (%d)", got.Score, v1.Score)
				}
			case "higher":
				if got.Score <= v1.Score {
					t.Errorf("expected history-adjusted score (%d) > v1 score (%d)", got.Score, v1.Score)
				}
			case "equal":
				if got.Score != v1.Score {
					t.Errorf("expected history-adjusted score (%d) == v1 score (%d)", got.Score, v1.Score)
				}
			}
			for _, part := range tc.wantReasonParts {
				if !strings.Contains(got.Reason, part) {
					t.Errorf("Reason %q missing %q", got.Reason, part)
				}
			}
		})
	}
}

func TestScoreDiffWithBlastRadius(t *testing.T) {
	envs := []string{"dev", "staging", "prod"}

	tests := []struct {
		name            string
		diff            differ.Diff
		br              *graph.BlastRadius
		wantScoreDelta  int // minimum increase over score without blast radius
		wantReasonParts []string
	}{
		{
			name: "multi-service blast radius boosts risk score and lists affected services",
			diff: differ.Diff{
				File: "app.json",
				Key:  "cache.ttl",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("60s"),
					"staging": strPtr("120s"),
					"prod":    strPtr("300s"),
				},
			},
			br: &graph.BlastRadius{
				AffectedServices: []string{"api", "billing", "worker"},
				AffectedFiles:    []string{"api/cache.go", "billing/cache.ts", "worker/cache.py"},
				ReferenceCount:   4,
				FanOutScore:      80,
			},
			wantScoreDelta:  20,
			wantReasonParts: []string{"referenced by 3 services (api, billing, worker)"},
		},
		{
			name: "expected variance key gets modest blast radius boost while keeping low risk",
			diff: differ.Diff{
				File: "app.json",
				Key:  "api.baseUrl",
				Type: differ.DiffChanged,
				Values: map[string]*string{
					"dev":     strPtr("https://dev.example.com"),
					"staging": strPtr("https://staging.example.com"),
					"prod":    strPtr("https://api.example.com"),
				},
			},
			br: &graph.BlastRadius{
				AffectedServices: []string{"api", "worker"},
				AffectedFiles:    []string{"api/client.go", "worker/client.py"},
				ReferenceCount:   2,
				FanOutScore:      55,
			},
			wantScoreDelta:  1,
			wantReasonParts: []string{"referenced by 2 services (api, worker)"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base := ScoreDiff(tc.diff, envs)
			got := ScoreDiffWithSignals(tc.diff, envs, nil, tc.br)

			if got.Score-base.Score < tc.wantScoreDelta {
				t.Errorf("Score delta = %d (base %d -> %d), want >= %d", got.Score-base.Score, base.Score, got.Score, tc.wantScoreDelta)
			}
			if got.BlastRadius == nil || len(got.BlastRadius.AffectedServices) != len(tc.br.AffectedServices) {
				t.Errorf("BlastRadius not attached properly: %#v", got.BlastRadius)
			}
			for _, part := range tc.wantReasonParts {
				if !strings.Contains(got.Reason, part) {
					t.Errorf("Reason %q missing %q", got.Reason, part)
				}
			}
		})
	}
}
