package parser

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// EnvConfig holds all parsed configuration files for a single environment.
type EnvConfig struct {
	// Name is the human-readable identifier for this environment (typically the directory base name).
	Name string
	// Dir is the source directory path.
	Dir string
	// Files maps each slash-normalized relative file path to its flattened key-value pairs.
	Files map[string]map[string]string
}

// SupportedExtension returns true if the filename has a supported config format
// (.yaml, .yml, .json, .properties, .toml, .env, or .env.*).
func SupportedExtension(path string) bool {
	if isEnvFile(path) {
		return true
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml", ".json", ".properties", ".toml":
		return true
	default:
		return false
	}
}

// LoadDir walks dir, parses all supported config files (.yaml, .yml, .json, .properties),
// and returns an EnvConfig containing flattened canonical key-value maps keyed by relative path.
func LoadDir(dir string) (*EnvConfig, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("stat environment directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("environment path %q is not a directory", dir)
	}

	cleanDir := filepath.Clean(dir)
	env := &EnvConfig{
		Name:  filepath.Base(cleanDir),
		Dir:   cleanDir,
		Files: make(map[string]map[string]string),
	}

	err = filepath.WalkDir(cleanDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			// Skip hidden VCS/metadata directories like .git.
			if path != cleanDir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !SupportedExtension(path) {
			return nil
		}

		rel, err := filepath.Rel(cleanDir, path)
		if err != nil {
			return fmt.Errorf("compute relative path for %q: %w", path, err)
		}
		relSlash := filepath.ToSlash(rel)

		kv, err := ParseFile(path)
		if err != nil {
			return fmt.Errorf("parse %q: %w", relSlash, err)
		}
		env.Files[relSlash] = kv
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load directory %q: %w", dir, err)
	}

	return env, nil
}

// ParseFile parses a single YAML, JSON, or .properties file into a flattened canonical map.
func ParseFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read file %q: %w", path, err)
	}
	return ParseBytes(path, data)
}

// ParseBytes parses raw bytes according to the file name/extension of path.
func ParseBytes(path string, data []byte) (map[string]string, error) {
	if isEnvFile(path) {
		return parseDotEnv(data)
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".yaml", ".yml":
		return parseYAML(data)
	case ".json":
		return parseJSON(data)
	case ".properties":
		return parseProperties(data)
	case ".toml":
		return parseTOML(data)
	default:
		return nil, fmt.Errorf("unsupported config file extension %q", ext)
	}
}

func parseYAML(data []byte) (map[string]string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var docs []*yaml.Node

	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode yaml: %w", err)
		}
		if node.Kind == 0 || (node.Kind == yaml.DocumentNode && len(node.Content) == 0) {
			continue
		}
		// Skip empty/null documents (e.g. trailing ---).
		if node.Kind == yaml.DocumentNode && len(node.Content) == 1 && node.Content[0].Kind == yaml.ScalarNode && node.Content[0].Tag == "!!null" && node.Content[0].Value == "" {
			continue
		}
		docCopy := node
		docs = append(docs, &docCopy)
	}

	out := make(map[string]string)
	multi := len(docs) > 1
	for i, doc := range docs {
		prefix := ""
		if multi {
			prefix = fmt.Sprintf("doc[%d]", i)
		}
		flattenYAMLNode(prefix, doc, out)
	}
	return out, nil
}

func flattenYAMLNode(prefix string, node *yaml.Node, out map[string]string) {
	if node == nil {
		return
	}

	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			flattenYAMLNode(prefix, child, out)
		}
	case yaml.AliasNode:
		if node.Alias != nil {
			flattenYAMLNode(prefix, node.Alias, out)
		}
	case yaml.MappingNode:
		if len(node.Content) == 0 {
			if prefix != "" {
				out[prefix] = "{}"
			}
			return
		}
		// Apply YAML merge keys (<<) first so explicit keys in this mapping override them.
		for i := 0; i+1 < len(node.Content); i += 2 {
			kNode := node.Content[i]
			vNode := node.Content[i+1]
			if kNode.Tag == "!!merge" {
				flattenYAMLMerge(prefix, vNode, out)
			}
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			kNode := node.Content[i]
			vNode := node.Content[i+1]
			if kNode.Tag == "!!merge" {
				continue
			}
			key := kNode.Value
			nextPrefix := joinKey(prefix, key)
			flattenYAMLNode(nextPrefix, vNode, out)
		}
	case yaml.SequenceNode:
		if len(node.Content) == 0 {
			if prefix != "" {
				out[prefix] = "[]"
			}
			return
		}
		for i, item := range node.Content {
			nextPrefix := fmt.Sprintf("%s[%d]", prefix, i)
			flattenYAMLNode(nextPrefix, item, out)
		}
	case yaml.ScalarNode:
		if prefix == "" {
			prefix = "$value"
		}
		switch node.Tag {
		case "!!null":
			out[prefix] = "null"
		case "!!bool":
			out[prefix] = strings.ToLower(node.Value)
		default:
			out[prefix] = node.Value
		}
	}
}

func flattenYAMLMerge(prefix string, vNode *yaml.Node, out map[string]string) {
	switch vNode.Kind {
	case yaml.AliasNode:
		if vNode.Alias != nil {
			flattenYAMLNode(prefix, vNode.Alias, out)
		}
	case yaml.MappingNode:
		flattenYAMLNode(prefix, vNode, out)
	case yaml.SequenceNode:
		// In YAML merge sequences, earlier mappings take precedence over later ones.
		for i := len(vNode.Content) - 1; i >= 0; i-- {
			flattenYAMLMerge(prefix, vNode.Content[i], out)
		}
	}
}

func parseJSON(data []byte) (map[string]string, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return map[string]string{}, nil
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("decode json: %w", err)
	}

	// Ensure there is no trailing garbage after the root JSON value.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode json: unexpected trailing content")
		}
		return nil, fmt.Errorf("decode json: %w", err)
	}

	out := make(map[string]string)
	flattenValue("", root, out)
	return out, nil
}

func flattenValue(prefix string, val any, out map[string]string) {
	switch v := val.(type) {
	case nil:
		if prefix == "" {
			prefix = "$value"
		}
		out[prefix] = "null"
	case map[string]any:
		if len(v) == 0 {
			if prefix != "" {
				out[prefix] = "{}"
			}
			return
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			flattenValue(joinKey(prefix, k), v[k], out)
		}
	case []any:
		if len(v) == 0 {
			if prefix != "" {
				out[prefix] = "[]"
			}
			return
		}
		for i, item := range v {
			nextPrefix := fmt.Sprintf("%s[%d]", prefix, i)
			flattenValue(nextPrefix, item, out)
		}
	case json.Number:
		if prefix == "" {
			prefix = "$value"
		}
		out[prefix] = v.String()
	case string:
		if prefix == "" {
			prefix = "$value"
		}
		out[prefix] = v
	case bool:
		if prefix == "" {
			prefix = "$value"
		}
		out[prefix] = strconv.FormatBool(v)
	default:
		if prefix == "" {
			prefix = "$value"
		}
		out[prefix] = fmt.Sprintf("%v", v)
	}
}

func parseProperties(data []byte) (map[string]string, error) {
	out := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	// Support lines up to 1MB.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var pending strings.Builder
	continuing := false

	for scanner.Scan() {
		line := scanner.Text()
		if continuing {
			line = strings.TrimLeftFunc(line, unicode.IsSpace)
		} else {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
				continue
			}
			line = strings.TrimLeftFunc(line, unicode.IsSpace)
		}

		if hasOddTrailingBackslashes(line) {
			pending.WriteString(line[:len(line)-1])
			continuing = true
			continue
		}

		if continuing {
			pending.WriteString(line)
			line = pending.String()
			pending.Reset()
			continuing = false
		}

		k, v := splitPropertyLine(line)
		k = unescapeProperty(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		out[k] = unescapeProperty(strings.TrimSpace(v))
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan properties: %w", err)
	}

	if continuing {
		line := pending.String()
		k, v := splitPropertyLine(line)
		k = unescapeProperty(strings.TrimSpace(k))
		if k != "" {
			out[k] = unescapeProperty(strings.TrimSpace(v))
		}
	}

	return out, nil
}

func hasOddTrailingBackslashes(s string) bool {
	count := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}
	return count%2 == 1
}

// splitPropertyLine splits a .properties logical line into key and value on the first
// unescaped '=', ':', or whitespace separator.
func splitPropertyLine(line string) (string, string) {
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '=' || c == ':' {
			return line[:i], line[i+1:]
		}
		if c == ' ' || c == '\t' || c == '\f' {
			rest := strings.TrimLeft(line[i:], " \t\f")
			if len(rest) > 0 && (rest[0] == '=' || rest[0] == ':') {
				return line[:i], rest[1:]
			}
			return line[:i], rest
		}
	}
	return line, ""
}

func unescapeProperty(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'f':
			b.WriteByte('\f')
		case '\\':
			b.WriteByte('\\')
		case '=', ':', '#', '!':
			b.WriteByte(s[i])
		case 'u':
			if i+4 < len(s) {
				if r, err := strconv.ParseInt(s[i+1:i+5], 16, 32); err == nil {
					b.WriteRune(rune(r))
					i += 4
					continue
				}
			}
			b.WriteByte('u')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func joinKey(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}
