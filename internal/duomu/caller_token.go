package duomu

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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
	Pane       string    `json:"pane,omitempty"`
	Workspace  string    `json:"workspace,omitempty"`
	Session    string    `json:"session,omitempty"`
	Active     bool      `json:"active"`
	GraceUntil time.Time `json:"grace_until,omitempty"`
}

func (r routerCallerTokenRecord) matchesPane(a liveAgent) bool {
	return r.Pane != "" && r.Workspace != "" && a.Pane == r.Pane && a.WorkspaceID == r.Workspace
}

func (r routerCallerTokenRecord) matches(a liveAgent) bool {
	return r.matchesPane(a) && (r.Session == "" || a.Session == r.Session)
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
	ensureMap(&sp.workerCallerTokens)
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
}

func (sp *Super) loadRouterCallerTokensLocked() {
	var raw string
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerCallerTokensKVKey).Scan(&raw)
	if err == sql.ErrNoRows {
		return
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &sp.routerCallerTokens)
	}
	if err != nil {
		sp.routerCallerTokens = nil
		log.Printf("load Router credentials: %v", err)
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
	ensureMap(&sp.workerCallerTokens)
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

// issueRouterCallerTokenWithIDLocked reserves a credential for a launch. Its
// ID is the persistent launch generation, published only after launch succeeds.
func (sp *Super) issueRouterCallerTokenWithIDLocked(machine string) (string, string, error) {
	id, secret := randomToken()[:16], randomToken()
	rec := routerCallerTokenRecord{ID: id, Hash: hashToken(secret), Machine: machine}
	prev := sp.routerCallerTokens
	sp.routerCallerTokens = append(sp.routerCallerTokens, rec)
	if err := sp.saveRouterCallerTokensLocked(); err != nil {
		sp.routerCallerTokens = prev
		return "", "", err
	}
	return id, routerCallerTokenPrefix + id + "." + secret, nil
}

func (sp *Super) routerCallerLaunchRecordsLocked(id, pane, workspace string) ([]routerCallerTokenRecord, error) {
	if id == "" || pane == "" || workspace == "" {
		return nil, fmt.Errorf("missing Router launch identity")
	}
	var next []routerCallerTokenRecord
	for _, rec := range sp.routerCallerTokens {
		if rec.ID == id && rec.Machine == machineOf(pane) {
			rec.Pane, rec.Workspace, rec.Active = pane, workspace, true
			next = append(next, rec)
			break
		}
	}
	if len(next) == 0 {
		return nil, fmt.Errorf("Router launch credential no longer exists")
	}
	previousID := sp.routerLaunchLocked().CallerID
	if previousID != id {
		for _, rec := range sp.routerCallerTokens {
			if rec.ID == previousID && rec.Active && rec.Pane != "" {
				rec.Active = false
				rec.GraceUntil = sp.now().Add(routerCallerTokenGrace)
				next = append(next, rec)
				break
			}
		}
	}
	return next, nil
}

func (sp *Super) commitRouterCallerLaunchLocked(launch *routerLaunch, id, pane, workspace string) error {
	next, err := sp.routerCallerLaunchRecordsLocked(id, pane, workspace)
	if err != nil {
		return err
	}
	launch.CallerID = id
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			log.Printf("roll back Router launch credentials: %v", err)
		}
	}()
	if err := writeRouterProgressKV(tx, routerCallerTokensKVKey, next); err != nil {
		return err
	}
	if err := writeRouterProgressKV(tx, "router_on", launch); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sp.routerCallerTokens = next
	sp.setRouterLaunchedLocked(launch)
	sp.invalidateRouterLiveLocked()
	return nil
}

func (sp *Super) replaceRouterCallerTokensLocked(next []routerCallerTokenRecord) error {
	sp.routerCallerTokens = next
	return sp.saveRouterCallerTokensLocked()
}

func (sp *Super) revokeRouterCallerTokenByIDLocked(id string) {
	sp.revokeRouterCallerTokensLocked(func(rec routerCallerTokenRecord) bool { return rec.ID == id })
}

func (sp *Super) revokeAllRouterCallerTokensLocked() {
	sp.revokeRouterCallerTokensLocked(func(routerCallerTokenRecord) bool { return true })
}

func (sp *Super) revokeRouterCallerTokensOnMachineLocked(machine string) {
	sp.revokeRouterCallerTokensLocked(func(rec routerCallerTokenRecord) bool { return rec.Machine == machine })
}

func (sp *Super) revokeRouterCallerTokensLocked(revoke func(routerCallerTokenRecord) bool) {
	var kept []routerCallerTokenRecord
	for _, rec := range sp.routerCallerTokens {
		if !revoke(rec) {
			kept = append(kept, rec)
		}
	}
	if len(kept) != len(sp.routerCallerTokens) {
		if err := sp.replaceRouterCallerTokensLocked(kept); err != nil {
			log.Printf("revoke Router credentials: %v", err)
		}
	}
}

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
	ensureMap(&sp.workerCallerTokens)
	sp.workerCallerTokens[instanceID] = rec
	return rec, true
}

func (sp *Super) lookupRouterCallerToken(ctx context.Context, id, hash string) (routerCallerTokenRecord, bool, bool) {
	rec, valid, refresh := sp.checkRouterCallerToken(id, hash, nil)
	if refresh {
		result := sp.refreshRouterAuth(ctx, rec.Session)
		rec, valid, refresh = sp.checkRouterCallerToken(id, hash, result)
	}
	return rec, valid, refresh && rec.Machine != ""
}

func (sp *Super) checkRouterCallerToken(id, hash string, result *routerListResult) (routerCallerTokenRecord, bool, bool) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	launch := sp.routerLaunchLocked()
	for _, rec := range sp.routerCallerTokens {
		if rec.ID != id || rec.Pane == "" || rec.Workspace == "" ||
			subtle.ConstantTimeCompare([]byte(hash), []byte(rec.Hash)) != 1 {
			continue
		}
		if !rec.Active {
			return rec, !rec.GraceUntil.IsZero() && now.Before(rec.GraceUntil), false
		}
		if sp.routerStartupCancelled || launch.CallerID != id || launch.Machine != rec.Machine {
			break
		}
		// Bound incomplete metadata to the hub's startup grace. A new
		// request or a reconnect must never extend this window.
		starting := rec.Machine != "" && now.Before(sp.startedAt.Add(awayGrace))
		a, live := sp.cachedRouterLiveLocked(time.Now())
		if live {
			missingSession := rec.Session != "" && a.Session == "" && rec.matchesPane(a)
			return rec, rec.matches(a), starting && missingSession
		}
		// Only an answer from this attachment can establish absence.
		answered := result != nil && result.ok && result.answered[rec.Machine] &&
			result.identity.machine == rec.Machine && result.identity.epoch != 0 &&
			sp.routerIdentityCurrentLocked(result.identity, result.sampledAt[rec.Machine])
		if !answered {
			return rec, false, true
		}
		// A newer failed view read can discard a matching auth sample.
		// That sample cannot grant access or prove the pane is gone.
		sampleAt := result.sampledAt[rec.Machine]
		a, present := result.byName[routerName]
		newerAbsence := sp.routerLiveKnown && sp.lastRouterLive == nil && sp.routerLiveSampleAt.After(sampleAt)
		if !present && starting {
			a = result.unsyncedRouter
		}
		// Even an exact match here can only justify retrying, never access.
		possible := rec.matches(a) || (starting && rec.matchesPane(a) && a.Session == "")
		rejected := !possible || newerAbsence ||
			sp.routerClosedSince(rec.Machine, a.Pane, a.WorkspaceID, result.identity.closeSeq, sampleAt)
		return rec, false, !rejected
	}
	return routerCallerTokenRecord{}, false, false
}

// confirmRouterCallerLocked is called only with a fresh server-side agent list.
func (sp *Super) confirmRouterCallerLocked(a liveAgent) {
	id := sp.routerLaunchLocked().CallerID
	for i, rec := range sp.routerCallerTokens {
		if rec.ID != id || !rec.Active {
			continue
		}
		if rec.Pane != a.Pane || rec.Workspace != a.WorkspaceID ||
			(rec.Session != "" && a.Session != "" && rec.Session != a.Session) {
			sp.revokeRouterCallerTokenByIDLocked(id)
		} else if rec.Session == "" && a.Session != "" {
			sp.routerCallerTokens[i].Session = a.Session
			if err := sp.saveRouterCallerTokensLocked(); err != nil {
				log.Printf("confirm Router credential: %v", err)
			}
		}
		return
	}
}

func (sp *Super) isLegacyMachineRouter(ctx context.Context, machine, pane string) bool {
	valid, refresh := sp.checkLegacyMachineRouter(machine, pane)
	if refresh {
		sp.refreshRouterAuth(ctx, "")
		valid, _ = sp.checkLegacyMachineRouter(machine, pane)
	}
	return valid
}

func (sp *Super) checkLegacyMachineRouter(machine, pane string) (bool, bool) {
	if pane == "" {
		return false, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	launch := sp.routerLaunchLocked()
	if sp.routerStartupCancelled || launch.CallerID != "" || launch.Machine != machine {
		return false, false
	}
	a, live := sp.cachedRouterLiveLocked(time.Now())
	return live && a.Pane == join(pane, machine) && !a.stillStarting(), !live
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
	bc, isBound, status := s.boundCallerStatus(r)
	return bc, isBound, isBound && status == 0
}

// boundWorkerLocked returns the assistant a worker's credential was made for,
// or nil once it ended or was started again.
func (sp *Super) boundWorkerLocked(bc boundCaller) *Worker {
	w := sp.st.Workers[bc.WorkerName]
	if w == nil || w.Ended || w.InstanceID != bc.InstanceID || workerGeneration(w) != bc.Generation {
		return nil
	}
	return w
}

func (s *Server) boundCallerStatus(r *http.Request) (boundCaller, bool, int) {
	curSup := s.currentSuper()
	if s == nil || r == nil {
		return boundCaller{}, false, 0
	}
	auth := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return boundCaller{}, false, 0
	}
	tok = strings.TrimSpace(tok)
	switch {
	case strings.HasPrefix(tok, workerCallerTokenPrefix):
		rest := strings.TrimPrefix(tok, workerCallerTokenPrefix)
		instanceID, secret, sep := strings.Cut(rest, ".")
		if !sep || instanceID == "" || secret == "" || curSup == nil {
			return boundCaller{}, true, http.StatusUnauthorized
		}
		rec, found := curSup.lookupWorkerCallerToken(instanceID)
		if !found || subtle.ConstantTimeCompare([]byte(hashToken(secret)), []byte(rec.TokenHash)) != 1 {
			return boundCaller{}, true, http.StatusUnauthorized
		}
		if !s.machinePaired(rec.Machine) {
			return boundCaller{}, true, http.StatusUnauthorized
		}
		return boundCaller{
			Kind:       "worker",
			WorkerName: rec.WorkerName,
			InstanceID: rec.InstanceID,
			Generation: rec.Generation,
			Machine:    rec.Machine,
		}, true, 0

	case strings.HasPrefix(tok, routerCallerTokenPrefix):
		rest := strings.TrimPrefix(tok, routerCallerTokenPrefix)
		id, secret, sep := strings.Cut(rest, ".")
		if !sep || id == "" || secret == "" || curSup == nil {
			return boundCaller{}, true, http.StatusUnauthorized
		}
		rec, found, unavailable := curSup.lookupRouterCallerToken(r.Context(), id, hashToken(secret))
		if unavailable && s.machinePaired(rec.Machine) {
			return boundCaller{}, true, http.StatusServiceUnavailable
		}
		if !found || !s.machinePaired(rec.Machine) {
			return boundCaller{}, true, http.StatusUnauthorized
		}
		return boundCaller{
			Kind:     "router",
			RouterID: rec.ID,
			Machine:  rec.Machine,
		}, true, 0
	default:
		return boundCaller{}, false, 0
	}
}

func (sp *Super) localHubBaseURL() string {
	if sp == nil || sp.dir == "" {
		return ""
	}
	return localHubBaseURL(sp.dir)
}

func localHubBaseURL(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "addr"))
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

func (sp *Super) routerProcessEnvForMachine(machine string) (map[string]string, string, error) {
	sp.mu.Lock()
	id, tok, err := sp.issueRouterCallerTokenWithIDLocked(machine)
	sp.mu.Unlock()
	if err != nil {
		return nil, "", err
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
	return env, id, nil
}
