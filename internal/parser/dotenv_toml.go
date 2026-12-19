package parser

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

func isEnvFile(path string) bool {
	// Extract filename across both slash and OS separators.
	idx := strings.LastIndexAny(path, `/\`)
	base := path
	if idx >= 0 {
		base = path[idx+1:]
	}
	lower := strings.ToLower(base)
	return lower == ".env" || strings.HasPrefix(lower, ".env.") || strings.HasSuffix(lower, ".env")
}

// parseDotEnv parses .env and .env.* files supporting KEY=VALUE, optional "export " prefix,
// single- and double-quoted values (including multiline), inline comments, and blank lines.
func parseDotEnv(data []byte) (map[string]string, error) {
	out := make(map[string]string)
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	i := 0
	n := len(src)

	for i < n {
		// Skip leading whitespace and blank lines.
		for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}

		// Skip comment lines.
		if src[i] == '#' {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		// Read until '=' or end of line to extract key.
		lineStart := i
		eqIdx := -1
		for i < n && src[i] != '\n' {
			if src[i] == '=' {
				eqIdx = i
				break
			}
			i++
		}
		if eqIdx < 0 {
			line := strings.TrimSpace(src[lineStart:i])
			if line != "" {
				return nil, fmt.Errorf("parse dotenv: missing '=' in line %q", line)
			}
			continue
		}

		rawKey := strings.TrimSpace(src[lineStart:eqIdx])
		if strings.HasPrefix(rawKey, "export") && len(rawKey) > len("export") && (rawKey[6] == ' ' || rawKey[6] == '\t') {
			rawKey = strings.TrimSpace(rawKey[6:])
		}
		if rawKey == "" {
			return nil, fmt.Errorf("parse dotenv: empty key before '='")
		}

		// Advance past '=' and skip horizontal spaces before value.
		i = eqIdx + 1
		for i < n && (src[i] == ' ' || src[i] == '\t') {
			i++
		}

		if i >= n || src[i] == '\n' {
			out[rawKey] = ""
			if i < n && src[i] == '\n' {
				i++
			}
			continue
		}

		switch src[i] {
		case '"':
			val, next, err := parseDotEnvDoubleQuoted(src, i+1)
			if err != nil {
				return nil, fmt.Errorf("parse dotenv key %q: %w", rawKey, err)
			}
			out[rawKey] = val
			i = skipRestOfLine(src, next)
		case '\'':
			val, next, err := parseDotEnvSingleQuoted(src, i+1)
			if err != nil {
				return nil, fmt.Errorf("parse dotenv key %q: %w", rawKey, err)
			}
			out[rawKey] = val
			i = skipRestOfLine(src, next)
		default:
			valStart := i
			for i < n && src[i] != '\n' {
				i++
			}
			rawVal := src[valStart:i]
			out[rawKey] = stripDotEnvInlineComment(rawVal)
			if i < n && src[i] == '\n' {
				i++
			}
		}
	}

	return out, nil
}

func parseDotEnvSingleQuoted(src string, start int) (string, int, error) {
	end := strings.IndexByte(src[start:], '\'')
	if end < 0 {
		return "", start, fmt.Errorf("unterminated single-quoted value")
	}
	return src[start : start+end], start + end + 1, nil
}

func parseDotEnvDoubleQuoted(src string, start int) (string, int, error) {
	var b strings.Builder
	i := start
	for i < len(src) {
		ch := src[i]
		if ch == '"' {
			return b.String(), i + 1, nil
		}
		if ch == '\\' && i+1 < len(src) {
			i++
			switch src[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte('\\')
				b.WriteByte(src[i])
			}
			i++
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return "", start, fmt.Errorf("unterminated double-quoted value")
}

func skipRestOfLine(src string, i int) int {
	for i < len(src) && src[i] != '\n' {
		i++
	}
	if i < len(src) && src[i] == '\n' {
		i++
	}
	return i
}

func stripDotEnvInlineComment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed[0] == '#' {
		return ""
	}
	for i := 1; i < len(trimmed); i++ {
		if trimmed[i] == '#' && (trimmed[i-1] == ' ' || trimmed[i-1] == '\t') {
			return strings.TrimSpace(trimmed[:i])
		}
	}
	return trimmed
}

// parseTOML parses a TOML document into a flattened canonical key-value map.
func parseTOML(data []byte) (map[string]string, error) {
	p := &tomlParser{
		src: strings.ReplaceAll(string(data), "\r\n", "\n"),
	}
	root, err := p.parse()
	if err != nil {
		return nil, fmt.Errorf("decode toml: %w", err)
	}
	out := make(map[string]string)
	flattenValue("", root, out)
	return out, nil
}

type tomlParser struct {
	src string
	pos int
}

func (p *tomlParser) parse() (map[string]any, error) {
	root := make(map[string]any)
	current := root

	for {
		p.skipWSAndComments()
		if p.eof() {
			break
		}

		if p.peek() == '[' {
			isArrayTable := p.pos+1 < len(p.src) && p.src[p.pos+1] == '['
			if isArrayTable {
				p.pos += 2
			} else {
				p.pos++
			}
			p.skipInlineWS()
			path, err := p.parseKeyPath()
			if err != nil {
				return nil, err
			}
			p.skipInlineWS()
			if isArrayTable {
				if p.pos+1 >= len(p.src) || p.src[p.pos] != ']' || p.src[p.pos+1] != ']' {
					return nil, fmt.Errorf("expected ']]' closing array-of-tables header")
				}
				p.pos += 2
				tbl, err := ensureArrayTable(root, path)
				if err != nil {
					return nil, err
				}
				current = tbl
			} else {
				if p.eof() || p.peek() != ']' {
					return nil, fmt.Errorf("expected ']' closing table header")
				}
				p.pos++
				tbl, err := ensureTable(root, path)
				if err != nil {
					return nil, err
				}
				current = tbl
			}
			if err := p.expectEndOfLine(); err != nil {
				return nil, err
			}
			continue
		}

		// Key = Value assignment.
		keyPath, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipInlineWS()
		if p.eof() || p.peek() != '=' {
			return nil, fmt.Errorf("expected '=' after key %q", strings.Join(keyPath, "."))
		}
		p.pos++
		p.skipInlineWS()

		val, err := p.parseValue()
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", strings.Join(keyPath, "."), err)
		}
		if err := setNestedValue(current, keyPath, val); err != nil {
			return nil, err
		}
		if err := p.expectEndOfLine(); err != nil {
			return nil, err
		}
	}

	return root, nil
}

func (p *tomlParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *tomlParser) peek() byte {
	return p.src[p.pos]
}

func (p *tomlParser) skipInlineWS() {
	for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *tomlParser) skipWSAndComments() {
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' || ch == '\n' {
			p.pos++
			continue
		}
		if ch == '#' {
			for !p.eof() && p.src[p.pos] != '\n' {
				p.pos++
			}
			continue
		}
		break
	}
}

func (p *tomlParser) expectEndOfLine() error {
	p.skipInlineWS()
	if p.eof() {
		return nil
	}
	if p.peek() == '#' {
		for !p.eof() && p.src[p.pos] != '\n' {
			p.pos++
		}
	}
	if p.eof() {
		return nil
	}
	if p.peek() == '\n' {
		p.pos++
		return nil
	}
	return fmt.Errorf("unexpected trailing token %q", string(p.peek()))
}

func (p *tomlParser) parseKeyPath() ([]string, error) {
	var parts []string
	for {
		p.skipInlineWS()
		seg, err := p.parseKeySegment()
		if err != nil {
			return nil, err
		}
		parts = append(parts, seg)
		p.skipInlineWS()
		if !p.eof() && p.peek() == '.' {
			p.pos++
			continue
		}
		break
	}
	return parts, nil
}

func (p *tomlParser) parseKeySegment() (string, error) {
	if p.eof() {
		return "", fmt.Errorf("unexpected end of input while reading key")
	}
	switch p.peek() {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	default:
		start := p.pos
		for !p.eof() {
			ch := p.src[p.pos]
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
				p.pos++
				continue
			}
			break
		}
		if p.pos == start {
			return "", fmt.Errorf("invalid key character %q", string(p.peek()))
		}
		return p.src[start:p.pos], nil
	}
}

func (p *tomlParser) parseValue() (any, error) {
	if p.eof() {
		return nil, fmt.Errorf("unexpected end of input while reading value")
	}
	switch p.peek() {
	case '"':
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			return p.parseMultilineBasicString()
		}
		return p.parseBasicString()
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			return p.parseMultilineLiteralString()
		}
		return p.parseLiteralString()
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	default:
		return p.parseScalar()
	}
}

func (p *tomlParser) parseBasicString() (string, error) {
	p.pos++ // skip opening '"'
	var b strings.Builder
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '"' {
			p.pos++
			return b.String(), nil
		}
		if ch == '\n' {
			return "", fmt.Errorf("newline inside single-line basic string")
		}
		if ch == '\\' {
			p.pos++
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
			continue
		}
		b.WriteByte(ch)
		p.pos++
	}
	return "", fmt.Errorf("unterminated basic string")
}

func (p *tomlParser) parseMultilineBasicString() (string, error) {
	p.pos += 3 // skip opening '"""'
	if !p.eof() && p.peek() == '\n' {
		p.pos++
	}
	var b strings.Builder
	for !p.eof() {
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			p.pos += 3
			// Up to 2 extra quotes allowed immediately before closing delimiter.
			for !p.eof() && p.peek() == '"' {
				b.WriteByte('"')
				p.pos++
			}
			return b.String(), nil
		}
		if p.peek() == '\\' {
			p.pos++
			// Line-ending backslash trims whitespace and newlines.
			save := p.pos
			for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
				p.pos++
			}
			if !p.eof() && p.src[p.pos] == '\n' {
				for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\n') {
					p.pos++
				}
				continue
			}
			p.pos = save
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
			continue
		}
		b.WriteByte(p.src[p.pos])
		p.pos++
	}
	return "", fmt.Errorf("unterminated multiline basic string")
}

func (p *tomlParser) parseEscape() (rune, error) {
	if p.eof() {
		return 0, fmt.Errorf("unterminated escape sequence")
	}
	ch := p.src[p.pos]
	p.pos++
	switch ch {
	case 'b':
		return '\b', nil
	case 't':
		return '\t', nil
	case 'n':
		return '\n', nil
	case 'f':
		return '\f', nil
	case 'r':
		return '\r', nil
	case '"':
		return '"', nil
	case '\\':
		return '\\', nil
	case 'u':
		if p.pos+4 > len(p.src) {
			return 0, fmt.Errorf("invalid \\u escape")
		}
		v, err := strconv.ParseInt(p.src[p.pos:p.pos+4], 16, 32)
		if err != nil {
			return 0, fmt.Errorf("invalid \\u escape: %w", err)
		}
		p.pos += 4
		return rune(v), nil
	case 'U':
		if p.pos+8 > len(p.src) {
			return 0, fmt.Errorf("invalid \\U escape")
		}
		v, err := strconv.ParseInt(p.src[p.pos:p.pos+8], 16, 32)
		if err != nil {
			return 0, fmt.Errorf("invalid \\U escape: %w", err)
		}
		p.pos += 8
		return rune(v), nil
	default:
		return 0, fmt.Errorf("unsupported escape sequence \\%c", ch)
	}
}

func (p *tomlParser) parseLiteralString() (string, error) {
	p.pos++ // skip opening '\''
	start := p.pos
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '\'' {
			val := p.src[start:p.pos]
			p.pos++
			return val, nil
		}
		if ch == '\n' {
			return "", fmt.Errorf("newline inside single-line literal string")
		}
		p.pos++
	}
	return "", fmt.Errorf("unterminated literal string")
}

func (p *tomlParser) parseMultilineLiteralString() (string, error) {
	p.pos += 3 // skip opening '\'\'\''
	if !p.eof() && p.peek() == '\n' {
		p.pos++
	}
	start := p.pos
	idx := strings.Index(p.src[start:], `'''`)
	if idx < 0 {
		return "", fmt.Errorf("unterminated multiline literal string")
	}
	val := p.src[start : start+idx]
	p.pos = start + idx + 3
	return val, nil
}

func (p *tomlParser) parseArray() ([]any, error) {
	p.pos++ // skip '['
	items := make([]any, 0)
	for {
		p.skipWSAndComments()
		if p.eof() {
			return nil, fmt.Errorf("unterminated array")
		}
		if p.peek() == ']' {
			p.pos++
			return items, nil
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		items = append(items, val)
		p.skipWSAndComments()
		if p.eof() {
			return nil, fmt.Errorf("unterminated array")
		}
		if p.peek() == ',' {
			p.pos++
			continue
		}
		if p.peek() == ']' {
			p.pos++
			return items, nil
		}
		return nil, fmt.Errorf("expected ',' or ']' in array, got %q", string(p.peek()))
	}
}

func (p *tomlParser) parseInlineTable() (map[string]any, error) {
	p.pos++ // skip '{'
	tbl := make(map[string]any)
	for {
		p.skipInlineWS()
		if p.eof() {
			return nil, fmt.Errorf("unterminated inline table")
		}
		if p.peek() == '}' {
			p.pos++
			return tbl, nil
		}
		keyPath, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipInlineWS()
		if p.eof() || p.peek() != '=' {
			return nil, fmt.Errorf("expected '=' inside inline table")
		}
		p.pos++
		p.skipInlineWS()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if err := setNestedValue(tbl, keyPath, val); err != nil {
			return nil, err
		}
		p.skipInlineWS()
		if p.eof() {
			return nil, fmt.Errorf("unterminated inline table")
		}
		if p.peek() == ',' {
			p.pos++
			continue
		}
		if p.peek() == '}' {
			p.pos++
			return tbl, nil
		}
		return nil, fmt.Errorf("expected ',' or '}' in inline table, got %q", string(p.peek()))
	}
}

func (p *tomlParser) parseScalar() (any, error) {
	start := p.pos
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == '\n' || ch == '#' || ch == ',' || ch == ']' || ch == '}' {
			break
		}
		p.pos++
	}
	raw := strings.TrimSpace(p.src[start:p.pos])
	if raw == "" {
		return nil, fmt.Errorf("empty scalar value")
	}

	switch raw {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}

	// Normalize numeric underscores for plain integers/floats (e.g. 1_000 -> 1000).
	cleaned := strings.ReplaceAll(raw, "_", "")
	if isTOMLInteger(cleaned) {
		return cleaned, nil
	}
	if _, err := strconv.ParseFloat(cleaned, 64); err == nil {
		return cleaned, nil
	}
	// Preserve ISO-8601 date/time values cleanly.
	if isTOMLDateTime(raw) {
		return raw, nil
	}
	return nil, fmt.Errorf("invalid scalar value %q", raw)
}

func isTOMLInteger(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0o") || strings.HasPrefix(s, "0b") {
		_, err := strconv.ParseInt(s, 0, 64)
		return err == nil
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

func isTOMLDateTime(s string) bool {
	if len(s) < 8 {
		return false
	}
	hasDate := len(s) >= 10 && s[4] == '-' && s[7] == '-' && unicode.IsDigit(rune(s[0]))
	hasTime := s[2] == ':' && s[5] == ':' && unicode.IsDigit(rune(s[0]))
	return hasDate || hasTime
}

func ensureTable(root map[string]any, path []string) (map[string]any, error) {
	curr := root
	for _, seg := range path {
		next, exists := curr[seg]
		if !exists {
			child := make(map[string]any)
			curr[seg] = child
			curr = child
			continue
		}
		switch v := next.(type) {
		case map[string]any:
			curr = v
		case []any:
			if len(v) == 0 {
				return nil, fmt.Errorf("cannot descend into empty array %q", seg)
			}
			last, ok := v[len(v)-1].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("array %q does not contain tables", seg)
			}
			curr = last
		default:
			return nil, fmt.Errorf("table %q conflicts with existing scalar value", seg)
		}
	}
	return curr, nil
}

func ensureArrayTable(root map[string]any, path []string) (map[string]any, error) {
	parent, err := ensureTable(root, path[:len(path)-1])
	if err != nil {
		return nil, err
	}
	leaf := path[len(path)-1]
	newItem := make(map[string]any)
	existing, ok := parent[leaf]
	if !ok {
		parent[leaf] = []any{newItem}
		return newItem, nil
	}
	arr, ok := existing.([]any)
	if !ok {
		return nil, fmt.Errorf("array of tables %q conflicts with non-array value", leaf)
	}
	parent[leaf] = append(arr, newItem)
	return newItem, nil
}

func setNestedValue(curr map[string]any, path []string, val any) error {
	target, err := ensureTable(curr, path[:len(path)-1])
	if err != nil {
		return err
	}
	leaf := path[len(path)-1]
	target[leaf] = val
	return nil
}
