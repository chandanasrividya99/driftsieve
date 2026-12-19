package graph

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
)

// KeyID uniquely identifies a configuration key within a relative config file path.
type KeyID struct {
	File string
	Key  string
}

// BlastRadius captures the static code footprint of a drifted configuration key.
type BlastRadius struct {
	AffectedServices []string `json:"affectedServices"`
	AffectedFiles    []string `json:"affectedFiles"`
	ReferenceCount   int      `json:"referenceCount"`
	FanOutScore      int      `json:"fanOutScore"`
}

// Result holds the scanned blast radius for every drifted key.
type Result struct {
	Scanned      bool
	CodeRoots    []string
	FilesScanned int
	Keys         map[KeyID]*BlastRadius
}

// Lookup returns the BlastRadius for a (file, key) pair, or nil if none was found.
func (r *Result) Lookup(file, key string) *BlastRadius {
	if r == nil || !r.Scanned {
		return nil
	}
	return r.Keys[KeyID{File: file, Key: key}]
}

// SupportedCodeExtension reports whether path has a source file extension scanned by internal/graph.
func SupportedCodeExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".py", ".js", ".ts", ".java", ".yaml", ".yml", ".tf":
		return true
	default:
		return false
	}
}

var skippedDirs = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	"vendor":       {},
}

// ambiguousLeafKeys are common single-word leaf keys that produce too many false positives
// if matched standalone without their parent prefix.
var ambiguousLeafKeys = map[string]struct{}{
	"id": {}, "name": {}, "type": {}, "value": {}, "val": {}, "key": {},
	"host": {}, "hostname": {}, "port": {}, "url": {}, "uri": {}, "path": {},
	"level": {}, "enabled": {}, "disabled": {}, "enable": {}, "disable": {},
	"timeout": {}, "retry": {}, "retries": {}, "memory": {}, "cpu": {},
	"limit": {}, "limits": {}, "requests": {}, "replicas": {}, "replica": {},
	"namespace": {}, "env": {}, "environment": {}, "stage": {}, "mode": {},
	"size": {}, "count": {}, "max": {}, "min": {}, "default": {}, "config": {},
	"data": {}, "spec": {}, "kind": {}, "image": {}, "tag": {}, "tags": {},
	"label": {}, "labels": {}, "version": {}, "debug": {}, "trace": {},
	"flag": {}, "flags": {}, "ttl": {}, "cache": {}, "pool": {}, "tls": {},
	"ssl": {}, "auth": {}, "user": {}, "username": {}, "pass": {}, "password": {},
	"secret": {}, "token": {}, "region": {}, "bucket": {}, "cluster": {},
	"service": {}, "server": {}, "client": {}, "status": {}, "format": {},
	"target": {}, "source": {}, "prefix": {}, "suffix": {}, "index": {},
}

type keyPatternSet struct {
	id       KeyID
	patterns []string
}

// Scan statically scans codeRoots for references to each drifted key in diffs,
// automatically skipping .git, node_modules, vendor, and excludeDirs (typically the compared config directories).
func Scan(codeRoots []string, excludeDirs []string, diffs []differ.Diff) (*Result, error) {
	if len(codeRoots) == 0 {
		return &Result{Scanned: false}, nil
	}

	resolvedRoots := make([]string, 0, len(codeRoots))
	for _, root := range codeRoots {
		info, err := os.Stat(root)
		if err != nil {
			return nil, fmt.Errorf("stat code root %q: %w", root, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("code root %q is not a directory", root)
		}
		abs, err := canonicalPath(root)
		if err != nil {
			return nil, fmt.Errorf("resolve code root %q: %w", root, err)
		}
		resolvedRoots = append(resolvedRoots, abs)
	}

	excluded := make(map[string]struct{}, len(excludeDirs))
	for _, dir := range excludeDirs {
		if dir == "" {
			continue
		}
		if abs, err := canonicalPath(dir); err == nil {
			excluded[abs] = struct{}{}
		}
	}

	patternSets := buildPatternSets(diffs)

	type accum struct {
		services map[string]struct{}
		files    map[string]struct{}
		refs     int
	}
	accums := make(map[KeyID]*accum, len(patternSets))
	for _, ps := range patternSets {
		accums[ps.id] = &accum{
			services: make(map[string]struct{}),
			files:    make(map[string]struct{}),
		}
	}

	filesScanned := 0
	visitedFiles := make(map[string]struct{})

	for _, rootAbs := range resolvedRoots {
		rootBase := filepath.Base(rootAbs)

		err := filepath.WalkDir(rootAbs, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}

			if d.IsDir() {
				if path != rootAbs {
					base := d.Name()
					if _, skip := skippedDirs[base]; skip || strings.HasPrefix(base, ".") {
						return filepath.SkipDir
					}
				}
				if absDir, err := canonicalPath(path); err == nil {
					if _, skip := excluded[absDir]; skip {
						return filepath.SkipDir
					}
				}
				return nil
			}

			if !SupportedCodeExtension(path) {
				return nil
			}

			absFile, err := canonicalPath(path)
			if err != nil {
				return nil
			}
			if _, seen := visitedFiles[absFile]; seen {
				return nil
			}
			visitedFiles[absFile] = struct{}{}

			data, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read source file %q: %w", path, err)
			}
			filesScanned++

			content := string(data)
			serviceName, displayFile := classifyLocation(rootAbs, rootBase, absFile)

			for _, ps := range patternSets {
				count := countKeyReferences(content, ps.patterns)
				if count > 0 {
					a := accums[ps.id]
					a.services[serviceName] = struct{}{}
					a.files[displayFile] = struct{}{}
					a.refs += count
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan code root %q: %w", rootAbs, err)
		}
	}

	keys := make(map[KeyID]*BlastRadius, len(accums))
	for id, a := range accums {
		if a.refs == 0 {
			continue
		}
		services := sortedSet(a.services)
		files := sortedSet(a.files)
		keys[id] = &BlastRadius{
			AffectedServices: services,
			AffectedFiles:    files,
			ReferenceCount:   a.refs,
			FanOutScore:      computeFanOutScore(len(services), len(files)),
		}
	}

	return &Result{
		Scanned:      true,
		CodeRoots:    append([]string(nil), codeRoots...),
		FilesScanned: filesScanned,
		Keys:         keys,
	}, nil
}

func buildPatternSets(diffs []differ.Diff) []keyPatternSet {
	// Track how many distinct drifted keys share a leaf segment so we only match unambiguous leaves.
	leafCounts := make(map[string]int, len(diffs))
	seenID := make(map[KeyID]struct{}, len(diffs))
	uniqueDiffs := make([]differ.Diff, 0, len(diffs))

	for _, d := range diffs {
		id := KeyID{File: d.File, Key: d.Key}
		if _, ok := seenID[id]; ok {
			continue
		}
		seenID[id] = struct{}{}
		uniqueDiffs = append(uniqueDiffs, d)

		cleanKey := stripDocPrefix(d.Key)
		leaf := extractLeaf(cleanKey)
		if leaf != "" {
			leafCounts[strings.ToLower(leaf)]++
		}
	}

	sets := make([]keyPatternSet, 0, len(uniqueDiffs))
	for _, d := range uniqueDiffs {
		id := KeyID{File: d.File, Key: d.Key}
		cleanKey := stripDocPrefix(d.Key)
		leaf := extractLeaf(cleanKey)
		allowLeaf := isUnambiguousLeaf(leaf, leafCounts[strings.ToLower(leaf)])
		patterns := CandidatePatterns(cleanKey, allowLeaf)
		sets = append(sets, keyPatternSet{
			id:       id,
			patterns: patterns,
		})
	}
	return sets
}

// CandidatePatterns generates the naming convention variants searched for a config key:
// exact dot-path, SCREAMING_SNAKE_CASE env var (both camel-split and joined), snake_case,
// and optionally the unambiguous leaf key.
func CandidatePatterns(key string, allowLeaf bool) []string {
	cleanKey := stripDocPrefix(key)
	seen := make(map[string]struct{})
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if len(p) < 3 {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}

	// 1. Exact dot-path (and without array indices if any, e.g. containers[0].image -> containers.image).
	add(cleanKey)
	noIdx := stripArrayIndices(cleanKey)
	if noIdx != cleanKey {
		add(noIdx)
	}

	// 2. Env-var forms: DB_POOL_MAX_SIZE (camel-split) and DB_POOL_MAXSIZE (segment-joined).
	splitWords := splitCamelAndPunct(noIdx)
	if len(splitWords) > 0 {
		upperSplit := make([]string, len(splitWords))
		lowerSplit := make([]string, len(splitWords))
		for i, w := range splitWords {
			upperSplit[i] = strings.ToUpper(w)
			lowerSplit[i] = strings.ToLower(w)
		}
		add(strings.Join(upperSplit, "_"))
		if len(splitWords) >= 2 {
			add(strings.Join(lowerSplit, "_"))
		}
	}

	rawSegments := splitPunctOnly(noIdx)
	if len(rawSegments) > 0 {
		upperRaw := make([]string, len(rawSegments))
		for i, seg := range rawSegments {
			upperRaw[i] = strings.ToUpper(seg)
		}
		add(strings.Join(upperRaw, "_"))
	}

	// 3. Unambiguous leaf key (exact leaf and its SCREAMING_SNAKE form).
	if allowLeaf {
		leaf := extractLeaf(noIdx)
		if leaf != "" {
			add(leaf)
			leafWords := splitCamelAndPunct(leaf)
			if len(leafWords) >= 2 {
				upperLeaf := make([]string, len(leafWords))
				for i, w := range leafWords {
					upperLeaf[i] = strings.ToUpper(w)
				}
				add(strings.Join(upperLeaf, "_"))
			}
		}
	}

	return out
}

func countKeyReferences(content string, patterns []string) int {
	if len(patterns) == 0 || content == "" {
		return 0
	}
	// Match longest patterns first and avoid double-counting overlapping spans
	// (e.g. "maxSize" inside "db.pool.maxSize").
	ordered := append([]string(nil), patterns...)
	sort.Slice(ordered, func(i, j int) bool {
		return len(ordered[i]) > len(ordered[j])
	})

	type span struct{ start, end int }
	var matched []span

	for _, pat := range ordered {
		if pat == "" || len(content) < len(pat) {
			continue
		}
		pos := 0
		for {
			idx := strings.Index(content[pos:], pat)
			if idx < 0 {
				break
			}
			absIdx := pos + idx
			endIdx := absIdx + len(pat)
			pos = endIdx

			prevOK := absIdx == 0 || !isIdentByte(content[absIdx-1])
			nextOK := endIdx == len(content) || !isIdentByte(content[endIdx])
			if !prevOK || !nextOK {
				continue
			}

			overlaps := false
			for _, s := range matched {
				if absIdx < s.end && endIdx > s.start {
					overlaps = true
					break
				}
			}
			if !overlaps {
				matched = append(matched, span{start: absIdx, end: endIdx})
			}
		}
	}
	return len(matched)
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func classifyLocation(rootAbs, rootBase, fileAbs string) (serviceName, displayFile string) {
	rel, err := filepath.Rel(rootAbs, fileAbs)
	if err != nil {
		return rootBase, filepath.ToSlash(fileAbs)
	}
	relSlash := filepath.ToSlash(rel)
	parts := strings.Split(relSlash, "/")
	if len(parts) >= 2 {
		return parts[0], relSlash
	}
	return rootBase, rootBase + "/" + relSlash
}

func computeFanOutScore(services, files int) int {
	if services <= 0 || files <= 0 {
		return 0
	}
	var score int
	switch {
	case services == 1:
		score = 20
		if files > 1 {
			extra := (files - 1) * 10
			if extra > 20 {
				extra = 20
			}
			score += extra
		}
	case services == 2:
		score = 55
		if files > 2 {
			extra := (files - 2) * 5
			if extra > 15 {
				extra = 15
			}
			score += extra
		}
	case services == 3:
		score = 80
		if files > 3 {
			extra := (files - 3) * 5
			if extra > 10 {
				extra = 10
			}
			score += extra
		}
	default:
		score = 90 + (services-4)*5
	}
	if score > 100 {
		score = 100
	}
	return score
}

func stripDocPrefix(key string) string {
	if strings.HasPrefix(key, "doc[") {
		if idx := strings.Index(key, "]."); idx > 0 {
			return key[idx+2:]
		}
	}
	return key
}

func stripArrayIndices(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	inBracket := false
	for i := 0; i < len(key); i++ {
		switch key[i] {
		case '[':
			inBracket = true
		case ']':
			inBracket = false
		default:
			if !inBracket {
				b.WriteByte(key[i])
			}
		}
	}
	return b.String()
}

func extractLeaf(key string) string {
	noIdx := stripArrayIndices(key)
	parts := strings.Split(noIdx, ".")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-1]
}

func isUnambiguousLeaf(leaf string, occurrences int) bool {
	if leaf == "" || occurrences != 1 {
		return false
	}
	lower := strings.ToLower(leaf)
	if _, ambiguous := ambiguousLeafKeys[lower]; ambiguous {
		return false
	}
	// Require either a compound identifier (camelCase/snake_case/kebab-case) of >= 7 chars,
	// or a single specific word of >= 10 chars.
	words := splitCamelAndPunct(leaf)
	if len(words) >= 2 && len(leaf) >= 7 {
		return true
	}
	return len(leaf) >= 10
}

func splitCamelAndPunct(s string) []string {
	var words []string
	var cur []rune
	runes := []rune(s)

	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}

	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := runes[i-1]
			nextIsLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextIsLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

func splitPunctOnly(s string) []string {
	var parts []string
	var cur []rune
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			if len(cur) > 0 {
				parts = append(parts, string(cur))
				cur = cur[:0]
			}
			continue
		}
		cur = append(cur, r)
	}
	if len(cur) > 0 {
		parts = append(parts, string(cur))
	}
	return parts
}

func canonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func sortedSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
