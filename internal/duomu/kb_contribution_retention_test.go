package duomu

import (
	"context"
	"testing"
)

func TestKBContributionRetentionV10(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	db := sp.db
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := ensureKBSchema(db, sp.kb.store); err != nil {
		t.Fatal(err)
	}
	exec(t, `UPDATE kv SET v='9' WHERE k=?`, kbSchemaKey)
	exec(t, `DROP TRIGGER kb_delete_contribution;
		CREATE TRIGGER kb_delete_contribution AFTER DELETE ON kb_generated BEGIN
			DELETE FROM kb_objects WHERE object_id=OLD.node_id AND private=1;
		END`)
	for range 2 {
		if err := ensureKBSchema(db, sp.kb.store); err != nil {
			t.Fatal(err)
		}
		version, err := kbKVString(db, kbSchemaKey)
		if err != nil || version != "10" {
			t.Fatalf("schema version = %q, %v", version, err)
		}
	}
	for _, tc := range []struct {
		id, kind, anchor string
	}{
		{"person", kbKindPerson, `INSERT INTO kb_entity_meta(object_id,note) VALUES(?, 'keep note')`},
		{"points", kbKindTopic, `INSERT INTO kb_topic_points(topic_id,point_id,kind,text,created_at,updated_at) VALUES(?,'p','fact','point',1,1)`},
		{"pending", kbKindTopic, `INSERT INTO kb_topic_pending(topic_id,kind,text,created_at) VALUES(?,'fact','pending',1)`},
		{"timeline", kbKindProject, `INSERT INTO kb_project_log(project_id,entry_text,created_at) VALUES(?,'timeline',1)`},
		{"item", kbKindDoc, `INSERT INTO kb_items(object_id,item_kind,canonical_url,source) VALUES(?,'doc','https://example.org/doc','test')`},
		{"parent", kbKindProject, `INSERT INTO kb_objects(object_id,kind,path,updated_at,parent_id) VALUES('child','project','child',1,?)`},
		{"user", kbKindProject, `INSERT INTO kb_links(from_id,to_id,relation,holder,updated_at) VALUES('linked',?,'derived_from','user',1)`},
		{"member", kbKindProject, `INSERT INTO kb_links(from_id,to_id,relation,updated_at) VALUES(?,'linked','member',1)`},
		{"participates", kbKindChat, `INSERT INTO kb_links(from_id,to_id,relation,updated_at) VALUES(?,'linked','participates',1)`},
		{"item-link", kbKindProject, `INSERT INTO kb_links(from_id,to_id,relation,updated_at) VALUES('linked',?,'item',1)`},
		{"orphan", kbKindTopic, ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			exec(t, `INSERT INTO kb_objects(object_id,kind,path,private,updated_at) VALUES(?,?,?,1,1)`, tc.id, tc.kind, tc.id)
			if tc.anchor != "" {
				exec(t, tc.anchor, tc.id)
			}
			exec(t, `INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES(?,'old-source','old','old')`, tc.id)
			obj, err := (&kbObjectStore{db: db}).get(tc.id)
			if err != nil {
				t.Fatal(err)
			}
			wantOrphan := tc.anchor == ""
			if canPrune, err := kbCanAutoPruneNode(db, obj); err != nil || canPrune != wantOrphan {
				t.Fatalf("prune manifest eligibility = %v, %v, want %v", canPrune, err, wantOrphan)
			}
			exec(t, `DELETE FROM kb_generated WHERE source_id='old-source' AND node_id=?`, tc.id)
			var remains bool
			if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM kb_objects WHERE object_id=?)`, tc.id).Scan(&remains); err != nil || remains == wantOrphan {
				t.Fatalf("object retained = %v, %v, want %v", remains, err, !wantOrphan)
			}
		})
	}
}

func TestKBCompressKeepsPeopleOutsideCurrentWindow(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()
	for i, name := range []string{"Alice", "Bob"} {
		if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "window-chat", MsgID: name, ChatKind: "group", NearMine: true,
			Sender: name, SenderID: name, Text: "A message from " + name}); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		chats, err := (&kbObjectStore{db: sp.db}).list([]string{kbKindChat}, 10)
		if err != nil || len(chats) != 1 {
			t.Fatalf("chats = %d, %v", len(chats), err)
		}
		chat := &chats[0]
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := in.applyKBCompressPeopleTx(ctx, tx, chat, chat.InputHash, []kbCompressedPerson{{Name: name, Note: "Retain " + name}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := sp.db.QueryRow(`SELECT count(*) FROM kb_generated g JOIN kb_objects o ON o.object_id=g.node_id
			JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation='derived_from'
			WHERE o.kind='person' AND g.source_id=?`, chat.ID).Scan(&count); err != nil || count != i+1 {
			t.Fatalf("window %d retained %d people, %v", i+1, count, err)
		}
	}
}
