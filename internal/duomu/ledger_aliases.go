package duomu

import (
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const ledgerAliasesPath = "/api/super/ledger/aliases"

var ledgerTriggerID = regexp.MustCompile(`^t[0-9]+$`)

type ledgerAliases map[string]string

func (aliases ledgerAliases) canonical(id string) string {
	if entry := aliases[id]; entry != "" {
		return entry
	}
	return id
}

func (s *Server) superLedgerAliases(w http.ResponseWriter, r *http.Request) {
	var ids map[string]bool
	if !decode(w, r, &ids) {
		return
	}
	aliases, err := s.currentSuper().resolveLedgerAliases(ids)
	if err != nil {
		log.Printf("resolve ledger message IDs: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot resolve ledger message IDs"})
		return
	}
	writeJSON(w, http.StatusOK, aliases)
}

func (sp *Super) resolveLedgerAliases(ids map[string]bool) (ledgerAliases, error) {
	aliases := ledgerAliases{}
	remember := func(trig *Trigger) {
		if trig.Source == "chat" && strings.HasPrefix(trig.Ref, "e") {
			aliases[trig.ID] = trig.Ref
		}
	}
	sp.mu.Lock()
	for _, trig := range sp.st.Triggers {
		if ids[trig.ID] {
			remember(trig)
			delete(ids, trig.ID)
		}
	}
	sp.mu.Unlock()
	if len(ids) == 0 || sp.db == nil {
		return aliases, nil
	}
	keys, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	err = loadRows(sp.db, `SELECT data FROM triggers WHERE id IN (SELECT key FROM json_each(?))`, remember, string(keys))
	return aliases, err
}

const ledgerWritePath = "/api/super/router/ledger"

type ledgerWrite struct {
	Dir, ID, Kind, Re, Task, Text string
}

func (op ledgerWrite) apply(dir string) (ledgerEntry, error) {
	if op.ID != "" {
		return resolveLedgerEntry(dir, op.ID, time.Now())
	}
	return addLedgerEntry(dir, op.Kind, op.Re, op.Task, op.Text, time.Now())
}

func (s *Server) superLedgerWrite(w http.ResponseWriter, r *http.Request) {
	var op ledgerWrite
	if !decode(w, r, &op) {
		return
	}
	sp := s.currentSuper()
	if !sp.allowRouterWrite(w) {
		return
	}
	// Never let CLI target discovery redirect a local edit to a different tree.
	dir, err := filepath.EvalSymlinks(sp.routerDir())
	if err != nil || dir != op.Dir {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "ledger belongs to a different router"})
		return
	}
	entry, err := op.apply(dir)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}
