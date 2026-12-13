package cmd

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/ahmedelgabri/git-wt/internal/git"
)

type remoteDeletion struct {
	url         string
	head        string
	overrideURL bool
}

func remoteDeletionDestinations(remote string) ([]remoteDeletion, error) {
	out, err := git.QueryRaw("remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return nil, err
	}
	urls := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	fetch, err := git.QueryRaw("remote", "get-url", remote)
	if err != nil {
		return nil, err
	}
	overrideURL := len(urls) != 1 || urls[0] != strings.TrimSuffix(fetch, "\n")
	var deletions []remoteDeletion
	seen := make(map[string]bool)
	for _, url := range urls {
		if !seen[url] {
			deletions = append(deletions, remoteDeletion{url: url, overrideURL: overrideURL})
			seen[url] = true
		}
	}
	return deletions, nil
}

// Check every push destination before local removal. Repeat URL discovery after
// hooks, since a hook may have changed the configuration checked by the plan.
func planRemoteDeletions(target removalTarget, branchHead string, force bool) ([]remoteDeletion, error) {
	deletions, err := remoteDeletionDestinations(target.remote)
	if err != nil {
		return nil, err
	}
	var problems []string
	for i := range deletions {
		deletion := &deletions[i]
		var args []string
		if deletion.overrideURL {
			args = []string{"-c", "remote." + target.remote + ".url=", "-c", "remote." + target.remote + ".url=" + deletion.url}
			resolved, err := git.QueryRaw(append(args, "remote", "get-url", target.remote)...)
			if err != nil {
				return nil, err
			}
			if strings.TrimSuffix(resolved, "\n") != deletion.url {
				return nil, fmt.Errorf("URL rewrites change the push destination during verification; use native Git to review and delete this remote branch")
			}
		}
		out, err := git.Query(append(args, "ls-remote", "--heads", target.remote, "refs/heads/"+target.remoteBranch)...)
		if err != nil {
			return nil, fmt.Errorf("check remote branch %s/%s at push destination %d: %w", target.remote, target.remoteBranch, i+1, err)
		}
		deletion.head, _, _ = strings.Cut(out, "\t")
		if deletion.head != "" && !force {
			if _, err := git.Query("merge-base", "--is-ancestor", deletion.head, branchHead); err != nil {
				problems = append(problems, fmt.Sprintf("remote branch %s/%s at push destination %d has commits not preserved by the selected local branch; fetch to review them", target.remote, target.remoteBranch, i+1))
			}
		}
	}
	if len(problems) > 0 {
		return nil, &unsafeRemovalError{problems: problems}
	}
	return deletions, nil
}

// A migrated repository's bare HEAD may still name the feature being removed.
// Check before hooks, then compare both refs again before deleting the branch.
func protectBareHead(branch string, apply bool) error {
	head, err := git.Query("symbolic-ref", "--quiet", "main-worktree/HEAD")
	if git.IsExitCode(err, 1) || err == nil && head != "refs/heads/"+branch {
		return nil
	}
	if err != nil {
		return err
	}
	common, err := git.QueryPath("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	bare, err := git.QueryIn(common, "rev-parse", "--is-bare-repository")
	if err != nil || bare != "true" {
		return err
	}
	base, err := resolveCleanupBase(context.Background())
	if err != nil {
		return fmt.Errorf("cannot move bare HEAD off %s: %w", branch, err)
	}
	next := "refs/heads/" + base.protectedBranch
	oid, err := git.Query("rev-parse", "--verify", next)
	if err != nil || next == head {
		return fmt.Errorf("cannot remove %s: bare HEAD needs a different local branch; set wt.cleanupBase to a retained local branch", branch)
	}
	if !apply {
		return nil
	}
	input := fmt.Sprintf("option no-deref\nsymref-update HEAD %s ref %s\nverify %s %s\n", next, head, next, oid)
	if err := git.RunInWithInput(common, strings.NewReader(input), "update-ref", "--stdin"); err != nil {
		return fmt.Errorf("move bare HEAD to %s: %w", next, err)
	}
	return nil
}

func deleteLocalBranch(branch, expectedHead string) error {
	if err := protectBareHead(branch, true); err != nil {
		return err
	}
	if out, err := git.RunWithOutput("update-ref", "-d", "refs/heads/"+branch, expectedHead); err != nil {
		return fmt.Errorf("delete local branch %s: %s: %w", branch, out, err)
	}
	// Like git branch -D, remove repository-local branch settings. Inherited
	// settings remain the user's defaults. A failed ref deletion never gets here.
	_, err := git.Query("config", "--local", "--get-regexp", `^branch\.`+regexp.QuoteMeta(branch)+`\.`)
	if git.IsExitCode(err, 1) {
		return nil
	}
	if err == nil {
		_, err = git.RunWithOutput("config", "--local", "--remove-section", "branch."+branch)
	}
	if err != nil {
		return fmt.Errorf("local branch %s deleted, but configuration cleanup failed: %w", branch, err)
	}
	return nil
}
