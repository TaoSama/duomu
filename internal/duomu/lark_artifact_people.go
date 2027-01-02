package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What a Feishu document only names by ID: the people it mentions, its group
// cards, and who owns and last changed it. The reader draws the document
// first and asks for these afterwards, a batch at a time; the hub looks them
// up as the user on the Feishu extension's computer, only for IDs a document
// it read named, and remembers the answers for a day.
const (
	maxLarkLookupUsers = 30 // also contact search's page limit, so one page holds a batch
	maxLarkLookupChats = 30
	larkLookupWorkers  = 4
	larkLookupTTL      = 24 * time.Hour
	maxLarkLookupCache = 4096
)

var larkPeoplePage = strconv.Itoa(maxLarkLookupUsers)

// larkLookupSlots caps the lark-cli runs all lookups make at once, across
// requests: a page asks for names, groups and pictures together, and several
// pages may be open.
var larkLookupSlots = make(chan struct{}, larkLookupWorkers)

// larkLookupRead is one lark-cli read for a lookup, waiting for a free slot.
func (s *Server) larkLookupRead(ctx context.Context, args ...string) (json.RawMessage, error) {
	select {
	case larkLookupSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-larkLookupSlots }()
	return s.larkArtifactCommand(ctx, args...)
}

type larkPerson struct {
	Name   string `json:"name,omitempty"`
	Avatar string `json:"avatar,omitempty"` // a hub path to the picture
}

type larkChatInfo struct {
	Name    string `json:"name,omitempty"`
	Avatar  string `json:"avatar,omitempty"`
	Members int    `json:"members,omitempty"`
	Joined  bool   `json:"joined"`
}

type larkDocMeta struct {
	Owner      string `json:"owner,omitempty"`
	Modifier   string `json:"modifier,omitempty"`
	ModifiedAt int64  `json:"modified_at,omitempty"` // unix seconds
}

type larkLookupResult struct {
	Users  map[string]larkPerson    `json:"users"`
	Chats  map[string]larkChatInfo  `json:"chats"`
	Doc    *larkDocMeta             `json:"doc,omitempty"`
	Tables map[string]larkTableMeta `json:"tables,omitempty"`
	// Retry names what Feishu could not answer this time: the reader asks
	// for it again. Anything asked for and not here is settled, found or not.
	Retry larkLookupRetry `json:"retry"`
}

type larkLookupRetry struct {
	Users  []string `json:"users,omitempty"` // names, or pictures when they were asked for
	Chats  []string `json:"chats,omitempty"`
	Doc    bool     `json:"doc,omitempty"`
	Tables []string `json:"tables,omitempty"`
}

type larkLookupCache struct {
	mu      sync.Mutex
	entries map[string]larkLookupEntry
}

type larkLookupEntry struct {
	at    time.Time
	value any
}

func (c *larkLookupCache) get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Since(e.at) > larkLookupTTL {
		return nil, false
	}
	return e.value, true
}

func (c *larkLookupCache) put(key string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ensureMap(&c.entries)
	c.entries[key] = larkLookupEntry{at: time.Now(), value: value}
	forgetOldest(c.entries, func(e larkLookupEntry) time.Time { return e.at }, maxLarkLookupCache, larkLookupTTL)
}

// forgetOldest trims m to limit entries: first what is older than ttl, then
// the oldest of the rest.
func forgetOldest[V any](m map[string]V, at func(V) time.Time, limit int, ttl time.Duration) {
	if len(m) <= limit {
		return
	}
	for k, v := range m {
		if time.Since(at(v)) > ttl {
			delete(m, k)
		}
	}
	if len(m) <= limit {
		return
	}
	keys := slices.Collect(maps.Keys(m))
	slices.SortFunc(keys, func(a, b string) int { return at(m[a]).Compare(at(m[b])) })
	for _, k := range keys[:len(m)-limit] {
		delete(m, k)
	}
}

func larkUserKey(locale, id string) string { return "user:" + locale + ":" + id }

// larkLocale is the Feishu locale names come back in: the reader's language.
func larkLocale(lang string) string {
	if strings.HasPrefix(lang, "en") {
		return "en_us"
	}
	return "zh_cn"
}

// superLarkArtifactLookup answers POST /api/super/lark-artifact/lookup.
func (s *Server) superLarkArtifactLookup(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	if !s.larkArtifactsEnabled() {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "飞书链接产物不可用"))
		return
	}
	var body struct {
		Users      []string `json:"users"`
		Chats      []string `json:"chats"`
		Tables     []string `json:"tables"`
		TablesOnly bool     `json:"tables_only"`
		Doc        string   `json:"doc"`
		DocRev     int64    `json:"doc_rev"`
		Lang       string   `json:"lang"`
		// Pictures are looked up one person at a time; the reader asks for them after names.
		Pictures bool `json:"pictures"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.Users) > maxLarkLookupUsers || len(body.Chats) > maxLarkLookupChats || len(body.Tables) > maxLarkTableMetaReads {
		writeLarkArtifactReadError(w, larkReadError(http.StatusBadRequest,
			fmt.Sprintf("一次最多查 %d 人、%d 个群、%d 张表", maxLarkLookupUsers, maxLarkLookupChats, maxLarkTableMetaReads)))
		return
	}
	doc := body.Doc
	if doc != "" && !s.larkMedia.allowed("doc", doc) {
		doc = ""
	}
	tables := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(body.Tables))),
		func(id string) bool { return doc == "" || !s.larkMedia.allowed("table", doc+":"+id) })
	ctx, cancel := context.WithTimeout(r.Context(), larkArtifactReadTimeout)
	defer cancel()
	out := larkLookupResult{Users: map[string]larkPerson{}}
	if body.TablesOnly {
		out.Tables, out.Retry.Tables = s.larkTables(ctx, doc, body.DocRev, tables)
		writeJSON(w, http.StatusOK, out)
		return
	}
	// Only what a document the reader read recently names.
	users := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(body.Users))),
		func(id string) bool { return !s.larkMedia.allowed("user", id) })
	chats := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(body.Chats))),
		func(id string) bool { return !s.larkMedia.allowed("chat", id) })
	locale := larkLocale(body.Lang)
	chatsDone := make(chan struct{})
	go func() {
		out.Chats, out.Retry.Chats = s.larkChats(ctx, chats)
		close(chatsDone)
	}()
	tablesDone := make(chan struct{})
	go func() {
		out.Tables, out.Retry.Tables = s.larkTables(ctx, doc, body.DocRev, tables)
		close(tablesDone)
	}()
	if doc != "" {
		out.Doc = s.larkDocMeta(ctx, doc)
		out.Retry.Doc = out.Doc == nil
	}
	if out.Doc != nil {
		// The owner and last editor are shown with the title.
		for _, id := range []string{out.Doc.Owner, out.Doc.Modifier} {
			if id != "" && !slices.Contains(users, id) {
				users = append(users, id)
			}
		}
	}
	out.Users, out.Retry.Users = s.larkPeople(ctx, users, locale, body.Pictures)
	<-chatsDone
	<-tablesDone
	writeJSON(w, http.StatusOK, out)
}

// larkTables looks up Docx table header_row / header_column properties
// asynchronously after the document body is drawn, cached per doc + revision.
func (s *Server) larkTables(ctx context.Context, docToken string, docRev int64, ids []string) (_ map[string]larkTableMeta, retry []string) {
	if len(ids) == 0 || !larkObjectToken.MatchString(docToken) {
		return nil, nil
	}
	subCtx, cancel := context.WithTimeout(ctx, larkTableMetaTimeout)
	defer cancel()
	var mu sync.Mutex
	var out map[string]larkTableMeta
	larkEach(ids, func(tableID string) {
		cacheKey := fmt.Sprintf("table:%s:%d:%s", docToken, docRev, tableID)
		if v, ok := s.larkLookups.get(cacheKey); ok {
			meta := v.(larkTableMeta)
			if meta.HeaderRow || meta.HeaderColumn {
				mu.Lock()
				ensureMap(&out)
				out[tableID] = meta
				mu.Unlock()
			}
			return
		}
		path := fmt.Sprintf("/open-apis/docx/v1/documents/%s/blocks/%s", docToken, tableID)
		data, err := s.larkLookupRead(subCtx, "api", http.MethodGet, path)
		if err != nil {
			mu.Lock()
			retry = append(retry, tableID)
			mu.Unlock()
			return
		}
		var payload struct {
			Block struct {
				Table struct {
					Property struct {
						HeaderRow    bool `json:"header_row"`
						HeaderColumn bool `json:"header_column"`
					} `json:"property"`
				} `json:"table"`
			} `json:"block"`
		}
		if json.Unmarshal(data, &payload) != nil {
			mu.Lock()
			retry = append(retry, tableID)
			mu.Unlock()
			return
		}
		prop := payload.Block.Table.Property
		meta := larkTableMeta{HeaderRow: prop.HeaderRow, HeaderColumn: prop.HeaderColumn}
		s.larkLookups.put(cacheKey, meta)
		if meta.HeaderRow || meta.HeaderColumn {
			mu.Lock()
			ensureMap(&out)
			out[tableID] = meta
			mu.Unlock()
		}
	})
	return out, retry
}

// larkEach runs fn for each item at once; the reads inside share
// larkLookupSlots.
func larkEach[T any](items []T, fn func(T)) {
	var wg sync.WaitGroup
	for _, item := range items {
		wg.Go(func() { fn(item) })
	}
	wg.Wait()
}

// larkPersonEntry is what the hub keeps of a person: the email finds the
// picture later, and pictured says the picture was already looked for.
type larkPersonEntry struct {
	person   larkPerson
	email    string
	pictured bool
}

// larkPeople: names in the reader's language from one contact search; with
// pictures, each picture through the user search, which only matches exactly
// by email. The reader asks for names first so the page settles once, then
// fills pictures into avatars whose size never changes. retry lists those
// whose name, or picture when asked for, Feishu did not answer.
func (s *Server) larkPeople(ctx context.Context, ids []string, locale string, pictures bool) (_ map[string]larkPerson, retry []string) {
	entries := map[string]larkPersonEntry{}
	var unnamed []string
	for _, id := range ids {
		if v, ok := s.larkLookups.get(larkUserKey(locale, id)); ok {
			entries[id] = v.(larkPersonEntry)
		} else {
			unnamed = append(unnamed, id)
		}
	}
	// One contact search page per batch: the owner and last editor can take
	// a document's mentions past a page, and a cut-off page must not read as
	// people the search does not know.
	for batch := range slices.Chunk(unnamed, maxLarkLookupUsers) {
		if named, ok := s.larkNames(ctx, batch, locale); ok {
			for _, id := range batch {
				// Someone the search does not find (left, or hidden) is
				// remembered too, with no picture to look for.
				e, found := named[id]
				if !found {
					e.pictured = true
				}
				entries[id] = e
				s.larkLookups.put(larkUserKey(locale, id), e)
			}
		} else {
			retry = append(retry, batch...)
		}
	}
	if pictures {
		var mu sync.Mutex
		larkEach(slices.Collect(maps.Keys(entries)), func(id string) {
			mu.Lock()
			e := entries[id]
			mu.Unlock()
			if e.pictured {
				return
			}
			pic, ok := s.larkAvatarByEmail(ctx, id, e.email)
			if !ok {
				// Asked again next time rather than remembered as none.
				mu.Lock()
				retry = append(retry, id)
				mu.Unlock()
				return
			}
			if pic != "" {
				e.person.Avatar = s.larkAvatarPath(pic)
			}
			e.pictured = true
			s.larkLookups.put(larkUserKey(locale, id), e)
			mu.Lock()
			entries[id] = e
			mu.Unlock()
		})
	}
	out := make(map[string]larkPerson, len(entries))
	for id, e := range entries {
		out[id] = e.person
	}
	return out, retry
}

func (s *Server) larkNames(ctx context.Context, ids []string, locale string) (map[string]larkPersonEntry, bool) {
	out := map[string]larkPersonEntry{}
	data, err := s.larkLookupRead(ctx, "contact", "+search-user", "--user-ids", strings.Join(ids, ","), "--lang", locale, "--page-size", larkPeoplePage)
	if err != nil {
		log.Printf("lark reader: people: %v", err)
		return out, false
	}
	var found struct {
		Users []larkFoundUser `json:"users"`
	}
	if err := json.Unmarshal(data, &found); err != nil {
		log.Printf("lark reader: people: %v", err)
		return out, false
	}
	for _, u := range found.Users {
		if slices.Contains(ids, u.OpenID) {
			out[u.OpenID] = larkPersonEntry{person: larkPerson{Name: u.Name}, email: u.Email}
		}
	}
	return out, true
}

type larkFoundUser struct {
	OpenID string `json:"open_id"`
	Name   string `json:"localized_name"`
	Email  string `json:"email"`
}

// larkAvatarByEmail finds a person's picture; ok is false when the search
// failed, as opposed to finding none.
func (s *Server) larkAvatarByEmail(ctx context.Context, openID, email string) (pic string, ok bool) {
	if !larkEmail.MatchString(email) {
		return "", true
	}
	params, err := json.Marshal(map[string]string{"query": email, "page_size": "1"})
	if err != nil {
		return "", false
	}
	data, err := s.larkLookupRead(ctx, "api", http.MethodGet, "/open-apis/search/v1/user", "--params", string(params))
	if err != nil {
		log.Printf("lark reader: picture: %v", err)
		return "", false
	}
	var found struct {
		Users []struct {
			OpenID string `json:"open_id"`
			Avatar struct {
				URL string `json:"avatar_72"`
			} `json:"avatar"`
		} `json:"users"`
	}
	if err := json.Unmarshal(data, &found); err != nil {
		log.Printf("lark reader: picture: %v", err)
		return "", false
	}
	for _, u := range found.Users {
		if u.OpenID == openID {
			return u.Avatar.URL, true
		}
	}
	return "", true
}

// larkChats looks groups up; retry lists those Feishu did not answer.
func (s *Server) larkChats(ctx context.Context, ids []string) (_ map[string]larkChatInfo, retry []string) {
	out := map[string]larkChatInfo{}
	var mu sync.Mutex
	larkEach(ids, func(id string) {
		info, ok := s.larkChat(ctx, id)
		mu.Lock()
		if ok {
			out[id] = info
		} else {
			retry = append(retry, id)
		}
		mu.Unlock()
	})
	return out, retry
}

func (s *Server) larkChat(ctx context.Context, id string) (larkChatInfo, bool) {
	if v, ok := s.larkLookups.get("chat:" + id); ok {
		return v.(larkChatInfo), true
	}
	path := "/open-apis/im/v1/chats/" + id
	var info larkChatInfo
	data, err := s.larkLookupRead(ctx, "api", http.MethodGet, path+"/members/is_in_chat")
	if err != nil {
		log.Printf("lark reader: group membership: %v", err)
		return info, false
	}
	var in struct {
		IsInChat bool `json:"is_in_chat"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		// Not "not joined": that would be remembered for a day.
		log.Printf("lark reader: group membership: %v", err)
		return info, false
	}
	info.Joined = in.IsInChat
	data, err = s.larkLookupRead(ctx, "api", http.MethodGet, path)
	if err != nil {
		log.Printf("lark reader: group: %v", err)
		return info, false
	}
	var chat struct {
		Name      string `json:"name"`
		Avatar    string `json:"avatar"`
		UserCount string `json:"user_count"`
	}
	if err := json.Unmarshal(data, &chat); err != nil {
		log.Printf("lark reader: group: %v", err)
		return info, false
	}
	info.Name = chat.Name
	info.Members, _ = strconv.Atoi(chat.UserCount)
	if chat.Avatar != "" {
		info.Avatar = s.larkAvatarPath(chat.Avatar)
	}
	s.larkLookups.put("chat:"+id, info)
	return info, true
}

// larkDocMeta is who owns and last changed a document, or nil when Feishu
// did not say (asked again next time). Either way of getting it lets the
// page look the two people up for as long as it may look up the document.
func (s *Server) larkDocMeta(ctx context.Context, token string) *larkDocMeta {
	meta, ok := s.cachedLarkDocMeta(ctx, token)
	if !ok {
		return nil
	}
	for _, id := range []string{meta.Owner, meta.Modifier} {
		if id != "" {
			s.larkMedia.grantKeys("user:" + id)
		}
	}
	return &meta
}

func (s *Server) cachedLarkDocMeta(ctx context.Context, token string) (larkDocMeta, bool) {
	if v, ok := s.larkLookups.get("doc:" + token); ok {
		return v.(larkDocMeta), true
	}
	body, err := json.Marshal(map[string]any{
		"request_docs": []map[string]string{{"doc_token": token, "doc_type": "docx"}}, "with_url": false})
	if err != nil {
		return larkDocMeta{}, false
	}
	data, err := s.larkLookupRead(ctx, "api", http.MethodPost, "/open-apis/drive/v1/metas/batch_query", "--data", string(body))
	if err != nil {
		log.Printf("lark reader: document owner: %v", err)
		return larkDocMeta{}, false
	}
	var found struct {
		Metas []struct {
			Owner      string `json:"owner_id"`
			Modifier   string `json:"latest_modify_user"`
			ModifiedAt string `json:"latest_modify_time"`
		} `json:"metas"`
	}
	if json.Unmarshal(data, &found) != nil || len(found.Metas) != 1 {
		log.Printf("lark reader: document owner: unexpected answer")
		return larkDocMeta{}, false
	}
	m := found.Metas[0]
	meta := larkDocMeta{Owner: m.Owner, Modifier: m.Modifier}
	meta.ModifiedAt, _ = strconv.ParseInt(m.ModifiedAt, 10, 64)
	for _, id := range []*string{&meta.Owner, &meta.Modifier} {
		if !larkUserID.MatchString(*id) {
			*id = ""
		}
	}
	s.larkLookups.put("doc:"+token, meta)
	return meta, true
}

// larkAvatarPath is where the page asks for a Feishu picture: the hub signs
// the address so the page cannot have it fetch any other.
func (s *Server) larkAvatarPath(raw string) string {
	return "/api/super/lark-artifact/avatar?" + url.Values{"u": {raw}, "sig": {s.larkAvatarSig(raw)}}.Encode()
}

func (s *Server) larkAvatarSig(raw string) string {
	mac := hmac.New(sha256.New, []byte("collie-lark-reader-avatar\n"+s.token))
	mac.Write([]byte(raw))
	return hex.EncodeToString(mac.Sum(nil))
}

// superLarkArtifactAvatar serves a signed picture through the inbox's
// picture cache, limited to the Feishu extension's own hosts.
func (s *Server) superLarkArtifactAvatar(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	q := r.URL.Query()
	pic := q.Get("u")
	var m *ExtManifest
	if extHost != nil {
		m = extHost.manifest(larkxID)
	}
	if !s.larkArtifactsEnabled() || pic == "" || m == nil || !hmac.Equal([]byte(q.Get("sig")), []byte(s.larkAvatarSig(pic))) {
		http.NotFound(w, r)
		return
	}
	serveInboxPicture(w, r, m, pic)
}
