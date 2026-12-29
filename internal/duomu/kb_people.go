package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
)

// Batch B4 people pipeline link relations and bounds.
const (
	kbLinkParticipates = "participates"
	kbLinkMember       = "member"
	kbPersonMaxTags    = 6
	kbBackfillB4B5Key  = "kb_backfill_b4b5_v1"
)

// kbCompressedPerson is one person entry returned by the compress schema.
type kbCompressedPerson struct {
	Name string `json:"name"`
	Note string `json:"note"`
}

type kbPersonHandle struct {
	Source string `json:"source"`
	Hash   string `json:"hash"`
}

type kbPersonHandlesFile struct {
	Handles []kbPersonHandle `json:"handles"`
}

// hashHandle derives a local HMAC-SHA256 digest of a sender identity so raw
// platform user IDs never appear in KB tables, handles.json, search or prompts.
func (s *kbStore) hashHandle(source, senderID string) (string, error) {
	key, err := s.handlesKey()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(source))
	mac.Write([]byte{0})
	mac.Write([]byte(senderID))
	return hex.EncodeToString(mac.Sum(nil))[:32], nil
}

func kbPersonHandlesPath(personID string) string {
	return "people/" + kbSafeID(personID) + "/handles.json"
}

func (s *kbStore) recordPersonHandle(personID, source, handleHash string) error {
	if s == nil || personID == "" || handleHash == "" {
		return nil
	}
	rel := kbPersonHandlesPath(personID)
	var file kbPersonHandlesFile
	if err := s.readJSON(rel, &file); err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, h := range file.Handles {
		if h.Source == source && h.Hash == handleHash {
			return nil
		}
	}
	file.Handles = append(file.Handles, kbPersonHandle{Source: source, Hash: handleHash})
	return s.writeJSON(rel, file)
}

var (
	kbBotNameSuffixes = []string{
		"助手", "助理", "管家", "机器人", "小助手",
		"通知", "消息通知", "报警", "告警", "巡检", "提醒",
		"监控", "广播", "播报", "推送", "总表", "项目管理", "客服",
	}
	kbBotNameContains = []string{
		"oncall", "平台报警", "消息通知", "定期提醒", "自动提醒", "自动通知",
		"webhook", "noreply", "no-reply", "notifier", "daemon",
	}
	kbBotTokenRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])bot(?:$|[^a-z0-9])|[\p{Han}]bot$`)
)

// kbIsLikelyBotName reports whether a sender display name matches structural
// patterns of bots, automated assistants, or system notification accounts.
func kbIsLikelyBotName(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	for _, sub := range kbBotNameContains {
		if strings.Contains(low, sub) {
			return true
		}
	}
	for _, suf := range kbBotNameSuffixes {
		if strings.HasSuffix(s, suf) {
			return true
		}
	}
	return kbBotTokenRe.MatchString(s)
}

func kbEligiblePersonEvent(ev kbEvent) bool {
	if ev.IsDoc || ev.Mine {
		return false
	}
	if ev.HumanSender != nil && !*ev.HumanSender {
		return false
	}
	if ev.ChatKind == "bot" || ev.ChatKind == "official" {
		return false
	}
	if strings.TrimSpace(ev.SenderID) == "" || strings.TrimSpace(ev.Sender) == "" {
		return false
	}
	return !kbIsLikelyBotName(ev.Sender)
}

// kbGenericPersonNotes are low-signal labels that describe mere presence in a
// chat rather than a concrete role, responsibility, or collaboration with the user.
var kbGenericPersonNotes = map[string]bool{
	"群成员": true, "群里成员": true, "群内成员": true, "群友": true, "群内发言": true,
	"群里发言": true, "群里发言人": true, "发言人": true, "参与者": true, "讨论成员": true,
	"团队成员": true, "项目成员": true, "相关人员": true, "相关同学": true, "同事": true,
	"同学": true, "成员": true, "群成员之一": true, "会话参与者": true, "聊天参与者": true,
	"未知": true, "无": true, "不详": true, "暂无": true,
	"groupmember": true, "member": true, "participant": true, "colleague": true,
	"teammate": true, "speaker": true, "unknown": true, "none": true,
}

func kbIsGenericPersonNote(note string) bool {
	trimmed := strings.TrimSpace(note)
	if trimmed == "" {
		return true
	}
	norm := kbNormName(trimmed)
	if norm == "" || len([]rune(norm)) < 2 {
		return true
	}
	return kbGenericPersonNotes[norm]
}

// upsertIngestPersonTx deterministically creates or refreshes a person entity
// from a chat sender using only the HMAC-hashed handle. New profiles are only
// created on ingest for direct 1-on-1 collaboration (dm); passive group-chat
// senders only create a profile when compression identifies a clear role or
// responsibility. Existing person profiles are never deleted and still update.
func (in *kbIngest) upsertIngestPersonTx(tx *sql.Tx, ev kbEvent, chatID, handleHash string, now int64) (string, error) {
	if !kbEligiblePersonEvent(ev) || handleHash == "" || chatID == "" {
		return "", nil
	}
	personID := "auto-person-" + handleHash
	var existingStatus string
	err := tx.QueryRow(`SELECT status FROM kb_objects WHERE object_id=?`, personID).Scan(&existingStatus)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if exists && existingStatus == kbObjectTrashed {
		return "", nil
	}
	if !exists && ev.ChatKind != "dm" {
		return "", nil
	}
	path, err := kbDerivedObjectPath(kbKindPerson, personID)
	if err != nil {
		return "", err
	}
	displayName := clip(strings.TrimSpace(ev.Sender), 80)
	if _, err := tx.Exec(`INSERT INTO kb_objects
		(object_id, kind, path, title, private, last_seen_at, updated_at)
		VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO UPDATE SET
		title=CASE WHEN kb_objects.pinned=0 AND excluded.title<>'' THEN excluded.title ELSE kb_objects.title END,
		last_seen_at=MAX(kb_objects.last_seen_at, excluded.last_seen_at),
		updated_at=excluded.updated_at
		WHERE kb_objects.status<>?`,
		personID, kbKindPerson, path, displayName, now, now, kbObjectTrashed); err != nil {
		return "", err
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT status<>'trashed' AND sensitive=0 FROM kb_objects WHERE object_id=?`, personID).Scan(&eligible); err != nil {
		return "", err
	}
	if !eligible {
		return "", nil
	}
	if _, err := tx.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET
		last_seen_at=MAX(kb_provenance.last_seen_at, excluded.last_seen_at)`,
		personID, ev.Source, ev.Ref, "sender:"+handleHash, now, now); err != nil {
		return "", err
	}
	excluded, err := kbLinkPairExcluded(tx, personID, chatID)
	if err != nil || excluded {
		return personID, err
	}
	// Bidirectional person <-> chat links.
	if _, err := kbInsertGeneratedLink(context.Background(), tx, personID, chatID, ""); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?)`,
		chatID, personID, kbLinkParticipates, kbLinkActive, kbWriterPipeline, "", now); err != nil {
		return "", err
	}
	// Link this person bidirectionally to any active project already linked to chatID.
	rows, err := tx.Query(`SELECT DISTINCT o.object_id FROM kb_links l
		JOIN kb_objects o ON o.object_id=l.from_id
		WHERE l.to_id=? AND l.relation=? AND l.state=? AND o.kind=? AND o.status=?`,
		chatID, kbDerivedLinkRelation, kbLinkActive, kbKindProject, kbObjectActive)
	if err != nil {
		return "", err
	}
	var projIDs []string
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			rows.Close()
			return "", err
		}
		projIDs = append(projIDs, pid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, projID := range projIDs {
		if err := kbLinkPersonProjectTx(tx, personID, projID, now); err != nil {
			return "", err
		}
	}
	return personID, nil
}

func kbLinkPersonProjectTx(tx *sql.Tx, personID, projectID string, now int64) error {
	if personID == "" || projectID == "" {
		return nil
	}
	excluded, err := kbLinkPairExcluded(tx, personID, projectID)
	if err != nil || excluded {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?)`,
		personID, projectID, kbLinkMember, kbLinkActive, kbWriterPipeline, "", now); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?)`,
		projectID, personID, kbLinkMember, kbLinkActive, kbWriterPipeline, "", now)
	return err
}

// kbChatPeopleIDs returns active person object IDs linked to chatID.
func kbChatPeopleIDs(q kbQuerier, chatID string) ([]string, error) {
	rows, err := q.Query(`SELECT DISTINCT o.object_id FROM kb_objects o
		JOIN kb_links l ON (
			(l.from_id=o.object_id AND l.to_id=? AND l.relation=?) OR
			(l.from_id=? AND l.to_id=o.object_id AND l.relation=?)
		)
		WHERE o.kind=? AND o.status=? AND o.sensitive=0 AND l.state=?
		ORDER BY o.object_id`,
		chatID, kbDerivedLinkRelation, chatID, kbLinkParticipates, kbKindPerson, kbObjectActive, kbLinkActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// kbLinkChatPeopleToProjectTx links every active participant of chatID to
// projectID bidirectionally with relation="member".
func kbLinkChatPeopleToProjectTx(ctx context.Context, tx *sql.Tx, chatID, projectID string, now int64) ([]string, error) {
	if chatID == "" || projectID == "" {
		return nil, nil
	}
	people, err := kbChatPeopleIDs(tx, chatID)
	if err != nil {
		return nil, err
	}
	for _, pid := range people {
		if err := kbLinkPersonProjectTx(tx, pid, projectID, now); err != nil {
			return nil, err
		}
	}
	return people, nil
}

func kbImportanceRank(imp string) int {
	switch strings.ToUpper(strings.TrimSpace(imp)) {
	case "P0":
		return 0
	case "P1":
		return 1
	case "P2":
		return 2
	case "P3":
		return 3
	default:
		return 4
	}
}

func kbPromptKindTx(q kbQuerier, obj *kbObject) string {
	if obj == nil {
		return "doc"
	}
	if obj.Kind != kbKindChat && obj.Kind != kbKindDoc {
		return obj.Kind
	}
	// Hit kb_outbox_source_ref_status via DISTINCT (source, ref) from kb_provenance
	// (avoiding N*N join multiplication on active chats) and pick the latest event.
	rows, err := q.Query(`SELECT p.payload_json FROM kb_outbox p
		WHERE (p.source, p.ref) IN (SELECT DISTINCT source, ref FROM kb_provenance WHERE object_id=?)
			AND p.`+storedOutboxClause+`
		ORDER BY p.created_at DESC
		LIMIT 1`, obj.ID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err == nil {
				var ev kbEvent
				if json.Unmarshal([]byte(raw), &ev) == nil {
					if obj.Kind == kbKindDoc {
						if ev.ChatKind == "pr" || ev.ChatKind == "issue" {
							return ev.ChatKind
						}
						return "doc"
					}
					switch ev.ChatKind {
					case "group", "bot", "dm":
						return ev.ChatKind
					}
				}
			}
		}
	}
	if obj.Kind == kbKindDoc {
		return "doc"
	}
	return "dm"
}

// syncChatPeopleScoresTx propagates compressed chat importance/relevance/tags
// onto linked people: DM chats sync directly to their counterpart, while group
// chats lift unset/lower member scores without overriding locked fields.
func (in *kbIngest) syncChatPeopleScoresTx(ctx context.Context, tx *sql.Tx, chat *kbObject, chatMeta kbEntityMeta, now int64) ([]string, error) {
	if chat == nil || chat.Kind != kbKindChat {
		return nil, nil
	}
	people, err := kbChatPeopleIDs(tx, chat.ID)
	if err != nil || len(people) == 0 {
		return people, err
	}
	kind := kbPromptKindTx(tx, chat)
	isDM := kind == "dm"
	for _, pid := range people {
		meta, err := loadKBEntityMeta(tx, pid)
		if err != nil {
			return nil, err
		}
		changed := false
		if isDM {
			if !meta.isLocked("importance") && chatMeta.Importance != "" && meta.Importance != chatMeta.Importance {
				meta.Importance = chatMeta.Importance
				changed = true
			}
			if !meta.isLocked("relevance") && meta.Relevance != chatMeta.Relevance {
				meta.Relevance = chatMeta.Relevance
				changed = true
			}
			if !meta.isLocked("tags") && len(chatMeta.Tags) > 0 {
				tags := kbAddUnique(nil, chatMeta.Tags...)
				if len(tags) > kbPersonMaxTags {
					tags = tags[:kbPersonMaxTags]
				}
				meta.Tags = tags
				changed = true
			}
		} else {
			groupImp := chatMeta.Importance
			if groupImp == "P0" {
				groupImp = "P1"
			}
			if !meta.isLocked("importance") && groupImp != "" && kbImportanceRank(groupImp) < kbImportanceRank(meta.Importance) {
				meta.Importance = groupImp
				changed = true
			}
			if !meta.isLocked("relevance") && chatMeta.Relevance > meta.Relevance {
				meta.Relevance = chatMeta.Relevance
				changed = true
			}
			if !meta.isLocked("tags") && len(chatMeta.Tags) > 0 {
				merged := kbAddUnique(meta.Tags, chatMeta.Tags...)
				if len(merged) > kbPersonMaxTags {
					merged = merged[:kbPersonMaxTags]
				}
				if len(merged) != len(meta.Tags) {
					meta.Tags = merged
					changed = true
				}
			}
		}
		if changed {
			meta.UpdatedAt = now
			if err := saveKBEntityMetaTx(tx, meta); err != nil {
				return nil, err
			}
		}
	}
	return people, nil
}

// writePersonSummary deterministically assembles people/<id>/summary.md from
// structured KB data (no model call) and updates the person FTS index.
func (in *kbIngest) writePersonSummary(personID string) error {
	if in == nil || in.engine == nil || personID == "" {
		return nil
	}
	db := in.engine.db
	obj, err := (&kbObjectStore{db: db}).get(personID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if obj.Kind != kbKindPerson || obj.Status == kbObjectTrashed || obj.Sensitive {
		return nil
	}
	meta, err := loadKBEntityMeta(db, personID)
	if err != nil {
		return err
	}
	pinned := ""
	if note, noteErr := in.engine.store.readNote(personID); noteErr == nil {
		pinned = strings.TrimSpace(note)
	}

	// Linked active projects.
	type projRef struct{ id, title string }
	projRows, err := db.Query(`SELECT DISTINCT o.object_id, o.title FROM kb_links l
		JOIN kb_objects o ON o.object_id = CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
		WHERE (l.from_id=? OR l.to_id=?) AND l.relation=? AND l.state=?
			AND o.kind=? AND o.status=?
		ORDER BY o.updated_at DESC, o.object_id`,
		personID, personID, personID, kbLinkMember, kbLinkActive, kbKindProject, kbObjectActive)
	if err != nil {
		return err
	}
	var projects []projRef
	for projRows.Next() {
		var pr projRef
		if err := projRows.Scan(&pr.id, &pr.title); err != nil {
			projRows.Close()
			return err
		}
		projects = append(projects, pr)
	}
	projRows.Close()
	if err := projRows.Err(); err != nil {
		return err
	}

	// Linked active chats.
	type chatRef struct {
		id, title, path, oneLine, kind string
	}
	chatRows, err := db.Query(`SELECT DISTINCT o.object_id, o.title, o.path, COALESCE(m.one_line,'')
		FROM kb_links l
		JOIN kb_objects o ON o.object_id = CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
		LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE (
			(l.from_id=? AND l.relation=?) OR
			(l.to_id=? AND l.relation=?)
		) AND l.state=? AND o.kind=? AND o.status=? AND o.sensitive=0
		ORDER BY o.last_seen_at DESC, o.object_id`,
		personID, personID, kbDerivedLinkRelation, personID, kbLinkParticipates, kbLinkActive, kbKindChat, kbObjectActive)
	if err != nil {
		return err
	}
	var chats []chatRef
	for chatRows.Next() {
		var ch chatRef
		if err := chatRows.Scan(&ch.id, &ch.title, &ch.path, &ch.oneLine); err != nil {
			chatRows.Close()
			return err
		}
		chats = append(chats, ch)
	}
	chatRows.Close()
	if err := chatRows.Err(); err != nil {
		return err
	}
	for i := range chats {
		chats[i].kind = kbPromptKindTx(db, &kbObject{ID: chats[i].id, Kind: kbKindChat})
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", obj.Title)
	if pinned != "" {
		fmt.Fprintf(&b, "## 已确认的事实\n%s\n\n", pinned)
	}
	if meta.Note != "" {
		fmt.Fprintf(&b, "%s\n\n", meta.Note)
	}
	if meta.Importance != "" {
		fmt.Fprintf(&b, "重要级 %s · 与我相关性 %d", meta.Importance, meta.Relevance)
		if len(meta.Tags) > 0 {
			fmt.Fprintf(&b, " · %s", strings.Join(meta.Tags, " "))
		}
		b.WriteString("\n\n")
	}
	if len(projects) > 0 {
		b.WriteString("## 项目\n")
		for _, pr := range projects {
			fmt.Fprintf(&b, "- %s\n", pr.title)
		}
		b.WriteString("\n")
	}
	if len(chats) > 0 {
		b.WriteString("## 会话\n")
		for _, ch := range chats {
			oneLine := strings.TrimSpace(ch.oneLine)
			if ch.kind == "group" {
				// Keep group progress on the chat rather than duplicating onto every member.
				oneLine = ""
			}
			if oneLine != "" {
				fmt.Fprintf(&b, "- %s — %s\n", ch.title, oneLine)
			} else {
				fmt.Fprintf(&b, "- %s\n", ch.title)
			}
		}
		b.WriteString("\n")
	}
	for _, ch := range chats {
		if ch.kind != "dm" {
			continue
		}
		sumPath := summaryPathFor(&kbObject{ID: ch.id, Kind: kbKindChat, Path: ch.path})
		raw, readErr := in.engine.store.readText(sumPath)
		if readErr != nil {
			continue
		}
		sum := strings.TrimSpace(string(raw))
		if sum == "" {
			continue
		}
		sum = strings.TrimPrefix(sum, "# "+ch.title+"\n\n")
		fmt.Fprintf(&b, "## 和我的私聊\n%s\n", sum)
	}

	content := b.String()
	if err := in.engine.store.writeText(summaryPathFor(obj), content); err != nil {
		return err
	}
	doc := searchDoc{
		DocID:     "kb:" + kbKindPerson + ":" + obj.ID,
		Kind:      searchKindKB,
		Title:     obj.Title,
		Body:      truncateUTF8Bytes(content, kbAggregateMaxBytes),
		TS:        in.engine.clock().Unix(),
		RouteJSON: kbRouteJSON(obj, kbEvent{}),
	}.withHash()
	return upsertSearchDoc(db, doc)
}

type kbSenderIdentity struct {
	Source   string
	SenderID string
	Name     string
}

// kbChatSenders indexes non-self senders with a non-empty SenderID from the
// archived messages of a conversation so compress people notes can bind to a
// hashed person identity without inventing handles.
func kbChatSenders(q kbQuerier, sourceID string) (map[string]kbSenderIdentity, error) {
	events, err := storedKBEventsForObject(q, sourceID)
	if err != nil {
		return nil, err
	}
	byNorm := map[string]kbSenderIdentity{}
	for _, ev := range events {
		if !kbEligiblePersonEvent(ev) {
			continue
		}
		sid := strings.TrimSpace(ev.SenderID)
		name := strings.TrimSpace(ev.Sender)
		norm := kbNormName(name)
		if norm == "" {
			continue
		}
		byNorm[norm] = kbSenderIdentity{Source: ev.Source, SenderID: sid, Name: name}
	}
	return byNorm, nil
}

type kbPendingHandleWrite struct {
	personID   string
	source     string
	handleHash string
}

// applyKBCompressPeopleTx upserts person objects for compress people entries
// that match an archived sender in source, storing only the HMAC-hashed handle.
// Omitted people retain their contributions: compression only sees one window.
func (in *kbIngest) applyKBCompressPeopleTx(ctx context.Context, tx *sql.Tx, source *kbObject, inputHash string, people []kbCompressedPerson) ([]kbPendingHandleWrite, error) {
	if len(people) == 0 || source == nil || source.Kind != kbKindChat {
		return nil, nil
	}
	senders, err := kbChatSenders(tx, source.ID)
	if err != nil {
		return nil, err
	}
	if len(senders) == 0 {
		return nil, nil
	}
	now := in.engine.clock().Unix()
	var handleWrites []kbPendingHandleWrite
	seen := map[string]bool{}
	for _, item := range people {
		name := strings.TrimSpace(item.Name)
		note := kbOneLine(item.Note)
		if name == "" || note == "" || kbIsLikelyBotName(name) {
			continue
		}
		norm := kbNormName(name)
		sender, ok := senders[norm]
		if !ok {
			continue
		}
		handleHash, err := in.engine.store.hashHandle(sender.Source, sender.SenderID)
		if err != nil {
			return nil, err
		}
		personID := "auto-person-" + handleHash
		if seen[personID] {
			continue
		}
		var existingStatus string
		existsErr := tx.QueryRowContext(ctx, `SELECT status FROM kb_objects WHERE object_id=?`, personID).Scan(&existingStatus)
		exists := existsErr == nil
		if existsErr != nil && !errors.Is(existsErr, sql.ErrNoRows) {
			return nil, existsErr
		}
		if exists && existingStatus == kbObjectTrashed {
			continue
		}
		genericNote := kbIsGenericPersonNote(note)
		if !exists && genericNote {
			continue
		}
		seen[personID] = true
		path, err := kbDerivedObjectPath(kbKindPerson, personID)
		if err != nil {
			return nil, err
		}
		displayName := clip(sender.Name, 80)
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
			(object_id, kind, path, title, private, last_seen_at, updated_at)
			VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO UPDATE SET
			title=CASE WHEN kb_objects.title='' THEN excluded.title ELSE kb_objects.title END,
			last_seen_at=MAX(kb_objects.last_seen_at, excluded.last_seen_at),
			updated_at=excluded.updated_at
			WHERE kb_objects.status<>?`,
			personID, kbKindPerson, path, displayName, now, now, kbObjectTrashed); err != nil {
			return nil, err
		}
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT status<>'trashed' AND sensitive=0
			FROM kb_objects WHERE object_id=?`, personID).Scan(&eligible); err != nil || !eligible {
			if err != nil {
				return nil, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
			VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET
			last_seen_at=MAX(kb_provenance.last_seen_at, excluded.last_seen_at)`,
			personID, sender.Source, source.ID, "sender:"+handleHash, now, now); err != nil {
			return nil, err
		}
		excluded, err := kbLinkPairExcluded(tx, personID, source.ID)
		if err != nil {
			return nil, err
		}
		if excluded {
			continue
		}
		if _, err := kbInsertGeneratedLink(ctx, tx, personID, source.ID, note); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES(?,?,?,?,?,?,?)`,
			source.ID, personID, kbLinkParticipates, kbLinkActive, kbWriterPipeline, "", now); err != nil {
			return nil, err
		}
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
			personID, source.ID, kbDerivedLinkRelation).Scan(&state); err != nil || state != kbLinkActive {
			if err != nil {
				return nil, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_generated(node_id, source_id, input_hash, body, points)
			VALUES(?,?,?,?,?) ON CONFLICT(node_id, source_id) DO UPDATE SET
			input_hash=excluded.input_hash, body=excluded.body, points=''`,
			personID, source.ID, inputHash, note, ""); err != nil {
			return nil, err
		}
		meta, err := loadKBEntityMeta(tx, personID)
		if err != nil {
			return nil, err
		}
		if !meta.isLocked("note") && !genericNote {
			meta.Note = note
		}
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, err
		}
		// Link qualified person bidirectionally to any active project already linked to source.
		projRows, err := tx.QueryContext(ctx, `SELECT DISTINCT o.object_id FROM kb_links l
			JOIN kb_objects o ON o.object_id=l.from_id
			WHERE l.to_id=? AND l.relation=? AND l.state=? AND o.kind=? AND o.status=?`,
			source.ID, kbDerivedLinkRelation, kbLinkActive, kbKindProject, kbObjectActive)
		if err != nil {
			return nil, err
		}
		var projIDs []string
		for projRows.Next() {
			var pid string
			if err := projRows.Scan(&pid); err != nil {
				projRows.Close()
				return nil, err
			}
			projIDs = append(projIDs, pid)
		}
		projRows.Close()
		if err := projRows.Err(); err != nil {
			return nil, err
		}
		for _, projID := range projIDs {
			if err := kbLinkPersonProjectTx(tx, personID, projID, now); err != nil {
				return nil, err
			}
		}
		doc := searchDoc{
			DocID: "kb:generated:" + source.ID + ":" + personID, Kind: searchKindKB,
			Title: displayName, Body: note, TS: now,
			RouteJSON: kbRouteJSON(&kbObject{ID: personID, Kind: kbKindPerson}, kbEvent{}),
		}.withHash()
		if err := upsertSearchDoc(tx, doc); err != nil {
			return nil, err
		}
		handleWrites = append(handleWrites, kbPendingHandleWrite{
			personID: personID, source: sender.Source, handleHash: handleHash,
		})
	}
	return handleWrites, nil
}

// backfillPeopleFromStoredOutbox scans already-archived chat messages and
// deterministically materializes person objects, bidirectional links, hashed
// handles, and person summaries without invoking any model.
func (in *kbIngest) backfillPeopleFromStoredOutbox() (int, error) {
	if in == nil || in.engine == nil {
		return 0, nil
	}
	db := in.engine.db
	rows, err := db.Query(`SELECT DISTINCT o.object_id FROM kb_objects o
		WHERE o.kind=? AND o.status=? AND o.sensitive=0
		ORDER BY o.object_id`, kbKindChat, kbObjectActive)
	if err != nil {
		return 0, err
	}
	var chatIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		chatIDs = append(chatIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(chatIDs) == 0 {
		return 0, nil
	}
	now := in.engine.clock().Unix()
	touched := map[string]bool{}
	var handles []kbPendingHandleWrite
	for _, chatID := range chatIDs {
		events, err := storedKBEventsForObject(db, chatID)
		if err != nil {
			return 0, err
		}
		// Deduplicate senders per chat before opening a transaction.
		type senderRec struct {
			ev   kbEvent
			hash string
		}
		seenSender := map[string]senderRec{}
		for _, ev := range events {
			if !kbEligiblePersonEvent(ev) {
				continue
			}
			key := ev.Source + "\x00" + strings.TrimSpace(ev.SenderID)
			if _, ok := seenSender[key]; ok {
				continue
			}
			h, err := in.engine.store.hashHandle(ev.Source, strings.TrimSpace(ev.SenderID))
			if err != nil {
				return 0, err
			}
			seenSender[key] = senderRec{ev: ev, hash: h}
		}
		if len(seenSender) == 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return 0, err
		}
		for _, rec := range seenSender {
			ts := now
			if !rec.ev.At.IsZero() {
				ts = rec.ev.At.Unix()
			}
			pid, err := in.upsertIngestPersonTx(tx, rec.ev, chatID, rec.hash, ts)
			if err != nil {
				tx.Rollback()
				return 0, err
			}
			if pid != "" {
				touched[pid] = true
				handles = append(handles, kbPendingHandleWrite{personID: pid, source: rec.ev.Source, handleHash: rec.hash})
			}
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
	}
	for _, hw := range handles {
		if err := in.engine.store.recordPersonHandle(hw.personID, hw.source, hw.handleHash); err != nil {
			log.Printf("knowledge-base: backfill person handle %s: %v", hw.personID, err)
		}
	}
	for pid := range touched {
		if err := in.writePersonSummary(pid); err != nil {
			log.Printf("knowledge-base: backfill person summary %s: %v", pid, err)
		}
	}
	return len(touched), nil
}

// backfillB4B5Once runs the deterministic one-time people and Feishu items
// backfill on existing archives so upgrades surface people and docs without
// calling any model. Called during bringUp (while status is kbStatusStarting),
// so it guards on initialization rather than e.isOn().
func (e *kbEngine) backfillB4B5Once() error {
	if e == nil || e.db == nil || e.ingest == nil {
		return nil
	}
	done, err := kbKVString(e.db, kbBackfillB4B5Key)
	if err != nil || done != "" {
		return err
	}
	if _, err := e.ingest.backfillPeopleFromStoredOutbox(); err != nil {
		return err
	}
	if _, err := e.ingest.backfillItemsFromStoredOutbox(); err != nil {
		return err
	}
	return kbPutKV(e.db, kbBackfillB4B5Key, e.clock().Unix())
}

// purgeNonHumanPeople soft-deletes (moves to trash) bot/app/system accounts
// previously recorded as people so they stay recoverable via Trash, while
// skipping any person that is pinned, has user notes, or has user-owned links.
func (in *kbIngest) purgeNonHumanPeople() (int, error) {
	if in == nil || in.engine == nil || in.engine.db == nil {
		return 0, nil
	}
	db := in.engine.db
	botPersonIDs := map[string]bool{}

	pRows, err := db.Query(`SELECT object_id, title FROM kb_objects WHERE kind=? AND status<>'trashed'`, kbKindPerson)
	if err != nil {
		return 0, err
	}
	for pRows.Next() {
		var id, title string
		if err := pRows.Scan(&id, &title); err != nil {
			pRows.Close()
			return 0, err
		}
		if kbIsLikelyBotName(title) {
			botPersonIDs[id] = true
		}
	}
	pRows.Close()
	if err := pRows.Err(); err != nil {
		return 0, err
	}

	oRows, err := db.Query(`SELECT payload_json FROM kb_outbox WHERE status IN ('stored','done')`)
	if err != nil {
		return 0, err
	}
	type senderKey struct{ source, senderID string }
	type senderStats struct {
		total, cards int
		flaggedBot   bool
	}
	stats := map[senderKey]*senderStats{}
	for oRows.Next() {
		var raw string
		if err := oRows.Scan(&raw); err != nil {
			oRows.Close()
			return 0, err
		}
		var ev kbEvent
		if json.Unmarshal([]byte(raw), &ev) != nil || ev.Mine {
			continue
		}
		sid := strings.TrimSpace(ev.SenderID)
		if sid == "" {
			continue
		}
		k := senderKey{ev.Source, sid}
		st := stats[k]
		if st == nil {
			st = &senderStats{}
			stats[k] = st
		}
		st.total++
		if ev.View != nil && ev.View.Kind == "card" {
			st.cards++
		}
		if (ev.HumanSender != nil && !*ev.HumanSender) || ev.ChatKind == "bot" || ev.ChatKind == "official" || kbIsLikelyBotName(ev.Sender) {
			st.flaggedBot = true
		}
	}
	oRows.Close()
	if err := oRows.Err(); err != nil {
		return 0, err
	}
	for k, st := range stats {
		if !st.flaggedBot && !(st.total >= 10 && st.cards == st.total) {
			continue
		}
		h, err := in.engine.store.hashHandle(k.source, k.senderID)
		if err != nil {
			return 0, fmt.Errorf("hash handle for %s: %w", k.source, err)
		}
		if h != "" {
			botPersonIDs["auto-person-"+h] = true
		}
	}

	now := in.engine.clock().Unix()
	trashed := 0
	for id := range botPersonIDs {
		obj, err := (&kbObjectStore{db: db}).get(id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return trashed, err
		}
		if obj.Kind != kbKindPerson || obj.Status == kbObjectTrashed {
			continue
		}
		if obj.Pinned {
			continue
		}
		var hasNote int
		if err := db.QueryRow(`SELECT 1 FROM kb_note_owners WHERE object_id=? LIMIT 1`, id).Scan(&hasNote); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return trashed, err
		}
		noteText, err := in.engine.store.readNote(id)
		if err != nil {
			return trashed, fmt.Errorf("read note for %s: %w", id, err)
		}
		if strings.TrimSpace(noteText) != "" {
			continue
		}
		var hasUserLink int
		if err := db.QueryRow(`SELECT 1 FROM kb_links WHERE (from_id=? OR to_id=?) AND holder='user' LIMIT 1`, id, id).Scan(&hasUserLink); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return trashed, err
		}
		tx, err := db.Begin()
		if err != nil {
			return trashed, err
		}
		docID := "kb:" + kbKindPerson + ":" + id
		genPat := "kb:generated:%:" + kbEscapeLike(id)
		_, err = tx.Exec(`UPDATE kb_objects SET status=?, deleted_at=?, updated_at=? WHERE object_id=? AND status<>?`,
			kbObjectTrashed, now, now, id, kbObjectTrashed)
		if err == nil {
			_, err = tx.Exec(`INSERT INTO kb_entity_meta(object_id, note, updated_at) VALUES(?, '非人物', ?)
				ON CONFLICT(object_id) DO UPDATE SET
				note=CASE WHEN trim(kb_entity_meta.note)='' THEN '非人物' ELSE kb_entity_meta.note END,
				updated_at=excluded.updated_at`, id, now)
		}
		if err == nil {
			_, err = tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id=? OR doc_id LIKE ? ESCAPE '\')`, docID, genPat)
		}
		if err == nil {
			_, err = tx.Exec(`DELETE FROM search_docs WHERE doc_id=? OR doc_id LIKE ? ESCAPE '\'`, docID, genPat)
		}
		if err != nil {
			tx.Rollback()
			return trashed, err
		}
		if err := tx.Commit(); err != nil {
			return trashed, err
		}
		trashed++
	}
	return trashed, nil
}
