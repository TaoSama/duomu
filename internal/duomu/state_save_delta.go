package duomu

import (
	"database/sql"
	"fmt"
	"reflect"
)

// A saved row is an independent copy of the last committed working-set
// version. Comparing copies detects in-place mutations, including slices and
// maps, without re-encoding the retained history on every save.
type savedStateRow struct {
	value any
	doc   *searchDoc
	files []searchDoc
}

type stateRowKey struct {
	table string
	id    string
}

type stateSaveVersions struct {
	rows   map[stateRowKey]savedStateRow
	pinned map[string]bool
}

type stateSaveDelta struct {
	previous stateSaveVersions
	next     stateSaveVersions
	changed  map[stateRowKey]bool
	repeated map[stateRowKey]bool
}

func (sp *Super) initStateSaveVersions() error {
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := createStateSaveChangeLog(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sp.stateSaveVersions = prepareStateSaveDelta(sp.st, stateSaveVersions{}).next
	return nil
}

// saveStateDeltaLocked also serves staged mutations (clear, undo, topic
// close). Their state, metadata and auto-pick rows still commit together.
func (sp *Super) saveStateDeltaLocked(st *State, extraKV map[string]string, autoChanges ...*autoPickChanges) error {
	delta := prepareStateSaveDelta(st, sp.stateSaveVersions)
	if sp.searchHashes == nil {
		sp.searchHashes = map[string]string{}
	}
	if err := saveStateTransaction(sp.db, st, sp.deletedTimers, extraKV, sp.searchHashes, delta, autoChanges...); err != nil {
		return err
	}
	sp.stateSaveVersions = delta.next
	return nil
}

func prepareStateSaveDelta(st *State, previous stateSaveVersions) *stateSaveDelta {
	d := &stateSaveDelta{
		previous: previous,
		next: stateSaveVersions{
			rows:   make(map[stateRowKey]savedStateRow, len(previous.rows)),
			pinned: make(map[string]bool, len(st.Pinned)),
		},
		changed: map[stateRowKey]bool{},
	}
	for _, id := range st.Pinned {
		if id != "" {
			d.next.pinned[id] = true
		}
	}
	for _, t := range st.Triggers {
		d.capture("triggers", t.ID, t)
	}
	for _, th := range st.Threads {
		d.capture("threads", th.ID, th)
	}
	for _, w := range st.Workers {
		d.capture("workers", w.Name, w)
	}
	for key, wt := range st.ManagedWorktrees {
		d.capture("managed_worktrees", key, wt)
	}
	for _, e := range st.Entries {
		d.capture("entries", e.ID, e)
	}
	for _, t := range st.Timers {
		d.capture("timers", t.ID, t)
	}
	return d
}

func (d *stateSaveDelta) capture(table, id string, value any) {
	key := stateRowKey{table, id}
	if _, seen := d.next.rows[key]; seen {
		// Preserve the original ordered upserts if the working set contains
		// more than one version of the same row.
		if d.repeated == nil {
			d.repeated = map[stateRowKey]bool{}
		}
		d.repeated[key] = true
		d.changed[key] = true
	}
	row, exists := d.previous.rows[key]
	if !exists || !reflect.DeepEqual(row.value, value) {
		row.value = cloneStateSaveValue(reflect.ValueOf(value)).Interface()
		d.changed[key] = true
		switch v := value.(type) {
		case *Entry:
			row.files = searchDocsForEntryFiles(v)
		case *Thread:
			doc := searchDocForThread(v)
			row.doc = &doc
		case *Worker:
			doc := searchDocForWorker(v)
			row.doc = &doc
		}
	}
	if e, ok := value.(*Entry); ok && (d.changed[key] || d.previous.pinned[id] != d.next.pinned[id]) {
		row.doc = nil
		if searchEntryIndexable(e) {
			doc := searchDocForEntry(e, d.next.pinned)
			row.doc = &doc
		}
	}
	d.next.rows[key] = row
}

// Copy exported data recursively. Unexported fields are runtime state
// (including time.Time internals and cached regular expressions).
func cloneStateSaveValue(value reflect.Value) reflect.Value {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			next := reflect.New(value.Type().Elem())
			next.Elem().Set(cloneStateSaveValue(value.Elem()))
			return next
		}
	case reflect.Struct:
		next := reflect.New(value.Type()).Elem()
		next.Set(value)
		for i := range value.NumField() {
			if next.Field(i).CanSet() {
				next.Field(i).Set(cloneStateSaveValue(value.Field(i)))
			}
		}
		return next
	case reflect.Slice:
		if !value.IsNil() {
			next := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
			for i := range value.Len() {
				next.Index(i).Set(cloneStateSaveValue(value.Index(i)))
			}
			return next
		}
	case reflect.Array:
		next := reflect.New(value.Type()).Elem()
		for i := range value.Len() {
			next.Index(i).Set(cloneStateSaveValue(value.Index(i)))
		}
		return next
	case reflect.Map:
		if !value.IsNil() {
			next := reflect.MakeMapWithSize(value.Type(), value.Len())
			iter := value.MapRange()
			for iter.Next() {
				next.SetMapIndex(iter.Key(), cloneStateSaveValue(iter.Value()))
			}
			return next
		}
	case reflect.Interface:
		if !value.IsNil() {
			return cloneStateSaveValue(value.Elem())
		}
	}
	return value
}

func (d *stateSaveDelta) writes(table, id string) bool {
	return d == nil || d.changed[stateRowKey{table, id}]
}

// Keep projections for unchanged rows so a search refresh that interleaves
// with a save can be reconciled without formatting old text again.
func (d *stateSaveDelta) searchDoc(table, id string, build func() searchDoc) searchDoc {
	key := stateRowKey{table, id}
	if d == nil || d.repeated[key] {
		return build()
	}
	return *d.next.rows[key].doc
}

func (d *stateSaveDelta) entryFiles(e *Entry) []searchDoc {
	key := stateRowKey{"entries", e.ID}
	if d == nil || d.repeated[key] {
		return searchDocsForEntryFiles(e)
	}
	return d.next.rows[key].files
}

// Targeted transactions (reports, delivery receipts, timer controls) can
// commit between saves. Track their affected keys in the same SQLite
// transaction so a change back to a previous working-set value still saves.
// TEMP triggers belong to the hub's single connection and vanish on restart.
func (d *stateSaveDelta) observeDatabaseWrites(tx *sql.Tx) error {
	if d == nil {
		return nil
	}
	var initialized bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_temp_master WHERE name='state_save_changes')`).Scan(&initialized); err != nil {
		return err
	}
	if !initialized {
		if err := createStateSaveChangeLog(tx); err != nil {
			return err
		}
		// The connection may have been replaced. Refresh the entire baseline
		// once because direct writes on that connection had no triggers.
		for key := range d.next.rows {
			d.changed[key] = true
		}
		return nil
	}
	rows, err := tx.Query(`SELECT table_name,row_id FROM state_save_changes`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key stateRowKey
		if err := rows.Scan(&key.table, &key.id); err != nil {
			return err
		}
		if _, live := d.next.rows[key]; live {
			d.changed[key] = true
		}
	}
	return rows.Err()
}

func createStateSaveChangeLog(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TEMP TABLE state_save_changes (
		table_name TEXT, row_id TEXT, PRIMARY KEY(table_name, row_id)
	) WITHOUT ROWID`); err != nil {
		return err
	}
	for _, table := range []struct{ name, key string }{
		{"triggers", "id"}, {"threads", "id"}, {"workers", "name"}, {"entries", "id"},
		{"timers", "id"}, {"managed_worktrees", "key"},
	} {
		for _, op := range []struct{ name, row string }{{"INSERT", "new"}, {"UPDATE", "new"}, {"DELETE", "old"}} {
			query := fmt.Sprintf(`CREATE TEMP TRIGGER state_save_%s_%s AFTER %s ON main.%s BEGIN
				INSERT INTO state_save_changes VALUES ('%s', %s.%s) ON CONFLICT DO NOTHING;
			END`, table.name, op.name, op.name, table.name, table.name, op.row, table.key)
			if _, err := tx.Exec(query); err != nil {
				return err
			}
		}
	}
	return nil
}
