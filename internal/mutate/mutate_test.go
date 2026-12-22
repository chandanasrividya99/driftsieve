package mutate

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

func sampleMutateEnvs() []*parser.EnvConfig {
	return []*parser.EnvConfig{
		{
			Name: "dev",
			Files: map[string]map[string]string{
				"app.json": {
					"security.tls.enabled": "true",
					"http.timeout":         "5s",
					"db.host":              "dev-db.internal",
				},
			},
		},
		{
			Name: "prod",
			Files: map[string]map[string]string{
				"app.json": {
					"security.tls.enabled": "true",
					"http.timeout":         "5s",
					"db.host":              "prod-db.internal",
				},
			},
		},
	}
}

func TestGenerateMutantsOperators(t *testing.T) {
	envs := sampleMutateEnvs()
	mutants := GenerateMutants(envs)

	seenOps := make(map[Operator]int)
	for _, m := range mutants {
		seenOps[m.Operator]++
	}

	for _, op := range []Operator{OpFlipBool, OpZeroNumber, OpScale10x, OpDeleteKey, OpCopyDevToProd} {
		if seenOps[op] == 0 {
			t.Errorf("expected at least 1 mutant for operator %q, got 0 (all: %#v)", op, seenOps)
		}
	}
}

func TestRunMutationScoring(t *testing.T) {
	envs := sampleMutateEnvs()

	tests := []struct {
		name           string
		suite          *spec.Suite
		wantMinScore   float64
		wantMaxScore   float64
		wantAllKilled  bool
		wantSomeSurv   bool
	}{
		{
			name: "strong suite kills 100% of mutants",
			suite: &spec.Suite{
				Rules: []spec.Rule{
					{Name: "tls enabled everywhere", Assert: "security.tls.enabled == true"},
					{Name: "timeout bounded", Assert: "http.timeout between 1s and 10s"},
					{Name: "unique db host", Assert: "unique(db.host) across envs"},
				},
			},
			wantMinScore:  100.0,
			wantMaxScore:  100.0,
			wantAllKilled: true,
		},
		{
			name: "weak suite leaves surviving mutants",
			suite: &spec.Suite{
				Rules: []spec.Rule{
					{Name: "prod tls only", Where: `env == "prod"`, Assert: "security.tls.enabled == true"},
				},
			},
			wantMinScore: 1.0,
			wantMaxScore: 50.0,
			wantSomeSurv: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Run(tc.suite, envs)
			if err != nil {
				t.Fatalf("Run error: %v", err)
			}
			if res.TotalMutants == 0 {
				t.Fatalf("expected >0 mutants")
			}
			if res.MutationScore < tc.wantMinScore || res.MutationScore > tc.wantMaxScore {
				t.Errorf("MutationScore = %.1f%%, want in [%.1f%%, %.1f%%] (killed=%d/%d)",
					res.MutationScore, tc.wantMinScore, tc.wantMaxScore, res.Killed, res.TotalMutants)
			}
			if tc.wantAllKilled && res.Survived != 0 {
				t.Errorf("expected 0 surviving mutants, got %d: %#v", res.Survived, res.Mutants)
			}
			if tc.wantSomeSurv && res.Survived == 0 {
				t.Errorf("expected surviving mutants for weak suite, got 0")
			}
		})
	}
}

func TestRenderReport(t *testing.T) {
	res := &Result{
		Environments:  []string{"dev", "prod"},
		TotalMutants:  2,
		Killed:        1,
		Survived:      1,
		MutationScore: 50.0,
		Mutants: []MutantResult{
			{
				Mutant:   Mutant{ID: 1, Operator: OpFlipBool, Env: "prod", File: "app.json", Key: "tls", Original: "true", Mutated: "false"},
				Status:   StatusKilled,
				KilledBy: []string{"prod tls"},
			},
			{
				Mutant: Mutant{ID: 2, Operator: OpScale10x, Env: "prod", File: "app.json", Key: "timeout", Original: "5s", Mutated: "50s"},
				Status: StatusSurvived,
			},
		},
	}

	for _, format := range []string{"table", "md", "json"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			if err := RenderReport(&buf, res, format); err != nil {
				t.Fatalf("RenderReport(%q) error: %v", format, err)
			}
			out := buf.String()
			if !strings.Contains(out, "50") || !strings.Contains(out, "scale_10x") {
				t.Errorf("output for %q missing score or surviving mutant:\n%s", format, out)
			}
		})
	}
}

func TestSuggestRulesPrioritizationAndKillVerification(t *testing.T) {
	envs := []*parser.EnvConfig{
		{
			Name: "dev",
			Files: map[string]map[string]string{
				"app.json": {
					"security.tls.enabled": "true",
					"http.timeout":         "5s",
					"db.pool.maxSize":      "25",
					"db.host":              "dev-db.internal",
					"ui.banner":            "dev",
				},
			},
		},
		{
			Name: "prod",
			Files: map[string]map[string]string{
				"app.json": {
					"security.tls.enabled": "true",
					"http.timeout":         "5s",
					"db.pool.maxSize":      "25",
					"db.host":              "prod-db.internal",
					"ui.banner":            "prod",
				},
			},
		},
	}

	// Deliberately weak suite: only tests ui.banner exists, leaving all high-risk mutants surviving!
	weakSuite := &spec.Suite{
		Rules: []spec.Rule{
			{Name: "banner exists", Assert: "ui.banner exists"},
		},
	}

	res, err := RunWithOptions(weakSuite, envs, Options{SuggestRules: true, MaxSuggestions: 5})
	if err != nil {
		t.Fatalf("RunWithOptions error: %v", err)
	}
	if len(res.SuggestedRules) == 0 {
		t.Fatalf("expected suggested rules for surviving mutants, got 0")
	}

	// Highest priority suggestion should target prod flip_bool on security.tls.enabled (priority 100).
	if res.SuggestedRules[0].Priority < 90 {
		t.Errorf("top suggestion priority = %d, expected >= 90 (%#v)", res.SuggestedRules[0].Priority, res.SuggestedRules[0])
	}

	// Adding all suggested rules to the suite must significantly increase the Mutation Score.
	hardened := &spec.Suite{
		Rules: append([]spec.Rule(nil), weakSuite.Rules...),
	}
	for _, s := range res.SuggestedRules {
		hardened.Rules = append(hardened.Rules, s.Rule)
	}

	// Ready-to-paste YAML must parse cleanly via internal/spec.
	rawYAML, err := FormatSuggestedRulesYAML(res.SuggestedRules)
	if err != nil {
		t.Fatalf("FormatSuggestedRulesYAML error: %v", err)
	}
	if _, err := spec.ParseBytes(rawYAML); err != nil {
		t.Fatalf("suggested YAML failed spec.ParseBytes: %v\n%s", err, string(rawYAML))
	}

	after, err := Run(hardened, envs)
	if err != nil {
		t.Fatalf("Run(hardened) error: %v", err)
	}
	if after.MutationScore <= res.MutationScore {
		t.Errorf("hardened MutationScore (%.1f%%) did not improve over baseline (%.1f%%)", after.MutationScore, res.MutationScore)
	}
	if after.BaselineFailed != 0 {
		t.Errorf("hardened suite should pass baseline with 0 failures, got %d", after.BaselineFailed)
	}

	// Verify table and markdown renderers include the suggested rules block.
	for _, fmtName := range []string{"table", "md", "json"} {
		var buf bytes.Buffer
		if err := RenderReport(&buf, res, fmtName); err != nil {
			t.Fatalf("RenderReport(%q) error: %v", fmtName, err)
		}
		out := buf.String()
		if fmtName != "json" && !strings.Contains(out, "Suggested Rules") {
			t.Errorf("RenderReport(%q) missing Suggested Rules section:\n%s", fmtName, out)
		}
		if fmtName == "json" && !strings.Contains(out, `"suggestedRules"`) {
			t.Errorf("RenderReport(json) missing suggestedRules field:\n%s", out)
		}
	}
}
