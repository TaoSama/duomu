package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
)

const (
	kbGroupSearchPath = "/api/super/kb/group/search"
	// kbGroupNothing is the one answer for "no match", "withheld", "not for this
	// asker" and "failed": which of them it was is only in the owner's log.
	kbGroupNothing  = "没有可以给的资料"
	kbGroupLogKind  = "kb_group_search"
	kbGroupLogQuery = 200
)

func (s *Server) kbGroupRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/super/kb/group", s.auth(http.HandlerFunc(s.getKBGroupSettings)))
	mux.Handle("POST /api/super/kb/group", s.auth(http.HandlerFunc(s.saveKBGroupSettings)))
	mux.Handle("GET "+kbGroupSearchPath, s.auth(http.HandlerFunc(s.kbGroupSearch)))
}

// kbGroupSettings returns errKBGroupList, with what could be read, for settings
// that are damaged in any part: no line of such a list can be relied on.
func (sp *Super) kbGroupSettings() (kbGroupSettings, error) {
	raw, err := kbKVString(sp.db, kbGroupSettingsKey)
	if err != nil {
		return kbGroupSettings{}, err
	}
	return decodeKBGroupSettings(raw)
}

func decodeKBGroupSettings(raw string) (kbGroupSettings, error) {
	cfg, err := parseKBGroupSettings(raw)
	if err == nil {
		err = cfg.check()
	}
	return cfg, err
}

// parseKBGroupSettings leaves out the check of the list, which is slow for a
// long one.
func parseKBGroupSettings(raw string) (cfg kbGroupSettings, err error) {
	if raw != "" && json.Unmarshal([]byte(raw), &cfg) != nil {
		err = errKBGroupList
	}
	if err == nil && len(cfg.Block) > 0 {
		cfg.revision = kbHash(raw)
	}
	if cfg.Block == nil {
		cfg.Block = []kbGroupBlock{}
	}
	return cfg, err
}

// lastSwitch numbers the last switch between the main and the standby hub, 0 if
// there was none. The database a hub took over with can be older than what the
// owner saved last on the other one.
func (m *haManager) lastSwitch() uint64 {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cfg.LastTransition == nil {
		return 0
	}
	return max(m.cfg.LastTransition.Epoch, 1)
}

const kbGroupTakeover = "takeover"

// kbGroupSettingsView is what the owner sees. While there is a problem nothing
// is given, whatever the switch says; saving the list puts it right.
type kbGroupSettingsView struct {
	kbGroupSettings
	Problem string `json:"problem,omitempty"` // kbGroupListDamaged or kbGroupTakeover
	Pending *int64 `json:"pending"`           // entries the model has not looked at; null until counted
}

func (s *Server) kbGroupSettingsView() (v kbGroupSettingsView, err error) {
	v.kbGroupSettings, err = s.sup.kbGroupSettings()
	takeover := s.ha.lastSwitch()
	switch {
	case errors.Is(err, errKBGroupList):
		v.Problem, err = kbGroupListDamaged, nil
	case v.Version > 0 && v.Takeover != takeover:
		v.Problem = kbGroupTakeover
	}
	v.Takeover = takeover
	if err == nil && v.Problem != kbGroupListDamaged {
		v.Pending = s.kbGroupPending(v.revision)
	}
	return v, err
}

// The list itself tells what is withheld, so only the owner's page reads it.
func (s *Server) getKBGroupSettings(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	cfg, err := s.kbGroupSettingsView()
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) saveKBGroupSettings(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var in struct {
		kbGroupSettings
		// The digest of the list of departments on the same page: saving says
		// that the owner has looked at both.
		Departments string `json:"departments"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := in.normalize(); err != nil {
		reply := map[string]any{"error": err.Error()}
		var wrong *kbGroupListError
		if errors.As(err, &wrong) {
			reply["code"], reply["line"] = wrong.Code, wrong.Line
		}
		writeJSON(w, http.StatusUnprocessableEntity, reply)
		return
	}
	changed, err := s.storeKBGroupSettings(&in.kbGroupSettings, in.Departments)
	switch {
	case errors.Is(err, errKBGroupPending):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "pending"})
	case err != nil:
		queuedWriteError(w, err)
	case changed:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the settings were changed elsewhere", "code": "changed"})
	default:
		// Only the owner can report a count for the newly saved version.
		writeJSON(w, http.StatusOK, kbGroupSettingsView{kbGroupSettings: in.kbGroupSettings})
	}
}

var errKBGroupPending = errors.New("the knowledge base has not finished checking this list")

func (s *Server) storeKBGroupSettings(in *kbGroupSettings, departments string) (changed bool, err error) {
	takeover := s.ha.lastSwitch()
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	raw, err := kbKVString(sp.db, kbGroupSettingsKey)
	if err != nil {
		return false, err
	}
	shown, err := askerDepartmentsDigest(sp.db)
	if err != nil {
		return false, err
	}
	// Whatever is wrong with the stored list, the new one replaces it.
	current, _ := parseKBGroupSettings(raw)
	if in.Version != current.Version || in.Takeover != takeover || departments != shown {
		return true, nil
	}
	if in.Enabled {
		pending := s.kbGroupPending(current.revision)
		if !slices.Equal(in.Block, current.Block) || pending == nil || *pending != 0 {
			return false, errKBGroupPending
		}
	}
	in.Version++
	return false, kbPutKV(sp.db, kbGroupSettingsKey, in)
}

// kbGroupGrant is all that decides whether an answer may go out.
type kbGroupGrant struct {
	asker                 *Trigger // the request the calling assistant is answering
	settings, departments string   // as they are stored
	takeover              uint64
	groups                map[string]string // extHost.kbGroupNames
}

func (g kbGroupGrant) holds(now kbGroupGrant) bool {
	return g.asker != nil && now.asker != nil && g.asker.ID == now.asker.ID &&
		g.settings == now.settings && g.departments == now.departments && g.takeover == now.takeover &&
		g.named(now)
}

// named tells whether every group is still called what it was: a new name can
// say that it is confidential. A group that only now got one changes nothing.
func (g kbGroupGrant) named(now kbGroupGrant) bool {
	for ref, name := range g.groups {
		if now.groups[ref] != name {
			return false
		}
	}
	return true
}

// kbGroupGrantLocked reads the settings and lists under the lock they are saved
// with. Who sent the request was settled when Feishu delivered the message;
// nothing the caller says counts. The takeover is read before: that lock
// doesn't go inside this one.
func (sp *Super) kbGroupGrantLocked(bc boundCaller, takeover uint64) (g kbGroupGrant, err error) {
	if w := sp.boundWorkerLocked(bc); w != nil {
		if t := sp.callerTriggerLocked(w.ConvTrigger); t != nil && t.LarkRequest != nil {
			copied := *t
			g.asker = &copied
		}
	}
	g.takeover, g.groups = takeover, sp.s.ext.kbGroupNames()
	if g.settings, err = kbKVString(sp.db, kbGroupSettingsKey); err == nil {
		g.departments, err = kbKVString(sp.db, askerDepartmentsKey)
	}
	return g, err
}

func (s *Server) kbGroupGrant(bc boundCaller) (kbGroupGrant, error) {
	takeover := s.ha.lastSwitch()
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.kbGroupGrantLocked(bc, takeover)
}

func (s *Server) kbGroupSearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	bc, bound, valid := s.boundCaller(r)
	if !bound || !valid || bc.Kind != "worker" {
		writeKBGroupResults(w, nil)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	grant, err := s.kbGroupGrant(bc)
	if grant.asker == nil {
		writeKBGroupResults(w, nil)
		return
	}
	var cfg kbGroupSettings
	if err == nil {
		cfg, err = decodeKBGroupSettings(grant.settings)
	}
	departments, wrong := decodeAskerDepartments(grant.departments)
	var refused string
	var reply kbGroupReply
	switch {
	case errors.Is(err, errKBGroupList):
		refused = "名单有误"
	case err != nil:
		refused = "读不到设置"
	case !cfg.Enabled:
		refused = "总开关没开"
	case cfg.Takeover != grant.takeover:
		refused = "主备切换后还没核对名单"
	case wrong != nil || len(departments.Departments) == 0:
		refused = "部门名单有误或是空的"
	default:
		// Both take a while. Nothing found leaves this function, the log
		// included, before the asker is known to be allowed.
		allowed := make(chan bool, 1)
		go func() { allowed <- s.ext.askerInDepartment(grant.asker, grant.departments, grant.takeover) }()
		var found kbGroupReply
		found, err = s.kbGroupLookup(r.Context(), kbGroupQuery{Query: query, Block: cfg.Block, Groups: grant.groups})
		switch {
		case !<-allowed:
			refused = "提问人不在可看内部资料的部门，或没查到"
		case err != nil:
			refused = "查询出错"
		default:
			reply = found
		}
	}
	if err != nil {
		log.Printf("knowledge-base group search: %v", err)
	}
	if reply, err = s.settleKBGroupSearch(bc, grant, query, refused, reply); err != nil {
		log.Printf("knowledge-base group search: record: %v", err)
	}
	writeKBGroupResults(w, reply.Results)
}

// settleKBGroupSearch returns what goes out and records it. The switch, a list
// or the request itself can have changed during the search, and what was found
// is worth nothing then. A change made from here on comes after the answer.
func (s *Server) settleKBGroupSearch(bc boundCaller, grant kbGroupGrant, query, refused string, reply kbGroupReply) (kbGroupReply, error) {
	takeover := s.ha.lastSwitch()
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if refused == "" {
		if now, err := sp.kbGroupGrantLocked(bc, takeover); err != nil || !grant.holds(now) {
			refused = "查询期间设置、名单、群名或提问变了"
		}
	}
	if refused != "" {
		reply = kbGroupReply{}
	}
	if err := sp.logKBGroupSearch(grant.asker, query, refused, reply); err != nil {
		return kbGroupReply{}, err // nothing goes out unrecorded
	}
	return reply, nil
}

func writeKBGroupResults(w http.ResponseWriter, results []kbGroupResult) {
	if len(results) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"results": []kbGroupResult{}, "message": kbGroupNothing})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// kbGroupNames has every Feishu group that the app itself told a name for. The
// inbox also calls a conversation without one after whoever wrote in it.
func (h *extHost) kbGroupNames() map[string]string {
	names := map[string]string{}
	if h == nil {
		return names
	}
	for _, c := range h.store.list(larkxID) {
		if c.Kind == chatGroup && c.Named {
			names[c.ID] = c.Name
		}
	}
	return names
}

// kbGroupPending counts the entries the model has not looked at yet.
func (s *Server) kbGroupPending(revision string) *int64 {
	if revision == "" {
		return nil
	}
	if s.kbPlacement != nil {
		view := s.kbPlacement.view.Load()
		if view.HAUnverified || view.Stage != kbPlacementReady || view.Status != kbStatusOn || view.Owner.GroupRevision != revision {
			return nil
		}
		return view.Owner.GroupPending
	}
	list := s.sup.kb.group.block.Load()
	if list.revision != revision {
		return nil
	}
	return list.pending.Load()
}

func (s *Server) kbGroupLookup(ctx context.Context, in kbGroupQuery) (kbGroupReply, error) {
	if s.kbPlacement != nil {
		return s.kbPlacement.groupSearch(ctx, in)
	}
	if !s.sup.kbOn() {
		return kbGroupReply{}, errors.New(kbOffText)
	}
	return s.sup.kb.kbGroupSearch(ctx, in)
}

func (p *kbPlacement) groupSearch(ctx context.Context, in kbGroupQuery) (reply kbGroupReply, err error) {
	view := p.view.Load()
	switch {
	case !p.host.sup.kb.currentSettings().Enabled:
		return reply, errors.New(kbOffText)
	case view.HAUnverified:
		return reply, errKBHAUnverified
	case view.Stage != kbPlacementReady:
		return reply, errKBOwnerMoving
	case view.Status != kbStatusOn:
		return reply, errKBOwnerOffline
	case view.Machine == "":
		return p.local.groupSearch(ctx, view.Epoch, in)
	}
	err = p.nodeControl(ctx, view.Machine, "group-search", view.Epoch, in, &reply)
	return reply, err
}

// logKBGroupSearch tells what was given. Of what was withheld it only counts
// the reasons: titles and lines of the list are themselves not for a log.
func (sp *Super) logKBGroupSearch(t *Trigger, query, refused string, reply kbGroupReply) error {
	hidden, reasons := 0, []string{}
	for _, reason := range slices.Sorted(maps.Keys(reply.Withheld)) {
		hidden += reply.Withheld[reason]
		reasons = append(reasons, fmt.Sprintf("%s：%d 条", reason, reply.Withheld[reason]))
	}
	outcome := refused
	if refused == "" {
		outcome = fmt.Sprintf("给了 %d 条，挡下 %d 条", len(reply.Results), hidden)
	}
	who := orStr(t.From, "群友")
	given := []string{}
	for _, n := range reply.Shown {
		given = append(given, strings.TrimSpace(n.Title+" ["+n.Ref+"]"))
	}
	return sp.recordActivityLog(ActivityLogInput{
		Category: "auto", Kind: kbGroupLogKind, Summary: who + " 搜知识库「" + clip(oneLine(query), kbGroupLogQuery) + "」：" + outcome,
		Surfaced: "仅留痕",
		Detail: map[string]string{
			"source": "群友搜知识库", "action": outcome, "asker": who, "request": t.ID, "thread": t.Thread, "query": query,
			"raw": strings.TrimSpace("给了：\n" + strings.Join(given, "\n") + "\n\n挡下：\n" + strings.Join(reasons, "\n")),
		},
	})
}
