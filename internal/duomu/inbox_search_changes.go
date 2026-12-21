package duomu

// Keep one revision per changed conversation, including a tombstone when it is
// deleted. Triggers cover bulk imports, retention and direct SQL updates in the
// same transaction as the source data. Existing history needs no backfill: a
// cold search reads the source tables and records the snapshot's revision.
const inboxSearchChangeSchema = `
CREATE TABLE IF NOT EXISTS inbox_search_changes (
    rev INTEGER PRIMARY KEY AUTOINCREMENT,
    conv TEXT NOT NULL UNIQUE
);
CREATE TRIGGER IF NOT EXISTS inbox_search_msg_insert AFTER INSERT ON ext_msgs BEGIN
    INSERT INTO inbox_search_changes(conv) VALUES(NEW.conv)
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
END;
CREATE TRIGGER IF NOT EXISTS inbox_search_msg_delete AFTER DELETE ON ext_msgs BEGIN
    INSERT INTO inbox_search_changes(conv) VALUES(OLD.conv)
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
END;
CREATE TRIGGER IF NOT EXISTS inbox_search_msg_update AFTER UPDATE ON ext_msgs
WHEN OLD.conv IS NOT NEW.conv
    OR OLD.data->>'text' IS NOT NEW.data->>'text'
    OR COALESCE(OLD.data->>'sender_name', '') IS NOT COALESCE(NEW.data->>'sender_name', '')
    OR (COALESCE(OLD.data->>'ref', '') <> '') IS NOT (COALESCE(NEW.data->>'ref', '') <> '')
BEGIN
    INSERT INTO inbox_search_changes(conv)
        SELECT OLD.conv WHERE OLD.conv IS NOT NEW.conv
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
    INSERT INTO inbox_search_changes(conv) VALUES(NEW.conv)
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
END;
CREATE TRIGGER IF NOT EXISTS inbox_search_conv_insert AFTER INSERT ON ext_convs BEGIN
    INSERT INTO inbox_search_changes(conv) VALUES(NEW.id)
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
END;
CREATE TRIGGER IF NOT EXISTS inbox_search_conv_delete AFTER DELETE ON ext_convs BEGIN
    INSERT INTO inbox_search_changes(conv) VALUES(OLD.id)
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
END;
CREATE TRIGGER IF NOT EXISTS inbox_search_conv_update AFTER UPDATE ON ext_convs
WHEN OLD.id IS NOT NEW.id
    OR (OLD.data->>'kind' IS 'doc') IS NOT (NEW.data->>'kind' IS 'doc')
    OR (OLD.data->>'on' IS 1) IS NOT (NEW.data->>'on' IS 1)
    OR (OLD.data->>'doc_alias' IS NULL) IS NOT (NEW.data->>'doc_alias' IS NULL)
    OR (OLD.data->>'doc_source' IS NULL) IS NOT (NEW.data->>'doc_source' IS NULL)
    OR OLD.data->>'$.doc_source.account' IS NOT NEW.data->>'$.doc_source.account'
BEGIN
    INSERT INTO inbox_search_changes(conv)
        SELECT OLD.id WHERE OLD.id IS NOT NEW.id
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
    INSERT INTO inbox_search_changes(conv) VALUES(NEW.id)
        ON CONFLICT(conv) DO UPDATE SET rev=excluded.rev;
END;
`
