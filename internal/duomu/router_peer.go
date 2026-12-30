package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
)

// routerPeer is the computer a sync talks to.
type routerPeer struct {
	machine string
	client  *http.Client
	chunked bool
}

// Commit is deliberately nested: even if the node is downgraded between
// discovery and publication, a legacy decoder sees no Put or Del.
const (
	routerPeerProtocol   = 3
	routerPeerURL        = "/api/router/files?peer=3"
	routerPeerBatchBytes = 12 << 20
)

var errRouterPeerUpgrade = errors.New("Router directory sync requires a peer with checked commits; upgrade the peer")

type routerCommit struct {
	ID      string            `json:"id"`
	Parent  string            `json:"parent"`
	Expect  map[string]string `json:"expect"`
	Deleted map[string]string `json:"deleted,omitempty"`
	Commit  routerChanges     `json:"commit"`
}

type routerReceipt struct {
	ID       string            `json:"id"`
	Applying string            `json:"applying,omitempty"`
	Deleting map[string]string `json:"deleting,omitempty"`
}

// A pending push is durable before the request can reach the node. Its
// hashes are NOT a baseline until the peer confirms this exact commit.
type routerPending struct {
	Parent string            `json:"parent"`
	ID     string            `json:"id"`
	After  map[string]string `json:"after"`
}

func routerConflictPath(rel, digest string) string {
	return path.Join(".conflicts", digest, rel)
}

func (sp *Super) prepareRouterPush(machine string, pending routerPending) error {
	if sp.db == nil {
		return errors.New("router sync: cannot persist pending commit without DB")
	}
	b, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	_, err = sp.db.Exec("INSERT OR REPLACE INTO kv(k,v) VALUES(?,?)", "router_pending:"+machine, string(b))
	return err
}

func (sp *Super) finishRouterPush(machine string, base map[string]string, receipt string) (err error) {
	if sp.db == nil {
		return errors.New("router sync: cannot persist baseline without DB")
	}
	b, err := json.Marshal(base)
	if err != nil {
		return err
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			if rollback := tx.Rollback(); rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
				err = errors.Join(err, rollback)
			}
		}
	}()
	if _, err = tx.Exec("INSERT OR REPLACE INTO kv(k,v) VALUES(?,?),(?,?)", "router_sync:"+machine, string(b), "router_receipt:"+machine, receipt); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM kv WHERE k=?", "router_pending:"+machine); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	sp.rsync.mu.Lock()
	sp.rsync.base = base
	sp.rsync.mu.Unlock()
	return nil
}

// Resolve the outstanding commit before testing generation equality. A
// restored hub can have a perfectly valid but older baseline. In that case
// matching a prior byte sequence does not rule out an offline revert.
func (sp *Super) recoverRouterPush(machine string, base map[string]string, peer routerFiles) (map[string]string, bool, error) {
	if sp.db == nil {
		return nil, false, errors.New("router sync: no state database")
	}
	var known, raw string
	err := sp.db.QueryRow("SELECT COALESCE((SELECT v FROM kv WHERE k=?),''),COALESCE((SELECT v FROM kv WHERE k=?),'')", "router_receipt:"+machine, "router_pending:"+machine).Scan(&known, &raw)
	if err != nil {
		return nil, false, err
	}
	// A second crash may land after clearing the hub pending record but
	// before retrying the node's interrupted batch. A recreated file must
	// invalidate deletion authority even across that second restart.
	if len(peer.RetryDelete) > 0 {
		base = maps.Clone(base)
		for p, unchanged := range peer.RetryDelete {
			if unchanged || base[p] == "" {
				continue
			}
			if err := sp.archiveRouterRemoval(p, base[p]); err != nil {
				return nil, false, err
			}
			delete(base, p)
		}
	}
	if raw == "" {
		return base, known != peer.Receipt, nil
	}
	var pending routerPending
	if err := json.Unmarshal([]byte(raw), &pending); err != nil {
		return nil, false, err
	}
	if pending.ID == "" || len(pending.After) == 0 {
		return nil, false, errors.New("router sync: invalid pending commit")
	}
	next := maps.Clone(base)
	if next == nil {
		next = map[string]string{}
	}
	switch {
	case pending.ID == peer.Receipt:
		advanceRouterBase(next, pending.After)
		if known == pending.Parent {
			known = peer.Receipt
		}
	case pending.Parent != peer.Receipt || peer.Applying == pending.ID:
		// Publication may have stopped between two files. A previous value
		// could now be an offline revert, so it cannot authorize a deletion.
		for p, after := range pending.After {
			if after == "" && peer.Applying == pending.ID && peer.Receipt == pending.Parent {
				// A partially applied batch may not have reached its removals.
				// Preserve the baseline only for proven, unchanged originals.
				if peer.RetryDelete[p] {
					continue
				}
				if _, exists := peer.Files[p]; exists && next[p] != "" {
					if err := sp.archiveRouterRemoval(p, next[p]); err != nil {
						return nil, false, err
					}
				}
			}
			delete(next, p)
		}
	}
	// Otherwise the request never started. Preserve the prior baseline so a
	// dropped deletion remains retryable.
	return next, known != peer.Receipt, sp.finishRouterPush(machine, next, known)
}

func advanceRouterBase(base, after map[string]string) {
	for p, digest := range after {
		if digest == "" {
			delete(base, p)
		} else {
			base[p] = digest
		}
	}
}

// What both sides already hold alike is common ground, whatever happens to
// the rest of the sync.
func agreedRouterBase(base, planned map[string]string, local, remote map[string]routerFile) map[string]string {
	next := maps.Clone(base)
	if next == nil {
		next = map[string]string{}
	}
	for p, l := range local {
		if r, ok := remote[p]; ok && !l.Big && !r.Big {
			if h := hashOf(l, true); h == hashOf(r, true) && planned[p] == h {
				next[p] = h
			}
		}
	}
	return next
}

func (c routerChanges) targets() map[string]string {
	result := make(map[string]string)
	for p, f := range c.Put {
		result[p] = hashOf(f, true)
	}
	for p, f := range c.Replace {
		result[p] = hashOf(f, true)
	}
	for _, p := range c.Del {
		result[p] = ""
	}
	for p := range c.DelIfHash {
		result[p] = ""
	}
	return result
}

// Split only between complete files. Generated rule groups stay in the
// same atomic request. Each successful batch has its own acknowledged base.
func routerBatches(push routerChanges) []routerChanges {
	var batches []routerChanges
	var paths []string
	group := routerChanges{Put: map[string]routerFile{}, Replace: push.Replace}
	var deletions []string
	for _, p := range push.Del {
		if isRemoteGeminiRulePath(p) {
			group.Del = append(group.Del, p)
		} else {
			deletions = append(deletions, p)
		}
	}
	size := int64(0)
	for p, f := range push.Put {
		if isRemoteGeminiRulePath(p) {
			group.Put[p] = f
			size += int64(len(f.Data))
		} else {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		f := push.Put[p]
		n := int64(len(f.Data)) + f.Size
		if size+n > routerPeerBatchBytes && !group.empty() {
			batches = append(batches, group)
			group = routerChanges{Put: map[string]routerFile{}}
			size = 0
		}
		group.Put[p] = f
		size += n
	}
	// A move must publish the destination before removing the source.
	group.Del = append(group.Del, deletions...)
	group.DelIfHash = push.DelIfHash
	if !group.empty() {
		batches = append(batches, group)
	}
	return batches
}

func (sp *Super) publishRouterPush(ctx context.Context, peer routerPeer, base map[string]string, remote *routerFiles, push routerChanges, deleted map[string]string, stale bool) (map[string]string, error) {
	parent := remote.Receipt
	batches := routerBatches(push)
	for i, batch := range batches {
		batches[i] = routerChanges{}
		if err := ctx.Err(); err != nil {
			return base, err
		}
		after := batch.targets()
		req := routerCommit{ID: randomToken(), Parent: parent, Expect: map[string]string{}, Commit: batch}
		if len(batch.Del) > 0 {
			req.Deleted = make(map[string]string, len(batch.Del))
			for _, p := range batch.Del {
				if deleted[p] == "" {
					return base, errors.New("router deletion missing witness: " + p)
				}
				req.Deleted[p] = deleted[p]
			}
		}
		for p := range after {
			f, ok := remote.Files[p]
			req.Expect[p] = hashOf(f, ok)
		}
		for _, puts := range []map[string]routerFile{batch.Put, batch.Replace} {
			for p, f := range puts {
				if peer.chunked && routerFileChunked(f) {
					if err := sp.stageRouterFile(ctx, peer.client, p, f); err != nil {
						return base, err
					}
				} else if f.SHA != "" {
					value, err := readRouterPayload(sp.routerDir(), p, f.SHA)
					if err != nil {
						return base, err
					}
					value.Replace = f.Replace
					puts[p] = value
				}
			}
		}
		if err := sp.checkRouterWritable(); err != nil {
			return base, err
		}
		if err := sp.prepareRouterPush(peer.machine, routerPending{ID: req.ID, Parent: req.Parent, After: after}); err != nil {
			return base, err
		}
		if err := sp.checkRouterWritable(); err != nil {
			return base, err
		}
		var ack routerReceipt
		if err := nodeJSON(ctx, peer.client, http.MethodPost, routerPeerURL, req, &ack); err != nil {
			return base, err
		}
		if err := sp.checkRouterWritable(); err != nil {
			return base, err
		}
		if ack.ID != req.ID {
			return base, errRouterPeerUpgrade
		}
		next := maps.Clone(base)
		if next == nil {
			next = map[string]string{}
		}
		advanceRouterBase(next, after)
		receipt := req.ID
		if stale {
			// Until all stale paths have been reconciled, a crash must not mark
			// the entire prior baseline as belonging to this newer generation.
			receipt = ""
		}
		if err := sp.finishRouterPush(peer.machine, next, receipt); err != nil {
			return base, err
		}
		base, parent = next, req.ID
		remote.Receipt = req.ID
	}
	return base, nil
}

func routerReceiptDir(dir string) (string, error) {
	return ensureNoSymlinkSubdir(filepath.Dir(dir), "router-peer")
}

func readRouterReceipt(dir string) (routerReceipt, error) {
	var result routerReceipt
	parent, err := routerReceiptDir(dir)
	if err != nil {
		return result, err
	}
	data, err := os.ReadFile(filepath.Join(parent, "receipt.json"))
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(data, &result); err != nil {
		return result, err
	}
	if result.ID == "" && result.Applying == "" {
		return result, errors.New("invalid router receipt")
	}
	return result, nil
}

func storeRouterReceipt(dir string, receipt routerReceipt) error {
	parent, err := routerReceiptDir(dir)
	if err != nil {
		return err
	}
	b, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err := writeAtomicVerifiedFile(parent, "receipt.json", b, 0600, nil); err != nil {
		return err
	}
	return errors.Join(flushRouterDir(parent), flushRouterDir(filepath.Dir(parent)))
}

func flushRouterDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
