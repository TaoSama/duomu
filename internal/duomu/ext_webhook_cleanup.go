package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

type githubWebhookState struct {
	Epoch    uint64                           `json:"epoch"`
	Revoked  bool                             `json:"revoked"`
	Repos    []string                         `json:"repos,omitempty"`
	Failures []extproto.WebhookCleanupFailure `json:"failures,omitempty"`
}

func canonicalGitHubHookRepos(repos []string) []string {
	var out []string
	for _, repo := range repos {
		_, name, _ := strings.Cut(repo, "/")
		if githubHookRepo.MatchString(repo) && name != "." && name != ".." {
			out = append(out, strings.ToLower(repo))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (h *extHost) loadGitHubWebhook() {
	if err := h.loadGitHubWebhookWithMode(false); err != nil {
		log.Printf("ext github: read managed webhook state: %v", err)
	}
}

func (h *extHost) loadGitHubWebhookWithMode(strictDecode bool) error {
	var next githubWebhookState
	unreadable := false
	raw, err := h.store.readKV(managedStateKey)
	if err != nil {
		next.Revoked = true
		h.mu.Lock()
		h.githubWebhook = next
		h.githubWebhookUnreadable = false
		h.mu.Unlock()
		return fmt.Errorf("read kv %q: %w", managedStateKey, err)
	}
	if raw != "" {
		if decErr := json.Unmarshal([]byte(raw), &next); decErr != nil {
			log.Printf("ext github: unreadable kv %q (preserving on disk): %v", managedStateKey, decErr)
			if strictDecode {
				return fmt.Errorf("decode kv %q: %w", managedStateKey, decErr)
			}
			next.Revoked = true
			unreadable = true
		}
	}
	h.mu.Lock()
	h.githubWebhook = next
	h.githubWebhookUnreadable = unreadable
	h.mu.Unlock()
	return nil
}

func (h *extHost) saveGitHubWebhookLocked(state githubWebhookState) error {
	if h.githubWebhookUnreadable {
		return fmt.Errorf("refusing to overwrite unreadable kv %q", managedStateKey)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := h.store.writeKV(managedStateKey, string(raw)); err != nil {
		return err
	}
	h.githubWebhook = state
	return nil
}

func (h *extHost) rememberGitHubWebhookReposLocked(repos []string) error {
	if repos == nil {
		return nil
	}
	state := h.githubWebhook
	state.Repos = canonicalGitHubHookRepos(repos)
	if slices.Equal(state.Repos, h.githubWebhook.Repos) {
		return nil
	}
	return h.saveGitHubWebhookLocked(state)
}

func cleanupFailure(repo, reason string) extproto.WebhookCleanupFailure {
	return extproto.WebhookCleanupFailure{
		Repo: repo, Reason: reason,
		ListCommand:   fmt.Sprintf("gh api 'repos/%s/hooks?per_page=100' --paginate --jq '.[] | [.id, .config.url] | @tsv'", repo),
		DeleteCommand: fmt.Sprintf("gh api --method DELETE 'repos/%s/hooks/<ID>'", repo),
	}
}

// deactivateGitHubWebhookLocked revokes the signing epoch before external I/O.
// cfgMu stays held so that a concurrent enable cannot issue a replacement key.
func (h *extHost) deactivateGitHubWebhookLocked(before ExtSetting, run *extRun) {
	state := h.githubWebhook
	if !state.Revoked {
		state.Epoch++
	}
	state.Revoked = true
	repos := state.Repos
	if repos == nil {
		configured, _ := before.Config["repos"].(string)
		repos = canonicalGitHubHookRepos(strings.FieldsFunc(configured, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }))
	}
	state.Failures = nil
	for _, repo := range repos {
		state.Failures = append(state.Failures, cleanupFailure(repo, "未能确认 GitHub 已删除 webhook"))
	}
	if err := h.saveGitHubWebhookLocked(state); err != nil {
		h.githubWebhook = state
		log.Printf("ext github: revoke webhook: %v", err)
	}
	h.mu.Unlock()
	var result extproto.WebhookCleanupResult
	var err error
	if run != nil {
		ctx, cancel := context.WithTimeout(context.Background(), extCallWait)
		err = run.call(ctx, extproto.MWebhookCleanup, run.contribution(), &result)
		cancel()
	}
	h.mu.Lock()
	if run == nil || err != nil {
		return
	}
	state.Failures, state.Repos = nil, nil
	for _, failed := range result.Failures {
		if repo := canonicalGitHubHookRepos([]string{failed.Repo}); len(repo) == 1 {
			state.Repos = append(state.Repos, repo[0])
			state.Failures = append(state.Failures, cleanupFailure(repo[0], clip(failed.Reason, 240)))
		}
	}
	if err := h.saveGitHubWebhookLocked(state); err != nil {
		log.Printf("ext github: save webhook cleanup results: %v", err)
	}
}

func (h *extHost) gitHubWebhookFailures(id string) []extproto.WebhookCleanupFailure {
	if id != "" && id != managedGitHubID {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.githubWebhook.Failures)
}
