package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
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

func (sp *Super) kbGroupSettings() (kbGroupSettings, error) {
	cfg := kbGroupSettings{Block: []kbGroupBlock{}}
	raw, err := kbKVString(sp.db, kbGroupSettingsKey)
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg, err
}

// The list itself tells what is withheld, so only the owner's page reads it.
func (s *Server) getKBGroupSettings(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	cfg, err := s.sup.kbGroupSettings()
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
	var in kbGroupSettings
	if !decode(w, r, &in) {
		return
	}
	if err := in.normalize(); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	current, err := sp.kbGroupSettings()
	if err != nil {
		fail(w, err)
		return
	}
	if in.Version != current.Version {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "设置已在别处改过，请重试", "settings": current})
		return
	}
	in.Version++
	if err := kbPutKV(sp.db, kbGroupSettingsKey, in); err != nil {
		queuedWriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

// kbGroupAsker returns the request the calling assistant is answering. Who sent
// it was settled when Feishu delivered the message; nothing the caller says
// counts.
func (s *Server) kbGroupAsker(r *http.Request) *Trigger {
	bc, bound, valid := s.boundCaller(r)
	if !bound || !valid || bc.Kind != "worker" {
		return nil
	}
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := sp.st.Workers[bc.WorkerName]
	if w == nil || w.Ended || w.InstanceID != bc.InstanceID || workerGeneration(w) != bc.Generation {
		return nil
	}
	t := sp.callerTriggerLocked(w.ConvTrigger)
	if t == nil || t.LarkRequest == nil {
		return nil
	}
	copied := *t
	return &copied
}

func (s *Server) kbGroupSearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	asker := s.kbGroupAsker(r)
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	var reply kbGroupReply
	var refused string
	cfg, err := s.sup.kbGroupSettings()
	switch {
	case err != nil:
		refused = "读不到设置"
	case !cfg.Enabled:
		refused = "总开关没开"
	case asker == nil:
		refused = "没有正在回答的提问"
	default:
		// Both take a while. Nothing found leaves this function, the log
		// included, before the asker is known to be allowed.
		allowed := make(chan bool, 1)
		go func() { allowed <- s.ext.askerInDepartment(asker) }()
		reply, err = s.kbGroupLookup(r.Context(), kbGroupQuery{Query: query, Block: cfg.Block})
		switch {
		case !<-allowed:
			refused, reply = "提问人不在可看内部资料的部门，或没查到", kbGroupReply{}
		case err != nil:
			refused = "查询出错"
		}
	}
	if err != nil {
		log.Printf("knowledge-base group search: %v", err)
	}
	if asker != nil {
		if err := s.sup.logKBGroupSearch(asker, query, refused, reply); err != nil {
			log.Printf("knowledge-base group search: record: %v", err)
			refused = "记录失败" // nothing goes out unrecorded
		}
	}
	if refused != "" || len(reply.Results) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"results": []kbGroupResult{}, "message": kbGroupNothing})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": reply.Results})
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

func (sp *Super) logKBGroupSearch(t *Trigger, query, refused string, reply kbGroupReply) error {
	outcome := refused
	if refused == "" {
		outcome = fmt.Sprintf("给了 %d 条，挡下 %d 条", len(reply.Results), reply.Hidden)
	}
	who := orStr(t.From, "群友")
	list := func(notes []kbGroupNote) string {
		lines := make([]string, len(notes))
		for i, n := range notes {
			lines[i] = strings.TrimSpace(n.Title + " · " + n.Reason)
			lines[i] = strings.TrimSuffix(lines[i], " ·") + " [" + n.Ref + "]"
		}
		return strings.Join(lines, "\n")
	}
	return sp.recordActivityLog(ActivityLogInput{
		Category: "auto", Kind: kbGroupLogKind, Summary: who + " 搜知识库「" + clip(oneLine(query), kbGroupLogQuery) + "」：" + outcome,
		Surfaced: "仅留痕",
		Detail: map[string]string{
			"source": "群友搜知识库", "action": outcome, "asker": who, "request": t.ID, "thread": t.Thread, "query": query,
			"raw": strings.TrimSpace("给了：\n" + list(reply.Shown) + "\n\n挡下：\n" + list(reply.Withheld)),
		},
	})
}
