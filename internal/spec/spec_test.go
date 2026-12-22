package spec

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseBytes(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    *Suite
		wantErr bool
	}{
		{
			name: "valid suite with where and cross-env rules",
			input: `version: 1
rules:
  - name: prod tls enabled
    where: env == "prod"
    assert: security.tls.enabled == true
  - name: unique db hosts
    assert: unique(db.host) across envs
  - name: bounded timeout
    file: config/app.json
    where: env != "dev"
    assert: http.timeout between 500ms and 10s
`,
			want: &Suite{
				Version: 1,
				Rules: []Rule{
					{
						Name:   "prod tls enabled",
						Where:  `env == "prod"`,
						Assert: "security.tls.enabled == true",
					},
					{
						Name:   "unique db hosts",
						Assert: "unique(db.host) across envs",
					},
					{
						Name:   "bounded timeout",
						File:   "config/app.json",
						Where:  `env != "dev"`,
						Assert: "http.timeout between 500ms and 10s",
					},
				},
			},
		},
		{
			name:    "empty rules returns error",
			input:   "rules: []\n",
			wantErr: true,
		},
		{
			name: "missing rule name returns error",
			input: `rules:
  - assert: http.timeout <= 10s
`,
			wantErr: true,
		},
		{
			name: "missing assert returns error",
			input: `rules:
  - name: incomplete rule
    where: env == "prod"
`,
			wantErr: true,
		},
		{
			name: "unknown yaml field returns error",
			input: `rules:
  - name: bad field
    condition: env == "prod"
    assert: a == 1
`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseBytes([]byte(tc.input))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (%#v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseBytes\ngot:  %#v\nwant: %#v", got, tc.want)
			}
		})
	}
}

func TestLoadFileAndMarshalRoundTrip(t *testing.T) {
	orig := &Suite{
		Version: 1,
		Rules: []Rule{
			{
				Name:   "prod pool floor",
				Where:  `env == "prod"`,
				Assert: "db.pool.maxSize >= 10",
			},
		},
	}

	raw, err := MarshalYAML(orig)
	if err != nil {
		t.Fatalf("MarshalYAML error: %v", err)
	}

	path := filepath.Join(t.TempDir(), DefaultRulesFile)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile error: %v", err)
	}
	if !reflect.DeepEqual(loaded, orig) {
		t.Errorf("round-trip mismatch\ngot:  %#v\nwant: %#v", loaded, orig)
	}

	if _, err := LoadFile(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatalf("expected error for missing file, got nil")
	}
}
