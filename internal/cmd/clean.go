package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ahmedelgabri/git-wt/internal/git"
	"github.com/ahmedelgabri/git-wt/internal/worktree"
)

func findRemovalCandidates(ctx context.Context, entries []worktree.Entry, filters removeFilters) ([]removalItem, error) {
	var base cleanupBase
	if filters.merged || filters.gone {
		var err error
		base, err = resolveCleanupBase(ctx)
		if err != nil {
			return nil, err
		}
	}
	defaultBranch := base.protectedBranch
	baseLabel := strings.TrimPrefix(base.ref, "refs/heads/")
	currentRoot, _ := currentWorktreeRoot()

	candidates := make([]removalItem, 0)
	seenPrune := make(map[string]bool)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reason, prune := pruneReason(entry)
		if prune {
			if filters.stale && !seenPrune[entry.Path] {
				seenPrune[entry.Path] = true
				candidates = append(candidates, removalItem{
					Action: removalActionPrune,
					Target: removalTarget{path: entry.Path, branch: entry.Branch, detached: entry.Detached},
					Reason: reason,
				})
			}
			continue
		}

		// Existing paths with broken metadata need repair, not automatic removal.
		if entry.Prunable {
			continue
		}
		if !filters.merged && !filters.gone {
			continue
		}
		if entry.Locked || entry.Detached || entry.Branch == "" {
			continue
		}
		if defaultBranch != "" && entry.Branch == defaultBranch {
			continue
		}
		if samePath(entry.Path, currentRoot) {
			continue
		}

		blocker, err := removalBlocker(ctx, entry.Path)
		if err != nil {
			return nil, err
		}
		if blocker != "" {
			continue
		}

		if filters.gone {
			gone, err := upstreamGone(entry.Path, entry.Branch)
			if err != nil {
				return nil, err
			}
			if gone && defaultBranch != "" && branchMergedIntoDefault(entry.Branch, base.ref) {
				candidates = append(candidates, removalItem{
					Action: removalActionRemove,
					Target: newRemovalTargetFromEntry(entry),
					Reason: "upstream is gone; fully merged into " + baseLabel,
				})
				continue
			}
		}

		if filters.merged && defaultBranch != "" && branchHasRemoteUpstream(entry.Branch) && branchMergedIntoDefault(entry.Branch, base.ref) {
			candidates = append(candidates, removalItem{
				Action: removalActionRemove,
				Target: newRemovalTargetFromEntry(entry),
				Reason: fmt.Sprintf("fully merged into %s", baseLabel),
			})
		}
	}

	slices.SortFunc(candidates, func(a, b removalItem) int {
		if a.Action != b.Action {
			if a.Action == removalActionRemove {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Target.path, b.Target.path)
	})
	return candidates, nil
}

func pruneReason(entry worktree.Entry) (string, bool) {
	if entry.Locked || entry.Detached || entry.Branch == "" {
		return "", false
	}
	if _, err := os.Stat(entry.Path); !os.IsNotExist(err) {
		return "", false
	}
	if entry.Prunable {
		reason := entry.PrunableReason
		if reason == "" {
			reason = "prunable metadata"
		}
		return reason, true
	}
	return "missing worktree path", true
}

func removalBlocker(ctx context.Context, path string) (string, error) {
	out, err := git.QueryInContext(ctx, path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if out != "" {
		return "contains local files or changes", nil
	}

	// Status trusts index flags that can hide local edits. Don't clear them in
	// the user's index, and don't block sparse paths that have no file to lose.
	files, err := git.QueryRawInContext(ctx, path, "ls-files", "-v", "-z")
	if err != nil {
		return "", err
	}
	for record := range strings.SplitSeq(files, "\x00") {
		flag, name, ok := strings.Cut(record, " ")
		if !ok || flag == "H" {
			continue
		}
		if flag == "S" || flag == "s" {
			if _, err := os.Lstat(filepath.Join(path, name)); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return "", err
			}
		}
		return fmt.Sprintf("has index flags that may hide changes to %q (ls-files -v: %s)", name, flag), nil
	}
	return "", nil
}

func upstreamGone(path, branch string) (bool, error) {
	out, err := git.QueryIn(path, "for-each-ref", "--format=%(upstream:track)", "refs/heads/"+branch)
	if err != nil {
		return false, err
	}
	return strings.Contains(out, "[gone]"), nil
}

func branchHasRemoteUpstream(branch string) bool {
	out, err := git.Query("for-each-ref", "--format=%(upstream)", "refs/heads/"+branch)
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(out), "refs/remotes/")
}

func branchMergedIntoDefault(branch, base string) bool {
	_, err := git.Query("merge-base", "--is-ancestor", "refs/heads/"+branch, base)
	return err == nil
}

func currentWorktreeRoot() (string, error) {
	root, err := git.QueryPath("rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return ra == rb
}
