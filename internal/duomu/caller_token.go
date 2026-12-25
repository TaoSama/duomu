package duomu

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	callerTokenEnv          = "DUOMU_CALLER_TOKEN"
	hubURLEnv               = "DUOMU_HUB_URL"
	workerCallerTokenPrefix = "wct."
	routerCallerTokenPrefix = "rct."
	routerCallerTokensKVKey = "router_caller_tokens"
	routerCallerTokenGrace  = 3 * time.Minute
)

// boundCaller identifies a caller authenticated by a server-issued, identity-
// bound bearer credential (wct.<instance>.<secret> for a worker generation, or
// rct.<id>.<secret> for the active Router generation). When present, server
// authorization ignores any client-supplied pane header or query parameter.
type boundCaller struct {
	Kind       string // "worker" | "router"
	WorkerName string
	InstanceID string
	Generation string
	RouterID   string
	Machine    string // "" for hub-local, paired device ID for remote node
}

type workerCallerTokenRecord struct {
	InstanceID string
	WorkerName string
	Generation string
	Machine    string
	TokenHash  string
}

type routerCallerTokenRecord struct {
	ID         string    `json:"id"`
	Hash       string    `json:"hash"`
	Machine    string    `json:"machine,omitempty"`
	LaunchGen  uint64    `json:"launch_gen,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	Active     bool      `json:"active"`
	GraceUntil time.Time `json:"grace_until,omitempty"`
}

func (r routerCallerTokenRecord) validAt(now time.Time) bool {
	if r.ID == "" || r.Hash == "" {
		return false
	}
	if r.Active {
		return true
	}
	return !r.GraceUntil.IsZero() && !now.After(r.GraceUntil)
}

func machineFromPrincipal(principal string) string {
	if m, ok := strings.CutPrefix(strings.TrimSpace(principal), "dev:"); ok {
		return m
	}
	return ""
}

// workerInstanceIDFromCallerToken extracts the canonical worker instance UUID
// from a wct.<instanceID>.<secret> credential, allowing callers on shared
// app-servers (where standalone WORKER_INSTANCE_ID stays off argv) to still
// route reports through the idempotent V2 report outbox.
func workerInstanceIDFromCallerToken(tok string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(tok), workerCallerTokenPrefix)
	if !ok {
		return ""
	}
	instanceID, secret, sep := strings.Cut(rest, ".")
	if !sep || secret == "" || !validInstanceID(instanceID) {
		return ""
	}
	return instanceID
}

func migrateWorkerInstanceCallerToken(db *sql.DB) error {
	has, err := tableHasColumn(db, "worker_instances", "caller_token_hash")
	if err != nil {
		return err
	}
	if has {
		return nil
	}
	_, err = db.Exec(`ALTER TABLE worker_instances ADD COLUMN caller_token_hash TEXT NOT NULL DEFAULT ''`)
	return err
}

func (sp *Super) loadCallerTokensLocked() {
	if sp == nil || sp.db == nil {
		return
	}
	if sp.workerCallerTokens == nil {
		sp.workerCallerTokens = map[string]workerCallerTokenRecord{}
	}
	if rows, err := sp.db.Query(`SELECT instance_id, principal, worker_name, worker_generation, caller_token_hash FROM worker_instances WHERE caller_token_hash != ''`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var rec workerCallerTokenRecord
			var principal string
			if rows.Scan(&rec.InstanceID, &principal, &rec.WorkerName, &rec.Generation, &rec.TokenHash) == nil && rec.InstanceID != "" && rec.TokenHash != "" {
				rec.Machine = machineFromPrincipal(principal)
				sp.workerCallerTokens[rec.InstanceID] = rec
			}
		}
	}
	var raw string
	if sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerCallerTokensKVKey).Scan(&raw) == nil && raw != "" {
		var list []routerCallerTokenRecord
		if json.Unmarshal([]byte(raw), &list) == nil {
			now := sp.now()
			kept := make([]routerCallerTokenRecord, 0, len(list))
			for _, rec := range list {
				if rec.validAt(now) {
					kept = append(kept, rec)
				}
			}
			sp.routerCallerTokens = kept
		}
	}
}

func (sp *Super) saveRouterCallerTokensLocked() error {
	if sp == nil || sp.db == nil {
		return nil
	}
	raw, err := json.Marshal(sp.routerCallerTokens)
	if err != nil {
		return err
	}
	_, err = sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, routerCallerTokensKVKey, string(raw))
	return err
}

// issueWorkerCallerTokenLocked mints a server-bound bearer credential tied to
// this exact worker generation, persisting only its SHA-256 hash.
func (sp *Super) issueWorkerCallerTokenLocked(w *Worker) (string, error) {
	if sp == nil || w == nil {
		return "", fmt.Errorf("worker is required")
	}
	if w.InstanceID == "" {
		w.InstanceID = uuid.NewString()
	}
	secret := randomToken()
	hash := hashToken(secret)
	rec := workerCallerTokenRecord{
		InstanceID: w.InstanceID,
		WorkerName: w.Name,
		Generation: workerGeneration(w),
		Machine:    w.Machine,
		TokenHash:  hash,
	}
	if sp.workerCallerTokens == nil {
		sp.workerCallerTokens = map[string]workerCallerTokenRecord{}
	}
	sp.workerCallerTokens[w.InstanceID] = rec
	if sp.db != nil {
		created := w.CreatedAt.UnixNano()
		if created == 0 {
			created = time.Now().UnixNano()
		}
		_, err := sp.db.Exec(`INSERT INTO worker_instances(instance_id,principal,worker_name,worker_generation,created_at,caller_token_hash)
			VALUES(?,?,?,?,?,?) ON CONFLICT(instance_id) DO UPDATE SET
			principal=excluded.principal,
			worker_name=excluded.worker_name,
			worker_generation=excluded.worker_generation,
			caller_token_hash=excluded.caller_token_hash`,
			w.InstanceID, workerInstancePrincipal(w), w.Name, rec.Generation, created, hash)
		if err != nil {
			return "", err
		}
	}
	return workerCallerTokenPrefix + w.InstanceID + "." + secret, nil
}

// issueRouterCallerTokenLocked mints a server-bound bearer credential for the
// current Router machine and launch generation.
func (sp *Super) issueRouterCallerTokenLocked() (string, error) {
	_, tok, err := sp.issueRouterCallerTokenWithIDLocked(sp.routerOnLocked())
	return tok, err
}

// issueRouterCallerTokenWithIDLocked binds a new active Router credential to
// (machine, sp.routerLaunchGen). Any previously active credential enters a
// brief handover grace window (routerCallerTokenGrace) and older expired
// records are pruned immediately.
func (sp *Super) issueRouterCallerTokenWithIDLocked(machine string) (string, string, error) {
	if sp == nil {
		return "", "", fmt.Errorf("super is required")
	}
	now := sp.now()
	id := randomToken()[:16]
	secret := randomToken()
	rec := routerCallerTokenRecord{
		ID:        id,
		Hash:      hashToken(secret),
		Machine:   machine,
		LaunchGen: sp.routerLaunchGen,
		CreatedAt: now,
		Active:    true,
	}
	var next []routerCallerTokenRecord
	var latestGrace *routerCallerTokenRecord
	for _, old := range sp.routerCallerTokens {
		if old.Active {
			old.Active = false
			old.GraceUntil = now.Add(routerCallerTokenGrace)
			cp := old
			latestGrace = &cp
		} else if old.validAt(now) {
			if latestGrace == nil || old.CreatedAt.After(latestGrace.CreatedAt) {
				cp := old
				latestGrace = &cp
			}
		}
	}
	if latestGrace != nil {
		next = append(next, *latestGrace)
	}
	next = append(next, rec)
	sp.routerCallerTokens = next
	if err := sp.saveRouterCallerTokensLocked(); err != nil {
		return "", "", err
	}
	return id, routerCallerTokenPrefix + id + "." + secret, nil
}

// revokeRouterCallerTokenByIDLocked drops a minted Router credential (for
// example when a launch failed or kept an existing Router pane). When
// restorePrev is true and no active token remains, the most recent surviving
// grace token on the current Router machine is restored to active.
func (sp *Super) revokeRouterCallerTokenByIDLocked(id string, restorePrev bool) {
	if sp == nil || id == "" {
		return
	}
	now := sp.now()
	kept := make([]routerCallerTokenRecord, 0, len(sp.routerCallerTokens))
	hasActive := false
	for _, rec := range sp.routerCallerTokens {
		if rec.ID == id {
			continue
		}
		if rec.validAt(now) {
			if rec.Active {
				hasActive = true
			}
			kept = append(kept, rec)
		}
	}
	if restorePrev && !hasActive && len(kept) > 0 {
		curMachine := sp.routerOnLocked()
		for i := len(kept) - 1; i >= 0; i-- {
			if kept[i].Machine == curMachine {
				kept[i].Active = true
				kept[i].GraceUntil = time.Time{}
				break
			}
		}
	}
	sp.routerCallerTokens = kept
	_ = sp.saveRouterCallerTokensLocked()
}

// revokeAllRouterCallerTokensLocked revokes every Router caller token (used on
// CancelRouterStartup and full Router restart after closing the running pane).
func (sp *Super) revokeAllRouterCallerTokensLocked() {
	if sp == nil {
		return
	}
	sp.routerCallerTokens = nil
	_ = sp.saveRouterCallerTokensLocked()
}

// revokeRouterCallerTokensOnMachineLocked revokes Router credentials bound to
// a specific machine (used on machine retirement and device unpair).
func (sp *Super) revokeRouterCallerTokensOnMachineLocked(machine string) {
	if sp == nil {
		return
	}
	now := sp.now()
	kept := make([]routerCallerTokenRecord, 0, len(sp.routerCallerTokens))
	for _, rec := range sp.routerCallerTokens {
		if rec.Machine == machine {
			continue
		}
		if rec.validAt(now) {
			kept = append(kept, rec)
		}
	}
	sp.routerCallerTokens = kept
	_ = sp.saveRouterCallerTokensLocked()
}

// revokeMachineCallerTokens revokes all worker and Router bound credentials
// belonging to an unpaired remote machine.
func (sp *Super) revokeMachineCallerTokens(machine string) {
	if sp == nil || machine == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for id, rec := range sp.workerCallerTokens {
		if rec.Machine == machine {
			delete(sp.workerCallerTokens, id)
		}
	}
	if sp.db != nil {
		_, _ = sp.db.Exec(`UPDATE worker_instances SET caller_token_hash='' WHERE principal=?`, "dev:"+machine)
	}
	sp.revokeRouterCallerTokensOnMachineLocked(machine)
}

func (sp *Super) lookupWorkerCallerToken(instanceID string) (workerCallerTokenRecord, bool) {
	if sp == nil || instanceID == "" {
		return workerCallerTokenRecord{}, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if rec, ok := sp.workerCallerTokens[instanceID]; ok && rec.TokenHash != "" {
		return rec, true
	}
	if sp.db == nil {
		return workerCallerTokenRecord{}, false
	}
	var rec workerCallerTokenRecord
	var principal string
	err := sp.db.QueryRow(`SELECT instance_id, principal, worker_name, worker_generation, caller_token_hash FROM worker_instances WHERE instance_id=? AND caller_token_hash != ''`, instanceID).
		Scan(&rec.InstanceID, &principal, &rec.WorkerName, &rec.Generation, &rec.TokenHash)
	if err != nil || rec.TokenHash == "" {
		return workerCallerTokenRecord{}, false
	}
	rec.Machine = machineFromPrincipal(principal)
	if sp.workerCallerTokens == nil {
		sp.workerCallerTokens = map[string]workerCallerTokenRecord{}
	}
	sp.workerCallerTokens[instanceID] = rec
	return rec, true
}

func (sp *Super) lookupRouterCallerToken(id string) (routerCallerTokenRecord, bool) {
	if sp == nil || id == "" {
		return routerCallerTokenRecord{}, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	for _, rec := range sp.routerCallerTokens {
		if rec.ID == id {
			if rec.validAt(now) {
				return rec, true
			}
			return routerCallerTokenRecord{}, false
		}
	}
	if sp.db == nil {
		return routerCallerTokenRecord{}, false
	}
	var raw string
	if sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerCallerTokensKVKey).Scan(&raw) == nil && raw != "" {
		var list []routerCallerTokenRecord
		if json.Unmarshal([]byte(raw), &list) == nil {
			kept := make([]routerCallerTokenRecord, 0, len(list))
			var matched routerCallerTokenRecord
			found := false
			for _, rec := range list {
				if rec.validAt(now) {
					kept = append(kept, rec)
					if rec.ID == id {
						matched = rec
						found = true
					}
				}
			}
			sp.routerCallerTokens = kept
			if found {
				return matched, true
			}
		}
	}
	return routerCallerTokenRecord{}, false
}

// machinePaired reports whether a bound credential's machine is still paired
// (hub-local "" is always paired; a remote device ID must exist in s.auths when
// device auth is configured).
func (s *Server) machinePaired(machine string) bool {
	if machine == "" {
		return true
	}
	if s == nil || s.auths == nil {
		return true
	}
	d := s.auths.find(machine)
	return d != nil && d.Kind == "machine"
}

// boundCaller parses and verifies an Authorization: Bearer wct.* or rct.*
// server-bound credential.
//   - isBound is true whenever the request carries a wct./rct. bearer token.
//   - valid is true only when its cryptographic hash matches an unrevoked,
//     non-expired server record whose machine is still paired.
func (s *Server) boundCaller(r *http.Request) (bc boundCaller, isBound, valid bool) {
	if s == nil || r == nil {
		return boundCaller{}, false, false
	}
	auth := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return boundCaller{}, false, false
	}
	tok = strings.TrimSpace(tok)
	switch {
	case strings.HasPrefix(tok, workerCallerTokenPrefix):
		rest := strings.TrimPrefix(tok, workerCallerTokenPrefix)
		instanceID, secret, sep := strings.Cut(rest, ".")
		if !sep || instanceID == "" || secret == "" || s.sup == nil {
			return boundCaller{}, true, false
		}
		rec, found := s.sup.lookupWorkerCallerToken(instanceID)
		if !found || subtle.ConstantTimeCompare([]byte(hashToken(secret)), []byte(rec.TokenHash)) != 1 {
			return boundCaller{}, true, false
		}
		if !s.machinePaired(rec.Machine) {
			return boundCaller{}, true, false
		}
		return boundCaller{
			Kind:       "worker",
			WorkerName: rec.WorkerName,
			InstanceID: rec.InstanceID,
			Generation: rec.Generation,
			Machine:    rec.Machine,
		}, true, true

	case strings.HasPrefix(tok, routerCallerTokenPrefix):
		rest := strings.TrimPrefix(tok, routerCallerTokenPrefix)
		id, secret, sep := strings.Cut(rest, ".")
		if !sep || id == "" || secret == "" || s.sup == nil {
			return boundCaller{}, true, false
		}
		rec, found := s.sup.lookupRouterCallerToken(id)
		if !found || subtle.ConstantTimeCompare([]byte(hashToken(secret)), []byte(rec.Hash)) != 1 {
			return boundCaller{}, true, false
		}
		if !s.machinePaired(rec.Machine) {
			return boundCaller{}, true, false
		}
		return boundCaller{
			Kind:     "router",
			RouterID: rec.ID,
			Machine:  rec.Machine,
		}, true, true
	default:
		return boundCaller{}, false, false
	}
}

func (sp *Super) localHubBaseURL() string {
	if sp == nil || sp.dir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(sp.dir, "addr"))
	if err != nil {
		return ""
	}
	a := strings.TrimSpace(string(raw))
	if a == "" {
		return ""
	}
	if !strings.Contains(a, "://") {
		a = "http://" + a
	}
	return strings.TrimRight(a, "/")
}

func (sp *Super) remoteMachineInfo(machine string) (hubURL, dataDir, home string) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || machine == "" {
		return "", "", ""
	}
	if m, err := sp.s.herdr.machine(machine); err == nil && m != nil {
		return strings.TrimRight(strings.TrimSpace(m.hubURL), "/"),
			strings.TrimSpace(m.dataDir),
			strings.TrimSpace(m.Home)
	}
	return "", "", ""
}

func workerUsesIsolatedHomeLocked(w *Worker) bool {
	if w == nil {
		return false
	}
	return w.Restricted || w.Conv != "" || w.LarkRequestTrigger != "" || w.DraftTrigger != "" ||
		strings.HasPrefix(w.Thread, extThreadPrefix) || strings.HasPrefix(w.Thread, draftThreadPrefix)
}

// workerProcessEnv builds the environment injected into a managed worker pane.
// Every worker receives a server-bound DUOMU_CALLER_TOKEN; both local and
// remote external/restricted workers receive an isolated per-instance
// DUOMU_HOME (without the hub master token or node.json) plus DUOMU_HUB_URL.
func (sp *Super) workerProcessEnv(w *Worker, localMachine bool) (map[string]string, error) {
	sp.mu.Lock()
	tok, err := sp.issueWorkerCallerTokenLocked(w)
	isolated := workerUsesIsolatedHomeLocked(w)
	instanceID := w.InstanceID
	machine := w.Machine
	sp.mu.Unlock()
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		workerInstanceEnv:           instanceID,
		"COLLIE_WORKER_INSTANCE_ID": instanceID,
		callerTokenEnv:              tok,
	}
	if localMachine {
		home, absErr := filepath.Abs(sp.dir)
		if absErr != nil {
			return nil, fmt.Errorf("resolve Duomu home: %w", absErr)
		}
		if base := sp.localHubBaseURL(); base != "" {
			env[hubURLEnv] = base
		}
		if isolated {
			workerHome := filepath.Join(home, "worker-homes", instanceID)
			if mkErr := os.MkdirAll(workerHome, 0o700); mkErr != nil {
				return nil, fmt.Errorf("prepare worker home: %w", mkErr)
			}
			env["DUOMU_HOME"] = workerHome
			env["COLLIE_HOME"] = workerHome
		} else {
			env["DUOMU_HOME"] = home
			env["COLLIE_HOME"] = home
		}
		return env, nil
	}

	remoteHub, remoteDataDir, remoteHome := sp.remoteMachineInfo(machine)
	if remoteHub != "" {
		env[hubURLEnv] = remoteHub
	}
	if isolated {
		var workerHome string
		switch {
		case remoteDataDir != "":
			workerHome = path.Join(remoteDataDir, "worker-homes", instanceID)
		case remoteHome != "":
			workerHome = path.Join(remoteHome, ".duomu", "worker-homes", instanceID)
		default:
			workerHome = path.Join("/tmp", "duomu-worker-homes", instanceID)
		}
		env["DUOMU_HOME"] = workerHome
		env["COLLIE_HOME"] = workerHome
	}
	return env, nil
}

// routerProcessEnv builds the environment injected into a Router pane so its
// CLI authenticates with a server-bound Router credential tied to its machine
// and generation instead of relying only on HERDR_PANE_ID.
func (sp *Super) routerProcessEnv(localMachine bool) map[string]string {
	machine := ""
	if !localMachine {
		machine = sp.routerOn()
	}
	env, _ := sp.routerProcessEnvForMachine(machine)
	return env
}

func (sp *Super) routerProcessEnvForMachine(machine string) (map[string]string, string) {
	sp.mu.Lock()
	id, tok, err := sp.issueRouterCallerTokenWithIDLocked(machine)
	sp.mu.Unlock()
	if err != nil {
		return nil, ""
	}
	env := map[string]string{
		callerTokenEnv: tok,
	}
	if machine == "" {
		if base := sp.localHubBaseURL(); base != "" {
			env[hubURLEnv] = base
		}
		if home, absErr := filepath.Abs(sp.dir); absErr == nil {
			env["DUOMU_HOME"] = home
			env["COLLIE_HOME"] = home
		}
	} else if remoteHub, _, _ := sp.remoteMachineInfo(machine); remoteHub != "" {
		env[hubURLEnv] = remoteHub
	}
	return env, id
}
