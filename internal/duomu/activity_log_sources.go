package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func activityBase(id string, at time.Time, category, kind string) ActivityLog {
	return ActivityLog{ID: id, At: at, FirstAt: at, Category: category, Kind: kind, MergedCount: 1}
}

func (sp *Super) queryActivityLogs(ctx context.Context, q ActivityLogQuery) (ActivityLogPage, error) {
	if q.Category == "" {
		q.Category = "all"
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	q.Limit = min(q.Limit, 200)
	cursor, err := parseActivityLogCursor(q.Before)
	if err != nil {
		return ActivityLogPage{}, err
	}
	now := sp.now()
	days := q.Days
	if days == 0 {
		days = 30
	}
	items, err := sp.activityLogItems(ctx, now.Add(-time.Duration(days)*24*time.Hour), now)
	if err != nil {
		return ActivityLogPage{}, err
	}
	page := ActivityLogPage{Items: []ActivityLog{}, Counts: map[string]int{"all": 0, "alert": 0, "saved": 0, "auto": 0}, Machines: []string{}}
	machineSet := map[string]bool{}
	for _, item := range items {
		if item.Machine != "" {
			machineSet[item.Machine] = true
		}
		if !activityLogMatches(item, q, true) {
			continue
		}
		page.Counts["all"]++
		page.Counts[item.Category]++
	}
	for machine := range machineSet {
		page.Machines = append(page.Machines, machine)
	}
	slices.Sort(page.Machines)
	for i := range items {
		items[i].At = time.Unix(items[i].At.Unix(), 0)
		items[i].FirstAt = time.Unix(items[i].FirstAt.Unix(), 0)
	}
	filtered := make([]ActivityLog, 0, len(items))
	for _, item := range items {
		if !activityLogMatches(item, q, false) {
			continue
		}
		if q.Before != "" && (item.At.Unix() > cursor.at || item.At.Unix() == cursor.at && item.ID >= cursor.id) {
			continue
		}
		filtered = append(filtered, item)
	}
	sortActivityLogs(filtered)
	if len(filtered) > q.Limit {
		last := filtered[q.Limit-1]
		page.NextBefore = fmt.Sprintf("%d:%s", last.At.Unix(), last.ID)
		filtered = filtered[:q.Limit]
	}
	page.Items = filtered
	return page, nil
}

func (sp *Super) activityLogItems(ctx context.Context, from, to time.Time) ([]ActivityLog, error) {
	items := []ActivityLog{}
	if sp.db != nil {
		stored, err := sp.loadStoredActivityLogs(ctx, from)
		if err != nil {
			return nil, err
		}
		items = append(items, stored...)
		historical, err := sp.loadHistoricalAutoActions(ctx, from)
		if err != nil {
			return nil, err
		}
		items = append(items, historical...)
		archived, err := sp.loadAutomaticArchives(ctx, from)
		if err != nil {
			return nil, err
		}
		items = append(items, archived...)
	}
	window, err := sp.attentionEntriesAt(ctx, from, to)
	if err != nil {
		return nil, err
	}
	items = append(items, sp.projectAttentionLogs(window)...)
	return items, nil
}

func (sp *Super) loadStoredActivityLogs(ctx context.Context, from time.Time) ([]ActivityLog, error) {
	rows, err := sp.db.QueryContext(ctx, `SELECT id,at,first_at,category,kind,severity,machine,session,
		summary,detail_json,surfaced,dedup_key,merged_count,ref_id FROM activity_logs WHERE at>=?`, from.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActivityLog{}
	for rows.Next() {
		var item ActivityLog
		var at, firstAt int64
		var detail string
		if err := rows.Scan(&item.ID, &at, &firstAt, &item.Category, &item.Kind, &item.Severity,
			&item.Machine, &item.Session, &item.Summary, &detail, &item.Surfaced, &item.DedupKey,
			&item.MergedCount, &item.RefID); err != nil {
			return nil, err
		}
		item.At, item.FirstAt = time.Unix(at, 0), time.Unix(firstAt, 0)
		if detail != "" && detail != "{}" {
			if err := json.Unmarshal([]byte(detail), &item.Detail); err != nil {
				return nil, fmt.Errorf("decode activity log %s: %w", item.ID, err)
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (sp *Super) loadHistoricalAutoActions(ctx context.Context, from time.Time) ([]ActivityLog, error) {
	rows, err := sp.db.QueryContext(ctx, `SELECT data FROM triggers WHERE at>=? AND status='delivered' AND source='system'
		AND `+historicalAutoSQL, from.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActivityLog{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var tr Trigger
		if err := json.Unmarshal([]byte(raw), &tr); err != nil {
			return nil, fmt.Errorf("decode automatic action %s: %w", tr.ID, err)
		}
		kind := "auto_approve"
		source := "权限自动同意"
		if strings.HasPrefix(tr.Text, autoSkipText) {
			kind, source = "auto_skip", "升级弹窗自动跳过"
		}
		item := activityBase("src_trigger_"+tr.ID, tr.At, "saved", kind)
		item.Severity, item.Machine, item.Session = "ok", "hub", displayRouterActor(tr.From)
		item.Summary, item.Surfaced, item.RefID = tr.Text, "仅留痕（未唤醒 Duomu）", tr.ID
		item.Detail = map[string]string{"source": source, "action": tr.Text, "basis": "事件记录中的自动处理结果", "raw": tr.Text}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (sp *Super) loadAutomaticArchives(ctx context.Context, from time.Time) ([]ActivityLog, error) {
	rows, err := sp.db.QueryContext(ctx, `SELECT l.id,l.machine,COALESCE(NULLIF(l.name,''),NULLIF(l.title,''),l.session),
		l.archived,l.version,a.reason FROM session_lifecycle l JOIN session_auto_archive a
		ON a.key=l.key AND a.version=l.version WHERE l.archived>0 AND l.archived>=?`, from.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActivityLog{}
	for rows.Next() {
		var id, machine, session, reason string
		var atms, version int64
		if err := rows.Scan(&id, &machine, &session, &atms, &version, &reason); err != nil {
			return nil, err
		}
		at := time.UnixMilli(atms)
		item := activityBase(fmt.Sprintf("src_archive_%s_%d", id, version), at, "auto", "auto_archive")
		item.Machine, item.Session, item.Summary = orStr(machine, "hub"), session, fmt.Sprintf("闲置会话 %s 已自动归档（可随时恢复）", session)
		item.Surfaced, item.RefID = "仅留痕（无需 Duomu 处理）", fmt.Sprintf("%s:%d", id, version)
		item.Detail = map[string]string{"source": "闲置会话自动归档", "action": "移入归档，不删除会话", "basis": "会话状态与同版本自动归档核查记录", "raw": reason}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (sp *Super) projectAttentionLogs(window *attentionWindowEntries) []ActivityLog {
	items := []ActivityLog{}
	for _, e := range window.byID {
		if e.Removed {
			continue
		}
		if isCollieDialogAt(e, window.from, window.to) {
			choice := ""
			if e.Ask.Done != nil {
				choice = e.Ask.Done.Choice
			}
			session := displayRouterActor(e.Ref)
			item := activityBase("src_dialog_"+e.ID, e.Ask.Done.At, "saved", "quiet_ask")
			item.FirstAt, item.Severity, item.Machine, item.Session = e.At, "ok", orStr(e.Machine, "hub"), session
			item.Summary = fmt.Sprintf("替 %s 完成终端确认：%s", session, choice)
			item.Surfaced, item.RefID = "计入「节省的注意力 → 静默代答」", e.ID
			item.Detail = map[string]string{"source": "Duomu 代答的终端确认", "action": "自动选择「" + choice + "」", "basis": "对话记录中的窗格、选项、答案与作答时间", "raw": strings.Join(e.Ask.Choices, " / "), "pane": e.Ask.Pane, "sig": e.Ask.Sig}
			items = append(items, item)
		}
		if isSilentAckAt(e, window.from, window.to) {
			item := activityBase("src_ack_"+e.ID, e.At, "saved", "silent_ack")
			item.Severity, item.Machine, item.Session = "info", "hub", mainThread
			item.Summary = "安静消化你的消息「" + clip(e.Text, 80) + "」，未多发回复打扰"
			item.Surfaced, item.RefID = "计入「节省的注意力 → 安静回执」", e.ID
			item.Detail = map[string]string{"source": "安静模式", "action": "保留上下文，不输出冗余确认", "basis": "原消息与安静回执标记；追问撤回时同步消失", "raw": e.Text, "topic": e.Topic}
			items = append(items, item)
		}
	}
	for _, task := range window.closedTasks {
		title, path := sp.activityTaskTitle(task.Path)
		item := activityBase("src_task_"+task.Path, task.ClosedAt, "saved", "task_done")
		item.ID = fmt.Sprintf("src_task_%s_%d", task.Path, task.ClosedAt.Unix())
		item.Severity, item.Session, item.Summary = "ok", task.Worker, fmt.Sprintf("任务「%s」已完成并自动结案", title)
		item.Surfaced, item.RefID = "计入「节省的注意力 → 已结案任务」", item.ID
		item.Detail = map[string]string{"source": "任务跟进", "action": "任务完成并结案", "basis": "结案记录与任务文件标题；文件缺失时使用任务名", "raw": path}
		items = append(items, item)
	}
	return items
}

func (sp *Super) activityTaskTitle(path string) (title, resolvedPath string) {
	resolvedPath = path
	body, err := os.ReadFile(filepath.Join(sp.memDir(), path))
	if err != nil {
		resolvedPath = taskArchivePath(path)
		body, err = os.ReadFile(filepath.Join(sp.memDir(), resolvedPath))
	}
	if err != nil {
		return strings.TrimSuffix(filepath.Base(path), ".md"), path
	}
	return completedTaskTitle(path, string(body)), resolvedPath
}
