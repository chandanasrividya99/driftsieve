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
			name: "dotenv basic export quotes comments blank lines",
			file: ".env",
			input: `
# service settings
DB_HOST=db.internal.local
export DB_POOL_MAX_SIZE = 25 # pool cap
API_URL="https://api.example.com#v1" # inline comment after double quote
SINGLE='literal # keep hash and \n'
DOUBLE="line1\nline2"
EMPTY=
URL_WITH_HASH=https://docs.example.com#section
`,
			want: map[string]string{
				"DB_HOST":          "db.internal.local",
				"DB_POOL_MAX_SIZE": "25",
				"API_URL":          "https://api.example.com#v1",
				"SINGLE":           `literal # keep hash and \n`,
				"DOUBLE":           "line1\nline2",
				"EMPTY":            "",
				"URL_WITH_HASH":    "https://docs.example.com#section",
			},
		},
		{
			name: "dotenv variant filename (.env.production)",
			file: "config/.env.production",
			input: `export HTTP_TIMEOUT=60s
TLS_ENABLED=true
`,
			want: map[string]string{
				"HTTP_TIMEOUT": "60s",
				"TLS_ENABLED":  "true",
			},
		},
		{
			name:    "dotenv unterminated double quote returns error",
			file:    ".env.local",
			input:   "SECRET=\"unterminated\n",
			wantErr: true,
		},
		{
			name:    "dotenv missing equals returns error",
			file:    ".env",
			input:   "NOT_A_PAIR\n",
			wantErr: true,
		},
		{
			name: "toml nested tables arrays inline tables dotted keys",
			file: "config.toml",
			input: `# app configuration
title = "checkout-api"
enabled = true

[database.pool]
max_size = 25
idle_timeout = "30s"
retry_backoff = [100, 250, 500]

[http]
timeout.read = "5s"
tls = { enabled = true, min_version = "1.3" }

[[servers]]
host = "alpha.internal"
port = 8080

[[servers]]
host = "beta.internal"
port = 8081
`,
			want: map[string]string{
				"title":                        "checkout-api",
				"enabled":                      "true",
				"database.pool.max_size":       "25",
				"database.pool.idle_timeout":   "30s",
				"database.pool.retry_backoff[0]": "100",
				"database.pool.retry_backoff[1]": "250",
				"database.pool.retry_backoff[2]": "500",
				"http.timeout.read":            "5s",
				"http.tls.enabled":             "true",
				"http.tls.min_version":         "1.3",
				"servers[0].host":              "alpha.internal",
				"servers[0].port":              "8080",
				"servers[1].host":              "beta.internal",
				"servers[1].port":              "8081",
			},
		},
		{
			name: "toml multiline strings numbers and empty collections",
			file: "settings.toml",
			input: `limit = 1_000
ratio = 0.75
tags = []
meta = {}
note = """
hello
world"""
raw = '''c:\path\to\file'''
`,
			want: map[string]string{
				"limit": "1000",
				"ratio": "0.75",
				"tags":  "[]",
				"meta":  "{}",
				"note":  "hello\nworld",
				"raw":   `c:\path\to\file`,
			},
		},
		{
			name:    "invalid toml missing closing bracket returns error",
			file:    "broken.toml",
			input:   "[database\nmax_size = 10\n",
			wantErr: true,
		},
		{
			name:    "invalid toml missing equals returns error",
			file:    "broken.toml",
			input:   "max_size 10\n",
			wantErr: true,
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
		".env":                "export HTTP_TIMEOUT=5s\n",
		".env.prod":           "DB_HOST=prod-db.internal\n",
		"service.toml":        "[database.pool]\nmax_size = 25\n",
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
		".env":                {"HTTP_TIMEOUT": "5s"},
		".env.prod":           {"DB_HOST": "prod-db.internal"},
		"service.toml":        {"database.pool.max_size": "25"},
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
