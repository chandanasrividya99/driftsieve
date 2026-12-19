package graph

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
)

func writeFile(t *testing.T, base, rel, content string) {
	t.Helper()
	full := filepath.Join(base, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %q: %v", full, err)
	}
}

func TestCandidatePatterns(t *testing.T) {
	tests := []struct {
		name         string
		key          string
		allowLeaf    bool
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:         "camelCase dot path with env var forms and leaf",
			key:          "db.pool.maxSize",
			allowLeaf:    true,
			wantContains: []string{"db.pool.maxSize", "DB_POOL_MAX_SIZE", "DB_POOL_MAXSIZE", "db_pool_max_size", "maxSize", "MAX_SIZE"},
		},
		{
			name:         "generic leaf suppressed when allowLeaf is false",
			key:          "http.timeout",
			allowLeaf:    false,
			wantContains: []string{"http.timeout", "HTTP_TIMEOUT", "http_timeout"},
			wantAbsent:   []string{"timeout"},
		},
		{
			name:         "multi-doc yaml prefix stripped",
			key:          "doc[0].spec.template.spec.containers[0].resources.limits.memory",
			allowLeaf:    false,
			wantContains: []string{"spec.template.spec.containers[0].resources.limits.memory", "spec.template.spec.containers.resources.limits.memory"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CandidatePatterns(tc.key, tc.allowLeaf)
			gotSet := make(map[string]bool, len(got))
			for _, p := range got {
				gotSet[p] = true
			}
			for _, want := range tc.wantContains {
				if !gotSet[want] {
					t.Errorf("CandidatePatterns(%q) missing %q; got %v", tc.key, want, got)
				}
			}
			for _, absent := range tc.wantAbsent {
				if gotSet[absent] {
					t.Errorf("CandidatePatterns(%q) unexpectedly contained %q; got %v", tc.key, absent, got)
				}
			}
		})
	}
}

func TestScanNamingConventionsAndExclusions(t *testing.T) {
	root := t.TempDir()

	// Config dirs inside the same root (must be skipped when passed in excludeDirs).
	writeFile(t, root, "envs/dev/app.yaml", "db.pool.maxSize: 25\nhttp.timeout: 5s\n")
	writeFile(t, root, "envs/prod/app.yaml", "db.pool.maxSize: 3\nhttp.timeout: 60s\n")

	// Ignored directories (must be skipped).
	writeFile(t, root, ".git/hooks/sample.py", `os.getenv("DB_POOL_MAX_SIZE")`)
	writeFile(t, root, "node_modules/pkg/index.js", `process.env.DB_POOL_MAX_SIZE`)
	writeFile(t, root, "vendor/lib/pool.go", `os.Getenv("DB_POOL_MAX_SIZE")`)

	// Unsupported extension (must be skipped).
	writeFile(t, root, "docs/README.md", "DB_POOL_MAX_SIZE and http.timeout")

	// Realistic service source files across multiple languages and conventions.
	writeFile(t, root, "services/api/server.go", `package api
import "os"
func load() {
	_ = os.Getenv("DB_POOL_MAX_SIZE")
	_ = cfg.Get("http.timeout")
	_ = cfg.Get("checkout.currencyRounding")
}
`)
	writeFile(t, root, "services/worker/jobs.py", `import os
POOL = int(os.getenv("DB_POOL_MAXSIZE", "10"))
TIMEOUT = os.getenv("HTTP_TIMEOUT", "5s")
# Should NOT match extended env var name due to identifier boundary:
OTHER = os.getenv("HTTP_TIMEOUT_OVERRIDE", "1s")
`)
	writeFile(t, root, "services/billing/db.ts", `export const poolCfg = {
  size: config.db.pool.maxSize,
  rounding: settings.currencyRounding,
};
`)
	writeFile(t, root, "services/billing/infra.tf", `variable "http_timeout" {
  default = "5s"
}
`)

	diffs := []differ.Diff{
		{File: "database.properties", Key: "db.pool.maxSize", Type: differ.DiffChanged},
		{File: "app.json", Key: "http.timeout", Type: differ.DiffChanged},
		{File: "app.json", Key: "checkout.currencyRounding", Type: differ.DiffChanged},
		{File: "app.json", Key: "logging.level", Type: differ.DiffChanged},
	}

	res, err := Scan(
		[]string{filepath.Join(root, "services")},
		[]string{filepath.Join(root, "envs", "dev"), filepath.Join(root, "envs", "prod")},
		diffs,
	)
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if !res.Scanned {
		t.Fatalf("expected Scanned=true")
	}
	if res.FilesScanned != 4 {
		t.Errorf("FilesScanned = %d, want 4", res.FilesScanned)
	}

	tests := []struct {
		file         string
		key          string
		wantServices []string
		wantFiles    []string
		wantRefs     int
		wantMinFan   int
	}{
		{
			file:         "database.properties",
			key:          "db.pool.maxSize",
			wantServices: []string{"api", "billing", "worker"},
			wantFiles:    []string{"api/server.go", "billing/db.ts", "worker/jobs.py"},
			wantRefs:     3,
			wantMinFan:   80,
		},
		{
			file:         "app.json",
			key:          "http.timeout",
			wantServices: []string{"api", "billing", "worker"},
			wantFiles:    []string{"api/server.go", "billing/infra.tf", "worker/jobs.py"},
			wantRefs:     3,
			wantMinFan:   80,
		},
		{
			file:         "app.json",
			key:          "checkout.currencyRounding",
			wantServices: []string{"api", "billing"},
			wantFiles:    []string{"api/server.go", "billing/db.ts"},
			wantRefs:     2,
			wantMinFan:   55,
		},
		{
			file:         "app.json",
			key:          "logging.level",
			wantServices: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			br := res.Lookup(tc.file, tc.key)
			if tc.wantServices == nil {
				if br != nil {
					t.Fatalf("expected nil BlastRadius for %q, got %#v", tc.key, br)
				}
				return
			}
			if br == nil {
				t.Fatalf("expected non-nil BlastRadius for %q", tc.key)
			}
			if !reflect.DeepEqual(br.AffectedServices, tc.wantServices) {
				t.Errorf("AffectedServices = %v, want %v", br.AffectedServices, tc.wantServices)
			}
			if !reflect.DeepEqual(br.AffectedFiles, tc.wantFiles) {
				t.Errorf("AffectedFiles = %v, want %v", br.AffectedFiles, tc.wantFiles)
			}
			if br.ReferenceCount != tc.wantRefs {
				t.Errorf("ReferenceCount = %d, want %d", br.ReferenceCount, tc.wantRefs)
			}
			if br.FanOutScore < tc.wantMinFan {
				t.Errorf("FanOutScore = %d, want >= %d", br.FanOutScore, tc.wantMinFan)
			}
		})
	}
}

func TestScanMultipleCodeRootsAndExcludeConfigDirs(t *testing.T) {
	root := t.TempDir()
	// Both config dirs and service dirs sit directly under root.
	writeFile(t, root, "dev/app.yaml", "http.timeout: 5s\n")
	writeFile(t, root, "prod/app.yaml", "http.timeout: 60s\n")
	writeFile(t, root, "api/main.go", `const t = "http.timeout"`)
	writeFile(t, root, "worker/main.go", `const t = "HTTP_TIMEOUT"`)

	diffs := []differ.Diff{{File: "app.yaml", Key: "http.timeout", Type: differ.DiffChanged}}

	// Scanning repo root while excluding dev and prod must NOT match dev/app.yaml or prod/app.yaml.
	resRoot, err := Scan(
		[]string{root},
		[]string{filepath.Join(root, "dev"), filepath.Join(root, "prod")},
		diffs,
	)
	if err != nil {
		t.Fatalf("Scan(root) error: %v", err)
	}
	br := resRoot.Lookup("app.yaml", "http.timeout")
	if br == nil {
		t.Fatalf("expected BlastRadius for http.timeout")
	}
	wantServices := []string{"api", "worker"}
	if !reflect.DeepEqual(br.AffectedServices, wantServices) {
		t.Errorf("AffectedServices = %v, want %v (files: %v)", br.AffectedServices, wantServices, br.AffectedFiles)
	}

	// Scanning repeatable per-service roots should produce identical service names.
	resMulti, err := Scan(
		[]string{filepath.Join(root, "api"), filepath.Join(root, "worker")},
		nil,
		diffs,
	)
	if err != nil {
		t.Fatalf("Scan(multi) error: %v", err)
	}
	brMulti := resMulti.Lookup("app.yaml", "http.timeout")
	if brMulti == nil || !reflect.DeepEqual(brMulti.AffectedServices, wantServices) {
		t.Errorf("multi-root AffectedServices = %#v, want %v", brMulti, wantServices)
	}
}

func TestScanErrors(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "notadir.go")
	if err := os.WriteFile(tmpFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		roots []string
	}{
		{name: "missing code root", roots: []string{filepath.Join(t.TempDir(), "missing")}},
		{name: "code root is file", roots: []string{tmpFile}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Scan(tc.roots, nil, nil); err == nil {
				t.Fatalf("expected error, got nil")
			}
		})
	}
}
