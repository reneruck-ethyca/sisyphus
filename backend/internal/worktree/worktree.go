package worktree

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/reneruck/sisyphus/internal/proc"
)

// ConflictError means a worktree can't be synced without a human (or hook).
type ConflictError struct{ Reason string } // "dirty" | "ahead" | "diverged" | "untracked-collision"

func (e *ConflictError) Error() string { return "worktree conflict: " + e.Reason }

// parseWorktreeList finds the worktree path for branch in `git worktree list --porcelain`.
func parseWorktreeList(porcelain, branch string) string {
	for _, block := range strings.Split(porcelain, "\n\n") {
		var path string
		for _, line := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				path = p
			}
			if line == "branch refs/heads/"+branch {
				return path
			}
		}
	}
	return ""
}

// ValidBranch rejects branch names (from GitHub, i.e. untrusted) that git
// wouldn't accept or that could be parsed as a flag by git/wtp.
func ValidBranch(ctx context.Context, name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	_, err := proc.Run(ctx, "", "git", "check-ref-format", "--branch", name)
	return err == nil
}

func Find(ctx context.Context, repoDir, branch string) (string, error) {
	out, err := proc.Run(ctx, repoDir, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	return parseWorktreeList(out, branch), nil
}

func BranchExists(ctx context.Context, repoDir, branch string) bool {
	_, err := proc.Run(ctx, repoDir, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func fetch(ctx context.Context, dir, branch string) error {
	_, err := proc.Run(ctx, dir, "git", "fetch", "--quiet", "origin",
		fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", branch, branch))
	return err
}

// Create checks the PR branch out via wtp, which also runs .wtp.yml hooks.
func Create(ctx context.Context, repoDir, branch string) (string, error) {
	if err := fetch(ctx, repoDir, branch); err != nil {
		return "", err
	}
	return add(ctx, repoDir, branch)
}

// CreateAt makes a new branch at commit and a worktree for it, via wtp.
func CreateAt(ctx context.Context, repoDir, branch, commit string) (string, error) {
	return add(ctx, repoDir, "-b", branch, commit)
}

// add runs `wtp add` and returns the new worktree's path.
func add(ctx context.Context, repoDir string, args ...string) (string, error) {
	out, err := proc.Run(ctx, repoDir, "wtp", append(append([]string{"add"}, args...), "--quiet")...)
	if err != nil {
		return "", err
	}
	// ponytail: --quiet prints the path, but hooks may print too; take the last line.
	lines := strings.Split(out, "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if path == "" {
		return "", fmt.Errorf("wtp add %s: no path printed", strings.Join(args, " "))
	}
	return path, nil
}

// Remove force-removes a worktree we created; wtp names worktrees after the branch.
func Remove(ctx context.Context, repoDir, branch string, deleteBranch bool) error {
	args := []string{"remove", "-f"}
	if deleteBranch {
		args = append(args, "--with-branch", "--force-branch")
	}
	_, err := proc.Run(ctx, repoDir, "wtp", append(args, branch)...)
	return err
}

func HeadSHA(ctx context.Context, dir string) (string, error) {
	return proc.Run(ctx, dir, "git", "rev-parse", "HEAD")
}

// Sync brings dir up to origin/branch and returns the new HEAD.
//   - behind: fast-forward (a collision with untracked files is a conflict)
//   - ahead (local unpushed commits): conflict, never recorded as synced
//   - diverged: hard-reset only if HEAD is still exactly where we last synced it
//     (a force-push with no local work); otherwise conflict.
func Sync(ctx context.Context, dir, branch, syncedSHA string) (string, error) {
	if err := fetch(ctx, dir, branch); err != nil {
		return "", err
	}
	// Untracked files don't count: wtp hooks copy untracked config into worktrees.
	status, err := proc.Run(ctx, dir, "git", "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", &ConflictError{Reason: "dirty"}
	}
	remote := "origin/" + branch
	head, err := HeadSHA(ctx, dir)
	if err != nil {
		return "", err
	}
	remoteSHA, err := proc.Run(ctx, dir, "git", "rev-parse", remote)
	if err != nil {
		return "", err
	}
	isAncestor := func(a, b string) bool {
		_, err := proc.Run(ctx, dir, "git", "merge-base", "--is-ancestor", a, b)
		return err == nil
	}
	switch {
	case head == remoteSHA:
		return head, nil
	case isAncestor(head, remoteSHA):
		if _, err := proc.Run(ctx, dir, "git", "merge", "--ff-only", "--quiet", remote); err != nil {
			return "", &ConflictError{Reason: "untracked-collision"}
		}
		return HeadSHA(ctx, dir)
	case isAncestor(remoteSHA, head):
		return "", &ConflictError{Reason: "ahead"}
	case syncedSHA != "" && head == syncedSHA:
		if _, err := proc.Run(ctx, dir, "git", "reset", "--hard", "--quiet", remote); err != nil {
			return "", err
		}
		return HeadSHA(ctx, dir)
	default:
		return "", &ConflictError{Reason: "diverged"}
	}
}

// CommonDir returns the absolute path of the clone's shared .git directory,
// which a worktree's .git file points into.
func CommonDir(ctx context.Context, dir string) (string, error) {
	return proc.Run(ctx, dir, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// Reset puts dir back at sha: drops tracked changes and commits made on top,
// and deletes untracked files, including untracked config a .wtp.yml hook copied
// in unless it's gitignored, but not those in keep (paths relative to dir).
// Ignored files (installed deps, …) stay.
func Reset(ctx context.Context, dir, sha string, keep ...string) error {
	if _, err := proc.Run(ctx, dir, "git", "reset", "--hard", "--quiet", sha); err != nil {
		return err
	}
	args := []string{"clean", "-ffd", "--quiet"}
	for _, f := range keep {
		args = append(args, "-e", "/"+globEscape.Replace(f))
	}
	_, err := proc.Run(ctx, dir, "git", args...)
	return err
}

var globEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// AddDetached checks commit out at dir as a detached worktree of repoDir, with
// plain git: no branch, and no wtp hooks.
func AddDetached(ctx context.Context, repoDir, dir, commit string) error {
	defer lock(repoDir)()
	_, err := proc.Run(ctx, repoDir, "git", "worktree", "add", "--detach", "--quiet", dir, commit)
	return err
}

// RemoveAt force-removes the worktree at dir.
func RemoveAt(ctx context.Context, repoDir, dir string) error {
	defer lock(repoDir)()
	_, err := proc.Run(ctx, repoDir, "git", "worktree", "remove", "--force", dir)
	return err
}

// Prune drops git's records of worktrees whose dir is gone.
func Prune(ctx context.Context, repoDir string) error {
	defer lock(repoDir)()
	_, err := proc.Run(ctx, repoDir, "git", "worktree", "prune")
	return err
}

var repoLocks sync.Map // repoDir -> *sync.Mutex

// lock serializes git worktree add/remove/prune per clone: each reads every
// worktree's admin dir and fails on one another call has half made or removed.
// ponytail: wtp add/remove (Create, CreateAt, Remove) aren't covered; they'd
// hold the lock through their hooks.
func lock(repoDir string) (unlock func()) {
	m, _ := repoLocks.LoadOrStore(repoDir, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

// List returns the paths of repoDir's worktrees.
func List(ctx context.Context, repoDir string) ([]string, error) {
	out, err := proc.Run(ctx, repoDir, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
