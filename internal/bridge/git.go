package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrNotGitRepo indicates the target working directory is not inside a Git repository.
var ErrNotGitRepo = errors.New("not inside a git repository")

// Runner executes external CLI commands (`git`, `rex`) with bounded context.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// pipeDrainGrace bounds how long Run waits, after the child exits or is killed, for descendants
// (such as ssh under `rex -S`) that still hold the inherited output pipes.
const pipeDrainGrace = time.Second

// ExecRunner invokes real OS subprocesses via os/exec.
type ExecRunner struct{}

// Run executes name with args, separating stdout from stderr so JSON parsers see clean stdout.
// When launched from a macOS GUI app (T3 Code.app) or minimal systemd unit whose PATH omits
// ~/.local/bin or /opt/homebrew/bin, it falls back across standard user/package-manager bin paths.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	resolved, env := resolveExecutableAndEnv(name)
	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Env = env
	cmd.WaitDelay = pipeDrainGrace
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func resolveExecutableAndEnv(name string) (string, []string) {
	fallbacks := fallbackBinDirs()
	env := os.Environ()
	mergedPath := augmentPath(os.Getenv("PATH"), fallbacks)
	replaced := false
	for i, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			env[i] = "PATH=" + mergedPath
			replaced = true
			break
		}
	}
	if !replaced {
		env = append(env, "PATH="+mergedPath)
	}

	if strings.ContainsRune(name, filepath.Separator) {
		return name, env
	}
	if found, err := exec.LookPath(name); err == nil {
		return found, env
	}
	for _, dir := range fallbacks {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, env
		}
	}
	return name, env
}

func fallbackBinDirs() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	return dirs
}

func augmentPath(current string, fallbacks []string) string {
	seen := make(map[string]bool)
	var parts []string
	for _, entry := range filepath.SplitList(current) {
		if entry != "" && !seen[entry] {
			seen[entry] = true
			parts = append(parts, entry)
		}
	}
	for _, dir := range fallbacks {
		if dir != "" && !seen[dir] {
			seen[dir] = true
			parts = append(parts, dir)
		}
	}
	return strings.Join(parts, string(filepath.ListSeparator))
}

// WorktreeInfo captures canonical Git repository and linked-worktree coordinates.
type WorktreeInfo struct {
	Root             string `json:"root"`
	GitDir           string `json:"git_dir"`
	CommonDir        string `json:"common_dir"`
	ProjectName      string `json:"project_name"`
	Branch           string `json:"branch,omitempty"`
	ShortHEAD        string `json:"short_head,omitempty"`
	WindowLabel      string `json:"window_label"`
	IsLinkedWorktree bool   `json:"is_linked_worktree"`
}

// ResolveWorktree resolves canonical repository identity and linked-worktree metadata from cwd.
func ResolveWorktree(ctx context.Context, r Runner, cwd string) (WorktreeInfo, error) {
	if strings.TrimSpace(cwd) == "" {
		cwd = "."
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return WorktreeInfo{}, fmt.Errorf("resolve absolute cwd %q: %w", cwd, err)
	}
	absCwd = canonicalPath(absCwd)

	out, err := r.Run(ctx, "git", "-C", absCwd, "rev-parse", "--git-dir", "--git-common-dir", "--show-toplevel")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not a git repository") {
			return WorktreeInfo{}, fmt.Errorf("%w: %s", ErrNotGitRepo, absCwd)
		}
		return WorktreeInfo{}, fmt.Errorf("git rev-parse in %s: %w", absCwd, err)
	}

	lines := splitNonEmptyLines(string(out))
	if len(lines) < 3 {
		return WorktreeInfo{}, fmt.Errorf("git rev-parse returned %d lines, expected 3", len(lines))
	}

	gitDir := resolveGitPath(absCwd, lines[0])
	commonDir := resolveGitPath(absCwd, lines[1])
	root := resolveGitPath(absCwd, lines[2])

	projectName := deriveProjectName(commonDir, root)
	isLinked := gitDir != commonDir

	branchOut, branchErr := r.Run(ctx, "git", "-C", root, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch := ""
	if branchErr == nil {
		branch = strings.TrimSpace(string(branchOut))
	}

	shortHEAD := ""
	if shaOut, shaErr := r.Run(ctx, "git", "-C", root, "rev-parse", "--short=7", "HEAD"); shaErr == nil {
		shortHEAD = strings.TrimSpace(string(shaOut))
	}

	windowLabel := branch
	if windowLabel == "" {
		base := filepath.Base(root)
		if shortHEAD != "" {
			windowLabel = fmt.Sprintf("wt:%s:%s", base, shortHEAD)
		} else {
			windowLabel = fmt.Sprintf("wt:%s", base)
		}
	}

	return WorktreeInfo{
		Root:             root,
		GitDir:           gitDir,
		CommonDir:        commonDir,
		ProjectName:      projectName,
		Branch:           branch,
		ShortHEAD:        shortHEAD,
		WindowLabel:      windowLabel,
		IsLinkedWorktree: isLinked,
	}, nil
}

// CandidateSessionLabels returns deterministic Rex session labels in preference order:
// bare project name first, then parent-qualified, then CommonDir-hash-qualified on collision.
func (w WorktreeInfo) CandidateSessionLabels() []string {
	primary := strings.TrimSpace(w.ProjectName)
	if primary == "" {
		primary = "repo"
	}
	labels := []string{primary}
	if strings.TrimSpace(w.CommonDir) == "" {
		return labels
	}

	canonicalCommon := canonicalPath(w.CommonDir)
	repoDir := canonicalCommon
	if filepath.Base(repoDir) == ".git" {
		repoDir = filepath.Dir(repoDir)
	}
	parent := filepath.Base(filepath.Dir(repoDir))
	qualified := primary
	if parent != "" && parent != "." && parent != string(filepath.Separator) {
		qualified = parent + "/" + primary
		if qualified != primary {
			labels = append(labels, qualified)
		}
	}

	sum := sha256.Sum256([]byte(canonicalCommon))
	hashed := qualified + "#" + hex.EncodeToString(sum[:3])
	if hashed != qualified && hashed != primary {
		labels = append(labels, hashed)
	}
	return labels
}

// ResolveCommonDir resolves the canonical Git common directory for cwd.
func ResolveCommonDir(ctx context.Context, r Runner, cwd string) (string, error) {
	if strings.TrimSpace(cwd) == "" {
		return "", errors.New("empty cwd")
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", fmt.Errorf("resolve absolute cwd %q: %w", cwd, err)
	}
	absCwd = canonicalPath(absCwd)
	out, err := r.Run(ctx, "git", "-C", absCwd, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("git rev-parse --git-common-dir in %s: %w", absCwd, err)
	}
	lines := splitNonEmptyLines(string(out))
	if len(lines) == 0 {
		return "", fmt.Errorf("git rev-parse --git-common-dir in %s returned empty output", absCwd)
	}
	return resolveGitPath(absCwd, lines[0]), nil
}

// checkout is one entry of `git worktree list`: the main checkout or a linked worktree.
type checkout struct {
	root   string
	branch string // empty on a detached HEAD
}

func (c checkout) ownsLabel(label string) bool {
	if c.branch != "" {
		return label == c.branch
	}
	prefix := "wt:" + filepath.Base(c.root)
	return label == prefix || strings.HasPrefix(label, prefix+":")
}

func listCheckouts(ctx context.Context, r Runner, root string) ([]checkout, error) {
	out, err := r.Run(ctx, "git", "-C", root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list in %s: %w", root, err)
	}
	var checkouts []checkout
	for _, line := range splitNonEmptyLines(string(out)) {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			checkouts = append(checkouts, checkout{root: canonicalPath(path)})
		} else if ref, ok := strings.CutPrefix(line, "branch "); ok && len(checkouts) > 0 {
			checkouts[len(checkouts)-1].branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	return checkouts, nil
}

// checkoutContaining returns the root of the innermost checkout holding path, or "". Worktrees can
// nest inside one another, so the first containing root is not necessarily the owner.
func checkoutContaining(checkouts []checkout, path string) string {
	owner := ""
	for _, c := range checkouts {
		if len(c.root) > len(owner) && pathWithinRoot(path, c.root) {
			owner = c.root
		}
	}
	return owner
}

func resolveGitPath(baseDir, raw string) string {
	p := strings.TrimSpace(raw)
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, p)
	}
	return canonicalPath(p)
}

func canonicalPath(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func deriveProjectName(commonDir, fallbackRoot string) string {
	base := filepath.Base(commonDir)
	if base == ".git" {
		parent := filepath.Base(filepath.Dir(commonDir))
		if parent != "" && parent != "." && parent != string(filepath.Separator) {
			return parent
		}
	}
	trimmed := strings.TrimSuffix(base, ".git")
	if trimmed != "" && trimmed != "." {
		return trimmed
	}
	return filepath.Base(fallbackRoot)
}

func splitNonEmptyLines(raw string) []string {
	rawLines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}
