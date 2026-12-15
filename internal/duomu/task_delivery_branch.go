package duomu

import (
	"context"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

type deliveryBranch struct {
	Name   string `json:"name"`
	SHA    string `json:"sha"`
	Title  string `json:"title"`
	Merged string `json:"merged,omitempty"` // verified target branch containing SHA
	push   deliveryPush
	target string
}

// Use the last verifiable push in the bound run. A later checkout change
// should not hide the branch the worker actually delivered.
func discoverDeliveryBranch(ctx context.Context, cwd string, pushes []deliveryPush) *deliveryBranch {
	if len(pushes) == 0 {
		return nil
	}
	common, err := deliveryGit(ctx, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil
	}
	for _, push := range slices.Backward(pushes) {
		if push.Branch == "" {
			continue
		}
		if push.Dir != cwd {
			other, err := deliveryGit(ctx, push.Dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil || other != common {
				continue
			}
		}
		if _, err := deliveryGit(ctx, push.Dir, "check-ref-format", "refs/heads/"+push.Branch); err != nil {
			continue
		}
		remote := deliveryBranchRemote(ctx, push)
		if remote == "" {
			continue
		}
		ref := push.Head
		if ref == "" {
			ref, err = deliveryGit(ctx, push.Dir, "rev-parse", "--verify", "refs/remotes/"+remote+"/"+push.Branch)
			if err != nil || !pushedDeliveryHead(ctx, push.Dir, push.Branch, ref, push.Repo, remote, []deliveryPush{push}) {
				continue
			}
		}
		commit, err := deliveryGit(ctx, push.Dir, "show", "-s", "--format=%H%x09%s", ref+"^{commit}", "--")
		if err != nil {
			continue
		}
		sha, title, ok := strings.Cut(commit, "\t")
		if !ok || !strings.HasPrefix(sha, ref) {
			continue
		}
		branch := &deliveryBranch{Name: push.Branch, SHA: sha, Title: clip(title, 200)}
		prefix := "refs/remotes/" + remote + "/"
		target, err := deliveryGit(ctx, push.Dir, "symbolic-ref", "--quiet", prefix+"HEAD")
		if err != nil || !strings.HasPrefix(target, prefix) {
			target = ""
			for _, name := range []string{"main", "master"} {
				if _, err := deliveryGit(ctx, push.Dir, "show-ref", "--verify", "--quiet", prefix+name); err == nil {
					target = prefix + name
					break
				}
			}
		}
		if target != "" && target != prefix+push.Branch {
			if _, err := deliveryGit(ctx, push.Dir, "merge-base", "--is-ancestor", sha, target); err == nil {
				branch.Merged = strings.TrimPrefix(target, prefix)
			}
		}
		branch.push, branch.target = push, target
		return branch
	}
	return nil
}

func deliveryBranchRemote(ctx context.Context, push deliveryPush) string {
	out, err := deliveryGit(ctx, push.Dir, "remote", "-v")
	if err != nil {
		return ""
	}
	destination := deliveryRemoteIdentity(push.Dir, push.Destination)
	for line := range strings.SplitSeq(out, "\n") {
		name, entry, ok := strings.Cut(line, "\t")
		remote, pushURL := strings.CutSuffix(entry, " (push)")
		if !ok || !pushURL {
			continue
		}
		if (push.Repo != "" && push.Repo == deliveryGitHubRepo(remote)) ||
			(destination != "" && destination == deliveryRemoteIdentity(push.Dir, remote)) {
			return name
		}
	}
	return ""
}

func deliveryRemoteIdentity(cwd, remote string) string {
	if remote == "" {
		return ""
	}
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil {
			return remote
		}
		if u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") {
			u.User = nil
			u.Host = strings.ToLower(u.Host)
			u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
			return u.String()
		}
		remote = u.Path
	}
	if host, path, ok := strings.Cut(remote, ":"); ok && !strings.Contains(host, "/") {
		if _, name, ok := strings.Cut(host, "@"); ok {
			host = name
		}
		return strings.ToLower(host) + ":" + strings.TrimSuffix(strings.TrimRight(path, "/"), ".git")
	}
	if !filepath.IsAbs(remote) {
		remote = filepath.Join(cwd, remote)
	}
	if resolved, err := filepath.EvalSymlinks(remote); err == nil {
		return resolved
	}
	return filepath.Clean(remote)
}
