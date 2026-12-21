package duomu

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

const inboxSearchCacheSize = 16

type inboxSearchKey struct {
	query, docAccount string
}

type inboxSearchResult struct {
	key inboxSearchKey
	rev int64
	ids []string
}

type inboxSearchCache struct {
	gate   chan struct{}
	recent []inboxSearchResult // most recently used first, guarded by gate
}

func (c *inboxSearchCache) search(ctx context.Context, db *sql.DB, key inboxSearchKey) ([]string, error) {
	// Requests on different devices share a cache fill. A canceled browser
	// request can leave the queue without waiting behind a historical search.
	select {
	case c.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.gate }()

	position := slices.IndexFunc(c.recent, func(r inboxSearchResult) bool { return r.key == key })
	result := inboxSearchResult{key: key}
	if position >= 0 {
		result = c.recent[position]
	}
	// Read the revision and message rows from the same snapshot. A write
	// committed after this snapshot is picked up by the next request.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if position < 0 {
		err = result.fill(ctx, tx)
	} else {
		err = result.refresh(ctx, tx)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if position < 0 {
		if len(c.recent) < inboxSearchCacheSize {
			c.recent = append(c.recent, inboxSearchResult{})
		}
		position = len(c.recent) - 1
	}
	copy(c.recent[1:position+1], c.recent[:position])
	c.recent[0] = result
	// Keep the cache's slice private and encode empty results as [].
	return append([]string{}, result.ids...), nil
}

const inboxSearchColumns = `SELECT m.conv, json_extract(m.data, '$.text') || ' ' ||
	COALESCE(json_extract(m.data, '$.sender_name'), '')`

func (r *inboxSearchResult) fill(ctx context.Context, tx *sql.Tx) error {
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rev), 0) FROM inbox_search_changes`).Scan(&r.rev); err != nil {
		return err
	}
	var err error
	r.ids, err = r.match(ctx, tx, inboxSearchColumns+inboxSearchScope, r.key.docAccount)
	return err
}

func (r *inboxSearchResult) refresh(ctx context.Context, tx *sql.Tx) error {
	changed, rev, err := inboxSearchChangedConversations(ctx, tx, r.rev)
	if err != nil || len(changed) == 0 {
		return err
	}
	// Start from the changed conversations so SQLite uses ext_msgs' (conv,id)
	// index instead of walking all historical messages again.
	matches, err := r.match(ctx, tx, inboxSearchColumns+`
		FROM inbox_search_changes v
		CROSS JOIN ext_msgs m ON m.conv = v.conv
		JOIN ext_convs c ON c.id = m.conv
		WHERE v.rev > ? AND (`+inboxSearchVisible+`)`, r.rev, r.key.docAccount)
	if err != nil {
		return err
	}
	for _, id := range r.ids {
		if _, dirty := changed[id]; !dirty {
			matches = append(matches, id)
		}
	}
	r.ids, r.rev = matches, rev
	return nil
}

func inboxSearchChangedConversations(ctx context.Context, tx *sql.Tx, rev int64) (map[string]struct{}, int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT conv, rev FROM inbox_search_changes WHERE rev > ? ORDER BY rev`, rev)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	changed := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &rev); err != nil {
			return nil, 0, err
		}
		changed[id] = struct{}{}
	}
	return changed, rev, rows.Err()
}

func (r *inboxSearchResult) match(ctx context.Context, tx *sql.Tx, statement string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []string
	seen := map[string]bool{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		if !seen[id] && strings.Contains(strings.ToLower(text), r.key.query) {
			seen[id] = true
			matches = append(matches, id)
		}
	}
	return matches, rows.Err()
}
