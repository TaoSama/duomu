package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Whether the inbox badge may count a row of ext_convs, before and after a change.
const (
	inboxCountedOld = `(COALESCE(json_extract(OLD.data,'$.unread'),0) > 0
    AND NOT COALESCE(json_extract(OLD.data,'$.muted'),0) AND NOT COALESCE(json_extract(OLD.data,'$.folded'),0)
    AND COALESCE(json_extract(OLD.data,'$.doc_alias'),'') = '')`
	inboxCountedNew = `(COALESCE(json_extract(NEW.data,'$.unread'),0) > 0
    AND NOT COALESCE(json_extract(NEW.data,'$.muted'),0) AND NOT COALESCE(json_extract(NEW.data,'$.folded'),0)
    AND COALESCE(json_extract(NEW.data,'$.doc_alias'),'') = '')`
)

// Counts every time a chat becomes unread or read. Comparing the unread chats
// from one look to the next would miss one read and unread again in between.
const inboxUnreadChangeSchema = `
INSERT OR IGNORE INTO inbox_list_revision VALUES (2, 0);
CREATE TRIGGER IF NOT EXISTS inbox_unread_conv_insert AFTER INSERT ON ext_convs
WHEN ` + inboxCountedNew + ` BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 2;
END;
CREATE TRIGGER IF NOT EXISTS inbox_unread_conv_update AFTER UPDATE ON ext_convs
WHEN ` + inboxCountedOld + ` <> ` + inboxCountedNew + ` BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 2;
END;
CREATE TRIGGER IF NOT EXISTS inbox_unread_conv_delete AFTER DELETE ON ext_convs
WHEN ` + inboxCountedOld + ` BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 2;
END;
`

// Invalidate on committed changes, including batch intake, reply transactions
// and retention deletes. Row 1 holds the generation.
const inboxListChangeSchema = `
CREATE TABLE IF NOT EXISTS inbox_list_revision (id INTEGER PRIMARY KEY, rev INTEGER NOT NULL);
INSERT OR IGNORE INTO inbox_list_revision VALUES (1, 0);
CREATE TRIGGER IF NOT EXISTS inbox_list_conv_insert AFTER INSERT ON ext_convs BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_conv_update AFTER UPDATE ON ext_convs
WHEN OLD.data IS NOT NEW.data BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_conv_delete AFTER DELETE ON ext_convs BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_out_insert AFTER INSERT ON ext_outbox BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_out_update AFTER UPDATE ON ext_outbox
WHEN OLD.data IS NOT NEW.data BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_out_delete AFTER DELETE ON ext_outbox BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_personal_insert AFTER INSERT ON kv
WHEN NEW.k GLOB 'lark_bot_personal:*' BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_personal_update AFTER UPDATE ON kv
WHEN NEW.k GLOB 'lark_bot_personal:*' AND OLD.v IS NOT NEW.v BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS inbox_list_personal_delete AFTER DELETE ON kv
WHEN OLD.k GLOB 'lark_bot_personal:*' BEGIN
    UPDATE inbox_list_revision SET rev = rev + 1 WHERE id = 1;
END;
`

type inboxListProjection struct {
	Convs    []convView        `json:"convs"`
	IconURLs map[string]string `json:"icon_urls"`
	ReadBack map[string]bool   `json:"read_back"`
}

type inboxListStatus struct {
	Trigger       string                          `json:"trigger"`
	DocReadBack   bool                            `json:"doc_read_back"`
	ChannelIssues map[string]string               `json:"channel_issues"`
	ChannelSync   map[string]inboxChannelSyncView `json:"channel_sync"`
	Channels      map[string]inboxItemChannel     `json:"channels"`
}

type inboxListCache struct {
	mu         sync.Mutex
	rev        int64
	ext        string
	appearance inboxListAppearance
	projection *inboxListProjection
	status     inboxListStatus
	body       []byte
	tag        string
}

type inboxListChannelConfig struct {
	hides    []string
	readBack bool
}

// Connection timestamps and channel issues are tracked separately from the
// conversation list, so a health check alone does not reproject every row.
type inboxListAppearance struct {
	manifests       map[string]*ExtManifest
	config          map[string]inboxListChannelConfig
	wechatName      string
	avatar          string
	docConnected    bool
	docAccount      string
	personalAccount string
	botOn           bool
	botState        string
	botBinding      *extproto.ChannelBinding
	bots            []extproto.BotStatus
	botProfiles     map[string]bool
}

func (a inboxListAppearance) equal(b inboxListAppearance) bool {
	return maps.Equal(a.manifests, b.manifests) && reflect.DeepEqual(a, b)
}

func (h *extHost) inboxListAppearance() inboxListAppearance {
	h.mu.Lock()
	a := inboxListAppearance{
		manifests: maps.Clone(h.cat), config: make(map[string]inboxListChannelConfig, len(h.cat)),
		avatar: h.avatarURL, botOn: h.settingLocked(larkBotID).Enabled,
		botProfiles: make(map[string]bool, len(h.botAgents)),
	}
	for id, m := range a.manifests {
		cfg := h.settingLocked(id).Config
		a.config[id] = inboxListChannelConfig{m.hides(cfg), m.readBack(cfg)}
	}
	if m := a.manifests[wechatBuiltin]; m != nil && m.Runtime.Builtin == wechatBuiltin {
		a.wechatName = m.wechatConversationName(h.sets[wechatBuiltin].Config)
	}
	docRun := h.runs[larkxID]
	for key, profile := range h.botAgents {
		a.botProfiles[key] = profile.Enabled
	}
	h.mu.Unlock()

	if docRun != nil {
		docRun.mu.Lock()
		a.docConnected, a.docAccount = true, docRun.status.AccountID
		docRun.mu.Unlock()
	}
	_, a.personalAccount = h.larkxPersonal()
	bot := h.larkBotStatus()
	a.botState, a.botBinding, a.bots = bot.State, bot.Binding, bot.Bots
	return a
}

// lists reports whether the inbox has a row for c.
func (a inboxListAppearance) lists(c InboxConv) bool {
	return c.DocAlias == "" && (c.Doc == nil || (a.docConnected && a.docAccount == c.Doc.Account))
}

const inboxVersionWait = 50 * time.Millisecond

// inboxVersion changes whenever the chats an inbox badge counts do: listed,
// unread, neither muted nor hidden. Open pages refetch the list when it
// changes, so further messages in an already unread or muted chat cost nothing.
// The count covers messages and reads, the hash settings that hide chats.
func (s *Server) inboxVersion() string {
	ext := s.currentExt()
	if ext == nil || ext.store == nil {
		return "0"
	}
	s.inboxVersionMu.Lock()
	defer s.inboxVersionMu.Unlock()
	now := time.Now()
	if s.inboxVersionVal != "" && now.Sub(s.inboxVersionAt) < sharedSuperFrameTTL {
		return s.inboxVersionVal
	}
	s.inboxVersionAt = now
	st := ext.store
	// The database has one connection. A backup or VACUUM holding it must not
	// hold up the chat as well; the count keeps, so the next look catches up.
	ctx, cancel := context.WithTimeout(context.Background(), inboxVersionWait)
	defer cancel()
	var rev int64
	if err := st.db.QueryRowContext(ctx, `SELECT rev FROM inbox_list_revision WHERE id = 2`).Scan(&rev); err != nil {
		if ctx.Err() == nil {
			log.Printf("inbox version: %v", err)
		}
		return s.inboxVersionVal
	}
	appearance := ext.inboxListAppearance()
	var ids []string
	st.mu.Lock()
	for id, c := range st.convs {
		if c.Unread > 0 && !c.Muted && appearance.lists(*c) && !hiddenInInbox(*c, appearance.config[c.Ext].hides) {
			ids = append(ids, id)
		}
	}
	st.mu.Unlock()
	slices.Sort(ids)
	h := fnv.New64a()
	for _, id := range ids {
		_, _ = h.Write([]byte(id))
		_, _ = h.Write([]byte{0})
	}
	s.inboxVersionVal = fmt.Sprintf("%d:%016x", rev, h.Sum64())
	return s.inboxVersionVal
}

func (s *Server) inboxList(w http.ResponseWriter, r *http.Request) {
	body, tag, err := s.inboxListBody(r.Context(), r.URL.Query().Get("ext"))
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("inbox list: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取收件箱失败"})
		}
		return
	}
	serveTaggedExtAsset(w, r, "application/json", "", body, tag)
}

func (s *Server) inboxListBody(ctx context.Context, ext string) ([]byte, string, error) {
	h := s.currentExt()
	if h == nil || h.store == nil {
		return nil, "", errors.New("extensions unavailable")
	}
	cache := &h.inboxList
	cache.mu.Lock()
	defer cache.mu.Unlock()
	var rev int64
	if err := h.store.db.QueryRowContext(ctx, `SELECT rev FROM inbox_list_revision WHERE id = 1`).Scan(&rev); err != nil {
		return nil, "", err
	}
	appearance := h.inboxListAppearance()
	sameRows := cache.projection != nil && cache.rev == rev && cache.ext == ext && cache.appearance.equal(appearance)
	now := time.Now()
	status := inboxListStatus{
		Trigger: h.trigger(), DocReadBack: h.larkDocReadBack(),
		ChannelIssues: h.inboxChannelIssues(now), ChannelSync: h.inboxChannelSync(now),
		Channels: h.inboxItemChannels(ctx),
	}
	if sameRows && reflect.DeepEqual(cache.status, status) {
		return cache.body, cache.tag, nil
	}
	projection := cache.projection
	if !sameRows {
		var err error
		projection, err = s.projectInboxList(ctx, h, ext, appearance)
		if err != nil {
			return nil, "", err
		}
	}
	body, err := json.Marshal(struct {
		*inboxListProjection
		inboxListStatus
	}{projection, status})
	if err != nil {
		return nil, "", err
	}
	tag := extAssetTag(body)
	// The view uses a few live connector fields while rendering. If they
	// changed during the fill, let the next poll build from the new inputs.
	if !sameRows && !appearance.equal(h.inboxListAppearance()) {
		return body, tag, nil
	}
	cache.rev, cache.ext, cache.appearance = rev, ext, appearance
	cache.projection, cache.status, cache.body, cache.tag = projection, status, body, tag
	return body, tag, nil
}

func (s *Server) projectInboxList(ctx context.Context, h *extHost, ext string, appearance inboxListAppearance) (*inboxListProjection, error) {
	convs := h.store.list(ext)
	out := &inboxListProjection{Convs: make([]convView, 0, len(convs)), IconURLs: map[string]string{}, ReadBack: map[string]bool{}}
	seen := map[string]bool{}
	var open []string
	for _, c := range convs {
		if !appearance.lists(c) {
			continue
		}
		v := s.convView(c)
		v.ReadTopics = nil
		cfg := appearance.config[c.Ext]
		if m := appearance.manifests[c.Ext]; m != nil && !seen[c.Ext] {
			seen[c.Ext] = true
			if m.IconURL != "" {
				out.IconURLs[c.Ext] = m.IconURL
			}
			if cfg.readBack {
				out.ReadBack[c.Ext] = true
			}
		}
		v.Hidden = hiddenInInbox(c, cfg.hides)
		if c.On {
			open = append(open, c.ID)
		}
		out.Convs = append(out.Convs, v)
	}
	sends, err := h.store.inboxLastOuts(ctx, open)
	if err != nil {
		return nil, err
	}
	for i := range out.Convs {
		v := &out.Convs[i]
		v.Out = sends[v.ID]
	}
	return out, nil
}
