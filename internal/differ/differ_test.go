package differ

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/parser"
)

func strPtr(s string) *string {
	return &s
}

func TestCompare(t *testing.T) {
	tests := []struct {
		name     string
		envs     []*parser.EnvConfig
		wantEnvs []string
		want     []Diff
		wantErr  bool
	}{
		{
			name:    "fewer than 2 environments returns error",
			envs:    []*parser.EnvConfig{{Name: "dev"}},
			wantErr: true,
		},
		{
			name:    "nil environment returns error",
			envs:    []*parser.EnvConfig{{Name: "dev"}, nil},
			wantErr: true,
		},
		{
			name: "identical 2 environments produces no diffs",
			envs: []*parser.EnvConfig{
				{Name: "dev", Files: map[string]map[string]string{"app.yaml": {"a": "1", "b": "2"}}},
				{Name: "prod", Files: map[string]map[string]string{"app.yaml": {"b": "2", "a": "1"}}},
			},
			wantEnvs: []string{"dev", "prod"},
			want:     nil,
		},
		{
			name: "3 environments with added removed changed across files",
			envs: []*parser.EnvConfig{
				{
					Name: "dev",
					Files: map[string]map[string]string{
						"app.yaml": {
							"same":     "ok",
							"replicas": "1",
							"legacy":   "true",
						},
					},
				},
				{
					Name: "staging",
					Files: map[string]map[string]string{
						"app.yaml": {
							"same":     "ok",
							"replicas": "2",
							"legacy":   "true",
						},
					},
				},
				{
					Name: "prod",
					Files: map[string]map[string]string{
						"app.yaml": {
							"same":      "ok",
							"replicas":  "5",
							"prod_only": "yes",
						},
						"extra.json": {
							"flag": "on",
						},
					},
				},
			},
			wantEnvs: []string{"dev", "staging", "prod"},
			want: []Diff{
				{
					File: "app.yaml",
					Key:  "legacy",
					Type: DiffRemoved,
					Values: map[string]*string{
						"dev":     strPtr("true"),
						"staging": strPtr("true"),
						"prod":    nil,
					},
				},
				{
					File: "app.yaml",
					Key:  "prod_only",
					Type: DiffAdded,
					Values: map[string]*string{
						"dev":     nil,
						"staging": nil,
						"prod":    strPtr("yes"),
					},
				},
				{
					File: "app.yaml",
					Key:  "replicas",
					Type: DiffChanged,
					Values: map[string]*string{
						"dev":     strPtr("1"),
						"staging": strPtr("2"),
						"prod":    strPtr("5"),
					},
				},
				{
					File: "extra.json",
					Key:  "flag",
					Type: DiffAdded,
					Values: map[string]*string{
						"dev":     nil,
						"staging": nil,
						"prod":    strPtr("on"),
					},
				},
			},
		},
		{
			name: "duplicate environment base names disambiguated by dir",
			envs: []*parser.EnvConfig{
				{Name: "config", Dir: "a/config", Files: map[string]map[string]string{"app.json": {"k": "1"}}},
				{Name: "config", Dir: "b/config", Files: map[string]map[string]string{"app.json": {"k": "2"}}},
			},
			wantEnvs: []string{"a/config", "b/config"},
			want: []Diff{
				{
					File: "app.json",
					Key:  "k",
					Type: DiffChanged,
					Values: map[string]*string{
						"a/config": strPtr("1"),
						"b/config": strPtr("2"),
					},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Compare(tc.envs)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got.Environments, tc.wantEnvs) {
				t.Errorf("Environments = %v, want %v", got.Environments, tc.wantEnvs)
			}
			if !reflect.DeepEqual(got.Diffs, tc.want) {
				t.Errorf("Diffs\ngot:  %#v\nwant: %#v", got.Diffs, tc.want)
			}
		})
	}
}

func TestCompareDirs(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	prodDir := filepath.Join(root, "prod")

	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prodDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Same semantic content in different key order + one changed key.
	if err := os.WriteFile(filepath.Join(devDir, "app.json"), []byte(`{"b":2,"a":1,"timeout":5000}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prodDir, "app.json"), []byte(`{"a":1,"timeout":30000,"b":2}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := CompareDirs([]string{devDir, prodDir})
	if err != nil {
		t.Fatalf("CompareDirs error: %v", err)
	}
	if len(res.Diffs) != 1 {
		t.Fatalf("got %d diffs, want 1: %#v", len(res.Diffs), res.Diffs)
	}
	if res.Diffs[0].Key != "timeout" || res.Diffs[0].Type != DiffChanged {
		t.Errorf("unexpected diff: %#v", res.Diffs[0])
	}
}
