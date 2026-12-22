package spec

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultRulesFile is the default YAML filename loaded by `driftsieve test` and `driftsieve mutate`.
const DefaultRulesFile = ".driftsieve-tests.yaml"

// Suite represents a declarative DriftSieve config test file.
type Suite struct {
	Version int    `yaml:"version,omitempty" json:"version,omitempty"`
	Rules   []Rule `yaml:"rules" json:"rules"`
}

// Rule defines a single declarative assertion over one or more environments.
type Rule struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	File        string `yaml:"file,omitempty" json:"file,omitempty"`
	Where       string `yaml:"where,omitempty" json:"where,omitempty"`
	Assert      string `yaml:"assert" json:"assert"`
}

// LoadFile reads and validates a YAML rule suite from path.
func LoadFile(path string) (*Suite, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read rules file %q: %w", path, err)
	}
	suite, err := ParseBytes(data)
	if err != nil {
		return nil, fmt.Errorf("parse rules file %q: %w", path, err)
	}
	return suite, nil
}

// ParseBytes decodes and validates a YAML rule suite from raw bytes.
func ParseBytes(data []byte) (*Suite, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)

	var suite Suite
	if err := dec.Decode(&suite); err != nil {
		return nil, fmt.Errorf("decode rules yaml: %w", err)
	}
	if err := Validate(&suite); err != nil {
		return nil, err
	}
	return &suite, nil
}

// Validate checks that a rule suite has at least one well-formed rule.
func Validate(suite *Suite) error {
	if suite == nil {
		return fmt.Errorf("rule suite is nil")
	}
	if len(suite.Rules) == 0 {
		return fmt.Errorf("rule suite must contain at least one rule")
	}
	for i := range suite.Rules {
		r := &suite.Rules[i]
		r.Name = strings.TrimSpace(r.Name)
		r.Where = strings.TrimSpace(r.Where)
		r.Assert = strings.TrimSpace(r.Assert)
		r.File = strings.TrimSpace(r.File)

		if r.Name == "" {
			return fmt.Errorf("rule[%d]: missing required field 'name'", i)
		}
		if r.Assert == "" {
			return fmt.Errorf("rule[%d] (%q): missing required field 'assert'", i, r.Name)
		}
	}
	return nil
}

// MarshalYAML encodes a Suite to clean, human-readable YAML.
func MarshalYAML(suite *Suite) ([]byte, error) {
	if suite == nil {
		return nil, fmt.Errorf("cannot marshal nil rule suite")
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(suite); err != nil {
		return nil, fmt.Errorf("encode rules yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("close yaml encoder: %w", err)
	}
	return buf.Bytes(), nil
}
