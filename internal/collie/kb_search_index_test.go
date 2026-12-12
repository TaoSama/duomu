package collie

import (
	"strings"
	"testing"
)

func TestKBGeneratedSearchUsesDocumentKeyIndex(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	rows, err := sp.db.Query(`EXPLAIN QUERY PLAN
		SELECT d.doc_id FROM search_docs d
		WHERE d.doc_id LIKE 'kb:generated:%' AND EXISTS (
			SELECT 1 FROM kb_generated g
			JOIN kb_objects o ON o.object_id=g.source_id
			JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id
				AND l.relation='derived_from' AND l.state='active'
			WHERE g.source_id || ':' || g.node_id = substr(d.doc_id, length('kb:generated:') + 1)
				AND o.status IN ('active','fading') AND (o.expire_at=0 OR o.expire_at>unixepoch())
		)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.String(), "kb_generated_doc_key") {
		t.Fatalf("generated visibility lookup must use its document-key index:\n%s", plan.String())
	}
}
