package infer

import (
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/eval"
	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

func TestInfer(t *testing.T) {
	envs := []*parser.EnvConfig{
		{
			Name: "dev",
			Files: map[string]map[string]string{
				"app.json": {
					"db.host":              "dev-db.internal",
					"db.sslMode":           "require",
					"security.tls.enabled": "false",
					"debug.enabled":        "true",
					"http.timeout":         "500ms",
					"spec.replicas":        "1",
				},
			},
		},
		{
			Name: "staging",
			Files: map[string]map[string]string{
				"app.json": {
					"db.host":              "staging-db.internal",
					"db.sslMode":           "require",
					"security.tls.enabled": "true",
					"debug.enabled":        "false",
					"http.timeout":         "2s",
					"spec.replicas":        "2",
				},
			},
		},
		{
			Name: "prod",
			Files: map[string]map[string]string{
				"app.json": {
					"db.host":              "prod-db.internal",
					"db.sslMode":           "require",
					"security.tls.enabled": "true",
					"debug.enabled":        "false",
					"http.timeout":         "5s",
					"spec.replicas":        "5",
				},
			},
		},
	}

	suite, err := Infer(envs)
	if err != nil {
		t.Fatalf("Infer error: %v", err)
	}
	if len(suite.Rules) == 0 {
		t.Fatalf("expected inferred rules, got 0")
	}

	// Every inferred rule must round-trip cleanly through YAML and pass evaluation on the baseline.
	raw, err := spec.MarshalYAML(suite)
	if err != nil {
		t.Fatalf("MarshalYAML error: %v", err)
	}
	parsed, err := spec.ParseBytes(raw)
	if err != nil {
		t.Fatalf("ParseBytes(inferred) error: %v\n%s", err, string(raw))
	}
	evalRes, err := eval.EvaluateSuite(parsed, envs)
	if err != nil {
		t.Fatalf("EvaluateSuite(inferred) error: %v", err)
	}
	if evalRes.Failed != 0 {
		t.Errorf("expected all inferred rules to pass baseline, got %d failures: %#v", evalRes.Failed, evalRes.Checks)
	}

	asserts := make(map[string]spec.Rule, len(suite.Rules))
	for _, r := range suite.Rules {
		asserts[r.Assert] = r
	}

	tests := []struct {
		name      string
		wantExpr  string
		wantWhere string
	}{
		{name: "unique db.host across envs", wantExpr: "unique(db.host) across envs"},
		{name: "consistent db.sslMode across envs", wantExpr: "same(db.sslMode) across envs"},
		{name: "prod tls enabled", wantExpr: "security.tls.enabled == true", wantWhere: `env == "prod"`},
		{name: "prod debug disabled", wantExpr: "debug.enabled == false", wantWhere: `env == "prod"`},
		{name: "timeout lower bound", wantExpr: "http.timeout >= 500ms"},
		{name: "replicas lower bound", wantExpr: "spec.replicas >= 1"},
		{name: "prod replicas >= staging", wantExpr: "spec.replicas >= staging.spec.replicas", wantWhere: `env == "prod"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, ok := asserts[tc.wantExpr]
			if !ok {
				t.Fatalf("missing expected inferred assertion %q in rules:\n%s", tc.wantExpr, string(raw))
			}
			if tc.wantWhere != "" && r.Where != tc.wantWhere {
				t.Errorf("rule %q Where = %q, want %q", tc.wantExpr, r.Where, tc.wantWhere)
			}
		})
	}
}

func TestInferErrors(t *testing.T) {
	if _, err := Infer([]*parser.EnvConfig{{Name: "dev"}}); err == nil {
		t.Fatalf("expected error for <2 environments, got nil")
	}
	if _, err := Infer([]*parser.EnvConfig{{Name: "dev"}, nil}); err == nil {
		t.Fatalf("expected error for nil environment, got nil")
	}
}
