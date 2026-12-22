package eval

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/parser"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

func TestCompareQuantities(t *testing.T) {
	tests := []struct {
		name    string
		a       string
		b       string
		want    int
		wantErr bool
	}{
		{name: "500ms < 5s", a: "500ms", b: "5s", want: -1},
		{name: "5s < 2m", a: "5s", b: "2m", want: -1},
		{name: "1000ms == 1s", a: "1000ms", b: "1s", want: 0},
		{name: "2m == 120s", a: "2m", b: "120s", want: 0},
		{name: "1m30s > 60s", a: "1m30s", b: "60s", want: 1},
		{name: "512Mi < 1Gi", a: "512Mi", b: "1Gi", want: -1},
		{name: "1024Mi == 1Gi", a: "1024Mi", b: "1Gi", want: 0},
		{name: "500m cpu < 1 core", a: "500m", b: "1", want: -1},
		{name: "250m < 500m", a: "250m", b: "500m", want: -1},
		{name: "5s > 0", a: "5s", b: "0", want: 1},
		{name: "512Mi > 0", a: "512Mi", b: "0", want: 1},
		{name: "incompatible duration vs bytes", a: "5s", b: "512Mi", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			qa, okA := ParseQuantity(tc.a)
			qb, okB := ParseQuantity(tc.b)
			if !okA || !okB {
				t.Fatalf("ParseQuantity failed for %q (%v) or %q (%v)", tc.a, okA, tc.b, okB)
			}
			got, err := CompareQuantities(qa, qb)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error comparing %q and %q, got %d", tc.a, tc.b, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("CompareQuantities(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func sampleEnvs() []*parser.EnvConfig {
	return []*parser.EnvConfig{
		{
			Name: "dev",
			Files: map[string]map[string]string{
				"app.json": {
					"http.timeout":        "500ms",
					"security.tls.enabled": "true",
					"flags.newCheckout":   "true",
					"flags.paymentsV2":    "true",
					"db.host":             "dev-db.internal",
					"db.sslMode":          "require",
					"db.pool.maxSize":     "10",
					"debug.enabled":       "true",
				},
				"deploy.yaml": {
					"doc[0].spec.replicas": "1",
					"doc[0].spec.memory":   "512Mi",
				},
			},
		},
		{
			Name: "staging",
			Files: map[string]map[string]string{
				"app.json": {
					"http.timeout":        "5s",
					"security.tls.enabled": "true",
					"flags.newCheckout":   "true",
					"flags.paymentsV2":    "false",
					"db.host":             "staging-db.internal",
					"db.sslMode":          "require",
					"db.pool.maxSize":     "25",
					"debug.enabled":       "false",
				},
				"deploy.yaml": {
					"doc[0].spec.replicas": "2",
					"doc[0].spec.memory":   "1Gi",
				},
			},
		},
		{
			Name: "prod",
			Files: map[string]map[string]string{
				"app.json": {
					"http.timeout":        "2m",
					"security.tls.enabled": "false",
					"flags.newCheckout":   "false",
					"flags.paymentsV2":    "false",
					"db.host":             "prod-db.internal",
					"db.sslMode":          "require",
					"db.pool.maxSize":     "50",
				},
				"deploy.yaml": {
					"doc[0].spec.replicas": "5",
					"doc[0].spec.memory":   "2Gi",
				},
			},
		},
	}
}

func TestEvaluateSuite(t *testing.T) {
	envs := sampleEnvs()

	tests := []struct {
		name       string
		rule       spec.Rule
		wantPassed int
		wantFailed int
		wantErr    bool
	}{
		{
			name:       "single-env equality with where filter catches prod tls disabled",
			rule:       spec.Rule{Name: "prod tls", Where: `env == "prod"`, Assert: "security.tls.enabled == true"},
			wantPassed: 0,
			wantFailed: 1,
		},
		{
			name:       "where env != dev skips dev",
			rule:       spec.Rule{Name: "non-dev replicas", Where: `env != "dev"`, Assert: "doc[0].spec.replicas >= 2"},
			wantPassed: 2,
			wantFailed: 0,
		},
		{
			name:       "duration between checks units (500ms, 5s pass; 2m fails)",
			rule:       spec.Rule{Name: "timeout range", Assert: "http.timeout between 500ms and 10s"},
			wantPassed: 2,
			wantFailed: 1,
		},
		{
			name:       "k8s memory unit comparison (512Mi, 1Gi, 2Gi >= 512Mi)",
			rule:       spec.Rule{Name: "memory floor", Assert: "spec.memory >= 512Mi"},
			wantPassed: 3,
			wantFailed: 0,
		},
		{
			name:       "exists and not exists",
			rule:       spec.Rule{Name: "no debug in prod", Where: `env == "prod"`, Assert: "debug.enabled not exists"},
			wantPassed: 1,
			wantFailed: 0,
		},
		{
			name:       "exists fails when key missing",
			rule:       spec.Rule{Name: "debug exists everywhere", Assert: "debug.enabled exists"},
			wantPassed: 2,
			wantFailed: 1,
		},
		{
			name:       "logical implies with bare boolean keys (dev passes, staging fails, prod passes vacuously)",
			rule:       spec.Rule{Name: "checkout implies paymentsV2", Assert: "flags.newCheckout implies flags.paymentsV2"},
			wantPassed: 2,
			wantFailed: 1,
		},
		{
			name:       "logical implies with full predicates",
			rule:       spec.Rule{Name: "tls implies short timeout", Where: `env in ["dev", "staging"]`, Assert: "security.tls.enabled == true implies http.timeout <= 5s"},
			wantPassed: 2,
			wantFailed: 0,
		},
		{
			name:       "cross-env unique passes when all distinct",
			rule:       spec.Rule{Name: "unique db hosts", Assert: "unique(db.host) across envs"},
			wantPassed: 1,
			wantFailed: 0,
		},
		{
			name:       "cross-env unique fails on collisions",
			rule:       spec.Rule{Name: "unique sslMode", Assert: "unique(db.sslMode) across envs"},
			wantPassed: 0,
			wantFailed: 1,
		},
		{
			name:       "cross-env same passes when all identical",
			rule:       spec.Rule{Name: "same sslMode", Assert: "same(db.sslMode) across envs"},
			wantPassed: 1,
			wantFailed: 0,
		},
		{
			name:       "cross-env same fails when values differ",
			rule:       spec.Rule{Name: "same timeout", Assert: "same(http.timeout) across envs"},
			wantPassed: 0,
			wantFailed: 1,
		},
		{
			name:       "env-relative comparison prod >= staging and >= dev",
			rule:       spec.Rule{Name: "prod pool >= staging", Where: `env == "prod"`, Assert: "db.pool.maxSize >= staging.db.pool.maxSize"},
			wantPassed: 1,
			wantFailed: 0,
		},
		{
			name:       "env-relative comparison prod <= staging timeout fails (2m > 5s)",
			rule:       spec.Rule{Name: "prod timeout <= staging", Where: `env == "prod"`, Assert: "http.timeout <= staging.http.timeout"},
			wantPassed: 0,
			wantFailed: 1,
		},
		{
			name:    "invalid where syntax returns error",
			rule:    spec.Rule{Name: "bad where", Where: `region == "us"`, Assert: "db.pool.maxSize >= 1"},
			wantErr: true,
		},
		{
			name:    "invalid assert syntax returns error",
			rule:    spec.Rule{Name: "bad assert", Assert: "not a valid rule"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := EvaluateSuite(&spec.Suite{Rules: []spec.Rule{tc.rule}}, envs)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (%#v)", res)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Passed != tc.wantPassed || res.Failed != tc.wantFailed {
				t.Errorf("got Passed=%d Failed=%d, want Passed=%d Failed=%d\nchecks: %#v",
					res.Passed, res.Failed, tc.wantPassed, tc.wantFailed, res.Checks)
			}
		})
	}
}

func TestRenderReportFormats(t *testing.T) {
	res := &SuiteResult{
		Environments: []string{"dev", "prod"},
		Passed:       1,
		Failed:       1,
		Total:        2,
		Checks: []CheckResult{
			{RuleName: "unique hosts", Assert: "unique(db.host) across envs", Env: "all", Passed: true, Message: "ok"},
			{RuleName: "prod tls", Assert: "security.tls.enabled == true", Env: "prod", Passed: false, Message: "false != true"},
		},
	}

	for _, format := range []string{"table", "md", "json"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			if err := RenderReport(&buf, res, format); err != nil {
				t.Fatalf("RenderReport(%q) error: %v", format, err)
			}
			out := buf.String()
			if !strings.Contains(out, "unique hosts") || !strings.Contains(out, "prod tls") {
				t.Errorf("output for %q missing expected rule names:\n%s", format, out)
			}
		})
	}
}

func TestCrossFileImplies(t *testing.T) {
	envs := []*parser.EnvConfig{
		{
			Name: "dev",
			Files: map[string]map[string]string{
				"config/app.json": {
					"security.tls.enabled": "false",
					"enabled":              "true",
				},
				"k8s/deployment.yaml": {
					"doc[0].spec.ports[0].port": "80",
					"enabled":                   "false",
				},
			},
		},
		{
			Name: "staging",
			Files: map[string]map[string]string{
				"config/app.json": {
					"security.tls.enabled": "true",
					"enabled":              "true",
				},
				"k8s/deployment.yaml": {
					"doc[0].spec.ports[0].port": "443",
					"enabled":                   "true",
				},
			},
		},
		{
			Name: "prod",
			Files: map[string]map[string]string{
				"config/app.json": {
					"security.tls.enabled": "true",
					"enabled":              "true",
				},
				"k8s/deployment.yaml": {
					"doc[0].spec.ports[0].port": "80",
					"enabled":                   "false",
				},
			},
		},
	}

	tests := []struct {
		name       string
		rule       spec.Rule
		wantPassed int
		wantFailed int
	}{
		{
			name: "cross-file implies with explicit file:key predicates (dev vacuous pass, staging pass, prod fail)",
			rule: spec.Rule{
				Name:   "tls implies port 443",
				Assert: "config/app.json:security.tls.enabled == true implies k8s/deployment.yaml:doc[0].spec.ports[0].port == 443",
			},
			wantPassed: 2,
			wantFailed: 1,
		},
		{
			name: "cross-file implies with bare file:key premise and doc[0] fallback",
			rule: spec.Rule{
				Name:   "bare tls implies port 443",
				Assert: "config/app.json:security.tls.enabled implies k8s/deployment.yaml:spec.ports[0].port == 443",
			},
			wantPassed: 2,
			wantFailed: 1,
		},
		{
			name: "cross-file implies disambiguates identical key names across two files",
			rule: spec.Rule{
				Name:   "app enabled implies deployment enabled",
				Assert: "config/app.json:enabled == true implies k8s/deployment.yaml:enabled == true",
			},
			wantPassed: 1, // only staging has both enabled == true
			wantFailed: 2, // dev and prod have app enabled=true but deployment enabled=false
		},
		{
			name: "cross-file implies overrides rule-level file filter",
			rule: spec.Rule{
				Name:   "cross-file with rule file filter",
				File:   "config/app.json",
				Where:  `env == "staging"`,
				Assert: "security.tls.enabled == true implies k8s/deployment.yaml:doc[0].spec.ports[0].port == 443",
			},
			wantPassed: 1,
			wantFailed: 0,
		},
		{
			name: "missing file on consequent fails cleanly",
			rule: spec.Rule{
				Name:   "missing file consequent",
				Where:  `env == "staging"`,
				Assert: "config/app.json:security.tls.enabled == true implies missing/file.yaml:port == 443",
			},
			wantPassed: 0,
			wantFailed: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := EvaluateSuite(&spec.Suite{Rules: []spec.Rule{tc.rule}}, envs)
			if err != nil {
				t.Fatalf("EvaluateSuite error: %v", err)
			}
			if res.Passed != tc.wantPassed || res.Failed != tc.wantFailed {
				t.Errorf("got Passed=%d Failed=%d, want Passed=%d Failed=%d\nchecks: %#v",
					res.Passed, res.Failed, tc.wantPassed, tc.wantFailed, res.Checks)
			}
		})
	}
}
