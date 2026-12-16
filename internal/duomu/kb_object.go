package duomu

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// kbObject is one archive row. Raw-material kinds are forced private on every
// write; derived kinds may opt into the sanitized public index.
type kbObject struct {
	ID              string `json:"object_id"`
	Kind            string `json:"kind"`
	Path            string `json:"path"`
	Title           string `json:"title"`
	ParentID        string `json:"parent_id,omitempty"`
	Status          string `json:"status"`
	Revision        int    `json:"revision"`
	Hash            string `json:"hash,omitempty"`
	InputHash       string `json:"input_hash,omitempty"`
	OutputHash      string `json:"output_hash,omitempty"`
	Pinned          bool   `json:"pinned,omitempty"`
	Private         bool   `json:"private,omitempty"`
	Sensitive       bool   `json:"sensitive,omitempty"`
	LastSeenAt      int64  `json:"last_seen_at"`
	LastConfirmedAt int64  `json:"last_confirmed_at,omitempty"`
	UpdatedAt       int64  `json:"updated_at"`
	DeletedAt       int64  `json:"deleted_at,omitempty"`
	ExpireAt        int64  `json:"expire_at,omitempty"`
}

func (o kbObject) forcedPrivate() bool {
	return o.Private || kbRawKinds[o.Kind] || o.Sensitive
}

// kbObjectColumns is the single source of truth for the object column order.
const kbObjectColumns = `object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at`

// kbObjectStore wraps the short SQL transactions for archive rows. The single
// connection means callers must not hold these across file/network work.
type kbObjectStore struct {
	db *sql.DB
}

func (store *kbObjectStore) upsert(o *kbObject) error {
	return store.upsertTx(store.db, o)
}

// upsertFromIngest is the deterministic pipeline's conflict policy. A new
// message may only refresh material fields and the retention deadline; it can
// never revive a trashed object or clear human-directed fields (parent tree,
// pin, sensitivity, revision and the generation hashes). The WHERE clause
// turns the conflict update into a no-op for trashed rows.
func (store *kbObjectStore) upsertFromIngest(o *kbObject) error {
	return store.upsertFromIngestTx(store.db, o)
}

// kbTxExecer is satisfied by both *sql.DB and *sql.Tx.
type kbTxExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// upsertTx is the transactional form of upsert used when visibility and index
// changes must share one commit boundary.
func (store *kbObjectStore) upsertTx(ex kbTxExecer, o *kbObject) error {
	if o.ID == "" || o.Kind == "" || o.Path == "" {
		return errors.New("kb object requires id, kind and path")
	}
	if o.Status == "" {
		o.Status = kbObjectActive
	}
	if o.Revision == 0 {
		o.Revision = 1
	}
	o.Private = o.forcedPrivate()
	now := time.Now().Unix()
	if o.UpdatedAt == 0 {
		o.UpdatedAt = now
	}
	if o.LastSeenAt == 0 {
		o.LastSeenAt = now
	}
	_, err := ex.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(object_id) DO UPDATE SET kind=excluded.kind,path=excluded.path,title=excluded.title,parent_id=excluded.parent_id,
			status=excluded.status,revision=excluded.revision,hash=excluded.hash,input_hash=excluded.input_hash,output_hash=excluded.output_hash,
			pinned=excluded.pinned,private=excluded.private,sensitive=excluded.sensitive,
			last_seen_at=excluded.last_seen_at,last_confirmed_at=excluded.last_confirmed_at,updated_at=excluded.updated_at,deleted_at=excluded.deleted_at,expire_at=excluded.expire_at`,
		o.ID, o.Kind, o.Path, o.Title, o.ParentID, o.Status, o.Revision, o.Hash, o.InputHash, o.OutputHash,
		boolInt(o.Pinned), boolInt(o.Private), boolInt(o.Sensitive), o.LastSeenAt, o.LastConfirmedAt, o.UpdatedAt, o.DeletedAt, o.ExpireAt)
	return err
}

func (store *kbObjectStore) upsertFromIngestTx(ex kbTxExecer, o *kbObject) error {
	if o.ID == "" || o.Kind == "" || o.Path == "" {
		return errors.New("kb object requires id, kind and path")
	}
	o.Private = o.forcedPrivate()
	now := time.Now().Unix()
	if o.UpdatedAt == 0 {
		o.UpdatedAt = now
	}
	if o.LastSeenAt == 0 {
		o.LastSeenAt = now
	}
	_, err := ex.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at)
		VALUES(?,?,?,?,?,'active',1,'',?,'',0,?,0,?,0,?,0,?)
		ON CONFLICT(object_id) DO UPDATE SET kind=excluded.kind,path=excluded.path,title=excluded.title,
			last_seen_at=excluded.last_seen_at,updated_at=excluded.updated_at,input_hash=excluded.input_hash,expire_at=excluded.expire_at,
			status=CASE WHEN kb_objects.status=? THEN ? ELSE kb_objects.status END
			WHERE kb_objects.status<>?`,
		o.ID, o.Kind, o.Path, o.Title, o.ParentID, o.InputHash, boolInt(o.Private), o.LastSeenAt, o.UpdatedAt, o.ExpireAt,
		kbObjectFading, kbObjectActive, kbObjectTrashed)
	return err
}

func (store *kbObjectStore) get(id string) (*kbObject, error) {
	row := store.db.QueryRow(`SELECT `+kbObjectColumns+`
		FROM kb_objects WHERE object_id=?`, id)
	return scanKBObject(row)
}

// list returns active objects of the given kinds (empty kind means all),
// newest updated first, bounded by limit.
func (store *kbObjectStore) list(kinds []string, limit int) ([]kbObject, error) {
	return store.listWithStatus(kinds, limit, []string{kbObjectActive})
}

// listPublic returns active non-private, non-sensitive derived objects for
// external callers, applying the visibility predicate before LIMIT.
func (store *kbObjectStore) listPublic(kinds []string, limit int) ([]kbObject, error) {
	return store.listQuery(kinds, limit, []string{kbObjectActive}, true)
}

// listVisible is the browser archive view: active and fading objects, never
// trashed or merged-away rows.
func (store *kbObjectStore) listVisible(kinds []string, limit int) ([]kbObject, error) {
	return store.listWithStatus(kinds, limit, []string{kbObjectActive, kbObjectFading})
}

func (store *kbObjectStore) listWithStatus(kinds []string, limit int, statuses []string) ([]kbObject, error) {
	return store.listQuery(kinds, limit, statuses, false)
}

func (store *kbObjectStore) listQuery(kinds []string, limit int, statuses []string, publicOnly bool) ([]kbObject, error) {
	if limit <= 0 || limit > kbFolderMaxEntries {
		limit = kbSearchDefaultLimit
	}
	q := `SELECT ` + kbObjectColumns + ` FROM kb_objects WHERE status IN (` + placeholders(len(statuses)) + `)`
	args := make([]any, 0, len(statuses)+len(kinds)+len(kbRawKinds)+2)
	for _, st := range statuses {
		args = append(args, st)
	}
	if len(kinds) > 0 {
		q += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	if publicOnly {
		rawKinds := make([]string, 0, len(kbRawKinds))
		for k := range kbRawKinds {
			rawKinds = append(rawKinds, k)
		}
		slices.Sort(rawKinds)
		q += ` AND private=0 AND sensitive=0`
		if len(rawKinds) > 0 {
			q += ` AND kind NOT IN (` + placeholders(len(rawKinds)) + `)`
			for _, k := range rawKinds {
				args = append(args, k)
			}
		}
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := store.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbObject
	for rows.Next() {
		o, err := scanKBObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

// statusCounts returns the number of objects in every lifecycle state in one
// SQL pass, so overview statistics do not depend on the bounded list window.
func (store *kbObjectStore) statusCounts() (map[string]int, error) {
	rows, err := store.db.Query(`SELECT status, count(*) FROM kb_objects GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

// kindCounts counts objects of one kind restricted to the given statuses.
func (store *kbObjectStore) kindCounts(kind string, statuses []string) (int, error) {
	q := `SELECT count(*) FROM kb_objects WHERE kind=? AND status IN (` + placeholders(len(statuses)) + `)`
	args := []any{kind}
	for _, st := range statuses {
		args = append(args, st)
	}
	var n int
	return n, store.db.QueryRow(q, args...).Scan(&n)
}

// readable reports whether the archive's material may still be shown: not
// in the trash and not past its retention deadline.
func (o *kbObject) readable() bool {
	return o.Status != kbObjectTrashed && (o.ExpireAt == 0 || o.ExpireAt > time.Now().Unix())
}

func (store *kbObjectStore) softDelete(id string, at int64) error {
	res, err := store.db.Exec(`UPDATE kb_objects SET status=?, deleted_at=?, updated_at=? WHERE object_id=? AND status<>?`,
		kbObjectTrashed, at, at, id, kbObjectTrashed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

type kbRowScanner interface {
	Scan(dest ...any) error
}

func scanKBObject(row kbRowScanner) (*kbObject, error) {
	var o kbObject
	var pinned, private, sensitive int
	if err := row.Scan(&o.ID, &o.Kind, &o.Path, &o.Title, &o.ParentID, &o.Status, &o.Revision, &o.Hash,
		&o.InputHash, &o.OutputHash, &pinned, &private, &sensitive, &o.LastSeenAt, &o.LastConfirmedAt,
		&o.UpdatedAt, &o.DeletedAt, &o.ExpireAt); err != nil {
		return nil, err
	}
	o.Pinned, o.Private, o.Sensitive = pinned != 0, private != 0, sensitive != 0
	return &o, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// kbEscapeLike escapes the LIKE wildcards in an object id so an id containing
// '_' or '%' cannot match a neighboring object's index rows. All callers use
// the matching `LIKE ... ESCAPE '\'` syntax.
func kbEscapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// kbSuffixPattern matches aggregate/sanitized docs whose id ends in ":"+id.
func kbSuffixPattern(objectID string) string {
	return "%:" + kbEscapeLike(objectID)
}

// kbMessagePattern matches per-message docs "<prefix>:<id>:m:<hash>".
func kbMessagePattern(objectID string) string {
	return "%:" + kbEscapeLike(objectID) + ":m:%"
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// addReceipt records that one source line was archived, making replay
// idempotent. The (source, ref, line_hash) primary key rejects duplicates.
func (store *kbObjectStore) addReceipt(r kbReceipt) (bool, error) {
	res, err := store.db.Exec(`INSERT OR IGNORE INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts)
		VALUES(?,?,?,?,?,?,?,?)`, r.Source, r.Ref, r.ObjectID, r.Path, r.LineHash, r.BodyHash, r.RuleSet, r.TS)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (store *kbObjectStore) hasReceipt(source, ref, lineHash string) (bool, error) {
	var x int
	err := store.db.QueryRow(`SELECT 1 FROM kb_receipts WHERE source=? AND ref=? AND line_hash=?`, source, ref, lineHash).Scan(&x)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// addReceiptTx is the transactional form of addReceipt used by the ingest
// commit so object, receipt, provenance and FTS share one atomic boundary.
func (store *kbObjectStore) addReceiptTx(tx *sql.Tx, r kbReceipt) (bool, error) {
	res, err := tx.Exec(`INSERT OR IGNORE INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts)
		VALUES(?,?,?,?,?,?,?,?)`, r.Source, r.Ref, r.ObjectID, r.Path, r.LineHash, r.BodyHash, r.RuleSet, r.TS)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// kbReceipt is the idempotency record for one archived line.
type kbReceipt struct {
	Source   string
	Ref      string
	ObjectID string
	Path     string
	LineHash string
	BodyHash string
	RuleSet  string
	TS       int64
}

// addProvenance upserts the back-link proving where an object came from.
func (store *kbObjectStore) addProvenance(objectID, source, ref, locator string, at int64) error {
	_, err := store.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET last_seen_at=excluded.last_seen_at`,
		objectID, source, ref, locator, at, at)
	return err
}

// addProvenanceTx is the transactional form used inside the ingest commit.
func (store *kbObjectStore) addProvenanceTx(tx *sql.Tx, objectID, source, ref, locator string, at int64) error {
	_, err := tx.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET last_seen_at=excluded.last_seen_at`,
		objectID, source, ref, locator, at, at)
	return err
}

func (store *kbObjectStore) provenance(objectID string) ([]map[string]string, error) {
	rows, err := store.db.Query(`SELECT source,ref,locator FROM kb_provenance WHERE object_id=? ORDER BY first_seen_at`, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]string
	for rows.Next() {
		var source, ref, locator string
		if err := rows.Scan(&source, &ref, &locator); err != nil {
			return nil, err
		}
		out = append(out, map[string]string{"source": source, "ref": ref, "locator": locator})
	}
	return out, rows.Err()
}
