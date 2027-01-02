package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

var errKBHAUnverified = errors.New("知识库归属尚未校验通过，请核对运行电脑和代次")

// kbHAOwner is the identity in the last verified snapshot, not a copy of
// settings, migration state or recovery credentials.
type kbHAOwner struct {
	Machine string `json:"machine"`
	Epoch   uint64 `json:"epoch"`
}

func (r kbPlacementRecord) haOwner() kbHAOwner {
	return kbHAOwner{Machine: r.Machine, Epoch: r.Epoch}
}

func (o kbHAOwner) String() string {
	machine := o.Machine
	if machine == "" {
		machine = "Hub 本机"
	}
	return fmt.Sprintf("%s（第 %d 代）", machine, o.Epoch)
}

func (p *kbPlacement) haWarning() string {
	if p == nil || p.host == nil || p.host.ha == nil {
		return ""
	}
	m := p.host.ha
	m.mu.RLock()
	defer m.mu.RUnlock()
	local := p.view.Load().haOwner()
	if m.role == "standby" {
		if m.standbySnapSHA != "" && m.kbSnapshotOwner != nil && local != *m.kbSnapshotOwner {
			return fmt.Sprintf("备机本地记录为 %s，主机快照为 %s。接管前请核对知识库归属。", local, *m.kbSnapshotOwner)
		}
	} else if m.role == "primary" && m.cfg.ActiveWarmID != "" && m.kbPeerID == m.cfg.ActiveWarmID && m.kbPeerOwner != nil && local != *m.kbPeerOwner {
		return fmt.Sprintf("主机记录为 %s，备机快照为 %s。请核对知识库归属和同步进度。", local, *m.kbPeerOwner)
	}
	return ""
}

func readKBPlacement(db *sql.DB) (kbPlacementRecord, error) {
	var r kbPlacementRecord
	raw, err := kbKVString(db, kbPlacementKey)
	if err != nil || raw == "" {
		return r, err
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return r, err
	}
	if r.Epoch == 0 {
		return r, errKBOwnerGeneration
	}
	switch r.Stage {
	case kbPlacementInit:
		if r.Epoch != 1 || r.Machine != "" {
			return r, errKBOwnerGeneration
		}
	case kbPlacementReady, kbPlacementCopy, kbPlacementActivate, kbPlacementResume:
	default:
		return r, errKBOwnerGeneration
	}
	return r, nil
}

// HA snapshots are standalone VACUUM INTO images and never need a WAL.
func readKBPlacementFile(path string) (record kbPlacementRecord, err error) {
	dsn, err := sqliteFileDSN(path, "mode=ro&immutable=1")
	if err != nil {
		return record, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return record, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	record, err = readKBPlacement(db)
	if err == nil && record.Epoch == 0 {
		// Older snapshots can predate placement initialization. Only a disabled
		// installation with no prior owner can accept such a snapshot.
		settings, readErr := loadKBSettings(db)
		if readErr != nil {
			return record, readErr
		}
		if settings.Enabled {
			return record, errors.New("已启用知识库的快照缺少归属")
		}
	}
	return record, err
}

func checkKBHATransition(current kbHAOwner, next kbPlacementRecord) error {
	if next.Epoch == 0 {
		return errors.New("主备快照缺少知识库归属，已停止接管")
	}
	if next.Epoch < current.Epoch || next.Epoch == current.Epoch && next.Machine != current.Machine {
		return fmt.Errorf("知识库归属冲突：本地 %s，快照 %s。请先核对运行电脑和代次", current, next.haOwner())
	}
	return nil
}

// Called under the placement lock, before any local DB file is replaced.
// A blank standby cannot validate a remote database until its tunnel attaches.
func (p *kbPlacement) prepareHASnapshot(ctx context.Context, path string) error {
	incoming, err := readKBPlacementFile(path)
	if err != nil {
		return err
	}
	stored, err := readKBPlacement(p.host.currentSuper().db)
	if err != nil {
		return err
	}
	if incoming.Epoch == 0 && p.record.Stage == kbPlacementInit && (stored.Epoch == 0 || stored.Stage == kbPlacementInit) {
		incoming = kbPlacementRecord{Epoch: 1, Stage: kbPlacementInit}
	}
	for _, current := range []kbPlacementRecord{p.record, stored} {
		if err := checkKBHATransition(current.haOwner(), incoming); err != nil && !kbHAConfirmedRollback(current, incoming, path) {
			return err
		}
		if current.Recovery != nil && incoming.Recovery != nil && current.Recovery.ID != incoming.Recovery.ID {
			return errors.New("主备知识库接管记录不一致，已停止接管")
		}
		if incoming.Stage == kbPlacementInit && current.Epoch != 0 && current.Stage != kbPlacementInit {
			return errors.New("知识库已存在，拒绝回到初始化阶段")
		}
	}
	if incoming.Stage != kbPlacementReady && incoming.Stage != kbPlacementInit {
		return errors.New("知识库正在迁移，请在迁移完成后接管")
	}
	if incoming.Machine != "" {
		rec, err := readKBOwnerRecord(p.local.livePath())
		if err == nil && !rec.Frozen {
			info, err := p.local.inspect(ctx, rec.Epoch)
			if err != nil || info.Objects > 0 || info.Receipts > 0 || info.Pending > 0 || info.Cursor > 0 || rec.Epoch >= incoming.Epoch {
				return fmt.Errorf("本机仍有知识库第 %d 代，无法确认与快照 %s 一致，已停止接管", rec.Epoch, incoming.haOwner())
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("无法读取本机知识库归属，已停止接管")
		}
	}
	p.local.mu.Lock()
	defer p.local.mu.Unlock()
	return p.local.closeLocked()
}

// Retain the registered source and resource handlers. No controller, lease,
// cached result or workbench callback from the previous DB may keep running.
func (p *kbPlacement) reloadHAPlacement(sp *Super) error {
	if err := ensureKBIngressDeliverySchema(sp.db); err != nil {
		return err
	}
	next, err := readKBPlacement(sp.db)
	if err != nil {
		return err
	}
	if next.Epoch == 0 && p.record.Stage == kbPlacementInit && !sp.kb.currentSettings().Enabled {
		next = kbPlacementRecord{Epoch: 1, Stage: kbPlacementInit}
		if err := kbPutKV(sp.db, kbPlacementKey, next); err != nil {
			return err
		}
	}
	if err := checkKBHATransition(p.record.haOwner(), next); err != nil && !kbHARollbackMatches(p.record, next, sp.db) {
		return err
	}
	p.local.mu.Lock()
	p.local.workbench = sp.readKBWorkbenchDocs
	p.local.mu.Unlock()
	p.record = next
	p.verifyHAOwner = next.Stage == kbPlacementReady
	p.lastPrune = time.Time{}
	p.outcomeInstance, p.outcomeAck = "", 0
	p.view.Store(&kbPlacementView{kbPlacementRecord: next, HAUnverified: p.verifyHAOwner, Status: kbStatusStarting, Rev: p.view.Load().Rev + 1})
	return nil
}

func (m *haManager) kbNeedsVerification(r kbPlacementRecord) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return r.Stage == kbPlacementReady && (m.cfg.LastTransition != nil || m.opts.Standby || (r.Machine != "" && m.cfg.ActiveWarmID != ""))
}

// A promoted Hub must start accepting node tunnels before this check can run.
// Do not issue an activation lease or ingest a single event until it passes.
func (p *kbPlacement) verifyHAReady(ctx context.Context) error {
	rec := p.record
	var info kbOwnerInspection
	var err error
	if rec.Machine == "" {
		info, err = p.local.inspect(ctx, rec.Epoch)
	} else {
		err = p.nodeControl(ctx, rec.Machine, "inspect", rec.Epoch, nil, &info)
	}
	if err != nil {
		_, reason := kbOwnerProblem(err)
		if reason == "" {
			reason = "请检查电脑是否在线、归属标记及数据库完整性"
		}
		return fmt.Errorf("知识库接管校验失败：%s，%s", rec.haOwner(), reason)
	}
	// A newly initialized local library can be legitimately empty. Never
	// substitute an empty remote generation for a populated owner.
	empty := info.Objects == 0 && info.Receipts == 0 && info.Cursor == 0 && info.Pending == 0
	initialLocal := rec.Machine == "" && rec.Epoch == 1
	if info.Epoch != rec.Epoch || (empty && !initialLocal) {
		return fmt.Errorf("知识库接管校验失败：%s 代次不符或数据库为空，已暂停写入", rec.haOwner())
	}
	return nil
}

// Both pushed and pulled snapshots must respect the local placement and
// the last accepted standby owner. Losing the file digest invalidates sync
// freshness, not the known generation. Called under m.mu or during startup.
func (m *haManager) checkKBSnapshotOwner(path, previous string) (*kbHAOwner, error) {
	if m.srv == nil || m.srv.kbPlacement == nil {
		return nil, nil
	}
	incoming, err := readKBPlacementFile(path)
	if err != nil {
		return nil, err
	}
	local := m.srv.kbPlacement.view.Load().kbPlacementRecord
	stored, err := readKBPlacement(m.srv.currentSuper().db)
	if err != nil {
		return nil, err
	}
	for _, current := range []kbPlacementRecord{local, stored} {
		if current.Epoch == 0 {
			continue
		}
		if incoming.Epoch == 0 && current.Stage == kbPlacementInit {
			continue
		}
		if err := checkKBHATransition(current.haOwner(), incoming); err != nil && !kbHAConfirmedRollback(current, incoming, path) {
			return nil, err
		}
		if incoming.Stage == kbPlacementInit && current.Stage != kbPlacementInit {
			return nil, errors.New("知识库已存在，拒绝回到初始化阶段")
		}
	}
	if known := m.kbSnapshotOwner; known != nil {
		if err := checkKBHATransition(*known, incoming); err != nil {
			if previous == "" || m.standbySnapSHA == "" {
				return nil, err
			}
			old, readErr := readKBPlacementFile(previous)
			if readErr != nil || old.haOwner() != *known || !kbHAConfirmedRollback(old, incoming, path) {
				return nil, errors.Join(err, readErr)
			}
		}
	}
	if incoming.Epoch == 0 {
		return nil, nil
	}
	owner := incoming.haOwner()
	return &owner, nil
}

// Recover the peer comparison even when subsequent pulls return 304. Startup
// runs before the polling goroutines; do not trust paths from a stale journal.
func (m *haManager) restoreKBSnapshotOwner() (err error) {
	if m.role != "standby" || m.standbySnapSHA == "" {
		return nil
	}
	// A rejected snapshot cannot be renewed by a 304 or promoted.
	defer func() {
		if err != nil {
			m.standbySnapSHA = ""
			m.standbySyncAt = time.Time{}
			m.verifiedSnap = verifiedSnapStamp{}
		}
	}()
	base, err := filepath.EvalSymlinks(m.dataDir)
	if err != nil {
		return err
	}
	path := filepath.Join(base, haStandbySubdir, "herd.db.snap")
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	recorded, err := filepath.EvalSymlinks(m.standbySnapPath)
	if err != nil {
		return err
	}
	if resolved != path || recorded != path {
		return errors.New("unexpected standby snapshot path")
	}
	owner, err := m.checkKBSnapshotOwner(path, "")
	if err != nil {
		return err
	}
	m.kbSnapshotOwner = owner
	return nil
}

// Standbys may miss complete adopt/rollback pairs. Walk back only through
// contiguous, audited cancellations to the exact same original placement.
// A start, a missing link or a different target ends the proof.
func kbHARollbackMatches(old, next kbPlacementRecord, db *sql.DB) bool {
	if old.Recovery == nil || old.Recovery.Started || old.Recovery.Before == nil || !reflect.DeepEqual(*old.Recovery.Before, next) {
		return false
	}
	id, err := kbKVString(db, kbRecoveryAuditKey)
	if err != nil || id == "" {
		return false
	}
	seen := make(map[string]bool)
	want := next
	for id != "" && !seen[id] {
		seen[id] = true
		raw, err := kbKVString(db, "kb_recovery_audit_"+id)
		if err != nil {
			return false
		}
		var event struct {
			ID, Action, Previous string
			From, To             kbPlacementRecord
		}
		if json.Unmarshal([]byte(raw), &event) != nil || event.ID != id || !reflect.DeepEqual(event.To, want) {
			return false
		}
		if want.Recovery == nil {
			r := event.From.Recovery
			if event.Action != "rollback" || r == nil || r.Started || r.Before == nil || !reflect.DeepEqual(*r.Before, next) {
				return false
			}
			if reflect.DeepEqual(event.From, old) {
				return true
			}
		} else if event.Action != "adopt" || !reflect.DeepEqual(event.From, next) {
			return false
		}
		want, id = event.From, event.Previous
	}
	return false
}

func kbHAConfirmedRollback(old, next kbPlacementRecord, path string) bool {
	if old.Recovery == nil {
		return false
	}
	dsn, err := sqliteFileDSN(path, "mode=ro&immutable=1")
	if err != nil {
		return false
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return false
	}
	ok := kbHARollbackMatches(old, next, db)
	return db.Close() == nil && ok
}

func (m *haManager) kbSnapshotOwnerLocked() *kbHAOwner {
	if m.role == "standby" && m.standbySnapSHA != "" {
		return m.kbSnapshotOwner
	}
	if m.role == "primary" && m.cfg.ActiveWarmID != "" && m.kbPeerID == m.cfg.ActiveWarmID {
		if warm := m.activeWarmLocked(); warm != nil && warm.Synced && warm.Reachable {
			return m.kbPeerOwner
		}
	}
	return nil
}
