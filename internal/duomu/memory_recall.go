package duomu

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// AutoRecallHit describes one memory file injected or recalled for a delivery turn.
type AutoRecallHit struct {
	Path    string `json:"path"`
	Title   string `json:"title,omitempty"`
	Kind    string `json:"kind"` // "direct" | "same_project" | "cross_project" | "memory"
	Project string `json:"project,omitempty"`
	Snippet string `json:"snippet,omitempty"`
	Size    int64  `json:"size,omitempty"`
}

// AutoRecallMeta records the memory auto-recall outcome attached to a delivery
// turn and its resulting assistant reply.
type AutoRecallMeta struct {
	Project   string          `json:"project,omitempty"`
	Scope     string          `json:"scope,omitempty"`
	Strict    bool            `json:"strict,omitempty"`
	Mode      string          `json:"mode"` // "direct" | "fts" | "direct+fts"
	CiteLabel string          `json:"cite_label,omitempty"`
	Hits      []AutoRecallHit `json:"hits,omitempty"`
	Excerpt   string          `json:"excerpt,omitempty"`
	Bytes     int             `json:"bytes,omitempty"`
	At        time.Time       `json:"at,omitzero"`
}

func cloneAutoRecallMeta(m *AutoRecallMeta) *AutoRecallMeta {
	if m == nil {
		return nil
	}
	cp := *m
	if len(m.Hits) > 0 {
		cp.Hits = append([]AutoRecallHit(nil), m.Hits...)
	}
	return &cp
}

// BuildAutoRecallBlock performs two-stage automatic memory recall:
//
//  1. Direct note injection: if memory/notes/<project>.md exists and is
//     <= directNoteMaxBytes (2048 B), inject it directly (capped at
//     autoRecallBudgetBytes = 1536 B).
//  2. FTS5 keyword recall: if remaining budget permits and query has keywords,
//     search indexed notes and archived tasks using whole-word verification. When
//     strict project isolation is active, cross-project and non-project memory
//     files are excluded. When 0 hits match and no direct note applies, returns
//     ("", nil) without any fallback dump.
func (sp *Super) BuildAutoRecallBlock(scope, project, query string) (string, *AutoRecallMeta) {
	if sp == nil {
		return "", nil
	}
	resolved := sp.ResolveProjectScopeConfig(scope, project)
	return sp.buildAutoRecallBlockResolved(resolved, query, false)
}

func (sp *Super) buildAutoRecallBlockResolved(resolved ResolvedProjectScopeConfig, query string, conflicted bool) (string, *AutoRecallMeta) {
	if sp == nil || conflicted || (resolved.StrictProjectScope && resolved.Project == "") {
		return "", nil
	}
	recent := sp.recentRecallPaths(resolved)
	effProject := resolved.Project
	strict := resolved.StrictProjectScope

	var sections []string
	var hits []AutoRecallHit
	totalSectionBytes := 0
	directRel := ""
	hasDirect := false
	hasFTS := false

	appendSection := func(header, rawBody string) (string, bool) {
		sepLen := 0
		if len(sections) > 0 {
			sepLen = 2 // "\n\n"
		}
		// Reserve 1 byte for the final trailing "\n" of the whole serialized block.
		avail := autoRecallBudgetBytes - (totalSectionBytes + sepLen + len(header) + 1)
		if avail < 32 {
			return "", false
		}
		body := strings.TrimSpace(rawBody)
		if body == "" {
			return "", false
		}
		if len(body) > avail {
			if avail <= 3 {
				return "", false
			}
			body = strings.TrimSpace(truncateUTF8Bytes(body, avail-3)) + "…"
		}
		sec := header + body
		if totalSectionBytes+sepLen+len(sec)+1 > autoRecallBudgetBytes {
			return "", false
		}
		sections = append(sections, sec)
		totalSectionBytes += sepLen + len(sec)
		return body, true
	}

	// Stage 1: direct injection for small project notes (<= 2048 B),
	// capped so the final serialized recall block never exceeds autoRecallBudgetBytes (1536 B).
	if effProject != "" {
		if rel, ok := projectNoteRelPath(effProject); ok && rel != "notes/index.md" && !recent[rel] {
			if body, size, ok := sp.readDirectProjectNote(rel); ok {
				directRel = rel
				header := fmt.Sprintf("[项目小档案 · memory/%s]\n", rel)
				if usedBody, added := appendSection(header, body); added {
					hasDirect = true
					hits = append(hits, AutoRecallHit{
						Path:    rel,
						Title:   effProject,
						Kind:    "direct",
						Project: effProject,
						Snippet: clip(oneLine(usedBody), 140),
						Size:    size,
					})
				}
			}
		}
	}

	// Stage 2: FTS5 keyword recall with whole-word filter & strict isolation.
	remainingForNext := func() int {
		sepLen := 0
		if len(sections) > 0 {
			sepLen = 2
		}
		return autoRecallBudgetBytes - (totalSectionBytes + sepLen + 1)
	}
	keywords := extractRecallKeywords(query)
	keywords.recent = recent
	if rem := remainingForNext(); rem >= 96 && len(keywords.terms) > 0 && sp.db != nil {
		sp.syncMemorySearchDocs()
		ftsHits := sp.recallMemoryByKeywords(keywords, effProject, strict, directRel, rem)
		for _, fh := range ftsHits {
			if len(hits) >= recallHitLimit {
				break
			}
			header := fmt.Sprintf("[记忆召回 · memory/%s]\n", fh.Path)
			usedBody, added := appendSection(header, fh.Snippet)
			if !added {
				break
			}
			hasFTS = true
			fh.Snippet = clip(oneLine(usedBody), 140)
			hits = append(hits, fh)
			if remainingForNext() < 96 {
				break
			}
		}
	}

	if len(hits) == 0 {
		return "", nil
	}

	out := strings.Join(sections, "\n\n") + "\n"
	mode := "fts"
	switch {
	case hasDirect && hasFTS:
		mode = "direct+fts"
	case hasDirect:
		mode = "direct"
	}
	citeLabel := buildAutoRecallCiteLabel(effProject, mode, len(hits))
	meta := &AutoRecallMeta{
		Project:   effProject,
		Scope:     resolved.Key,
		Strict:    strict,
		Mode:      mode,
		CiteLabel: citeLabel,
		Hits:      hits,
		Excerpt:   hits[0].Snippet,
		Bytes:     len(out),
		At:        sp.now(),
	}
	return out, meta
}

func buildAutoRecallCiteLabel(project, mode string, count int) string {
	switch mode {
	case "direct":
		if project != "" {
			return fmt.Sprintf("小档案 · %s", project)
		}
		return "小档案直注"
	case "direct+fts":
		if project != "" {
			return fmt.Sprintf("记忆 · %s (+%d)", project, max(1, count-1))
		}
		return fmt.Sprintf("记忆 · %d 条", count)
	default:
		if project != "" && count == 1 {
			return fmt.Sprintf("记忆 · %s", project)
		}
		return fmt.Sprintf("记忆召回 · %d 条", count)
	}
}

func (sp *Super) readDirectProjectNote(rel string) (string, int64, bool) {
	root, err := os.OpenRoot(sp.memDir())
	if err != nil {
		return "", 0, false
	}
	defer root.Close()
	fi, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > directNoteMaxBytes {
		return "", 0, false
	}
	f, err := root.Open(rel)
	if err != nil {
		return "", 0, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, directNoteMaxBytes+1))
	if err != nil || len(b) == 0 || len(b) > directNoteMaxBytes {
		return "", 0, false
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
	if text == "" {
		return "", 0, false
	}
	return text, fi.Size(), true
}

func recallMetaCompatibleWithReply(m *AutoRecallMeta, replyTopic, replyProject string, requireExact bool) bool {
	if m == nil {
		return false
	}
	normTopic := strings.ToLower(cleanTopic(replyTopic))
	normProj := strings.ToLower(normalizeProjectName(replyProject))
	if wantTopic, isTopic := strings.CutPrefix(m.Scope, "topic:"); isTopic {
		if requireExact {
			if normTopic == "" || normTopic != wantTopic {
				return false
			}
		} else if normTopic != "" && normTopic != wantTopic {
			return false
		}
	}
	if m.Project != "" {
		wantProj := strings.ToLower(m.Project)
		if requireExact {
			if normProj == "" || normProj != wantProj {
				return false
			}
		} else if normProj != "" && normProj != wantProj {
			return false
		}
	} else if requireExact && m.Scope == "" && (normTopic != "" || normProj != "") {
		return false
	}
	return true
}

// triggerDeliveryScope captures one trigger's authoritative routing scope for
// Router batch partitioning and prompt injection.
type triggerDeliveryScope struct {
	scopeKey  string
	project   string
	strict    bool
	hasConfig bool
	conflict  bool
	resolved  ResolvedProjectScopeConfig
}

func (sp *Super) triggerCwdLocked(t *Trigger) string {
	if sp == nil || t == nil {
		return ""
	}
	for _, id := range []string{t.Ref, t.From} {
		if id == "" {
			continue
		}
		if e, _ := sp.entryLocked(id); e != nil {
			if strings.TrimSpace(e.Cwd) != "" {
				return e.Cwd
			}
			if e.Re != nil && e.Re.Entry != "" {
				if parent, _ := sp.entryLocked(e.Re.Entry); parent != nil && strings.TrimSpace(parent.Cwd) != "" {
					return parent.Cwd
				}
			}
		}
		if w := sp.st.Workers[id]; w != nil && strings.TrimSpace(w.Cwd) != "" {
			return w.Cwd
		}
	}
	return ""
}

func (sp *Super) triggerEffectiveScopeLocked(t *Trigger, topics map[string]string) triggerDeliveryScope {
	if sp == nil || t == nil {
		return triggerDeliveryScope{}
	}
	var topic string
	if topics != nil {
		topic = cleanTopic(topics[t.ID])
	}
	if topic == "" {
		topic = cleanTopic(sp.triggerTopicLocked(t))
	}
	cwd := sp.triggerCwdLocked(t)
	resolver := sp.snapshotSearchProjectResolverLocked()
	cwdProj := projectNameFromCwd(cwd)
	topicProj := resolver.forTopic(topic)

	if topic != "" {
		scopeKey := "topic:" + strings.ToLower(topic)
		// If Cwd and topic attribution explicitly conflict, keep only this
		// topic's own policy (never inherit either candidate project's
		// directives, strict flag, or small profile).
		if cwdProj != "" && topicProj != "" && !strings.EqualFold(cwdProj, topicProj) {
			res := ResolvedProjectScopeConfig{
				Key:  scopeKey,
				Kind: "topic",
				Name: topic,
			}
			if tc := sp.projectScopes[scopeKey]; tc != nil {
				res.HasOwnConfig = true
				res.Cwd = tc.Cwd
				if strings.TrimSpace(tc.Instructions) != "" {
					res.Instructions = tc.Instructions
					res.InstructionsSource = "topic"
				}
				if tc.StrictProjectScope != nil {
					res.StrictProjectScope = *tc.StrictProjectScope
					res.StrictSource = "topic"
				}
			}
			return triggerDeliveryScope{
				scopeKey:  scopeKey,
				strict:    res.StrictProjectScope,
				hasConfig: res.HasOwnConfig || strings.TrimSpace(res.Instructions) != "" || res.StrictProjectScope,
				conflict:  true,
				resolved:  res,
			}
		}
		effProj := ""
		if cwdProj != "" {
			effProj = cwdProj
		} else {
			effProj = topicProj
		}
		res := sp.resolveProjectScopeConfigLocked(scopeKey, effProj)
		return triggerDeliveryScope{
			scopeKey:  scopeKey,
			project:   res.Project,
			strict:    res.StrictProjectScope,
			hasConfig: res.HasOwnConfig || strings.TrimSpace(res.Instructions) != "" || res.StrictProjectScope,
			resolved:  res,
		}
	}
	if cwdProj != "" {
		scopeKey := "project:" + strings.ToLower(cwdProj)
		res := sp.resolveProjectScopeConfigLocked(scopeKey, cwdProj)
		return triggerDeliveryScope{
			scopeKey:  scopeKey,
			project:   res.Project,
			strict:    res.StrictProjectScope,
			hasConfig: res.HasOwnConfig || strings.TrimSpace(res.Instructions) != "" || res.StrictProjectScope,
			resolved:  res,
		}
	}
	return triggerDeliveryScope{}
}

func routerScopesCompatible(a, b triggerDeliveryScope) bool {
	if a.conflict || b.conflict {
		return a.conflict && b.conflict && a.scopeKey != "" && a.scopeKey == b.scopeKey && a.strict == b.strict
	}
	if a.strict || b.strict {
		return a.strict == b.strict && a.project != "" && strings.EqualFold(a.project, b.project) && a.scopeKey == b.scopeKey
	}
	if a.project == "" && b.project == "" && !a.hasConfig && !b.hasConfig {
		return true
	}
	return strings.EqualFold(a.project, b.project) && a.scopeKey == b.scopeKey
}

// deliveryResolvedScopeContext resolves the authoritative scope for a Router
// delivery batch without re-inferring conflicted project bindings during
// rendering. Mixed incompatible triggers fail closed to an empty context.
func (sp *Super) deliveryResolvedScopeContext(list []*Trigger, topics map[string]string) (resolved ResolvedProjectScopeConfig, queryText string, conflicted bool, ok bool) {
	if sp == nil || len(list) == 0 {
		return ResolvedProjectScopeConfig{}, "", false, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()

	var queryParts []string
	var chosen triggerDeliveryScope
	hasChosen := false
	batchConflict := false

	for _, t := range list {
		if t == nil {
			continue
		}
		if txt := sp.recallChatTextLocked(t); txt != "" {
			queryParts = append(queryParts, txt)
		}
		cur := sp.triggerEffectiveScopeLocked(t, topics)
		if !hasChosen {
			chosen = cur
			hasChosen = true
			continue
		}
		if !routerScopesCompatible(chosen, cur) {
			batchConflict = true
		}
	}
	queryText = strings.Join(queryParts, "\n")
	if batchConflict || !hasChosen {
		return ResolvedProjectScopeConfig{}, "", true, false
	}
	return chosen.resolved, queryText, chosen.conflict, true
}

// deliveryScopeContext resolves the authoritative (scope, project, queryText)
// for a Router delivery batch.
func (sp *Super) deliveryScopeContext(list []*Trigger, topics map[string]string) (scope, project, queryText string) {
	resolved, q, conflicted, ok := sp.deliveryResolvedScopeContext(list, topics)
	if !ok || conflicted {
		return "", "", ""
	}
	return resolved.Key, resolved.Project, q
}
