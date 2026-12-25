package duomu

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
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
	routerCallerTokenMax    = 4
)

// boundCaller identifies a caller authenticated by a server-issued, identity-
// bound bearer credential (wct.<instance>.<secret> for a worker generation, or
// rct.<id>.<secret> for the Router). When present, server authorization ignores
// any client-supplied pane header or query parameter.
type boundCaller struct {
	Kind       string // "worker" | "router"
	WorkerName string
	InstanceID string
	Generation string
	RouterID   string
}

type workerCallerTokenRecord struct {
	InstanceID string
	WorkerName string
	Generation string
	TokenHash  string
}

type routerCallerTokenRecord struct {
	ID        string    `json:"id"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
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
	if rows, err := sp.db.Query(`SELECT instance_id, worker_name, worker_generation, caller_token_hash FROM worker_instances WHERE caller_token_hash != ''`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var rec workerCallerTokenRecord
			if rows.Scan(&rec.InstanceID, &rec.WorkerName, &rec.Generation, &rec.TokenHash) == nil && rec.InstanceID != "" && rec.TokenHash != "" {
				sp.workerCallerTokens[rec.InstanceID] = rec
			}
		}
	}
	var raw string
	if sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerCallerTokensKVKey).Scan(&raw) == nil && raw != "" {
		var list []routerCallerTokenRecord
		if json.Unmarshal([]byte(raw), &list) == nil {
			sp.routerCallerTokens = list
		}
	}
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

// issueRouterCallerTokenLocked mints a server-bound bearer credential for a
// Router process, keeping a small rolling window for handovers/restarts.
func (sp *Super) issueRouterCallerTokenLocked() (string, error) {
	if sp == nil {
		return "", fmt.Errorf("super is required")
	}
	id := randomToken()[:16]
	secret := randomToken()
	rec := routerCallerTokenRecord{
		ID:        id,
		Hash:      hashToken(secret),
		CreatedAt: time.Now(),
	}
	sp.routerCallerTokens = append(sp.routerCallerTokens, rec)
	if len(sp.routerCallerTokens) > routerCallerTokenMax {
		sp.routerCallerTokens = sp.routerCallerTokens[len(sp.routerCallerTokens)-routerCallerTokenMax:]
	}
	if sp.db != nil {
		raw, err := json.Marshal(sp.routerCallerTokens)
		if err != nil {
			return "", err
		}
		if _, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, routerCallerTokensKVKey, string(raw)); err != nil {
			return "", err
		}
	}
	return routerCallerTokenPrefix + id + "." + secret, nil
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
	err := sp.db.QueryRow(`SELECT instance_id, worker_name, worker_generation, caller_token_hash FROM worker_instances WHERE instance_id=? AND caller_token_hash != ''`, instanceID).
		Scan(&rec.InstanceID, &rec.WorkerName, &rec.Generation, &rec.TokenHash)
	if err != nil || rec.TokenHash == "" {
		return workerCallerTokenRecord{}, false
	}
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
	for _, rec := range sp.routerCallerTokens {
		if rec.ID == id {
			return rec, true
		}
	}
	if sp.db == nil {
		return routerCallerTokenRecord{}, false
	}
	var raw string
	if sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerCallerTokensKVKey).Scan(&raw) == nil && raw != "" {
		var list []routerCallerTokenRecord
		if json.Unmarshal([]byte(raw), &list) == nil {
			sp.routerCallerTokens = list
			for _, rec := range list {
				if rec.ID == id {
					return rec, true
				}
			}
		}
	}
	return routerCallerTokenRecord{}, false
}

// boundCaller parses and verifies an Authorization: Bearer wct.* or rct.*
// server-bound credential.
//   - isBound is true whenever the request carries a wct./rct. bearer token.
//   - valid is true only when its cryptographic hash matches a server record.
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
		return boundCaller{
			Kind:       "worker",
			WorkerName: rec.WorkerName,
			InstanceID: rec.InstanceID,
			Generation: rec.Generation,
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
		return boundCaller{
			Kind:     "router",
			RouterID: rec.ID,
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

func workerUsesIsolatedHomeLocked(w *Worker) bool {
	if w == nil {
		return false
	}
	return w.Restricted || w.Conv != "" || w.LarkRequestTrigger != "" || w.DraftTrigger != "" ||
		strings.HasPrefix(w.Thread, extThreadPrefix) || strings.HasPrefix(w.Thread, draftThreadPrefix)
}

// workerProcessEnv builds the environment injected into a managed worker pane.
// Every worker receives a server-bound DUOMU_CALLER_TOKEN; local external or
// restricted workers additionally receive an isolated per-instance DUOMU_HOME
// without the hub master token file so they cannot read operator credentials.
func (sp *Super) workerProcessEnv(w *Worker, localMachine bool) (map[string]string, error) {
	sp.mu.Lock()
	tok, err := sp.issueWorkerCallerTokenLocked(w)
	isolated := workerUsesIsolatedHomeLocked(w)
	instanceID := w.InstanceID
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
	}
	return env, nil
}

// routerProcessEnv builds the environment injected into a Router pane so its
// CLI authenticates with a server-bound Router credential instead of relying
// only on HERDR_PANE_ID.
func (sp *Super) routerProcessEnv(localMachine bool) map[string]string {
	sp.mu.Lock()
	tok, err := sp.issueRouterCallerTokenLocked()
	sp.mu.Unlock()
	if err != nil {
		return nil
	}
	env := map[string]string{
		callerTokenEnv: tok,
	}
	if localMachine {
		if base := sp.localHubBaseURL(); base != "" {
			env[hubURLEnv] = base
		}
		if home, absErr := filepath.Abs(sp.dir); absErr == nil {
			env["DUOMU_HOME"] = home
			env["COLLIE_HOME"] = home
		}
	}
	return env
}
