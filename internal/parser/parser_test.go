package parser

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseBytes(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		input   string
		want    map[string]string
		wantErr bool
	}{
		{
			name: "yaml nested maps and sequences",
			file: "deployment.yaml",
			input: `apiVersion: apps/v1
kind: Deployment
spec:
  replicas: 3
  template:
    spec:
      containers:
        - name: api
          resources:
            limits:
              memory: 512Mi
              cpu: 500m
          env: []
`,
			want: map[string]string{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"spec.replicas":                                          "3",
				"spec.template.spec.containers[0].name":                  "api",
				"spec.template.spec.containers[0].resources.limits.memory": "512Mi",
				"spec.template.spec.containers[0].resources.limits.cpu":    "500m",
				"spec.template.spec.containers[0].env":                   "[]",
			},
		},
		{
			name: "yaml multi-document",
			file: "manifests.yml",
			input: `---
kind: Deployment
spec:
  replicas: 2
---
kind: Service
spec:
  port: 8080
---
`,
			want: map[string]string{
				"doc[0].kind":          "Deployment",
				"doc[0].spec.replicas": "2",
				"doc[1].kind":          "Service",
				"doc[1].spec.port":     "8080",
			},
		},
		{
			name: "yaml merge anchor and bool/null canonicalization",
			file: "app.yaml",
			input: `defaults: &defs
  timeout: 5s
  tls: True
service:
  <<: *defs
  timeout: 10s
  optional: null
`,
			want: map[string]string{
				"defaults.timeout": "5s",
				"defaults.tls":     "true",
				"service.timeout":  "10s",
				"service.tls":      "true",
				"service.optional": "null",
			},
		},
		{
			name: "json nested objects arrays numbers booleans null",
			file: "config.json",
			input: `{
  "http": {
    "timeoutMs": 5000,
    "tls": true,
    "headers": ["X-Req-Id", "X-Trace"],
    "emptyObj": {},
    "emptyArr": [],
    "proxy": null
  }
}`,
			want: map[string]string{
				"http.timeoutMs":  "5000",
				"http.tls":        "true",
				"http.headers[0]": "X-Req-Id",
				"http.headers[1]": "X-Trace",
				"http.emptyObj":   "{}",
				"http.emptyArr":   "[]",
				"http.proxy":      "null",
			},
		},
		{
			name: "properties comments delimiters escapes continuations",
			file: "db.properties",
			input: `# database settings
! another comment
db.pool.maxSize = 20
db.host: db.internal.local
db.url = jdbc:postgresql://db.internal.local:5432/app
db.multiline = first \
  second
db.escaped\=key = val\:1
`,
			want: map[string]string{
				"db.pool.maxSize": "20",
				"db.host":         "db.internal.local",
				"db.url":          "jdbc:postgresql://db.internal.local:5432/app",
				"db.multiline":    "first second",
				"db.escaped=key":  "val:1",
			},
		},
		{
			name:    "invalid yaml returns error",
			file:    "broken.yaml",
			input:   "a: [1, 2\n",
			wantErr: true,
		},
		{
			name:    "invalid json returns error",
			file:    "broken.json",
			input:   `{"a": 1,}`,
			wantErr: true,
		},
		{
			name:    "json trailing tokens returns error",
			file:    "trailing.json",
			input:   `{"a": 1} {"b": 2}`,
			wantErr: true,
		},
		{
			name:    "unsupported extension returns error",
			file:    "notes.txt",
			input:   "hello",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseBytes(tc.file, []byte(tc.input))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (result: %v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseBytes(%q)\ngot:  %#v\nwant: %#v", tc.file, got, tc.want)
			}
		})
	}
}

func TestLoadDir(t *testing.T) {
	root := t.TempDir()
	envDir := filepath.Join(root, "prod")

	files := map[string]string{
		"app.json":            `{"http":{"timeout":5000}}`,
		"k8s/deployment.yaml": "spec:\n  replicas: 5\n",
		"db.properties":       "db.pool.maxSize=20\n",
		"README.md":           "# ignored file\n",
		".git/config.yaml":    "ignored: true\n",
	}
	for rel, content := range files {
		full := filepath.Join(envDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %q: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %q: %v", full, err)
		}
	}

	got, err := LoadDir(envDir)
	if err != nil {
		t.Fatalf("LoadDir returned error: %v", err)
	}

	if got.Name != "prod" {
		t.Errorf("EnvConfig.Name = %q, want %q", got.Name, "prod")
	}

	wantFiles := map[string]map[string]string{
		"app.json":            {"http.timeout": "5000"},
		"k8s/deployment.yaml": {"spec.replicas": "5"},
		"db.properties":       {"db.pool.maxSize": "20"},
	}
	if !reflect.DeepEqual(got.Files, wantFiles) {
		t.Errorf("EnvConfig.Files\ngot:  %#v\nwant: %#v", got.Files, wantFiles)
	}
}

func TestLoadDirErrors(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "notadir.yaml")
	if err := os.WriteFile(tmpFile, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	tests := []struct {
		name string
		path string
	}{
		{name: "non-existent dir", path: filepath.Join(t.TempDir(), "missing")},
		{name: "path is file", path: tmpFile},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadDir(tc.path); err == nil {
				t.Fatalf("LoadDir(%q) expected error, got nil", tc.path)
			}
		})
	}
}
