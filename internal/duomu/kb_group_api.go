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
	"sync"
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
	mux.Handle("GET /api/super/kb/group/inspect", s.auth(http.HandlerFunc(s.inspectKBGroup)))
	mux.Handle("GET "+kbGroupSearchPath, s.auth(http.HandlerFunc(s.kbGroupSearch)))
	mux.Handle("GET "+kbGroupReadPath, s.auth(http.HandlerFunc(s.kbGroupRead)))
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
	Allowed *int64 `json:"allowed,omitempty"` // entries allowed by rules and current model marks
	Blocked *int64 `json:"blocked,omitempty"` // entries withheld by rules or current model marks
	Pending *int64 `json:"pending"`           // entries the model has not looked at; null until counted
}

func (s *Server) kbGroupSettingsView() (v kbGroupSettingsView, err error) {
	v.kbGroupSettings, err = s.currentSuper().kbGroupSettings()
	takeover := s.ha.lastSwitch()
	switch {
	case errors.Is(err, errKBGroupList):
		v.Problem, err = kbGroupListDamaged, nil
	case v.Version > 0 && v.Takeover != takeover:
		v.Problem = kbGroupTakeover
	}
	v.Takeover = takeover
	if err == nil && v.Problem != kbGroupListDamaged {
		v.Allowed, v.Blocked, v.Pending = s.kbGroupCounts(v.revision)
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
	changed, unchanged, err := s.storeKBGroupSettings(&in.kbGroupSettings, in.Departments)
	switch {
	case errors.Is(err, errKBGroupPending):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "pending"})
	case err != nil:
		queuedWriteError(w, err)
	case changed:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the settings were changed elsewhere", "code": "changed"})
	default:
		view := kbGroupSettingsView{kbGroupSettings: in.kbGroupSettings}
		if unchanged {
			view.Allowed, view.Blocked, view.Pending = s.kbGroupCounts(in.revision)
		} else if s.kbPlacement != nil {
			s.kbPlacement.notifyGroupBlock()
		}
		// Only the owner can report a count for a newly saved version.
		writeJSON(w, http.StatusOK, view)
	}
}

var errKBGroupPending = errors.New("the knowledge base has not finished checking this list")

func kbGroupSameBlock(a, b []kbGroupBlock) bool {
	if len(a) != len(b) {
		return false
	}
	if slices.Equal(a, b) {
		return true
	}
	have := make(map[kbGroupBlock]bool, len(a))
	for _, item := range a {
		have[item] = true
	}
	for _, item := range b {
		if !have[item] {
			return false
		}
	}
	return true
}

func (s *Server) storeKBGroupSettings(in *kbGroupSettings, departments string) (changed, unchanged bool, err error) {
	takeover := s.ha.lastSwitch()
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	raw, err := kbKVString(sp.db, kbGroupSettingsKey)
	if err != nil {
		return false, false, err
	}
	shown, err := askerDepartmentsDigest(sp.db)
	if err != nil {
		return false, false, err
	}
	// Whatever is wrong with the stored list, the new one replaces it.
	current, parseErr := parseKBGroupSettings(raw)
	if in.Version != current.Version || in.Takeover != takeover || departments != shown {
		return true, false, nil
	}
	sameBlock := kbGroupSameBlock(in.Block, current.Block)
	storedOK := parseErr == nil && current.check() == nil
	if storedOK && in.Enabled == current.Enabled && current.Takeover == takeover && sameBlock {
		*in = current
		return false, true, nil
	}
	if in.Enabled {
		pending := s.kbGroupPending(current.revision)
		if !sameBlock || pending == nil || *pending != 0 {
			return false, false, errKBGroupPending
		}
	}
	if sameBlock {
		in.Block = current.Block
	}
	in.Version++
	return false, false, kbPutKV(sp.db, kbGroupSettingsKey, in)
}

func (s *Server) inspectKBGroup(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	if requestPane(r) != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "请在 Duomu 页面操作"})
		return
	}
	cfg, err := s.currentSuper().kbGroupSettings()
	if err != nil {
		if errors.Is(err, errKBGroupList) {
			writeJSON(w, http.StatusOK, kbGroupInspectReply{Items: []kbGroupInspectItem{}})
			return
		}
		fail(w, err)
		return
	}
	if len(cfg.Block) == 0 {
		writeJSON(w, http.StatusOK, kbGroupInspectReply{Items: []kbGroupInspectItem{}})
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	reply, err := kbForGroup(r.Context(), s, "group-inspect", kbGroupQuery{
		Query: query, Block: cfg.Block, Groups: s.currentExt().kbGroupNames(),
	}, (*kbEngine).kbGroupInspect)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, reply)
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
	g.takeover, g.groups = takeover, sp.extHost().kbGroupNames()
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

// kbGroupAsk is what an assistant asked for, for the owner's log.
type kbGroupAsk struct{ doing, what string }

func (s *Server) kbGroupSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	s.kbGroupAnswer(w, r, kbGroupAsk{"搜知识库", query}, func(grant kbGroupGrant, cfg kbGroupSettings, _ func() bool) (kbGroupReply, error) {
		return s.kbGroupLookup(r.Context(), kbGroupQuery{Query: query, Block: cfg.Block, Groups: grant.groups})
	})
}

// kbGroupOpen decodes the settings and tells why nothing may be given now, or "".
func (g kbGroupGrant) kbGroupOpen() (cfg kbGroupSettings, refused string) {
	cfg, err := decodeKBGroupSettings(g.settings)
	departments, wrong := decodeAskerDepartments(g.departments)
	switch {
	case err != nil:
		refused = "名单有误"
	case !cfg.Enabled:
		refused = "总开关没开"
	case cfg.Takeover != g.takeover:
		refused = "主备切换后还没核对名单"
	case wrong != nil || len(departments.Departments) == 0:
		refused = "部门名单有误或是空的"
	}
	return cfg, refused
}

// kbGroupAnswer gives what find returns, if the calling assistant is answering
// someone who may have it. allowed waits until that is known; nothing found
// leaves this function, the log included, before it is.
func (s *Server) kbGroupAnswer(w http.ResponseWriter, r *http.Request, ask kbGroupAsk, find func(grant kbGroupGrant, cfg kbGroupSettings, allowed func() bool) (kbGroupReply, error)) {
	w.Header().Set("Cache-Control", "no-store")
	bc, bound, valid := s.boundCaller(r)
	if !bound || !valid || bc.Kind != "worker" {
		writeKBGroupReply(w, kbGroupReply{})
		return
	}
	grant, err := s.kbGroupGrant(bc)
	if grant.asker == nil {
		writeKBGroupReply(w, kbGroupReply{})
		return
	}
	var cfg kbGroupSettings
	refused := "读不到设置"
	if err == nil {
		cfg, refused = grant.kbGroupOpen()
	}
	var reply kbGroupReply
	if refused == "" {
		answer := make(chan bool, 1)
		go func() { answer <- s.currentExt().askerInDepartment(grant.asker, grant.departments, grant.takeover) }()
		allowed := sync.OnceValue(func() bool { return <-answer })
		reply, err = find(grant, cfg, allowed)
		switch {
		case !allowed():
			refused = "提问人不在可看内部资料的部门，或没查到"
		case err != nil:
			refused = "查询出错"
		}
	}
	if err != nil {
		log.Printf("knowledge-base for colleagues: %v", err)
	}
	if reply, err = s.settleKBGroupAnswer(bc, grant, ask, refused, reply); err != nil {
		log.Printf("knowledge-base for colleagues: record: %v", err)
	}
	writeKBGroupReply(w, reply)
}

// settleKBGroupAnswer returns what goes out and records it. The switch, a list
// or the request itself can have changed meanwhile, and what was found is worth
// nothing then. A change made from here on comes after the answer.
func (s *Server) settleKBGroupAnswer(bc boundCaller, grant kbGroupGrant, ask kbGroupAsk, refused string, reply kbGroupReply) (kbGroupReply, error) {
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
	if len(reply.Results) > 0 {
		w := sp.boundWorkerLocked(bc)
		if w == nil {
			return kbGroupReply{}, errors.New("the assistant is gone")
		}
		if err := sp.bindSharedSessionLocked(w, grant); err != nil {
			return kbGroupReply{}, err
		}
	}
	if err := sp.logKBGroupAnswer(grant.asker, ask, refused, reply); err != nil {
		return kbGroupReply{}, err // nothing goes out unrecorded
	}
	return reply, nil
}

type kbGroupResponse struct {
	Results []kbGroupResult `json:"results"`
	Next    int             `json:"next,omitempty"`
	Message string          `json:"message,omitempty"`
}

func writeKBGroupReply(w http.ResponseWriter, reply kbGroupReply) {
	out := kbGroupResponse{Results: reply.Results, Next: reply.Next}
	if len(out.Results) == 0 {
		out.Results, out.Message = []kbGroupResult{}, kbGroupNothing
	}
	writeJSON(w, http.StatusOK, out)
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

// kbGroupCounts returns how many entries are allowed, blocked and pending a mark
// for the given settings revision.
func (s *Server) kbGroupCounts(revision string) (allowed, blocked, pending *int64) {
	curSup := s.currentSuper()
	if revision == "" {
		return nil, nil, nil
	}
	if s.kbPlacement != nil {
		view := s.kbPlacement.view.Load()
		if view.HAUnverified || view.Stage != kbPlacementReady || view.Status != kbStatusOn || view.Owner.GroupRevision != revision {
			return nil, nil, nil
		}
		return view.Owner.GroupAllowed, view.Owner.GroupBlocked, view.Owner.GroupPending
	}
	if curSup.kb == nil {
		return nil, nil, nil
	}
	list := curSup.kb.group.block.Load()
	if list.revision != revision {
		return nil, nil, nil
	}
	return list.allowed.Load(), list.blocked.Load(), list.pending.Load()
}

// kbGroupPending counts the entries the model has not looked at yet.
func (s *Server) kbGroupPending(revision string) *int64 {
	_, _, pending := s.kbGroupCounts(revision)
	return pending
}

func (s *Server) kbGroupLookup(ctx context.Context, in kbGroupQuery) (kbGroupReply, error) {
	return kbForGroup(ctx, s, "group-search", in, (*kbEngine).kbGroupSearch)
}

// kbForGroup has the computer with the knowledge base answer a colleague's
// question. action is what run is called in the owner protocol.
func kbForGroup[Q, R any](ctx context.Context, s *Server, action string, in Q, run func(*kbEngine, context.Context, Q) (R, error)) (out R, err error) {
	p := s.kbPlacement
	if p == nil {
		if !s.currentSuper().kbOn() {
			return out, errors.New(kbOffText)
		}
		return run(s.currentSuper().kb, ctx, in)
	}
	view, err := p.groupView()
	switch {
	case err != nil:
		return out, err
	case view.Machine == "":
		return kbOwnerForGroup(ctx, p.local, view.Epoch, in, run)
	}
	err = p.nodeControl(ctx, view.Machine, action, view.Epoch, in, &out)
	return out, err
}

// groupView tells where the knowledge base is, if it can answer now.
func (p *kbPlacement) groupView() (*kbPlacementView, error) {
	view := p.view.Load()
	switch {
	case !p.host.currentSuper().kb.currentSettings().Enabled:
		return nil, errors.New(kbOffText)
	case view.HAUnverified:
		return nil, errKBHAUnverified
	case view.Stage != kbPlacementReady:
		return nil, errKBOwnerMoving
	case view.Status != kbStatusOn:
		return nil, errKBOwnerOffline
	}
	return view, nil
}

// logKBGroupAnswer tells what was given. Of what was withheld it only counts
// the reasons: titles and lines of the list are themselves not for a log.
func (sp *Super) logKBGroupAnswer(t *Trigger, ask kbGroupAsk, refused string, reply kbGroupReply) error {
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
		Category: "auto", Kind: kbGroupLogKind, Summary: who + " " + ask.doing + "「" + clip(oneLine(ask.what), kbGroupLogQuery) + "」：" + outcome,
		Surfaced: "仅留痕",
		Detail: map[string]string{
			"source": "群友" + ask.doing, "action": outcome, "asker": who, "request": t.ID, "thread": t.Thread, "query": ask.what,
			"raw": strings.TrimSpace("给了：\n" + strings.Join(given, "\n") + "\n\n挡下：\n" + strings.Join(reasons, "\n")),
		},
	})
}
