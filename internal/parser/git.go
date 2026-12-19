package parser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// LoadBranch loads and flattens all supported config files from a git branch or ref
// without checking out the branch or modifying the working tree.
// If subdir is non-empty, only files under that repo-relative subdirectory are loaded
// and their keys in EnvConfig.Files are relative to subdir.
func LoadBranch(workDir, branch, subdir string) (*EnvConfig, error) {
	if strings.TrimSpace(branch) == "" {
		return nil, fmt.Errorf("branch name cannot be empty")
	}
	if workDir == "" {
		workDir = "."
	}

	repoRoot, err := gitRepoRoot(workDir)
	if err != nil {
		return nil, fmt.Errorf("locate git repository from %q: %w", workDir, err)
	}

	if err := verifyGitRef(repoRoot, branch); err != nil {
		return nil, fmt.Errorf("resolve git branch %q: %w", branch, err)
	}

	cleanSubdir, err := normalizeBranchSubdir(subdir)
	if err != nil {
		return nil, err
	}

	args := []string{"-c", "core.quotePath=false", "ls-tree", "-r", "--name-only", branch}
	if cleanSubdir != "" {
		args = append(args, "--", cleanSubdir)
	}

	out, err := runGitCmd(repoRoot, args...)
	if err != nil {
		return nil, fmt.Errorf("list files on branch %q: %w", branch, err)
	}

	env := &EnvConfig{
		Name:  branch,
		Dir:   cleanSubdir,
		Files: make(map[string]map[string]string),
	}

	prefix := ""
	if cleanSubdir != "" {
		prefix = cleanSubdir + "/"
	}

	for _, rawLine := range strings.Split(string(out), "\n") {
		repoPath := filepath.ToSlash(strings.TrimSpace(rawLine))
		if repoPath == "" {
			continue
		}

		relPath := repoPath
		if prefix != "" {
			if !strings.HasPrefix(repoPath, prefix) {
				continue
			}
			relPath = strings.TrimPrefix(repoPath, prefix)
		}

		if hasHiddenDirSegment(relPath) {
			continue
		}
		if !SupportedExtension(relPath) {
			continue
		}

		content, err := runGitCmd(repoRoot, "show", branch+":"+repoPath)
		if err != nil {
			return nil, fmt.Errorf("read %q from branch %q: %w", repoPath, branch, err)
		}

		kv, err := ParseBytes(relPath, content)
		if err != nil {
			return nil, fmt.Errorf("parse %q on branch %q: %w", relPath, branch, err)
		}
		env.Files[relPath] = kv
	}

	return env, nil
}

func normalizeBranchSubdir(subdir string) (string, error) {
	trimmed := strings.TrimSpace(subdir)
	if trimmed == "" {
		return "", nil
	}
	clean := filepath.ToSlash(filepath.Clean(trimmed))
	clean = strings.TrimPrefix(clean, "/")
	if clean == "" || clean == "." {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid --path %q: must stay within repository root", subdir)
	}
	return clean, nil
}

func hasHiddenDirSegment(relSlash string) bool {
	parts := strings.Split(relSlash, "/")
	if len(parts) <= 1 {
		return false
	}
	for _, dir := range parts[:len(parts)-1] {
		if strings.HasPrefix(dir, ".") {
			return true
		}
	}
	return false
}

func gitRepoRoot(workDir string) (string, error) {
	out, err := runGitCmd(workDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", fmt.Errorf("empty git repository root")
	}
	return root, nil
}

func verifyGitRef(repoRoot, ref string) error {
	_, err := runGitCmd(repoRoot, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return fmt.Errorf("branch or ref not found: %w", err)
	}
	return nil
}

func runGitCmd(workDir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	fullArgs := make([]string, 0, len(args)+2)
	fullArgs = append(fullArgs, "-C", workDir)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("git %s timed out: %w", strings.Join(args, " "), ctx.Err())
		}
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return nil, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, errMsg)
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}
