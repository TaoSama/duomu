package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Batch B5 Feishu doc/minutes items extraction and batch tagging constants.
const (
	kbItemsBatchSize                = 40
	kbItemsMaxCallsPerTick          = 3
	kbItemsModelTimeout             = 3 * time.Minute
	kbItemsMaxTokens                = 6000
	kbItemsRetryBase                = 10 * time.Minute
	kbItemsRetryMax                 = 6 * time.Hour
	kbItemsTagInterval              = 1 * time.Minute
	kbItemsTitleResolveInterval     = 1 * time.Minute
	kbItemsTitleResolveBatch        = 20
	kbItemsTitleResolveWorkers      = 3
	kbItemsTitleResolveBatchTimeout = 30 * time.Second
	kbItemsTitleRetryBase           = 5 * time.Minute
	kbItemsTitleRetryMax            = 24 * time.Hour
	kbLastItemTagKey                = "kb_last_item_tag_at"
	kbLastItemTitleResolveKey       = "kb_last_item_title_resolve_at"
	kbItemTitleRetryKey             = "kb_item_title_retry"
	kbItemBackfillPending           = -1
	kbItemNoTag                     = -2
	kbLinkItem                      = "item"
)

var (
	kbMarkdownURLRe = regexp.MustCompile(`\[([^\]]{1,200})\]\((https?://[^\s)]+)\)`)
	kbPlainURLRe    = regexp.MustCompile(`https?://[^\s<>()\[\]"'，。；、）】]+`)
)

type kbFeishuKindSpec struct {
	itemKind string // docs | meetings
	label    string
}

var kbFeishuItemKinds = map[string]kbFeishuKindSpec{
	"minutes":   {itemKind: "meetings", label: "飞书妙记"},
	"docx":      {itemKind: "docs", label: "飞书文档"},
	"doc":       {itemKind: "docs", label: "飞书文档"},
	"docs":      {itemKind: "docs", label: "飞书文档"},
	"wiki":      {itemKind: "docs", label: "知识库"},
	"sheets":    {itemKind: "docs", label: "电子表格"},
	"sheet":     {itemKind: "docs", label: "电子表格"},
	"base":      {itemKind: "docs", label: "多维表格"},
	"bitable":   {itemKind: "docs", label: "多维表格"},
	"mindnote":  {itemKind: "docs", label: "思维笔记"},
	"mindnotes": {itemKind: "docs", label: "思维笔记"},
	"slides":    {itemKind: "docs", label: "幻灯片"},
	"board":     {itemKind: "docs", label: "画板"},
	"file":      {itemKind: "docs", label: "云文件"},
	"pages":     {itemKind: "docs", label: "飞书页面"},
}

// kbClassifyFeishuItemURL validates and canonicalizes a Feishu/Lark document or
// minutes URL, returning its canonical URL (query/fragment stripped), item kind
// ("docs" or "meetings"), and a fallback title when no link text is available.
func kbClassifyFeishuItemURL(raw string) (canonicalURL, itemKind, fallbackTitle string, ok bool) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimRight(raw, ".,;:!?）)】》」』\"'")
	if len(raw) == 0 || len(raw) > maxLarkURL || strings.ContainsAny(raw, "\\\x00\r\n") {
		return "", "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Host == "" || u.Opaque != "" {
		return "", "", "", false
	}
	host := strings.ToLower(u.Hostname())
	if !larkHostAllowed(host) || strings.Contains(host, "..") {
		return "", "", "", false
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	// Allow optional leading "space" segment (e.g. /space/docx/<token>).
	if len(parts) >= 3 && strings.EqualFold(parts[0], "space") {
		parts = parts[1:]
	}
	if len(parts) < 2 {
		return "", "", "", false
	}
	seg := strings.ToLower(parts[0])
	token := parts[1]
	spec, found := kbFeishuItemKinds[seg]
	if !found || !larkObjectToken.MatchString(token) {
		return "", "", "", false
	}
	canonicalURL = "https://" + host + "/" + seg + "/" + token
	return canonicalURL, spec.itemKind, spec.label + " " + token, true
}

type kbExtractedItem struct {
	CanonicalURL  string
	ItemKind      string
	Title         string
	FallbackTitle string
}

func kbIsFeishuItemSource(source string) bool {
	return source == "ext:larkx" || strings.HasPrefix(source, "ext:lark")
}

var kbGenericFeishuTitles = map[string]bool{
	"知识库": true, "飞书文档": true, "飞书表格": true, "电子表格": true,
	"多维表格": true, "飞书妙记": true, "飞书云文档": true, "云文档": true,
	"在线文档": true, "文档": true, "表格": true, "表格文档": true,
	"妙记": true, "思维笔记": true, "幻灯片": true, "演示文稿": true,
	"画板": true, "云文件": true, "飞书页面": true, "未命名文档": true,
	"未知文档": true, "智能纪要": true, "会议纪要": true, "文字记录": true,
	"会议文字记录": true, "前往确认": true, "查看详情": true, "点击查看": true,
	"查看文档": true, "立即查看": true, "点击前往": true, "打开文档": true,
	"文档链接": true, "链接": true, "wiki": true, "docx": true, "doc": true,
	"docs": true, "sheet": true, "sheets": true, "bitable": true,
	"base": true, "minutes": true, "slides": true, "mindnote": true,
	"mindnotes": true, "board": true, "file": true, "pages": true,
	"lark docs": true, "feishu docs": true, "lark": true, "feishu": true,
}

// kbIsGenericFeishuTitle reports whether title is a placeholder/type label
// (such as "知识库" or "飞书文档 <token>") rather than a real document title.
func kbIsGenericFeishuTitle(title string) bool {
	s := strings.TrimSpace(kbOneLine(title))
	if s == "" {
		return true
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return true
	}
	if kbGenericFeishuTitles[low] {
		return true
	}
	for _, spec := range kbFeishuItemKinds {
		if rest, ok := strings.CutPrefix(s, spec.label+" "); ok && larkObjectToken.MatchString(strings.TrimSpace(rest)) {
			return true
		}
	}
	return false
}

// kbParseFeishuDocRef extracts the Drive/Wiki type and token from a canonical
// Feishu/Lark document URL for title lookup.
func kbParseFeishuDocRef(rawURL string) (docType, token string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || !larkHostAllowed(strings.ToLower(u.Hostname())) {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(parts) >= 3 && strings.EqualFold(parts[0], "space") {
		parts = parts[1:]
	}
	if len(parts) < 2 || !larkObjectToken.MatchString(parts[1]) {
		return "", "", false
	}
	seg := strings.ToLower(parts[0])
	switch seg {
	case "wiki":
		return "wiki", parts[1], true
	case "docx":
		return "docx", parts[1], true
	case "doc", "docs":
		return "doc", parts[1], true
	case "sheet", "sheets":
		return "sheet", parts[1], true
	case "base", "bitable":
		return "bitable", parts[1], true
	case "mindnote", "mindnotes":
		return "mindnote", parts[1], true
	case "slides":
		return "slides", parts[1], true
	case "file":
		return "file", parts[1], true
	default:
		return "", "", false
	}
}

// kbResolveFeishuDocTitle queries lark-cli as the user to fetch the concrete
// title of a Feishu wiki or Drive document.
func kbResolveFeishuDocTitle(ctx context.Context, cliBin, rawURL string) (string, error) {
	docType, token, ok := kbParseFeishuDocRef(rawURL)
	if !ok {
		return "", nil
	}
	if cliBin == "" {
		var err error
		cliBin, err = exec.LookPath("lark-cli")
		if err != nil {
			return "", nil
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var args []string
	if docType == "wiki" {
		args = []string{"wiki", "+node-get", "--node-token", token, "--as", "user", "--format", "json"}
	} else {
		payload, _ := json.Marshal(map[string]any{
			"request_docs": []map[string]string{{"doc_token": token, "doc_type": docType}},
			"with_url":     false,
		})
		args = []string{"api", "POST", "/open-apis/drive/v1/metas/batch_query", "--data", string(payload), "--as", "user", "--format", "json"}
	}
	out, err := exec.CommandContext(callCtx, cliBin, args...).Output()
	if err != nil {
		return "", err
	}
	return kbParseLarkDocTitleJSON(docType, out), nil
}

// kbBuildFeishuTitleArgs constructs the allowlisted lark-cli arguments to read
// a Feishu wiki node or Drive document title.
func kbBuildFeishuTitleArgs(rawURL string) (docType string, args []string, ok bool) {
	docType, token, ok := kbParseFeishuDocRef(rawURL)
	if !ok {
		return "", nil, false
	}
	if docType == "wiki" {
		return docType, []string{"wiki", "+node-get", "--node-token", token, "--as", "user", "--format", "json"}, true
	}
	payload, _ := json.Marshal(map[string]any{
		"request_docs": []map[string]string{{"doc_token": token, "doc_type": docType}},
		"with_url":     false,
	})
	return docType, []string{"api", "POST", "/open-apis/drive/v1/metas/batch_query", "--data", string(payload), "--as", "user", "--format", "json"}, true
}

func (s *Server) resolveKBFeishuDocTitle(ctx context.Context, rawURL string) (string, error) {
	if s == nil || (s.currentExt() == nil && s.larkArtifactRun == nil) {
		return "", nil
	}
	docType, args, ok := kbBuildFeishuTitleArgs(rawURL)
	if !ok {
		return "", nil
	}
	out, err := s.runLarkArtifactCommand(ctx, args)
	if err != nil {
		return "", err
	}
	return kbParseLarkDocTitleJSON(docType, out), nil
}

type kbItemTitleRetryState struct {
	Attempts int   `json:"a"`
	NextAt   int64 `json:"n"`
}

func kbLoadItemTitleRetries(db *sql.DB) (map[string]kbItemTitleRetryState, error) {
	out := map[string]kbItemTitleRetryState{}
	raw, err := kbKVString(db, kbItemTitleRetryKey)
	if err != nil {
		return nil, fmt.Errorf("load item title retries: %w", err)
	}
	if raw == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("parse item title retries: %w", err)
	}
	return out, nil
}

func kbTitleRetryBackoff(attempts int) time.Duration {
	if attempts <= 1 {
		return kbItemsTitleRetryBase
	}
	shift := min(attempts-1, 10)
	d := kbItemsTitleRetryBase << shift
	if d > kbItemsTitleRetryMax {
		return kbItemsTitleRetryMax
	}
	return d
}

// resolveItemTitlesIfDue resolves generic Feishu document titles asynchronously
// on a bounded cadence with per-item exponential backoff so ingest never blocks
// on external lark-cli calls.
func (e *kbEngine) resolveItemTitlesIfDue(ctx context.Context, now time.Time) (int, error) {
	if e == nil {
		return 0, nil
	}
	return e.resolveItemTitlesIfDueWith(ctx, now, e.resolveDocTitle)
}

func (e *kbEngine) resolveItemTitlesIfDueWith(ctx context.Context, now time.Time, resolveFn func(context.Context, string) (string, error)) (int, error) {
	if e == nil || e.db == nil || e.ingest == nil || resolveFn == nil {
		return 0, nil
	}
	raw, err := kbKVString(e.db, kbLastItemTitleResolveKey)
	if err != nil {
		return 0, err
	}
	if raw != "" {
		if last, err := strconv.ParseInt(raw, 10, 64); err == nil {
			lastTime := time.Unix(last, 0)
			if !lastTime.After(now) && now.Before(lastTime.Add(kbItemsTitleResolveInterval)) {
				return 0, nil
			}
		}
	}
	resolved, err := e.ingest.resolveGenericItemTitlesWith(ctx, resolveFn, kbItemsTitleResolveWorkers, kbItemsTitleResolveBatch)
	if err != nil {
		return resolved, err
	}
	if err := kbPutKV(e.db, kbLastItemTitleResolveKey, now.Unix()); err != nil {
		return resolved, err
	}
	return resolved, nil
}

// A document and its source conversation must both remain visible.
var kbVisibleItemSQL = "o.kind='doc' AND " + kbReadableArchive

// Item summaries in the historical index include project titles. Never
// return a stale copy when one of those relationships has been hidden.
var kbItemIndexVisibleSQL = `(o.kind<>'doc' OR o.object_id NOT IN (
    SELECT l.from_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.to_id
    WHERE l.relation='item' AND o.kind='project' AND NOT (l.state='active' AND ` + kbLiveLinkTarget + ` AND ` + kbUnblockedLink + `)
    UNION
    SELECT l.to_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.from_id
    WHERE l.relation='item' AND o.kind='project' AND NOT (l.state='active' AND ` + kbLiveLinkTarget + ` AND ` + kbUnblockedLink + `)))`

// resolveGenericItemTitles upgrades visible doc items that still carry generic
// placeholder titles using bounded concurrency (at most 3 workers) and
// exponential retry backoff on failures.
func (in *kbIngest) resolveGenericItemTitles(ctx context.Context, concurrency, limit int) (int, error) {
	if in == nil || in.engine == nil {
		return 0, nil
	}
	return in.resolveGenericItemTitlesWith(ctx, in.engine.resolveDocTitle, concurrency, limit)
}

func (in *kbIngest) resolveGenericItemTitlesWith(ctx context.Context, resolveFn func(context.Context, string) (string, error), concurrency, limit int) (int, error) {
	if in == nil || in.engine == nil || resolveFn == nil {
		return 0, nil
	}
	if concurrency <= 0 {
		concurrency = kbItemsTitleResolveWorkers
	}
	if concurrency > kbItemsTitleResolveWorkers {
		concurrency = kbItemsTitleResolveWorkers
	}
	now := in.engine.clock().Unix()
	retries, err := kbLoadItemTitleRetries(in.engine.db)
	if err != nil {
		return 0, err
	}
	rows, err := kbQuery(in.engine.db, `SELECT o.object_id, o.title, i.canonical_url
		FROM kb_objects o JOIN kb_items i ON i.object_id=o.object_id
		WHERE `+kbVisibleItemSQL+`
		ORDER BY o.updated_at DESC, o.object_id ASC`)
	if err != nil {
		return 0, err
	}
	activeGeneric := map[string]bool{}
	type todo struct{ id, url string }
	var todos []todo
	for rows.Next() {
		var id, title, u string
		if err := rows.Scan(&id, &title, &u); err != nil {
			rows.Close()
			return 0, err
		}
		if !kbIsGenericFeishuTitle(title) {
			continue
		}
		activeGeneric[id] = true
		if st, ok := retries[id]; ok && st.NextAt > now {
			continue
		}
		if limit > 0 && len(todos) >= limit {
			continue
		}
		todos = append(todos, todo{id: id, url: u})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	// Prune retry entries for items that are no longer generic or no longer visible.
	dirtyRetries := false
	for id := range retries {
		if !activeGeneric[id] {
			delete(retries, id)
			dirtyRetries = true
		}
	}
	if len(todos) == 0 {
		if dirtyRetries {
			if err := kbPutKV(in.engine.db, kbItemTitleRetryKey, retries); err != nil {
				return 0, fmt.Errorf("save item title retries: %w", err)
			}
		}
		return 0, nil
	}
	type result struct {
		err   error
		id    string
		title string
		ok    bool
	}
	jobs := make(chan todo, len(todos))
	for _, t := range todos {
		jobs <- t
	}
	close(jobs)
	resCh := make(chan result, len(todos))
	var wg sync.WaitGroup
	for range min(concurrency, len(todos)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if ctx.Err() != nil {
					return
				}
				if _, err := kbVisibleObject(in.engine.db, t.id); err != nil {
					if !errors.Is(err, sql.ErrNoRows) {
						resCh <- result{id: t.id, err: err}
					}
					continue
				}
				title, err := resolveFn(ctx, t.url)
				if errors.Is(err, context.Canceled) {
					return
				}
				if err == nil && title != "" && !kbIsGenericFeishuTitle(title) {
					resCh <- result{id: t.id, title: title, ok: true}
				} else {
					resCh <- result{id: t.id, ok: false}
				}
			}
		}()
	}
	wg.Wait()
	close(resCh)
	resolved := 0
	var firstErr error
	finishNow := in.engine.clock().Unix()
	for r := range resCh {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		if !r.ok {
			st := retries[r.id]
			st.Attempts++
			st.NextAt = finishNow + int64(kbTitleRetryBackoff(st.Attempts)/time.Second)
			retries[r.id] = st
			dirtyRetries = true
			continue
		}
		if err := in.applyResolvedItemTitle(r.id, r.title, finishNow); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			log.Printf("knowledge-base: update resolved item title %s: %v", r.id, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := in.writeItemSummary(r.id); err != nil {
			log.Printf("knowledge-base: write resolved item summary %s: %v", r.id, err)
			if firstErr == nil {
				firstErr = err
			}
		}
		if _, existed := retries[r.id]; existed {
			delete(retries, r.id)
			dirtyRetries = true
		}
		resolved++
	}
	if dirtyRetries {
		if err := kbPutKV(in.engine.db, kbItemTitleRetryKey, retries); err != nil {
			return resolved, fmt.Errorf("save item title retries: %w", err)
		}
	}
	return resolved, firstErr
}

func (in *kbIngest) applyResolvedItemTitle(objectID, title string, now int64) error {
	tx, err := in.engine.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	obj, err := kbVisibleObject(tx, objectID)
	if err != nil {
		return err
	}
	if obj.Kind != kbKindDoc || !kbIsGenericFeishuTitle(obj.Title) {
		return sql.ErrNoRows
	}
	var itemKind, canonURL string
	if err := tx.QueryRow(`SELECT item_kind, canonical_url FROM kb_items WHERE object_id=?`, objectID).Scan(&itemKind, &canonURL); err != nil {
		return err
	}
	contentHash := kbHash(itemKind, canonURL, title)
	if _, err := tx.Exec(`UPDATE kb_objects SET title=?, updated_at=? WHERE object_id=?`, title, now, objectID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE kb_items SET content_hash=?,
		tagged_at=CASE WHEN tagged_at=? THEN ? ELSE 0 END,
		next_tag_at=CASE WHEN tagged_at=? THEN next_tag_at ELSE 0 END
		WHERE object_id=?`, contentHash, kbItemNoTag, kbItemNoTag, kbItemNoTag, objectID); err != nil {
		return err
	}
	return tx.Commit()
}

func kbParseLarkDocTitleJSON(docType string, raw []byte) string {
	var env struct {
		Data struct {
			Title string `json:"title"`
			Node  struct {
				Title string `json:"title"`
			} `json:"node"`
			Metas []struct {
				Title string `json:"title"`
			} `json:"metas"`
		} `json:"data"`
		Title string `json:"title"`
		Node  struct {
			Title string `json:"title"`
		} `json:"node"`
		Metas []struct {
			Title string `json:"title"`
		} `json:"metas"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return ""
	}
	var title string
	if docType == "wiki" {
		title = strings.TrimSpace(env.Data.Title)
		if title == "" {
			title = strings.TrimSpace(env.Data.Node.Title)
		}
		if title == "" {
			title = strings.TrimSpace(env.Node.Title)
		}
		if title == "" {
			title = strings.TrimSpace(env.Title)
		}
	} else {
		if len(env.Data.Metas) > 0 {
			title = strings.TrimSpace(env.Data.Metas[0].Title)
		} else if len(env.Metas) > 0 {
			title = strings.TrimSpace(env.Metas[0].Title)
		}
	}
	title = kbOneLine(title)
	if kbIsGenericFeishuTitle(title) {
		return ""
	}
	return clip(title, 120)
}

func kbExtractFeishuItems(ev kbEvent) []kbExtractedItem {
	if ev.IsDoc || !kbIsFeishuItemSource(ev.Source) {
		return nil
	}
	byURL := map[string]*kbExtractedItem{}
	var order []string
	record := func(rawURL, title string) {
		canon, kind, fallback, ok := kbClassifyFeishuItemURL(rawURL)
		if !ok {
			return
		}
		title = kbOneLine(title)
		// Drop generic/placeholder/URL-echo titles so a real title wins.
		if kbIsGenericFeishuTitle(title) {
			title = ""
		}
		if existing, exists := byURL[canon]; exists {
			if existing.Title == "" && title != "" {
				existing.Title = clip(title, 120)
			}
			return
		}
		item := &kbExtractedItem{
			CanonicalURL:  canon,
			ItemKind:      kind,
			Title:         clip(title, 120),
			FallbackTitle: fallback,
		}
		byURL[canon] = item
		order = append(order, canon)
	}

	var walkNode func(n extproto.MessageNode, parentTitle string)
	walkNode = func(n extproto.MessageNode, parentTitle string) {
		label := kbOneLine(n.Text)
		if label == "" {
			label = kbOneLine(n.Name)
		}
		if label == "" {
			label = parentTitle
		}
		if n.URL != "" {
			record(n.URL, label)
		}
		for _, opt := range n.Options {
			if opt.URL != "" {
				t := kbOneLine(opt.Text)
				if t == "" {
					t = label
				}
				record(opt.URL, t)
			}
		}
		for _, child := range n.Children {
			walkNode(child, label)
		}
	}
	var walkView func(v *extproto.MessageView)
	walkView = func(v *extproto.MessageView) {
		if v == nil {
			return
		}
		if v.URL != "" {
			record(v.URL, v.Title)
		}
		for _, n := range v.Nodes {
			walkNode(n, kbOneLine(v.Title))
		}
		if v.Original != nil {
			walkView(v.Original)
		}
	}
	walkView(ev.View)

	// Extract Markdown links first so their explicit titles take priority.
	for _, m := range kbMarkdownURLRe.FindAllStringSubmatch(ev.Text, -1) {
		if len(m) == 3 {
			record(m[2], m[1])
		}
	}
	for _, raw := range kbPlainURLRe.FindAllString(ev.Text, -1) {
		record(raw, "")
	}

	out := make([]kbExtractedItem, 0, len(order))
	for _, canon := range order {
		it := byURL[canon]
		if it.Title == "" {
			it.Title = it.FallbackTitle
		}
		out = append(out, *it)
	}
	return out
}

func kbItemObjectID(canonicalURL string) string {
	return "auto-item-" + kbHash(canonicalURL)[:16]
}

func kbItemSummaryPath(objectID string) string {
	return "docs/" + kbSafeID(objectID) + "/summary.md"
}

// upsertFeishuItemsTx extracts Feishu docs and minutes links from ev and
// persists them as kb_objects(kind='doc') + kb_items rows within tx.
// initialTaggedAt controls tagging eligibility: 0 for live items,
// kbItemBackfillPending (-1) for historical backfill, and kbItemNoTag (-2)
// for no-generate re-ingestion that must not trigger model tagging.
func (in *kbIngest) upsertFeishuItemsTx(tx *sql.Tx, ev kbEvent, chatID, chatTitle string, now int64, initialTaggedAt int64) ([]string, error) {
	items := kbExtractFeishuItems(ev)
	if len(items) == 0 {
		return nil, nil
	}
	chat, err := kbVisibleObject(tx, chatID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if chat.Kind != kbKindChat {
		return nil, nil
	}
	whereName := strings.TrimSpace(chatTitle)
	if whereName == "" {
		whereName = strings.TrimSpace(ev.ChatName)
	}
	itemAt := now
	if !ev.At.IsZero() {
		itemAt = ev.At.Unix()
	}
	var touched []string
	for _, it := range items {
		objectID := kbItemObjectID(it.CanonicalURL)
		path := kbItemSummaryPath(objectID)

		blocked, err := kbLinkPairExcluded(tx, objectID, chatID)
		if err != nil {
			return nil, err
		}
		if blocked {
			continue
		}
		var existingTitle, owner string
		var visible bool
		err = tx.QueryRow(`SELECT o.title,COALESCE(i.source_chat_id,''),`+kbVisibleItemSQL+`
            FROM kb_objects o LEFT JOIN kb_items i ON i.object_id=o.object_id WHERE o.object_id=?`, objectID).Scan(&existingTitle, &owner, &visible)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if exists && !visible {
			continue
		}
		// A later mention can prove another link, but it cannot move a
		// different room's title or context into the first owner's record.
		if exists && owner != "" && owner != chatID {
			if err := (&kbObjectStore{db: in.engine.db}).addProvenanceTx(tx, objectID, ev.Source, ev.Ref, "url:"+kbHash(it.CanonicalURL)[:16], now); err != nil {
				return nil, err
			}
			if _, err := kbInsertGeneratedLink(context.Background(), tx, objectID, chatID, it.CanonicalURL); err != nil {
				return nil, err
			}
			continue
		}
		bestTitle := it.Title
		if exists && existingTitle != "" && !kbIsGenericFeishuTitle(existingTitle) && kbIsGenericFeishuTitle(it.Title) {
			bestTitle = existingTitle
		}
		// Hash only the canonical identity and persisted title so mentioning the
		// same link in another chat or as a bare URL never resets tagged_at.
		contentHash := kbHash(it.ItemKind, it.CanonicalURL, bestTitle)
		if !exists {
			if _, err := tx.Exec(`INSERT INTO kb_objects
				(object_id, kind, path, title, private, last_seen_at, updated_at)
				VALUES(?,?,?,?,1,?,?)`,
				objectID, kbKindDoc, path, bestTitle, now, now); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(`UPDATE kb_objects SET title=?, last_seen_at=MAX(last_seen_at, ?), updated_at=?
				WHERE object_id=?`, bestTitle, now, now, objectID); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(`INSERT INTO kb_items
			(object_id, item_kind, canonical_url, source, source_chat_id, where_name, item_at, tagged_at, tag_attempts, next_tag_at, content_hash)
			VALUES(?,?,?,?,?,?,?,?,0,0,?)
			ON CONFLICT(object_id) DO UPDATE SET
				where_name=CASE WHEN kb_items.where_name='' THEN excluded.where_name ELSE kb_items.where_name END,
				item_at=CASE WHEN excluded.item_at>kb_items.item_at THEN excluded.item_at ELSE kb_items.item_at END,
				tagged_at=CASE
					WHEN excluded.tagged_at=? THEN kb_items.tagged_at
					WHEN kb_items.tagged_at<0 AND excluded.tagged_at=0 THEN 0
					WHEN kb_items.tagged_at>=0 AND kb_items.content_hash<>excluded.content_hash THEN 0
					ELSE kb_items.tagged_at
				END,
				tag_attempts=CASE
					WHEN excluded.tagged_at=? THEN kb_items.tag_attempts
					WHEN (kb_items.tagged_at<0 AND excluded.tagged_at=0) OR (kb_items.tagged_at>=0 AND kb_items.content_hash<>excluded.content_hash) THEN 0
					ELSE kb_items.tag_attempts
				END,
				next_tag_at=CASE
					WHEN excluded.tagged_at=? THEN kb_items.next_tag_at
					WHEN (kb_items.tagged_at<0 AND excluded.tagged_at=0) OR (kb_items.tagged_at>=0 AND kb_items.content_hash<>excluded.content_hash) THEN 0
					ELSE kb_items.next_tag_at
				END,
				content_hash=excluded.content_hash`,
			objectID, it.ItemKind, it.CanonicalURL, ev.Source, chatID, whereName, itemAt, initialTaggedAt, contentHash,
			kbItemNoTag, kbItemNoTag, kbItemNoTag); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
			VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET
			last_seen_at=MAX(kb_provenance.last_seen_at, excluded.last_seen_at)`,
			objectID, ev.Source, ev.Ref, "url:"+kbHash(it.CanonicalURL)[:16], now, now); err != nil {
			return nil, err
		}
		if chatID != "" {
			if _, err := kbInsertGeneratedLink(context.Background(), tx, objectID, chatID, it.CanonicalURL); err != nil {
				return nil, err
			}
		}
		doc := searchDoc{
			DocID:     "kb:" + kbKindDoc + ":" + objectID,
			Kind:      searchKindKB,
			Title:     bestTitle,
			Body:      bestTitle + "\n" + it.CanonicalURL + "\n" + whereName,
			TS:        now,
			RouteJSON: kbRouteJSON(&kbObject{ID: objectID, Kind: kbKindDoc}, ev),
		}.withHash()
		if err := upsertSearchDoc(tx, doc); err != nil {
			return nil, err
		}
		touched = append(touched, objectID)
	}
	return touched, nil
}

// writeItemSummary renders docs/<id>/summary.md and refreshes FTS kb:doc:<id>.
func (in *kbIngest) writeItemSummary(objectID string) error {
	if in == nil || in.engine == nil || objectID == "" {
		return nil
	}
	tx, err := in.engine.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	obj, err := kbVisibleObject(tx, objectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	content, err := in.indexItemTx(tx, obj)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := in.engine.store.writeText(obj.Path, content); err != nil {
		return err
	}
	return tx.Commit()
}

func (in *kbIngest) indexItemTx(tx *sql.Tx, obj *kbObject) (string, error) {
	content, source, err := in.renderItemSummary(tx, obj)
	if err != nil {
		return "", err
	}
	doc := searchDoc{
		DocID:     "kb:" + kbKindDoc + ":" + obj.ID,
		Kind:      searchKindKB,
		Title:     obj.Title,
		Body:      truncateUTF8Bytes(content, kbAggregateMaxBytes),
		TS:        in.engine.clock().Unix(),
		RouteJSON: kbRouteJSON(obj, kbEvent{Source: source}),
	}.withHash()
	return content, upsertSearchDoc(tx, doc)
}

// reindexItemTx replaces the search entry of an archive that holds no lines. If
// it did while something was merged into it, the entry still quotes them. A
// shared link has text of its own to be found by, anything else has none left.
func (in *kbIngest) reindexItemTx(tx *sql.Tx, obj *kbObject) error {
	_, err := in.indexItemTx(tx, obj)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !kbRawKinds[obj.Kind] {
		return nil
	}
	removed, err := deleteSearchDoc(tx, "kb:"+obj.Kind+":"+obj.ID)
	if err != nil || !removed {
		return err
	}
	_, err = bumpSearchDeleteGenTx(tx)
	return err
}

func (in *kbIngest) renderItemSummary(db kbDBQuerier, obj *kbObject) (string, string, error) {
	objectID := obj.ID
	var itemKind, canonURL, source, whereName string
	var itemAt int64
	err := db.QueryRow(`SELECT item_kind, canonical_url, source, where_name, item_at FROM kb_items WHERE object_id=?`, objectID).
		Scan(&itemKind, &canonURL, &source, &whereName, &itemAt)
	if err != nil {
		return "", "", err
	}
	meta, err := kbReadMeta(db, obj)
	if err != nil {
		return "", "", err
	}
	note, err := in.engine.store.readNote(objectID)
	if err != nil {
		return "", "", err
	}
	pinned := strings.TrimSpace(note)

	// Linked projects.
	projRows, err := kbQuery(db, `SELECT DISTINCT o.object_id, o.title FROM kb_links l
		JOIN kb_objects o ON o.object_id = CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
		WHERE (l.from_id=? OR l.to_id=?) AND l.relation=? AND l.state=?
			AND o.kind=? AND o.status=? AND `+kbLiveLinkTarget+` AND `+kbUnblockedLink+`
		ORDER BY o.updated_at DESC, o.object_id`,
		objectID, objectID, objectID, kbLinkItem, kbLinkActive, kbKindProject, kbObjectActive)
	if err != nil {
		return "", "", err
	}
	type projRef struct{ id, title string }
	var projects []projRef
	for projRows.Next() {
		var pr projRef
		if err := projRows.Scan(&pr.id, &pr.title); err != nil {
			projRows.Close()
			return "", "", err
		}
		projects = append(projects, pr)
	}
	projRows.Close()
	if err := projRows.Err(); err != nil {
		return "", "", err
	}

	kindLabel := "文档"
	if itemKind == "meetings" {
		kindLabel = "会议妙记"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", obj.Title)
	if pinned != "" {
		fmt.Fprintf(&b, "## 已确认的事实\n%s\n\n", pinned)
	}
	if meta.Note != "" {
		fmt.Fprintf(&b, "%s\n\n", meta.Note)
	}
	fmt.Fprintf(&b, "- 类型：%s\n", kindLabel)
	fmt.Fprintf(&b, "- 链接：%s\n", canonURL)
	if whereName != "" {
		fmt.Fprintf(&b, "- 来源会话：%s\n", whereName)
	}
	if itemAt > 0 {
		fmt.Fprintf(&b, "- 时间：%s\n", time.Unix(itemAt, 0).Format("2006-01-02 15:04"))
	}
	b.WriteString("\n")
	if meta.Importance != "" {
		fmt.Fprintf(&b, "重要级 %s · 与我相关性 %d", meta.Importance, meta.Relevance)
		if len(meta.Tags) > 0 {
			fmt.Fprintf(&b, " · %s", strings.Join(meta.Tags, " "))
		}
		b.WriteString("\n\n")
	}
	if len(projects) > 0 {
		b.WriteString("## 关联项目\n")
		for _, pr := range projects {
			fmt.Fprintf(&b, "- %s\n", pr.title)
		}
		b.WriteString("\n")
	}

	return b.String(), source, nil
}

func kbItemsRetryWait(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	shift := min(attempts-1, 6)
	d := kbItemsRetryBase << shift
	if d > kbItemsRetryMax {
		return kbItemsRetryMax
	}
	return d
}

type kbDueItem struct {
	ObjectID    string
	ItemKind    string
	CanonURL    string
	Source      string
	ChatID      string
	WhereName   string
	ItemAt      int64
	TagAttempts int
	Title       string
}

type kbItemsModelResponse struct {
	Items []struct {
		ID         string   `json:"id"`
		Importance string   `json:"importance"`
		Relevance  int      `json:"relevance"`
		Tags       []string `json:"tags"`
		Project    string   `json:"project"`
		Note       string   `json:"note"`
	} `json:"items"`
}

// tagDueItemsIfDue runs tagDueItems on a bounded cadence so the 2-second ingest
// ticker does not spin synchronously on every tick.
func (e *kbEngine) tagDueItemsIfDue(ctx context.Context, now time.Time) (int, error) {
	if !e.dedupeModelReady() {
		return 0, nil
	}
	raw, err := kbKVString(e.db, kbLastItemTagKey)
	if err != nil {
		return 0, err
	}
	if raw != "" {
		if last, err := strconv.ParseInt(raw, 10, 64); err == nil {
			lastTime := time.Unix(last, 0)
			if !lastTime.After(now) && now.Before(lastTime.Add(kbItemsTagInterval)) {
				return 0, nil
			}
		}
	}
	tagged, waiting, err := e.tagPass(ctx, kbItemsMaxCallsPerTick)
	if err != nil || waiting {
		return tagged, err // a waiting pass resumes on the next channel
	}
	if err := kbPutKV(e.db, kbLastItemTagKey, now.Unix()); err != nil {
		return tagged, err
	}
	return tagged, nil
}

func kbLinkItemProjectTx(ctx context.Context, tx *sql.Tx, projectID, itemID, evidence string, now int64) error {
	excluded, err := kbLinkPairExcluded(tx, projectID, itemID)
	if err != nil || excluded {
		return err
	}
	for _, pair := range [][2]string{{projectID, itemID}, {itemID, projectID}} {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES(?,?,?,?,?,?,?)`, pair[0], pair[1], kbLinkItem, kbLinkActive, kbWriterPipeline, evidence, now); err != nil {
			return err
		}
	}
	// The project's existing Sources view follows lineage.
	_, err = kbInsertGeneratedLink(ctx, tx, projectID, itemID, evidence)
	return err
}

func kbDueItems(q kbQuerier, now int64, limit int) ([]kbDueItem, error) {
	rows, err := kbQuery(q, `SELECT i.object_id, i.item_kind, i.canonical_url, i.source,
			i.source_chat_id, i.where_name, i.item_at, i.tag_attempts, o.title
		FROM kb_items i
		JOIN kb_objects o ON o.object_id=i.object_id
		WHERE o.status=? AND `+kbVisibleItemSQL+` AND i.tagged_at IN (0, -1) AND i.next_tag_at<=?
		ORDER BY i.item_at DESC, i.object_id ASC
		LIMIT ?`, kbObjectActive, now, limit)
	if err != nil {
		return nil, err
	}
	var todo []kbDueItem
	for rows.Next() {
		var it kbDueItem
		if err := rows.Scan(&it.ObjectID, &it.ItemKind, &it.CanonURL, &it.Source,
			&it.ChatID, &it.WhereName, &it.ItemAt, &it.TagAttempts, &it.Title); err != nil {
			rows.Close()
			return nil, err
		}
		todo = append(todo, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return todo, nil
}

// The response can mix context from any item, project or tag in the
// request. Rebuild the same input before committing any part of the batch.
func (e *kbEngine) visibleItemPrompt(q kbQuerier, batch []kbDueItem, now int64) (string, map[string]kbDueItem, error) {
	current, err := kbDueItems(q, now, kbItemsBatchSize*kbItemsMaxCallsPerTick)
	if err != nil {
		return "", nil, err
	}
	live := make(map[kbDueItem]bool, len(current))
	for _, it := range current {
		live[it] = true
	}
	for _, it := range batch {
		if !live[it] {
			return "", nil, nil
		}
	}
	knownProjects, err := kbKnownProjects(q, e.store)
	if err != nil {
		return "", nil, err
	}
	tags, err := kbTopTags(q, kbTopTagsLimit)
	if err != nil {
		return "", nil, err
	}
	byKey := make(map[string]kbDueItem, len(batch))
	in := KBItemsInput{
		Language: kbLangChinese,
		Projects: knownProjects,
		Tags:     tags,
		Items:    make([]KBItemRow, 0, len(batch)),
	}
	for _, it := range batch {
		key := it.ItemKind + "/" + it.ObjectID
		byKey[key] = it
		atStr := ""
		if it.ItemAt > 0 {
			atStr = time.Unix(it.ItemAt, 0).Format("2006-01-02 15:04")
		}
		note, err := e.store.readNote(it.ObjectID)
		if err != nil {
			return "", nil, err
		}
		pinned := strings.TrimSpace(note)
		in.Items = append(in.Items, KBItemRow{
			Key:    key,
			Kind:   it.ItemKind,
			Title:  it.Title,
			At:     atStr,
			Where:  it.WhereName,
			Pinned: pinned,
		})
	}
	user, err := RenderKBItemsInput(in)
	if err != nil {
		return "", nil, err
	}
	return user, byKey, nil
}

// tagDueItems batch-tags untagged Feishu doc/minutes items via items.md
// (up to kbItemsBatchSize per call and maxCalls per tick), links matched known
// projects without inventing new ones, and backs off omitted or failed items.
// Both incremental (tagged_at=0) and backfilled (tagged_at=-1) items are
// tagged on the same bounded, rate-limited schedule.
func (e *kbEngine) tagDueItems(ctx context.Context, maxCalls int) (int, error) {
	tagged, _, err := e.tagPass(ctx, maxCalls)
	return tagged, err
}

// tagPass also reports a pass cut short to wait for the hub's next channel.
// The batch keeps its schedule, so it is the first one the next pass sends.
func (e *kbEngine) tagPass(ctx context.Context, maxCalls int) (totalTagged int, waiting bool, err error) {
	if !e.dedupeModelReady() || maxCalls <= 0 {
		return 0, false, nil
	}
	now := e.clock().Unix()
	limit := kbItemsBatchSize * maxCalls
	todo, err := kbDueItems(e.db, now, limit)
	if err != nil {
		return 0, false, err
	}
	if len(todo) == 0 {
		return 0, false, nil
	}

	for calls := 0; len(todo) > 0 && calls < maxCalls && ctx.Err() == nil; calls++ {
		n := min(kbItemsBatchSize, len(todo))
		batch := todo[:n]
		todo = todo[n:]

		user, byKey, err := e.visibleItemPrompt(e.db, batch, now)
		if err != nil {
			return totalTagged, false, err
		}
		if len(byKey) == 0 {
			continue
		}
		sys, err := RenderKBItemsSystem(kbLangChinese)
		if err != nil {
			return totalTagged, false, err
		}
		cctx, cancel := context.WithTimeout(ctx, kbItemsModelTimeout)
		raw, callErr := e.executor.CompleteJSON(cctx, kbModelRequest{
			Lane:            kbLaneItems,
			System:          sys,
			User:            user,
			MaxTokens:       kbItemsMaxTokens,
			responsesOutput: kbItemsResponsesOutput,
		})
		cancel()
		if callErr != nil {
			// After a channel failure the batch waits for the next channel
			// instead of backing off.
			if kbWaitsForChannel(callErr) {
				waiting = true
				break
			}
			if errors.Is(callErr, errKBModelUnbound) {
				break
			}
			log.Printf("knowledge-base: tag items batch (%d): %s", len(batch), summarizeSmallModelErrorForNotice(callErr, "", ""))
			e.backoffItemsBatch(batch, now)
			continue
		}
		var out kbItemsModelResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			log.Printf("knowledge-base: tag items decode: %v", err)
			e.backoffItemsBatch(batch, now)
			continue
		}

		tx, err := e.db.Begin()
		if err != nil {
			return totalTagged, false, err
		}
		current, _, err := e.visibleItemPrompt(tx, batch, now)
		if err != nil || current != user {
			if rollbackErr := tx.Rollback(); rollbackErr != nil {
				return totalTagged, false, errors.Join(err, rollbackErr)
			}
			if err != nil {
				return totalTagged, false, err
			}
			continue
		}
		genProjects, err := kbGenerationProjects(tx)
		if err != nil {
			tx.Rollback()
			return totalTagged, false, err
		}
		handled := map[string]bool{}
		var updatedIDs []string
		for _, res := range out.Items {
			item, ok := byKey[strings.TrimSpace(res.ID)]
			if !ok || handled[strings.TrimSpace(res.ID)] {
				continue
			}
			imp := strings.ToUpper(strings.TrimSpace(res.Importance))
			if !slices.Contains(kbAllowedImportance, imp) {
				continue
			}
			rel := res.Relevance
			if rel < 0 {
				rel = 0
			} else if rel > 100 {
				rel = 100
			}
			meta, err := kbReadMeta(tx, &kbObject{ID: item.ObjectID, Kind: kbKindDoc})
			if err != nil {
				tx.Rollback()
				return totalTagged, false, err
			}
			if !meta.isLocked("importance") {
				meta.Importance = imp
			}
			if !meta.isLocked("relevance") {
				meta.Relevance = rel
			}
			if !meta.isLocked("tags") && len(res.Tags) > 0 {
				meta.Tags = kbAddUnique(nil, res.Tags...)
			}
			if !meta.isLocked("note") {
				meta.Note = kbOneLine(res.Note)
			}
			meta.UpdatedAt = now
			if err := saveKBEntityMetaTx(tx, meta); err != nil {
				tx.Rollback()
				return totalTagged, false, err
			}
			// Link to a matching known project ONLY (never invent new projects).
			if projName := strings.TrimSpace(res.Project); projName != "" {
				if match, exists := genProjects.find(projName, nil); exists {
					if err := kbLinkItemProjectTx(ctx, tx, match.ID, item.ObjectID, kbOneLine(res.Note), now); err != nil {
						tx.Rollback()
						return totalTagged, false, err
					}
				}
			}
			if _, err := tx.Exec(`UPDATE kb_items SET tagged_at=?, tag_attempts=0, next_tag_at=0 WHERE object_id=?`,
				now, item.ObjectID); err != nil {
				tx.Rollback()
				return totalTagged, false, err
			}
			// The labels are new, whatever had retired the old ones.
			if _, err := tx.Exec(`UPDATE kb_objects SET output_hash='' WHERE object_id=? AND output_hash=?`, item.ObjectID, kbSummaryInvalidated); err != nil {
				tx.Rollback()
				return totalTagged, false, err
			}
			handled[strings.TrimSpace(res.ID)] = true
			updatedIDs = append(updatedIDs, item.ObjectID)
			totalTagged++
		}
		// Any item omitted by the model retries after backoff instead of staying
		// permanently tagged at relevance 0.
		for _, item := range batch {
			key := item.ItemKind + "/" + item.ObjectID
			if handled[key] {
				continue
			}
			attempts := item.TagAttempts + 1
			nextAt := now + int64(kbItemsRetryWait(attempts).Seconds())
			if _, err := tx.Exec(`UPDATE kb_items SET tag_attempts=?, next_tag_at=? WHERE object_id=?`,
				attempts, nextAt, item.ObjectID); err != nil {
				tx.Rollback()
				return totalTagged, false, err
			}
		}
		if err := tx.Commit(); err != nil {
			return totalTagged, false, err
		}
		for _, id := range updatedIDs {
			if err := e.ingest.writeItemSummary(id); err != nil {
				log.Printf("knowledge-base: write item summary %s: %v", id, err)
			}
		}
	}
	if totalTagged > 0 {
		e.publishArchiveChange()
	}
	return totalTagged, waiting, nil
}

func (e *kbEngine) backoffItemsBatch(batch []kbDueItem, now int64) {
	tx, err := e.db.Begin()
	if err != nil {
		log.Printf("knowledge-base: item backoff begin: %v", err)
		return
	}
	defer tx.Rollback()
	for _, it := range batch {
		attempts := it.TagAttempts + 1
		nextAt := now + int64(kbItemsRetryWait(attempts).Seconds())
		if _, err := tx.Exec(`UPDATE kb_items SET tag_attempts=?, next_tag_at=? WHERE object_id=?`,
			attempts, nextAt, it.ObjectID); err != nil {
			log.Printf("knowledge-base: item backoff update %s: %v", it.ObjectID, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("knowledge-base: item backoff commit: %v", err)
	}
}

// backfillItemsFromStoredOutbox scans already-archived ext:larkx chat messages
// and deterministically extracts Feishu docs and minutes into kb_objects/kb_items
// without calling any model.
func (in *kbIngest) backfillItemsFromStoredOutbox() (int, error) {
	if in == nil || in.engine == nil {
		return 0, nil
	}
	db := in.engine.db
	rows, err := db.Query(`SELECT object_id, title FROM kb_objects o WHERE kind=? AND status=? AND `+kbLiveLinkTarget+` ORDER BY object_id`,
		kbKindChat, kbObjectActive)
	if err != nil {
		return 0, err
	}
	type chatInfo struct{ id, title string }
	var chats []chatInfo
	for rows.Next() {
		var c chatInfo
		if err := rows.Scan(&c.id, &c.title); err != nil {
			rows.Close()
			return 0, err
		}
		chats = append(chats, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := in.engine.clock().Unix()
	touched := map[string]bool{}
	for _, ch := range chats {
		events, err := storedKBEventsForObject(db, ch.id)
		if err != nil {
			return 0, err
		}
		var larkEvents []kbEvent
		for _, ev := range events {
			if kbIsFeishuItemSource(ev.Source) && !ev.IsDoc && len(kbExtractFeishuItems(ev)) > 0 {
				larkEvents = append(larkEvents, ev)
			}
		}
		if len(larkEvents) == 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return 0, err
		}
		for _, ev := range larkEvents {
			ids, err := in.upsertFeishuItemsTx(tx, ev, ch.id, ch.title, now, kbItemBackfillPending)
			if err != nil {
				tx.Rollback()
				return 0, err
			}
			for _, id := range ids {
				touched[id] = true
			}
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
	}
	for id := range touched {
		if err := in.writeItemSummary(id); err != nil {
			log.Printf("knowledge-base: backfill item summary %s: %v", id, err)
		}
	}
	return len(touched), nil
}
