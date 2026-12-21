package duomu

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestSessionPRRefreshSharesDetailQuota(t *testing.T) {
	const (
		activeCount = 4
		totalCount  = 8
		running     = `{"check_runs":[{"status":"in_progress"}]}`
		failed      = `{"check_runs":[{"status":"completed","conclusion":"failure"}]}`
		passed      = `{"check_runs":[{"status":"completed","conclusion":"success"}]}`
	)
	key := sessionPRKey{"example/fork", "project/repo", "feat/refresh"}
	prNumbers := []int{1, 2, 3, 4, 5, 6, 7, 8}
	cacheResponses := func(s *Server, numbers []int, activeChecks, terminalChecks string, additions int) {
		until := time.Now().Add(time.Minute)
		entries := make(map[string]deliveryGitHubEntry)
		put := func(endpoint, response string) {
			entries["repos/project/repo/"+endpoint] = deliveryGitHubEntry{[]byte(response), until}
		}
		found := make([]json.RawMessage, 0, len(numbers))
		for _, number := range numbers {
			sha := fmt.Sprintf("sha%d", number)
			state, checks := "open", activeChecks
			if number > activeCount {
				state, checks = "closed", terminalChecks
			}
			found = append(found, json.RawMessage(fmt.Sprintf(
				`{"number":%d,"html_url":"https://github.com/project/repo/pull/%d","state":%q,"head":{"sha":%q,"ref":"feat/refresh","repo":{"full_name":"example/fork"}}}`,
				number, number, state, sha,
			)))
			put(fmt.Sprintf("pulls/%d", number), fmt.Sprintf(`{"additions":%d,"head":{"sha":%q}}`, additions, sha))
			put("commits/"+sha+"/check-runs\x00-f\x00per_page=100", checks)
			put("commits/"+sha+"/status", `{"statuses":[]}`)
		}
		list, err := json.Marshal(found)
		if err != nil {
			t.Fatal(err)
		}
		put("pulls\x00-f\x00head=example:feat/refresh\x00-f\x00state=all\x00-f\x00per_page=10", string(list))
		s.deliveryGitHubCache.entries = entries
		s.deliveryGitHubCache.retryAt = until // Keep misses, including the failed list, offline.
	}

	s := &Server{}
	cacheResponses(s, prNumbers[:activeCount], running, passed, 1)
	s.refreshSessionPRs(key)
	active := s.sessionGit.pulls[key].pulls
	if len(active) != activeCount {
		t.Fatalf("seeded %d active PRs, want %d", len(active), activeCount)
	}
	for _, pr := range active {
		if !pr.ciComplete || pr.CI == nil || pr.CI.State != "running" {
			t.Fatalf("active PR #%d did not start with a complete running snapshot: %+v", pr.Number, pr.CI)
		}
	}

	terminal := &Server{}
	cacheResponses(terminal, prNumbers[activeCount:], running, passed, 1)
	terminal.refreshSessionPRs(key)
	terminal.deliveryGitHubCache.entries = nil
	terminal.refreshSessionPRs(key)
	stale := terminal.sessionGit.pulls[key].pulls
	if len(stale) != totalCount-activeCount {
		t.Fatalf("seeded %d terminal PRs, want %d", len(stale), totalCount-activeCount)
	}
	for _, pr := range stale {
		if pr.ciComplete || pr.CI == nil || pr.CI.State != "ok" || !pr.CI.Stale {
			t.Fatalf("terminal PR #%d did not retain stale CI after the list failure: %+v", pr.Number, pr.CI)
		}
	}
	s.sessionGit.pulls[key] = sessionPREntry{pulls: append(active, stale...)}

	retried := make(map[int]bool)
	for round := 1; round <= 8; round++ {
		additions := round + 1
		cacheResponses(s, prNumbers, failed, "{", additions)
		s.refreshSessionPRs(key)
		pulls := s.sessionGit.pulls[key].pulls
		if len(pulls) != totalCount {
			t.Fatalf("round %d: got %d PRs, want %d", round, len(pulls), totalCount)
		}
		var activeFailed, terminalRetried int
		for _, pr := range pulls[:activeCount] {
			if pr.ciComplete && pr.CI != nil && pr.CI.State == "fail" && !pr.CI.Stale {
				activeFailed++
			}
		}
		for _, pr := range pulls[activeCount:] {
			if pr.ciComplete || pr.CI == nil || !pr.CI.Stale {
				t.Fatalf("round %d: terminal PR #%d unexpectedly recovered: %+v", round, pr.Number, pr.CI)
			}
			if pr.Additions == additions {
				terminalRetried++
				retried[pr.Number] = true
			}
		}
		t.Logf("round %d: %d/%d active PRs show failed CI, %d terminal PRs retried", round, activeFailed, activeCount, terminalRetried)
		wantFailed := activeCount
		if round == 1 {
			wantFailed = sessionPRDetailLimit - 1
		}
		if activeFailed != wantFailed || terminalRetried != 1 {
			t.Errorf("round %d: failed active/retried terminal = %d/%d, want %d/1", round, activeFailed, terminalRetried, wantFailed)
		}
	}
	if len(retried) != totalCount-activeCount {
		t.Errorf("retried %d distinct terminal PRs, want %d", len(retried), totalCount-activeCount)
	}

	// When only one active PR needs a slot, stale terminal PRs can fill the rest.
	const overflowAdditions = 10
	cacheResponses(s, prNumbers[activeCount-1:], running, "{", overflowAdditions)
	s.refreshSessionPRs(key)
	var enrichedActive, enrichedTerminal int
	for _, pr := range s.sessionGit.pulls[key].pulls {
		if pr.Additions != overflowAdditions {
			continue
		}
		if pr.Number <= activeCount {
			enrichedActive++
		} else {
			enrichedTerminal++
		}
	}
	if enrichedActive != 1 || enrichedTerminal != sessionPRDetailLimit-1 {
		t.Errorf("spare capacity: enriched active/terminal = %d/%d, want 1/%d", enrichedActive, enrichedTerminal, sessionPRDetailLimit-1)
	}
}
